package sandbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/darkodemic/smith/internal/agent"
	fakeagent "github.com/darkodemic/smith/internal/agent/fake"
	"github.com/darkodemic/smith/internal/backend"
	"github.com/darkodemic/smith/internal/backend/fake"
	"github.com/darkodemic/smith/internal/config"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/sessioninit"
	"github.com/darkodemic/smith/internal/store"
)

// proc is a simulated agent process tracked by the simulated supervisor.
type proc struct {
	pid     int
	running bool
	exit    int
	argv    []string
}

// harness wires the service to the fake backend and simulates
// smith-session-init and smith-fake-agent through handlers that keep their
// state in the simulated home volume, so persistence across recreate is real.
type harness struct {
	t         *testing.T
	ctx       context.Context
	st        *store.Store
	be        *fake.Backend
	svc       *Service
	cfg       *config.Config
	stopHangs bool
	pids      int
	// afterAgentStart runs on every agent start with the fresh process
	// record, so a test can make the agent die right after it started.
	afterAgentStart func(rt *fake.Runtime, p *proc)
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	cfg := config.Default()
	cfg.Runtime.Account = "alice"
	cfg.Runtime.StateDir = filepath.Join(t.TempDir(), "state")
	cfg.SandboxDefaults.Profile = "container-headless"
	be := fake.New()
	be.AddImage(cfg.SandboxDefaults.Image, "sha256:img")
	h := &harness{t: t, ctx: context.Background(), st: st, be: be, cfg: cfg}
	be.Handle(SessionInitPath, h.sandboxInit)
	be.Handle(fakeagent.BinaryPath, h.fakeAgent)
	h.svc = h.newService(st, be)
	return h
}

func (h *harness) newService(st *store.Store, be *fake.Backend) *Service {
	svc, err := New(Options{Store: st, Backend: be, Adapters: map[string]agent.Adapter{"fake": fakeagent.New()}, Config: h.cfg,
		Holder: "test-daemon", AgentStopGrace: 60 * time.Millisecond, PollInterval: 5 * time.Millisecond, StopGrace: time.Second})
	if err != nil {
		h.t.Fatal(err)
	}
	return svc
}

func flagValue(argv []string, name string) string {
	for i := 0; i+1 < len(argv); i++ {
		if argv[i] == name {
			return argv[i+1]
		}
	}
	return ""
}

func hasFlag(argv []string, name string) bool {
	for _, a := range argv {
		if a == name {
			return true
		}
	}
	return false
}

func (h *harness) procOf(rt *fake.Runtime) *proc {
	if p, ok := rt.State.Get("agent:primary").(*proc); ok {
		return p
	}
	return nil
}

// sandboxInit simulates the in-container supervisor's agent subcommands.
func (h *harness) sandboxInit(ctx context.Context, rt *fake.Runtime, cmd backend.Command) (backend.ExecResult, error) {
	argv := cmd.Argv
	if len(argv) < 3 || argv[1] != "agent" {
		return backend.ExecResult{ExitCode: 2, Stderr: []byte("usage")}, nil
	}
	switch argv[2] {
	case "stage", "unstage":
		// Staging is the only supervisor path that runs as container root.
		if cmd.User != "root" {
			return backend.ExecResult{ExitCode: 1, Stderr: []byte("stage needs root")}, nil
		}
		id := ""
		for i := 3; i+1 < len(argv); i += 2 {
			if argv[i] == "--id" {
				id = argv[i+1]
			}
		}
		if argv[2] == "unstage" {
			rt.State.Delete("launch:" + id)
			return backend.ExecResult{}, nil
		}
		doc, err := io.ReadAll(cmd.Stdin)
		if err != nil {
			return backend.ExecResult{}, err
		}
		var req sessioninit.LaunchRequest
		if err := json.Unmarshal(doc, &req); err != nil || req.Validate() != nil {
			return backend.ExecResult{ExitCode: 1, Stderr: []byte("bad launch document")}, nil
		}
		rt.State.Set("launch:"+id, &req)
		return backend.ExecResult{}, nil
	case "start":
		if cmd.User == "root" {
			return backend.ExecResult{ExitCode: 1, Stderr: []byte("agent start must not run as root")}, nil
		}
		sep := -1
		for i, a := range argv {
			if a == "--" {
				sep = i
			}
		}
		if sep < 0 || sep+1 >= len(argv) {
			return backend.ExecResult{ExitCode: 2, Stderr: []byte("missing agent command")}, nil
		}
		agentArgv := argv[sep+1:]
		res, err := h.fakeAgent(ctx, rt, backend.Command{Argv: agentArgv, Env: cmd.Env, User: cmd.User})
		if err != nil {
			return backend.ExecResult{}, err
		}
		if res.ExitCode != 0 {
			return backend.ExecResult{ExitCode: 1, Stderr: append([]byte("agent failed to start: "), res.Stderr...)}, nil
		}
		h.pids++
		p := &proc{pid: 4000 + h.pids, running: true, argv: agentArgv}
		rt.State.Set("agent:primary", p)
		if h.afterAgentStart != nil {
			h.afterAgentStart(rt, p)
		}
		return backend.ExecResult{Stdout: []byte(fmt.Sprintf(`{"pid":%d}`, 4000+h.pids))}, nil
	case "status":
		p := h.procOf(rt)
		if p == nil {
			return backend.ExecResult{Stdout: []byte(`{"state":"exited","pid":0,"exit_code":0}`)}, nil
		}
		state := "exited"
		if p.running {
			state = "running"
		}
		return backend.ExecResult{Stdout: []byte(fmt.Sprintf(`{"state":%q,"pid":%d,"exit_code":%d}`, state, p.pid, p.exit))}, nil
	case "kill":
		if p := h.procOf(rt); p != nil {
			p.running = false
			p.exit = 137
		}
		return backend.ExecResult{}, nil
	}
	return backend.ExecResult{ExitCode: 2, Stderr: []byte("unknown agent subcommand")}, nil
}

// fakeAgent simulates cmd/smith-fake-agent over the simulated home volume.
func (h *harness) fakeAgent(ctx context.Context, rt *fake.Runtime, cmd backend.Command) (backend.ExecResult, error) {
	argv := cmd.Argv
	if len(argv) < 2 {
		return backend.ExecResult{ExitCode: 2}, nil
	}
	home := h.be.VolumeAt(rt, "/home/dev")
	if home == nil {
		return backend.ExecResult{ExitCode: 1, Stderr: []byte("home volume not mounted")}, nil
	}
	stateDir := flagValue(argv, "--state-dir")
	id := flagValue(argv, "--session-id")
	key := stateDir + "/" + id + "/meta.json"
	transcript := stateDir + "/" + id + "/transcript.jsonl"
	switch argv[1] {
	case "version":
		return backend.ExecResult{Stdout: []byte("smith-fake-agent 1.0.0-test\n")}, nil
	case "run":
		if !strings.HasPrefix(stateDir, "/home/dev/") {
			return backend.ExecResult{ExitCode: 2, Stderr: []byte("state dir outside home")}, nil
		}
		meta, exists := home.Files[key]
		if hasFlag(argv, "--resume") {
			if !exists {
				return backend.ExecResult{ExitCode: 8, Stderr: []byte("conversation state is missing")}, nil
			}
			if meta == "corrupt" {
				return backend.ExecResult{ExitCode: 8, Stderr: []byte("conversation meta is corrupt")}, nil
			}
			home.Files[transcript] += "resume\n"
			return backend.ExecResult{}, nil
		}
		if exists {
			return backend.ExecResult{ExitCode: 4, Stderr: []byte("conversation state already exists")}, nil
		}
		home.Files[key] = `{"sandbox_id":"` + id + `"}`
		home.Files[transcript] = "start\n"
		// The task hand-over (ADR-0015 Decision 3): the real fake agent
		// copies the file into its state; the simulation reads it from the
		// runtime's simulated file system, where the sh helper put it.
		if tf := flagValue(argv, "--task-file"); tf != "" {
			content, ok := rt.State.Get("fs:" + tf).(string)
			if !ok {
				return backend.ExecResult{ExitCode: 8, Stderr: []byte("task file missing: " + tf)}, nil
			}
			home.Files[stateDir+"/"+id+"/task"] = content
		}
		return backend.ExecResult{}, nil
	case "validate":
		meta, exists := home.Files[key]
		if !exists {
			return backend.ExecResult{ExitCode: 8, Stderr: []byte("conversation state is missing")}, nil
		}
		if meta == "corrupt" {
			return backend.ExecResult{ExitCode: 8, Stderr: []byte("conversation meta is corrupt")}, nil
		}
		return backend.ExecResult{Stdout: []byte("valid")}, nil
	case "stop":
		if h.stopHangs {
			return backend.ExecResult{}, nil
		}
		if p := h.procOf(rt); p != nil {
			p.running = false
			p.exit = 0
		}
		home.Files[transcript] += "stop\n"
		return backend.ExecResult{}, nil
	}
	return backend.ExecResult{ExitCode: 2, Stderr: []byte("unknown subcommand")}, nil
}

func (h *harness) oc() OpContext { return OpContext{Principal: "uid:1000"} }

func (h *harness) create(name string) *SandboxInfo {
	h.t.Helper()
	info, err := h.svc.Create(h.ctx, h.oc(), CreateRequest{Name: name, Adapter: "fake", Project: "demo"})
	if err != nil {
		h.t.Fatalf("Create(%s): %v", name, err)
	}
	return info
}

func (h *harness) start(name string, noAgent bool) *SandboxInfo {
	h.t.Helper()
	info, err := h.svc.Start(h.ctx, h.oc(), name, StartOptions{NoAgent: noAgent})
	if err != nil {
		h.t.Fatalf("Start(%s): %v", name, err)
	}
	return info
}

func (h *harness) stop(name string) *SandboxInfo {
	h.t.Helper()
	info, err := h.svc.Stop(h.ctx, h.oc(), name)
	if err != nil {
		h.t.Fatalf("Stop(%s): %v", name, err)
	}
	return info
}

func (h *harness) homeFiles(info *SandboxInfo) map[string]string {
	v := h.be.Volume(info.Sandbox.HomeVolume)
	if v == nil {
		return nil
	}
	return v.Files
}

func (h *harness) execCount(sub string) int {
	n := 0
	for _, c := range h.be.Calls() {
		if c.Method != "Exec" || len(c.Args) < 2 {
			continue
		}
		argv, _ := c.Args[1].([]string)
		if len(argv) > 1 && argv[0] == fakeagent.BinaryPath && argv[1] == sub {
			n++
		}
		if len(argv) > 3 && argv[0] == SessionInitPath && argv[2] == "start" {
			for i, a := range argv {
				if a == "--" && i+2 < len(argv) && argv[i+2] == sub {
					n++
				}
			}
		}
	}
	return n
}

// ---- tests ------------------------------------------------------------------

func TestCreateDoesNotStartAnything(t *testing.T) {
	h := newHarness(t)
	info := h.create("demo")
	if info.Sandbox.ObservedRuntimeState != string(RuntimeStopped) || info.Sandbox.DesiredRuntimeState != string(RuntimeStopped) {
		t.Fatalf("state after create = %s/%s", info.Sandbox.ObservedRuntimeState, info.Sandbox.DesiredRuntimeState)
	}
	if info.Sandbox.ImageDigest != "sha256:img" || info.Agent == nil || info.Agent.Adapter != "fake" || info.Agent.ObservedAgentState != string(AgentNone) {
		t.Fatalf("info = %+v agent=%+v", info.Sandbox, info.Agent)
	}
	want := []string{"smith-" + info.Sandbox.ID + "-workspace", "smith-" + info.Sandbox.ID + "-home"}
	if strings.Join(info.Volumes, ",") != strings.Join(want, ",") || strings.Join(h.be.VolumeNames(), ",") != strings.Join([]string{want[1], want[0]}, ",") {
		t.Fatalf("volumes = %v backend=%v", info.Volumes, h.be.VolumeNames())
	}
	if h.be.CallCount("Provision") != 0 || h.be.CallCount("Start") != 0 {
		t.Fatal("create must not provision or start a runtime")
	}
	if _, err := h.svc.Create(h.ctx, h.oc(), CreateRequest{Name: "demo", Adapter: "fake"}); ops.CategoryOf(err) != ops.CategoryConflict {
		t.Fatalf("duplicate name must conflict, got %v", err)
	}
	if _, err := h.svc.Create(h.ctx, h.oc(), CreateRequest{Name: "other", Adapter: "nope"}); ops.CategoryOf(err) != ops.CategoryInvalidInput {
		t.Fatalf("unknown adapter must be invalid_input, got %v", err)
	}
	if _, err := h.svc.Create(h.ctx, h.oc(), CreateRequest{Name: "Demo;rm -rf /", Adapter: "fake"}); ops.CategoryOf(err) != ops.CategoryInvalidInput {
		t.Fatalf("shell payload name must be invalid_input (A13), got %v", err)
	}
	if _, err := h.svc.Create(h.ctx, h.oc(), CreateRequest{Name: "noimage", Adapter: "fake", Image: "ghost:latest"}); ops.CategoryOf(err) != ops.CategoryNotFound {
		t.Fatalf("missing image must be not_found without an implicit pull, got %v", err)
	}
}

func TestStopDestroyRecreateResumeKeepsIdentity(t *testing.T) {
	h := newHarness(t)
	created := h.create("demo")
	started := h.start("demo", false)
	if started.Sandbox.ObservedRuntimeState != string(RuntimeRunning) || started.Agent.ObservedAgentState != string(AgentRunning) {
		t.Fatalf("after start: %s", started)
	}
	nativeID := started.Agent.NativeSessionID
	if nativeID != fakeagent.NativeID(created.Sandbox.ID) || started.Agent.Version != "1.0.0-test" {
		t.Fatalf("native id = %q version=%q", nativeID, started.Agent.Version)
	}
	firstRun := started.Run.ID
	firstRuntime := started.Run.RuntimeID
	if firstRuntime == "" || started.Runtime == nil || started.Runtime.State != backend.RuntimeRunning {
		t.Fatalf("run = %+v runtime=%+v", started.Run, started.Runtime)
	}
	metaKey := "/home/dev/.smith-fake-agent/" + nativeID + "/meta.json"
	if _, ok := h.homeFiles(started)[metaKey]; !ok {
		t.Fatalf("agent state not persisted in home volume: %v", h.homeFiles(started))
	}

	stopped := h.stop("demo")
	if stopped.Sandbox.ObservedRuntimeState != string(RuntimeStopped) || stopped.Agent.ObservedAgentState != string(AgentStopped) || stopped.Agent.NativeSessionID != nativeID {
		t.Fatalf("after stop: %s native=%q", stopped, stopped.Agent.NativeSessionID)
	}
	if stopped.Run.StoppedAt == nil || stopped.Run.UncleanStop || stopped.Run.ExitCode == nil || *stopped.Run.ExitCode != 0 {
		t.Fatalf("run after clean stop = %+v", stopped.Run)
	}

	res, err := h.svc.Destroy(h.ctx, h.oc(), "demo", DestroyOptions{})
	if err != nil || !res.RuntimeRemoved || res.SandboxDeleted || len(res.VolumesRemoved) != 0 {
		t.Fatalf("Destroy = %+v, %v", res, err)
	}
	if h.be.Runtime(firstRuntime) != nil {
		t.Fatal("runtime must be gone after destroy")
	}
	if len(h.be.VolumeNames()) != 2 {
		t.Fatalf("volumes must survive destroy without purge: %v", h.be.VolumeNames())
	}

	resumed, err := h.svc.Resume(h.ctx, h.oc(), "demo")
	if err != nil {
		t.Fatalf("Resume: %v", err)
	}
	if resumed.Sandbox.ID != created.Sandbox.ID || resumed.Agent.NativeSessionID != nativeID {
		t.Fatalf("identity changed across recreate: %s / %s", resumed.Sandbox.ID, resumed.Agent.NativeSessionID)
	}
	if resumed.Run.ID == firstRun || resumed.Run.RuntimeID == firstRuntime || resumed.Run.RuntimeID == "" {
		t.Fatalf("resume must create a new run and runtime: %+v", resumed.Run)
	}
	if strings.Join(resumed.Volumes, ",") != strings.Join(created.Volumes, ",") {
		t.Fatalf("volume names changed: %v vs %v", resumed.Volumes, created.Volumes)
	}
	if resumed.Sandbox.ObservedRuntimeState != string(RuntimeRunning) || resumed.Agent.ObservedAgentState != string(AgentRunning) {
		t.Fatalf("after resume: %s", resumed)
	}
	transcript := h.homeFiles(resumed)["/home/dev/.smith-fake-agent/"+nativeID+"/transcript.jsonl"]
	if transcript != "start\nstop\nresume\n" {
		t.Fatalf("transcript = %q; resume must continue the same conversation", transcript)
	}
	// One check at the stop records that the conversation had state
	// (finding #93), one at the resume validates it again.
	if h.execCount("validate") != 2 {
		t.Fatalf("stop and resume must each validate native state once, got %d", h.execCount("validate"))
	}
	if list, err := h.svc.List(h.ctx); err != nil || len(list) != 1 || list[0].Runtime != string(RuntimeRunning) || list[0].Agent != string(AgentRunning) {
		t.Fatalf("List = %+v, %v", list, err)
	}
}

func TestDoubleStartIsAConflict(t *testing.T) {
	h := newHarness(t)
	h.create("dup")
	h.start("dup", false)
	_, err := h.svc.Start(h.ctx, h.oc(), "dup", StartOptions{})
	if ops.CategoryOf(err) != ops.CategoryConflict {
		t.Fatalf("second start = %v, want conflict", err)
	}
	if h.be.CallCount("Provision") != 1 {
		t.Fatalf("second start must not provision, got %d", h.be.CallCount("Provision"))
	}
	if _, err := h.svc.Resume(h.ctx, h.oc(), "dup"); err != nil {
		t.Fatalf("resume of a running sandbox is a no-op attach: %v", err)
	}
	if _, err := h.svc.Destroy(h.ctx, h.oc(), "dup", DestroyOptions{}); ops.CategoryOf(err) != ops.CategoryConflict {
		t.Fatalf("destroy while running must conflict, got %v", err)
	}
}

func TestPurgeRequiresExplicitFlag(t *testing.T) {
	h := newHarness(t)
	info := h.create("purgeme")
	h.start("purgeme", false)
	h.stop("purgeme")
	plan, err := h.svc.PurgePlan(h.ctx, "purgeme")
	if err != nil || !plan.RuntimeRemoved || len(plan.VolumesRemoved) != 2 || !plan.SandboxDeleted {
		t.Fatalf("PurgePlan = %+v, %v", plan, err)
	}
	if _, err := h.svc.Destroy(h.ctx, h.oc(), "purgeme", DestroyOptions{}); err != nil {
		t.Fatal(err)
	}
	if len(h.be.VolumeNames()) != 2 {
		t.Fatalf("destroy without purge removed volumes: %v", h.be.VolumeNames())
	}
	if _, err := h.svc.Inspect(h.ctx, "purgeme"); err != nil {
		t.Fatalf("sandbox must still exist after destroy: %v", err)
	}
	if _, err := h.svc.Destroy(h.ctx, h.oc(), "purgeme", DestroyOptions{}); err != nil {
		t.Fatalf("destroy is repeatable: %v", err)
	}
	res, err := h.svc.Destroy(h.ctx, h.oc(), "purgeme", DestroyOptions{Purge: true})
	if err != nil || !res.SandboxDeleted || len(res.VolumesRemoved) != 2 || res.SandboxID != info.Sandbox.ID {
		t.Fatalf("purge = %+v, %v", res, err)
	}
	if len(h.be.VolumeNames()) != 0 {
		t.Fatalf("purge must remove volumes: %v", h.be.VolumeNames())
	}
	if _, err := h.svc.Inspect(h.ctx, "purgeme"); ops.CategoryOf(err) != ops.CategoryNotFound {
		t.Fatalf("purged sandbox must be not_found, got %v", err)
	}
	if list, _ := h.svc.List(h.ctx); len(list) != 0 {
		t.Fatalf("List after purge = %+v", list)
	}
	h.be.FailAlways("DestroyVolumes", ops.New(ops.CategoryBackend, "volume busy"))
	h.create("second")
	if _, err := h.svc.Destroy(h.ctx, h.oc(), "second", DestroyOptions{Purge: true}); ops.CategoryOf(err) != ops.CategoryBackend {
		t.Fatalf("purge failure must surface, got %v", err)
	}
	if _, err := h.svc.Inspect(h.ctx, "second"); err != nil {
		t.Fatalf("sandbox row must survive a failed purge: %v", err)
	}
}

func TestPolicyEscalationIsRefusedAtCreate(t *testing.T) {
	h := newHarness(t)
	cases := map[string]CreateRequest{
		"privileged": {Name: "p", Adapter: "fake", Privileged: true},
		"socket":     {Name: "s", Adapter: "fake", RuntimeSocket: true},
		"mounts":     {Name: "m", Adapter: "fake", HostMounts: []string{"/:/host"}},
		"memory":     {Name: "r", Adapter: "fake", MemoryMax: 1 << 50},
	}
	for name, req := range cases {
		if _, err := h.svc.Create(h.ctx, h.oc(), req); ops.CategoryOf(err) != ops.CategoryPolicy {
			t.Errorf("%s: want policy_denied, got %v", name, err)
		}
	}
	if _, err := h.svc.Create(h.ctx, h.oc(), CreateRequest{Name: "vm", Adapter: "fake", Profile: "vm-isolated"}); ops.CategoryOf(err) != ops.CategoryUnsupported {
		t.Errorf("vm-isolated: want unsupported, got %v", err)
	}
	if h.be.CallCount("EnsureVolumes") != 0 {
		t.Fatal("refused requests must not create resources")
	}
	if list, _ := h.svc.List(h.ctx); len(list) != 0 {
		t.Fatalf("refused sandboxes must not be registered: %+v", list)
	}
	h.be.Caps.Rootless = false
	if _, err := h.svc.Create(h.ctx, h.oc(), CreateRequest{Name: "rootful", Adapter: "fake"}); ops.CategoryOf(err) != ops.CategoryPrecondition {
		t.Errorf("rootful backend: want precondition_failed, got %v", err)
	}
}

func TestMissingNativeStateRefusesResume(t *testing.T) {
	h := newHarness(t)
	h.create("demo")
	started := h.start("demo", false)
	nativeID := started.Agent.NativeSessionID
	h.stop("demo")
	if _, err := h.svc.Destroy(h.ctx, h.oc(), "demo", DestroyOptions{}); err != nil {
		t.Fatal(err)
	}
	// Simulate a lost home volume state: the meta file disappears.
	files := h.homeFiles(started)
	delete(files, "/home/dev/.smith-fake-agent/"+nativeID+"/meta.json")
	runsBefore := h.execCount("run")
	_, err := h.svc.Resume(h.ctx, h.oc(), "demo")
	if ops.CategoryOf(err) != ops.CategoryPrecondition {
		t.Fatalf("resume over missing state = %v, want precondition_failed", err)
	}
	if !strings.Contains(err.Error(), "missing") {
		t.Fatalf("error must explain the missing state: %v", err)
	}
	if h.execCount("run") != runsBefore {
		t.Fatal("no agent process may be started when native state is missing")
	}
	info, err := h.svc.Inspect(h.ctx, "demo")
	if err != nil {
		t.Fatal(err)
	}
	if info.Sandbox.ObservedRuntimeState != string(RuntimeRunning) {
		t.Fatalf("runtime should stay up editor-ready, got %s", info.Sandbox.ObservedRuntimeState)
	}
	if info.Agent.ObservedAgentState != string(AgentFailed) || info.Agent.NativeSessionID != nativeID {
		t.Fatalf("agent binding after refused resume = %+v", info.Agent)
	}
	// Corrupt state is refused the same way.
	files["/home/dev/.smith-fake-agent/"+nativeID+"/meta.json"] = "corrupt"
	if _, err := h.svc.AgentResume(h.ctx, h.oc(), "demo", StartOptions{}); ops.CategoryOf(err) != ops.CategoryPrecondition {
		t.Fatalf("agent resume over corrupt state = %v", err)
	}
}

func TestStartNoAgentLeavesAgentUntouched(t *testing.T) {
	h := newHarness(t)
	h.create("demo")
	info := h.start("demo", true)
	if info.Sandbox.ObservedRuntimeState != string(RuntimeRunning) || info.Agent.ObservedAgentState != string(AgentNone) || info.Agent.NativeSessionID != "" {
		t.Fatalf("no-agent start = %s agent=%+v", info, info.Agent)
	}
	if h.execCount("run") != 0 || h.execCount("version") != 0 {
		t.Fatal("no-agent start must not touch the agent binary")
	}
	resumed, err := h.svc.AgentResume(h.ctx, h.oc(), "demo", StartOptions{})
	if err != nil || resumed.Agent.ObservedAgentState != string(AgentRunning) || resumed.Agent.NativeSessionID == "" {
		t.Fatalf("agent resume after no-agent start = %+v, %v", resumed.Agent, err)
	}
}

func TestAgentStopAndResumeKeepRuntimeAndIdentity(t *testing.T) {
	h := newHarness(t)
	h.create("demo")
	started := h.start("demo", false)
	nativeID := started.Agent.NativeSessionID
	info, err := h.svc.AgentStop(h.ctx, h.oc(), "demo")
	if err != nil {
		t.Fatalf("AgentStop: %v", err)
	}
	if info.Sandbox.ObservedRuntimeState != string(RuntimeRunning) || info.Agent.ObservedAgentState != string(AgentStopped) || info.Agent.NativeSessionID != nativeID {
		t.Fatalf("after agent stop: %s native=%q", info, info.Agent.NativeSessionID)
	}
	if h.be.CallCount("Stop") != 0 {
		t.Fatal("agent stop must not stop the runtime")
	}
	if _, err := h.svc.AgentStop(h.ctx, h.oc(), "demo"); err != nil {
		t.Fatalf("agent stop is repeatable: %v", err)
	}
	info, err = h.svc.AgentResume(h.ctx, h.oc(), "demo", StartOptions{})
	if err != nil || info.Agent.ObservedAgentState != string(AgentRunning) || info.Agent.NativeSessionID != nativeID {
		t.Fatalf("agent resume = %+v, %v", info.Agent, err)
	}
	if _, err := h.svc.AgentResume(h.ctx, h.oc(), "demo", StartOptions{}); ops.CategoryOf(err) != ops.CategoryConflict {
		t.Fatalf("agent resume while running must conflict, got %v", err)
	}
	transcript := h.homeFiles(started)["/home/dev/.smith-fake-agent/"+nativeID+"/transcript.jsonl"]
	if transcript != "start\nstop\nresume\n" {
		t.Fatalf("transcript = %q", transcript)
	}
	h.stop("demo")
	if _, err := h.svc.AgentResume(h.ctx, h.oc(), "demo", StartOptions{}); ops.CategoryOf(err) != ops.CategoryConflict {
		t.Fatalf("agent commands on a stopped runtime must conflict, got %v", err)
	}
}

func TestAgentThatIgnoresStopIsKilledAndMarkedUnclean(t *testing.T) {
	h := newHarness(t)
	h.stopHangs = true
	h.create("demo")
	h.start("demo", false)
	info, err := h.svc.AgentStop(h.ctx, h.oc(), "demo")
	if ops.CategoryOf(err) != ops.CategoryTimeout || info == nil || info.Agent.ObservedAgentState != string(AgentStopped) {
		t.Fatalf("AgentStop = %v, %v", info, err)
	}
	killed := false
	for _, c := range h.be.Calls() {
		if c.Method != "Exec" || len(c.Args) == 0 {
			continue
		}
		if argv, ok := c.Args[len(c.Args)-1].([]string); ok && len(argv) > 2 && argv[2] == "kill" {
			killed = true
		}
	}
	if !killed {
		t.Fatal("supervisor kill must be issued after the grace period")
	}
	if _, err := h.svc.AgentResume(h.ctx, h.oc(), "demo", StartOptions{}); err != nil {
		t.Fatal(err)
	}
	stopped := h.stop("demo")
	if !stopped.Run.UncleanStop {
		t.Fatalf("run must record an unclean stop: %+v", stopped.Run)
	}
}

func TestIdempotentReplayDoesNotTouchBackend(t *testing.T) {
	h := newHarness(t)
	oc := OpContext{Principal: "uid:1000", IdempotencyKey: "create-1"}
	first, err := h.svc.Create(h.ctx, oc, CreateRequest{Name: "demo", Adapter: "fake"})
	if err != nil {
		t.Fatal(err)
	}
	calls := len(h.be.Calls())
	second, err := h.svc.Create(h.ctx, oc, CreateRequest{Name: "demo", Adapter: "fake"})
	if err != nil {
		t.Fatalf("replay must succeed: %v", err)
	}
	if second.Sandbox.ID != first.Sandbox.ID || len(h.be.Calls()) != calls {
		t.Fatalf("replay changed state or touched backend: %s vs %s, calls %d->%d", first.Sandbox.ID, second.Sandbox.ID, calls, len(h.be.Calls()))
	}
	// Review finding C-I14: the same key with another create request is a
	// conflict, not the first sandbox's result under a new name.
	if _, err := h.svc.Create(h.ctx, oc, CreateRequest{Name: "other", Adapter: "fake"}); ops.CategoryOf(err) != ops.CategoryConflict {
		t.Fatalf("a reused key with a different request = %v", err)
	}
	failKey := OpContext{Principal: "uid:1000", IdempotencyKey: "start-fail"}
	h.be.FailNext("Provision", ops.New(ops.CategoryBackend, "daemon hiccup"))
	if _, err := h.svc.Start(h.ctx, failKey, "demo", StartOptions{}); ops.CategoryOf(err) != ops.CategoryBackend {
		t.Fatalf("injected failure = %v", err)
	}
	calls = len(h.be.Calls())
	_, err = h.svc.Start(h.ctx, failKey, "demo", StartOptions{})
	e, ok := ops.As(err)
	if !ok || e.Category != ops.CategoryBackend || e.OperationID == "" || len(h.be.Calls()) != calls {
		t.Fatalf("replayed failure = %v (calls %d->%d)", err, calls, len(h.be.Calls()))
	}
	info, _ := h.svc.Inspect(h.ctx, "demo")
	if info.Sandbox.ObservedRuntimeState != string(RuntimeFailed) {
		t.Fatalf("failed start must leave FAILED, got %s", info.Sandbox.ObservedRuntimeState)
	}
	if _, err := h.svc.Start(h.ctx, h.oc(), "demo", StartOptions{}); err != nil {
		t.Fatalf("start after FAILED must recover: %v", err)
	}
}

func TestLockedSandboxRejectsConcurrentOperation(t *testing.T) {
	h := newHarness(t)
	info := h.create("demo")
	if err := h.st.AcquireLock(h.ctx, info.Sandbox.ID, "other-daemon/op", time.Now(), time.Minute); err != nil {
		t.Fatal(err)
	}
	_, err := h.svc.Start(h.ctx, h.oc(), "demo", StartOptions{})
	if ops.CategoryOf(err) != ops.CategoryConflict {
		t.Fatalf("start under a foreign lock = %v, want conflict", err)
	}
	if h.be.CallCount("Provision") != 0 {
		t.Fatal("locked sandbox must not be provisioned")
	}
	if err := h.st.ReleaseLock(h.ctx, info.Sandbox.ID, "other-daemon/op"); err != nil {
		t.Fatal(err)
	}
	h.start("demo", true)
}

func TestReconcileAfterDaemonRestart(t *testing.T) {
	h := newHarness(t)
	created := h.create("demo")
	started := h.start("demo", false)
	h.create("idle")

	// Simulate a crash mid-operation: a running journal entry and a lock.
	now := time.Now()
	if err := h.st.CreateOperation(h.ctx, &store.Operation{ID: "crashed", Kind: "stop", SandboxID: created.Sandbox.ID, State: store.OpRunning, Request: json.RawMessage(`{}`), CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	if err := h.st.AcquireLock(h.ctx, created.Sandbox.ID, "old-daemon/crashed", now.Add(-time.Hour), time.Minute); err != nil {
		t.Fatal(err)
	}
	h.be.InjectRuntime("orphan-1", map[string]string{"smith.session": "unknown-sandbox", "smith.role": "sandbox"})

	restarted := h.newService(h.st, h.be)
	// Startup is what a fresh daemon runs: it alone may fail the journal
	// entries its predecessor left running. The RPC reconcile must not, so
	// a `smith reconcile` during a start does not mark that start failed.
	report, err := restarted.Startup(h.ctx)
	if err != nil {
		t.Fatalf("Startup: %v", err)
	}
	if report.OperationsFailed != 1 {
		t.Fatalf("report = %+v", report)
	}
	again, err := restarted.Reconcile(h.ctx)
	if err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	if again.OperationsFailed != 0 {
		t.Fatalf("the RPC reconcile must leave the journal alone: %+v", again)
	}
	if len(report.Orphans) != 1 || report.Orphans[0].ID != "orphan-1" {
		t.Fatalf("orphans = %+v", report.Orphans)
	}
	if h.be.Runtime("orphan-1") == nil {
		t.Fatal("reconcile must never delete runtimes")
	}
	byName := map[string]SandboxReconcile{}
	for _, s := range report.Sandboxes {
		byName[s.Name] = s
	}
	if byName["demo"].Observed != RuntimeRunning || byName["demo"].AgentObserved != AgentRunning || byName["idle"].Observed != RuntimeStopped {
		t.Fatalf("sandboxes = %+v", report.Sandboxes)
	}
	op, _ := h.st.GetOperation(h.ctx, "crashed")
	if op.State != store.OpFailed {
		t.Fatalf("crashed op = %+v", op)
	}
	// The runtime survived the daemon restart and is still usable.
	if _, err := restarted.AgentStop(h.ctx, h.oc(), "demo"); err != nil {
		t.Fatalf("operations after reconcile: %v", err)
	}

	// Host reboot: processes are gone, data is not.
	h.be.RemoveRuntimeExternally(started.Run.RuntimeID)
	report, err = restarted.Reconcile(h.ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range report.Sandboxes {
		if s.Name == "demo" && (s.Observed != RuntimeStopped || !s.RuntimeMissing) {
			t.Fatalf("demo after reboot = %+v", s)
		}
	}
	info, _ := restarted.Inspect(h.ctx, "demo")
	if info.Sandbox.ObservedRuntimeState != string(RuntimeStopped) || info.Run.StoppedAt == nil || !info.Run.UncleanStop || info.Agent.NativeSessionID != started.Agent.NativeSessionID {
		t.Fatalf("after reboot: %+v run=%+v", info.Sandbox, info.Run)
	}
	if len(h.be.VolumeNames()) != 4 {
		t.Fatalf("volumes must survive: %v", h.be.VolumeNames())
	}
	resumed, err := restarted.Resume(h.ctx, h.oc(), "demo")
	if err != nil || resumed.Agent.NativeSessionID != started.Agent.NativeSessionID || resumed.Agent.ObservedAgentState != string(AgentRunning) {
		t.Fatalf("explicit resume after reboot = %+v, %v", resumed, err)
	}
}

func TestStopUnpausesFirstAndBackendFailuresSurface(t *testing.T) {
	h := newHarness(t)
	h.create("demo")
	started := h.start("demo", false)
	ref := backend.RuntimeRef{ID: started.Run.RuntimeID, SandboxID: started.Sandbox.ID, RunID: started.Run.ID}
	if err := h.be.Pause(h.ctx, ref); err != nil {
		t.Fatal(err)
	}
	sess, _ := h.st.GetSandbox(h.ctx, started.Sandbox.ID)
	sess.ObservedRuntimeState = string(RuntimePaused)
	if err := h.st.UpdateSandbox(h.ctx, sess); err != nil {
		t.Fatal(err)
	}
	if _, err := h.svc.Start(h.ctx, h.oc(), "demo", StartOptions{}); ops.CategoryOf(err) != ops.CategoryConflict {
		t.Fatalf("start while paused = %v", err)
	}
	stopped := h.stop("demo")
	if stopped.Sandbox.ObservedRuntimeState != string(RuntimeStopped) || h.be.CallCount("Unpause") != 1 {
		t.Fatalf("stop of paused sandbox: %s unpause calls=%d", stopped, h.be.CallCount("Unpause"))
	}
	h.be.FailAlways("Start", errors.New("cgroup error"))
	_, err := h.svc.Start(h.ctx, h.oc(), "demo", StartOptions{})
	if ops.CategoryOf(err) != ops.CategoryBackend {
		t.Fatalf("backend start failure = %v", err)
	}
	info, _ := h.svc.Inspect(h.ctx, "demo")
	if info.Sandbox.ObservedRuntimeState != string(RuntimeFailed) || !info.Run.UncleanStop {
		t.Fatalf("after failed start: %+v run=%+v", info.Sandbox, info.Run)
	}
}

func TestIdempotencyKeyIsBoundToOneOperation(t *testing.T) {
	h := newHarness(t)
	oc := OpContext{Principal: "uid:1000", IdempotencyKey: "same-key"}
	if _, err := h.svc.Create(h.ctx, oc, CreateRequest{Name: "demo", Adapter: "fake"}); err != nil {
		t.Fatal(err)
	}
	// Replaying the very same request is fine and touches nothing.
	if _, err := h.svc.Create(h.ctx, oc, CreateRequest{Name: "demo", Adapter: "fake"}); err != nil {
		t.Fatalf("replay of the same operation must succeed: %v", err)
	}
	// The same key for a different operation must not return the create result.
	if _, err := h.svc.Stop(h.ctx, oc, "demo"); ops.CategoryOf(err) != ops.CategoryConflict {
		t.Fatalf("reused key across operations must conflict, got %v", err)
	}
	if h.be.CallCount("Provision") != 0 {
		t.Fatal("nothing may have been provisioned")
	}
}

func TestDestroyRefusesLiveRuntimeBehindStaleRegistry(t *testing.T) {
	h := newHarness(t)
	h.create("demo")
	started := h.start("demo", true)
	sess, _ := h.st.GetSandbox(h.ctx, started.Sandbox.ID)
	sess.ObservedRuntimeState = string(RuntimeStopped)
	if err := h.st.UpdateSandbox(h.ctx, sess); err != nil {
		t.Fatal(err)
	}
	_, err := h.svc.Destroy(h.ctx, h.oc(), "demo", DestroyOptions{})
	if ops.CategoryOf(err) != ops.CategoryConflict || !strings.Contains(err.Error(), "running") {
		t.Fatalf("destroy of a live runtime must conflict, got %v", err)
	}
	if h.be.Runtime(started.Run.RuntimeID) == nil {
		t.Fatal("the live runtime must not have been removed")
	}
}

func TestReconcileReportsOOMKilledRuntimeAsFailed(t *testing.T) {
	h := newHarness(t)
	h.create("demo")
	started := h.start("demo", true)
	rt := h.be.Runtime(started.Run.RuntimeID)
	rt.Status.State = backend.RuntimeExited
	rt.Status.ExitCode = 137
	rt.Status.OOMKilled = true
	report, err := h.svc.Reconcile(h.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if report.Sandboxes[0].Observed != RuntimeFailed {
		t.Fatalf("OOM-killed runtime must be FAILED, got %s", report.Sandboxes[0].Observed)
	}
	info, _ := h.svc.Inspect(h.ctx, "demo")
	if info.Run == nil || !info.Run.OOMKilled || info.Run.ExitCode == nil || *info.Run.ExitCode != 137 || !info.Run.UncleanStop {
		t.Fatalf("run diagnostics = %+v", info.Run)
	}
	// A plain exit stays a stop.
	h2 := newHarness(t)
	h2.create("plain")
	s2 := h2.start("plain", true)
	h2.be.Runtime(s2.Run.RuntimeID).Status.State = backend.RuntimeExited
	report, _ = h2.svc.Reconcile(h2.ctx)
	if report.Sandboxes[0].Observed != RuntimeStopped {
		t.Fatalf("plain exit must be STOPPED, got %s", report.Sandboxes[0].Observed)
	}
}

// TestRestrictedEgressSandboxCarriesTheProxyEnvironment covers the wiring
// ADR-0009 asks for from the service side: the container of a
// restricted-egress sandbox sees the proxy variables and nothing else new,
// a token exists for the proxy to read while the sandbox runs, and a stop
// withdraws it. A no-egress sandbox gets neither, so a process that ignores
// the variables has no way out either.
func TestRestrictedEgressSandboxCarriesTheProxyEnvironment(t *testing.T) {
	h := newHarness(t)
	tokenDir := filepath.Join(t.TempDir(), "egress-tokens")
	em := NewEgressManager(tokenDir, "10.0.2.2", 3128)
	svc, err := New(Options{Store: h.st, Backend: h.be, Adapters: map[string]agent.Adapter{"fake": fakeagent.New()},
		Config: h.cfg, Egress: em, Holder: "test-daemon",
		AgentStopGrace: 60 * time.Millisecond, PollInterval: 5 * time.Millisecond, StopGrace: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	h.svc = svc

	// The default policy is restricted-egress.
	if _, err := svc.Create(h.ctx, h.oc(), CreateRequest{Name: "restricted", Adapter: "fake", Project: "demo"}); err != nil {
		t.Fatal(err)
	}
	info, err := svc.Start(h.ctx, h.oc(), "restricted", StartOptions{NoAgent: true})
	if err != nil {
		t.Fatal(err)
	}
	id := info.Sandbox.ID

	spec := provisionedSpec(t, h, info)
	if spec.Network != backend.NetworkRestrictedEgress {
		t.Fatalf("network = %q", spec.Network)
	}
	proxy := spec.Env["HTTP_PROXY"]
	if !strings.HasPrefix(proxy, "http://sandbox:") || !strings.HasSuffix(proxy, "@10.0.2.2:3128") {
		t.Fatalf("HTTP_PROXY = %q", proxy)
	}
	if spec.Env["SMITH_SANDBOX_ID"] != id {
		t.Fatalf("the sandbox id must stay in the environment: %v", spec.Env)
	}
	// Nothing beyond the sandbox id and the six proxy variables.
	if len(spec.Env) != 7 {
		t.Fatalf("container environment = %v", spec.Env)
	}
	// The token the proxy will read belongs to this sandbox.
	data, err := os.ReadFile(filepath.Join(tokenDir, id))
	if err != nil {
		t.Fatalf("token file: %v", err)
	}
	if !strings.Contains(proxy, strings.TrimSpace(string(data))) {
		t.Fatal("the published token must be the one in the environment")
	}

	// Stopping the sandbox withdraws it.
	if _, err := svc.Stop(h.ctx, h.oc(), "restricted"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(tokenDir, id)); !os.IsNotExist(err) {
		t.Fatal("a stopped sandbox must not keep a usable token")
	}

	// A no-egress sandbox gets no variables and no token.
	if _, err := svc.Create(h.ctx, h.oc(), CreateRequest{Name: "sealed", Adapter: "fake", Project: "demo", Network: "no-egress"}); err != nil {
		t.Fatal(err)
	}
	sealed, err := svc.Start(h.ctx, h.oc(), "sealed", StartOptions{NoAgent: true})
	if err != nil {
		t.Fatal(err)
	}
	spec = provisionedSpec(t, h, sealed)
	if _, ok := spec.Env["HTTP_PROXY"]; ok {
		t.Fatalf("a no-egress sandbox must get no proxy: %v", spec.Env)
	}
	if len(spec.Env) != 1 {
		t.Fatalf("container environment = %v", spec.Env)
	}
	if _, err := os.Stat(filepath.Join(tokenDir, sealed.Sandbox.ID)); !os.IsNotExist(err) {
		t.Fatal("a no-egress sandbox must have no token")
	}
}

// TestReconcileSweepsEgressTokensOfSandboxesThatAreNotRunning is the
// self-healing half: a token left behind by a crash must not outlive the
// sandbox, because the proxy would still honour it.
func TestReconcileSweepsEgressTokensOfSandboxesThatAreNotRunning(t *testing.T) {
	h := newHarness(t)
	tokenDir := filepath.Join(t.TempDir(), "egress-tokens")
	em := NewEgressManager(tokenDir, "10.0.2.2", 3128)
	svc, err := New(Options{Store: h.st, Backend: h.be, Adapters: map[string]agent.Adapter{"fake": fakeagent.New()},
		Config: h.cfg, Egress: em, Holder: "test-daemon",
		AgentStopGrace: 60 * time.Millisecond, PollInterval: 5 * time.Millisecond, StopGrace: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Create(h.ctx, h.oc(), CreateRequest{Name: "live", Adapter: "fake", Project: "demo"}); err != nil {
		t.Fatal(err)
	}
	live, err := svc.Start(h.ctx, h.oc(), "live", StartOptions{NoAgent: true})
	if err != nil {
		t.Fatal(err)
	}
	// A token for a sandbox that is not running at all, as a crash would
	// have left it.
	stale := "33333333-3333-4333-8333-333333333333"
	if _, err := em.Prepare(stale, backend.NetworkRestrictedEgress, backend.EgressAllowlist, nil); err != nil {
		t.Fatal(err)
	}
	report, err := svc.Reconcile(h.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if report.EgressTokensSwept != 1 {
		t.Fatalf("swept = %d, want 1", report.EgressTokensSwept)
	}
	if _, err := os.Stat(filepath.Join(tokenDir, stale)); !os.IsNotExist(err) {
		t.Fatal("the stale token must be gone")
	}
	if _, err := os.Stat(filepath.Join(tokenDir, live.Sandbox.ID)); err != nil {
		t.Fatal("the running sandbox must keep its token")
	}
}

// provisionedSpec returns the spec the backend was provisioned with, which
// is what the container actually gets.
func provisionedSpec(t *testing.T, h *harness, info *SandboxInfo) backend.SandboxSpec {
	t.Helper()
	if info.Run == nil || info.Run.RuntimeID == "" {
		t.Fatalf("%s has no run with a runtime id", info.Sandbox.Name)
	}
	rt := h.be.Runtime(info.Run.RuntimeID)
	if rt == nil {
		t.Fatalf("no runtime recorded for %s (runtime id %q)", info.Sandbox.Name, info.Run.RuntimeID)
	}
	return rt.Spec
}

// TestAgentResumeCanStartAFreshConversation: a first launch that never wrote
// agent state leaves a recorded conversation that resume can only fail on
// (T2 finding #75). The escape hatch is explicit and must mint a new native
// ID rather than silently reuse the dead one.
func TestAgentResumeCanStartAFreshConversation(t *testing.T) {
	h := newHarness(t)
	h.create("demo")
	first := h.start("demo", false).Agent.NativeSessionID
	if first == "" {
		t.Fatal("fixture must record a conversation")
	}
	if _, err := h.svc.AgentStop(h.ctx, h.oc(), "demo"); err != nil {
		t.Fatal(err)
	}
	info, err := h.svc.AgentResume(h.ctx, h.oc(), "demo", StartOptions{NewConversation: true})
	if err != nil {
		t.Fatalf("resume with a fresh conversation: %v", err)
	}
	if info.Agent == nil || info.Agent.NativeSessionID == "" || info.Agent.NativeSessionID == first {
		t.Fatalf("a fresh conversation must replace %q, got %+v", first, info.Agent)
	}
	// Without the flag the same call resumes, so the escape hatch stays opt-in.
	if _, err := h.svc.AgentStop(h.ctx, h.oc(), "demo"); err != nil {
		t.Fatal(err)
	}
	again, err := h.svc.AgentResume(h.ctx, h.oc(), "demo", StartOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if again.Agent.NativeSessionID != info.Agent.NativeSessionID {
		t.Fatalf("plain resume must keep the conversation: %q -> %q", info.Agent.NativeSessionID, again.Agent.NativeSessionID)
	}
}

func TestStopRecordsAKilledRuntimeAsUnclean(t *testing.T) {
	h := newHarness(t)
	h.create("demo")
	started := h.start("demo", true)
	// The backend's stop returns success after it escalated to SIGKILL at
	// the end of the grace period, so the kill shows only in the exit code
	// of PID 1: 128 + 9.
	h.be.Runtime(started.Run.RuntimeID).Status.ExitCode = 137
	stopped := h.stop("demo")
	if stopped.Sandbox.ObservedRuntimeState != string(RuntimeStopped) || stopped.Run.StoppedAt == nil {
		t.Fatalf("after a killed stop: %s run=%+v", stopped, stopped.Run)
	}
	if stopped.Run.ExitCode == nil || *stopped.Run.ExitCode != 137 || stopped.Run.OOMKilled || !stopped.Run.UncleanStop {
		t.Fatalf("a killed runtime must record an unclean stop: %+v", stopped.Run)
	}
}

func TestStopRecordsAnOOMKilledRuntimeAsUnclean(t *testing.T) {
	h := newHarness(t)
	h.create("demo")
	started := h.start("demo", true)
	rt := h.be.Runtime(started.Run.RuntimeID)
	rt.Status.ExitCode = 137
	rt.Status.OOMKilled = true
	stopped := h.stop("demo")
	if stopped.Run.ExitCode == nil || *stopped.Run.ExitCode != 137 || !stopped.Run.OOMKilled || !stopped.Run.UncleanStop {
		t.Fatalf("an OOM-killed runtime must record an unclean stop: %+v", stopped.Run)
	}
}

func TestStopRecordsASupervisorKillAsUnclean(t *testing.T) {
	h := newHarness(t)
	h.create("demo")
	started := h.start("demo", true)
	// The supervisor exits with ExitServiceKilled after a shutdown in which
	// a service ignored its stop signal and had to be killed (T-0029).
	h.be.Runtime(started.Run.RuntimeID).Status.ExitCode = sessioninit.ExitServiceKilled
	stopped := h.stop("demo")
	if stopped.Sandbox.ObservedRuntimeState != string(RuntimeStopped) || stopped.Run.StoppedAt == nil {
		t.Fatalf("after a supervisor kill: %s run=%+v", stopped, stopped.Run)
	}
	if stopped.Run.ExitCode == nil || *stopped.Run.ExitCode != sessioninit.ExitServiceKilled || stopped.Run.OOMKilled || !stopped.Run.UncleanStop {
		t.Fatalf("a kill inside the runtime must record an unclean stop: %+v", stopped.Run)
	}
}
