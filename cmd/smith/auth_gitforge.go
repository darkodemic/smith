package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"golang.org/x/term"

	"github.com/darkodemic/smith/internal/auth"
	core "github.com/darkodemic/smith/internal/client"
	"github.com/darkodemic/smith/internal/cliout/prompt"
	"github.com/darkodemic/smith/internal/cliout/ui"
	"github.com/darkodemic/smith/internal/config"
	"github.com/darkodemic/smith/internal/controlapi"
	"github.com/darkodemic/smith/internal/gitforge"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/repos"
)

// git-forge profiles (ADR-0015 Decision 2). Adding one is "add a forge
// token to the system": the CLI, where the token is in hand for the only
// time, prints (and in a terminal opens) the forge's token page with the
// form prefilled, reads the token, verifies it against the forge API as the
// operator and only then hands it to the daemon through the sensitive
// auth.add method. Repositories are optional: when given they are listed on
// the form and each is verified for push access; without them Smith
// verifies only that the token authenticates, and the token's scope is
// whatever the operator chose on the form (GitHub defaults to "All
// repositories" of the resource owner, so such a token normally covers
// the whole account). The daemon never returns a credential, so `auth
// check` later works without a network call.

// Seams for tests: the forge API client, the origin reader behind
// --repos-from-path, the terminal test and the browser opener behind the
// automatic open, and the no-echo prompt.
var (
	newGitForgeVerifier                  = func() gitforge.Verifier { return gitforge.HTTPVerifier{} }
	gitScanOrigin       repos.RemoteFunc = repos.GitOrigin
	stdinIsTerminal                      = func() bool { return term.IsTerminal(int(os.Stdin.Fd())) }
	// browserOpener returns the function that opens a URL, or nil when
	// xdg-open is not on the PATH.
	browserOpener = func() func(string) error {
		path, err := exec.LookPath("xdg-open")
		if err != nil {
			return nil
		}
		return func(u string) error { return exec.Command(path, u).Start() }
	}
	promptSecret = prompt.ReadSecretTTY
)

// gitForgeFlags are the `auth add --type git-forge` inputs.
type gitForgeFlags struct {
	host           string
	repos          []string
	reposFromPath  string
	expiresIn      string
	forge          string
	username       string
	allowWorkflows bool
	noOpen         bool
	noSigning      bool
	identity       gitIdentityFlags
}

// given reports whether any git-forge flag was set, for types that take none.
func (f gitForgeFlags) given(cmd *cobra.Command) bool {
	return f.host != "" || len(f.repos) > 0 || f.reposFromPath != "" || f.forge != "" || f.username != "" ||
		cmd.Flags().Changed("expires-in") || cmd.Flags().Changed("allow-workflows") || f.noOpen || f.noSigning || f.identity.given()
}

// gitForgeHeader opens the guided flow of a git-forge profile once its host
// is known: "smith auth add · git-forge profile gh-work on github.com".
func (a *app) gitForgeHeader(alias, host string) {
	cmd := a.cmdPath
	if cmd == "" {
		cmd = "smith auth"
	}
	a.header(cmd, "git-forge profile "+alias+" on "+host)
}

// scannedRemote is one local clone found under --repos-from-path.
type scannedRemote struct {
	dir    string
	remote gitforge.Remote
}

// allowWorkflowsDefault reads auth.git_forge.allow_workflows; an unreadable
// configuration (remote mode, no file) falls back to off.
func (a *app) allowWorkflowsDefault() bool {
	if a.remote != "" {
		return false
	}
	cfg, err := config.Load(a.configPath)
	if err != nil {
		return false
	}
	return cfg.Auth.GitForge.AllowWorkflows
}

// invalidInput wraps a parsing error as invalid input, keeping the category
// of an error that already carries one.
func invalidInput(err error) error {
	if e, ok := ops.As(err); ok {
		return e
	}
	return ops.Wrap(ops.CategoryInvalidInput, err, err.Error())
}

// gitForgeRemotes resolves --repo URLs and the clones under
// --repos-from-path into remotes, and returns the checkouts the scan
// skipped. The path itself is used for nothing but finding checkouts:
// names of directories never influence host or owner.
func (a *app) gitForgeRemotes(ctx context.Context, f gitForgeFlags) ([]gitforge.Remote, []scannedRemote, []string, error) {
	explicit := make([]gitforge.Remote, 0, len(f.repos))
	for _, v := range f.repos {
		r, err := gitforge.ParseRemote(v)
		if err != nil {
			return nil, nil, nil, invalidInput(err)
		}
		explicit = append(explicit, r)
	}
	if f.reposFromPath == "" {
		return explicit, nil, nil, nil
	}
	res, err := repos.Scan(ctx, f.reposFromPath, gitScanOrigin)
	if err != nil {
		return nil, nil, nil, err
	}
	scanned := make([]scannedRemote, 0, len(res.Repos))
	for _, sc := range res.Repos {
		r, err := gitforge.ParseRemote(sc.Spec.URL)
		if err != nil {
			return nil, nil, nil, ops.Wrap(ops.CategoryInvalidInput, err, "checkout "+sc.Dir+": "+err.Error())
		}
		scanned = append(scanned, scannedRemote{dir: sc.Dir, remote: r})
	}
	return explicit, scanned, res.Skipped, nil
}

// gitForgeHost picks the forge host: --host (with the github and gitlab
// shorthands), else the one host the repositories share, else github.com.
func gitForgeHost(f gitForgeFlags, explicit []gitforge.Remote, scanned []scannedRemote) (string, error) {
	if f.host != "" {
		host, err := gitforge.ResolveHost(f.host)
		if err != nil {
			return "", invalidInput(err)
		}
		for _, r := range explicit {
			if r.Host != host {
				return "", ops.Newf(ops.CategoryInvalidInput, "--repo %s is on %s, not on --host %s", r.HTTPSURL(), r.Host, host).
					WithRemediation("a profile covers one forge host; create one profile per host")
			}
		}
		return host, nil
	}
	all := append([]gitforge.Remote{}, explicit...)
	for _, sc := range scanned {
		all = append(all, sc.remote)
	}
	hosts := gitforge.HostsOf(all)
	switch len(hosts) {
	case 0:
		return gitforge.HostGitHub, nil
	case 1:
		return hosts[0], nil
	}
	return "", ops.Newf(ops.CategoryInvalidInput, "the repositories are on several hosts (%s) and a profile covers one", strings.Join(hosts, ", ")).
		WithRemediation("pass --host to choose one, and create one profile per host")
}

// planGitForge resolves the flags into a plan and shows it: the checkouts
// left out, the repositories the token must reach and the token page to
// open. The host and the repositories come from the flags and the scan
// here; what follows from them is the client core's plan (core.PlanForgeOn),
// shown in this command's words.
func (a *app) planGitForge(ctx context.Context, alias string, f gitForgeFlags, allowChanged bool) (*core.ForgePlan, error) {
	explicit, scanned, skipped, err := a.gitForgeRemotes(ctx, f)
	if err != nil {
		return nil, err
	}
	host, err := gitForgeHost(f, explicit, scanned)
	if err != nil {
		return nil, err
	}
	a.gitForgeHeader(alias, host)
	u := a.out()
	for _, s := range skipped {
		u.Note("skipped " + s)
	}
	remotes := explicit
	var kept []scannedRemote
	for _, sc := range scanned {
		if sc.remote.Host != host {
			u.Note(fmt.Sprintf("skipped %s: origin is on %s", sc.dir, sc.remote.Host))
			continue
		}
		kept = append(kept, sc)
		remotes = append(remotes, sc.remote)
	}
	if f.reposFromPath != "" && len(kept) == 0 {
		return nil, ops.Newf(ops.CategoryInvalidInput, "no git checkout under %s has an origin on %s", f.reposFromPath, host).
			WithRemediation("pass the repositories as --repo URL, point --repos-from-path at the directory that holds the clones, or leave both out for a whole-account token")
	}
	days, err := gitforge.ParseExpiryDays(f.expiresIn)
	if err != nil {
		return nil, invalidInput(err)
	}
	allow := f.allowWorkflows
	if !allowChanged {
		allow = a.allowWorkflowsDefault()
	}
	req := core.ForgeRequest{Alias: alias, Forge: f.forge, Username: f.username, Days: days, AllowWorkflows: allow, NoSigning: f.noSigning}
	p, err := core.PlanForgeOn(ctx, newGitForgeVerifier(), req, host, remotes)
	if err != nil {
		return nil, gitForgeFlagWords(err, f, host)
	}
	if p.WorkflowsIgnored {
		u.Note(fmt.Sprintf("--allow-workflows has no effect on a %s forge (no scope narrows CI configuration there); no such permission is recorded", p.Forge))
	}
	if p.OwnerNote != "" {
		u.Note(p.OwnerNote)
	}
	a.printRepoList(p, kept)
	list := p.Repos
	switch p.Forge {
	case gitforge.ForgeGitHub:
		if len(list) > 0 {
			u.Instruction(fmt.Sprintf("open this URL and tick the %d %s under \"Only select repositories\"", len(list), plural(len(list), "repository", "repositories")), p.URL)
		} else {
			u.Instruction("open this URL and choose the repositories the token may reach; the form defaults to \"All repositories\", and the resource owner defaults to your account", p.URL)
		}
		if gitforge.HasPermission(p.Permissions, gitforge.WorkflowsWrite) {
			u.Note("Workflows is set to write: a push may change .github/workflows")
		}
		switch {
		case p.Signing && p.OwnerIsOrg:
			u.Note("the profile's commit signing key cannot be registered by a token owned by " + p.Owner + "; you add it once by hand after the profile is stored")
		case p.Signing:
			u.Note("SSH signing keys is set to write: the token registers the profile's commit signing key on your account")
		}
	case gitforge.ForgeGitLab:
		u.Instruction(fmt.Sprintf("open this URL to create a personal access token with the %s scopes (the form is prefilled)", strings.Join(gitforge.GitLabScopes, " and ")), p.URL)
		u.Detail(fmt.Sprintf("a fine-grained GitLab token has no prefilled form: if you prefer one, grant Code: Download and Code: Push on %s and paste it below", repoListOrAll(list)))
	default:
		u.Instruction(fmt.Sprintf("create a token on %s for user %q with push access to %s, then paste it below; Smith cannot verify a token on a generic forge", p.Host, p.Username, repoListOrAll(list)), "")
	}
	return p, nil
}

// gitForgeFlagWords says a refusal of the plan with the flag it is about,
// where the client core names the input neutrally.
func gitForgeFlagWords(err error, f gitForgeFlags, host string) error {
	switch ops.CodeOf(err) {
	case core.CodeForgeKind:
		return ops.Newf(ops.CategoryInvalidInput, "--forge %q is not supported; use github, gitlab or generic", f.forge)
	case core.CodeForgeUsernameNeeded:
		return ops.New(ops.CategoryInvalidInput, "a generic forge needs --username: git sends it next to the token and no convention exists for "+host)
	case core.CodeForgeUsername:
		return ops.Newf(ops.CategoryInvalidInput, "--username %q is not valid", f.username)
	}
	return err
}

// printRepoList shows what the token will be verified against, with the
// local directory of each scanned clone.
func (a *app) printRepoList(p *core.ForgePlan, scanned []scannedRemote) {
	u := a.out()
	if len(p.Repos) == 0 {
		note, detail := noRepositoriesNote(p.Forge)
		u.Note(note)
		u.Detail(detail)
		return
	}
	dirs := map[string]string{}
	for _, sc := range scanned {
		dirs[sc.remote.Repo.String()] = sc.dir
	}
	owner := ""
	if p.Owner != "" {
		owner = fmt.Sprintf(", owner %q", p.Owner)
	}
	u.Info(fmt.Sprintf("the token must reach %d %s on %s%s", len(p.Repos), plural(len(p.Repos), "repository", "repositories"), p.Host, owner))
	width := 0
	for _, r := range p.Repos {
		width = max(width, len(r.String()))
	}
	for _, r := range p.Repos {
		if dir := dirs[r.String()]; dir != "" {
			u.Detail(fmt.Sprintf("%-*s  %s", width, r, dir))
		} else {
			u.Detail(r.String())
		}
	}
}

// noRepositoriesNote states what a profile without a repository list means:
// Smith verifies only that the token authenticates; the scope is what was
// chosen on the form, and GitHub's default there is all repositories. It
// returns the note and the explanation under it.
func noRepositoriesNote(forge string) (note, detail string) {
	switch forge {
	case gitforge.ForgeGitHub:
		return "no repositories given: Smith verifies only that the token authenticates",
			"its scope is what you choose on the form; the default there, \"All repositories\", covers every repository of the account (or of the organisation chosen as resource owner)"
	case gitforge.ForgeGitLab:
		return "no repositories given: Smith verifies only that the token authenticates",
			"a GitLab personal access token reaches every project of the account within its scopes"
	}
	return "no repositories given: Smith cannot verify anything on a generic forge",
		"the token reaches whatever the forge granted it"
}

func repoListOrAll(repos []gitforge.Repo) string {
	if len(repos) == 0 {
		return "the repositories the sandbox needs"
	}
	return strings.Join(gitforge.RepoStrings(repos), ", ")
}

// maybeOpenForm opens the token page in the operator's browser: only in an
// interactive terminal (stdin is a TTY and the token is not piped in), only
// for GitHub and GitLab, only when xdg-open is on the PATH, and never with
// --no-open. The URL is printed in every case.
func (a *app) maybeOpenForm(p *core.ForgePlan, noOpen, fromStdin bool) {
	if noOpen || fromStdin || p.URL == "" || !stdinIsTerminal() {
		return
	}
	if p.Forge != gitforge.ForgeGitHub && p.Forge != gitforge.ForgeGitLab {
		return
	}
	open := browserOpener()
	if open == nil {
		return
	}
	if err := open(p.URL); err != nil {
		a.out().Note(fmt.Sprintf("could not open a browser: %v; open the URL by hand", err))
		return
	}
	a.out().Detail("opened in your browser")
}

// verifyGitForgeToken checks the token as the operator, as one step that
// waits on the forge; the check is the client core's (core.CheckForgeToken).
// With repositories every one must allow a push, or the profile is refused
// naming the failing repository. Without repositories the check is best
// effort: the forge is asked whether the token authenticates at all; a
// rejected token refuses, an unexpected answer warns and stores. A generic
// forge cannot be asked. The returned time is the expiry the forge
// reported, zero when it reported none.
func (a *app) verifyGitForgeToken(ctx context.Context, p *core.ForgePlan, token string) (time.Time, error) {
	u := a.out()
	n := len(p.Repos)
	title := "checking the token with " + p.Host
	if n > 0 {
		title = fmt.Sprintf("checking push access to %d %s on %s", n, plural(n, "repository", "repositories"), p.Host)
	}
	t := u.Begin(title)
	check, err := core.CheckForgeToken(ctx, newGitForgeVerifier(), p, token)
	if err != nil {
		t.Fail("")
		if check != nil {
			for _, l := range check.Lines {
				u.Detail(l)
			}
		}
		return time.Time{}, gitForgeRefusal(err, n > 0)
	}
	switch {
	case check.Unverified != "":
		t.Warn(fmt.Sprintf("the token could not be verified beyond authentication (%s); storing it anyway", check.Unverified))
		return time.Time{}, nil
	case check.Summary == "" && len(check.Warnings) > 0:
		// A generic forge: nothing could be asked, and the warning says so.
		t.Warn(check.Warnings[0])
		return time.Time{}, nil
	}
	t.Done(check.Summary)
	for _, l := range check.Lines {
		u.Detail(l)
	}
	for _, w := range check.Warnings {
		u.Note(w)
	}
	return check.ExpiresAt, nil
}

// gitForgeRefusal says the core's refusal of a token as this command does:
// what the forge answered, and with repositories the command to run again.
func gitForgeRefusal(err error, repos bool) error {
	e, ok := ops.As(err)
	cause := errors.Unwrap(err)
	if !ok || e.Code != core.CodeForgeRefused || cause == nil {
		return err
	}
	out := ops.Wrap(ops.CategoryPrecondition, cause, "refusing to store the token: "+cause.Error())
	switch {
	case repos && e.Remediation != "":
		out = out.WithRemediation(e.Remediation + ", then rerun the command")
	case e.Remediation != "":
		out = out.WithRemediation(e.Remediation)
	}
	return out
}

// profileExpiry picks the expiry to store: the one the forge reported when
// it is within the range the daemon accepts, else now plus --expires-in.
// The operator is told when the two differ.
func (a *app) profileExpiry(days int, reported time.Time) time.Time {
	expires, note := core.ForgeExpiryNamed(time.Now(), days, reported, fmt.Sprintf("--expires-in %d", days))
	if note != "" {
		a.out().Note(note)
	}
	return expires
}

// authAddGitForge runs the guided flow of `auth add --type git-forge`.
func (a *app) authAddGitForge(cmd *cobra.Command, alias string, f gitForgeFlags, fromStdin bool) error {
	ctx := cmd.Context()
	if !auth.ValidAlias(alias) {
		return ops.New(ops.CategoryInvalidInput, "profile alias must be lowercase letters, digits and '-', up to 48 characters")
	}
	plan, err := a.planGitForge(ctx, alias, f, cmd.Flags().Changed("allow-workflows"))
	if err != nil {
		return err
	}
	a.maybeOpenForm(plan, f.noOpen, fromStdin)
	token, err := a.readSecret(fromStdin, credentialPrompt(auth.TypeGitForge, alias))
	if err != nil {
		return err
	}
	if fromStdin && !a.out().Quiet() {
		// Without a prompt nothing separates the token page from the steps.
		a.out().Gap()
	}
	reported, err := a.verifyGitForgeToken(ctx, plan, token)
	if err != nil {
		return err
	}
	expires := a.profileExpiry(plan.Days, reported)
	id, err := a.gitForgeIdentity(ctx, alias, f.identity, fromStdin)
	if err != nil {
		return err
	}
	cl, err := a.connect(ctx)
	if err != nil {
		return err
	}
	defer cl.close()
	var view auth.View
	t := a.out().Begin("storing profile " + alias)
	err = cl.call(ctx, controlapi.MethodAuthAdd, core.ForgeAddParams(plan, token, expires, id), &view, nil, time.Minute)
	if err := t.End(err, "stored profile "+alias+", expires "+expires.Format("2006-01-02")); err != nil {
		return err
	}
	if id == nil && !a.json {
		a.out().Info(gitIdentityNote(alias))
	}
	if view.GitForge != nil && view.GitForge.Signing != nil {
		a.registerSigningKey(ctx, cl, plan, token, view.GitForge.Signing)
		if id == nil && !a.json {
			a.out().Info("signed commits show as verified only with a git identity on the profile")
		}
	}
	// The step line is the result (ADR-0030 D7); the profile with -v.
	if a.json || a.out().Verbose() {
		if err := a.renderProfile(&view); err != nil {
			return err
		}
	}
	a.next(ui.NextItem{Command: "smith project auth allow PROJECT " + alias, What: "stage the token into a project's sandboxes, for git and gh"},
		ui.NextItem{Command: "smith auth inspect " + alias, What: "the whole profile"})
	return nil
}

// authImportGitForge rotates a git-forge token: the template URL is rebuilt
// from the stored metadata (repositories may be none) by the client core
// (core.RenewForgePlan), the new token is verified like at add time, and
// running sandboxes bound to the profile are re-staged by the daemon.
func (a *app) authImportGitForge(cmd *cobra.Command, cl *client, view *auth.View, expiresIn string, fromStdin bool) error {
	ctx := cmd.Context()
	spec := view.GitForge
	days, err := gitforge.ParseExpiryDays(expiresIn)
	if err != nil {
		return invalidInput(err)
	}
	prof, err := jsonRoundTrip[core.AuthProfile](view)
	if err != nil {
		return ops.Wrap(ops.CategoryInternal, err, "the profile the daemon returned cannot be read")
	}
	// A key still unregistered (made by `auth set --signing`, or refused
	// by the old token) gets its chance with the new token: the plan then
	// asks for the account permission when the operator owns the token.
	plan, err := core.RenewForgePlan(ctx, newGitForgeVerifier(), &prof, days)
	if err != nil {
		return err
	}
	a.gitForgeHeader(view.Alias, spec.Host)
	if plan.OwnerNote != "" {
		a.out().Note(plan.OwnerNote)
	}
	list := plan.Repos
	switch spec.Forge {
	case gitforge.ForgeGitHub:
		if len(list) > 0 {
			a.out().Instruction("create the replacement token on this URL and tick "+repoListOrAll(list), plan.URL)
		} else {
			a.out().Instruction("create the replacement token on this URL (the profile has no repository list; the form defaults to \"All repositories\" of the account)", plan.URL)
		}
		if plan.Signing && !plan.OwnerIsOrg {
			a.out().Note("SSH signing keys is set to write: the new token registers the profile's commit signing key on your account")
		}
	case gitforge.ForgeGitLab:
		a.out().Instruction("create the replacement token on this URL (scopes "+strings.Join(gitforge.GitLabScopes, ", ")+")", plan.URL)
	default:
		a.out().Instruction(fmt.Sprintf("create a replacement token on %s for user %q with push access to %s", spec.Host, spec.Username, repoListOrAll(list)), "")
	}
	// Creating a token on the forge takes minutes; the connection is let go
	// for that time and dialed again for the import (see client.release).
	cl.release()
	token, err := a.readSecret(fromStdin, "paste the new token for git-forge profile "+view.Alias+" (nothing is echoed): ")
	if err != nil {
		return err
	}
	if fromStdin && !a.out().Quiet() {
		a.out().Gap()
	}
	reported, err := a.verifyGitForgeToken(ctx, plan, token)
	if err != nil {
		return err
	}
	expires := a.profileExpiry(days, reported)
	var res controlapi.AuthMutationResult
	t := a.out().Begin("replacing the token of " + view.Alias)
	err = cl.call(ctx, controlapi.MethodAuthImport, controlapi.AuthImportParams{Alias: view.Alias, Secret: token, ExpiresAt: &expires}, &res, nil, time.Minute)
	if err := t.End(err, "replaced the token of "+view.Alias+", expires "+expires.Format("2006-01-02")); err != nil {
		return err
	}
	// A key made by `auth set --signing`, or one the old token could not
	// register, gets its chance with the new token (ADR-0035 D2).
	if k := spec.Signing; plan.Signing && k != nil {
		a.registerSigningKey(ctx, cl, plan, token, k)
	}
	return a.renderMutation("auth_import", res, "still run with the previous credential")
}

// gitForgePairs renders the forge metadata for inspect. The owner is
// shown only when one was derived from the repositories.
func gitForgePairs(spec *auth.GitForgeSpec) [][2]string {
	perms := "(none recorded)"
	if len(spec.Permissions) > 0 {
		perms = strings.Join(spec.Permissions, " ")
	}
	repos := repoScopeNote(spec.Forge)
	if len(spec.Repos) > 0 {
		repos = strings.Join(spec.Repos, ", ")
	}
	pairs := [][2]string{
		{"forge", spec.Forge + " on " + spec.Host},
		{"username", spec.Username},
		{"repositories", repos},
	}
	if spec.Owner != "" {
		pairs = append(pairs, [2]string{"owner", spec.Owner + " (derived from the repositories)"})
	}
	pairs = append(pairs,
		[2]string{"permissions", perms},
		[2]string{"expires", spec.ExpiresAt.Format("2006-01-02") + " (" + daysLeft(spec.ExpiresAt) + ")"},
		gitForgeIdentityPair(spec),
	)
	if gitforge.SigningSupported(spec.Forge) {
		pairs = append(pairs, gitForgeSigningPair(spec))
	}
	return pairs
}

// repoScopeNote is the `repositories` value of inspect for a profile without
// a repository list: the scope was chosen on the form, not verified.
func repoScopeNote(forge string) string {
	switch forge {
	case gitforge.ForgeGitHub:
		return "(none listed: scope as chosen on the form, by default all repositories of the account)"
	case gitforge.ForgeGitLab:
		return "(none listed: a personal access token reaches every project of the account)"
	}
	return "(none listed: scope as granted on the forge, not verified)"
}

func daysLeft(t time.Time) string {
	left := time.Until(t)
	if left <= 0 {
		return "EXPIRED"
	}
	return fmt.Sprintf("%d days left", int(left.Hours()/24))
}
