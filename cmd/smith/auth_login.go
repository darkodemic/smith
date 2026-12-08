package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/darkodemic/smith/internal/auth"
	"github.com/darkodemic/smith/internal/claudeoauth"
	core "github.com/darkodemic/smith/internal/client"
	"github.com/darkodemic/smith/internal/cliout/prompt"
	"github.com/darkodemic/smith/internal/cliout/ui"
	"github.com/darkodemic/smith/internal/controlapi"
	"github.com/darkodemic/smith/internal/ops"
)

// A claude.ai login (ADR-0026 D2) is made by Claude Code itself, on the
// operator's machine: Smith runs `claude auth login --claudeai` in a fresh
// config directory, reads the two files it leaves there and hands them to
// smithd. With --from-host it instead takes over a login Claude Code
// already holds on this machine, under Claude Code's own locks. smithd
// never reads the operator's home.

// loginCallTimeout bounds the daemon's work for a login: the calls to
// Anthropic (at most 50 s), and for `import` the delivery to the running
// sandboxes and the revocation of the previous login.
const loginCallTimeout = 2 * time.Minute

// Seams for tests: the home directory Claude Code's default config lives
// in, and how long a takeover waits for Claude Code's refresh locks.
var (
	claudeHomeDir      = os.UserHomeDir
	claudeLockWait     = 15 * time.Second
	claudeLockTouch    = 2 * time.Second
	claudeLockInterval = 200 * time.Millisecond
)

// claudeLoginFlags are the `auth add` and `auth import` inputs of a
// claude-subscription profile.
type claudeLoginFlags struct {
	credential string
	fromHost   bool
	email      string
	sso        bool
}

// check rejects combinations that mean nothing for the credential form.
func (f claudeLoginFlags) check(fromStdin bool) error {
	switch f.credential {
	case auth.CredentialLogin:
		if fromStdin {
			return ops.New(ops.CategoryInvalidInput, "a claude-subscription profile signs in to claude.ai in the browser by default, so it reads no credential from stdin").
				WithRemediation("drop --secret-stdin to sign in, or add --credential setup-token to paste a token from `claude setup-token`")
		}
		if f.fromHost && (f.email != "" || f.sso) {
			return ops.New(ops.CategoryInvalidInput, "--email and --sso shape a new browser login; --from-host takes over an existing one")
		}
	case auth.CredentialSetupToken:
		if f.fromHost || f.email != "" || f.sso {
			return ops.New(ops.CategoryInvalidInput, "--from-host, --email and --sso apply to --credential login only; a setup-token is pasted")
		}
	default:
		return ops.Newf(ops.CategoryInvalidInput, "--credential %q is not supported; use %s or %s", f.credential, auth.CredentialLogin, auth.CredentialSetupToken)
	}
	return nil
}

// given reports whether any login flag was set, for types that take none.
func (f claudeLoginFlags) given(cmd *cobra.Command) bool {
	return cmd.Flags().Changed("credential") || f.fromHost || f.email != "" || f.sso
}

func addClaudeLoginFlags(cmd *cobra.Command, f *claudeLoginFlags, withCredential bool) {
	if withCredential {
		cmd.Flags().StringVar(&f.credential, "credential", auth.CredentialLogin, "claude-subscription: login (sign in to claude.ai in the browser; smithd refreshes it) or setup-token (paste a token that claude setup-token printed)")
		cmd.Flags().BoolVar(&f.fromHost, "from-host", false, "claude-subscription login: take over the claude.ai login Claude Code holds on this machine instead of signing in again (Claude Code here then needs /login); codex-subscription: share the login Codex holds here (~/.codex/auth.json), which keeps working")
	} else {
		cmd.Flags().BoolVar(&f.fromHost, "from-host", false, "codex-subscription: share the login Codex holds on this machine (~/.codex/auth.json) instead of signing in again")
	}
	cmd.Flags().StringVar(&f.email, "email", "", "claude-subscription login: pre-fill this email address on the claude.ai login page")
	cmd.Flags().BoolVar(&f.sso, "sso", false, "claude-subscription login: force the SSO login flow")
}

// authAddLogin registers a login profile: a new browser login, or the
// host's login with --from-host.
func (a *app) authAddLogin(cmd *cobra.Command, alias, label string, setDefault bool, f claudeLoginFlags) error {
	// Ctrl-C, a closed terminal or SIGTERM end this function through its
	// defers, so the login directory and Claude Code's locks never stay.
	ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()
	if err := a.aliasFree(ctx, alias); err != nil {
		return err
	}
	var doc []byte
	var host *hostLogin
	var err error
	if f.fromHost {
		if host, err = a.chooseHostLogin(); err != nil {
			return err
		}
		locks, err := lockClaudeConfig(ctx, host.dir)
		if err != nil {
			return err
		}
		// The locks stay until smithd has refreshed the login, so Claude
		// Code on this machine cannot refresh the same chain in between.
		defer locks.release()
		if doc, err = host.read(); err != nil {
			return err
		}
	} else if doc, err = a.claudeBrowserLogin(ctx, f.email, f.sso); err != nil {
		return err
	}
	// A browser login can outlast the daemon's idle limit of a connection,
	// so the call to store it gets a connection of its own.
	cl, err := a.connect(ctx)
	if err != nil {
		return err
	}
	defer cl.close()
	var view auth.View
	params := controlapi.AuthAddParams{Alias: alias, Kind: auth.TypeClaudeSubscription, Credential: auth.CredentialLogin, FromHost: f.fromHost,
		AccountLabel: label, Secret: string(doc), SetDefault: setDefault}
	t := a.out().Begin("registering profile " + alias)
	err = cl.call(ctx, controlapi.MethodAuthAdd, params, &view, nil, loginCallTimeout)
	if err != nil && ctx.Err() != nil {
		err = ops.New(ops.CategoryPrecondition, "interrupted while the daemon was storing the login; it may have finished").
			WithRemediation("check with `smith auth list`; an unfinished takeover leaves Claude Code on this machine asking for /login")
	}
	if err := t.End(err, "registered profile "+alias+" ("+loginSummary(&view)+")"); err != nil {
		return err
	}
	if host != nil && !a.json {
		a.out().Note("the login now belongs to Smith: Claude Code on this machine (" + host.dir + ") asks for /login the next time it needs a token")
	}
	return a.renderAdded(&view)
}

// aliasFree fails for a taken alias before the browser opens or the host's
// login is touched.
func (a *app) aliasFree(ctx context.Context, alias string) error {
	cl, err := a.connect(ctx)
	if err != nil {
		return err
	}
	defer cl.close()
	var existing auth.View
	switch err := cl.call(ctx, controlapi.MethodAuthInspect, controlapi.AuthAliasParams{Alias: alias}, &existing, nil, time.Minute); {
	case err == nil:
		return ops.Newf(ops.CategoryConflict, "auth profile %s already exists", alias).WithRemediation("choose another alias, or sign in again into it with `smith auth import " + alias + "`")
	case ops.CategoryOf(err) != ops.CategoryNotFound:
		return err
	}
	return nil
}

// authImportLogin signs in again into a login profile: a new chain for the
// same account, for example when the login ends after about four weeks.
func (a *app) authImportLogin(cmd *cobra.Command, view *auth.View, f claudeLoginFlags) error {
	ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()
	doc, err := a.claudeBrowserLogin(ctx, f.email, f.sso)
	if err != nil {
		return err
	}
	cl, err := a.connect(ctx)
	if err != nil {
		return err
	}
	defer cl.close()
	var res controlapi.AuthMutationResult
	t := a.out().Begin("replacing the login of " + view.Alias)
	err = cl.call(ctx, controlapi.MethodAuthImport, controlapi.AuthImportParams{Alias: view.Alias, Secret: string(doc)}, &res, nil, loginCallTimeout)
	if err := t.End(err, "signed in again into "+view.Alias); err != nil {
		return err
	}
	if !a.json {
		if v, err := jsonRoundTrip[auth.View](res.Profile); err == nil {
			a.stepNotes(v.Notes)
		}
	}
	return a.renderMutation("auth_import", res, "get the new login without a restart: smithd writes it into their sandboxes, and one it cannot reach now within ten minutes")
}

// loginSummary names a login for one line: "a@example.com in Example".
func loginSummary(v *auth.View) string {
	if v.Login == nil {
		return v.Kind
	}
	return v.Login.Email + " in " + v.Login.OrganizationName
}

// claudeBrowserLogin runs Claude Code's login in a fresh config directory
// and returns the login document for smithd. The directory is private and
// removed afterwards, also when the login is interrupted; the operator's
// own Claude Code configuration is never touched.
func (a *app) claudeBrowserLogin(ctx context.Context, email string, sso bool) ([]byte, error) {
	if !stdinIsTerminal() || a.nonInteractive {
		return nil, ops.New(ops.CategoryPrecondition, "the claude.ai login needs a terminal and a browser").
			WithRemediation("run the command on a terminal, take over this machine's login with --from-host, or add a token from `claude setup-token` with --credential setup-token and --secret-stdin")
	}
	bin, err := exec.LookPath("claude")
	if err != nil {
		return nil, ops.New(ops.CategoryPrecondition, "the claude.ai login runs Claude Code's own `claude auth login`, and `claude` is not on this machine's PATH").
			WithRemediation("install Claude Code on this machine, or add a token from `claude setup-token` with --credential setup-token")
	}
	dir, err := os.MkdirTemp(os.Getenv("XDG_RUNTIME_DIR"), "smith-claude-login-")
	if err != nil {
		return nil, ops.Wrap(ops.CategoryPrecondition, err, "cannot create a private directory for the login")
	}
	defer func() { _ = os.RemoveAll(dir) }() //nolint:gosec // G703: the path is built from validated components, not taken from the request as given
	args := []string{"auth", "login", "--claudeai"}
	if email != "" {
		args = append(args, "--email", email)
	}
	if sso {
		args = append(args, "--sso")
	}
	// Ctrl-C or a closed terminal stops the login, not this process, so the
	// directory is removed either way.
	runCtx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()
	c := exec.CommandContext(runCtx, bin, args...)
	c.Env = claudeLoginEnv(os.Environ(), dir)
	// The command runs in its private directory, not in the folder the
	// person stands in: Claude Code reads project settings from its
	// working directory, and those can set the variables dropped above.
	c.Dir = dir
	c.Stdin, c.Stdout, c.Stderr = a.stdin, a.rawStderr, a.rawStderr
	u := a.out()
	u.Step(ui.Pointer, "signing in to claude.ai with Claude Code; finish the login in the browser")
	u.Gap()
	if err := c.Run(); err != nil {
		if runCtx.Err() != nil {
			return nil, ops.New(ops.CategoryPrecondition, "the claude.ai login was interrupted; nothing was stored")
		}
		return nil, ops.Wrap(ops.CategoryPrecondition, err, "`claude auth login` did not finish; nothing was stored")
	}
	creds, err := os.ReadFile(filepath.Join(dir, ".credentials.json")) //nolint:gosec // G703: the path is built from validated components, not taken from the request as given
	if errors.Is(err, fs.ErrNotExist) {
		return nil, ops.New(ops.CategoryPrecondition, "`claude auth login` finished without leaving a claude.ai login").
			WithRemediation("run the command again and complete the login in the browser")
	}
	if err != nil {
		return nil, ops.Wrap(ops.CategoryPrecondition, err, "cannot read the new login")
	}
	config, err := os.ReadFile(filepath.Join(dir, ".claude.json")) //nolint:gosec // G703: the path is built from validated components, not taken from the request as given
	if err != nil {
		return nil, ops.Wrap(ops.CategoryPrecondition, err, "cannot read the account of the new login")
	}
	cred, err := claudeoauth.FromFiles(creds, config)
	if err != nil {
		return nil, err
	}
	return cred.Marshal()
}

// claudeLoginEnv is the environment of `claude auth login`: the operator's,
// with the config directory pointed at dir and nothing that would make
// Claude Code use another credential or provider.
func claudeLoginEnv(environ []string, dir string) []string { return core.ClaudeLoginEnv(environ, dir) }

// hostLogin is a claude.ai login Claude Code holds on this machine.
type hostLogin struct {
	dir         string
	credentials string
	config      string
	account     claudeoauth.Account
	plan        string
}

func (h *hostLogin) describe() string {
	plan := h.plan
	if plan == "" {
		plan = "unknown"
	}
	return fmt.Sprintf("%s in %s (%s plan), %s", h.account.EmailAddress, h.account.OrganizationName, plan, h.dir)
}

// read loads the login document; the caller holds Claude Code's locks.
func (h *hostLogin) read() ([]byte, error) {
	creds, err := os.ReadFile(h.credentials)
	if err != nil {
		return nil, ops.Wrap(ops.CategoryPrecondition, err, "cannot read Claude Code's login in "+h.dir)
	}
	config, err := os.ReadFile(h.config)
	if err != nil {
		return nil, ops.Wrap(ops.CategoryPrecondition, err, "cannot read Claude Code's account in "+h.config)
	}
	cred, err := claudeoauth.FromFiles(creds, config)
	if err != nil {
		return nil, err
	}
	return cred.Marshal()
}

// findHostLogins lists the claude.ai logins on this machine: the config
// directory CLAUDE_CONFIG_DIR names, and the default ~/.claude. Claude Code
// keeps the account in .claude.json inside a named directory, but next to
// the home directory for the default one.
func findHostLogins() []hostLogin {
	var out []hostLogin
	seen := map[string]bool{}
	add := func(dir, config string) {
		dir = filepath.Clean(dir)
		if seen[dir] {
			return
		}
		seen[dir] = true
		h := hostLogin{dir: dir, credentials: filepath.Join(dir, ".credentials.json"), config: config}
		creds, err := os.ReadFile(h.credentials)
		if err != nil {
			return
		}
		conf, err := os.ReadFile(config) //nolint:gosec // G703: the path is built from validated components, not taken from the request as given
		if err != nil {
			return
		}
		cred, err := claudeoauth.FromFiles(creds, conf)
		if err != nil {
			return
		}
		if h.account, err = cred.AccountInfo(); err != nil {
			return
		}
		h.plan = cred.OAuth.SubscriptionType
		out = append(out, h)
	}
	if env := os.Getenv("CLAUDE_CONFIG_DIR"); env != "" {
		add(env, filepath.Join(env, ".claude.json"))
	}
	if home, err := claudeHomeDir(); err == nil && home != "" {
		add(filepath.Join(home, ".claude"), filepath.Join(home, ".claude.json"))
	}
	return out
}

// chooseHostLogin picks the login to take over and asks before it does:
// afterwards Claude Code on this machine has to sign in again.
func (a *app) chooseHostLogin() (*hostLogin, error) {
	logins := findHostLogins()
	if len(logins) == 0 {
		return nil, ops.New(ops.CategoryPrecondition, "no claude.ai login of Claude Code on this machine (looked in $CLAUDE_CONFIG_DIR and ~/.claude)").
			WithRemediation("sign in with `claude` first, or drop --from-host to sign in through the browser")
	}
	if a.nonInteractive || a.json {
		return nil, ops.New(ops.CategoryPrecondition, "--from-host asks before it takes over the host's login, and asking is off").
			WithRemediation("run the command without --non-interactive and --json")
	}
	pick := 0
	if len(logins) > 1 {
		opts := make([]prompt.Option, len(logins))
		for i, h := range logins {
			opts[i] = prompt.Option{Label: h.describe(), Detail: h.dir}
		}
		var err error
		if pick, err = a.choose("Which login should Smith take over?", opts, 0); err != nil {
			return nil, err
		}
	}
	h := &logins[pick]
	answer, err := a.askHost("Take over "+h.describe()+"? Claude Code on this machine then asks for /login.", "y/N")
	if err != nil {
		return nil, err
	}
	if ans := strings.ToLower(answer); ans != "y" && ans != "yes" {
		return nil, ops.New(ops.CategoryPrecondition, "the host login was left alone; nothing was stored")
	}
	return h, nil
}

// askHost asks a --from-host question; without a terminal there is nobody
// to agree to the takeover.
func (a *app) askHost(question, hint string) (string, error) {
	a.out().Question(question, hint)
	line, err := a.readLine()
	a.out().Answered()
	if err != nil {
		return "", ops.New(ops.CategoryPrecondition, "no answer to: "+question).
			WithRemediation("--from-host asks before it takes over the host's login; run it on a terminal")
	}
	return line, nil
}

// claudeLocks holds Claude Code's refresh locks of one config directory.
type claudeLocks struct {
	paths []string
	stop  chan struct{}
	done  chan struct{}
}

// claudeLockPaths are the lock directories Claude Code takes while it
// refreshes its login (proper-lockfile): one inside the config directory and
// one next to it (spike S8 on 2.1.296; the same names in 2.1.308).
func claudeLockPaths(dir string) []string {
	dir = filepath.Clean(dir)
	return []string{filepath.Join(dir, ".oauth_refresh.lock"), dir + ".lock"}
}

// lockClaudeConfig takes both locks, or neither: when one is held it lets
// go and tries again, so it never waits while holding the other. Claude
// Code treats a lock without a fresh mtime as stale, so the held locks are
// touched until release. A lock that stays taken means Claude Code is
// refreshing, or one it left behind.
func lockClaudeConfig(ctx context.Context, dir string) (*claudeLocks, error) {
	paths := claudeLockPaths(dir)
	deadline := time.Now().Add(claudeLockWait)
	for {
		busy, err := tryClaudeLocks(paths)
		if err == nil {
			l := &claudeLocks{paths: paths, stop: make(chan struct{}), done: make(chan struct{})}
			go l.touch()
			return l, nil
		}
		if busy == "" {
			return nil, ops.Wrap(ops.CategoryPrecondition, err, "cannot take Claude Code's login lock in "+dir)
		}
		if time.Now().After(deadline) {
			return nil, ops.Newf(ops.CategoryPrecondition, "Claude Code holds its login lock %s", busy).
				WithRemediation("try again in a moment; if no Claude Code runs on this machine, the lock was left behind and may be removed with rmdir")
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(claudeLockInterval):
		}
	}
}

// tryClaudeLocks creates every lock directory or none. busy names the lock
// that was taken by someone else.
func tryClaudeLocks(paths []string) (busy string, err error) {
	var taken []string
	for _, p := range paths {
		if err := os.Mkdir(p, 0o700); err != nil {
			for i := len(taken) - 1; i >= 0; i-- {
				_ = os.Remove(taken[i])
			}
			if errors.Is(err, fs.ErrExist) {
				return p, err
			}
			return "", err
		}
		taken = append(taken, p)
	}
	return "", nil
}

func (l *claudeLocks) touch() {
	defer close(l.done)
	t := time.NewTicker(claudeLockTouch)
	defer t.Stop()
	for {
		select {
		case <-l.stop:
			return
		case now := <-t.C:
			for _, p := range l.paths {
				_ = os.Chtimes(p, now, now)
			}
		}
	}
}

func (l *claudeLocks) release() {
	close(l.stop)
	<-l.done
	for i := len(l.paths) - 1; i >= 0; i-- {
		_ = os.Remove(l.paths[i])
	}
}
