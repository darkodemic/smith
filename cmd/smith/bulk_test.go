package main

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/darkodemic/smith/internal/sandbox"
)

// bulkFixture creates app-1 (running, agent running), app-2 (created,
// never started), other-1 (running without its agent) and loose (paused,
// no project).
func bulkFixture(t *testing.T, h *cliHarness) {
	t.Helper()
	h.mustRun("create", "--project", "app", "--agent", "fake")
	h.mustRun("create", "--project", "app", "--agent", "fake")
	h.mustRun("create", "--project", "other", "--agent", "fake")
	h.mustRun("create", "loose", "--agent", "fake")
	h.mustRun("start", "app-1")
	h.mustRun("start", "other-1", "--no-agent")
	h.mustRun("start", "loose")
	h.mustRun("pause", "loose")
	h.wantStates(map[string]string{"app-1": "RUNNING/RUNNING", "app-2": "STOPPED/NONE", "other-1": "RUNNING/NONE", "loose": "PAUSED/RUNNING"})
}

// wantStates compares "RUNTIME/AGENT" of every named sandbox.
func (h *cliHarness) wantStates(want map[string]string) {
	h.t.Helper()
	got := h.sandboxesByName()
	for name, w := range want {
		s, ok := got[name]
		if !ok || s.Runtime+"/"+s.Agent != w {
			h.t.Fatalf("%s is %s/%s, want %s (all: %+v)", name, s.Runtime, s.Agent, w, got)
		}
	}
}

// bulkJSON runs a bulk command with --json and decodes its report, whatever
// the exit code. The decode fails when anything follows the report, such as
// a second error envelope.
func (h *cliHarness) bulkJSON(args ...string) (bulkReport, int) {
	h.t.Helper()
	out, errOut, code := h.run(append([]string{"--json"}, args...)...)
	var env struct {
		Kind string     `json:"kind"`
		Data bulkReport `json:"data"`
	}
	if err := json.Unmarshal([]byte(out), &env); err != nil || env.Kind != "bulk" {
		h.t.Fatalf("%v: kind %q, %v\nstdout: %s\nstderr: %s", args, env.Kind, err, out, errOut)
	}
	return env.Data, code
}

// outcomes maps every sandbox of a bulk report to its outcome, with the
// skip reason after a colon.
func outcomes(rep bulkReport) map[string]string {
	out := map[string]string{}
	for _, r := range rep.Sandboxes {
		o := r.Outcome
		if r.Skip != "" {
			o += ": " + r.Skip
		}
		out[r.Name] = o
	}
	return out
}

func wantOutcomes(t *testing.T, rep bulkReport, want map[string]string) {
	t.Helper()
	got := outcomes(rep)
	if len(got) != len(want) {
		t.Fatalf("outcomes = %v, want %v", got, want)
	}
	for name, w := range want {
		if got[name] != w {
			t.Fatalf("outcome of %s = %q, want %q (all: %v)", name, got[name], w, got)
		}
	}
}

func TestBulkAllRefusesANameAndOneSandboxFlags(t *testing.T) {
	h := newCLIHarness(t)
	contextSeams(t, h.home, false)
	bulkFixture(t, h)
	calls := h.be.CallCount("Start") + h.be.CallCount("Stop") + h.be.CallCount("Pause") + h.be.CallCount("Unpause")

	cases := []struct {
		args []string
		want string
	}{
		{[]string{"start", "--all", "app-1"}, "--all and a sandbox name exclude each other"},
		{[]string{"stop", "--all", "app-1"}, "--all and a sandbox name exclude each other"},
		{[]string{"resume", "--all", "1"}, "--all and a sandbox name exclude each other"},
		{[]string{"pause", "--all", "app-1"}, "--all and a sandbox name exclude each other"},
		{[]string{"unpause", "--all", "loose"}, "--all and a sandbox name exclude each other"},
		{[]string{"upgrade", "--all", "app-1"}, "--all and a sandbox name exclude each other"},
		{[]string{"agent", "stop", "--all", "app-1"}, "--all and a sandbox name exclude each other"},
		{[]string{"agent", "resume", "--all", "app-1"}, "--all and a sandbox name exclude each other"},
		{[]string{"destroy", "--all", "app-2", "--yes"}, "--all and a sandbox name exclude each other"},
		{[]string{"start", "--all", "--task", "fix it"}, "--task does not apply with --all"},
		{[]string{"start", "--all", "--task-file", "task.md"}, "--task-file does not apply with --all"},
		{[]string{"start", "--all", "--auth-profile", "work"}, "--auth-profile does not apply with --all"},
		{[]string{"agent", "resume", "--all", "--auth-profile", "work"}, "--auth-profile does not apply with --all"},
		{[]string{"agent", "resume", "--all", "--new-conversation"}, "--new-conversation does not apply with --all"},
		{[]string{"stop", "app-1", "--yes"}, "--yes only applies with --all"},
		{[]string{"pause", "app-1", "--yes"}, "--yes only applies with --all"},
		{[]string{"agent", "stop", "app-1", "--yes"}, "--yes only applies with --all"},
		{[]string{"upgrade", "app-1", "--yes"}, "--yes only applies with --all"},
		// The commands that ask nothing have no --yes at all.
		{[]string{"start", "--all", "--yes"}, "unknown flag: --yes"},
		{[]string{"destroy", "--all", "--discard-unfetched", "--yes"}, "--discard-unfetched only applies with --purge"},
	}
	for _, tc := range cases {
		out, errOut, code := h.run(tc.args...)
		if code != 2 || !strings.Contains(errOut, tc.want) {
			t.Fatalf("smith %v: exit %d, want 2 with %q\nstdout: %s\nstderr: %s", tc.args, code, tc.want, out, errOut)
		}
	}
	if got := h.be.CallCount("Start") + h.be.CallCount("Stop") + h.be.CallCount("Pause") + h.be.CallCount("Unpause"); got != calls {
		t.Fatalf("a refused command reached the backend: %d calls, want %d", got, calls)
	}
	h.wantStates(map[string]string{"app-1": "RUNNING/RUNNING", "app-2": "STOPPED/NONE", "other-1": "RUNNING/NONE", "loose": "PAUSED/RUNNING"})
}

// TestBulkSkipRules pins which runtime and agent states each --all takes,
// against what the daemon accepts for the single-sandbox operation.
func TestBulkSkipRules(t *testing.T) {
	states := []sandbox.RuntimeState{sandbox.RuntimeNew, sandbox.RuntimeProvisioning, sandbox.RuntimeStopped, sandbox.RuntimeStarting, sandbox.RuntimeRunning,
		sandbox.RuntimePausing, sandbox.RuntimePaused, sandbox.RuntimeStopping, sandbox.RuntimeFailed, sandbox.RuntimeArchived}
	takes := map[string][]sandbox.RuntimeState{
		"stop":    {sandbox.RuntimeProvisioning, sandbox.RuntimeStarting, sandbox.RuntimeRunning, sandbox.RuntimePausing, sandbox.RuntimePaused, sandbox.RuntimeStopping},
		"start":   {sandbox.RuntimeStopped, sandbox.RuntimeFailed},
		"resume":  {sandbox.RuntimeStopped, sandbox.RuntimeFailed, sandbox.RuntimePaused},
		"pause":   {sandbox.RuntimeRunning},
		"unpause": {sandbox.RuntimePaused},
		"upgrade": {sandbox.RuntimeRunning, sandbox.RuntimeStopped},
	}
	rules := map[string]func(sandbox.Summary) string{"stop": skipStop, "start": skipStart, "resume": skipResume, "pause": skipPause, "unpause": skipUnpause, "upgrade": skipUpgrade}
	for name, rule := range rules {
		for _, st := range states {
			want := false
			for _, s := range takes[name] {
				want = want || s == st
			}
			reason := rule(sandbox.Summary{Runtime: string(st), Agent: string(sandbox.AgentRunning)})
			if (reason == "") != want {
				t.Errorf("%s --all on a %s runtime: skip %q, want taken=%v", name, st, reason, want)
			}
		}
	}
	for st, want := range map[sandbox.RuntimeState]string{sandbox.RuntimeStopped: "already stopped", sandbox.RuntimeFailed: "not running", sandbox.RuntimeNew: "not running"} {
		if got := skipStop(sandbox.Summary{Runtime: string(st)}); got != want {
			t.Errorf("stop skips %s with %q, want %q", st, got, want)
		}
	}
	if got := skipStart(sandbox.Summary{Runtime: "RUNNING"}); got != "already running" {
		t.Errorf("start skips RUNNING with %q", got)
	}
	if got := skipStart(sandbox.Summary{Runtime: "PAUSED"}); got != "paused" {
		t.Errorf("start skips PAUSED with %q", got)
	}
	if got := skipPause(sandbox.Summary{Runtime: "PAUSED"}); got != "already paused" {
		t.Errorf("pause skips PAUSED with %q", got)
	}

	agents := []sandbox.AgentState{sandbox.AgentNone, sandbox.AgentStarting, sandbox.AgentRunning, sandbox.AgentStopping, sandbox.AgentStopped, sandbox.AgentFailed}
	for _, ag := range agents {
		running := sandbox.Summary{Runtime: "RUNNING", Agent: string(ag)}
		stopTaken := ag == sandbox.AgentRunning || ag == sandbox.AgentStarting || ag == sandbox.AgentStopping
		if got := skipAgentStop(running); (got == "") != stopTaken {
			t.Errorf("agent stop --all with agent %s: skip %q, want taken=%v", ag, got, stopTaken)
		}
		resumeTaken := ag == sandbox.AgentStopped || ag == sandbox.AgentNone || ag == sandbox.AgentFailed
		if got := skipAgentResume(running); (got == "") != resumeTaken {
			t.Errorf("agent resume --all with agent %s: skip %q, want taken=%v", ag, got, resumeTaken)
		}
		// Agent commands need a running runtime whatever the agent says.
		for _, st := range states {
			if st == sandbox.RuntimeRunning {
				continue
			}
			s := sandbox.Summary{Runtime: string(st), Agent: string(ag)}
			if skipAgentStop(s) != "not running" || skipAgentResume(s) != "not running" {
				t.Errorf("agent commands must skip a %s runtime (agent %s)", st, ag)
			}
		}
	}
}

func TestStopAllAsksAndStopsEveryLiveSandbox(t *testing.T) {
	h := newCLIHarness(t)
	contextSeams(t, h.home, false)
	bulkFixture(t, h)
	stops := h.be.CallCount("Stop")
	unchanged := map[string]string{"app-1": "RUNNING/RUNNING", "other-1": "RUNNING/NONE", "loose": "PAUSED/RUNNING"}

	// No terminal and no --yes: listed, then refused before anything changes.
	out, errOut, code := h.run("stop", "--all")
	if code != 8 || !strings.Contains(errOut, "smith stop --all asks before it stops anything and there is no terminal to ask on") ||
		!strings.Contains(errOut, "pass --yes") {
		t.Fatalf("no terminal: %d\n%s", code, errOut)
	}
	for _, want := range []string{"NAME", "PROJECT", "RUNTIME", "AGENT", "ACTION", "NOTE", "already stopped"} {
		if !strings.Contains(out, want) {
			t.Fatalf("the list lacks %q:\n%s", want, out)
		}
	}
	if !strings.Contains(errOut, "smith stop · every sandbox on this host") {
		t.Fatalf("header: %s", errOut)
	}
	// JSON mode without --yes: the same refusal, as one error envelope.
	out, _, code = h.run("--json", "stop", "--all")
	if code != 8 || !strings.Contains(out, "smith stop --all needs --yes in JSON mode") {
		t.Fatalf("JSON without --yes: %d %s", code, out)
	}
	h.wantStates(unchanged)

	// On a terminal no is the default and changes nothing.
	interactiveTerminal = func() bool { return true }
	if _, errOut, _, err := h.execIn("n\n", "stop", "--all"); err == nil || !strings.Contains(err.Error(), "stop not confirmed") ||
		!strings.Contains(errOut, "Stop 3 sandboxes on this host? Their agents are interrupted; data and identities stay [y/N]") {
		t.Fatalf("answer no: %v\n%s", err, errOut)
	}
	if _, errOut, _, err := h.execIn("\n", "stop", "--all"); err == nil || !strings.Contains(err.Error(), "stop not confirmed") {
		t.Fatalf("an empty answer must be no: %v\n%s", err, errOut)
	}
	h.wantStates(unchanged)
	if got := h.be.CallCount("Stop"); got != stops {
		t.Fatalf("an unconfirmed stop reached the backend: %d stop calls, want %d", got, stops)
	}

	// Yes stops every live runtime, the paused one included, and skips the
	// stopped one.
	_, errOut, _, err := h.execIn("y\n", "stop", "--all")
	if err != nil {
		t.Fatalf("answer yes: %v\n%s", err, errOut)
	}
	for _, want := range []string{"✓ stopped app-1", "✓ stopped loose", "✓ stopped other-1", "✓ stopped 3 sandboxes, 1 skipped", "smith resume --all"} {
		if !strings.Contains(errOut, want) {
			t.Fatalf("stderr lacks %q:\n%s", want, errOut)
		}
	}
	if strings.Contains(errOut, "stopped app-2") {
		t.Fatalf("app-2 was already stopped:\n%s", errOut)
	}
	h.wantStates(map[string]string{"app-1": "STOPPED/STOPPED", "app-2": "STOPPED/NONE", "other-1": "STOPPED/NONE", "loose": "STOPPED/STOPPED"})

	// Nothing left to stop: no question, no --yes needed, exit 0.
	interactiveTerminal = func() bool { return false }
	rep, code := h.bulkJSON("stop", "--all")
	if code != 0 || rep.Applied || rep.Command != "stop" || rep.Scope != "all" {
		t.Fatalf("nothing to stop = %d %+v", code, rep)
	}
	wantOutcomes(t, rep, map[string]string{"app-1": "skipped: already stopped", "app-2": "skipped: already stopped", "other-1": "skipped: already stopped", "loose": "skipped: already stopped"})
	if all := h.mustRunAll("stop", "--all"); !strings.Contains(all, "nothing to do") {
		t.Fatalf("nothing to stop in text: %s", all)
	}
}

// TestBulkConfirmationOfInterruptingCommands covers the other commands that
// interrupt running agents: pause, agent stop and upgrade --apply.
func TestBulkConfirmationOfInterruptingCommands(t *testing.T) {
	cases := []struct {
		name     string
		args     []string
		refusal  string
		question string
		noun     string
		after    map[string]string
	}{
		{"pause", []string{"pause", "--all"}, "smith pause --all asks before it pauses anything", "Pause 2 sandboxes on this host? Their agents, SSH and every pane freeze until unpause", "pause",
			map[string]string{"app-1": "PAUSED/RUNNING", "app-2": "STOPPED/NONE", "other-1": "PAUSED/NONE", "loose": "PAUSED/RUNNING"}},
		{"agent stop", []string{"agent", "stop", "--all"}, "smith agent stop --all asks before it stops anything", "Stop the agents of 1 sandbox on this host? SSH, Herdr and other processes keep running", "agent stop",
			map[string]string{"app-1": "RUNNING/STOPPED", "app-2": "STOPPED/NONE", "other-1": "RUNNING/NONE", "loose": "PAUSED/RUNNING"}},
		{"upgrade", []string{"upgrade", "--all", "--image", "smith-runtime:next", "--no-agent", "--apply"}, "smith upgrade --all --apply asks before it upgrades anything",
			"Upgrade 3 sandboxes on this host, one at a time? A running one is stopped, backed up and started again on the new image", "upgrade",
			map[string]string{"app-1": "RUNNING/STOPPED", "app-2": "STOPPED/NONE", "other-1": "RUNNING/NONE", "loose": "PAUSED/RUNNING"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newCLIHarness(t)
			contextSeams(t, h.home, false)
			bulkFixture(t, h)
			h.be.AddImage("smith-runtime:next", "sha256:next")
			before := map[string]string{"app-1": "RUNNING/RUNNING", "app-2": "STOPPED/NONE", "other-1": "RUNNING/NONE", "loose": "PAUSED/RUNNING"}

			if _, errOut, code := h.run(tc.args...); code != 8 || !strings.Contains(errOut, tc.refusal) {
				t.Fatalf("no terminal: %d\n%s", code, errOut)
			}
			out, _, code := h.run(append([]string{"--json"}, tc.args...)...)
			if code != 8 || !strings.Contains(out, "needs --yes in JSON mode") {
				t.Fatalf("JSON without --yes: %d %s", code, out)
			}
			interactiveTerminal = func() bool { return true }
			if _, errOut, _, err := h.execIn("n\n", tc.args...); err == nil || !strings.Contains(err.Error(), tc.noun+" not confirmed") ||
				!strings.Contains(errOut, tc.question) {
				t.Fatalf("answer no: %v\n%s", err, errOut)
			}
			h.wantStates(before)

			// --yes acts without a question, even on a terminal.
			rep, code := h.bulkJSON(append(tc.args, "--yes")...)
			if code != 0 || !rep.Applied {
				t.Fatalf("--yes: %d %+v", code, rep)
			}
			h.wantStates(tc.after)
		})
	}
}

func TestStartResumeAndUnpauseAllActWithoutAsking(t *testing.T) {
	h := newCLIHarness(t)
	// No terminal and no --yes: these commands still act.
	contextSeams(t, h.home, false)
	bulkFixture(t, h)

	out, errOut, code := h.run("unpause", "--all")
	if code != 0 || strings.Contains(errOut, "?") || !strings.Contains(errOut, "✓ unpaused loose") || !strings.Contains(errOut, "✓ unpaused 1 sandbox, 3 skipped") ||
		!strings.Contains(out, "not paused") {
		t.Fatalf("unpause --all: %d\n%s\n%s", code, out, errOut)
	}
	h.wantStates(map[string]string{"loose": "RUNNING/RUNNING"})

	rep, code := h.bulkJSON("start", "--all")
	if code != 0 || !rep.Applied {
		t.Fatalf("start --all = %d %+v", code, rep)
	}
	wantOutcomes(t, rep, map[string]string{"app-1": "skipped: already running", "app-2": "done", "other-1": "skipped: already running", "loose": "skipped: already running"})
	h.wantStates(map[string]string{"app-2": "RUNNING/RUNNING"})

	// resume takes the stopped and the paused ones.
	h.mustRun("stop", "app-1")
	h.mustRun("pause", "loose")
	out, errOut, code = h.run("resume", "--all")
	if code != 0 || !strings.Contains(errOut, "✓ resumed app-1") || !strings.Contains(errOut, "✓ resumed loose") || !strings.Contains(errOut, "✓ resumed 2 sandboxes, 2 skipped") ||
		!strings.Contains(out, "already running") || !strings.Contains(errOut, "smith attach NAME") {
		t.Fatalf("resume --all: %d\n%s\n%s", code, out, errOut)
	}
	h.wantStates(map[string]string{"app-1": "RUNNING/RUNNING", "loose": "RUNNING/RUNNING"})

	// start --all --no-agent brings runtimes up without their agents.
	h.mustRun("stop", "--all", "--yes")
	_, errOut, code = h.run("start", "--all", "--no-agent")
	if code != 0 || !strings.Contains(errOut, "✓ started 4 sandboxes") || !strings.Contains(errOut, "smith agent resume --all") {
		t.Fatalf("start --all --no-agent: %d\n%s", code, errOut)
	}
	h.wantStates(map[string]string{"app-1": "RUNNING/STOPPED", "app-2": "RUNNING/STOPPED", "other-1": "RUNNING/NONE", "loose": "RUNNING/STOPPED"})
}

func TestAgentStopAndResumeAll(t *testing.T) {
	h := newCLIHarness(t)
	contextSeams(t, h.home, false)
	bulkFixture(t, h)

	_, errOut, code := h.run("agent", "stop", "--all", "--yes")
	if code != 0 || !strings.Contains(errOut, "✓ stopped the agent of app-1") || !strings.Contains(errOut, "✓ stopped the agent of 1 sandbox, 3 skipped") {
		t.Fatalf("agent stop --all: %d\n%s", code, errOut)
	}
	h.wantStates(map[string]string{"app-1": "RUNNING/STOPPED", "other-1": "RUNNING/NONE", "loose": "PAUSED/RUNNING"})

	// agent resume asks nothing; it starts a stopped agent and one that
	// never started, in running runtimes only.
	rep, code := h.bulkJSON("agent", "resume", "--all")
	if code != 0 || rep.Command != "agent resume" {
		t.Fatalf("agent resume --all = %d %+v", code, rep)
	}
	wantOutcomes(t, rep, map[string]string{"app-1": "done", "app-2": "skipped: not running", "other-1": "done", "loose": "skipped: not running"})
	h.wantStates(map[string]string{"app-1": "RUNNING/RUNNING", "other-1": "RUNNING/RUNNING"})

	rep, _ = h.bulkJSON("agent", "stop", "--all", "--yes")
	wantOutcomes(t, rep, map[string]string{"app-1": "done", "app-2": "skipped: not running", "other-1": "done", "loose": "skipped: not running"})
	rep, _ = h.bulkJSON("agent", "resume", "--all")
	for _, r := range rep.Sandboxes {
		if r.Outcome == bulkDone && r.Result == nil {
			t.Fatalf("a done row carries the sandbox as the single command returns it: %+v", r)
		}
	}
	rep, _ = h.bulkJSON("agent", "resume", "--all")
	wantOutcomes(t, rep, map[string]string{"app-1": "skipped: agent already running", "app-2": "skipped: not running", "other-1": "skipped: agent already running", "loose": "skipped: not running"})
}

func TestBulkGoesOnAfterAFailure(t *testing.T) {
	h := newCLIHarness(t)
	contextSeams(t, h.home, false)
	for range 3 {
		h.mustRun("create", "--project", "app", "--agent", "fake")
	}
	// The first sandbox's runtime cannot be provisioned; the others start.
	h.be.FailNext("Provision", errors.New("disk on fire"))
	rep, code := h.bulkJSON("start", "--all", "--no-agent")
	if code != 9 {
		t.Fatalf("a backend failure must give backend_failure, exit %d: %+v", code, rep)
	}
	failed, done := 0, 0
	for _, r := range rep.Sandboxes {
		switch r.Outcome {
		case bulkFailed:
			failed++
			if r.Error == nil || !strings.Contains(r.Error.Message, "disk on fire") || r.Result != nil {
				t.Fatalf("failed row = %+v", r)
			}
		case bulkDone:
			done++
		}
	}
	if failed != 1 || done != 2 {
		t.Fatalf("outcomes: %d failed, %d done: %+v", failed, done, rep)
	}

	// In text the failure is one line with its reason, the others go on,
	// and the command ends with an error that names what failed.
	h.mustRun("stop", "--all", "--yes")
	h.be.FailNext("Provision", errors.New("disk on fire"))
	_, errOut, code := h.run("start", "--all", "--no-agent")
	if code != 9 || !strings.Contains(errOut, "✗ could not start app-") || !strings.Contains(errOut, "disk on fire") ||
		!strings.Contains(errOut, "✓ started 2 of 3 sandboxes") || !strings.Contains(errOut, "1 of 3 sandboxes failed: app-") ||
		!strings.Contains(errOut, "run the same command again") {
		t.Fatalf("text failure: %d\n%s", code, errOut)
	}
	// Running it again finishes the job: the started ones are skipped.
	rep, code = h.bulkJSON("start", "--all", "--no-agent")
	done, skipped := 0, 0
	for _, r := range rep.Sandboxes {
		switch r.Outcome {
		case bulkDone:
			done++
		case bulkSkipped:
			skipped++
		}
	}
	if code != 0 || done != 1 || skipped != 2 {
		t.Fatalf("second run = %d %+v", code, rep)
	}
}

func TestDestroyAllIsPruneAllApply(t *testing.T) {
	// The same fixture on two hosts: prune --all --apply on one, destroy
	// --all on the other, give the same report.
	hp := newCLIHarness(t)
	contextSeams(t, hp.home, false)
	pruneFixture(t, hp)
	want, code := hp.pruneJSON("--all", "--apply", "--yes")
	if code != 0 {
		t.Fatalf("prune: %d %+v", code, want)
	}

	h := newCLIHarness(t)
	pruneFixture(t, h)
	out, errOut, code := h.run("--json", "destroy", "--all", "--yes")
	var env struct {
		Kind string      `json:"kind"`
		Data pruneReport `json:"data"`
	}
	if err := json.Unmarshal([]byte(out), &env); err != nil || code != 0 || env.Kind != "prune" {
		t.Fatalf("destroy --all: %d %v\n%s\n%s", code, err, out, errOut)
	}
	got := env.Data
	if got.Scope != want.Scope || got.Applied != want.Applied || got.Purge != want.Purge || len(got.Sandboxes) != len(want.Sandboxes) {
		t.Fatalf("destroy --all = %+v, prune --all --apply = %+v", got, want)
	}
	for i, w := range want.Sandboxes {
		g := got.Sandboxes[i]
		if g.Name != w.Name || g.Stop != w.Stop || g.Outcome != w.Outcome || g.Runtime != w.Runtime {
			t.Fatalf("row %d: destroy --all %+v, prune %+v", i, g, w)
		}
	}

	// The text names the command that ran, inside a project context too.
	work := filepath.Join(h.home, "Projects", "app")
	if err := os.MkdirAll(work, 0o700); err != nil {
		t.Fatal(err)
	}
	contextSeams(t, work, false)
	h.mustRun("project", "add", "app")
	h.mustRun("project", "use", "app")
	_, errOut, code = h.run("destroy", "--all", "--yes")
	if code != 0 || !strings.Contains(errOut, "smith destroy · every sandbox on this host") || !strings.Contains(errOut, "smith destroy --all --purge") ||
		!strings.Contains(errOut, "✓ removed the runtimes of 4 sandboxes") || strings.Contains(errOut, "project app") {
		t.Fatalf("destroy --all text: %d\n%s", code, errOut)
	}

	// The confirmation is prune's: refused without a terminal and in JSON
	// mode, "all" typed out for a purge.
	_, errOut, code = h.run("destroy", "--all", "--purge")
	if code != 8 || !strings.Contains(errOut, "smith destroy --all asks before it removes anything and there is no terminal to ask on") ||
		!strings.Contains(errOut, "review `smith prune --all --purge` first and pass --yes") {
		t.Fatalf("no terminal: %d\n%s", code, errOut)
	}
	if out, _, code := h.run("--json", "destroy", "--all", "--purge"); code != 8 || !strings.Contains(out, "smith destroy --all needs --yes in JSON mode") {
		t.Fatalf("JSON without --yes: %d %s", code, out)
	}
	interactiveTerminal = func() bool { return true }
	if _, errOut, _, err := h.execIn("app\n", "destroy", "--all", "--purge"); err == nil || !strings.Contains(err.Error(), "purge not confirmed") ||
		!strings.Contains(errOut, `Type "all" to confirm`) {
		t.Fatalf("--all purge must ask for the word all: %v\n%s", err, errOut)
	}
	if len(h.sandboxesByName()) != 4 {
		t.Fatal("an unconfirmed purge must not delete anything")
	}
	if _, errOut, _, err := h.execIn("all\n", "destroy", "--all", "--purge"); err != nil || len(h.sandboxesByName()) != 0 {
		t.Fatalf("purge all confirmed: %v\n%s", err, errOut)
	}
}

func TestUpgradeAll(t *testing.T) {
	h := newCLIHarness(t)
	contextSeams(t, h.home, false)
	h.mustRun("create", "run", "--agent", "fake")
	h.mustRun("create", "rest", "--agent", "fake")
	h.mustRun("create", "frozen", "--agent", "fake")
	h.mustRun("start", "run", "--no-agent")
	h.mustRun("start", "frozen", "--no-agent")
	h.mustRun("pause", "frozen")
	h.be.AddImage("smith-runtime:next", "sha256:next")

	// Without --apply: the preflight of every sandbox in one table, nothing
	// changed, nothing asked.
	out, errOut, code := h.run("upgrade", "--all", "--image", "smith-runtime:next")
	if code != 0 {
		t.Fatalf("preflight: %d\n%s", code, errOut)
	}
	for _, want := range []string{"smith-runtime:test (sha256:test) -> smith-runtime:next (sha256:next)", "skip", "paused"} {
		if !strings.Contains(out, want) {
			t.Fatalf("the table lacks %q:\n%s", want, out)
		}
	}
	if !strings.Contains(errOut, "preflight only: nothing was changed") || !strings.Contains(errOut, "smith upgrade --all --image smith-runtime:next --apply") {
		t.Fatalf("preflight stderr:\n%s", errOut)
	}
	rep, _ := h.bulkJSON("upgrade", "--all", "--image", "smith-runtime:next")
	if rep.Applied {
		t.Fatalf("a preflight is not applied: %+v", rep)
	}
	wantOutcomes(t, rep, map[string]string{"run": "", "rest": "", "frozen": "skipped: paused"})
	if inspect := h.mustRun("inspect", "run"); !strings.Contains(inspect, "smith-runtime:test") {
		t.Fatalf("the preflight re-pinned a sandbox: %s", inspect)
	}
	// A target that does not resolve fails every preflight: the table says
	// so, and there is no --apply to suggest.
	out, errOut, code = h.run("upgrade", "--all", "--image", "smith-runtime:nope")
	if code != 0 || strings.Count(out, "preflight failed: image") != 2 || !strings.Contains(errOut, "2 sandboxes cannot be upgraded until the failing checks are cleared") ||
		strings.Contains(errOut, "--apply") {
		t.Fatalf("unresolvable target: %d\n%s\n%s", code, out, errOut)
	}
	// Applied anyway, the daemon refuses each one before touching it.
	rep, code = h.bulkJSON("upgrade", "--all", "--image", "smith-runtime:nope", "--apply", "--yes")
	if code != 8 {
		t.Fatalf("apply of an unresolvable target: %d %+v", code, rep)
	}
	for _, r := range rep.Sandboxes {
		if r.Name != "frozen" && (r.Outcome != bulkFailed || r.Error == nil || !strings.Contains(r.Error.Message, "the upgrade preflight failed: image")) {
			t.Fatalf("row %+v", r)
		}
	}
	h.wantStates(map[string]string{"run": "RUNNING/NONE", "rest": "STOPPED/NONE", "frozen": "PAUSED/NONE"})

	// --apply upgrades one at a time; the first new runtime cannot be
	// provisioned, so that sandbox rolls back and the next one still goes.
	h.be.FailNext("Provision", errors.New("the new image is broken"))
	_, errOut, code = h.run("upgrade", "--all", "--image", "smith-runtime:next", "--no-agent", "--apply", "--yes")
	if code != 9 || !strings.Contains(errOut, "to its previous image: ") || !strings.Contains(errOut, "the new image is broken") ||
		!strings.Contains(errOut, "✓ upgraded 1 of 2 sandboxes, 1 skipped") || !strings.Contains(errOut, "1 of 2 sandboxes failed: ") ||
		!strings.Contains(errOut, " (rolled back)") || !strings.Contains(errOut, "backup: ") {
		t.Fatalf("apply with a rollback: %d\n%s", code, errOut)
	}
	pins := map[string]string{}
	for _, name := range []string{"run", "rest"} {
		var info sandbox.SandboxInfo
		h.runJSON(&info, "inspect", name)
		pins[name] = info.Sandbox.ImageDigest
	}
	if (pins["run"] == "sha256:next") == (pins["rest"] == "sha256:next") {
		t.Fatalf("exactly one sandbox must be on the new image: %v", pins)
	}
	h.wantStates(map[string]string{"run": "RUNNING/NONE", "rest": "STOPPED/NONE", "frozen": "PAUSED/NONE"})

	// The same command again upgrades the rolled-back one and skips the one
	// already on the target image.
	rep, code = h.bulkJSON("upgrade", "--all", "--image", "smith-runtime:next", "--no-agent", "--apply", "--yes")
	if code != 0 || !rep.Applied {
		t.Fatalf("second apply = %d %+v", code, rep)
	}
	done := 0
	for _, r := range rep.Sandboxes {
		switch {
		case r.Outcome == bulkDone:
			done++
			var report sandbox.UpgradeReport
			raw, _ := json.Marshal(r.Result)
			if err := json.Unmarshal(raw, &report); err != nil || !report.Applied || report.RolledBack || report.ToDigest != "sha256:next" {
				t.Fatalf("upgrade report of %s = %+v %v", r.Name, report, err)
			}
		case r.Name == "frozen":
		case r.Skip != "already on smith-runtime:next (sha256:next)":
			t.Fatalf("row %+v", r)
		}
	}
	if done != 1 {
		t.Fatalf("second apply: %+v", outcomes(rep))
	}
}

// TestStopAllComparesALocalSandboxBeforeTheStop keeps the comparison of
// `smith stop` for a sandbox `smith up` created from a bound folder, and
// shows that --all ignores the folder's project context.
func TestStopAllComparesALocalSandboxBeforeTheStop(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	h := newCLIHarness(t)
	t.Setenv("SMITH_LOCAL_REPOS", filepath.Join(t.TempDir(), "local-repos.json"))
	pub := writeDeviceKey(t, filepath.Join(h.home, ".ssh"), "id_ed25519_smith")
	work := filepath.Join(h.home, "Projects", "app")
	if err := os.MkdirAll(work, 0o700); err != nil {
		t.Fatal(err)
	}
	gitIn(t, work, "init", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(work, "main.go"), []byte("package main\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	gitIn(t, work, "add", ".")
	gitIn(t, work, "commit", "-q", "-m", "first")
	head := gitIn(t, work, "rev-parse", "HEAD")
	contextSeams(t, work, false)
	h.mustRun("project", "add", "app")
	h.mustRun("project", "use", "app")
	h.mustRun("project", "set", "app", "--agent", "fake")
	h.mustRun("access", "key", "add", "laptop", pub, "--all-sandboxes")
	h.mustRun("create", "elsewhere", "--project", "other", "--agent", "fake", "--start")

	s := &localSeams{status: head + " main\n--smith-status--\n0\n"}
	if _, errOut, err := h.runLocal(s, "up", "--no-attach"); err != nil {
		t.Fatalf("up: %v\n%s", err, errOut)
	}
	scripts := len(s.scripts)
	_, errOut, err := h.runLocal(s, "stop", "--all", "--yes")
	if err != nil {
		t.Fatalf("stop --all: %v\n%s", err, errOut)
	}
	compared, stopped := strings.Index(errOut, "✓ everything in app-1 is also local"), strings.Index(errOut, "✓ stopped app-1")
	if compared < 0 || stopped < compared || len(s.scripts) == scripts {
		t.Fatalf("app-1 must be compared with ~/Projects/app before the stop:\n%s", errOut)
	}
	if !strings.Contains(errOut, "smith stop · every sandbox on this host") || !strings.Contains(errOut, "✓ stopped elsewhere") || strings.Contains(errOut, "project app") {
		t.Fatalf("--all must take every sandbox, not the folder's project:\n%s", errOut)
	}
	h.wantStates(map[string]string{"app-1": "STOPPED/STOPPED", "elsewhere": "STOPPED/STOPPED"})
}

// TestSingleSandboxLifecycleUnchanged pins the output of the commands on one
// sandbox, which share their code path with --all.
func TestSingleSandboxLifecycleUnchanged(t *testing.T) {
	h := newCLIHarness(t)
	contextSeams(t, h.home, false)
	h.mustRun("create", "demo", "--agent", "fake")

	steps := []struct {
		args       []string
		line, next string
	}{
		{[]string{"start", "demo"}, "✓ started demo (fake)", "smith attach demo"},
		{[]string{"agent", "stop", "demo"}, "✓ stopped the agent of demo", "smith agent resume demo"},
		{[]string{"agent", "resume", "demo"}, "✓ started the agent of demo", "smith attach demo"},
		{[]string{"pause", "demo"}, "✓ paused demo", "smith unpause demo"},
		{[]string{"unpause", "demo"}, "✓ unpaused demo", "smith attach demo"},
		{[]string{"stop", "demo"}, "✓ stopped demo", "smith resume demo"},
		{[]string{"resume", "demo"}, "✓ resumed demo", "smith attach demo"},
	}
	for _, st := range steps {
		out, errOut, code := h.run(st.args...)
		if code != 0 || out != "" || !strings.Contains(errOut, st.line) || !strings.Contains(errOut, st.next) ||
			strings.Contains(errOut, "every sandbox") || strings.Contains(errOut, "NAME") {
			t.Fatalf("smith %v: %d\nstdout: %s\nstderr: %s", st.args, code, out, errOut)
		}
	}
	// JSON keeps the sandbox view, and a failure stays the command's error.
	var info sandbox.SandboxInfo
	h.runJSON(&info, "stop", "demo")
	if info.Sandbox.Name != "demo" || info.Sandbox.ObservedRuntimeState != "STOPPED" {
		t.Fatalf("stop --json = %+v", info.Sandbox)
	}
	if _, errOut, code := h.run("pause", "demo"); code != 4 || !strings.Contains(errOut, "only a running sandbox can be paused") || strings.Contains(errOut, "could not") {
		t.Fatalf("a refused pause: %d\n%s", code, errOut)
	}
	if _, errOut, code := h.run("destroy"); code != 2 || !strings.Contains(errOut, "the sandbox is required and there is no terminal to ask on") || !strings.Contains(errOut, "smith destroy NAME|N") {
		t.Fatalf("destroy without NAME or --all: %d %s", code, errOut)
	}
	if _, errOut, code := h.run("upgrade"); code != 2 || !strings.Contains(errOut, "accepts 1 arg") {
		t.Fatalf("upgrade without NAME or --all: %d %s", code, errOut)
	}
}
