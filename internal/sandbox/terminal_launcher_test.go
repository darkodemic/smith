package sandbox

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	fakeagent "github.com/darkodemic/smith/internal/agent/fake"
	"github.com/darkodemic/smith/internal/backend"
	"github.com/darkodemic/smith/internal/backend/fake"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/sessioninit"
	"github.com/darkodemic/smith/internal/terminal/herdrtui"
)

// herdrSim emulates the Herdr CLI inside the fake backend for interactive
// sandboxes: the pane's "shell" runs the typed command through the harness's
// fake agent handler so persistence in the home volume is real.
type herdrSim struct {
	h     *harness
	panes map[string]map[string]string // runtime id -> pane -> label
	fg    map[string]string            // runtime id/pane -> argv0 of the foreground process
	pids  map[string]int
	exits map[string]string // runtime id/file -> content
	seq   int
	runs  int
	// staged records every launch document the wrapper resolved.
	staged []sessioninit.LaunchRequest
}

func newHerdrSim(h *harness) *herdrSim {
	return &herdrSim{h: h, panes: map[string]map[string]string{}, fg: map[string]string{}, pids: map[string]int{}, exits: map[string]string{}}
}

func (s *herdrSim) key(rt *fake.Runtime, pane string) string { return rt.Ref.ID + "/" + pane }

func (s *herdrSim) install() {
	s.h.be.Handle(herdrtui.DefaultBinary, s.herdr)
	s.h.be.Handle("/bin/cat", s.cat)
	s.h.be.Handle("/bin/rm", func(context.Context, *fake.Runtime, backend.Command) (backend.ExecResult, error) {
		return backend.ExecResult{}, nil
	})
	s.h.be.Handle("/bin/kill", s.kill)
}

func (s *herdrSim) cat(_ context.Context, rt *fake.Runtime, cmd backend.Command) (backend.ExecResult, error) {
	if cmd.Argv[1] == herdrtui.DefaultHome+"/.config/herdr/config.toml" {
		return backend.ExecResult{Stdout: []byte("[session]\nresume_agents_on_restore = false\n")}, nil
	}
	if v, ok := s.exits[rt.Ref.ID+"/"+cmd.Argv[1]]; ok {
		return backend.ExecResult{Stdout: []byte(v)}, nil
	}
	return backend.ExecResult{ExitCode: 1}, nil
}

func (s *herdrSim) kill(_ context.Context, rt *fake.Runtime, cmd backend.Command) (backend.ExecResult, error) {
	// A cooperative stop through the fake agent binary ends the process the
	// harness tracks; reflect that in the pane before answering.
	if p := s.h.procOf(rt); p != nil && !p.running {
		for k := range s.pids {
			if strings.HasPrefix(k, rt.Ref.ID+"/") {
				s.endAgent(rt, strings.TrimPrefix(k, rt.Ref.ID+"/"), p.exit)
			}
		}
	}
	pid := cmd.Argv[2]
	for k, p := range s.pids {
		if strings.HasPrefix(k, rt.Ref.ID+"/") && fmt.Sprint(p) == pid {
			if cmd.Argv[1] == "-0" {
				return backend.ExecResult{}, nil
			}
			// Signal delivered: the agent in the pane stops.
			s.endAgent(rt, strings.TrimPrefix(k, rt.Ref.ID+"/"), 143)
			return backend.ExecResult{}, nil
		}
	}
	return backend.ExecResult{ExitCode: 1}, nil
}

// endAgent finishes the pane's foreground process with an exit status.
func (s *herdrSim) endAgent(rt *fake.Runtime, pane string, code int) {
	k := s.key(rt, pane)
	delete(s.pids, k)
	s.fg[k] = "/bin/sh"
	s.exits[rt.Ref.ID+"/"+herdrtui.ExitFile(s.panes[rt.Ref.ID][pane])] = fmt.Sprintf("%d\n", code)
	if p := s.h.procOf(rt); p != nil {
		p.running = false
		p.exit = code
	}
}

func (s *herdrSim) herdr(ctx context.Context, rt *fake.Runtime, cmd backend.Command) (backend.ExecResult, error) {
	out := func(v any) backend.ExecResult { b, _ := json.Marshal(v); return backend.ExecResult{Stdout: b} }
	argv := cmd.Argv
	if s.panes[rt.Ref.ID] == nil {
		s.panes[rt.Ref.ID] = map[string]string{}
	}
	panes := s.panes[rt.Ref.ID]
	switch strings.Join(argv[1:], " ") {
	case "--version":
		return backend.ExecResult{Stdout: []byte("herdr 0.9.5\n")}, nil
	case "status server --json":
		return backend.ExecResult{Stdout: []byte(`{"status":"running","running":true,"version":"0.9.5","protocol":22,"capabilities":{"detached_server_daemon":true},"socket":"/home/dev/.config/herdr/herdr.sock"}`)}, nil
	case "workspace list":
		var ws []map[string]any
		if len(panes) > 0 {
			ws = append(ws, map[string]any{"workspace_id": "w1", "label": herdrtui.DefaultLabel})
		}
		return out(map[string]any{"result": map[string]any{"workspaces": ws}}), nil
	case "pane list":
		var list []map[string]any
		for id, label := range panes {
			list = append(list, map[string]any{"pane_id": id, "label": label, "workspace_id": "w1"})
		}
		return out(map[string]any{"result": map[string]any{"panes": list}}), nil
	}
	switch {
	case argv[1] == "workspace" && argv[2] == "create":
		panes["w1:p1"] = ""
		s.fg[s.key(rt, "w1:p1")] = "/bin/sh"
		return out(map[string]any{"result": map[string]any{"root_pane": map[string]any{"pane_id": "w1:p1"}, "workspace": map[string]any{"workspace_id": "w1", "label": herdrtui.DefaultLabel}}}), nil
	case argv[1] == "pane" && argv[2] == "split":
		s.seq++
		id := fmt.Sprintf("w1:p%d", s.seq+1)
		panes[id] = ""
		s.fg[s.key(rt, id)] = "/bin/sh"
		return out(map[string]any{"result": map[string]any{"pane": map[string]any{"pane_id": id}}}), nil
	case argv[1] == "pane" && argv[2] == "rename":
		panes[argv[3]] = argv[4]
		return backend.ExecResult{Stdout: []byte("{}")}, nil
	case argv[1] == "pane" && argv[2] == "run":
		// The pane's shell runs the launch wrapper: resolve the staged
		// document by id and run its argv through the fake agent handler.
		line := argv[4]
		if !strings.HasPrefix(line, "'"+SessionInitPath+"' agent launch --id '") {
			return backend.ExecResult{ExitCode: 2, Stderr: []byte("pane must run the launch wrapper: " + line)}, nil
		}
		if strings.Contains(line, "=") {
			return backend.ExecResult{ExitCode: 2, Stderr: []byte("pane command must not carry environment: " + line)}, nil
		}
		id := strings.SplitN(strings.TrimPrefix(line, "'"+SessionInitPath+"' agent launch --id '"), "'", 2)[0]
		req, ok := rt.State.Get("launch:" + id).(*sessioninit.LaunchRequest)
		if !ok {
			s.exits[rt.Ref.ID+"/"+herdrtui.ExitFile(panes[argv[3]])] = "1\n"
			return backend.ExecResult{}, nil
		}
		agentArgv := req.Argv
		var env []string
		for k, v := range req.Env {
			env = append(env, k+"="+v)
		}
		s.staged = append(s.staged, *req)
		res, err := s.h.fakeAgent(ctx, rt, backend.Command{Argv: agentArgv, Env: env, Cwd: req.Cwd, User: "dev"})
		if err != nil {
			return backend.ExecResult{}, err
		}
		if res.ExitCode != 0 {
			s.exits[rt.Ref.ID+"/"+herdrtui.ExitFile(panes[argv[3]])] = fmt.Sprintf("%d\n", res.ExitCode)
			return backend.ExecResult{}, nil
		}
		s.h.pids++
		s.runs++
		pid := 4000 + s.h.pids
		rt.State.Set("agent:primary", &proc{pid: pid, running: true, argv: agentArgv})
		s.fg[s.key(rt, argv[3])] = agentArgv[0]
		s.pids[s.key(rt, argv[3])] = pid
		return backend.ExecResult{}, nil
	case argv[1] == "pane" && argv[2] == "process-info":
		k := s.key(rt, argv[4])
		procs := []map[string]any{{"pid": 100, "argv": []string{"/bin/sh"}}}
		if fg := s.fg[k]; fg != "" && fg != "/bin/sh" {
			procs = []map[string]any{{"pid": s.pids[k], "argv": []string{fg}}}
		}
		return out(map[string]any{"result": map[string]any{"process_info": map[string]any{"shell_pid": 100, "foreground_processes": procs}}}), nil
	case argv[1] == "pane" && argv[2] == "close":
		delete(panes, argv[3])
		return backend.ExecResult{}, nil
	}
	return backend.ExecResult{ExitCode: 2, Stderr: []byte("unknown herdr call: " + strings.Join(argv, " "))}, nil
}

// newTerminalHarness is the interactive harness with the agent launched in a
// simulated Herdr pane.
func newTerminalHarness(t *testing.T) (*interactiveHarness, *herdrSim) {
	t.Helper()
	h := newInteractiveHarness(t)
	sim := newHerdrSim(h.harness)
	sim.install()
	prov := herdrtui.New()
	prov.LaunchTimeout = 2 * time.Second
	prov.Sleep = func(time.Duration) {}
	svc, err := New(Options{Store: h.st, Backend: h.be, Adapters: h.svc.adapters, Config: h.cfg, Access: h.am,
		TerminalLauncher: TerminalLauncher{Provider: prov, User: "dev"},
		Holder:           "test-daemon", AgentStopGrace: 60 * time.Millisecond, PollInterval: 5 * time.Millisecond, StopGrace: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	h.svc = svc
	return h, sim
}

func TestInteractiveAgentRunsInHerdrPane(t *testing.T) {
	h, sim := newTerminalHarness(t)
	created, err := h.svc.Create(h.ctx, h.oc(), CreateRequest{Name: "demo", Adapter: "fake", Project: "demo", Env: map[string]string{"DEMO_FLAG": "pane-must-not-see-this"}})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	started := h.start("demo", false)
	if started.Agent.ObservedAgentState != string(AgentRunning) || started.Agent.NativeSessionID != fakeagent.NativeID(created.Sandbox.ID) {
		t.Fatalf("agent after start = %+v", started.Agent)
	}
	if started.Terminal == nil || started.Terminal.Provider != "herdr-tui" || started.Terminal.Version != "0.9.5" || started.Terminal.PaneID == "" || started.Terminal.PaneTitle != "primary" {
		t.Fatalf("terminal binding = %+v", started.Terminal)
	}
	handle, ok := h.svc.handle(started.Agent)
	if !ok || handle.PaneID != started.Terminal.PaneID || handle.PID == 0 || handle.Command != fakeagent.BinaryPath {
		t.Fatalf("handle = %+v", handle)
	}
	rt := h.be.Runtime(started.Run.RuntimeID)
	// The agent takes the root pane of the workspace; no shell pane sits
	// beside it.
	if handle.PaneID != "w1:p1" || sim.panes[rt.Ref.ID]["w1:p1"] != "primary" || len(sim.panes[rt.Ref.ID]) != 1 {
		t.Fatalf("panes = %+v", sim.panes[rt.Ref.ID])
	}
	if sim.runs != 1 {
		t.Fatalf("fake agent run count = %d", sim.runs)
	}
	// The command typed into the pane names only the launch id (ADR-0010):
	// no agent argv, no environment values. The staged document carried
	// both, and the stage was removed after the launch.
	var typed string
	staged, unstaged := 0, 0
	for _, c := range h.be.Calls() {
		if c.Method != "Exec" || len(c.Args) < 2 {
			continue
		}
		argv, _ := c.Args[1].([]string)
		switch {
		case len(argv) > 4 && argv[0] == herdrtui.DefaultBinary && argv[2] == "run":
			typed = argv[4]
		case len(argv) > 2 && argv[0] == SessionInitPath && argv[2] == "stage":
			staged++
		case len(argv) > 2 && argv[0] == SessionInitPath && argv[2] == "unstage":
			unstaged++
		}
	}
	if typed != "'"+SessionInitPath+"' agent launch --id 'primary'; echo $? > '/tmp/smith-agent-primary.exit'; echo '[smith] agent primary exited'" {
		t.Fatalf("typed command = %s", typed)
	}
	// The launch document stays for as long as the agent is meant to run, so
	// the operator can bring the agent back from any shell in the sandbox
	// with the environment it was launched with. It is removed when the
	// agent is stopped, not when the pane has started.
	if staged != 1 || unstaged != 0 || len(sim.staged) != 1 {
		t.Fatalf("stage/unstage calls = %d/%d, resolved = %d", staged, unstaged, len(sim.staged))
	}
	if req := sim.staged[0]; req.Argv[0] != fakeagent.BinaryPath || req.Cwd != "/workspace" || req.Env["DEMO_FLAG"] != "pane-must-not-see-this" || req.OOMScoreAdj != sessioninit.WorkloadOOMScoreAdj {
		t.Fatalf("staged launch = %+v", req)
	}
	for _, c := range h.be.Calls() {
		if c.Method == "Exec" && len(c.Args) > 1 {
			if argv, _ := c.Args[1].([]string); strings.Contains(strings.Join(argv, " "), "pane-must-not-see-this") {
				t.Fatalf("an approved env value reached an exec argv: %v", argv)
			}
		}
	}
	if rt.State.Get("launch:primary") == nil {
		t.Fatal("launch stage must survive the launch so the agent can be brought back from a shell")
	}

	// Agent-only stop and resume keep SSH and the conversation (A36 shape).
	stopped, err := h.svc.AgentStop(h.ctx, h.oc(), "demo")
	if err != nil {
		t.Fatalf("AgentStop: %v", err)
	}
	// Stopping the agent takes the staged credential with it.
	if rt.State.Get("launch:primary") != nil {
		t.Fatal("launch stage must be removed when the agent is stopped")
	}
	if stopped.Agent.ObservedAgentState != string(AgentStopped) || stopped.Access.State != string(AccessReady) || stopped.Sandbox.ObservedRuntimeState != string(RuntimeRunning) {
		t.Fatalf("after agent stop = %+v access=%+v", stopped.Agent, stopped.Access)
	}
	resumed, err := h.svc.AgentResume(h.ctx, h.oc(), "demo", StartOptions{})
	if err != nil {
		t.Fatalf("AgentResume: %v", err)
	}
	if resumed.Agent.NativeSessionID != started.Agent.NativeSessionID || resumed.Terminal.PaneID != started.Terminal.PaneID || len(sim.panes[rt.Ref.ID]) != 1 {
		t.Fatalf("resume must keep the conversation in the agent's own pane: %+v %+v panes=%v", resumed.Agent, resumed.Terminal, sim.panes[rt.Ref.ID])
	}
	if sim.runs != 2 {
		t.Fatalf("resume did not run the agent again: %d", sim.runs)
	}

	// Reconcile observes the pane process through the terminal launcher.
	report, err := h.svc.Reconcile(h.ctx)
	if err != nil || report.Sandboxes[0].AgentObserved != AgentRunning {
		t.Fatalf("reconcile = %+v %v", report.Sandboxes, err)
	}
	h2, _ := h.svc.handle(resumed.Agent)
	sim.endAgent(rt, h2.PaneID, 0)
	report, _ = h.svc.Reconcile(h.ctx)
	if report.Sandboxes[0].AgentObserved != AgentStopped {
		t.Fatalf("exited pane process must be observed as stopped: %+v", report.Sandboxes[0])
	}

	// Cold resume after a full stop starts the same conversation without any attach (A31 shape).
	h.stop("demo")
	again := h.start("demo", false)
	if again.Agent.NativeSessionID != started.Agent.NativeSessionID || again.Agent.ObservedAgentState != string(AgentRunning) || again.Terminal.PaneID == "" {
		t.Fatalf("cold resume = %+v %+v", again.Agent, again.Terminal)
	}
	if sim.runs != 3 {
		t.Fatalf("cold resume did not launch the agent: %d", sim.runs)
	}
}

func TestPauseUnpauseKeepsAccessAndAgent(t *testing.T) {
	h, _ := newTerminalHarness(t)
	h.create("demo")
	started := h.start("demo", false)
	paused, err := h.svc.Pause(h.ctx, h.oc(), "demo")
	if err != nil {
		t.Fatalf("Pause: %v", err)
	}
	if paused.Sandbox.ObservedRuntimeState != string(RuntimePaused) || paused.Runtime.State != backend.RuntimePaused || paused.Access.State != string(AccessReady) {
		t.Fatalf("paused = %s runtime=%+v access=%+v", paused.Sandbox.ObservedRuntimeState, paused.Runtime, paused.Access)
	}
	if _, err := h.svc.Pause(h.ctx, h.oc(), "demo"); ops.CategoryOf(err) != ops.CategoryConflict {
		t.Fatalf("double pause must conflict, got %v", err)
	}
	if _, err := h.svc.AgentStop(h.ctx, h.oc(), "demo"); ops.CategoryOf(err) != ops.CategoryConflict {
		t.Fatalf("agent commands on a paused runtime must conflict, got %v", err)
	}
	report, _ := h.svc.Reconcile(h.ctx)
	if report.Sandboxes[0].AccessObserved != AccessReady {
		t.Fatalf("paused reconcile must keep access: %+v", report.Sandboxes[0])
	}
	resumed, err := h.svc.Unpause(h.ctx, h.oc(), "demo")
	if err != nil || resumed.Sandbox.ObservedRuntimeState != string(RuntimeRunning) || resumed.Run.RuntimeID != started.Run.RuntimeID {
		t.Fatalf("Unpause = %+v %v", resumed.Sandbox, err)
	}
	if resumed.Agent.NativeSessionID != started.Agent.NativeSessionID || resumed.Agent.ObservedAgentState != string(AgentRunning) {
		t.Fatalf("agent after unpause = %+v", resumed.Agent)
	}
	if _, err := h.svc.Unpause(h.ctx, h.oc(), "demo"); ops.CategoryOf(err) != ops.CategoryConflict {
		t.Fatalf("unpause of a running sandbox must conflict, got %v", err)
	}
	// Resume on a paused sandbox unpauses instead of recreating.
	h.svc.Pause(h.ctx, h.oc(), "demo") //nolint:errcheck // state checked below
	res, err := h.svc.Resume(h.ctx, h.oc(), "demo")
	if err != nil || res.Run.RuntimeID != started.Run.RuntimeID || res.Sandbox.ObservedRuntimeState != string(RuntimeRunning) {
		t.Fatalf("resume of paused = %+v %v", res.Sandbox, err)
	}
}
