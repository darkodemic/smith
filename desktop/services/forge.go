package services

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/darkodemic/smith/internal/client"
	"github.com/darkodemic/smith/internal/gitforge"
	"github.com/darkodemic/smith/internal/gitident"
	"github.com/darkodemic/smith/internal/ops"
)

// A git-forge profile is a forge token with what Smith knows about it. The
// window does not make one in a single call, because the token does not
// exist yet when the form is filled in:
//
//  1. ForgePlan derives, from what the person says, the page of the forge
//     where the token is created, with the form prefilled.
//  2. OpenForgePage opens that page in the person's browser. The window
//     hands over the same input again and the address is derived again: it
//     cannot make the application open an address of its own.
//  3. AddForge takes the token, checks it against the forge as the person,
//     hands it to the daemon and registers the profile's commit signing
//     key. The token is in this process for the length of that call.

// Opener opens an address in the person's browser.
type Opener func(url string) error

// forgeTimeout bounds the calls to the forge of one step; a check of many
// repositories is one request each. storeTimeout bounds what follows a
// checked token: the daemon stores it, the forge registers the signing key
// and the daemon records that.
const (
	forgeTimeout = 60 * time.Second
	storeTimeout = 2 * time.Minute
)

// forgePlans keeps the plans this application derived, by the description
// they came from. A plan holds an answer of the forge (whether the owner
// of the repositories is an organisation), which decides what permissions
// the token is asked for. The page that opens and the token that is stored
// must go by the same answer as the plan the person read, so the plan is
// derived once and found again, not asked for three times.
type forgePlans struct {
	mu    sync.Mutex
	plans map[string]forgePlanEntry
	// asked are the hosts the person agreed to contact in this run of
	// the application, each with what it was agreed for.
	asked map[string]bool
}

type forgePlanEntry struct {
	plan *client.ForgePlan
	at   time.Time
}

// planTTL is how long a derived plan stands; maxPlans bounds the cache.
const (
	planTTL  = 30 * time.Minute
	maxPlans = 16
)

func planKey(in ForgeInput) string {
	data, _ := json.Marshal(in)
	return string(data)
}

func (f *forgePlans) get(key string, now time.Time) *client.ForgePlan {
	f.mu.Lock()
	defer f.mu.Unlock()
	if e, ok := f.plans[key]; ok && now.Sub(e.at) < planTTL {
		return e.plan
	}
	return nil
}

func (f *forgePlans) put(key string, plan *client.ForgePlan, now time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.plans == nil {
		f.plans = map[string]forgePlanEntry{}
	}
	for k, e := range f.plans {
		if now.Sub(e.at) >= planTTL {
			delete(f.plans, k)
		}
	}
	for len(f.plans) >= maxPlans {
		oldest, first := "", true
		for k, e := range f.plans {
			if first || e.at.Before(f.plans[oldest].at) {
				oldest, first = k, false
			}
		}
		delete(f.plans, oldest)
	}
	f.plans[key] = forgePlanEntry{plan: plan, at: now}
}

func forgeRequest(in ForgeInput) client.ForgeRequest {
	return client.ForgeRequest{Alias: in.Alias, Host: in.Host, Forge: in.Forge, Username: in.Username, Repos: in.Repos,
		Days: in.Days, AllowWorkflows: in.AllowWorkflows, NoSigning: !in.Signing}
}

// publicForge reports whether host is one of the two public forges, which
// the application contacts without asking.
func publicForge(host string) bool { return host == gitforge.HostGitHub || host == gitforge.HostGitLab }

// contact settles whether the application may talk to the forge host of a
// description. The host is text from the window, and the Go side sends
// requests there: a question without a token while it plans, then the
// token itself. For github.com and gitlab.com that is what the form says.
// Any other host is asked about in a native dialog, once per run of the
// application, before the first request goes out.
func (p *Profiles) contact(in ForgeInput) error {
	if strings.TrimSpace(in.Host) == "" {
		return ops.New(ops.CategoryInvalidInput, "choose the forge the token is for")
	}
	host, err := gitforge.ResolveHost(in.Host)
	if err != nil {
		return ops.Newf(ops.CategoryInvalidInput, "%s", err.Error())
	}
	return p.contactHost(host)
}

// contactHost is contact for a host that is already a valid host name.
func (p *Profiles) contactHost(host string) error {
	if publicForge(host) {
		return nil
	}
	return p.agreedHost("forge\x00"+host, Confirmation{
		Title: "Contact the forge at " + host + "?",
		Message: "This application will send requests from this device to https://" + host +
			": first a question about the owner of the repositories, later the token you paste, to check it. Agree only if " + host + " is the forge you mean.",
		Accept: "Contact " + host,
	}, host)
}

// agreedHost asks the person, once per run of the application, whether a
// host the window named may be contacted for a purpose (key says which),
// and refuses when they decline.
func (p *Profiles) agreedHost(key string, q Confirmation, host string) error {
	p.plans.mu.Lock()
	asked := p.plans.asked[key]
	p.plans.mu.Unlock()
	if asked {
		return nil
	}
	ok, err := ask(p.confirm, q)
	if err != nil {
		return err
	}
	if !ok {
		return ops.Newf(ops.CategoryConflict, "%s was not contacted: the confirmation was declined", host)
	}
	p.plans.mu.Lock()
	if p.plans.asked == nil {
		p.plans.asked = map[string]bool{}
	}
	p.plans.asked[key] = true
	p.plans.mu.Unlock()
	return nil
}

// forgePlan returns the plan of a description: the one derived before
// when there is one, a new one otherwise.
func (p *Profiles) forgePlan(in ForgeInput) (*client.ForgePlan, error) {
	// The form always names a lifetime; none is not read as "the default",
	// as it is nowhere else in Smith.
	if in.Days < 1 {
		return nil, ops.New(ops.CategoryInvalidInput, "the token needs a lifetime in days: a git token must expire, so that Smith can warn before it does")
	}
	if err := p.contact(in); err != nil {
		return nil, err
	}
	key, now := planKey(in), time.Now()
	if plan := p.plans.get(key, now); plan != nil {
		return plan, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), forgeTimeout)
	defer cancel()
	plan, err := client.PlanForge(ctx, p.forge, forgeRequest(in))
	if err != nil {
		return nil, err
	}
	p.plans.put(key, plan, now)
	return plan, nil
}

// ForgePlan says where and how the token of a git-forge profile is
// created. It changes nothing and talks to no daemon; it asks the forge
// one public question, whether the owner of the repositories is an
// organisation. A forge other than github.com and gitlab.com is contacted
// only after the person agreed in a native dialog.
func (p *Profiles) ForgePlan(in ForgeInput) (ForgePlanView, error) {
	plan, err := p.forgePlan(in)
	if err != nil {
		return ForgePlanView{}, fail(err)
	}
	return planView(plan), nil
}

func planView(plan *client.ForgePlan) ForgePlanView {
	out := ForgePlanView{Host: plan.Host, Forge: plan.Forge, Username: plan.Username, Owner: plan.Owner, Repos: gitforge.RepoStrings(plan.Repos),
		Days: plan.Days, Permissions: append([]string{}, plan.Permissions...), PageURL: plan.URL, Signing: plan.Signing,
		Instruction: plan.Instruction, Notes: append([]string{}, plan.Notes...)}
	if out.Repos == nil {
		out.Repos = []string{}
	}
	clean(&out)
	return out
}

// openForgePage opens the token page of a plan in the person's browser.
// The address comes from the plan, never from the window, and it is an
// https address of the forge host.
func (p *Profiles) openForgePage(plan *client.ForgePlan) error {
	if plan.URL == "" {
		return ops.Newf(ops.CategoryUnsupported, "%s has no token page Smith knows", plan.Host).
			WithRemediation("create the token in the forge's own settings")
	}
	if !strings.HasPrefix(plan.URL, "https://"+plan.Host+"/") {
		return ops.New(ops.CategoryInternal, "the token page is not an https address of the forge host")
	}
	if p.browse == nil {
		return ops.New(ops.CategoryPrecondition, "this application cannot open a browser").
			WithRemediation("copy the address into a browser")
	}
	if err := p.browse(plan.URL); err != nil {
		return ops.Newf(ops.CategoryPrecondition, "could not open a browser: %v", err).
			WithRemediation("copy the address into a browser")
	}
	return nil
}

// OpenForgePage opens the forge's token page of a description in the
// person's browser: the page of the plan the person was shown.
func (p *Profiles) OpenForgePage(in ForgeInput) error {
	plan, err := p.forgePlan(in)
	if err != nil {
		return fail(err)
	}
	return fail(p.openForgePage(plan))
}

// forgeIdentity reads the commit identity of a form: both fields, or
// neither for none.
func forgeIdentity(name, email string) (*gitident.Identity, error) {
	name, email = strings.TrimSpace(name), strings.TrimSpace(email)
	if name == "" && email == "" {
		return nil, nil
	}
	if name == "" || email == "" {
		return nil, ops.New(ops.CategoryInvalidInput, "a git identity needs both a name and an email")
	}
	id, err := gitident.New(name, email)
	if err != nil {
		return nil, ops.Newf(ops.CategoryInvalidInput, "%s", err.Error())
	}
	return id, nil
}

// checkedToken checks a token against the forge as the person and returns
// what the check said and the expiry to store.
func (p *Profiles) checkedToken(plan *client.ForgePlan, token string) ([]string, time.Time, error) {
	ctx, cancel := context.WithTimeout(context.Background(), forgeTimeout)
	defer cancel()
	check, err := client.CheckForgeToken(ctx, p.forge, plan, token)
	if err != nil {
		return nil, time.Time{}, err
	}
	var notes []string
	if check.Summary != "" {
		notes = append(notes, check.Summary)
	}
	notes = append(notes, check.Lines...)
	notes = append(notes, check.Warnings...)
	expires, note := client.ForgeExpiry(time.Now(), plan.Days, check.ExpiresAt)
	if note != "" {
		notes = append(notes, note)
	}
	return notes, expires, nil
}

// registerKey registers a signing key with the token in hand and writes
// the outcome into added.
func (p *Profiles) registerKey(ctx context.Context, s *client.Session, plan *client.ForgePlan, token string, key *client.ForgeSigningKey, added *ForgeAdded) bool {
	out := client.RegisterForgeKey(ctx, s.Scoped("signing"), p.forge, plan, token, key)
	added.Notes = append(added.Notes, out.Text)
	added.SigningStep, added.SigningPage, added.SigningPublicKey = out.ManualStep, out.ManualURL, out.PublicKey
	return out.Registered
}

// AddForge stores a git-forge profile from the token the forge showed.
// The token is checked first, as the person: with repositories every one
// must allow a push, or nothing is stored. Then the daemon stores it, and
// the profile's commit signing key is registered on the forge account when
// the token may do that.
func (p *Profiles) AddForge(in ForgeAddInput) (ForgeAdded, error) {
	token := strings.TrimSpace(in.Secret)
	// Nothing that leaves this call may hold the token: an error text of
	// the forge is the one place it could come back from.
	guard := func(err error) error { return withoutSecret(fail(err), token) }
	if err := p.loginHolds(in.Request.Alias); err != nil {
		return ForgeAdded{}, guard(err)
	}
	plan, err := p.forgePlan(in.Request)
	if err != nil {
		return ForgeAdded{}, guard(err)
	}
	id, err := forgeIdentity(in.GitName, in.GitEmail)
	if err != nil {
		return ForgeAdded{}, guard(err)
	}
	notes, expires, err := p.checkedToken(plan, token)
	if err != nil {
		return ForgeAdded{}, guard(err)
	}
	out, err := withTimeout(p.core, storeTimeout, func(ctx context.Context, s *client.Session) (ForgeAdded, error) {
		prof, err := client.AddForgeProfile(ctx, s, plan, token, expires, id)
		if err != nil {
			return ForgeAdded{}, err
		}
		added := ForgeAdded{Notes: append(notes, "stored profile "+plan.Alias+", expires "+expires.Format("2006-01-02"))}
		if id == nil {
			added.Notes = append(added.Notes, "no git identity on the profile: sandboxes use the project's or yours")
		}
		registered := false
		if g := prof.GitForge; g != nil && g.Signing != nil {
			registered = p.registerKey(ctx, s, plan, token, g.Signing, &added)
			if id == nil {
				added.Notes = append(added.Notes, "signed commits show as verified only with a git identity on the profile")
			}
		}
		added.Profile = profileView(prof)
		if registered && added.Profile.Forge != nil {
			// The profile was read before the registration.
			added.Profile.Forge.SigningRegistered, added.Profile.Forge.SigningPage = true, ""
		}
		return added, nil
	})
	if err != nil {
		return ForgeAdded{}, withoutSecret(err, token)
	}
	scrub(&out, token)
	return out, nil
}

// forgeView is the forge half of a profile on the Auth profiles screen.
func forgeView(g *client.ForgeProfile, now time.Time) *ForgeView {
	if g == nil {
		return nil
	}
	left := g.ExpiresAt.Sub(now)
	v := &ForgeView{Host: g.Host, Forge: g.Forge, Owner: g.Owner, Username: g.Username, Repos: append([]string{}, g.Repos...),
		Permissions: append([]string{}, g.Permissions...), ExpiresAt: g.ExpiresAt, GitName: g.GitName, GitEmail: g.GitEmail,
		DaysLeft: max(0, int(left.Hours()/24)), Expired: left <= 0, ExpiresSoon: left > 0 && left < gitforge.ExpiryWarnDays*24*time.Hour}
	if k := g.Signing; k != nil {
		v.Signing, v.SigningFingerprint, v.SigningPublicKey, v.SigningRegistered = true, k.Fingerprint, k.PublicKey, k.KeyID != ""
		if !v.SigningRegistered {
			v.SigningPage = gitforge.SigningKeyURL(g.Forge, g.Host)
		}
	}
	return v
}

// forgeGrantQuestion words the confirmation of granting a git-forge
// profile to a project. It is an access-widening change that takes effect
// at once: the daemon stages the token into the project's running
// sandboxes, where everything that runs can use it. The repositories a
// profile lists are the ones Smith checked, not a limit of the token, and
// the question says so.
func forgeGrantQuestion(where, project string, prof *client.AuthProfile) Confirmation {
	reach := "It reaches whatever it was given on its forge; Smith knows no more about it."
	if g := prof.GitForge; g != nil {
		switch n := len(g.Repos); {
		case n == 0:
			reach = "It reaches whatever it was given on " + g.Host + ": Smith checked no repository."
		case n <= 6:
			reach = "Smith checked that it can push to " + strings.Join(g.Repos, ", ") + " on " + g.Host + "; it may reach more, as it was created on the forge."
		default:
			reach = fmt.Sprintf("Smith checked that it can push to %s and %d more on %s; it may reach more, as it was created on the forge.", strings.Join(g.Repos[:6], ", "), n-6, g.Host)
		}
		if len(g.Permissions) > 0 {
			reach += " It was asked for: " + strings.Join(g.Permissions, ", ") + "."
		}
	}
	return Confirmation{
		Title: "Grant the git-forge profile " + prof.Alias + " to the project " + project + "?",
		Message: "On " + where + ": the token of " + prof.Alias + " is staged into the sandboxes of " + project +
			", into the running ones at once, into paused ones when they are unpaused and into the others at their next start. Everything that runs in those sandboxes can then use it for git and gh. " +
			reach,
		Accept: "Grant the profile",
	}
}
