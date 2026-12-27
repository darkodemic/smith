package sandbox

import (
	"context"
	"encoding/json"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/darkodemic/smith/internal/backend"
	"github.com/darkodemic/smith/internal/backend/fake"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/repos"
	"github.com/darkodemic/smith/internal/sessioninit"
	"github.com/darkodemic/smith/internal/store"
)

// workspaceSim simulates `smith-session-init workspace init` inside the fake
// backend: it records how it was invoked, clones by marking the runtime's
// simulated workspace and fails repositories whose URL says "bogus".
type workspaceSim struct {
	h *harness
	// calls records every invocation: the exec user and the decoded request.
	calls []workspaceCall
	// exitCode, when non-zero, makes the subcommand fail as a whole.
	exitCode int
}

type workspaceCall struct {
	user string
	req  sessioninit.WorkspaceInitRequest
}

func installWorkspaceSim(h *harness) *workspaceSim {
	sim := &workspaceSim{h: h}
	prev := h.sandboxInit
	h.be.Handle(SessionInitPath, func(ctx context.Context, rt *fake.Runtime, cmd backend.Command) (backend.ExecResult, error) {
		if len(cmd.Argv) >= 3 && cmd.Argv[1] == "workspace" && cmd.Argv[2] == "init" {
			return sim.init(rt, cmd)
		}
		return prev(ctx, rt, cmd)
	})
	// The task file goes through the sh helper and chmod, like every other
	// sandbox file the service writes.
	h.be.Handle("/bin/sh", func(_ context.Context, rt *fake.Runtime, cmd backend.Command) (backend.ExecResult, error) {
		if fakeModesCall(rt, cmd) {
			return backend.ExecResult{}, nil
		}
		if len(cmd.Argv) < 5 || cmd.Argv[1] != "-c" {
			return backend.ExecResult{ExitCode: 2, Stderr: []byte("unexpected sh call")}, nil
		}
		var data []byte
		if cmd.Stdin != nil {
			data, _ = io.ReadAll(cmd.Stdin)
		}
		rt.State.Set("fs:"+cmd.Argv[4], string(data))
		rt.State.Set("fsuser:"+cmd.Argv[4], cmd.User)
		return backend.ExecResult{}, nil
	})
	h.be.Handle("/bin/chmod", func(_ context.Context, rt *fake.Runtime, cmd backend.Command) (backend.ExecResult, error) {
		if len(cmd.Argv) == 3 {
			rt.State.Set("mode:"+cmd.Argv[2], cmd.Argv[1])
		}
		return backend.ExecResult{}, nil
	})
	return sim
}

func (s *workspaceSim) init(rt *fake.Runtime, cmd backend.Command) (backend.ExecResult, error) {
	var req sessioninit.WorkspaceInitRequest
	data, _ := io.ReadAll(cmd.Stdin)
	if err := json.Unmarshal(data, &req); err != nil {
		return backend.ExecResult{ExitCode: 2, Stderr: []byte("bad request")}, nil
	}
	s.calls = append(s.calls, workspaceCall{user: cmd.User, req: req})
	if s.exitCode != 0 {
		return backend.ExecResult{ExitCode: s.exitCode, Stderr: []byte("simulated failure")}, nil
	}
	ws := s.h.be.VolumeAt(rt, req.Workspace)
	sum := sessioninit.WorkspaceInitSummary{Workspace: req.Workspace}
	for _, r := range req.Repos {
		res := sessioninit.WorkspaceRepoResult{Name: r.Name}
		switch {
		case strings.Contains(r.URL, "bogus"):
			res.Status, res.Reason = sessioninit.RepoStatusFailed, "git clone exited 128: could not resolve host"
		case ws != nil && ws.Files[req.Workspace+"/"+r.Name+"/.git/HEAD"] != "":
			res.Status, res.Head = sessioninit.RepoStatusExists, "abc123"
		default:
			res.Status, res.Head = sessioninit.RepoStatusCloned, "abc123"
			if ws != nil {
				ws.Files[req.Workspace+"/"+r.Name+"/.git/HEAD"] = "ref: refs/heads/main"
			}
			if r.Name == "web" {
				res.Warnings = []string{"repository has a .gitmodules file; submodules were not fetched"}
			}
		}
		sum.Repos = append(sum.Repos, res)
	}
	out, _ := json.Marshal(sum)
	return backend.ExecResult{Stdout: out}, nil
}

func twoRepos() []repos.Spec {
	return []repos.Spec{{Name: "api", URL: "https://github.com/acme/api", Ref: "main"}, {Name: "web", URL: "https://github.com/acme/web"}}
}

func TestCreateRecordsRepositoriesAndStartClonesThemOnce(t *testing.T) {
	h := newHarness(t)
	sim := installWorkspaceSim(h)
	created, err := h.svc.Create(h.ctx, h.oc(), CreateRequest{Name: "demo", Adapter: "fake", Repos: twoRepos()})
	if err != nil {
		t.Fatal(err)
	}
	if len(created.Repos) != 2 || created.Repos[0].Status != store.RepoStatusPending || !created.Repos[0].Primary || created.Repos[1].Primary {
		t.Fatalf("repos after create = %+v", created.Repos)
	}
	var policy Policy
	if err := json.Unmarshal(created.Sandbox.Policy, &policy); err != nil || len(policy.Repos) != 2 || policy.Repos[0].Ref != "main" || policy.LegacyRepoURL != "" {
		t.Fatalf("policy repos = %+v %v", policy.Repos, err)
	}
	if len(sim.calls) != 0 || h.be.CallCount("Provision") != 0 {
		t.Fatal("create must not clone anything")
	}

	started := h.start("demo", true)
	if len(sim.calls) != 1 {
		t.Fatalf("workspace init must run exactly once per start, ran %d", len(sim.calls))
	}
	call := sim.calls[0]
	// Headless runtimes have no root with capabilities: the subcommand runs
	// as the sandbox user and gets the policy's workspace, home and repos.
	if call.user != "dev" || call.req.Workspace != "/workspace" || call.req.Home != "/home/dev" || call.req.UID != 1000 || len(call.req.Repos) != 2 || call.req.Repos[0].Ref != "main" || !call.req.Repos[0].Primary {
		t.Fatalf("workspace init request = %+v (user %s)", call.req, call.user)
	}
	if started.Repos[0].Status != store.RepoStatusCloned || started.Repos[0].Head != "abc123" || started.Repos[1].Status != store.RepoStatusCloned || len(started.Repos[1].Warnings) != 1 {
		t.Fatalf("repos after start = %+v", started.Repos)
	}

	// Stop and start again over the same volume: the second run reports
	// exists and the head is unchanged; nothing was cloned twice.
	h.stop("demo")
	again := h.start("demo", true)
	if len(sim.calls) != 2 || again.Repos[0].Status != store.RepoStatusExists || again.Repos[0].Head != "abc123" || again.Repos[1].Status != store.RepoStatusExists {
		t.Fatalf("repos after resume = %+v (calls %d)", again.Repos, len(sim.calls))
	}
	// The recorded repositories are part of inspect.
	inspected, err := h.svc.Inspect(h.ctx, "demo")
	if err != nil || len(inspected.Repos) != 2 || inspected.Repos[1].URL != "https://github.com/acme/web" {
		t.Fatalf("inspect repos = %+v %v", inspected.Repos, err)
	}
}

func TestFailedCloneNeverFailsTheStart(t *testing.T) {
	h := newHarness(t)
	sim := installWorkspaceSim(h)
	list := []repos.Spec{{Name: "api", URL: "https://github.com/acme/api"}, {Name: "broken", URL: "https://github.com/acme/bogus-repo"}}
	if _, err := h.svc.Create(h.ctx, h.oc(), CreateRequest{Name: "demo", Adapter: "fake", Repos: list}); err != nil {
		t.Fatal(err)
	}
	started := h.start("demo", false)
	if started.Agent == nil || started.Agent.ObservedAgentState != string(AgentRunning) {
		t.Fatalf("the agent must start although a clone failed: %+v", started.Agent)
	}
	if started.Repos[0].Status != store.RepoStatusCloned || started.Repos[1].Status != store.RepoStatusFailed || !strings.Contains(started.Repos[1].Reason, "could not resolve host") {
		t.Fatalf("repos = %+v", started.Repos)
	}
	// The subcommand itself failing is recorded on every repository and still
	// does not stop the sandbox.
	h.stop("demo")
	sim.exitCode = 2
	again := h.start("demo", true)
	for _, r := range again.Repos {
		if r.Status != store.RepoStatusFailed || !strings.Contains(r.Reason, "workspace init exited 2") {
			t.Fatalf("repo after failed subcommand = %+v", r)
		}
	}
	if again.Sandbox.ObservedRuntimeState != string(RuntimeRunning) {
		t.Fatalf("runtime = %s", again.Sandbox.ObservedRuntimeState)
	}
}

func TestInteractiveWorkspaceInitRunsAsRootWithTheProxyEnvironment(t *testing.T) {
	h := newInteractiveHarness(t)
	sim := installWorkspaceSim(h.harness)
	tokenDir := t.TempDir()
	em := NewEgressManager(tokenDir, "10.0.2.2", 3128)
	svc, err := New(Options{Store: h.st, Backend: h.be, Adapters: h.svc.adapters, Config: h.cfg, Access: h.am, Egress: em, Holder: "test-daemon",
		AgentStopGrace: 60 * time.Millisecond, PollInterval: 5 * time.Millisecond, StopGrace: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	h.svc = svc
	if _, err := svc.Create(h.ctx, h.oc(), CreateRequest{Name: "demo", Adapter: "fake", Repos: twoRepos()}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Start(h.ctx, h.oc(), "demo", StartOptions{NoAgent: true}); err != nil {
		t.Fatal(err)
	}
	if len(sim.calls) != 1 || sim.calls[0].user != "root" {
		t.Fatalf("interactive workspace init must run as container root: %+v", sim.calls)
	}
	proxy := sim.calls[0].req.Env["HTTPS_PROXY"]
	if !strings.HasPrefix(proxy, "http://sandbox:") || !strings.HasSuffix(proxy, "@10.0.2.2:3128") || sim.calls[0].req.Env["no_proxy"] == "" {
		t.Fatalf("the clone must get the sandbox's proxy environment: %v", sim.calls[0].req.Env)
	}
	for k := range sim.calls[0].req.Env {
		if strings.Contains(k, "TOKEN") || strings.Contains(k, "KEY") {
			t.Fatalf("only proxy variables travel to the clone, got %s", k)
		}
	}
}

func TestProjectRepositoriesApplyToItsSandboxes(t *testing.T) {
	h := newHarness(t)
	installWorkspaceSim(h)
	now := time.Now()
	p := &store.Project{ID: "p1", Name: "acme", PolicyRevision: 1, CreatedAt: now, UpdatedAt: now}
	if err := h.st.CreateProject(h.ctx, p); err != nil {
		t.Fatal(err)
	}
	if err := h.st.SetProjectRepos(h.ctx, "p1", []store.ProjectRepo{{Name: "api", URL: "https://github.com/acme/api"}, {Name: "web", URL: "https://github.com/acme/web", Ref: "main", Primary: true}}); err != nil {
		t.Fatal(err)
	}
	fromProject, err := h.svc.Create(h.ctx, h.oc(), CreateRequest{Name: "one", Adapter: "fake", Project: "acme"})
	if err != nil {
		t.Fatal(err)
	}
	if len(fromProject.Repos) != 2 || fromProject.Repos[1].Name != "web" || !fromProject.Repos[1].Primary || fromProject.Repos[1].Ref != "main" {
		t.Fatalf("project repos must apply: %+v", fromProject.Repos)
	}
	explicit, err := h.svc.Create(h.ctx, h.oc(), CreateRequest{Name: "two", Adapter: "fake", Project: "acme", Repos: []repos.Spec{{Name: "other", URL: "https://github.com/acme/other"}}})
	if err != nil {
		t.Fatal(err)
	}
	if len(explicit.Repos) != 1 || explicit.Repos[0].Name != "other" || !explicit.Repos[0].Primary {
		t.Fatalf("explicit repos must override the project: %+v", explicit.Repos)
	}
	// An unregistered project label brings no repositories, and a request
	// with an invalid list is refused before anything exists.
	plain, err := h.svc.Create(h.ctx, h.oc(), CreateRequest{Name: "three", Adapter: "fake", Project: "nobody"})
	if err != nil || len(plain.Repos) != 0 {
		t.Fatalf("label without project = %+v %v", plain.Repos, err)
	}
	if _, err := h.svc.Create(h.ctx, h.oc(), CreateRequest{Name: "four", Adapter: "fake", Repos: []repos.Spec{{Name: "x", URL: "git@github.com:acme/x.git"}}}); ops.CategoryOf(err) != ops.CategoryInvalidInput {
		t.Fatalf("ssh url = %v", err)
	}
	if _, err := h.svc.Create(h.ctx, h.oc(), CreateRequest{Name: "five", Adapter: "fake", Repos: []repos.Spec{{Name: "x", URL: "https://a/x"}, {Name: "x", URL: "https://b/x"}}}); ops.CategoryOf(err) != ops.CategoryInvalidInput {
		t.Fatalf("duplicate names = %v", err)
	}
}

func TestLegacyRepoURLPolicyBecomesARepositoryList(t *testing.T) {
	h := newHarness(t)
	sess := &store.Sandbox{ID: "s", Name: "legacy", Policy: json.RawMessage(`{"profile":"container-headless","network":"no-egress","image":"i","user":"dev","workspace":"/workspace","home":"/home/dev","limits":{},"repo_url":"https://github.com/acme/legacy.git"}`)}
	p, err := h.svc.loadPolicy(sess)
	if err != nil || len(p.Repos) != 1 || p.Repos[0].Name != "legacy" || p.Repos[0].URL != "https://github.com/acme/legacy.git" || !p.Repos[0].Primary || p.LegacyRepoURL != "" {
		t.Fatalf("legacy policy = %+v %v", p, err)
	}
	// A list of its own wins; a legacy value that is not https is dropped.
	sess.Policy = json.RawMessage(`{"repo_url":"https://github.com/acme/legacy","repos":[{"name":"new","url":"https://github.com/acme/new","primary":true}]}`)
	if p, err = h.svc.loadPolicy(sess); err != nil || len(p.Repos) != 1 || p.Repos[0].Name != "new" {
		t.Fatalf("list wins = %+v %v", p, err)
	}
	sess.Policy = json.RawMessage(`{"repo_url":"git@github.com:acme/legacy.git"}`)
	if p, err = h.svc.loadPolicy(sess); err != nil || len(p.Repos) != 0 || p.LegacyRepoURL != "" {
		t.Fatalf("unusable legacy = %+v %v", p, err)
	}
}

func TestTaskIsHandedOverAtTheFirstLaunchOfAConversation(t *testing.T) {
	h := newHarness(t)
	installWorkspaceSim(h)
	task := "hello task\nline two with \"quotes\" and 'apostrophes'\n"
	created, err := h.svc.Create(h.ctx, h.oc(), CreateRequest{Name: "demo", Adapter: "fake", Task: task})
	if err != nil {
		t.Fatal(err)
	}
	if created.Task == nil || created.Task.Bytes != len(task) || created.Task.HandedAt != nil || created.Task.Preview != `hello task line two with "quotes" and 'apostrophes'` || created.Task.Path != "/home/dev/.smith/task.md" {
		t.Fatalf("task after create = %+v", created.Task)
	}
	if created.Sandbox.Task != "" {
		t.Fatal("the task text must not ride in the sandbox JSON view")
	}
	// The journal carries a placeholder, never the text.
	ops1, _ := h.st.ListOperations(h.ctx, created.Sandbox.ID, 10)
	for _, op := range ops1 {
		if strings.Contains(string(op.Request), "hello task") {
			t.Fatalf("the journal must not carry the task text: %s", op.Request)
		}
	}

	started := h.start("demo", false)
	rt := h.be.Runtime(started.Run.RuntimeID)
	if got, _ := rt.State.Get("fs:/home/dev/.smith/task.md").(string); got != task {
		t.Fatalf("task file = %q", got)
	}
	if rt.State.Get("mode:/home/dev/.smith/task.md") != "0600" || rt.State.Get("fsuser:/home/dev/.smith/task.md") != "dev" {
		t.Fatalf("task file mode/user = %v %v", rt.State.Get("mode:/home/dev/.smith/task.md"), rt.State.Get("fsuser:/home/dev/.smith/task.md"))
	}
	if p := h.procOf(rt); p == nil || flagValue(p.argv, "--task-file") != "/home/dev/.smith/task.md" {
		t.Fatalf("agent argv must carry the task file: %+v", h.procOf(rt))
	}
	if got := h.homeFiles(started)["/home/dev/.smith-fake-agent/"+started.Agent.NativeSessionID+"/task"]; got != task {
		t.Fatalf("the fake agent must have received the task: %q", got)
	}
	if started.Task == nil || started.Task.HandedAt == nil {
		t.Fatalf("hand-over must be recorded: %+v", started.Task)
	}
	// A resume of the same conversation does not hand the task over again.
	if _, err := h.svc.AgentStop(h.ctx, h.oc(), "demo"); err != nil {
		t.Fatal(err)
	}
	resumed, err := h.svc.AgentResume(h.ctx, h.oc(), "demo", StartOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if p := h.procOf(rt); p == nil || flagValue(p.argv, "--task-file") != "" || !hasFlag(p.argv, "--resume") {
		t.Fatalf("resume must not repeat the task: %+v", p)
	}
	if resumed.Task.HandedAt == nil || !resumed.Task.HandedAt.Equal(*started.Task.HandedAt) {
		t.Fatalf("hand-over time must be unchanged by a resume: %+v", resumed.Task)
	}

	// A new task on start is recorded but waits for a fresh conversation.
	h.stop("demo")
	second, err := h.svc.Start(h.ctx, h.oc(), "demo", StartOptions{Task: "second task"})
	if err != nil {
		t.Fatal(err)
	}
	if second.Task == nil || second.Task.Preview != "second task" || second.Task.HandedAt != nil {
		t.Fatalf("task after start --task on a resumed conversation = %+v", second.Task)
	}
	if _, err := h.svc.AgentStop(h.ctx, h.oc(), "demo"); err != nil {
		t.Fatal(err)
	}
	fresh, err := h.svc.AgentResume(h.ctx, h.oc(), "demo", StartOptions{NewConversation: true})
	if err != nil {
		t.Fatal(err)
	}
	if fresh.Task.HandedAt == nil || h.homeFiles(fresh)["/home/dev/.smith-fake-agent/"+fresh.Agent.NativeSessionID+"/task"] != "second task" {
		t.Fatalf("a fresh conversation must receive the new task: %+v", fresh.Task)
	}
	// Limits are enforced on both entry points.
	if _, err := h.svc.Create(h.ctx, h.oc(), CreateRequest{Name: "big", Adapter: "fake", Task: strings.Repeat("x", MaxTaskBytes+1)}); ops.CategoryOf(err) != ops.CategoryInvalidInput {
		t.Fatalf("oversized task on create = %v", err)
	}
	if _, err := h.svc.Start(h.ctx, h.oc(), "demo", StartOptions{Task: "bad\x00byte"}); ops.CategoryOf(err) != ops.CategoryInvalidInput {
		t.Fatalf("NUL in task = %v", err)
	}
}

func TestTaskPreviewIsOneBoundedLine(t *testing.T) {
	if got := TaskPreview("  a\n\tb   c  "); got != "a b c" {
		t.Fatalf("preview = %q", got)
	}
	long := strings.Repeat("y", 100)
	if got := TaskPreview(long); len([]rune(got)) != TaskPreviewRunes+3 || !strings.HasSuffix(got, "...") {
		t.Fatalf("long preview = %q", got)
	}
	if got := journalTask("hello"); !strings.HasPrefix(got, "<task 5 bytes sha256:") || strings.Contains(got, "hello") {
		t.Fatalf("journalTask = %q", got)
	}
	if journalTask("") != "" {
		t.Fatal("empty task journals as empty")
	}
}
