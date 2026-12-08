package services

import (
	"context"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/darkodemic/smith/internal/client"
	"github.com/darkodemic/smith/internal/gitforge"
	"github.com/darkodemic/smith/internal/hostname"
	"github.com/darkodemic/smith/internal/ops"
)

// The upkeep of a profile that exists: its checks, a new name, a new
// credential, the settings of its kind and the routes of a gateway. The
// same rules hold as for adding one: a credential goes in and never comes
// back, and a change that sends a stored credential somewhere new, or
// takes something away for good, is confirmed outside the page.

// upkeepTimeout bounds a change of a profile: the daemon may rewrite the
// credential in running sandboxes before it answers.
const upkeepTimeout = time.Minute

// changed turns the daemon's answer to a change into what the window
// shows.
func changed(c *client.ProfileChange, previous string) ProfileChanged {
	out := ProfileChanged{Profile: profileView(&c.Profile), Notes: []string{}}
	if n := len(c.ActiveExecutions); n > 0 {
		out.Notes = append(out.Notes, fmt.Sprintf("%d running %s still %s %s", n, countOf(n, "agent", "agents"), countOf(n, "uses", "use"), previous))
	}
	if len(c.RestagedSandboxes) > 0 {
		out.Notes = append(out.Notes, "updated the git credential and identity in running sandboxes: "+strings.Join(c.RestagedSandboxes, ", "))
	}
	for _, e := range c.RestageErrors {
		out.Notes = append(out.Notes, "git credential and identity not updated: "+e)
	}
	return out
}

// Check runs the checks of a profile on the workstation. With probe the
// daemon also asks a gateway route once for its model list with the
// profile's key: the one call that leaves the workstation, to the address
// the route already names.
func (p *Profiles) Check(alias string, probe bool) ([]ProfileCheckRow, error) {
	return withTimeout(p.core, upkeepTimeout, func(ctx context.Context, s *client.Session) ([]ProfileCheckRow, error) {
		checks, err := client.CheckProfile(ctx, s, alias, probe)
		if err != nil {
			return nil, err
		}
		out := make([]ProfileCheckRow, 0, len(checks))
		for _, c := range checks {
			out = append(out, ProfileCheckRow{Check: c.Check, Status: c.Status, Detail: c.Detail})
		}
		return out, nil
	})
}

// Rename gives a profile a new alias, after a confirmation in a native
// dialog. It returns false when the person declined.
//
// A rename destroys nothing, and is asked about all the same: every other
// question of this application names a profile by its alias and acts on
// that alias after the answer. A rename the page could make on its own
// would let it point the alias of an open question, or of a call on its
// way, at another profile. Asked about, it needs the person, and it cannot
// run while another question is open: one is asked at a time.
func (p *Profiles) Rename(alias, newAlias string) (bool, error) {
	newAlias = strings.TrimSpace(newAlias)
	if !client.ValidProfileAlias(newAlias) {
		return false, fail(ops.New(ops.CategoryInvalidInput, "profile alias must be lowercase letters, digits and '-', up to 48 characters"))
	}
	if newAlias == alias {
		return false, fail(ops.New(ops.CategoryInvalidInput, "that is the alias the profile has"))
	}
	if err := p.loginHolds(alias, newAlias); err != nil {
		return false, fail(err)
	}
	return confirmed(p.core, p.confirm, func(where string) Confirmation {
		return Confirmation{
			Title: "Rename the auth profile " + alias + " to " + newAlias + "?",
			Message: "On " + where + ": grants and sandboxes follow the profile to its new name. What names " + alias +
				" in words does not: a project's approved repository configuration, and commands and scripts that use the alias.",
			Accept: "Rename to " + newAlias,
		}
	}, func(ctx context.Context, s *client.Session) error {
		_, err := client.RenameProfile(ctx, s, alias, newAlias)
		return err
	})
}

// ReplaceSecret gives a key or setup-token profile a new credential.
// Running agents keep the previous one until they are restarted. The
// secret is passed on and not kept.
//
// A git-forge profile is refused here: its token is checked against the
// forge first (RenewForge). So is a login: it is not a text a person can
// paste, and is replaced by signing in again.
//
// A new credential can be of another account: every agent that starts
// under the profile from then on runs under it, and its conversations go
// there (operator's decision, 30 November 2026). So the replacement is
// confirmed in a native dialog that names what runs under the profile; the
// profile is read again after the answer, and one that is not the profile
// the question was about, or that reaches more than it said, keeps its
// credential. A declined replacement returns the profile as it is, with a
// note.
func (p *Profiles) ReplaceSecret(alias, secret string) (ProfileChanged, error) {
	secret = strings.TrimSpace(secret)
	if secret == "" {
		return ProfileChanged{}, fail(ops.New(ops.CategoryInvalidInput, "the credential is empty"))
	}
	var asked *client.AuthProfile
	var out ProfileChanged
	ok, err := confirmedWithin(p.core, p.confirm, upkeepTimeout, func(ctx context.Context, s *client.Session, where string) (Confirmation, error) {
		prof, err := replaceable(ctx, s, alias)
		if err != nil {
			return Confirmation{}, err
		}
		asked = prof
		return replaceQuestion(where, prof), nil
	}, func(ctx context.Context, s *client.Session) error {
		// Under the hold of defaults: the question named the agents the
		// profile is the default of.
		p.core.defaults.Lock()
		defer p.core.defaults.Unlock()
		now, err := replaceable(ctx, s, alias)
		if err != nil {
			return err
		}
		if !sameReach(asked, now) {
			return ops.Newf(ops.CategoryConflict, "the profile %s changed while the question was open; its credential was kept", alias).
				WithRemediation("look at the profile again and repeat the replacement")
		}
		change, err := client.ImportProfileSecret(ctx, s.Scoped("import"), alias, secret, nil)
		if err != nil {
			return err
		}
		out = changed(change, "the previous credential until it is restarted")
		return nil
	})
	if err != nil {
		return ProfileChanged{}, withoutSecret(err, secret)
	}
	if !ok {
		out = ProfileChanged{Profile: profileView(asked), Notes: []string{"the credential was kept"}}
	}
	clean(&out)
	scrub(&out, secret)
	return out, nil
}

// replaceable reads a profile whose credential the person can replace by
// pasting one: not a git-forge profile, whose token is checked against the
// forge first (RenewForge), and not a login, which is replaced by signing
// in again.
func replaceable(ctx context.Context, s *client.Session, alias string) (*client.AuthProfile, error) {
	prof, err := client.InspectProfile(ctx, s, alias)
	if err != nil {
		return nil, err
	}
	switch {
	case prof.Type == client.TypeGitForge:
		return nil, ops.New(ops.CategoryInvalidInput, "the token of a git-forge profile is replaced with its own form, which checks it against the forge first")
	case prof.Credential == client.CredentialLogin || prof.Credential == client.CredentialCodexLogin:
		return nil, ops.Newf(ops.CategoryUnsupported, "%s holds a login, which is replaced by signing in again", alias).
			WithRemediation("sign in again from the profile's row")
	}
	return prof, nil
}

// replaceQuestion asks about a new credential for prof: what runs under the
// profile, where its key is sent, and that another account takes their
// conversations.
func replaceQuestion(where string, prof *client.AuthProfile) Confirmation {
	account := ""
	if prof.AccountLabel != "" {
		account = ", labelled " + strconv.Quote(prof.AccountLabel)
	}
	msg := "On " + where + ": the credential of " + prof.Alias + " (" + prof.Kind + account + ") is replaced with the one you pasted."
	var uses []string
	if n := prof.BoundSandboxes; n > 0 {
		uses = append(uses, sandboxWords(n)+" "+countOf(n, "is", "are")+" bound to it")
	}
	if n := prof.Grants; n > 0 {
		uses = append(uses, fmt.Sprintf("it has %d %s in projects", n, countOf(n, "grant", "grants")))
	}
	if len(prof.Default) > 0 {
		uses = append(uses, "it is the default of "+strings.Join(prof.Default, ", "))
	}
	if len(uses) > 0 {
		msg += " " + upperFirst(strings.Join(uses, "; ")) + "."
	}
	msg += " Every agent that starts under it from now on uses the new credential: if it belongs to another account, their conversations go to that account. Running agents keep the previous one until they are restarted."
	var addresses []string
	for _, r := range prof.Routes {
		if r != nil && r.BaseURL != "" {
			addresses = append(addresses, r.BaseURL)
		}
	}
	if len(addresses) > 0 {
		msg += " The new credential is sent to " + strings.Join(addresses, ", ") + "."
	}
	return Confirmation{Title: "Replace the credential of " + prof.Alias + "?", Message: msg, Accept: "Replace the credential"}
}

// sameReach reports whether a profile read after an answer is the one the
// question was about and reaches no more than it said: the same profile,
// no more sandboxes, grants or defaults, and the same routes.
func sameReach(asked, now *client.AuthProfile) bool {
	if asked.ID != now.ID || asked.Kind != now.Kind || asked.AccountLabel != now.AccountLabel || asked.Enabled != now.Enabled ||
		now.BoundSandboxes > asked.BoundSandboxes || now.Grants > asked.Grants {
		return false
	}
	for _, d := range now.Default {
		if !slices.Contains(asked.Default, d) {
			return false
		}
	}
	if len(asked.Routes) != len(now.Routes) {
		return false
	}
	for i := range now.Routes {
		a, b := asked.Routes[i], now.Routes[i]
		if (a == nil) != (b == nil) || (a != nil && (a.BaseURL != b.BaseURL || a.Protocol != b.Protocol)) {
			return false
		}
	}
	return true
}

// upperFirst makes the first letter of a sentence a capital.
func upperFirst(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

// SetRotation takes a login profile into or out of account rotation.
func (p *Profiles) SetRotation(alias string, on bool) (ProfileChanged, error) {
	return withTimeout(p.core, upkeepTimeout, func(ctx context.Context, s *client.Session) (ProfileChanged, error) {
		change, err := client.SetProfileRotation(ctx, s, alias, on)
		if err != nil {
			return ProfileChanged{}, err
		}
		return changed(change, "the setting it started with"), nil
	})
}

// SetForgeIdentity sets the identity the sandbox's commits carry in
// repositories on the forge of a git-forge profile; both fields empty
// remove it. Running sandboxes get the change at once.
func (p *Profiles) SetForgeIdentity(alias, name, email string) (ProfileChanged, error) {
	id, err := forgeIdentity(name, email)
	if err != nil {
		return ProfileChanged{}, fail(err)
	}
	return withTimeout(p.core, upkeepTimeout, func(ctx context.Context, s *client.Session) (ProfileChanged, error) {
		change, err := client.SetProfileGitIdentity(ctx, s, alias, id)
		if err != nil {
			return ProfileChanged{}, err
		}
		return changed(change, "the previous identity"), nil
	})
}

// SetForgeSigning makes or removes the commit signing key of a git-forge
// profile.
//
// A new key is made by the daemon, which calls no forge: the outcome
// carries the public line and the account page, for the person to add it
// by hand (or a new token registers it, RenewForge). Removing the key
// deletes it for good and running sandboxes stop signing at once, so that
// is confirmed in a native dialog; when the person declined, the outcome
// carries no profile and its note says that the key was kept.
func (p *Profiles) SetForgeSigning(alias string, on bool) (ForgeAdded, error) {
	var out ForgeAdded
	set := func(ctx context.Context, s *client.Session) error {
		// The daemon writes the key into running sandboxes, or takes it
		// out of them, before it answers: more time than a read gets.
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), upkeepTimeout)
		defer cancel()
		change, err := client.SetProfileSigning(ctx, s, alias, on)
		if err != nil {
			return err
		}
		c := changed(change, "the previous key")
		out = ForgeAdded{Profile: c.Profile, Notes: c.Notes}
		g := change.Profile.GitForge
		switch {
		case on && g != nil && g.Signing != nil:
			out.Notes = append([]string{alias + " signs commits with the SSH key " + g.Signing.Fingerprint}, out.Notes...)
			out.SigningPage, out.SigningPublicKey = gitforge.SigningKeyURL(g.Forge, g.Host), g.Signing.PublicKey
			out.SigningStep = "add it to the forge account as a signing key, so that the sandbox's commits show as verified; a new token for the profile registers it when it may"
		case !on:
			out.Notes = append([]string{alias + " no longer signs commits"}, out.Notes...)
			if g != nil {
				if page := gitforge.SigningKeyURL(g.Forge, g.Host); page != "" {
					out.Notes = append(out.Notes, "the old key is still on the forge account if it was added there; remove it at "+page)
				}
			}
		}
		return nil
	}
	if on {
		if err := done(p.core, set); err != nil {
			return ForgeAdded{}, err
		}
		clean(&out)
		return out, nil
	}
	ok, err := confirmed(p.core, p.confirm, func(where string) Confirmation {
		return Confirmation{
			Title:   "Remove the commit signing key of " + alias + "?",
			Message: "On " + where + ": the key is deleted. Sandboxes that use " + alias + " stop signing their commits, the running ones at once. A key made later is a new one and has to be added to the forge account again.",
			Accept:  "Remove the key",
		}
	}, set)
	if err != nil {
		return ForgeAdded{}, err
	}
	if !ok {
		return ForgeAdded{Notes: []string{"the signing key of " + alias + " was kept: the confirmation was declined"}}, nil
	}
	clean(&out)
	return out, nil
}

// Protocols lists the protocols a gateway profile can have a route for.
func (p *Profiles) Protocols() []RouteProtocol {
	return []RouteProtocol{
		{Protocol: client.ProtocolAnthropicMessages, Agent: "claude", Label: "Claude Code (Anthropic Messages)", Roles: client.RouteRoles(client.ProtocolAnthropicMessages)},
		{Protocol: client.ProtocolOpenAIResponses, Agent: "codex", Label: "Codex (OpenAI Responses)", Roles: client.RouteRoles(client.ProtocolOpenAIResponses)},
	}
}

// gatewayAddress reads the base address of a gateway the way it is asked
// about and stored: https, a plain host name, nothing a person would not
// see in the question. host is what the question shows.
func gatewayAddress(raw string) (address, host string, err error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", "", ops.New(ops.CategoryInvalidInput, "a route needs the base address of the gateway")
	}
	u, perr := url.Parse(raw)
	switch {
	case perr != nil || u.Host == "":
		return "", "", ops.Newf(ops.CategoryInvalidInput, "%q is not an address; write it as https://HOST", raw)
	case u.Scheme != "https":
		return "", "", ops.New(ops.CategoryInvalidInput, "the base address of a gateway is https")
	case u.User != nil:
		return "", "", ops.New(ops.CategoryInvalidInput, "the base address of a gateway carries no user name or password; the key is the credential")
	case u.RawQuery != "" || u.Fragment != "":
		return "", "", ops.New(ops.CategoryInvalidInput, "the base address of a gateway has no query and no fragment")
	}
	// A name with letters outside ASCII can read exactly like another one.
	// It is refused as typed; its xn-- form says what it is.
	if herr := hostname.Validate(hostname.Normalize(u.Hostname())); herr != nil {
		return "", "", ops.Newf(ops.CategoryInvalidInput, "the host of the address is not a plain host name (%v); write an international name in its xn-- form", herr)
	}
	return strings.TrimRight(raw, "/"), u.Host, nil
}

// sameAddress compares two base addresses as a person would.
func sameAddress(a, b string) bool {
	return strings.TrimRight(strings.TrimSpace(a), "/") == strings.TrimRight(strings.TrimSpace(b), "/")
}

// keyGoesTo words the confirmation of a route that sends the key of a
// profile to an address it was not sent to before.
func keyGoesTo(where, alias, protocol, address, host string) Confirmation {
	agent := "Codex"
	if protocol == client.ProtocolAnthropicMessages {
		agent = "Claude Code"
	}
	return Confirmation{
		Title: "Send the key of " + alias + " to " + host + "?",
		Message: "On " + where + ": " + agent + " in sandboxes that use " + alias + " will send its requests, with the stored key, to " + address +
			". Agents that run keep the address they started with. A check of the profile that asks the gateway sends the key there from the workstation. Agree only if that is the gateway the key belongs to.",
		Accept: "Use this address",
	}
}

// formModels reads the model of every role from a form.
func formModels(in RouteInput) map[string]string {
	models := map[string]string{}
	for _, m := range in.Models {
		if model := strings.TrimSpace(m.Model); model != "" {
			models[m.Role] = model
		}
	}
	return models
}

// AddRoute gives a gateway profile a route for one more protocol, so that
// its key serves another agent. The key is then sent to the route's
// address, which is confirmed in a native dialog. A declined question
// returns the profile as it is.
func (p *Profiles) AddRoute(in RouteInput) (ProfileView, error) {
	return p.route(in, true)
}

// SetRoute changes a route of a gateway profile. Only what differs from
// the route as the daemon has it is sent: the daemon reads every model map
// it is handed as a change the projects have to approve again, and an
// address it is handed as the address to use.
//
// A change of the address sends the stored key somewhere new and is
// confirmed in a native dialog. Without that question no address is sent
// at all, so that a save of models can never move a key, whatever happened
// to the profile between the read and the save.
func (p *Profiles) SetRoute(in RouteInput) (ProfileView, error) {
	return p.route(in, false)
}

func (p *Profiles) route(in RouteInput, add bool) (ProfileView, error) {
	// The address is checked before anyone is asked about it.
	address, host, err := gatewayAddress(in.BaseURL)
	if err != nil {
		return ProfileView{}, fail(err)
	}
	claude := in.Protocol == client.ProtocolAnthropicMessages
	if !claude && in.Protocol != client.ProtocolOpenAIResponses {
		return ProfileView{}, fail(ops.Newf(ops.CategoryInvalidInput, "%q is no protocol of a route", in.Protocol))
	}
	octx, cancel := context.WithTimeout(context.Background(), callTimeout)
	defer cancel()
	name, s, err := p.core.openNamed(octx)
	if err != nil {
		return ProfileView{}, fail(err)
	}
	defer s.Close()
	prof, err := client.InspectProfile(octx, s, in.Alias)
	if err != nil {
		return ProfileView{}, fail(err)
	}
	var have *client.AuthRoute
	for _, r := range prof.Routes {
		if r != nil && r.Protocol == in.Protocol {
			have = r
		}
	}
	switch {
	case add && have != nil:
		return ProfileView{}, fail(ops.Newf(ops.CategoryConflict, "%s already has a route for %s", in.Alias, in.Protocol))
	case !add && have == nil:
		return ProfileView{}, fail(ops.Newf(ops.CategoryNotFound, "%s has no route for %s", in.Alias, in.Protocol))
	}

	r := client.ProfileRoute{Protocol: in.Protocol}
	moved := true
	if add {
		upstream := strings.TrimSpace(in.Upstream)
		r.BaseURL, r.Models = &address, formModels(in)
		if claude {
			betas := in.DisableBetas
			r.Upstream, r.DisableExperimentalBetas = &upstream, &betas
		}
	} else {
		moved = !sameAddress(address, have.BaseURL)
		if moved {
			r.BaseURL = &address
		}
		// The roles of the form over the map the route has: an entry the
		// form does not show stays.
		merged := map[string]string{}
		for role, model := range have.Models {
			merged[role] = model
		}
		for role, model := range formModels(in) {
			merged[role] = model
		}
		if !maps.Equal(merged, have.Models) {
			r.Models = merged
		}
		if claude {
			if upstream := strings.TrimSpace(in.Upstream); upstream != have.UpstreamDeclared {
				r.Upstream = &upstream
			}
			if betas := in.DisableBetas; betas != have.DisableExperimentalBetas {
				r.DisableExperimentalBetas = &betas
			}
		}
		if !moved && r.Models == nil && r.Upstream == nil && r.DisableExperimentalBetas == nil {
			return ProfileView{}, fail(ops.New(ops.CategoryInvalidInput, "nothing was changed"))
		}
	}

	// A new route makes the profile the default of the route's agent when
	// that agent has none at the moment it is stored (the daemon's rule,
	// auth.RouteAdd). Which profile is the default is read here, said in
	// the question, and read again under the hold of defaults before the
	// write: a default cleared meanwhile, which asks nothing, would make
	// this profile the default under a question that did not say so.
	agent := "codex"
	if claude {
		agent = "claude"
	}
	defaultOf := func(ctx context.Context) (string, error) {
		list, err := client.ListProfiles(ctx, s)
		if err != nil {
			return "", err
		}
		for i := range list {
			if slices.Contains(list[i].Default, agent) {
				return list[i].Alias, nil
			}
		}
		return "", nil
	}
	current := ""
	if add {
		if current, err = defaultOf(octx); err != nil {
			return ProfileView{}, fail(err)
		}
	}
	ctx := octx
	if moved {
		s.Release()
		q := keyGoesTo(whereOf(name), in.Alias, in.Protocol, address, host)
		if add {
			if current == "" {
				q.Message += " " + agent + " has no default profile, so the daemon makes " + in.Alias + " its default with this route. " + followsDefault(agent)
			} else {
				q.Message += " The default for " + agent + " is " + current + " and stays it."
			}
		}
		ok, err := ask(p.confirm, q)
		if err != nil {
			return ProfileView{}, fail(err)
		}
		if !ok {
			v := profileView(prof)
			v.Notes = []string{"the route was not saved: the confirmation was declined"}
			clean(&v)
			return v, nil
		}
	}
	if add {
		p.core.defaults.Lock()
		defer p.core.defaults.Unlock()
	}
	if moved {
		// The call has its own time, from when it has the hold.
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(context.Background(), upkeepTimeout)
		defer cancel()
	}
	if add {
		now, err := defaultOf(ctx)
		if err != nil {
			return ProfileView{}, fail(err)
		}
		if now != current {
			return ProfileView{}, fail(ops.Newf(ops.CategoryConflict, "the default for %s changed while the question was open; the route was not saved", agent).
				WithRemediation("look at the profile again and repeat the change"))
		}
	}
	if p.beforeRouteWrite != nil {
		p.beforeRouteWrite()
	}
	var out *client.AuthProfile
	if add {
		out, err = client.AddProfileRoute(ctx, s.Scoped("route"), in.Alias, r)
	} else {
		out, err = client.SetProfileRoute(ctx, s.Scoped("route"), in.Alias, r)
	}
	if err != nil {
		return ProfileView{}, fail(err)
	}
	v := profileView(out)
	clean(&v)
	return v, nil
}

// RemoveRoute takes a route away from a gateway profile: its key no
// longer serves that agent.
func (p *Profiles) RemoveRoute(alias, protocol string) (ProfileView, error) {
	return withTimeout(p.core, upkeepTimeout, func(ctx context.Context, s *client.Session) (ProfileView, error) {
		// A profile without the route of an agent is no longer its
		// default: a change of a default, under the hold of those.
		p.core.defaults.Lock()
		defer p.core.defaults.Unlock()
		out, err := client.RemoveProfileRoute(ctx, s, alias, protocol)
		if err != nil {
			return ProfileView{}, err
		}
		return profileView(out), nil
	})
}

// inspect reads one profile for the use of this package, with the daemon
// it was read from. What it returns is the daemon's text as it came: it is
// not handed to the window.
func (p *Profiles) inspect(alias string) (string, *client.AuthProfile, error) {
	ctx, cancel := context.WithTimeout(context.Background(), callTimeout)
	defer cancel()
	name, s, err := p.core.openNamed(ctx)
	if err != nil {
		return "", nil, err
	}
	defer s.Close()
	prof, err := client.InspectProfile(ctx, s, alias)
	return name, prof, err
}

// renewPlan returns the plan for a new token of an existing git-forge
// profile. The profile is read every time, and a plan derived before is
// found again only for the same profile on the same daemon as it is now:
// its id and the moment it last changed are part of what the plan is kept
// under. A profile that got a signing key since, or another profile that
// took the alias, gets a plan of its own.
func (p *Profiles) renewPlan(alias string, days int) (*client.ForgePlan, error) {
	if days < 1 {
		return nil, ops.New(ops.CategoryInvalidInput, "the token needs a lifetime in days: a git token must expire, so that Smith can warn before it does")
	}
	remote, prof, err := p.inspect(alias)
	if err != nil {
		return nil, err
	}
	if prof.Type != client.TypeGitForge || prof.GitForge == nil {
		return nil, ops.Newf(ops.CategoryInvalidInput, "auth profile %s is not a git-forge profile; it has no forge token to renew", alias)
	}
	key, now := fmt.Sprintf("renew\x00%s\x00%s\x00%s\x00%d", remote, prof.ID, prof.UpdatedAt.UTC().Format(time.RFC3339Nano), days), time.Now()
	if plan := p.plans.get(key, now); plan != nil {
		return plan, nil
	}
	// The host is the daemon's word, not the window's; the question before
	// a host that is not a public forge is asked all the same, because the
	// token the person pastes goes there.
	if err := p.contactHost(prof.GitForge.Host); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), forgeTimeout)
	defer cancel()
	plan, err := client.RenewForgePlan(ctx, p.forge, prof, days)
	if err != nil {
		return nil, err
	}
	p.plans.put(key, plan, now)
	return plan, nil
}

// RenewForgePlan says where and how a new token for a git-forge profile is
// created: the forge's page rebuilt from what the profile stores.
func (p *Profiles) RenewForgePlan(alias string, days int) (ForgePlanView, error) {
	plan, err := p.renewPlan(alias, days)
	if err != nil {
		return ForgePlanView{}, fail(err)
	}
	return planView(plan), nil
}

// OpenRenewPage opens that page in the person's browser.
func (p *Profiles) OpenRenewPage(alias string, days int) error {
	plan, err := p.renewPlan(alias, days)
	if err != nil {
		return fail(err)
	}
	return fail(p.openForgePage(plan))
}

// RenewForge replaces the token of a git-forge profile. The new token is
// checked like the first one, the daemon stores it and rewrites it in
// running sandboxes, and a signing key nobody registered gets its chance
// with it.
func (p *Profiles) RenewForge(in ForgeRenewInput) (ForgeAdded, error) {
	token := strings.TrimSpace(in.Secret)
	guard := func(err error) error { return withoutSecret(fail(err), token) }
	plan, err := p.renewPlan(in.Alias, in.Days)
	if err != nil {
		return ForgeAdded{}, guard(err)
	}
	notes, expires, err := p.checkedToken(plan, token)
	if err != nil {
		return ForgeAdded{}, guard(err)
	}
	out, err := withTimeout(p.core, storeTimeout, func(ctx context.Context, s *client.Session) (ForgeAdded, error) {
		change, err := client.ImportProfileSecret(ctx, s, in.Alias, token, &expires)
		if err != nil {
			return ForgeAdded{}, err
		}
		c := changed(change, "the previous token until it is restarted")
		added := ForgeAdded{Notes: append(append(notes, "replaced the token of "+in.Alias+", expires "+expires.Format("2006-01-02")), c.Notes...)}
		registered := false
		if g := change.Profile.GitForge; plan.Signing && g != nil && g.Signing != nil {
			registered = p.registerKey(ctx, s, plan, token, g.Signing, &added)
		}
		added.Profile = profileView(&change.Profile)
		if registered && added.Profile.Forge != nil {
			added.Profile.Forge.SigningRegistered, added.Profile.Forge.SigningPage = true, ""
		}
		return added, nil
	})
	if err != nil {
		return ForgeAdded{}, withoutSecret(err, token)
	}
	// The profile changed with the token, so the plan this call used is
	// found by no later one.
	scrub(&out, token)
	return out, nil
}
