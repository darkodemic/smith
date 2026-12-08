package main

import (
	"context"
	"strings"

	core "github.com/darkodemic/smith/internal/client"

	"github.com/darkodemic/smith/internal/cliout/ui"
	"github.com/darkodemic/smith/internal/controlapi"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/sandbox"
)

// lifecycleBulk is the --all form of one lifecycle command that goes
// through simpleSandboxCommand.
type lifecycleBulk struct {
	// action is the ACTION column of a sandbox the operation applies to.
	action string
	// all is the help text of --all.
	all string
	// long is the paragraph --all adds to the command's long help.
	long string
	skip func(s sandbox.Summary) string
	// confirm, when set, is asked before anything changes, and the
	// command gets --yes to skip it. Its question has a %s for the count.
	confirm *bulkConfirm
	// done and doneOne word the summary, as in bulkOp.
	done, doneOne string
	next          []ui.NextItem
	// refuse lists the command's flags that do not apply with --all.
	refuse []refusal
}

// lifecycleAct sends one sandbox of a bulk operation through the path of
// the single-sandbox command.
func (a *app) lifecycleAct(method string, buildParams func(name string) any) func(context.Context, *client, *bulkRow) error {
	return func(ctx context.Context, cl *client, row *bulkRow) error {
		info, err := a.runLifecycle(ctx, cl, method, row.Name, buildParams(row.Name), a.bulkEnd)
		if err == nil {
			row.Result = info
		}
		return err
	}
}

// interruptConfirm is the confirmation of a bulk command that interrupts
// running agents.
func interruptConfirm(command, noun, changes, question string) *bulkConfirm {
	return &bulkConfirm{command: command, changes: changes, review: "smith list --all", yesFlags: "--yes", noun: noun, question: question}
}

// The skip rules follow what the daemon accepts for each operation
// (sandbox.Service): what it would refuse, or do nothing for, is skipped.

// skipStop takes every live runtime, the states destroy refuses
// (needsStop); stop does nothing for a stopped one.
func skipStop(s sandbox.Summary) string {
	switch {
	case needsStop(s.Runtime):
		return ""
	case sandbox.RuntimeState(s.Runtime) == sandbox.RuntimeStopped:
		return "already stopped"
	}
	return "not running"
}

// skipStart takes what start accepts: a stopped or failed runtime.
func skipStart(s sandbox.Summary) string {
	switch sandbox.RuntimeState(s.Runtime) {
	case sandbox.RuntimeStopped, sandbox.RuntimeFailed:
		return ""
	case sandbox.RuntimeRunning, sandbox.RuntimeStarting:
		return "already running"
	}
	return stateSkip(s.Runtime)
}

// skipResume takes what resume changes: a stopped or failed runtime is
// started, a paused one unpaused; a running one it leaves as it is.
func skipResume(s sandbox.Summary) string {
	switch sandbox.RuntimeState(s.Runtime) {
	case sandbox.RuntimeStopped, sandbox.RuntimeFailed, sandbox.RuntimePaused:
		return ""
	case sandbox.RuntimeRunning:
		return "already running"
	}
	return stateSkip(s.Runtime)
}

// skipPause takes a running runtime, the only one pause accepts.
func skipPause(s sandbox.Summary) string {
	switch sandbox.RuntimeState(s.Runtime) {
	case sandbox.RuntimeRunning:
		return ""
	case sandbox.RuntimePaused:
		return "already paused"
	}
	return "not running"
}

// skipUnpause takes a paused runtime, the only one unpause accepts.
func skipUnpause(s sandbox.Summary) string {
	if sandbox.RuntimeState(s.Runtime) == sandbox.RuntimePaused {
		return ""
	}
	return "not paused"
}

// skipAgentStop takes a running runtime whose agent runs, starts or is
// stopping; agent stop does nothing for any other agent state and refuses
// a runtime that is not running.
func skipAgentStop(s sandbox.Summary) string {
	if sandbox.RuntimeState(s.Runtime) != sandbox.RuntimeRunning {
		return "not running"
	}
	switch sandbox.AgentState(s.Agent) {
	case sandbox.AgentRunning, sandbox.AgentStarting, sandbox.AgentStopping:
		return ""
	}
	return "agent not running"
}

// skipAgentResume takes a running runtime whose agent is stopped, failed
// or never started, the states agent resume starts an agent from.
func skipAgentResume(s sandbox.Summary) string {
	if sandbox.RuntimeState(s.Runtime) != sandbox.RuntimeRunning {
		return "not running"
	}
	switch sandbox.AgentState(s.Agent) {
	case sandbox.AgentStopped, sandbox.AgentNone, sandbox.AgentFailed:
		return ""
	case sandbox.AgentStopping:
		return "agent stopping"
	}
	return "agent already running"
}

// skipUpgrade takes a running or stopped runtime, the states the upgrade
// preflight accepts; the preflight then skips a sandbox that already runs
// the target image.
func skipUpgrade(s sandbox.Summary) string {
	switch sandbox.RuntimeState(s.Runtime) {
	case sandbox.RuntimeRunning, sandbox.RuntimeStopped:
		return ""
	}
	return stateSkip(s.Runtime)
}

// stateSkip is the skip reason for a runtime state an operation does not
// take and does not name itself.
func stateSkip(state string) string {
	switch sandbox.RuntimeState(state) {
	case sandbox.RuntimeRunning:
		return "running"
	case sandbox.RuntimeStopped:
		return "stopped"
	case sandbox.RuntimePaused:
		return "paused"
	case sandbox.RuntimeFailed:
		return "failed"
	case sandbox.RuntimeArchived:
		return "archived"
	case sandbox.RuntimeNew:
		return "not provisioned"
	}
	return "in transition"
}

// attachNext is the Next block after a bulk command that leaves agents
// running.
var attachNext = []ui.NextItem{{Command: "smith attach NAME", What: "open the terminal of one sandbox's agent"}}

func stopBulk() lifecycleBulk {
	return lifecycleBulk{
		action: "stop",
		all:    "stop every running or paused sandbox on the host, after a confirmation; the others are listed as skipped",
		long: "With --all every sandbox on the host whose runtime is live (running, paused or in transition) is stopped, one at a time, " +
			"whatever the project context; the others are listed as skipped. It asks first on a terminal and refuses without one, " +
			"and in --json mode, unless --yes is given.",
		skip:    skipStop,
		confirm: interruptConfirm("smith stop --all", "stop", "stops anything", "Stop %s? Their agents are interrupted; data and identities stay"),
		done:    "stopped",
		next:    []ui.NextItem{{Command: "smith resume --all", What: "start them again, same conversations"}},
	}
}

func resumeBulk() lifecycleBulk {
	return lifecycleBulk{
		action: "resume",
		all:    "resume every stopped, failed or paused sandbox on the host; the running ones are listed as skipped",
		long: "With --all every sandbox on the host that is stopped or failed is started and every paused one unpaused, one at a time, " +
			"whatever the project context; the others are listed as skipped. It asks nothing.",
		skip: skipResume,
		done: "resumed",
		next: attachNext,
	}
}

func pauseBulk() lifecycleBulk {
	return lifecycleBulk{
		action: "pause",
		all:    "pause every running sandbox on the host, after a confirmation; the others are listed as skipped",
		long: "With --all every running sandbox on the host is paused, one at a time, whatever the project context; the others are listed as skipped. " +
			"It asks first on a terminal and refuses without one, and in --json mode, unless --yes is given.",
		skip:    skipPause,
		confirm: interruptConfirm("smith pause --all", "pause", "pauses anything", "Pause %s? Their agents, SSH and every pane freeze until unpause"),
		done:    "paused",
		next:    []ui.NextItem{{Command: "smith unpause --all", What: "let them run again"}},
	}
}

func unpauseBulk() lifecycleBulk {
	return lifecycleBulk{
		action: "unpause",
		all:    "unpause every paused sandbox on the host; the others are listed as skipped",
		long:   "With --all every paused sandbox on the host is unpaused, one at a time, whatever the project context; the others are listed as skipped. It asks nothing.",
		skip:   skipUnpause,
		done:   "unpaused",
		next:   attachNext,
	}
}

func agentStopBulk() lifecycleBulk {
	return lifecycleBulk{
		action: "stop agent",
		all:    "stop the agent of every running sandbox on the host, after a confirmation; the others are listed as skipped",
		long: "With --all the agent of every running sandbox on the host is stopped, one at a time, whatever the project context; sandboxes whose " +
			"agent does not run are listed as skipped. It asks first on a terminal and refuses without one, and in --json mode, unless --yes is given.",
		skip:    skipAgentStop,
		confirm: interruptConfirm("smith agent stop --all", "agent stop", "stops anything", "Stop the agents of %s? SSH, Herdr and other processes keep running"),
		done:    "stopped the agents of",
		doneOne: "stopped the agent of",
		next:    []ui.NextItem{{Command: "smith agent resume --all", What: "start the agents again, same conversations"}},
	}
}

func agentResumeBulk() lifecycleBulk {
	return lifecycleBulk{
		action: "start agent",
		all:    "start the agent of every running sandbox on the host whose agent is stopped; the others are listed as skipped",
		long: "With --all the agent of every running sandbox on the host whose agent is stopped, failed or never started is started, one at a time, " +
			"whatever the project context; the others are listed as skipped. It asks nothing.",
		skip:    skipAgentResume,
		done:    "started the agents of",
		doneOne: "started the agent of",
		next:    attachNext,
		refuse: []refusal{
			{"auth-profile", "an auth profile is granted per project: leave it out so every sandbox uses its own, or name one sandbox with `smith agent resume NAME --auth-profile ALIAS`"},
			{"new-conversation", "abandoning a conversation is a choice for one sandbox: run `smith agent resume NAME --new-conversation`"},
		},
	}
}

// startAll is the --all form of `smith start`.
func (a *app) startAll(ctx context.Context, noAgent bool) error {
	next := attachNext
	if noAgent {
		next = []ui.NextItem{{Command: "smith agent resume --all", What: "start their agents later"}}
	}
	return a.runBulk(ctx, bulkOp{
		action: "start",
		skip:   skipStart,
		act: a.lifecycleAct(controlapi.MethodSandboxStart, func(name string) any {
			return controlapi.StartParams{Name: name, NoAgent: noAgent}
		}),
		done:  "started",
		next:  next,
		herdr: true,
	})
}

// startRefusals are the flags of `smith start` that name one sandbox's
// choice.
var startRefusals = []refusal{
	{"task", "a task is meant for one sandbox: give it with `smith start NAME --task ...`; `smith start --all` then skips that sandbox as already running"},
	{"task-file", "a task is meant for one sandbox: give it with `smith start NAME --task-file FILE`; `smith start --all` then skips that sandbox as already running"},
	{"auth-profile", "an auth profile is granted per project: leave it out so every sandbox uses its own, or name one sandbox with `smith start NAME --auth-profile ALIAS`"},
}

// upgradeAll is the --all form of `smith upgrade`: the preflight of every
// sandbox in one table, and with --apply the upgrades one at a time, each
// with its own backup and rollback.
func (a *app) upgradeAll(ctx context.Context, opts controlapi.UpgradeParams, yes bool) error {
	flags := ""
	if opts.Image != "" {
		flags += " --image " + opts.Image
	}
	if opts.NoAgent {
		flags += " --no-agent"
	}
	if opts.NoBackup {
		flags += " --no-backup"
	}
	question := "Upgrade %s, one at a time? A running one is stopped, backed up and started again on the new image"
	if opts.NoBackup {
		question = "Upgrade %s, one at a time, without a backup? A running one is stopped and started again on the new image"
	}
	op := bulkOp{
		action: "upgrade",
		skip:   skipUpgrade,
		plan: func(ctx context.Context, cl *client, row *bulkRow) {
			p := opts
			p.Name, p.Apply = row.Name, false
			var report sandbox.UpgradeReport
			if err := core.UpgradeInto(ctx, cl.Session, p, &report, nil); err != nil {
				row.Outcome, row.Error = bulkFailed, ops.Coerce(err)
				return
			}
			row.Result = &report
			var failed []string
			for _, c := range report.Checks {
				if c.Status == sandbox.UpgradeFail {
					failed = append(failed, c.Name)
				}
			}
			switch {
			case report.ToDigest != "" && !report.Changed:
				// The upgrade would only restart the sandbox and interrupt its agent.
				row.Skip, row.Outcome = "already on "+pinText(report.ToRef, report.ToDigest), bulkSkipped
			case len(failed) > 0:
				row.note, row.blocked = "preflight failed: "+strings.Join(failed, ", "), true
			default:
				row.note = pinText(report.FromRef, report.FromDigest) + " -> " + pinText(report.ToRef, report.ToDigest)
			}
		},
		dryRun:  !opts.Apply,
		dryInfo: "preflight only: nothing was changed",
		confirm: &bulkConfirm{command: "smith upgrade --all --apply", changes: "upgrades anything", review: "smith upgrade --all" + flags,
			yesFlags: "--apply --yes", noun: "upgrade", question: question},
		yes: yes,
		act: func(ctx context.Context, cl *client, row *bulkRow) error {
			p := opts
			p.Name, p.Apply = row.Name, true
			var report sandbox.UpgradeReport
			t := a.out().Begin("upgrading " + row.Name)
			if err := core.UpgradeInto(ctx, cl.Session, p, &report, a.progressPrinter()); err != nil {
				return a.bulkEnd(t, err, "", "could not upgrade "+row.Name)
			}
			row.Result = &report
			return a.upgradeOutcome(t, row, &report)
		},
		done: "upgraded",
	}
	if !opts.Apply {
		op.next = []ui.NextItem{{Command: "smith upgrade --all" + flags + " --apply", What: "upgrade the sandboxes listed above, one at a time"}}
	}
	return a.runBulk(ctx, op)
}

// upgradeOutcome ends the step of one applied upgrade by its report. A
// rollback and a failed smoke check are failures; the report still goes
// into the row.
func (a *app) upgradeOutcome(t *ui.Task, row *bulkRow, r *sandbox.UpgradeReport) error {
	u := a.out()
	for _, st := range r.Steps {
		u.Verbosef("%s: %s %s", st.Name, st.Status, st.Detail)
	}
	var err *ops.Error
	switch {
	case r.RolledBack:
		row.Outcome = bulkRolledBack
		err = ops.Newf(ops.CategoryBackend, "the upgrade of %s was rolled back: %s", row.Name, r.Failure).
			WithRemediation("the sandbox is on its previous image again; fix the new image, then run the upgrade again")
		t.Fail("rolled back " + row.Name + " to its previous image: " + r.Failure)
	case r.Failure != "":
		err = ops.Newf(ops.CategoryBackend, "%s runs on the new image but the smoke check failed: %s", row.Name, r.Failure).
			WithRemediation(errUpgradeFailed.Remediation)
		t.Fail(err.Message)
	case r.Resumed:
		t.Done("upgraded " + row.Name + " to " + pinText(r.ToRef, r.ToDigest) + "; the same conversation continues")
	default:
		t.Warn("upgraded " + row.Name + " to " + pinText(r.ToRef, r.ToDigest) + "; the smoke check did not cover the agent")
	}
	if r.BackupPath != "" {
		u.Detail("backup: " + r.BackupPath)
	}
	if err != nil {
		u.Detail("fix: " + err.Remediation)
		return err
	}
	return nil
}
