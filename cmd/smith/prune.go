package main

import (
	"context"
	"fmt"
	"strings"

	core "github.com/darkodemic/smith/internal/client"

	"github.com/spf13/cobra"

	"github.com/darkodemic/smith/internal/cliout"
	"github.com/darkodemic/smith/internal/cliout/ui"
	"github.com/darkodemic/smith/internal/control"
	"github.com/darkodemic/smith/internal/controlapi"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/sandbox"
)

// `smith prune` (ADR-0022) removes the sandboxes of one project, or of the
// whole host with --all, in one command. It composes the control methods
// that `smith stop` and `smith destroy` already call (list, inspect, stop,
// purge plan, destroy) and adds no daemon method: each sandbox goes the
// same way as `smith stop` followed by `smith destroy`, the purge guard of
// ADR-0019 D4 included.

// pruneFlags are the flags of `smith prune`.
type pruneFlags struct {
	project                                  string
	all, apply, purge, yes, discardUnfetched bool
	// destroyAll says the prune runs as `smith destroy --all` (ADR-0024),
	// which is `prune --all --apply`; it changes only the command lines in
	// the output.
	destroyAll bool
}

// Outcomes of one sandbox after `smith prune --apply`.
const (
	// pruneDestroyed: the runtime is gone; data, grants and identity stay.
	pruneDestroyed = "destroyed"
	// prunePurged: the sandbox is gone for good.
	prunePurged = "purged"
	// pruneSkipped: the purge guard kept the sandbox; nothing was changed.
	pruneSkipped = "skipped"
	// pruneFailed: a step failed; the row's error says which and why.
	pruneFailed = "failed"
)

// The states of the purge guard in a prune plan (ADR-0019 D4). A sandbox
// that was not created from a local folder has none.
const (
	// guardOK: the work came back, the purge may go ahead.
	guardOK = "ok"
	// guardRefused: the purge would delete work; the sandbox is skipped.
	guardRefused = "refused"
	// guardAtStop: the runtime runs, so the comparison with the local
	// checkouts happens right before the stop, as in `smith stop`.
	guardAtStop = "at_stop"
	// guardDiscarded: --discard-unfetched turns the guard off.
	guardDiscarded = "discarded"
)

// pruneRow is one sandbox of the prune plan and, after --apply, its outcome.
type pruneRow struct {
	Name    string `json:"name"`
	ID      string `json:"id"`
	Project string `json:"project,omitempty"`
	Runtime string `json:"runtime"`
	// Stop says the runtime is live and is stopped first, because destroy
	// refuses a live runtime.
	Stop bool `json:"stop"`
	// Guard is the state of the purge guard with --purge, empty when it does
	// not apply; Refused is its reason when it refuses.
	Guard   string `json:"guard,omitempty"`
	Refused string `json:"refused,omitempty"`
	// Outcome, Error and Result are set by --apply.
	Outcome string              `json:"outcome,omitempty"`
	Error   *ops.Error          `json:"error,omitempty"`
	Result  *core.DestroyResult `json:"result,omitempty"`
	// dirs names the local folders of a sandbox `smith up` created from a
	// bound folder.
	dirs string
}

// pruneReport is the result of `smith prune`, the JSON envelope's data.
type pruneReport struct {
	// Scope is "project" or "all".
	Scope     string      `json:"scope"`
	Project   string      `json:"project,omitempty"`
	Purge     bool        `json:"purge"`
	Applied   bool        `json:"applied"`
	Sandboxes []*pruneRow `json:"sandboxes"`
}

func (a *app) pruneCommand() *cobra.Command {
	var f pruneFlags
	cmd := &cobra.Command{
		Use:   "prune",
		Short: "Stop and remove every sandbox of a project, or of the whole host with --all",
		Long: "The scope is always explicit: --project NAME, the project context (SMITH_PROJECT or the folder's `smith project use` binding), " +
			"or --all for every sandbox on the host, sandboxes without a project included. With none of them prune refuses. " +
			"Without --apply the sandboxes are only listed.\n" +
			"With --apply each sandbox goes the way of `smith stop` and then `smith destroy`: a running or paused runtime is stopped first, then removed; " +
			"with --purge its data, grants and SSH identity are deleted too. A sandbox `smith up` created from a local folder is purged only when its work came back (ADR-0019); " +
			"otherwise it is skipped and left as it was, unless --discard-unfetched is given. A failure on one sandbox does not stop the others; " +
			"the exit status is non-zero when any sandbox was skipped or failed.\n" +
			"--apply asks for confirmation on a terminal and refuses without one unless --yes is given. Resources no sandbox references any more are left to `smith gc`.",
		Args: noArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			return a.runPrune(cmd.Context(), f)
		},
	}
	cmd.Flags().StringVar(&f.project, "project", "", "remove only this project's sandboxes (default: the project context)")
	cmd.Flags().BoolVar(&f.all, "all", false, "remove every sandbox on the host, of every project and of none")
	cmd.Flags().BoolVar(&f.apply, "apply", false, "stop and remove the listed sandboxes instead of only listing them")
	cmd.Flags().BoolVar(&f.purge, "purge", false, "also delete persistent data, grants and identity, as smith destroy --purge does")
	cmd.Flags().BoolVar(&f.yes, "yes", false, "skip the interactive confirmation of --apply")
	cmd.Flags().BoolVar(&f.discardUnfetched, "discard-unfetched", false, "with --purge, also purge sandboxes created from a local folder whose commits or uncommitted changes never came back with smith fetch")
	return cmd
}

func (a *app) runPrune(ctx context.Context, f pruneFlags) error {
	if f.discardUnfetched && !f.purge {
		return ops.New(ops.CategoryInvalidInput, "--discard-unfetched only applies with --purge")
	}
	rep := &pruneReport{Scope: "all", Purge: f.purge, Sandboxes: []*pruneRow{}}
	var pc *projectContext
	if f.all {
		if f.project != "" {
			return ops.New(ops.CategoryInvalidInput, "--all and --project exclude each other")
		}
		a.header(a.cmdPath, "every sandbox on "+a.hostLabel())
	} else {
		var err error
		if pc, err = a.resolveProject(f.project); err != nil {
			return err
		}
		if pc == nil {
			return ops.New(ops.CategoryInvalidInput, "smith prune needs a scope and there is no project context here").
				WithRemediation("pass --project NAME for one project's sandboxes, or --all for every sandbox on this host; " +
					"in a folder bound with `smith project use` the folder's project applies")
		}
		a.announceProject(pc)
		rep.Scope, rep.Project = "project", pc.Name
	}
	cl, err := a.connect(ctx)
	if err != nil {
		return err
	}
	defer cl.close()
	var rows []sandbox.Summary
	if err := core.ListSandboxesInto(ctx, cl.Session, &rows); err != nil {
		return err
	}
	if pc != nil {
		rows = projectRows(rows, pc.Name)
	}
	for _, r := range rows {
		rep.Sandboxes = append(rep.Sandboxes, a.planPrune(ctx, cl, r, f))
	}
	if len(rep.Sandboxes) == 0 {
		if a.json {
			return cliout.WriteJSON(a.stdout, "prune", rep)
		}
		if pc != nil {
			a.out().Info("project " + pc.Name + " has no sandbox")
		} else {
			a.out().Info("no sandboxes")
		}
		return nil
	}
	if !a.json {
		a.printPrunePlan(rep)
	}
	if !f.apply {
		if a.json {
			return cliout.WriteJSON(a.stdout, "prune", rep)
		}
		a.out().Info("dry run: nothing was stopped or removed")
		what := "stop and remove the runtimes listed above; their data stays"
		if f.purge {
			what = "stop and delete the sandboxes listed above for good"
		}
		a.next(ui.NextItem{Command: pruneCommandLine(f, pc) + " --apply", What: what})
		return nil
	}
	// The confirmation may wait minutes for the operator; the connection is
	// let go and dialed again for the first call after the answer.
	cl.release()
	if err := a.confirmPrune(rep, f, pc); err != nil {
		return err
	}
	rep.Applied = true
	for _, row := range rep.Sandboxes {
		a.pruneSandbox(ctx, cl, row, f)
	}
	a.syncHerdr(ctx, cl, nil)
	return a.finishPrune(rep, f, pc)
}

// hostLabel names the host the daemon runs on, for the header.
func (a *app) hostLabel() string {
	if a.remote != "" {
		return "workstation " + a.remote
	}
	return "this host"
}

// needsStop reports whether destroy refuses a sandbox in this runtime
// state, so that prune stops it first. Destroy accepts STOPPED, FAILED,
// ARCHIVED and NEW (sandbox.Service.Destroy).
func needsStop(state string) bool {
	switch sandbox.RuntimeState(state) {
	case sandbox.RuntimeStopped, sandbox.RuntimeFailed, sandbox.RuntimeArchived, sandbox.RuntimeNew:
		return false
	}
	return true
}

// planPrune describes what --apply would do to one sandbox. The purge
// guard is evaluated here for a stopped sandbox, to show it in the list;
// --apply evaluates it again right before the first change.
func (a *app) planPrune(ctx context.Context, cl *client, s sandbox.Summary, f pruneFlags) *pruneRow {
	row := &pruneRow{Name: s.Name, ID: s.ID, Project: s.Project, Runtime: s.Runtime, Stop: needsStop(s.Runtime)}
	if !f.purge {
		return row
	}
	rec, err := localRecord(s.ID)
	switch {
	case err != nil:
		row.Guard, row.Refused = guardRefused, ops.Coerce(err).Message
	case rec == nil:
	case f.discardUnfetched:
		row.Guard, row.dirs = guardDiscarded, localDirs(rec)
	case row.Stop:
		row.Guard, row.dirs = guardAtStop, localDirs(rec)
	default:
		row.dirs = localDirs(rec)
		row.Guard = guardOK
		if err := a.guardPurge(ctx, cl.scoped(s.ID), s.Name, s.ID, false); err != nil {
			row.Guard, row.Refused = guardRefused, ops.Coerce(err).Message
		}
	}
	return row
}

// printPrunePlan writes the plan as a table on stdout.
func (a *app) printPrunePlan(rep *pruneReport) {
	table := make([][]string, 0, len(rep.Sandboxes))
	for _, r := range rep.Sandboxes {
		table = append(table, []string{r.Name, firstNonEmpty(r.Project, "-"), r.Runtime, pruneAction(r, rep.Purge), pruneNote(r)})
	}
	st := a.out().OutStyle()
	a.out().Table([]string{"NAME", "PROJECT", "RUNTIME", "ACTION", "NOTE"}, table, func(_, col int, cell string) string {
		switch {
		case col == 0:
			return st.Cyan(cell)
		case col == 2:
			return paintState(st, cell)
		case col == 3 && cell == "skip":
			return st.Yellow(cell)
		case col == 3 && strings.HasSuffix(cell, "purge"):
			return st.Red(cell)
		}
		return cell
	})
}

// pruneAction is the ACTION column: what --apply does to the sandbox.
func pruneAction(r *pruneRow, purge bool) string {
	if r.Guard == guardRefused {
		return "skip"
	}
	act := "remove runtime"
	if purge {
		act = "purge"
	}
	if r.Stop {
		return "stop, " + act
	}
	return act
}

// pruneNote is the NOTE column: the purge guard, when it applies.
func pruneNote(r *pruneRow) string {
	switch r.Guard {
	case guardRefused:
		return "purge refused: " + r.Refused
	case guardAtStop:
		return "work from " + r.dirs + " is compared right before the stop"
	case guardDiscarded:
		return "work from " + r.dirs + " is not checked (--discard-unfetched)"
	case guardOK:
		return "work from " + r.dirs + " came back"
	}
	return "-"
}

// pruneCommandLine repeats the scope and purge flags of this prune, for
// the Next block and remediations. A project from the context is left
// out, because the context still applies where the command runs.
func pruneCommandLine(f pruneFlags, pc *projectContext) string {
	line := "smith prune"
	switch {
	case f.all:
		line += " --all"
	case pc != nil && pc.Source == "--project":
		line += " --project " + pc.Name
	}
	if f.purge {
		line += " --purge"
	}
	if f.discardUnfetched {
		line += " --discard-unfetched"
	}
	return line
}

// confirmPrune asks before --apply changes anything: yes or no for runtimes
// only, and the scope typed out for a purge, which cannot be undone.
// Without a terminal, and in JSON mode, only --yes lets it through.
func (a *app) confirmPrune(rep *pruneReport, f pruneFlags, pc *projectContext) error {
	n := 0
	for _, r := range rep.Sandboxes {
		if r.Guard != guardRefused {
			n++
		}
	}
	if n == 0 || f.yes {
		return nil
	}
	what := fmt.Sprintf("%d %s", n, plural(n, "sandbox", "sandboxes"))
	c := bulkConfirm{command: "smith prune --apply", changes: "removes anything", review: pruneCommandLine(f, pc), yesFlags: "--apply --yes", noun: "prune",
		question: "Stop and remove the runtimes of " + what + " on " + a.hostLabel() + "? Their data, grants and identities stay"}
	if f.destroyAll {
		c.command, c.yesFlags, c.noun = "smith destroy --all", "--yes", "destroy"
	}
	if !f.purge {
		return a.confirmBulk(c)
	}
	if err := a.canAsk(c); err != nil {
		return err
	}
	u := a.out()
	word, question := "all", `Type "all" to confirm`
	if pc != nil {
		word, question = pc.Name, "Type the project name to confirm"
	}
	u.Note("this permanently deletes " + what + ": their volumes, registry entries, grants and SSH host identities")
	u.Question(question, "")
	line, err := a.readLine()
	u.Answered()
	if err != nil || line != word {
		return ops.New(ops.CategoryPrecondition, "purge not confirmed").
			WithRemediation("nothing was changed; type the exact word " + word + ", or pass --yes")
	}
	return nil
}

// pruneSandbox applies the plan to one sandbox and records the outcome in
// the row; a failure is reported and the command goes on with the next
// sandbox. Every call carries an idempotency key of its own sandbox.
func (a *app) pruneSandbox(ctx context.Context, base *client, row *pruneRow, f pruneFlags) {
	cl := base.scoped(row.ID)
	name := row.Name
	// guarded says the purge guard no longer stands in the way: no purge,
	// --discard-unfetched, or it has already let this sandbox through.
	guarded := !f.purge || f.discardUnfetched
	if row.Stop {
		// As in `smith stop`: a sandbox from a local folder is compared with
		// its checkouts while the runtime still runs, and the guard reads
		// that comparison. A refusal leaves the sandbox running, untouched.
		a.checkBeforeStop(ctx, cl, name)
		if !guarded {
			if err := a.guardPurge(ctx, cl, name, row.ID, false); err != nil {
				a.pruneSkip(row, err)
				return
			}
			guarded = true
		}
		if err := a.bulkStep("stopping "+name, "stopped "+name, "could not stop "+name, func(p func(control.Progress)) error {
			var info sandbox.SandboxInfo
			return cl.call(ctx, controlapi.MethodSandboxStop, controlapi.NameParams{Name: name}, &info, p, lifecycleTimeout)
		}); err != nil {
			row.fail(err)
			return
		}
	}
	confirm := ""
	if f.purge {
		plan, err := core.PurgePlan(ctx, cl.Session, name)
		if err == nil && plan.SandboxID != row.ID {
			err = ops.Newf(ops.CategoryConflict, "%s is no longer the sandbox that was listed (id %s, listed %s)", name, plan.SandboxID, row.ID).
				WithRemediation("run the prune again to list the sandboxes as they are now")
		}
		if err != nil {
			a.bulkFailLine("could not plan the purge of "+name, err)
			row.fail(err)
			return
		}
		if !guarded {
			if err := a.guardPurge(ctx, cl, name, plan.SandboxID, false); err != nil {
				a.pruneSkip(row, err)
				return
			}
		}
		confirm = plan.SandboxID
	}
	running, done, failed := "removing the runtime of "+name, "removed the runtime of "+name, "could not remove the runtime of "+name
	if f.purge {
		running, done, failed = "deleting "+name, "deleted "+name, "could not delete "+name
	}
	var result *core.DestroyResult
	if err := a.bulkStep(running, done, failed, func(p func(control.Progress)) error {
		var err error
		result, err = core.Destroy(ctx, cl.Session, name, f.purge, confirm, p)
		return err
	}); err != nil {
		row.fail(err)
		return
	}
	row.Result, row.Outcome = result, pruneDestroyed
	switch {
	case result.SandboxDeleted:
		row.Outcome = prunePurged
		forgetLocal(result.SandboxID)
	case !result.RuntimeRemoved:
		a.out().Detail("there was no runtime to remove")
	}
}

func (row *pruneRow) fail(err error) {
	row.Outcome, row.Error = pruneFailed, ops.Coerce(err)
}

// pruneSkip records and reports a sandbox the purge guard keeps.
func (a *app) pruneSkip(row *pruneRow, err error) {
	e := ops.Coerce(err)
	row.Outcome, row.Error = pruneSkipped, e
	u := a.out()
	u.Note("skipped " + row.Name + ", nothing was changed: " + e.Message)
	if e.Remediation != "" {
		u.Detail(e.Remediation)
	}
}

// finishPrune closes --apply: the JSON report, or a summary line, and a
// non-zero exit when any sandbox was skipped or failed. The exit code is
// the category of the first one.
func (a *app) finishPrune(rep *pruneReport, f pruneFlags, pc *projectContext) error {
	done := 0
	var missed []string
	var first *ops.Error
	for _, r := range rep.Sandboxes {
		if r.Outcome == pruneDestroyed || r.Outcome == prunePurged {
			done++
			continue
		}
		missed = append(missed, r.Name+" ("+r.Outcome+")")
		if first == nil {
			first = r.Error
		}
	}
	if a.json {
		return a.bulkJSON("prune", rep, first)
	}
	u := a.out()
	if done > 0 {
		verb := "removed the runtimes of"
		if f.purge {
			verb = "deleted"
		}
		u.Step(ui.OK, verb+" "+countText(done, len(rep.Sandboxes)))
	}
	var next []ui.NextItem
	if !f.purge && done > 0 {
		again := pruneCommandLine(f, pc) + " --purge"
		if f.destroyAll {
			again = "smith destroy --all --purge"
		}
		next = append(next, ui.NextItem{Command: again, What: "also delete their data, grants and SSH identities"})
	}
	if done > 0 {
		next = append(next, ui.NextItem{Command: "smith gc", What: "list leftover resources that no sandbox references"})
	}
	a.next(next...)
	return bulkFailure(first, missed, len(rep.Sandboxes), "not pruned", "what is already gone is not listed again")
}
