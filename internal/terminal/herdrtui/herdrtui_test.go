package herdrtui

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

// fakeHerdr emulates the Herdr 0.9.5 CLI surface Smith uses, keeping panes
// and a foreground process per pane in memory.
type fakeHerdr struct {
	// launched records the launch ids the pane shell ran; agentArgv is what
	// the wrapper execs into.
	launched   []string
	agentArgv  []string
	running    bool
	config     string
	workspaces []string
	panes      map[string]string // pane id -> label
	fg         map[string][]string
	pids       map[string]int
	exitFiles  map[string]string
	calls      []string
	seq        int
	// supervisor is the JSON `smith-session-init status` returns; empty
	// means the command fails.
	supervisor string
	// runningAfter flips running to true after that many herdr calls.
	runningAfter int
	statusCalls  int
}

func newFakeHerdr() *fakeHerdr {
	return &fakeHerdr{running: true, config: "[session]\nresume_agents_on_restore = false\n", panes: map[string]string{}, fg: map[string][]string{}, pids: map[string]int{}, exitFiles: map[string]string{},
		agentArgv: []string{"/usr/local/libexec/smith-fake-agent", "run"}}
}

func (f *fakeHerdr) Exec(_ context.Context, cmd backend.Command) (backend.ExecResult, error) {
	f.calls = append(f.calls, strings.Join(cmd.Argv, " "))
	out := func(v any) backend.ExecResult { b, _ := json.Marshal(v); return backend.ExecResult{Stdout: b} }
	argv := cmd.Argv
	switch argv[0] {
	case "/bin/cat":
		if argv[1] == DefaultHome+"/.config/herdr/config.toml" {
			return backend.ExecResult{Stdout: []byte(f.config)}, nil
		}
		if v, ok := f.exitFiles[argv[1]]; ok {
			return backend.ExecResult{Stdout: []byte(v)}, nil
		}
		return backend.ExecResult{ExitCode: 1}, nil
	case "/bin/rm":
		delete(f.exitFiles, argv[len(argv)-1])
		return backend.ExecResult{}, nil
	case "/bin/kill":
		for _, pid := range f.pids {
			if fmt.Sprint(pid) == argv[2] {
				return backend.ExecResult{}, nil
			}
		}
		return backend.ExecResult{ExitCode: 1}, nil
	case DefaultSessionInit:
		if f.supervisor == "" {
			return backend.ExecResult{ExitCode: 1}, nil
		}
		return backend.ExecResult{Stdout: []byte(f.supervisor)}, nil
	}
	if f.statusCalls++; f.runningAfter > 0 && f.statusCalls >= f.runningAfter {
		f.running = true
	}
	if argv[0] != DefaultBinary {
		return backend.ExecResult{ExitCode: 127}, nil
	}
	switch strings.Join(argv[1:], " ") {
	case "--version":
		return backend.ExecResult{Stdout: []byte("herdr 0.9.5\n")}, nil
	case "status server --json":
		if !f.running {
			return backend.ExecResult{Stdout: []byte(`{"status":"not_running","running":false,"version":null,"protocol":null,"socket":"/home/dev/.config/herdr/herdr.sock"}`)}, nil
		}
		return backend.ExecResult{Stdout: []byte(`{"status":"running","running":true,"version":"0.9.5","protocol":22,"capabilities":{"detached_server_daemon":true},"socket":"/home/dev/.config/herdr/herdr.sock"}`)}, nil
	case "workspace list":
		var ws []map[string]any
		for i, l := range f.workspaces {
			ws = append(ws, map[string]any{"workspace_id": fmt.Sprintf("w%d", i+1), "label": l})
		}
		return out(map[string]any{"result": map[string]any{"workspaces": ws}}), nil
	case "pane list":
		var panes []map[string]any
		for id, label := range f.panes {
			panes = append(panes, map[string]any{"pane_id": id, "label": label, "workspace_id": strings.Split(id, ":")[0]})
		}
		return out(map[string]any{"result": map[string]any{"panes": panes}}), nil
	}
	switch {
	case argv[1] == "workspace" && argv[2] == "create":
		f.workspaces = append(f.workspaces, argv[len(argv)-1])
		id := fmt.Sprintf("w%d", len(f.workspaces))
		root := id + ":p1"
		f.panes[root] = ""
		f.fg[root] = []string{"/bin/sh"}
		return out(map[string]any{"result": map[string]any{"root_pane": map[string]any{"pane_id": root}, "workspace": map[string]any{"workspace_id": id, "label": argv[len(argv)-1]}}}), nil
	case argv[1] == "pane" && argv[2] == "split":
		ws := strings.Split(argv[3], ":")[0]
		f.seq++
		id := fmt.Sprintf("%s:p%d", ws, f.seq+1)
		f.panes[id] = ""
		f.fg[id] = []string{"/bin/sh"}
		return out(map[string]any{"result": map[string]any{"pane": map[string]any{"pane_id": id}}}), nil
	case argv[1] == "pane" && argv[2] == "rename":
		f.panes[argv[3]] = argv[4]
		return out(map[string]any{"result": map[string]any{"pane": map[string]any{"pane_id": argv[3], "label": argv[4]}}}), nil
	case argv[1] == "pane" && argv[2] == "run":
		// The shell runs the launch wrapper; the first process-info call
		// still sees the wrapper reading its document, the next one sees
		// the agent it exec'd into (same PID).
		line := argv[4]
		prefix := "'" + DefaultSessionInit + "' agent launch --id '"
		if !strings.HasPrefix(line, prefix) {
			return backend.ExecResult{ExitCode: 2, Stderr: []byte("pane must run the wrapper: " + line)}, nil
		}
		id := strings.SplitN(strings.TrimPrefix(line, prefix), "'", 2)[0]
		f.launched = append(f.launched, id)
		f.seq++
		f.fg[argv[3]] = []string{DefaultSessionInit, "agent", "launch", "--id", id}
		f.pids[argv[3]] = 4000 + f.seq
		return backend.ExecResult{}, nil
	case argv[1] == "pane" && argv[2] == "process-info":
		pane := argv[4]
		procs := []map[string]any{}
		if fg := f.fg[pane]; len(fg) > 0 && fg[0] == DefaultSessionInit {
			// The wrapper is still in flight: report it, then exec.
			procs = append(procs, map[string]any{"pid": f.pids[pane], "argv": fg})
			f.fg[pane] = f.agentArgv
		} else if len(fg) > 0 && fg[0] != "/bin/sh" {
			procs = append(procs, map[string]any{"pid": f.pids[pane], "argv": fg})
		} else {
			procs = append(procs, map[string]any{"pid": 100, "argv": []string{"/bin/sh"}})
		}
		return out(map[string]any{"result": map[string]any{"process_info": map[string]any{"shell_pid": 100, "foreground_processes": procs}}}), nil
	case argv[1] == "pane" && argv[2] == "close":
		delete(f.panes, argv[3])
		return backend.ExecResult{}, nil
	case argv[1] == "server" && argv[2] == "stop":
		f.running = false
		return backend.ExecResult{}, nil
	}
	return backend.ExecResult{ExitCode: 2, Stderr: []byte("unknown: " + strings.Join(argv, " "))}, nil
}

func (f *fakeHerdr) Stream(context.Context, backend.Command) (backend.Stream, error) {
	return nil, ops.New(ops.CategoryUnsupported, "no streams")
}

// splits counts the `pane split` calls the provider made.
func (f *fakeHerdr) splits() int {
	n := 0
	for _, c := range f.calls {
		if strings.Contains(c, " pane split ") {
			n++
		}
	}
	return n
}

// exitAgent simulates the agent process ending with a status.
func (f *fakeHerdr) exitAgent(pane string, code int) {
	f.fg[pane] = []string{"/bin/sh"}
	delete(f.pids, pane)
	f.exitFiles[ExitFile(f.panes[pane])] = fmt.Sprintf("%d\n", code)
}

func newTestProvider() *Provider {
	p := New()
	p.LaunchTimeout = time.Second
	p.ServerTimeout = 200 * time.Millisecond
	p.Sleep = func(time.Duration) {}
	return p
}

func TestResumeDisabledParsing(t *testing.T) {
	cases := map[string]bool{
		"[session]\nresume_agents_on_restore = false\n":                true,
		"# c\n[session]\n  resume_agents_on_restore=false # keep\n":    true,
		"[session]\nresume_agents_on_restore = true\n":                 false,
		"[other]\nresume_agents_on_restore = false\n":                  false,
		"resume_agents_on_restore = false\n":                           false,
		"":                                                             false,
		"[session]\nfoo = 1\n[ui]\nresume_agents_on_restore = false\n": false,
	}
	for in, want := range cases {
		if got := ResumeDisabled(in); got != want {
			t.Errorf("ResumeDisabled(%q) = %v, want %v", in, got, want)
		}
	}
}

func TestCommandLineNamesOnlyTheLaunch(t *testing.T) {
	line := CommandLine("/usr/local/libexec/smith-session-init", "primary")
	want := `'/usr/local/libexec/smith-session-init' agent launch --id 'primary'; echo $? > '/tmp/smith-agent-primary.exit'; echo '[smith] agent primary exited'`
	if line != want {
		t.Fatalf("line = %s\nwant %s", line, want)
	}
	if got := CommandLine("/x/init", "a'b"); !strings.Contains(got, `--id 'a'\''b'`) {
		t.Fatalf("title must be quoted: %s", got)
	}
}

func TestAgentProcessDetection(t *testing.T) {
	init := "/usr/local/libexec/smith-session-init"
	agent := "/usr/local/bin/claude"
	shellOnly := foregroundInfo{ShellPID: 100}
	shellOnly.Processes = append(shellOnly.Processes, struct {
		PID  int      `json:"pid"`
		Argv []string `json:"argv"`
	}{100, []string{"/bin/sh"}})
	if _, ok := agentProcess(shellOnly, agent, init); ok {
		t.Fatal("the pane shell is not the agent")
	}
	wrapper := foregroundInfo{ShellPID: 100}
	wrapper.Processes = append(wrapper.Processes, struct {
		PID  int      `json:"pid"`
		Argv []string `json:"argv"`
	}{4001, []string{init, "agent", "launch", "--id", "primary"}})
	if _, ok := agentProcess(wrapper, agent, init); ok {
		t.Fatal("the wrapper still reading its document is not the agent")
	}
	shebang := foregroundInfo{ShellPID: 100}
	shebang.Processes = append(shebang.Processes, struct {
		PID  int      `json:"pid"`
		Argv []string `json:"argv"`
	}{4001, []string{"node", agent, "--resume", "x"}})
	if pid, ok := agentProcess(shebang, agent, init); !ok || pid != 4001 {
		t.Fatalf("interpreter-launched agent must be detected: %d %v", pid, ok)
	}
	rewritten := foregroundInfo{ShellPID: 100}
	rewritten.Processes = append(rewritten.Processes, struct {
		PID  int      `json:"pid"`
		Argv []string `json:"argv"`
	}{4002, []string{"claude-renamed"}})
	if pid, ok := agentProcess(rewritten, agent, init); !ok || pid != 4002 {
		t.Fatalf("a non-shell non-wrapper foreground process is the exec'd agent: %d %v", pid, ok)
	}
}

// fgProc is one foreground process as Herdr's process-info reports it.
type fgProc = struct {
	PID  int      `json:"pid"`
	Argv []string `json:"argv"`
}

func TestPaneIdle(t *testing.T) {
	if !paneIdle(foregroundInfo{ShellPID: 100}) {
		t.Fatal("a pane without foreground processes is idle")
	}
	shell := foregroundInfo{ShellPID: 100, Processes: []fgProc{{100, []string{"/bin/zsh"}}}}
	if !paneIdle(shell) {
		t.Fatal("a pane whose only foreground process is its shell is idle")
	}
	busy := foregroundInfo{ShellPID: 100, Processes: []fgProc{{100, []string{"/bin/zsh"}}, {4001, []string{"/usr/bin/vim"}}}}
	if paneIdle(busy) {
		t.Fatal("a command in the foreground makes the pane busy")
	}
	subshell := foregroundInfo{ShellPID: 100, Processes: []fgProc{{4002, []string{"/bin/sh", "-c", "sleep 5"}}}}
	if paneIdle(subshell) {
		t.Fatal("a subshell is not the pane shell")
	}
}

func TestLaunchInspectAndConflicts(t *testing.T) {
	ctx := context.Background()
	fh := newFakeHerdr()
	p := newTestProvider()
	caps, err := p.Probe(ctx, fh)
	if err != nil || caps.Version != "0.9.5" || caps.Protocol != 22 || !caps.Headless {
		t.Fatalf("Probe = %+v %v", caps, err)
	}
	ref, err := p.EnsureServer(ctx, fh, terminal.Ref{SandboxID: "s"})
	if err != nil || ref.SocketPath == "" {
		t.Fatalf("EnsureServer = %+v %v", ref, err)
	}
	cmd := backend.Command{Argv: []string{"/usr/local/libexec/smith-fake-agent", "run"}, Cwd: "/workspace"}
	aref, err := p.Launch(ctx, fh, ref, cmd, "primary")
	if err != nil || aref.PaneID != "w1:p1" || aref.PID == 0 || aref.Command != cmd.Argv[0] {
		t.Fatalf("Launch = %+v %v", aref, err)
	}
	// The agent takes the root pane of the new workspace: no shell pane
	// beside it, nothing split.
	if fh.panes["w1:p1"] != "primary" || len(fh.panes) != 1 || fh.splits() != 0 || len(fh.workspaces) != 1 || fh.workspaces[0] != DefaultLabel {
		t.Fatalf("workspace/pane state = %+v %+v", fh.workspaces, fh.panes)
	}
	st, err := p.InspectAgent(ctx, fh, ref, aref)
	if err != nil || st.State != terminal.AgentWorking || st.PID != aref.PID {
		t.Fatalf("inspect running = %+v %v", st, err)
	}
	fh.exitAgent("w1:p1", 3)
	st, err = p.InspectAgent(ctx, fh, ref, aref)
	if err != nil || st.State != terminal.AgentExited || st.ExitCode != 3 {
		t.Fatalf("inspect exited = %+v %v", st, err)
	}
	// A second launch reuses the managed workspace and the agent's pane, back
	// at its shell since the exit, instead of splitting another one.
	aref2, err := p.Launch(ctx, fh, ref, cmd, "primary")
	if err != nil || len(fh.workspaces) != 1 || aref2.PaneID != aref.PaneID || aref2.PID == aref.PID || len(fh.panes) != 1 || fh.splits() != 0 {
		t.Fatalf("second launch = %+v %v workspaces=%v panes=%v", aref2, err, fh.workspaces, fh.panes)
	}
	// A busy agent pane, here with a command the operator typed into it, is
	// left alone: the agent gets a pane split from the workspace.
	fh.exitAgent("w1:p1", 0)
	fh.fg["w1:p1"] = []string{"/usr/bin/vim", "notes.md"}
	fh.pids["w1:p1"] = 777
	aref3, err := p.Launch(ctx, fh, ref, cmd, "primary")
	if err != nil || aref3.PaneID == aref.PaneID || fh.panes[aref3.PaneID] != "primary" || len(fh.panes) != 2 || fh.splits() != 1 {
		t.Fatalf("launch beside a busy pane = %+v %v panes=%v", aref3, err, fh.panes)
	}
	// Conflicts: server never listens, server reported failed by the
	// supervisor, config lets Herdr resume agents itself.
	fh.running = false
	if _, err := p.EnsureServer(ctx, fh, ref); ops.CategoryOf(err) != ops.CategoryPrecondition || !strings.Contains(err.Error(), "not listening") {
		t.Fatalf("server down must be precondition_failed after the wait, got %v", err)
	}
	fh.supervisor = `{"services":[{"name":"sshd","state":"ready"},{"name":"herdr","state":"failed","exit_code":1,"error":"exited before ready"}]}`
	if _, err := p.EnsureServer(ctx, fh, ref); ops.CategoryOf(err) != ops.CategoryPrecondition || !strings.Contains(err.Error(), "failed inside the sandbox: exited before ready") {
		t.Fatalf("supervisor failure must be reported at once, got %v", err)
	}
	fh.supervisor = `{"services":[{"name":"herdr","state":"starting"}]}`
	fh.runningAfter = fh.statusCalls + 3
	if _, err := p.EnsureServer(ctx, fh, ref); err != nil {
		t.Fatalf("a server that is still starting must be awaited, got %v", err)
	}
	fh.supervisor = ""
	fh.runningAfter = 0
	fh.running = true
	fh.config = "[session]\nresume_agents_on_restore = true\n"
	if _, err := p.EnsureServer(ctx, fh, ref); ops.CategoryOf(err) != ops.CategoryConflict {
		t.Fatalf("resume enabled must be a conflict, got %v", err)
	}
	if _, err := p.Launch(ctx, fh, ref, backend.Command{Argv: []string{"relative"}}, "primary"); ops.CategoryOf(err) != ops.CategoryInvalidInput {
		t.Fatalf("relative command must be refused, got %v", err)
	}
	if _, err := p.Launch(ctx, fh, ref, cmd, "Bad Title"); ops.CategoryOf(err) != ops.CategoryInvalidInput {
		t.Fatalf("bad title must be refused, got %v", err)
	}
}

func TestLaunchReportsEarlyExitAndTimeout(t *testing.T) {
	ctx := context.Background()
	fh := newFakeHerdr()
	p := newTestProvider()
	// The pane run never produces a foreground process; an exit record appears instead.
	early := &earlyExit{fakeHerdr: fh}
	_, err := p.Launch(ctx, early, terminal.Ref{}, backend.Command{Argv: []string{"/usr/local/bin/codex"}}, "primary")
	if ops.CategoryOf(err) != ops.CategoryBackend || !strings.Contains(err.Error(), "status 7") {
		t.Fatalf("early exit must be reported with its status, got %v", err)
	}
	// The pane was the agent's own, the root pane of the new workspace: it
	// stays, with the output the error points at.
	if _, ok := fh.panes["w1:p1"]; !ok || len(fh.panes) != 1 {
		t.Fatalf("the agent's pane must stay after a failed launch: %+v", fh.panes)
	}
	// A pane split for the launch, because the existing workspace had no
	// pane of the agent, is closed again.
	fh2 := newFakeHerdr()
	fh2.workspaces = []string{DefaultLabel}
	fh2.panes["w1:p1"] = ""
	fh2.fg["w1:p1"] = []string{"/bin/sh"}
	if _, err := p.Launch(ctx, &earlyExit{fakeHerdr: fh2}, terminal.Ref{}, backend.Command{Argv: []string{"/usr/local/bin/codex"}}, "primary"); ops.CategoryOf(err) != ops.CategoryBackend {
		t.Fatalf("early exit in a split pane = %v", err)
	}
	if fh2.splits() != 1 || len(fh2.panes) != 1 {
		t.Fatalf("a pane split for a failed launch must be closed again: %+v", fh2.panes)
	}
	// Nothing ever appears: timeout.
	now := time.Now()
	p.Now = func() time.Time { now = now.Add(600 * time.Millisecond); return now }
	silent := &silentRun{fakeHerdr: newFakeHerdr()}
	if _, err := p.Launch(ctx, silent, terminal.Ref{}, backend.Command{Argv: []string{"/usr/local/bin/codex"}}, "primary"); ops.CategoryOf(err) != ops.CategoryTimeout {
		t.Fatalf("silent pane must time out, got %v", err)
	}
}

// earlyExit makes `pane run` record an immediate exit instead of a process.
type earlyExit struct{ *fakeHerdr }

func (e *earlyExit) Exec(ctx context.Context, cmd backend.Command) (backend.ExecResult, error) {
	if len(cmd.Argv) > 2 && cmd.Argv[0] == DefaultBinary && cmd.Argv[1] == "pane" && cmd.Argv[2] == "run" {
		e.exitFiles[ExitFile("primary")] = "7\n"
		return backend.ExecResult{}, nil
	}
	return e.fakeHerdr.Exec(ctx, cmd)
}

// silentRun accepts `pane run` but never shows a process.
type silentRun struct{ *fakeHerdr }

func (s *silentRun) Exec(ctx context.Context, cmd backend.Command) (backend.ExecResult, error) {
	if len(cmd.Argv) > 2 && cmd.Argv[0] == DefaultBinary && cmd.Argv[1] == "pane" && cmd.Argv[2] == "run" {
		return backend.ExecResult{}, nil
	}
	return s.fakeHerdr.Exec(ctx, cmd)
}

// catTimeout is the fake Herdr sandbox with a config read that runs into
// the exec limit, as a FIFO at the config path does.
type catTimeout struct{ *fakeHerdr }

func (c catTimeout) Exec(ctx context.Context, cmd backend.Command) (backend.ExecResult, error) {
	if cmd.Argv[0] == "/bin/cat" {
		return backend.ExecResult{}, ops.New(ops.CategoryTimeout, "command did not finish within 10s")
	}
	return c.fakeHerdr.Exec(ctx, cmd)
}

// TestEnsureServerKeepsATimeoutOfTheConfigRead: the start fails with what
// blocked it, still a timeout (T-0011).
func TestEnsureServerKeepsATimeoutOfTheConfigRead(t *testing.T) {
	p := newTestProvider()
	_, err := p.EnsureServer(context.Background(), catTimeout{newFakeHerdr()}, terminal.Ref{SandboxID: "s"})
	if ops.CategoryOf(err) != ops.CategoryTimeout || !strings.Contains(err.Error(), "cannot read the herdr config") ||
		!strings.Contains(err.Error(), "command did not finish within 10s") {
		t.Fatalf("error = %v (category %s)", err, ops.CategoryOf(err))
	}
}

// Review finding C10/B12: a live PID is the agent only while it sits in the
// agent's pane; after the agent exited the kernel may hand the number to
// another process, which a stop must never signal.
func TestInspectAgentTreatsARecycledPIDAsExited(t *testing.T) {
	ctx := context.Background()
	fh := newFakeHerdr()
	p := newTestProvider()
	ref, err := p.EnsureServer(ctx, fh, terminal.Ref{SandboxID: "s"})
	if err != nil {
		t.Fatal(err)
	}
	cmd := backend.Command{Argv: []string{"/usr/local/libexec/smith-fake-agent", "run"}, Cwd: "/workspace"}
	aref, err := p.Launch(ctx, fh, ref, cmd, "primary")
	if err != nil {
		t.Fatal(err)
	}
	// The agent left the pane (the shell is back in the foreground), but the
	// number still answers kill -0: another process has it now.
	fh.fg[aref.PaneID] = []string{"/bin/sh"}
	st, err := p.InspectAgent(ctx, fh, ref, aref)
	if err != nil || st.State != terminal.AgentExited {
		t.Fatalf("a PID outside the agent's pane must read as exited: %+v %v", st, err)
	}
}
