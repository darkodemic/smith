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
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/sandbox"
)

// Bulk lifecycle operations (ADR-0024). `--all` on start, stop, resume,
// pause, unpause, upgrade, agent stop, agent resume and destroy acts on
// every sandbox on the host, whatever the project context. The command
// lists the sandboxes, skips those its operation does not apply to (a skip
// is not a failure), asks first when the operation interrupts running
// agents, and sends every remaining sandbox through the code path of the
// single-sandbox command, one at a time, each with a client scoped to that
// sandbox. A failure does not stop the others; the exit status is the
// category of the first one. `smith prune` (ADR-0022) shares the
// confirmation, the step lines and the closing error with these commands,
// and `destroy --all` runs prune itself.

// Outcomes of one sandbox in a bulk operation.
const (
	// bulkDone: the operation succeeded on the sandbox.
	bulkDone = "done"
	// bulkSkipped: the operation does not apply to the sandbox in its
	// current state; it was left alone, which is not a failure.
	bulkSkipped = "skipped"
	// bulkFailed: the operation failed; the row's error says why.
	bulkFailed = "failed"
	// bulkRolledBack: an upgrade did not hold and the sandbox is back on
	// its previous image.
	bulkRolledBack = "rolled_back"
)

// bulkRow is one sandbox of a bulk operation and, once it ran, its outcome.
type bulkRow struct {
	Name    string `json:"name"`
	ID      string `json:"id"`
	Project string `json:"project,omitempty"`
	Runtime string `json:"runtime"`
	Agent   string `json:"agent"`
	// Skip says why the operation does not apply to the sandbox.
	Skip    string     `json:"skip,omitempty"`
	Outcome string     `json:"outcome,omitempty"`
	Error   *ops.Error `json:"error,omitempty"`
	// Result is what the single-sandbox command returns for the sandbox:
	// its SandboxInfo, or the upgrade report.
	Result any `json:"result,omitempty"`
	// note is the NOTE column of a sandbox the operation applies to.
	note string
	// blocked says the plan already knows the operation will be refused
	// (a failed upgrade preflight); the sandbox is still tried, so that
	// the daemon's refusal is its outcome.
	blocked bool
}

// bulkReport is the result of a bulk operation, the JSON envelope's data
// (kind "bulk").
type bulkReport struct {
	// Command is the command after `smith`: "stop", "agent stop".
	Command string `json:"command"`
	// Scope is always "all": every sandbox on the host.
	Scope string `json:"scope"`
	// Applied is false for a list or preflight that changed nothing.
	Applied   bool       `json:"applied"`
	Sandboxes []*bulkRow `json:"sandboxes"`
}

// bulkOp is one bulk operation as runBulk executes it.
type bulkOp struct {
	// action is the ACTION column of a sandbox the operation applies to.
	action string
	// skip says why the operation does not apply to a sandbox, "" when it
	// does.
	skip func(s sandbox.Summary) string
	// plan, when set, runs for every sandbox that is not skipped before the
	// list is shown (upgrade's preflight). It may skip the sandbox, set its
	// note and result, or fail it.
	plan func(ctx context.Context, cl *client, row *bulkRow)
	// dryRun stops after the list; dryInfo is its closing remark.
	dryRun  bool
	dryInfo string
	// confirm, when set, is asked before anything changes; yes skips it.
	confirm *bulkConfirm
	yes     bool
	// act runs the single-sandbox path on one sandbox. It may set the row's
	// result, and a failure outcome other than bulkFailed.
	act func(ctx context.Context, cl *client, row *bulkRow) error
	// done words the summary: "stopped" gives "stopped 2 sandboxes";
	// doneOne, when set, replaces it for a single sandbox.
	done, doneOne string
	// next is the Next block: after a dry run the command that applies it,
	// after the operation what to do now.
	next []ui.NextItem
	// herdr syncs the Herdr machines once the operation ran (ADR-0028).
	herdr bool
}

// runBulk lists every sandbox on the host and applies op to each one it
// takes, sequentially.
func (a *app) runBulk(ctx context.Context, op bulkOp) error {
	a.header(a.cmdPath, "every sandbox on "+a.hostLabel())
	cl, err := a.connect(ctx)
	if err != nil {
		return err
	}
	defer cl.close()
	var list []sandbox.Summary
	if err := core.ListSandboxesInto(ctx, cl.Session, &list); err != nil {
		return err
	}
	rep := &bulkReport{Command: strings.TrimPrefix(a.cmdPath, "smith "), Scope: "all", Sandboxes: []*bulkRow{}}
	for _, s := range list {
		row := &bulkRow{Name: s.Name, ID: s.ID, Project: s.Project, Runtime: s.Runtime, Agent: s.Agent, Skip: op.skip(s)}
		if row.Skip != "" {
			row.Outcome = bulkSkipped
		} else if op.plan != nil {
			op.plan(ctx, cl.scoped(s.ID), row)
		}
		rep.Sandboxes = append(rep.Sandboxes, row)
	}
	if len(rep.Sandboxes) == 0 {
		if a.json {
			return cliout.WriteJSON(a.stdout, "bulk", rep)
		}
		a.out().Info("no sandboxes")
		return nil
	}
	if !a.json {
		a.printBulkPlan(rep, op.action)
	}
	pending := 0
	for _, r := range rep.Sandboxes {
		if r.Outcome == "" {
			pending++
		}
	}
	if op.dryRun || pending == 0 {
		return a.closeBulkPlan(rep, op, pending)
	}
	if op.confirm != nil && !op.yes {
		c := *op.confirm
		// The question names the host (ADR-0033 D4): with a remote in
		// effect from the shell or the device, the count alone would not
		// say where the change happens.
		c.question = fmt.Sprintf(c.question, countText(pending, pending)+" on "+a.hostLabel())
		// The operator may take a while; the connection is dialed again
		// for the first call after the answer.
		cl.release()
		if err := a.confirmBulk(c); err != nil {
			return err
		}
	}
	rep.Applied = true
	for _, row := range rep.Sandboxes {
		if row.Outcome != "" {
			continue
		}
		if err := op.act(ctx, cl.scoped(row.ID), row); err != nil {
			if row.Outcome == "" {
				row.Outcome = bulkFailed
			}
			row.Error = ops.Coerce(err)
			continue
		}
		row.Outcome = bulkDone
	}
	if op.herdr {
		a.syncHerdr(ctx, cl, nil)
	}
	return a.finishBulk(rep, op)
}

// printBulkPlan writes the sandboxes and what the operation does to each as
// a table on stdout.
func (a *app) printBulkPlan(rep *bulkReport, action string) {
	table := make([][]string, 0, len(rep.Sandboxes))
	for _, r := range rep.Sandboxes {
		act, note := action, firstNonEmpty(r.note, "-")
		switch r.Outcome {
		case bulkSkipped:
			act, note = "skip", r.Skip
		case bulkFailed:
			act, note = "-", "error: "+r.Error.Message
		}
		table = append(table, []string{r.Name, firstNonEmpty(r.Project, "-"), r.Runtime, r.Agent, act, note})
	}
	st := a.out().OutStyle()
	a.out().Table([]string{"NAME", "PROJECT", "RUNTIME", "AGENT", "ACTION", "NOTE"}, table, func(_, col int, cell string) string {
		switch {
		case col == 0:
			return st.Cyan(cell)
		case col == 2 || col == 3:
			return paintState(st, cell)
		case col == 4 && cell == "skip":
			return st.Dim(cell)
		case col == 5 && strings.HasPrefix(cell, "error: "):
			return st.Red(cell)
		}
		return cell
	})
}

// closeBulkPlan ends a bulk operation that changed nothing: a preflight
// (upgrade without --apply), or a list in which every sandbox is skipped.
func (a *app) closeBulkPlan(rep *bulkReport, op bulkOp, pending int) error {
	first, missed, tried := rep.failures()
	if a.json {
		return a.bulkJSON("bulk", rep, first)
	}
	switch {
	case op.dryRun:
		u := a.out()
		u.Info(op.dryInfo)
		blocked := 0
		for _, r := range rep.Sandboxes {
			if r.blocked {
				blocked++
			}
		}
		// Only upgrade has a dry run, and only its preflight blocks.
		if blocked > 0 {
			u.Note(countText(blocked, blocked) + " cannot be upgraded until the failing checks are cleared; `smith upgrade NAME` shows the checks of one sandbox")
		}
		if pending > blocked {
			a.next(op.next...)
		}
	case first == nil:
		a.out().Info("nothing to do: the list above says why each sandbox is skipped")
	}
	return bulkFailure(first, missed, tried, "failed", "what is already done is skipped then")
}

// finishBulk closes an applied bulk operation: the JSON report, or a
// summary line and the Next block, and the first failure's exit status.
func (a *app) finishBulk(rep *bulkReport, op bulkOp) error {
	first, missed, tried := rep.failures()
	if a.json {
		return a.bulkJSON("bulk", rep, first)
	}
	done, skipped := 0, 0
	for _, r := range rep.Sandboxes {
		switch r.Outcome {
		case bulkDone:
			done++
		case bulkSkipped:
			skipped++
		}
	}
	if done > 0 {
		phrase := op.done
		if done == 1 && op.doneOne != "" {
			phrase = op.doneOne
		}
		line := phrase + " " + countText(done, tried)
		if skipped > 0 {
			line += fmt.Sprintf(", %d skipped", skipped)
		}
		a.out().Step(ui.OK, line)
		a.next(op.next...)
	}
	return bulkFailure(first, missed, tried, "failed", "what is already done is skipped then")
}

// failures returns the first failure of a bulk report, the sandboxes that
// failed, and how many sandboxes the operation took (every one not
// skipped).
func (rep *bulkReport) failures() (first *ops.Error, missed []string, tried int) {
	for _, r := range rep.Sandboxes {
		switch r.Outcome {
		case bulkSkipped:
			continue
		case bulkFailed, bulkRolledBack:
			name := r.Name
			if r.Outcome == bulkRolledBack {
				name += " (rolled back)"
			}
			missed = append(missed, name)
			if first == nil {
				first = r.Error
			}
		}
		tried++
	}
	return first, missed, tried
}

// countText words a count of sandboxes for a summary: "2 sandboxes", or
// "2 of 3 sandboxes" when not all of them.
func countText(n, of int) string {
	if n == of {
		return fmt.Sprintf("%d %s", n, plural(n, "sandbox", "sandboxes"))
	}
	return fmt.Sprintf("%d of %d %s", n, of, plural(of, "sandbox", "sandboxes"))
}

// bulkJSON writes the report of a bulk command (prune and every --all) and
// turns the first failure into the exit status alone: the report already
// carries every error, so no second envelope follows it.
func (a *app) bulkJSON(kind string, report any, first *ops.Error) error {
	if err := cliout.WriteJSON(a.stdout, kind, report); err != nil {
		return err
	}
	if first != nil {
		return exitCodeError{code: first.Category.ExitCode()}
	}
	return nil
}

// bulkFailure is the closing error of a bulk command in text, with the
// category of the first failure, or nil when nothing failed.
func bulkFailure(first *ops.Error, missed []string, total int, verb, again string) error {
	if first == nil {
		return nil
	}
	return ops.Newf(first.Category, "%d of %d %s %s: %s", len(missed), total, plural(total, "sandbox", "sandboxes"), verb, strings.Join(missed, ", ")).
		WithRemediation("the lines above say why; once that is resolved, run the same command again: " + again)
}

// bulkConfirm is the question a bulk command asks before it changes
// anything, and how it refuses when it cannot ask.
type bulkConfirm struct {
	// command is the command as the operator typed it: "smith stop --all".
	command string
	// changes completes "asks before it ...": "stops anything".
	changes string
	// review is a command that shows what would change, for the
	// remediation.
	review string
	// yesFlags is what to pass to skip the question: "--yes".
	yesFlags string
	// noun names the operation in the refusal: "stop not confirmed".
	noun string
	// question is the yes/no question; runBulk fills in the count.
	question string
}

// canAsk refuses a confirmation that has no one to ask: in JSON mode and
// without a terminal only the yes flag lets a bulk command through.
func (a *app) canAsk(c bulkConfirm) error {
	if a.json {
		return ops.New(ops.CategoryPrecondition, c.command+" needs --yes in JSON mode").
			WithRemediation("review `" + c.review + "` first, then pass " + c.yesFlags)
	}
	if !a.interactive() {
		return ops.New(ops.CategoryPrecondition, c.command+" asks before it "+c.changes+" and there is no terminal to ask on, or asking is off").
			WithRemediation("run it on a terminal, or review `" + c.review + "` first and pass " + c.yesFlags)
	}
	return nil
}

// confirmBulk asks the yes/no question of a bulk command; no is the
// default, and anything but yes changes nothing.
func (a *app) confirmBulk(c bulkConfirm) error {
	if err := a.canAsk(c); err != nil {
		return err
	}
	ok, err := a.prompter(a.stdin).Confirm(c.question, false)
	if err != nil {
		return ops.New(ops.CategoryPrecondition, "no answer to the "+c.noun+" confirmation").
			WithRemediation("nothing was changed; answer on the terminal, or pass --yes")
	}
	if !ok {
		return ops.New(ops.CategoryPrecondition, c.noun+" not confirmed").
			WithRemediation("nothing was changed; answer yes, or pass --yes")
	}
	return nil
}

// bulkStep runs one call on one sandbox of a bulk command as a UI step.
func (a *app) bulkStep(running, done, failed string, fn func(progress func(control.Progress)) error) error {
	t := a.out().Begin(running)
	return a.bulkEnd(t, fn(a.progressPrinter()), done, failed)
}

// stepEnd closes the running step of one sandbox: done on success, and on
// failure either the error that ends a single-sandbox command (endStep) or
// a reported failure after which a bulk command goes on (app.bulkEnd).
type stepEnd func(t *ui.Task, err error, done, failed string) error

// endStep closes the step of a single-sandbox command.
func endStep(t *ui.Task, err error, done, _ string) error {
	return t.End(err, done)
}

// bulkEnd closes the step of one sandbox in a bulk command. A failure ends
// the step with its reason, which also shows with -q, and the fix under
// it, because the command goes on with the next sandbox.
func (a *app) bulkEnd(t *ui.Task, err error, done, failed string) error {
	if err == nil {
		t.Done(done)
		return nil
	}
	e := ops.Coerce(err)
	t.Fail(failed + ": " + e.Message)
	if e.Remediation != "" {
		a.out().Detail("fix: " + e.Remediation)
	}
	return err
}

// bulkFailLine reports a failure of a bulk command outside a step.
func (a *app) bulkFailLine(text string, err error) {
	e := ops.Coerce(err)
	a.out().Step(ui.Failed, text+": "+e.Message)
	if e.Remediation != "" {
		a.out().Detail("fix: " + e.Remediation)
	}
}

// refOrAll validates the positional argument of a command with --all:
// with --all there is none, because --all names every sandbox on the host;
// without it, what the command always took.
func refOrAll(all *bool, without cobra.PositionalArgs) cobra.PositionalArgs {
	return func(cmd *cobra.Command, args []string) error {
		if !*all {
			return without(cmd, args)
		}
		if len(args) > 0 {
			return ops.New(ops.CategoryInvalidInput, "--all and a sandbox name exclude each other").
				WithRemediation("name one sandbox, or pass --all for every sandbox on the host")
		}
		return nil
	}
}

// refusal is a flag that makes no sense for many sandboxes at once, and
// what to do instead.
type refusal struct {
	flag, why string
}

// refuseWithAll refuses the flags of refusals that were given together
// with --all, and a --yes that only --all reads given without it.
func refuseWithAll(cmd *cobra.Command, all bool, refusals ...refusal) error {
	if !all {
		if f := cmd.Flags().Lookup("yes"); f != nil && f.Changed {
			return ops.New(ops.CategoryInvalidInput, "--yes only applies with --all").
				WithRemediation("--yes skips the confirmation of --all; a command on one sandbox asks nothing")
		}
		return nil
	}
	for _, r := range refusals {
		if cmd.Flags().Changed(r.flag) {
			return ops.Newf(ops.CategoryInvalidInput, "--%s does not apply with --all", r.flag).WithRemediation(r.why)
		}
	}
	return nil
}
