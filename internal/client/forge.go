package client

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/darkodemic/smith/internal/controlapi"
	"github.com/darkodemic/smith/internal/gitforge"
	"github.com/darkodemic/smith/internal/gitident"
	"github.com/darkodemic/smith/internal/gitsign"
	"github.com/darkodemic/smith/internal/ops"
)

// A git-forge profile (ADR-0015 Decision 2) is a forge token with what
// Smith knows about it. Adding one happens on the person's device, where
// the token is in hand for the only time: the forge's token page is shown
// with the form prefilled, the token is checked against the forge API as
// the person, and only then handed to the daemon. The daemon never returns
// it. This file holds that flow without a prompt and without printing; a
// front end shows the plan, takes the token and shows what each step said.

// ForgeAPI is the forge's REST API as the flow uses it: the checks of a
// token, the registration of a commit signing key and the kind of a GitHub
// resource owner. gitforge.HTTPVerifier is the real one.
type ForgeAPI = gitforge.Verifier

// aliasRE is the daemon's rule for a profile alias (auth.ValidAlias); the
// client does not link internal/auth, and a test holds the two equal.
var aliasRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,47}$`)

// ValidProfileAlias reports whether s can name an auth profile.
func ValidProfileAlias(s string) bool { return aliasRE.MatchString(s) }

// ForgeRequest is what the person says about the token they are about to
// create.
type ForgeRequest struct {
	Alias string
	// Host is "github", "gitlab" or the host name of a self-hosted forge.
	// Empty takes the one host the repositories share, else github.com.
	Host string
	// Forge is the forge kind of a self-hosted host (github, gitlab,
	// generic); empty derives it from the host.
	Forge string
	// Username is what git sends next to the token; empty takes the
	// forge's convention. A generic forge has none and needs it.
	Username string
	// Repos are the repositories the token must reach, as clone URLs. None
	// means the token is checked for authentication only.
	Repos []string
	// Days is the token's lifetime, 1 to gitforge.MaxExpiryDays; zero
	// takes gitforge.DefaultExpiryDays.
	Days int
	// AllowWorkflows asks GitHub for the permission to change
	// .github/workflows with a push.
	AllowWorkflows bool
	// NoSigning leaves the profile without a commit signing key.
	NoSigning bool
}

// ForgePlan is everything derived from a request before the token exists.
type ForgePlan struct {
	Alias    string
	Host     string
	Forge    string
	Username string
	// Owner is the GitHub resource owner, derived from the repositories to
	// prefill the form; empty without repositories.
	Owner       string
	Repos       []gitforge.Repo
	Days        int
	Permissions []string
	// URL is the forge's token page with the form prefilled; empty for a
	// generic forge, which has none.
	URL string
	// Signing says the profile gets a commit signing key; OwnerIsOrg that
	// the GitHub resource owner is an organisation, whose token cannot
	// register the key on the person's account.
	Signing    bool
	OwnerIsOrg bool
	// Instruction says what to do on the token page; Notes what the token
	// will and will not be able to do.
	Instruction string
	Notes       []string
	// WorkflowsIgnored says the request asked for the workflows permission
	// on a forge that has none, and OwnerNote that the resource owner could
	// not be classified, in the sentence that is also one of the Notes. A
	// front end with words of its own for the rest reads these two.
	WorkflowsIgnored bool
	OwnerNote        string
}

// Codes of the refusals a front end words in its own terms: a command
// names the flag where a form names the field. The message of each stays
// the neutral one.
const (
	// CodeForgeKind: the forge kind is none of github, gitlab, generic.
	CodeForgeKind = "FORGE_KIND_UNSUPPORTED"
	// CodeForgeUsernameNeeded: a generic forge was named without a username.
	CodeForgeUsernameNeeded = "FORGE_USERNAME_NEEDED"
	// CodeForgeUsername: the username cannot be one.
	CodeForgeUsername = "FORGE_USERNAME_INVALID"
	// CodeForgeRefused: the forge's answer about the token refuses it.
	// The cause of the error is what the forge said, without the lines of
	// the repositories that failed.
	CodeForgeRefused = "FORGE_REFUSED"
)

// PlanForge turns a request into a plan. It asks the forge one thing, and
// without a token: whether a GitHub resource owner is an organisation.
func PlanForge(ctx context.Context, api ForgeAPI, req ForgeRequest) (*ForgePlan, error) {
	if !ValidProfileAlias(strings.TrimSpace(req.Alias)) {
		return nil, ops.New(ops.CategoryInvalidInput, "profile alias must be lowercase letters, digits and '-', up to 48 characters")
	}
	remotes := make([]gitforge.Remote, 0, len(req.Repos))
	for _, raw := range req.Repos {
		if strings.TrimSpace(raw) == "" {
			continue
		}
		r, err := gitforge.ParseRemote(raw)
		if err != nil {
			return nil, ops.Newf(ops.CategoryInvalidInput, "%s", err.Error())
		}
		remotes = append(remotes, r)
	}
	host, err := forgeHost(req.Host, remotes)
	if err != nil {
		return nil, err
	}
	return PlanForgeOn(ctx, api, req, host, remotes)
}

// PlanForgeOn is PlanForge for a front end that found the host and the
// repositories itself, as the CLI does when it also reads them from the
// clones under a folder: host is the forge host as resolved, remotes what
// the token must reach, and the request's Host and Repos are not read.
func PlanForgeOn(ctx context.Context, api ForgeAPI, req ForgeRequest, host string, remotes []gitforge.Remote) (*ForgePlan, error) {
	invalid := func(format string, args ...any) *ops.Error {
		return ops.Newf(ops.CategoryInvalidInput, format, args...)
	}
	alias := strings.TrimSpace(req.Alias)
	if !ValidProfileAlias(alias) {
		return nil, invalid("profile alias must be lowercase letters, digits and '-', up to 48 characters")
	}
	forge := strings.TrimSpace(req.Forge)
	if forge == "" {
		forge = gitforge.DeriveForge(host)
	}
	if !gitforge.ValidForge(forge) {
		return nil, invalid("forge kind %q is not supported; use github, gitlab or generic", forge).WithCode(CodeForgeKind)
	}
	username := strings.TrimSpace(req.Username)
	if username == "" {
		username = gitforge.DefaultUsername(forge)
	}
	if username == "" {
		return nil, invalid("a generic forge needs a username: git sends it next to the token and no convention exists for %s", host).WithCode(CodeForgeUsernameNeeded)
	}
	if !gitforge.ValidUsername(username) {
		return nil, invalid("username %q is not valid", username).WithCode(CodeForgeUsername)
	}
	days := req.Days
	if days == 0 {
		days = gitforge.DefaultExpiryDays
	}
	if days < 1 || days > gitforge.MaxExpiryDays {
		return nil, invalid("a token lifetime of %d days is out of range; forges accept 1 to %d days, and a git token must expire so that Smith can warn before it does", req.Days, gitforge.MaxExpiryDays)
	}
	list := gitforge.ReposOn(remotes, host)
	owner := ""
	if len(list) > 0 {
		o, err := gitforge.SingleOwner(list)
		switch {
		case err != nil && forge == gitforge.ForgeGitHub:
			return nil, invalid("%s", err.Error())
		case err == nil:
			owner = o
		}
	}
	p := &ForgePlan{Alias: alias, Host: host, Forge: forge, Username: username, Owner: owner, Repos: list, Days: days,
		Signing: !req.NoSigning && gitforge.SigningSupported(forge)}
	allow := req.AllowWorkflows
	if allow && forge != gitforge.ForgeGitHub {
		p.Notes = append(p.Notes, fmt.Sprintf("the workflows permission has no effect on a %s forge (no scope narrows CI configuration there); none is recorded", forge))
		p.WorkflowsIgnored = true
		allow = false
	}
	p.Permissions = gitforge.DefaultPermissions(forge, allow)
	if p.Signing && forge == gitforge.ForgeGitHub && owner != "" {
		// The account permission exists only on a token the person owns. An
		// owner that cannot be classified counts as an organisation: the
		// manual step is then one note too many rather than a refusal.
		org, err := api.OwnerIsOrg(ctx, host, owner)
		if err != nil {
			p.OwnerNote = ownerNote(owner, err)
			p.Notes = append(p.Notes, p.OwnerNote)
			org = true
		}
		p.OwnerIsOrg = org
	}
	if p.Signing && forge == gitforge.ForgeGitHub && !p.OwnerIsOrg {
		p.Permissions = gitforge.WithSigningPermission(forge, p.Permissions)
	}
	if len(list) == 0 {
		p.Notes = append(p.Notes, noReposNote(forge))
	}
	switch forge {
	case gitforge.ForgeGitHub:
		p.URL = gitforge.GitHubTemplateURL(host, alias, owner, list, days, p.Permissions)
		if n := len(list); n > 0 {
			p.Instruction = fmt.Sprintf("Create the token on the page and tick the %d %s under \"Only select repositories\".", n, countWord(n, "repository", "repositories"))
		} else {
			p.Instruction = "Create the token on the page and choose the repositories it may reach; the form defaults to \"All repositories\", and the resource owner defaults to your account."
		}
		if allow {
			p.Notes = append(p.Notes, "Workflows is set to write: a push may change .github/workflows")
		}
		switch {
		case p.Signing && p.OwnerIsOrg:
			p.Notes = append(p.Notes, "the profile's commit signing key cannot be registered by a token owned by "+owner+"; you add it once by hand after the profile is stored")
		case p.Signing:
			p.Notes = append(p.Notes, "SSH signing keys is set to write: the token registers the profile's commit signing key on your account")
		}
	case gitforge.ForgeGitLab:
		p.URL = gitforge.GitLabTemplateURL(host, alias, list)
		p.Instruction = fmt.Sprintf("Create a personal access token on the page with the %s scopes (the form is prefilled).", strings.Join(gitforge.GitLabScopes, " and "))
		p.Notes = append(p.Notes, "a fine-grained GitLab token has no prefilled form: if you prefer one, grant Code: Download and Code: Push on "+reposOrAll(list))
	default:
		p.Instruction = fmt.Sprintf("Create a token on %s for the user %q with push access to %s. Smith cannot verify a token on a generic forge.", host, username, reposOrAll(list))
	}
	return p, nil
}

// ownerNote says that a GitHub resource owner could not be classified.
func ownerNote(owner string, err error) string {
	return fmt.Sprintf("could not tell whether %s is a user or an organisation (%v); the signing key is added by hand", owner, err)
}

// forgeHost picks the forge host: the one named (with the github and
// gitlab shorthands), else the one host the repositories share, else
// github.com. A profile covers one host.
func forgeHost(named string, remotes []gitforge.Remote) (string, error) {
	if strings.TrimSpace(named) != "" {
		host, err := gitforge.ResolveHost(named)
		if err != nil {
			return "", ops.Newf(ops.CategoryInvalidInput, "%s", err.Error())
		}
		for _, r := range remotes {
			if r.Host != host {
				return "", ops.Newf(ops.CategoryInvalidInput, "the repository %s is on %s, not on %s", r.HTTPSURL(), r.Host, host).
					WithRemediation("a profile covers one forge host; create one profile per host")
			}
		}
		return host, nil
	}
	hosts := gitforge.HostsOf(remotes)
	switch len(hosts) {
	case 0:
		return gitforge.HostGitHub, nil
	case 1:
		return hosts[0], nil
	}
	return "", ops.Newf(ops.CategoryInvalidInput, "the repositories are on several hosts (%s) and a profile covers one", strings.Join(hosts, ", ")).
		WithRemediation("choose one host, and create one profile per host")
}

// noReposNote states what a profile without a repository list means: only
// that the token authenticates is checked, and its scope is whatever was
// chosen on the forge.
func noReposNote(forge string) string {
	switch forge {
	case gitforge.ForgeGitHub:
		return "no repositories given: Smith checks only that the token authenticates. Its scope is what you choose on the form; the default there, \"All repositories\", covers every repository of the account (or of the organisation chosen as resource owner)"
	case gitforge.ForgeGitLab:
		return "no repositories given: Smith checks only that the token authenticates. A GitLab personal access token reaches every project of the account within its scopes"
	}
	return "no repositories given: Smith cannot verify anything on a generic forge. The token reaches whatever the forge granted it"
}

func reposOrAll(list []gitforge.Repo) string {
	if len(list) == 0 {
		return "the repositories the sandbox needs"
	}
	return strings.Join(gitforge.RepoStrings(list), ", ")
}

func countWord(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

// ForgeCheck is what the forge said about a token that was not refused.
type ForgeCheck struct {
	// Summary is the outcome in one sentence.
	Summary string
	// Lines are the details: one per repository, or what the forge
	// reported about the token.
	Lines []string
	// Warnings are findings that do not refuse the token.
	Warnings []string
	// ExpiresAt is the expiry the forge reported, zero when it reported
	// none.
	ExpiresAt time.Time
	// Unverified is why the forge could not be asked beyond whether the
	// token authenticates; the first of the Warnings then says so.
	Unverified string
}

// CheckForgeToken checks the token as the person. With repositories every
// one must allow a push, or the token is refused naming the repository.
// Without repositories the check is best effort: a rejected token is
// refused, an unexpected answer warns. A generic forge cannot be asked.
// The token goes into the requests to the forge and nowhere else.
func CheckForgeToken(ctx context.Context, api ForgeAPI, p *ForgePlan, token string) (*ForgeCheck, error) {
	if strings.TrimSpace(token) == "" {
		return nil, ops.New(ops.CategoryInvalidInput, "the token is empty")
	}
	refuse := func(cause error, said, remediation string) error {
		// Worded without "token:" on purpose: a front end that removes
		// secret shapes from an error text reads "token: VALUE" as one.
		return ops.Wrap(ops.CategoryPrecondition, cause, "the token was not stored: "+said).WithRemediation(remediation).WithCode(CodeForgeRefused)
	}
	out := &ForgeCheck{}
	if n := len(p.Repos); n > 0 {
		lines, err := gitforge.VerifyAll(ctx, api, p.Forge, p.Host, token, p.Repos)
		if errors.Is(err, gitforge.ErrVerifyUnsupported) {
			out.Warnings = append(out.Warnings, "push verification is not available for a generic forge; the token is stored unverified")
			return out, nil
		}
		out.Lines = lines
		if err != nil {
			// The refusal carries the lines of the repositories that failed:
			// a front end that shows only the error still says which ones.
			var failed []string
			for _, l := range lines {
				if strings.Contains(l, "FAILED") {
					failed = append(failed, l)
				}
			}
			return out, refuse(err, err.Error()+" ("+strings.Join(failed, "; ")+")", "create the token again with every listed repository selected and Contents set to write")
		}
		out.Summary = fmt.Sprintf("the token can push to the %d %s on %s", n, countWord(n, "repository", "repositories"), p.Host)
		return out, nil
	}
	info, err := api.VerifyToken(ctx, gitforge.TokenRequest{Forge: p.Forge, Host: p.Host, Token: token})
	switch {
	case errors.Is(err, gitforge.ErrVerifyUnsupported):
		out.Warnings = append(out.Warnings, "nothing was verified: a generic forge has no API to ask and no repositories were given; the token is stored as pasted")
		return out, nil
	case errors.Is(err, gitforge.ErrTokenRejected):
		return out, refuse(err, err.Error(), "paste the token exactly as the forge showed it, or create a new one")
	case err != nil:
		return out, refuse(err, err.Error(), "")
	}
	if info.Unverified != "" {
		out.Unverified = info.Unverified
		out.Warnings = append(out.Warnings, fmt.Sprintf("the token could not be verified beyond authentication (%s); it is stored anyway", info.Unverified))
		return out, nil
	}
	switch p.Forge {
	case gitforge.ForgeGitHub:
		out.Summary = "token verified: it authenticates as " + info.Login
		out.Lines = append(out.Lines, "no repository was checked")
		if !info.ExpiresAt.IsZero() {
			out.Lines = append(out.Lines, "GitHub reports the token expires on "+info.ExpiresAt.Format("2006-01-02 15:04 UTC"))
		} else if info.ExpiresRaw != "" {
			out.Lines = append(out.Lines, fmt.Sprintf("GitHub reports the token expiry as %q", info.ExpiresRaw))
		}
	case gitforge.ForgeGitLab:
		active := "unknown"
		if info.Active != nil {
			active = fmt.Sprint(*info.Active)
		}
		expires := "none"
		if !info.ExpiresAt.IsZero() {
			expires = info.ExpiresAt.Format("2006-01-02")
		} else if info.ExpiresRaw != "" {
			expires = info.ExpiresRaw
		}
		out.Summary = fmt.Sprintf("token verified: active=%s, scopes %s, expires_at %s", active, strings.Join(info.Scopes, ","), expires)
		out.Lines = append(out.Lines, "no project was checked")
	default:
		out.Summary = "the token works with " + p.Host
	}
	out.Warnings = append(out.Warnings, info.Warnings...)
	out.ExpiresAt = info.ExpiresAt
	return out, nil
}

// ForgeExpiry picks the expiry to store: the one the forge reported when
// it is within the range the daemon accepts, else now plus the planned
// days. The note says so when the two differ, empty otherwise.
func ForgeExpiry(now time.Time, days int, reported time.Time) (expires time.Time, note string) {
	return ForgeExpiryNamed(now, days, reported, fmt.Sprintf("%d days", days))
}

// ForgeExpiryNamed is ForgeExpiry with the planned lifetime called as the
// front end calls it in the note: a command names its flag and the value.
func ForgeExpiryNamed(now time.Time, days int, reported time.Time, planName string) (expires time.Time, note string) {
	planned := gitforge.ExpiresAt(now, days)
	if reported.IsZero() {
		return planned, ""
	}
	reported = reported.UTC().Truncate(time.Second)
	if !reported.After(now) || reported.After(now.Add(time.Duration(gitforge.MaxExpiryDays)*24*time.Hour)) {
		return planned, fmt.Sprintf("the expiry the forge reported (%s) is outside the 1-%d day range Smith stores; keeping %s (%s)",
			reported.Format("2006-01-02"), gitforge.MaxExpiryDays, planName, planned.Format("2006-01-02"))
	}
	if reported.Format("2006-01-02") != planned.Format("2006-01-02") {
		note = fmt.Sprintf("using the expiry the forge reported (%s) as the profile expiry instead of %s (%s)", reported.Format("2006-01-02"), planName, planned.Format("2006-01-02"))
	}
	return reported, note
}

// ForgeAddParams is the daemon's request that stores a checked token as
// the git-forge profile of a plan, for a front end that reads the answer
// into a type of its own.
func ForgeAddParams(p *ForgePlan, token string, expires time.Time, id *gitident.Identity) controlapi.AuthAddParams {
	params := controlapi.AuthAddParams{Alias: p.Alias, Kind: TypeGitForge, Secret: token,
		GitForge: &controlapi.GitForgeParams{Host: p.Host, Forge: p.Forge, Owner: p.Owner, Username: p.Username, Repos: gitforge.RepoStrings(p.Repos),
			Permissions: p.Permissions, ExpiresAt: expires, NoSigning: !p.Signing}}
	if id != nil {
		params.GitForge.GitName, params.GitForge.GitEmail = id.Name, id.Email
	}
	return params
}

// AddForgeProfile stores a checked token as a git-forge profile. id is the
// identity the sandbox's commits carry in repositories on the profile's
// host, nil for none. The result is the profile's metadata; the token is
// not in it.
func AddForgeProfile(ctx context.Context, s *Session, p *ForgePlan, token string, expires time.Time, id *gitident.Identity) (*AuthProfile, error) {
	var out AuthProfile
	if err := AddProfileInto(ctx, s, ForgeAddParams(p, token, expires, id), &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ForgeKeyOutcome says what became of a profile's commit signing key.
type ForgeKeyOutcome struct {
	// Registered is true when the key is on the forge account and the
	// daemon has a record of it.
	Registered bool
	// Text says what happened, in one sentence.
	Text string
	// ManualStep says where the person adds the key by hand when it was
	// not registered, with ManualURL the account page for it (empty for a
	// generic forge) and PublicKey the line to paste. All empty when
	// nothing is left to do.
	ManualStep string
	ManualURL  string
	PublicKey  string
}

// RegisterForgeKey registers the signing key of a stored profile on the
// forge account with the token in hand, and records the registration with
// the daemon. Any outcome short of a registration ends in the manual step:
// the key exists and commits sign with it; "Verified" on the forge waits
// for the key to be on the account. It returns no error: the profile is
// stored either way, and the outcome says what is left to do.
func RegisterForgeKey(ctx context.Context, s *Session, api ForgeAPI, p *ForgePlan, token string, key *ForgeSigningKey) ForgeKeyOutcome {
	title := gitsign.Comment(p.Alias)
	out := ForgeKeyOutcome{}
	switch {
	case gitforge.CanRegisterSigningKey(p.Forge, p.OwnerIsOrg, p.Permissions):
		reg, err := api.RegisterSigningKey(ctx, gitforge.RegisterRequest{Forge: p.Forge, Host: p.Host, Token: token, Title: title, PublicKey: key.PublicKey})
		switch {
		case err == nil:
			err := s.Call(ctx, controlapi.MethodAuthSet, controlapi.AuthSetParams{Alias: p.Alias, SigningKeyID: reg.ID}, nil, nil, readTimeout)
			if err != nil {
				out.Text = fmt.Sprintf("signing key %s is on %s as %q, but recording that failed: %v", key.Fingerprint, p.Host, title, err)
				return out
			}
			out.Registered = true
			out.Text = fmt.Sprintf("signing key %s registered on %s as %q", key.Fingerprint, p.Host, title)
			return out
		case errors.Is(err, gitforge.ErrSigningKeyExists):
			out.Text = "the signing key is already on an account at " + p.Host + "; commits sign with it, but Smith has no record of the registration"
			return out
		case errors.Is(err, gitforge.ErrSigningKeyForbidden):
			out.Text = "the token may not add signing keys to the account: " + err.Error()
		default:
			out.Text = "could not register the signing key: " + err.Error()
		}
	case p.Forge == gitforge.ForgeGitHub && p.OwnerIsOrg:
		out.Text = "signing key " + key.Fingerprint + " made; a token owned by an organisation cannot register it on your account"
	case p.Forge == gitforge.ForgeGitHub:
		out.Text = "signing key " + key.Fingerprint + " made; the token was requested without the SSH signing keys permission"
	default:
		out.Text = "signing key " + key.Fingerprint + " made"
	}
	out.ManualURL, out.PublicKey = gitforge.SigningKeyURL(p.Forge, p.Host), key.PublicKey
	switch p.Forge {
	case gitforge.ForgeGitHub:
		out.ManualStep = "add it once on the account page as a Signing Key, so that the sandbox's commits show as verified"
	case gitforge.ForgeGitLab:
		out.ManualStep = "add it once on the account page with usage type Signing, so that the sandbox's commits show as verified"
	default:
		out.ManualStep = "add it to the account the token belongs to, as a signing key"
	}
	return out
}
