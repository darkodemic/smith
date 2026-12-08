package main

import (
	"context"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/darkodemic/smith/internal/cliout/ui"
	"github.com/darkodemic/smith/internal/controlapi"
	"github.com/darkodemic/smith/internal/localrepo"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/project"
	"github.com/darkodemic/smith/internal/remote"
	"github.com/darkodemic/smith/internal/repos"
	"github.com/darkodemic/smith/internal/transfer"
)

// Local repositories (ADR-0019): in a folder bound to a project, `smith up`
// transfers every git checkout of the folder from its local state, over the
// sandbox's pinned SSH alias, and a folder without any checkout as plain
// files over SFTP (section 9, B-b); `smith fetch` brings the agent's work
// back, and `smith destroy --purge` refuses to delete work that never came
// back.

// localFlags are the transfer choices of `smith up` (ADR-0019 D3 and
// section 9, decision A).
type localFlags struct {
	noDirty     bool
	noUntracked bool
}

func (f *localFlags) bind(cmd *cobra.Command) {
	cmd.Flags().BoolVar(&f.noDirty, "no-dirty", false, "local repositories: leave uncommitted changes of tracked files out (they are transferred by default)")
	cmd.Flags().BoolVar(&f.noUntracked, "no-untracked", false, "local repositories: leave untracked files out (they are transferred by default; ignored files never are, and names that look like credentials need a second yes)")
}

// git is the host git runner; tests replace it through app.gitFn.
func (a *app) git() localrepo.Runner {
	if a.gitFn != nil {
		return a.gitFn
	}
	return localrepo.ExecGit
}

// runRemote runs one command through ssh and returns its standard output.
func (a *app) runRemote(ctx context.Context, argv []string) (string, error) {
	if a.sshRunFn != nil {
		return a.sshRunFn(ctx, argv)
	}
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	var out, errOut strings.Builder
	cmd.Stdout, cmd.Stderr = &out, &errOut
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(errOut.String())
		if msg == "" {
			msg = err.Error()
		}
		return out.String(), ops.Newf(ops.CategoryBackend, "in the sandbox: %s", msg)
	}
	return out.String(), nil
}

// defaultExport are the managed SSH file locations the aliases use when a
// command has no SSH flags of its own (stop, destroy).
func defaultExport() exportFlags {
	return exportFlags{configFile: remote.DefaultConfigFile, knownHosts: remote.DefaultKnownHostsFile,
		identity: remote.DefaultIdentityFile, aliasPrefix: remote.DefaultAliasPrefix}
}

// maxFolderBytes is the most a folder without git may send (ADR-0019
// section 9): the same limit `smith get` applies by default.
const maxFolderBytes = int64(2) << 30

// localSources is what `smith up` transfers from the bound folder.
type localSources struct {
	dir       string
	checkouts []*localrepo.Checkout
	// folder is set for a bound folder without any git checkout.
	folder     *localrepo.FolderSnapshot
	folderName string
	// outside counts the files of a folder with checkouts that lie outside
	// all of them; they stay local.
	outside int
}

// empty reports whether nothing would travel.
func (s *localSources) empty() bool {
	return len(s.checkouts) == 0 && (s.folder == nil || len(s.folder.Files) == 0)
}

// localSourcesOf inspects the bound folder: every git checkout in it gets
// the name it has in /workspace (the name of the project repository it is a
// checkout of, otherwise the name of its folder; ADR-0019 section 7, D1),
// and a folder without any checkout is listed file by file. A context that
// is not a folder binding transfers nothing.
func (a *app) localSourcesOf(ctx context.Context, cl *client, pc *projectContext) (*localSources, error) {
	src := &localSources{}
	if pc == nil || pc.Dir == "" {
		return src, nil
	}
	src.dir = pc.Dir
	dirs, err := repos.FindCheckouts(pc.Dir)
	if err != nil {
		return nil, err
	}
	var view project.View
	if err := cl.call(ctx, controlapi.MethodProjectShow, controlapi.ProjectNameParams{Name: pc.Name}, &view, nil, time.Minute); err != nil && ops.CategoryOf(err) != ops.CategoryNotFound {
		return nil, err
	}
	projectURL := map[string]string{}
	for _, r := range view.Repos {
		projectURL[r.Name] = strings.TrimSuffix(r.URL, ".git")
	}
	if len(dirs) == 0 {
		return src, a.inspectFolder(ctx, pc, src, projectURL)
	}
	taken := map[string]string{}
	isCheckout := false
	for _, dir := range dirs {
		isCheckout = isCheckout || dir == pc.Dir
		c, err := localrepo.Inspect(ctx, a.git(), dir)
		if err != nil {
			return nil, err
		}
		if c.Origin != "" {
			for name, u := range projectURL {
				if u == strings.TrimSuffix(c.Origin, ".git") {
					c.Name = name
				}
			}
		}
		if !repos.ValidName(c.Name) {
			return nil, ops.Newf(ops.CategoryInvalidInput, "the checkout %s would land in /workspace/%s, which is not a usable directory name", tildePath(dir), c.Name).
				WithRemediation("rename the folder to letters, digits, '.', '_' and '-'")
		}
		if other, ok := taken[c.Name]; ok {
			return nil, ops.Newf(ops.CategoryInvalidInput, "the checkouts %s and %s would both land in /workspace/%s", tildePath(other), tildePath(dir), c.Name).
				WithRemediation("rename one of the folders")
		}
		if u, ok := projectURL[c.Name]; ok && u != strings.TrimSuffix(c.Origin, ".git") {
			return nil, ops.Newf(ops.CategoryInvalidInput, "the checkout %s would land in /workspace/%s, where the project clones %s", tildePath(dir), c.Name, u).
				WithRemediation("rename the folder, or remove the repository from the project with `smith project repo remove " + pc.Name + " " + c.Name + "`")
		}
		taken[c.Name] = dir
		src.checkouts = append(src.checkouts, c)
	}
	if !isCheckout {
		// The checkouts show up as nested repositories in this listing, so
		// what it counts are the loose files around them.
		if snap, err := localrepo.ListFolder(ctx, a.git(), pc.Dir, false); err == nil {
			src.outside = len(snap.Files)
		}
	}
	return src, nil
}

// inspectFolder lists a bound folder without git (ADR-0019 section 9).
func (a *app) inspectFolder(ctx context.Context, pc *projectContext, src *localSources, projectURL map[string]string) error {
	name := filepath.Base(pc.Dir)
	snap, err := localrepo.ListFolder(ctx, a.git(), pc.Dir, true)
	if err != nil {
		return err
	}
	if len(snap.Files) == 0 {
		src.folder = snap
		return nil
	}
	if !repos.ValidName(name) {
		return ops.Newf(ops.CategoryInvalidInput, "the folder %s would land in /workspace/%s, which is not a usable directory name", tildePath(pc.Dir), name).
			WithRemediation("rename the folder to letters, digits, '.', '_' and '-'")
	}
	if u, ok := projectURL[name]; ok {
		return ops.Newf(ops.CategoryInvalidInput, "the folder %s would land in /workspace/%s, where the project clones %s", tildePath(pc.Dir), name, u).
			WithRemediation("rename the folder, or remove the repository from the project with `smith project repo remove " + pc.Name + " " + name + "`")
	}
	if snap.Bytes > maxFolderBytes {
		return ops.Newf(ops.CategoryPrecondition, "%s holds %s in %d files, more than the %s a folder transfer moves", tildePath(pc.Dir), ui.Bytes(snap.Bytes), len(snap.Files), ui.Bytes(maxFolderBytes)).
			WithRemediation("add a .gitignore that leaves build output, dependencies and media out, then run `smith up` again")
	}
	src.folder, src.folderName = snap, name
	return nil
}

// describeCheckout is the detail line under a transferred checkout:
// "branch main · 3 uncommitted · 2 untracked · no origin".
func describeCheckout(c *localrepo.Checkout, lf localFlags, bullet string) string {
	var parts []string
	switch {
	case c.Branch != "":
		parts = append(parts, "branch "+c.Branch)
	case c.Head != "":
		parts = append(parts, "detached at "+c.Head[:min(12, len(c.Head))])
	}
	if n := len(c.Dirty); n > 0 {
		if lf.noDirty {
			parts = append(parts, fmt.Sprintf("%d uncommitted stay local (--no-dirty)", n))
		} else {
			parts = append(parts, fmt.Sprintf("%d uncommitted", n))
		}
	}
	if n := len(c.Untracked); n > 0 {
		if lf.noUntracked {
			parts = append(parts, fmt.Sprintf("%d untracked stay local (--no-untracked)", n))
		} else {
			parts = append(parts, fmt.Sprintf("%d untracked", n))
		}
	}
	if c.Origin == "" {
		parts = append(parts, "no origin")
	}
	parts = append(parts, "from "+tildePath(c.Dir))
	return strings.Join(parts, " "+bullet+" ")
}

// splitSecrets separates names that look like credentials from the rest.
func splitSecrets(paths []string) (plain, secret []string) {
	for _, p := range paths {
		if localrepo.SecretLike(p) {
			secret = append(secret, p)
		} else {
			plain = append(plain, p)
		}
	}
	return plain, secret
}

// confirmSecrets asks whether files that look like credentials travel too:
// a second yes on a terminal, never without one (ADR-0015, ADR-0019 D3).
func (a *app) confirmSecrets(label string, secret []string) (bool, error) {
	if len(secret) == 0 {
		return false, nil
	}
	list, look, them, stay := strings.Join(secret, ", "), "look like credentials", "them", "stay"
	if len(secret) == 1 {
		look, them, stay = "looks like a credential", "it", "stays"
	}
	if !a.interactive() {
		a.out().Note(fmt.Sprintf("%s: %s %s and %s local (no terminal to confirm)", label, list, look, stay))
		return false, nil
	}
	ok, err := a.prompter(a.stdin).Confirm(fmt.Sprintf("%s: %s %s. Transfer %s into the sandbox too?", label, list, look, them), false)
	if err != nil {
		return false, err
	}
	if !ok {
		a.out().Note(fmt.Sprintf("%s: %s %s and %s local (answered no)", label, list, look, stay))
	}
	return ok, nil
}

// selectUntracked picks the untracked files that travel: every one unless
// --no-untracked, except that names which look like credentials need a
// second yes (ADR-0019 section 9, decision A).
func (a *app) selectUntracked(c *localrepo.Checkout, lf localFlags) ([]string, error) {
	if lf.noUntracked || len(c.Untracked) == 0 {
		return nil, nil
	}
	plain, secret := splitSecrets(c.Untracked)
	ok, err := a.confirmSecrets(c.Name, secret)
	if err != nil || !ok {
		return plain, err
	}
	return append(plain, secret...), nil
}

// localTarget is the SSH side of a transfer, prepared once per sandbox.
type localTarget struct {
	sshPath, configFile, alias, workspace string
}

func (a *app) localTarget(ctx context.Context, name string, ef exportFlags) (*localTarget, error) {
	res, desc, err := a.sandboxTarget(ctx, name, ef)
	if err != nil {
		return nil, err
	}
	sshPath, err := a.lookSSH()
	if err != nil {
		return nil, err
	}
	workspace := desc.Workspace
	if workspace == "" {
		workspace = "/workspace"
	}
	return &localTarget{sshPath: sshPath, configFile: res.ConfigFile, alias: remote.SandboxAlias(ef.aliasPrefix, name), workspace: workspace}, nil
}

func (a *app) lookSSH() (string, error) {
	if a.sshRunFn != nil {
		return "ssh", nil
	}
	return lookSSH()
}

func (t *localTarget) repo(name string) localrepo.Target {
	return localrepo.Target{Alias: t.alias, Workspace: t.workspace, Name: name}
}

func (t *localTarget) gitEnv() []string {
	return []string{"GIT_SSH_COMMAND=" + localrepo.SSHCommand(t.sshPath, t.configFile)}
}

func (a *app) script(ctx context.Context, t *localTarget, script string) (string, error) {
	return a.runRemote(ctx, sshArgv(t.sshPath, t.configFile, t.alias, script))
}

// sftpArgv is the sftp invocation for the sandbox of t.
func (a *app) sftpArgv(t *localTarget) ([]string, error) {
	if a.sftpFn != nil {
		return transfer.Argv("sftp", t.configFile, t.alias), nil
	}
	p, err := lookSFTP()
	if err != nil {
		return nil, err
	}
	return transfer.Argv(p, t.configFile, t.alias), nil
}

// transferLocal moves what the bound folder holds into the running sandbox
// name, one step per checkout or folder: a checkout is prepared in the
// sandbox (the daemon's clone, or an empty repository), the whole local
// repository is pushed over it, the operator's branch is checked out and
// the uncommitted changes are applied (ADR-0019 D2); a folder without git
// is uploaded file by file. What arrived is returned even on a failure.
func (a *app) transferLocal(ctx context.Context, name string, ef exportFlags, src *localSources, lf localFlags) ([]localrepo.Repo, []localrepo.Folder, error) {
	t, err := a.localTarget(ctx, name, ef)
	if err != nil {
		return nil, nil, err
	}
	u := a.out()
	var done []localrepo.Repo
	for _, c := range src.checkouts {
		untracked, err := a.selectUntracked(c, lf)
		if err != nil {
			return done, nil, err
		}
		task := u.Begin("transferring " + c.Name)
		if err := task.End(a.pushCheckout(ctx, t, c, lf, untracked), "transferred "+c.Name); err != nil {
			return done, nil, err
		}
		u.Detail(describeCheckout(c, lf, u.ErrStyle().Bullet()))
		if c.Submodules {
			u.Note(c.Name + ": submodules are not transferred; initialize them in the sandbox if the agent needs them")
		}
		if c.OriginNote != "" {
			u.Note(c.Name + ": " + c.OriginNote)
		}
		done = append(done, localrepo.Repo{Name: c.Name, Dir: c.Dir})
	}
	if src.folder == nil || len(src.folder.Files) == 0 {
		return done, nil, nil
	}
	folder, err := a.uploadFolder(ctx, t, src)
	if err != nil {
		return done, nil, err
	}
	return done, []localrepo.Folder{*folder}, nil
}

// pushCheckout is the transfer of one checkout.
func (a *app) pushCheckout(ctx context.Context, t *localTarget, c *localrepo.Checkout, lf localFlags, untracked []string) error {
	wip, err := localrepo.Snapshot(ctx, a.git(), c, !lf.noDirty, untracked)
	if err != nil {
		return err
	}
	target := t.repo(c.Name)
	if _, err := a.script(ctx, t, localrepo.PrepareScript(target, c.Origin)); err != nil {
		return ops.Coerce(err).WithRemediation("the repository " + c.Name + " could not be prepared in the sandbox")
	}
	if c.Head != "" || wip != "" {
		args := append([]string{"push", "--quiet", "--no-verify", target.URL()}, localrepo.PushRefspecs(wip)...)
		if _, err := a.git()(ctx, c.Dir, t.gitEnv(), nil, args...); err != nil {
			return ops.Wrap(ops.CategoryBackend, err, "pushing "+tildePath(c.Dir)+" into the sandbox failed")
		}
	}
	if _, err := a.script(ctx, t, localrepo.FinishScript(target, c, wip != "")); err != nil {
		return ops.Coerce(err).WithRemediation("the repository " + c.Name + " arrived but its branch or uncommitted changes could not be applied")
	}
	return nil
}
