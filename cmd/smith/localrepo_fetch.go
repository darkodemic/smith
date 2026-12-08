package main

import (
	"context"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"

	core "github.com/darkodemic/smith/internal/client"

	"github.com/spf13/cobra"

	"github.com/darkodemic/smith/internal/cliout"
	"github.com/darkodemic/smith/internal/cliout/ui"
	"github.com/darkodemic/smith/internal/control"
	"github.com/darkodemic/smith/internal/controlapi"
	"github.com/darkodemic/smith/internal/localrepo"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/sandbox"
)

// fetchCommand is `smith fetch [NAME|N]` (ADR-0019 D4, section 9).
func (a *app) fetchCommand() *cobra.Command {
	var f exportFlags
	cmd := &cobra.Command{
		Use:   "fetch" + sandboxRefUse,
		Short: "Bring the agent's work back from a sandbox that smith up created from a local folder",
		Long: "For a git checkout, fetches every sandbox branch into refs/remotes/smith-<sandbox>/ of the local checkout it came from; " +
			"nothing else changes locally (no remote is added, no branch moves). Merge, cherry-pick or diff from there. Uncommitted changes in the sandbox do not travel; the command says where they are.\n" +
			"For a folder without git, writes the sandbox's state of the folder to <folder>.smith-<sandbox>/ next to it, never over the original; compare the two with `diff -ru`. " +
			"Each fetch replaces that directory. Nothing that comes back is executable.\n" +
			"A stopped sandbox is started without its agent for the fetch and stopped again, a paused one unpaused and paused again.",
		Args: optionalArg,
		RunE: func(cmd *cobra.Command, args []string) error {
			return a.runFetch(cmd.Context(), args, f)
		},
	}
	f.bind(cmd, true)
	return cmd
}

func (a *app) runFetch(ctx context.Context, args []string, f exportFlags) error {
	if err := checkIdentity(f.identity); err != nil {
		return err
	}
	name, err := a.sandboxRef(ctx, args)
	if err != nil {
		return err
	}
	cl, err := a.connect(ctx)
	if err != nil {
		return err
	}
	defer cl.close()
	var info sandbox.SandboxInfo
	if err := core.InspectSandboxInto(ctx, cl.Session, name, false, &info); err != nil {
		return err
	}
	rec, err := localRecord(info.Sandbox.ID)
	if err != nil {
		return err
	}
	if rec == nil {
		return ops.Newf(ops.CategoryNotFound, "%s was not created from a local folder on this machine", name).
			WithRemediation("only `smith up` in a folder bound to the project transfers local repositories; with a git-forge grant the agent pushes and opens a pull request instead")
	}
	// A fetch needs the runtime. One that is stopped is started without
	// its agent and stopped again afterwards; the check then happened right
	// before that stop, which is what `destroy --purge` needs.
	restore, verb := "", ""
	switch sandbox.RuntimeState(info.Sandbox.ObservedRuntimeState) {
	case sandbox.RuntimeStopped:
		if err := a.step("starting "+name+" without its agent for the fetch", "started "+name+" without its agent", func(p func(control.Progress)) error {
			return cl.call(ctx, controlapi.MethodSandboxStart, controlapi.StartParams{Name: name, NoAgent: true}, &info, p, lifecycleTimeout)
		}); err != nil {
			return err
		}
		restore, verb = controlapi.MethodSandboxStop, "stopp"
	case sandbox.RuntimePaused:
		if err := a.step("unpausing "+name+" for the fetch", "unpaused "+name, func(p func(control.Progress)) error {
			return cl.call(ctx, controlapi.MethodSandboxUnpause, controlapi.NameParams{Name: name}, &info, p, lifecycleTimeout)
		}); err != nil {
			return err
		}
		restore, verb = controlapi.MethodSandboxPause, "paus"
	}
	ferr := a.fetchAll(ctx, name, f, rec)
	if restore != "" {
		if err := a.step(verb+"ing "+name+" again", verb+"ed "+name+" again", func(p func(control.Progress)) error {
			return cl.call(ctx, restore, controlapi.NameParams{Name: name}, &info, p, lifecycleTimeout)
		}); err != nil && ferr == nil {
			ferr = err
		}
		if ferr == nil && restore == controlapi.MethodSandboxStop {
			now := time.Now().UTC()
			rec.CheckedAt = &now
		}
	}
	if err := localrepo.Update(localrepo.DefaultStatePath(), func(cur *localrepo.State) error {
		cur.Sandboxes[info.Sandbox.ID] = rec
		return nil
	}); err != nil && ferr == nil {
		ferr = err
	}
	return ferr
}

// fetchAll brings back every checkout and folder of a record.
func (a *app) fetchAll(ctx context.Context, name string, f exportFlags, rec *localrepo.Record) error {
	t, err := a.localTarget(ctx, name, f)
	if err != nil {
		return err
	}
	u := a.out()
	namespace := "smith-" + name
	for _, r := range rec.Repos {
		if _, err := os.Stat(r.Dir); err != nil {
			return ops.Newf(ops.CategoryPrecondition, "the local checkout %s of %s is gone", tildePath(r.Dir), r.Name).
				WithRemediation("restore it, or pass --discard-unfetched to `smith destroy --purge` if the work is not needed")
		}
		task := u.Begin("fetching " + r.Name)
		// fsckObjects: the pack comes from the sandbox, the untrusted side;
		// git's own check runs before anything is checked out or merged.
		// --prune: the namespace is reused when a sandbox name is, so refs
		// of an earlier sandbox under the same name do not linger.
		_, err := a.git()(ctx, r.Dir, t.gitEnv(), nil, "-c", "fetch.fsckObjects=true", "fetch", "--quiet", "--no-tags", "--prune", t.repo(r.Name).URL(), localrepo.FetchRefspec(namespace))
		if err != nil {
			return task.End(ops.Wrap(ops.CategoryBackend, err, "fetching "+r.Name+" from the sandbox failed"), "")
		}
		task.Discard()
	}
	statuses, folders, err := a.checkLocal(ctx, t, rec)
	if err != nil {
		return err
	}
	report := fetchReport{Sandbox: name, Repos: []fetchedRepo{}, Folders: []fetchedFolder{}}
	for _, r := range rec.Repos {
		branches := make([]string, 0, len(statuses[r.Name].Branches))
		for b := range statuses[r.Name].Branches {
			branches = append(branches, namespace+"/"+b)
		}
		sort.Strings(branches)
		report.Repos = append(report.Repos, fetchedRepo{Name: r.Name, Dir: r.Dir, Refs: branches})
		u.Step(ui.OK, "fetched "+r.Name+" into "+tildePath(r.Dir))
		u.Detail(strings.Join(branches, ", "))
	}
	if len(rec.Uncommitted) > 0 {
		u.Note(fmt.Sprintf("uncommitted changes in the sandbox did not travel: %s; commit them there (`smith ssh %s`) and fetch again", strings.Join(rec.Uncommitted, ", "), a.ref(name)))
	}
	var next []ui.NextItem
	if len(rec.Repos) > 0 {
		r := rec.Repos[0]
		// The branch name is the agent's choice; quoted, so a name with
		// shell metacharacters cannot turn the hint into a command.
		next = append(next, ui.NextItem{Command: "git -C " + tildePath(r.Dir) + " log --oneline " + localrepo.Quote("..smith-"+name+"/"+firstBranch(statuses[r.Name])), What: "what the agent committed"})
	}
	for i := range rec.Folders {
		fo := &rec.Folders[i]
		res, err := a.fetchFolder(ctx, t, name, fo, folders[fo.Name])
		if err != nil {
			return err
		}
		report.Folders = append(report.Folders, res)
		if res.FetchedTo != "" {
			next = append(next, ui.NextItem{Command: "diff -ru " + tildePath(fo.Dir) + " " + tildePath(res.FetchedTo), What: "what the agent changed"})
		}
	}
	// Folder fetches moved the base, so what is unfetched is computed again.
	rec.Unfetched = rec.Unfetched[:0]
	for _, r := range rec.Repos {
		for _, b := range localrepo.Missing(ctx, a.git(), r.Dir, statuses[r.Name]) {
			rec.Unfetched = append(rec.Unfetched, r.Name+": "+b)
		}
	}
	for _, fo := range rec.Folders {
		if c := localrepo.CompareFolder(fo.Base, folders[fo.Name]); !c.Empty() {
			rec.Unfetched = append(rec.Unfetched, fo.Name+": "+c.String())
		}
	}
	if a.json {
		report.Unfetched, report.Uncommitted = rec.Unfetched, rec.Uncommitted
		return cliout.WriteJSON(a.stdout, "fetch", report)
	}
	a.next(next...)
	return nil
}

// fetchReport is the JSON result of `smith fetch`.
type fetchReport struct {
	Sandbox     string          `json:"sandbox"`
	Repos       []fetchedRepo   `json:"repos"`
	Folders     []fetchedFolder `json:"folders"`
	Unfetched   []string        `json:"unfetched,omitempty"`
	Uncommitted []string        `json:"uncommitted,omitempty"`
}

type fetchedRepo struct {
	Name string   `json:"name"`
	Dir  string   `json:"dir"`
	Refs []string `json:"refs"`
}

type fetchedFolder struct {
	Name string `json:"name"`
	Dir  string `json:"dir"`
	// FetchedTo is the directory the sandbox state was written to; empty
	// when nothing changed since the transfer.
	FetchedTo string   `json:"fetched_to,omitempty"`
	Changed   []string `json:"changed"`
	Added     []string `json:"added"`
	Deleted   []string `json:"deleted"`
}

// firstBranch is the branch a log hint points at: main or master when the
// sandbox has one, else the first by name.
func firstBranch(st localrepo.SandboxStatus) string {
	for _, b := range []string{"main", "master"} {
		if _, ok := st.Branches[b]; ok {
			return b
		}
	}
	names := make([]string, 0, len(st.Branches))
	for b := range st.Branches {
		names = append(names, b)
	}
	sort.Strings(names)
	if len(names) == 0 {
		return "HEAD"
	}
	return names[0]
}

// initLocalNote is what `smith init` says about checkouts without origin:
// they are not project repositories, `smith up` copies them.
func initLocalNote(dirs []string) string {
	if len(dirs) == 1 {
		return tildePath(dirs[0]) + " is a git repository without origin: " +
			"`smith up` in this folder copies it into each new sandbox over SSH, with its history and uncommitted files"
	}
	names := make([]string, 0, len(dirs))
	for _, d := range dirs {
		names = append(names, tildePath(d))
	}
	return fmt.Sprintf("%d git repositories without origin (%s): ", len(dirs), strings.Join(names, ", ")) +
		"`smith up` in this folder copies them into each new sandbox over SSH, with their history and uncommitted files"
}
