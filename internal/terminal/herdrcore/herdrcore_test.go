package herdrcore

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/darkodemic/smith/internal/backend"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/terminal"
)

const agentPath = "/usr/local/libexec/smith-fake-agent"

// fakeTerminal is one terminal record of the fake core.
type fakeTerminal struct {
	address, name, state string
	pid                  int
	exitCode, signal     *int
	// fgArgv and fgPID describe the foreground process; an empty fgArgv
	// leaves the key out of the record, as herdr-core does right after a
	// start.
	fgArgv []string
	fgPID  int
	status string
	labels []string
	// argv is the record's own argv: the launch wrapper's for a terminal
	// Smith started, the shell's once herdr-core replaced a lost program.
	// Empty leaves the key out.
	argv []string
	// reason is why the program ended or was lost; empty is null.
	reason string
}

// fakeCore emulates the herdr-core 0.1.21 CLI surface Smith uses. The JSON
// shapes are the ones recorded in docs/observations/herdr-core-spike.md.
type fakeCore struct {
	terminals []*fakeTerminal
	seq       int
	corePID   int
	calls     []string
	// supervisor is the JSON `smith-session-init status` returns; empty
	// means the command fails. supervisorAfter replaces it after that many
	// status calls.
	supervisor      string
	supervisorAfter map[int]string
	statusCalls     int
	// execAfter is the number of `get` calls after which a started wrapper
	// has become the agent; a negative value means never.
	execAfter int
	gets      int
	// exitOnStart makes a started terminal finish at once with this code.
	exitOnStart *int
	stopped     bool
	// killIgnored makes `kill` leave the terminal live, and killRefused
	// makes it answer with an error after ending the terminal.
	killIgnored, killRefused bool
}

// supervisedPID is the process id the fake supervisor records for the core.
const supervisedPID = 40

func supervisorJSON(state string) string {
	return fmt.Sprintf(`{"services":[{"name":"sshd","state":"ready","pid":7},{"name":"herdr-core","state":%q,"pid":%d,"exit_code":0}]}`, state, supervisedPID)
}

func newFakeCore() *fakeCore {
	return &fakeCore{corePID: supervisedPID, supervisor: supervisorJSON("ready")}
}

func (f *fakeCore) find(ref string) *fakeTerminal {
	for _, t := range f.terminals {
		if t.address == ref {
			return t
		}
	}
	return nil
}

func (f *fakeCore) recordJSON(t *fakeTerminal, full bool) map[string]any {
	rec := map[string]any{"address": t.address, "name": t.name, "state": t.state}
	if !full {
		// A row of `hc ls` names the status as a bare state.
		if t.status != "" {
			rec["agent"], rec["status"], rec["turn"] = "codex", t.status, 1
		}
		return rec
	}
	rec["pid"], rec["exit_code"], rec["signal"], rec["status"] = t.pid, t.exitCode, t.signal, nil
	if len(t.argv) > 0 {
		rec["argv"] = t.argv
	}
	rec["reason"] = nil
	if t.reason != "" {
		rec["reason"] = t.reason
	}
	if t.pid == 0 {
		rec["pid"] = nil
	}
	labels := map[string]string{}
	for _, l := range t.labels {
		k, v, _ := strings.Cut(l, "=")
		labels[k] = v
	}
	rec["labels"] = labels
	if len(t.fgArgv) > 0 {
		rec["foreground"] = map[string]any{"pid": t.fgPID, "argv": t.fgArgv}
	}
	if t.status != "" {
		rec["status"] = map[string]any{"state": t.status}
	}
	return rec
}

func refusal(exit int, kind, message string) backend.ExecResult {
	doc, _ := json.Marshal(map[string]any{"error": map[string]string{"kind": kind, "message": message, "hint": "see `hc ls --all`"}})
	return backend.ExecResult{ExitCode: exit, Stderr: append([]byte("hc: no systemd user manager here: the core ends with whatever started it\n"), doc...)}
}

func (f *fakeCore) Exec(_ context.Context, cmd backend.Command) (backend.ExecResult, error) {
	f.calls = append(f.calls, strings.Join(cmd.Argv, " "))
	out := func(v any) backend.ExecResult { b, _ := json.Marshal(v); return backend.ExecResult{Stdout: b} }
	argv := cmd.Argv
	if argv[0] == DefaultSessionInit {
		f.statusCalls++
		if next, ok := f.supervisorAfter[f.statusCalls]; ok {
			f.supervisor = next
		}
		if f.supervisor == "" {
			return backend.ExecResult{ExitCode: 1}, nil
		}
		return backend.ExecResult{Stdout: []byte(f.supervisor)}, nil
	}
	if argv[0] != DefaultBinary {
		return backend.ExecResult{ExitCode: 127}, nil
	}
	switch argv[1] {
	case "--version":
		return backend.ExecResult{Stdout: []byte("hc 0.1.21\n")}, nil
	case "server":
		if argv[2] == "stop" {
			f.stopped = true
			return out(map[string]any{"stopped": true}), nil
		}
		return out(map[string]any{"pid": f.corePID, "version": "0.1.21", "live": len(f.terminals)}), nil
	case "ls":
		all := strings.Contains(strings.Join(argv, " "), "--all")
		list := []map[string]any{}
		for _, t := range f.terminals {
			if all || t.state == stateLive {
				list = append(list, f.recordJSON(t, false))
			}
		}
		return out(map[string]any{"hidden_finished": 0, "terminals": list}), nil
	case "get":
		t := f.find(argv[2])
		if t == nil {
			return refusal(3, "not_found", `no terminal "`+argv[2]+`"`), nil
		}
		f.gets++
		if t.state == stateLive && len(t.fgArgv) > 0 && t.fgArgv[0] == DefaultSessionInit && f.execAfter >= 0 && f.gets > f.execAfter {
			t.fgArgv = []string{agentPath, "run"}
		}
		return out(f.recordJSON(t, true)), nil
	case "rm":
		for i, t := range f.terminals {
			if t.address == argv[2] {
				if t.state == stateLive {
					return refusal(1, "still_live", `"`+argv[2]+`" is still live`), nil
				}
				f.terminals = append(f.terminals[:i], f.terminals[i+1:]...)
				return out(map[string]any{"removed": argv[2]}), nil
			}
		}
		return refusal(3, "not_found", `no terminal "`+argv[2]+`"`), nil
	case "kill":
		if t := f.find(argv[2]); t != nil && !f.killIgnored {
			sig := 1
			t.state, t.signal, t.fgArgv = stateFinished, &sig, nil
		}
		if f.killRefused {
			return refusal(1, "not_live", `"`+argv[2]+`" has ended`), nil
		}
		return out(map[string]any{"killed": argv[2]}), nil
	case "run":
		var name string
		var labels, program []string
		for i := 2; i < len(argv); i++ {
			switch argv[i] {
			case "--name":
				name = argv[i+1]
				i++
			case "--label":
				labels = append(labels, argv[i+1])
				i++
			case "--cwd":
				i++
			case "--":
				program = argv[i+1:]
				i = len(argv)
			}
		}
		for _, t := range f.terminals {
			if t.name == name && t.state == stateLive {
				return refusal(1, "name_taken", `a live terminal is already named "`+name+`"`), nil
			}
		}
		f.seq++
		t := &fakeTerminal{address: fmt.Sprintf("t%d", f.seq), name: name, state: stateLive, pid: 100 + f.seq, fgPID: 100 + f.seq, fgArgv: program, argv: program, labels: labels}
		if f.exitOnStart != nil {
			t.state, t.exitCode, t.fgArgv = stateFinished, f.exitOnStart, nil
		}
		f.terminals = append(f.terminals, t)
		return out(f.recordJSON(t, false)), nil
	}
	return backend.ExecResult{ExitCode: 2, Stderr: []byte("unknown command")}, nil
}

func (f *fakeCore) Stream(context.Context, backend.Command) (backend.Stream, error) {
	return nil, ops.New(ops.CategoryUnsupported, "no streams")
}

func testProvider() *Provider {
	p := New()
	now := time.Unix(0, 0)
	p.Now = func() time.Time { return now }
	p.Sleep = func(d time.Duration) { now = now.Add(d) }
	return p
}

func agentCommand() backend.Command {
	return backend.Command{Argv: []string{agentPath, "run"}, Cwd: "/workspace"}
}

func category(t *testing.T, err error) ops.Category {
	t.Helper()
	e, ok := ops.As(err)
	if !ok {
		t.Fatalf("not an ops error: %v", err)
	}
	return e.Category
}

func TestProbeReadsTheVersionWithoutAskingTheCore(t *testing.T) {
	f := newFakeCore()
	caps, err := testProvider().Probe(context.Background(), f)
	if err != nil {
		t.Fatal(err)
	}
	if caps.Provider != Name || caps.Version != "0.1.21" || !caps.Headless || !caps.Observers {
		t.Fatalf("capabilities: %+v", caps)
	}
	if len(f.calls) != 1 || f.calls[0] != DefaultBinary+" --version" {
		t.Fatalf("a probe must not make a call that starts a core: %v", f.calls)
	}
}

func TestEnsureServerWaitsForTheSupervisorBeforeAskingTheCore(t *testing.T) {
	f := newFakeCore()
	f.supervisor = supervisorJSON("starting")
	f.supervisorAfter = map[int]string{3: supervisorJSON("ready")}
	ref, err := testProvider().EnsureServer(context.Background(), f, terminal.Ref{SandboxID: "s1"})
	if err != nil {
		t.Fatal(err)
	}
	if ref.SocketPath != "/home/dev/.local/state/herdr-core/default/default.sock" || ref.ServerName != "default" || ref.SandboxID != "s1" {
		t.Fatalf("ref: %+v", ref)
	}
	for i, c := range f.calls {
		if strings.HasPrefix(c, DefaultBinary) && i < 3 {
			t.Fatalf("herdr-core was asked before the supervisor reported it ready: %v", f.calls)
		}
	}
}

func TestEnsureServerRefusesACoreTheSupervisorDidNotStart(t *testing.T) {
	f := newFakeCore()
	f.corePID = 99
	_, err := testProvider().EnsureServer(context.Background(), f, terminal.Ref{})
	if err == nil || category(t, err) != ops.CategoryPrecondition || !strings.Contains(err.Error(), "pid 99") {
		t.Fatalf("want a precondition error naming the foreign core, got %v", err)
	}
}

func TestEnsureServerReportsAFailedOrMissingService(t *testing.T) {
	cases := map[string]string{
		"exited":     supervisorJSON("exited"),
		"not listed": `{"services":[{"name":"sshd","state":"ready","pid":7},{"name":"herdr","state":"ready","pid":9}]}`,
		"no status":  "",
	}
	for name, sup := range cases {
		t.Run(name, func(t *testing.T) {
			f := newFakeCore()
			f.supervisor = sup
			_, err := testProvider().EnsureServer(context.Background(), f, terminal.Ref{})
			if err == nil || category(t, err) != ops.CategoryPrecondition {
				t.Fatalf("want a precondition error, got %v", err)
			}
			for _, c := range f.calls {
				if strings.HasPrefix(c, DefaultBinary) {
					t.Fatalf("herdr-core must not be asked (the call would start a core): %v", f.calls)
				}
			}
		})
	}
}

func TestLaunchRunsTheWrapperFromItsArgvAndWaitsForTheAgent(t *testing.T) {
	f := newFakeCore()
	f.execAfter = 2
	aref, err := testProvider().Launch(context.Background(), f, terminal.Ref{}, agentCommand(), "primary")
	if err != nil {
		t.Fatal(err)
	}
	if aref.PaneID != "t1" || aref.PID != 101 || aref.Title != "primary" || aref.Command != agentPath {
		t.Fatalf("agent ref: %+v", aref)
	}
	want := DefaultBinary + " run --bg --json --name primary --cwd /workspace --label smith=primary --no-parent -- " + DefaultSessionInit + " agent launch --id primary"
	found := false
	for _, c := range f.calls {
		if c == want {
			found = true
		}
		if strings.Contains(c, agentPath) {
			t.Fatalf("the agent's argv must stay in the staged launch, not in the terminal's argv: %s", c)
		}
		if strings.Contains(c, "--keep") {
			t.Fatalf("--keep would let herdr-core bring a terminal back by itself: %s", c)
		}
	}
	if !found {
		t.Fatalf("run call missing or different:\n%s", strings.Join(f.calls, "\n"))
	}
}

func TestLaunchRemovesFinishedRecordsOfTheSameName(t *testing.T) {
	f := newFakeCore()
	code := 0
	f.seq = 2
	f.terminals = []*fakeTerminal{
		{address: "t1", name: "primary", state: stateFinished, exitCode: &code},
		{address: "t2", name: "shell", state: stateFinished, exitCode: &code},
	}
	aref, err := testProvider().Launch(context.Background(), f, terminal.Ref{}, agentCommand(), "primary")
	if err != nil {
		t.Fatal(err)
	}
	if aref.PaneID != "t3" {
		t.Fatalf("agent ref: %+v", aref)
	}
	if f.find("t1") != nil || f.find("t2") == nil {
		t.Fatal("only the finished records named after the launch are removed")
	}
}

func TestLaunchRefusesALiveTerminalOfTheSameName(t *testing.T) {
	f := newFakeCore()
	f.terminals = []*fakeTerminal{{address: "t1", name: "primary", state: stateLive, pid: 50, fgPID: 50, fgArgv: []string{agentPath}}}
	_, err := testProvider().Launch(context.Background(), f, terminal.Ref{}, agentCommand(), "primary")
	if err == nil || category(t, err) != ops.CategoryConflict {
		t.Fatalf("want a conflict, got %v", err)
	}
	for _, c := range f.calls {
		if strings.Contains(c, " run ") || strings.Contains(c, " kill ") || strings.Contains(c, " rm ") {
			t.Fatalf("a live terminal must be left alone: %s", c)
		}
	}
}

// The Herdr app shows a terminal only when it carries the app's space and
// tab labels (seen on the reference host, 23 November 2026: the sandbox's
// machine was there and the agent was not). The ids must be the same at
// every start of the same sandbox, so that the agent keeps its place.
func TestLaunchLabelsTheTerminalForTheHerdrApp(t *testing.T) {
	labelsOf := func(sandboxID string) map[string]string {
		t.Helper()
		f := newFakeCore()
		if _, err := testProvider().Launch(context.Background(), f, terminal.Ref{SandboxID: sandboxID}, agentCommand(), "primary"); err != nil {
			t.Fatal(err)
		}
		labels := map[string]string{}
		for _, l := range f.find("t1").labels {
			k, v, _ := strings.Cut(l, "=")
			labels[k] = v
		}
		return labels
	}
	first := labelsOf("0d7f4a52-demo")
	if len(first) != 3 || first[LabelKey] != "primary" {
		t.Fatalf("labels: %v", first)
	}
	for key, prefix := range map[string]string{SpaceLabel: "sp", TabLabel: "tb"} {
		id, ok := strings.CutPrefix(first[key], prefix)
		if !ok || len(id) != 32 || strings.Trim(id, "0123456789abcdef") != "" {
			t.Fatalf("%s is not %s and 32 hex digits: %q", key, prefix, first[key])
		}
	}
	if again := labelsOf("0d7f4a52-demo"); again[SpaceLabel] != first[SpaceLabel] || again[TabLabel] != first[TabLabel] {
		t.Fatalf("the same sandbox must get the same ids:\n%v\n%v", first, again)
	}
	other := labelsOf("91c3b0e8-demo")
	if other[SpaceLabel] == first[SpaceLabel] || other[TabLabel] == first[TabLabel] {
		t.Fatalf("another sandbox must get ids of its own: %v", other)
	}
	if none := labelsOf(""); len(none) != 1 {
		t.Fatalf("without a sandbox id there is nothing to derive the ids from: %v", none)
	}
	// One space for the sandbox, and a tab of its own for another launch.
	space, tab := appLabels("0d7f4a52-demo", "primary"), appLabels("0d7f4a52-demo", "review")
	if space[0] != tab[0] || space[1] == tab[1] {
		t.Fatalf("another launch name shares the space and gets its own tab:\n%v\n%v", space, tab)
	}
}

// The Herdr app turns keep on for a terminal it shows. A kept terminal whose
// agent was lost stays live with a shell in it, under the agent's name; on
// the reference host the next start then failed with the conflict of a live
// terminal (23 November 2026).
func TestLaunchEndsTheShellHerdrCoreLeftInTheAgentsTerminal(t *testing.T) {
	f := newFakeCore()
	f.seq = 1
	f.terminals = []*fakeTerminal{{address: "t1", name: "primary", state: stateLive, pid: 785, fgPID: 790, fgArgv: []string{"/usr/bin/less", "notes"}, argv: []string{"/bin/bash"}, labels: []string{"smith=primary"}}}
	aref, err := testProvider().Launch(context.Background(), f, terminal.Ref{}, agentCommand(), "primary")
	if err != nil {
		t.Fatal(err)
	}
	if aref.PaneID != "t2" || f.find("t1") != nil {
		t.Fatalf("want the shell's terminal removed and a new one started, got %+v", aref)
	}
	// The shell is ended before its record is removed; the fake core, like
	// herdr-core, removes no live terminal.
	calls := strings.Join(f.calls, "\n")
	kill, rm := strings.Index(calls, DefaultBinary+" kill t1 "), strings.Index(calls, DefaultBinary+" rm t1 ")
	if kill < 0 || rm < kill {
		t.Fatalf("want kill t1 and then rm t1:\n%s", calls)
	}
}

// For a second or so after the agent of a kept terminal is lost the record
// is live without a process and still under the wrapper's argv; a start in
// that moment failed with the conflict of a live terminal on the reference
// host (23 November 2026).
func TestLaunchEndsAKeptTerminalThatHasNoShellYet(t *testing.T) {
	f := newFakeCore()
	f.seq = 1
	kill := 9
	f.terminals = []*fakeTerminal{{address: "t1", name: "primary", state: stateLive, signal: &kill, reason: "signaled", argv: []string{DefaultSessionInit, "agent", "launch", "--id", "primary"}, labels: []string{"smith=primary"}}}
	p := testProvider()
	if _, ok, err := p.FindAgent(context.Background(), f, terminal.Ref{}, "primary", agentPath); ok || err != nil {
		t.Fatalf("no agent runs there: ok=%v err=%v", ok, err)
	}
	aref, err := p.Launch(context.Background(), f, terminal.Ref{}, agentCommand(), "primary")
	if err != nil || aref.PaneID != "t2" || f.find("t1") != nil {
		t.Fatalf("want the kept terminal ended and a new one started, got %+v err=%v", aref, err)
	}
}

func TestLaunchOverAShellThatEndsOnItsOwnOrNotAtAll(t *testing.T) {
	shell := func() *fakeTerminal {
		return &fakeTerminal{address: "t1", name: "primary", state: stateLive, pid: 785, fgPID: 785, fgArgv: []string{"/bin/bash"}, argv: []string{"/bin/bash"}, labels: []string{"smith=primary"}}
	}
	// The kill answers with an error because the shell ended meanwhile: the
	// record is finished, and that is all the launch needs.
	f := newFakeCore()
	f.seq, f.killRefused = 1, true
	f.terminals = []*fakeTerminal{shell()}
	if aref, err := testProvider().Launch(context.Background(), f, terminal.Ref{}, agentCommand(), "primary"); err != nil || aref.PaneID != "t2" {
		t.Fatalf("want a launch over the ended shell, got %+v err=%v", aref, err)
	}

	// A shell that outlives the kill is reported, and nothing is started
	// beside it.
	f = newFakeCore()
	f.seq, f.killIgnored = 1, true
	f.terminals = []*fakeTerminal{shell()}
	_, err := testProvider().Launch(context.Background(), f, terminal.Ref{}, agentCommand(), "primary")
	if err == nil || category(t, err) != ops.CategoryTimeout {
		t.Fatalf("want a timeout, got %v", err)
	}
	for _, c := range f.calls {
		if strings.Contains(c, " run ") || strings.Contains(c, " rm ") {
			t.Fatalf("nothing may be started or removed while the shell lives: %s", c)
		}
	}
}

func TestLaunchLeavesOtherLiveTerminalsOfTheSameNameAlone(t *testing.T) {
	wrapper := []string{DefaultSessionInit, "agent", "launch", "--id", "primary"}
	cases := map[string]*fakeTerminal{
		"the agent itself":                 {address: "t1", name: "primary", state: stateLive, pid: 50, fgPID: 50, fgArgv: []string{agentPath}, argv: wrapper, labels: []string{"smith=primary"}},
		"a shell the operator named so":    {address: "t1", name: "primary", state: stateLive, pid: 50, fgPID: 50, fgArgv: []string{"/bin/bash"}, argv: []string{"/bin/bash"}},
		"a shell labelled for another one": {address: "t1", name: "primary", state: stateLive, pid: 50, fgPID: 50, fgArgv: []string{"/bin/bash"}, argv: []string{"/bin/bash"}, labels: []string{"smith=review"}},
	}
	for name, tm := range cases {
		t.Run(name, func(t *testing.T) {
			f := newFakeCore()
			f.terminals = []*fakeTerminal{tm}
			_, err := testProvider().Launch(context.Background(), f, terminal.Ref{}, agentCommand(), "primary")
			if err == nil || category(t, err) != ops.CategoryConflict {
				t.Fatalf("want a conflict, got %v", err)
			}
			for _, c := range f.calls {
				if strings.Contains(c, " run ") || strings.Contains(c, " kill ") || strings.Contains(c, " rm ") {
					t.Fatalf("the terminal must be left alone: %s", c)
				}
			}
		})
	}
}

func TestLaunchReportsAnAgentThatExitedAtOnce(t *testing.T) {
	f := newFakeCore()
	code := 7
	f.exitOnStart = &code
	_, err := testProvider().Launch(context.Background(), f, terminal.Ref{}, agentCommand(), "primary")
	if err == nil || !strings.Contains(err.Error(), "status 7") {
		t.Fatalf("want the exit status in the error, got %v", err)
	}
	if f.find("t1") == nil {
		t.Fatal("the finished record stays, with the output on it")
	}
}

func TestLaunchTimesOutAndEndsAWrapperThatNeverBecameTheAgent(t *testing.T) {
	f := newFakeCore()
	f.execAfter = -1
	_, err := testProvider().Launch(context.Background(), f, terminal.Ref{}, agentCommand(), "primary")
	if err == nil || category(t, err) != ops.CategoryTimeout {
		t.Fatalf("want a timeout, got %v", err)
	}
	if tm := f.find("t1"); tm == nil || tm.state != stateFinished {
		t.Fatal("the wrapper's terminal must be ended so that its name is free again")
	}
}

func TestLaunchValidatesItsInput(t *testing.T) {
	p := testProvider()
	if _, err := p.Launch(context.Background(), newFakeCore(), terminal.Ref{}, backend.Command{Argv: []string{"agent"}}, "primary"); err == nil {
		t.Fatal("a relative agent path must be refused")
	}
	if _, err := p.Launch(context.Background(), newFakeCore(), terminal.Ref{}, agentCommand(), "Primary Agent"); err == nil {
		t.Fatal("a name herdr-core would refuse must be refused first")
	}
}

func TestInspectAgentReadsTheRecord(t *testing.T) {
	seven, term, kill := 7, 15, 9
	cases := []struct {
		name     string
		terminal *fakeTerminal
		ref      terminal.AgentRef
		state    terminal.AgentState
		exit     int
	}{
		{"live without a reported status", &fakeTerminal{address: "t1", state: stateLive, pid: 101}, terminal.AgentRef{PaneID: "t1", PID: 101}, terminal.AgentWorking, -1},
		{"blocked", &fakeTerminal{address: "t1", state: stateLive, pid: 101, status: "blocked"}, terminal.AgentRef{PaneID: "t1", PID: 101}, terminal.AgentBlocked, -1},
		{"idle", &fakeTerminal{address: "t1", state: stateLive, pid: 101, status: "idle"}, terminal.AgentRef{PaneID: "t1", PID: 101}, terminal.AgentIdle, -1},
		{"working", &fakeTerminal{address: "t1", state: stateLive, pid: 101, status: "working"}, terminal.AgentRef{PaneID: "t1", PID: 101}, terminal.AgentWorking, -1},
		{"exited with a code", &fakeTerminal{address: "t1", state: stateFinished, pid: 101, exitCode: &seven}, terminal.AgentRef{PaneID: "t1", PID: 101}, terminal.AgentExited, 7},
		{"ended by a signal", &fakeTerminal{address: "t1", state: stateFinished, pid: 101, signal: &term}, terminal.AgentRef{PaneID: "t1", PID: 101}, terminal.AgentExited, 143},
		{"another program at the address", &fakeTerminal{address: "t1", state: stateLive, pid: 555}, terminal.AgentRef{PaneID: "t1", PID: 101}, terminal.AgentExited, -1},
		{"record removed", &fakeTerminal{address: "t9", state: stateLive, pid: 101}, terminal.AgentRef{PaneID: "t1", PID: 101}, terminal.AgentExited, -1},
		{"the agent under its wrapper's argv", &fakeTerminal{address: "t1", state: stateLive, pid: 101, argv: []string{DefaultSessionInit, "agent", "launch", "--id", "primary"}, status: "idle"}, terminal.AgentRef{PaneID: "t1", PID: 101}, terminal.AgentIdle, -1},
		{"a shell herdr-core put in the agent's place", &fakeTerminal{address: "t1", state: stateLive, pid: 101, argv: []string{"/bin/bash"}}, terminal.AgentRef{PaneID: "t1", PID: 101}, terminal.AgentExited, -1},
		{"a kept terminal before its shell", &fakeTerminal{address: "t1", state: stateLive, signal: &kill, reason: "signaled", argv: []string{DefaultSessionInit, "agent", "launch", "--id", "primary"}}, terminal.AgentRef{PaneID: "t1"}, terminal.AgentExited, -1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeCore()
			f.terminals = []*fakeTerminal{tc.terminal}
			st, err := testProvider().InspectAgent(context.Background(), f, terminal.Ref{}, tc.ref)
			if err != nil {
				t.Fatal(err)
			}
			if st.State != tc.state || st.ExitCode != tc.exit {
				t.Fatalf("got %s exit %d, want %s exit %d", st.State, st.ExitCode, tc.state, tc.exit)
			}
		})
	}
	if _, err := testProvider().InspectAgent(context.Background(), newFakeCore(), terminal.Ref{}, terminal.AgentRef{PID: 101}); err == nil {
		t.Fatal("a reference without an address must be refused")
	}
}

func TestFindAgentAdoptsOnlyATerminalWhoseProgramIsTheAgent(t *testing.T) {
	f := newFakeCore()
	f.terminals = []*fakeTerminal{
		{address: "t1", name: "primary", state: stateFinished},
		{address: "t2", name: "shell", state: stateLive, pid: 60, fgPID: 60, fgArgv: []string{"/bin/zsh"}},
		{address: "t3", name: "primary", state: stateLive, pid: 70, fgPID: 70, fgArgv: []string{agentPath, "run"}},
	}
	aref, ok, err := testProvider().FindAgent(context.Background(), f, terminal.Ref{}, "primary", agentPath)
	if err != nil || !ok {
		t.Fatalf("want the agent found, got ok=%v err=%v", ok, err)
	}
	if aref.PaneID != "t3" || aref.PID != 70 {
		t.Fatalf("agent ref: %+v", aref)
	}

	// A wrapper that has not become the agent yet is not adopted.
	f = newFakeCore()
	f.execAfter = -1
	f.terminals = []*fakeTerminal{{address: "t1", name: "primary", state: stateLive, pid: 70, fgPID: 70, fgArgv: []string{DefaultSessionInit, "agent", "launch", "--id", "primary"}}}
	if _, ok, err := testProvider().FindAgent(context.Background(), f, terminal.Ref{}, "primary", agentPath); ok || err != nil {
		t.Fatalf("want nothing found, got ok=%v err=%v", ok, err)
	}
}

// A kept terminal whose agent was lost holds a shell, and whatever the
// operator runs in that shell is a child in the foreground: neither is the
// agent.
func TestFindAgentDoesNotAdoptAShellHerdrCoreLeftInTheAgentsTerminal(t *testing.T) {
	for name, fg := range map[string]*fakeTerminal{
		"the shell at its prompt": {fgPID: 70, fgArgv: []string{"/bin/bash"}},
		"a command in the shell":  {fgPID: 88, fgArgv: []string{agentPath, "run"}},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFakeCore()
			f.terminals = []*fakeTerminal{{address: "t1", name: "primary", state: stateLive, pid: 70, fgPID: fg.fgPID, fgArgv: fg.fgArgv, argv: []string{"/bin/bash"}, labels: []string{"smith=primary"}}}
			if _, ok, err := testProvider().FindAgent(context.Background(), f, terminal.Ref{}, "primary", agentPath); ok || err != nil {
				t.Fatalf("want nothing found, got ok=%v err=%v", ok, err)
			}
		})
	}
}

// A row of `hc ls` carries the status as a bare state and `hc get` as an
// object. An agent that reports a status (Claude Code, Codex) must not break
// the calls that list: the launch after a failed start and the adoption of a
// running agent both failed with "herdr-core ls is not valid JSON" on the
// reference host.
func TestListingReadsTerminalsThatReportAStatus(t *testing.T) {
	f := newFakeCore()
	f.terminals = []*fakeTerminal{{address: "t1", name: "primary", state: stateLive, pid: 70, fgPID: 70, fgArgv: []string{agentPath}, status: "done"}}
	aref, ok, err := testProvider().FindAgent(context.Background(), f, terminal.Ref{}, "primary", agentPath)
	if err != nil || !ok || aref.PaneID != "t1" {
		t.Fatalf("want the reporting agent found, got %+v ok=%v err=%v", aref, ok, err)
	}
	_, err = testProvider().Launch(context.Background(), f, terminal.Ref{}, agentCommand(), "primary")
	if err == nil || category(t, err) != ops.CategoryConflict {
		t.Fatalf("want the conflict of a live terminal, got %v", err)
	}

	f = newFakeCore()
	code := 0
	f.seq = 1
	f.terminals = []*fakeTerminal{{address: "t1", name: "primary", state: stateFinished, exitCode: &code, status: "done"}}
	if aref, err := testProvider().Launch(context.Background(), f, terminal.Ref{}, agentCommand(), "primary"); err != nil || aref.PaneID != "t2" {
		t.Fatalf("want a launch over the finished record, got %+v err=%v", aref, err)
	}
}

func TestLaunchedTreatsAChildInTheForegroundAsTheAgentRunning(t *testing.T) {
	p := testProvider()
	rec := record{State: stateLive, PID: 70}
	if p.launched(rec, agentPath) {
		t.Fatal("no foreground yet: not launched")
	}
	rec.Foreground = &struct {
		PID  int      `json:"pid"`
		Argv []string `json:"argv"`
	}{PID: 88, Argv: []string{"/usr/bin/git", "status"}}
	if !p.launched(rec, agentPath) {
		t.Fatal("a child in the foreground means the wrapper is gone")
	}
}

func TestStopServerStopsTheCore(t *testing.T) {
	f := newFakeCore()
	if err := testProvider().StopServer(context.Background(), f, terminal.Ref{}); err != nil || !f.stopped {
		t.Fatalf("stopped=%v err=%v", f.stopped, err)
	}
}
