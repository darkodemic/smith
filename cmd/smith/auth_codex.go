package main

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"syscall"

	"github.com/spf13/cobra"

	"github.com/darkodemic/smith/internal/auth"
	core "github.com/darkodemic/smith/internal/client"
	"github.com/darkodemic/smith/internal/cliout/ui"
	"github.com/darkodemic/smith/internal/codexauth"
	"github.com/darkodemic/smith/internal/controlapi"
	"github.com/darkodemic/smith/internal/ops"
)

// authAddCodexLogin registers a codex-subscription profile (ADR-0032 D2):
// a new `codex login` in a private directory, or with --from-host the login
// Codex already holds on this machine. The file goes to the daemon as it
// is; the daemon reads the account from its tokens and stores it.
func (a *app) authAddCodexLogin(cmd *cobra.Command, alias, label string, setDefault, fromHost bool) error {
	ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()
	if err := a.aliasFree(ctx, alias); err != nil {
		return err
	}
	doc, host, err := a.codexLoginDocument(ctx, fromHost)
	if err != nil {
		return err
	}
	cl, err := a.connect(ctx)
	if err != nil {
		return err
	}
	defer cl.close()
	var view auth.View
	params := controlapi.AuthAddParams{Alias: alias, Kind: auth.TypeCodexSubscription, Credential: auth.CredentialCodexLogin, FromHost: fromHost,
		AccountLabel: label, Secret: string(doc), SetDefault: setDefault}
	t := a.out().Begin("registering profile " + alias)
	err = cl.call(ctx, controlapi.MethodAuthAdd, params, &view, nil, loginCallTimeout)
	if err := t.End(err, "registered profile "+alias+" ("+codexLoginSummary(&view)+")"); err != nil {
		return err
	}
	if host != "" && !a.json {
		a.out().Note("the login is now shared between Codex on this machine (" + host + ") and Smith: `smith auth remove " + alias + "` revokes it for both")
	}
	return a.renderAdded(&view)
}

// authImportCodexLogin signs in again into a codex-subscription profile.
func (a *app) authImportCodexLogin(cmd *cobra.Command, view *auth.View, fromHost bool) error {
	ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()
	doc, _, err := a.codexLoginDocument(ctx, fromHost)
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
	return a.renderMutation("auth_import", res, "keep the previous login until they restart; the previous login is revoked, so restart them with `smith agent resume`")
}

// codexLoginDocument reads the login: the host's file, or a fresh
// `codex login`. The second result names the host directory a shared login
// came from.
func (a *app) codexLoginDocument(ctx context.Context, fromHost bool) ([]byte, string, error) {
	var doc []byte
	var dir string
	var err error
	if fromHost {
		if doc, dir, err = a.hostCodexLogin(); err != nil {
			return nil, "", err
		}
	} else if doc, err = a.codexBrowserLogin(ctx); err != nil {
		return nil, "", err
	}
	// The daemon parses it again; failing here saves a round trip and
	// names the problem before anything is stored.
	if _, err := codexauth.Parse(doc); err != nil {
		return nil, "", err
	}
	return doc, dir, nil
}

// codexBrowserLogin runs Codex's own `codex login` with CODEX_HOME on a
// private, temporary directory, so the operator's Codex login on this
// machine stays untouched, and reads the auth.json it leaves.
func (a *app) codexBrowserLogin(ctx context.Context) ([]byte, error) {
	if !stdinIsTerminal() || a.nonInteractive {
		return nil, ops.New(ops.CategoryPrecondition, "the ChatGPT login needs a terminal and a browser").
			WithRemediation("run the command on a terminal, or share this machine's Codex login with --from-host")
	}
	bin, err := exec.LookPath("codex")
	if err != nil {
		return nil, ops.New(ops.CategoryPrecondition, "the ChatGPT login runs Codex's own `codex login`, and `codex` is not on this machine's PATH").
			WithRemediation("install Codex on this machine, or share an existing Codex login with --from-host")
	}
	dir, err := os.MkdirTemp(os.Getenv("XDG_RUNTIME_DIR"), "smith-codex-login-")
	if err != nil {
		return nil, ops.Wrap(ops.CategoryPrecondition, err, "cannot create a private directory for the login")
	}
	defer func() { _ = os.RemoveAll(dir) }() //nolint:gosec // G703: the path is built from validated components, not taken from the request as given
	runCtx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()
	c := exec.CommandContext(runCtx, bin, "login")
	c.Env = codexLoginEnv(os.Environ(), dir)
	// The private directory is the working directory too, so that no
	// project configuration of the folder the person stands in applies.
	c.Dir = dir
	c.Stdin, c.Stdout, c.Stderr = a.stdin, a.rawStderr, a.rawStderr
	u := a.out()
	u.Step(ui.Pointer, "signing in to ChatGPT with Codex; finish the login in the browser")
	u.Gap()
	if err := c.Run(); err != nil {
		if runCtx.Err() != nil {
			return nil, ops.New(ops.CategoryPrecondition, "the ChatGPT login was interrupted; nothing was stored")
		}
		return nil, ops.Wrap(ops.CategoryPrecondition, err, "`codex login` did not finish; nothing was stored")
	}
	doc, err := os.ReadFile(filepath.Join(dir, "auth.json")) //nolint:gosec // G703: the path is built from validated components, not taken from the request as given
	if errors.Is(err, fs.ErrNotExist) {
		return nil, ops.New(ops.CategoryPrecondition, "`codex login` finished without leaving a login").
			WithRemediation("run the command again and complete the login in the browser")
	}
	if err != nil {
		return nil, ops.Wrap(ops.CategoryPrecondition, err, "cannot read the new login")
	}
	return doc, nil
}

// codexLoginEnv is the environment of `codex login`: the operator's, with
// CODEX_HOME pointed at dir and nothing that would make Codex take a key
// or another home instead of signing in.
func codexLoginEnv(environ []string, dir string) []string { return core.CodexLoginEnv(environ, dir) }

// hostCodexLogin reads the login Codex holds on this machine, in
// $CODEX_HOME or ~/.codex, after asking. Unlike a claude.ai takeover the
// host keeps its login: a Codex refresh token is not consumed by its use
// (spike S5), so both copies refresh on their own, and only a revoke ends
// them both.
func (a *app) hostCodexLogin() ([]byte, string, error) {
	dir := os.Getenv("CODEX_HOME")
	if dir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return nil, "", ops.Wrap(ops.CategoryPrecondition, err, "cannot find the home directory")
		}
		dir = filepath.Join(home, ".codex")
	}
	file := filepath.Join(dir, "auth.json")
	doc, err := os.ReadFile(file) //nolint:gosec // G703: the path is built from validated components, not taken from the request as given
	if errors.Is(err, fs.ErrNotExist) {
		return nil, "", ops.New(ops.CategoryPrecondition, "no Codex login on this machine (looked for "+file+")").
			WithRemediation("sign in with `codex login` first, or drop --from-host to sign in through the browser")
	}
	if err != nil {
		return nil, "", ops.Wrap(ops.CategoryPrecondition, err, "cannot read "+file)
	}
	l, err := codexauth.Parse(doc)
	if err != nil {
		return nil, "", err
	}
	answer, err := a.askHost("share the Codex login of "+l.Email+" in "+dir+" with Smith? Codex here keeps working; `smith auth remove` later revokes the login for both [y/N] ",
		"run the command again on a terminal, or drop --from-host to sign in through the browser")
	if err != nil {
		return nil, "", err
	}
	if answer != "y" && answer != "yes" {
		return nil, "", ops.New(ops.CategoryPrecondition, "the host's Codex login was left alone")
	}
	return doc, dir, nil
}

// codexLoginSummary names a Codex login for one line.
func codexLoginSummary(v *auth.View) string {
	if v.AccountLabel != "" {
		return v.AccountLabel
	}
	return v.Kind
}
