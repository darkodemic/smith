package services

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/darkodemic/smith/internal/client"
	"github.com/darkodemic/smith/internal/ops"
)

// The login of a subscription: a claude.ai or ChatGPT sign-in through the
// person's browser that ends in a usable profile (ADR-0041 D1, acceptance
// DSK11).
//
// The application does not sign in itself. It starts the agent's own login
// command on this device, as the CLI does, in a private directory; that
// command opens the browser and waits for it. The window is shown the
// address the command printed, for a browser that did not open, and waits.
// When the person finished, the login the command left goes to the daemon.
// It is never in a type the window receives.
//
// One login runs at a time, in these calls: LoginStart asks the person and
// starts the command, LoginPage returns the address it printed, LoginCode
// hands it a code, LoginFinish waits for it and stores the profile,
// LoginCancel stops it.
//
// What the page chooses for a login (the alias, a new profile or an
// existing one, the default, the address to fill in, the daemon in effect)
// is asked about in a native dialog before anything starts: the sign-in
// page of the provider names the agent and nothing of this. A login is
// bounded from its start, whether or not anybody waits for it, and what
// its alias holds cannot be changed through this application while it
// runs: the finished login goes to the profile the question was about.

// Kinds of a login the window names. In the list of kinds a form offers
// they carry LoginKindPrefix: "claude-subscription" alone is the profile
// made from a setup token.
const (
	LoginClaude     = "claude-subscription"
	LoginCodex      = "codex-subscription"
	LoginKindPrefix = "login:"
)

// LoginInput describes a login to make.
type LoginInput struct {
	// Kind is LoginClaude or LoginCodex.
	Kind string `json:"kind"`
	// Alias names the new profile, or with Replace the profile that is
	// signed in again.
	Alias        string `json:"alias"`
	AccountLabel string `json:"accountLabel"`
	// Email fills in the address on the claude.ai sign-in page; Sso asks
	// for its single sign-on form.
	Email      string `json:"email"`
	Sso        bool   `json:"sso"`
	SetDefault bool   `json:"setDefault"`
	Replace    bool   `json:"replace"`
}

// LoginStarted is a login that runs, or one the person declined.
type LoginStarted struct {
	// Declined is true when the person said no in the confirmation;
	// nothing was started then.
	Declined bool `json:"declined"`
	// ID names the login for LoginPage, LoginCode, LoginFinish and
	// LoginCancel.
	ID string `json:"id"`
	// Program is the command that runs, for the words of the window.
	Program string `json:"program"`
}

// loginWait bounds how long a login may take from its start to the end of
// the sign-in in the browser; addressWait how long the command gets to
// print its address.
const (
	loginWait   = 15 * time.Minute
	addressWait = 20 * time.Second
)

type loginRun struct {
	id string
	in LoginInput
	// login is the command; nil while the person is asked.
	login *client.AgentLogin
	// remote is the daemon in effect when the login started, and host its
	// own identity: the profile is stored there and nowhere else. A name
	// can be given to another workstation while a login runs; the identity
	// of a daemon cannot.
	remote string
	host   string
	// profileID is, for a sign-in again, the profile the question was
	// about. The login is stored into that profile or not at all.
	profileID string
	// ctx ends when the login is out of time or was cancelled; stop ends
	// it.
	ctx  context.Context
	stop context.CancelFunc
	// finishing is set by the one call that waits for the login and stores
	// it; a second finish of the same login is refused. storing is set once
	// the login was handed to the daemon: it cannot be cancelled from then
	// on.
	finishing bool
	storing   bool
}

// logins holds the one login that runs.
type logins struct {
	mu      sync.Mutex
	current *loginRun
	// stopped is set when the application ends: no login starts after it.
	stopped bool
	// wait bounds a login from its start; zero takes loginWait.
	wait time.Duration
}

func loginProgram(kind string) string {
	if kind == LoginCodex {
		return "codex"
	}
	return "claude"
}

func loginWhat(kind string) string {
	if kind == LoginCodex {
		return "ChatGPT"
	}
	return "claude.ai"
}

// loginHolds refuses a change of what an alias means while a login runs
// for it. The login is stored by that alias when the person finishes in
// the browser, minutes after they agreed to it: a profile that was
// removed, renamed or made anew under the alias meanwhile would get a
// login it was never asked about.
func (p *Profiles) loginHolds(aliases ...string) error {
	p.logins.mu.Lock()
	defer p.logins.mu.Unlock()
	run := p.logins.current
	if run == nil {
		return nil
	}
	for _, alias := range aliases {
		if strings.TrimSpace(alias) == run.in.Alias {
			return ops.Newf(ops.CategoryConflict, "a login for %s is still running", run.in.Alias).
				WithRemediation("finish it in the browser or cancel it first")
		}
	}
	return nil
}

// loginQuestion words the confirmation of a login.
func loginQuestion(where string, in LoginInput, prof *client.AuthProfile) Confirmation {
	what, program := loginWhat(in.Kind), loginProgram(in.Kind)
	page := "`" + program + "` on this device opens the " + what + " sign-in page in your browser"
	switch {
	case in.Email != "" && in.Sso:
		page += ", for single sign-on as " + in.Email
	case in.Email != "":
		page += ", with " + in.Email + " filled in"
	case in.Sso:
		page += ", for single sign-on"
	}
	if in.Replace {
		account := ""
		if prof != nil && prof.Login != nil && prof.Login.Email != "" {
			account = " (" + prof.Login.Email + ")"
		}
		after := ""
		if in.Kind == LoginCodex {
			after = " A Codex agent that runs on the previous login loses it and has to be restarted."
		}
		return Confirmation{
			Title: "Sign in again to " + in.Alias + "?",
			Message: "On " + where + ": " + page + ". The login you complete there takes the place of the one the auth profile " + in.Alias + account +
				" holds; the previous login is revoked at " + what + ". It has to be the same account." + after,
			Accept: "Sign in",
		}
	}
	q := Confirmation{
		Title:   "Sign in to " + what + " for the new profile " + in.Alias + "?",
		Message: "On " + where + ": " + page + ". The login you complete there is stored on " + where + " as the new auth profile " + in.Alias,
		Accept:  "Sign in",
	}
	if in.AccountLabel != "" {
		q.Message += ", labelled \"" + in.AccountLabel + "\""
	}
	if in.SetDefault {
		q.Message += ", as the default for " + program + "."
	} else {
		// The daemon makes the first profile of an agent its default.
		q.Message += ". It becomes the default for " + program + " when " + program + " has no default at the moment the login is stored."
	}
	return q
}

// LoginStart asks the person about a login and starts it. It refuses
// before anything is asked or opened when the alias cannot be used: taken
// for a new profile, or for a sign-in again not a login of this kind.
func (p *Profiles) LoginStart(in LoginInput) (LoginStarted, error) {
	in.Alias, in.AccountLabel, in.Email = strings.TrimSpace(in.Alias), strings.TrimSpace(in.AccountLabel), strings.TrimSpace(in.Email)
	if in.Kind != LoginClaude && in.Kind != LoginCodex {
		return LoginStarted{}, fail(ops.New(ops.CategoryInvalidInput, "a login is one of claude.ai or of ChatGPT"))
	}
	if !client.ValidProfileAlias(in.Alias) {
		return LoginStarted{}, fail(ops.New(ops.CategoryInvalidInput, "profile alias must be lowercase letters, digits and '-', up to 48 characters"))
	}
	raw := make([]byte, 12)
	if _, err := rand.Read(raw); err != nil {
		return LoginStarted{}, fail(ops.Wrap(ops.CategoryInternal, err, "cannot name the login"))
	}
	run := &loginRun{id: hex.EncodeToString(raw), in: in}
	// The login is claimed before the person is asked: a second start is
	// refused while the question is open, and the alias is held from here.
	p.logins.mu.Lock()
	switch {
	case p.logins.stopped:
		p.logins.mu.Unlock()
		return LoginStarted{}, fail(ops.New(ops.CategoryPrecondition, "the application is closing"))
	case p.logins.current != nil:
		p.logins.mu.Unlock()
		return LoginStarted{}, fail(ops.New(ops.CategoryConflict, "another login is still running").WithRemediation("finish it in the browser, or cancel it"))
	}
	p.logins.current = run
	wait := p.logins.wait
	p.logins.mu.Unlock()
	if wait == 0 {
		wait = loginWait
	}
	started := false
	defer func() {
		if !started {
			p.forget(run)
		}
	}()

	octx, cancel := context.WithTimeout(context.Background(), callTimeout)
	defer cancel()
	remote, s, err := p.core.openNamed(octx)
	if err != nil {
		// A daemon that cannot be reached is not an alias that is free.
		return LoginStarted{}, fail(err)
	}
	defer s.Close()
	prof, err := client.InspectProfile(octx, s, in.Alias)
	switch {
	case in.Replace && err != nil:
		return LoginStarted{}, fail(err)
	case in.Replace:
		want := client.CredentialLogin
		if in.Kind == LoginCodex {
			want = client.CredentialCodexLogin
		}
		if prof.Credential != want {
			return LoginStarted{}, fail(ops.Newf(ops.CategoryInvalidInput, "%s does not hold a login of this kind; it cannot be signed in to again", in.Alias))
		}
		run.profileID = prof.ID
	case err == nil:
		return LoginStarted{}, fail(ops.Newf(ops.CategoryConflict, "auth profile %s already exists", in.Alias).WithRemediation("choose another alias, or sign in to it again from its row"))
	case ops.CategoryOf(err) != ops.CategoryNotFound:
		return LoginStarted{}, fail(err)
	default:
		prof = nil
	}
	desc, err := client.DescribeAccess(octx, s)
	if err != nil {
		return LoginStarted{}, fail(err)
	}
	run.remote, run.host = remote, desc.HostUUID
	// The program is looked for before the question, so that the person is
	// not asked about a login that cannot start.
	spec := client.LoginRequest{Kind: in.Kind, Email: in.Email, SSO: in.Sso}
	if err := client.CheckAgentLogin(spec, p.look); err != nil {
		return LoginStarted{}, fail(err)
	}
	s.Release()
	ok, err := ask(p.confirm, loginQuestion(whereOf(remote), in, prof))
	if err != nil {
		return LoginStarted{}, fail(err)
	}
	if !ok {
		return LoginStarted{Declined: true}, nil
	}
	p.logins.mu.Lock()
	closing := p.logins.stopped
	p.logins.mu.Unlock()
	if closing {
		// The application ended while the question was open: no command,
		// and so no browser, is started for it.
		return LoginStarted{}, fail(ops.New(ops.CategoryPrecondition, "the application is closing"))
	}
	login, err := client.StartAgentLogin(spec, p.look)
	if err != nil {
		return LoginStarted{}, fail(err)
	}
	// The login is bounded from here, whether or not anybody waits for it:
	// when its time is over or it is cancelled, the command is stopped and
	// its private directory removed.
	ctx, stop := context.WithTimeout(context.Background(), wait)
	p.logins.mu.Lock()
	if p.logins.stopped {
		p.logins.mu.Unlock()
		stop()
		login.Cancel()
		return LoginStarted{}, fail(ops.New(ops.CategoryPrecondition, "the application is closing"))
	}
	run.login, run.ctx, run.stop = login, ctx, stop
	p.logins.mu.Unlock()
	started = true
	go func() {
		<-ctx.Done()
		p.logins.mu.Lock()
		storing := run.storing
		p.logins.mu.Unlock()
		if !storing {
			login.Cancel()
			p.forget(run)
		}
	}()
	out := LoginStarted{ID: run.id, Program: loginProgram(in.Kind)}
	clean(&out)
	return out, nil
}

// running returns the login of an id, once its command runs.
func (p *Profiles) running(id string) (*loginRun, error) {
	p.logins.mu.Lock()
	defer p.logins.mu.Unlock()
	if p.logins.current == nil || p.logins.current.id != id || p.logins.current.login == nil {
		return nil, ops.New(ops.CategoryNotFound, "that login no longer runs")
	}
	return p.logins.current, nil
}

func (p *Profiles) forget(run *loginRun) {
	p.logins.mu.Lock()
	defer p.logins.mu.Unlock()
	if p.logins.current == run {
		p.logins.current = nil
	}
}

// LoginPage waits for the sign-in address the command prints and returns
// it, for a person whose browser did not open. It is empty when the
// command printed none; the login may still finish.
func (p *Profiles) LoginPage(id string) (string, error) {
	run, err := p.running(id)
	if err != nil {
		return "", fail(err)
	}
	out := run.login.Address(addressWait)
	clean(&out)
	return out, nil
}

// LoginCode hands the running command a code the sign-in page showed, for
// a login whose browser could not come back to the command by itself. The
// code is passed on and not kept.
func (p *Profiles) LoginCode(id, secret string) error {
	run, err := p.running(id)
	if err != nil {
		return fail(err)
	}
	return withoutSecret(fail(run.login.SendCode(secret)), secret)
}

// loginSecrets are the texts of a login document that must not leave this
// package: the value of every field whose name says it is a token or a
// key. The account's address and name are in the document too, and are
// what the window shows.
func loginSecrets(document []byte) []string {
	var doc any
	if json.Unmarshal(document, &doc) != nil {
		return nil
	}
	var out []string
	var walk func(v any, secret bool)
	walk = func(v any, secret bool) {
		switch x := v.(type) {
		case string:
			if secret && len(x) >= scrubMin {
				out = append(out, x)
			}
		case []any:
			for _, e := range x {
				walk(e, secret)
			}
		case map[string]any:
			for k, e := range x {
				name := strings.ToLower(k)
				walk(e, secret || strings.Contains(name, "token") || strings.Contains(name, "key") || strings.Contains(name, "secret"))
			}
		}
	}
	walk(doc, false)
	return out
}

// LoginFinish waits for the person to finish the sign-in in the browser,
// then hands the login to the daemon the login was started for and
// returns the profile with what the daemon said about the change. It ends
// the login whatever happens.
//
// The login goes to what the question was about: for a sign-in again the
// profile that had the alias then, read again right before it is stored;
// for a new profile an alias the daemon refuses when it is taken. Once it
// was handed to the daemon it can no longer be cancelled.
func (p *Profiles) LoginFinish(id string) (ProfileChanged, error) {
	run, err := p.running(id)
	if err != nil {
		return ProfileChanged{}, fail(err)
	}
	p.logins.mu.Lock()
	if run.finishing {
		p.logins.mu.Unlock()
		return ProfileChanged{}, fail(ops.New(ops.CategoryConflict, "that login is being finished already"))
	}
	run.finishing = true
	p.logins.mu.Unlock()
	// From here this call is the one that ends the login.
	defer p.forget(run)
	defer run.stop()
	document, err := run.login.Wait(run.ctx)
	if err != nil {
		return ProfileChanged{}, fail(err)
	}
	secrets := loginSecrets(document)
	guard := func(err error) error {
		err = fail(err)
		for _, secret := range secrets {
			err = withoutSecret(err, secret)
		}
		return err
	}
	p.logins.mu.Lock()
	switch {
	case errors.Is(run.ctx.Err(), context.DeadlineExceeded):
		p.logins.mu.Unlock()
		return ProfileChanged{}, fail(ops.New(ops.CategoryPrecondition, "the "+loginWhat(run.in.Kind)+" login was not finished in time; nothing was stored"))
	case run.ctx.Err() != nil:
		p.logins.mu.Unlock()
		return ProfileChanged{}, fail(ops.New(ops.CategoryPrecondition, "the "+loginWhat(run.in.Kind)+" login was cancelled; nothing was stored"))
	}
	run.storing = true
	p.logins.mu.Unlock()
	if p.beforeLoginStore != nil {
		p.beforeLoginStore()
	}

	ctx, cancel := context.WithTimeout(context.Background(), storeTimeout)
	defer cancel()
	remote, s, err := p.core.openNamed(ctx)
	if err != nil {
		return ProfileChanged{}, guard(err)
	}
	defer s.Close()
	moved := remote != run.remote
	if !moved {
		desc, err := client.DescribeAccess(ctx, s)
		if err != nil {
			return ProfileChanged{}, guard(err)
		}
		moved = desc.HostUUID != run.host
	}
	if moved {
		return ProfileChanged{}, fail(ops.New(ops.CategoryConflict, "the daemon this application talks to changed while the login ran; the login was not stored").
			WithRemediation("sign in again"))
	}
	var out ProfileChanged
	if run.in.Replace {
		now, err := client.InspectProfile(ctx, s, run.in.Alias)
		if err != nil {
			return ProfileChanged{}, guard(err)
		}
		want := client.CredentialLogin
		if run.in.Kind == LoginCodex {
			want = client.CredentialCodexLogin
		}
		if now.ID != run.profileID || now.Credential != want {
			return ProfileChanged{}, fail(ops.Newf(ops.CategoryConflict, "%s is no longer the profile this login was made for; the login was not stored", run.in.Alias).
				WithRemediation("sign in again from the profile's row"))
		}
		change, err := client.ReplaceLogin(ctx, s, run.in.Alias, document)
		if err != nil {
			return ProfileChanged{}, guard(err)
		}
		out = ProfileChanged{Profile: profileView(&change.Profile), Notes: append([]string{}, change.Profile.Notes...)}
		if n := len(change.ActiveExecutions); n > 0 {
			tail := countOf(n, "gets", "get") + " the new login without a restart: smithd writes it into the sandbox, and into one it cannot reach now within ten minutes"
			if run.in.Kind == LoginCodex {
				tail = countOf(n, "keeps", "keep") + " the previous login until the agent restarts; that login is revoked, so restart the agent"
			}
			out.Notes = append(out.Notes, fmt.Sprintf("%d running %s %s", n, countOf(n, "agent", "agents"), tail))
		}
	} else {
		// A new login can become the default of its agent: a change of a
		// default, under the hold of those.
		p.core.defaults.Lock()
		prof, err := client.AddLoginProfile(ctx, s, run.in.Kind, run.in.Alias, run.in.AccountLabel, document, run.in.SetDefault)
		p.core.defaults.Unlock()
		if err != nil {
			return ProfileChanged{}, guard(err)
		}
		out = ProfileChanged{Profile: profileView(prof), Notes: append([]string{}, prof.Notes...)}
	}
	if dir := run.login.Leftover(); dir != "" {
		out.Notes = append(out.Notes, "the private directory of the login could not be removed: "+dir+"; remove it by hand")
	}
	clean(&out)
	for _, secret := range secrets {
		scrub(&out, secret)
	}
	return out, nil
}

// LoginCancel stops a login that runs; nothing is stored then. A login
// that was already handed to the daemon cannot be cancelled, and the call
// says so: whether it was stored is on the list of profiles.
func (p *Profiles) LoginCancel(id string) error {
	p.logins.mu.Lock()
	run := p.logins.current
	if run == nil || run.id != id || run.login == nil {
		p.logins.mu.Unlock()
		// A login that ended already has nothing to cancel.
		return nil
	}
	if run.storing {
		p.logins.mu.Unlock()
		return fail(ops.New(ops.CategoryConflict, "the login was already handed to the daemon and is being stored").
			WithRemediation("look at the list of profiles; remove the profile there if it is not wanted"))
	}
	// Ending the run's time under the lock is what a finish that is about
	// to store looks at.
	run.stop()
	p.logins.mu.Unlock()
	run.login.Cancel()
	p.forget(run)
	return nil
}

// StopLogins stops a login that still runs when the application ends, so
// that its command and its private directory do not outlive it, and lets
// none start afterwards. It is a function and not a method of Profiles:
// every exported method of a bound service is a call the page can make.
func StopLogins(p *Profiles) {
	p.logins.mu.Lock()
	p.logins.stopped = true
	run := p.logins.current
	var login *client.AgentLogin
	var stop context.CancelFunc
	if run != nil && !run.storing {
		p.logins.current = nil
		login, stop = run.login, run.stop
	}
	p.logins.mu.Unlock()
	if login != nil {
		stop()
		login.Cancel()
	}
}

// lookPath finds the command of an agent on this device.
func lookPath(name string) (string, error) { return client.FindLoginProgram(name) }
