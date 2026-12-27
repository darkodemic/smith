package sandbox

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/darkodemic/smith/internal/agent"
	"github.com/darkodemic/smith/internal/agent/claude"
	"github.com/darkodemic/smith/internal/agent/codex"
	fakeagent "github.com/darkodemic/smith/internal/agent/fake"
	"github.com/darkodemic/smith/internal/agentsetup"
	"github.com/darkodemic/smith/internal/backend"
	"github.com/darkodemic/smith/internal/backend/fake"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/store"
)

// setupHarness is the service harness with agent setups wired in and a
// /bin/sh that understands the setup home script: it records the entries
// and answers "conflict" for an entry the runtime state marks as the
// sandbox's own.
func setupHarness(t *testing.T) (*harness, *agentsetup.Service) {
	t.Helper()
	h := newHarness(t)
	// The fake backend accepts mounts under an smith state dir only.
	h.cfg.Runtime.StateDir = filepath.Join(t.TempDir(), "smith")
	setups := agentsetup.NewService(h.st, filepath.Join(h.cfg.Runtime.StateDir, "setups"))
	svc, err := New(Options{Store: h.st, Backend: h.be, Adapters: map[string]agent.Adapter{"fake": fakeagent.New()}, Config: h.cfg, Setups: setups,
		Holder: "test-daemon", AgentStopGrace: 60 * time.Millisecond, PollInterval: 5 * time.Millisecond, StopGrace: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	h.svc = svc
	h.be.Handle("/bin/sh", func(_ context.Context, rt *fake.Runtime, cmd backend.Command) (backend.ExecResult, error) {
		if len(cmd.Argv) < 6 || cmd.Argv[3] != "smith-setup-home" {
			return backend.ExecResult{}, nil
		}
		entries := cmd.Argv[6:]
		rt.State.Set("setup-home", strings.Join(entries, ","))
		rt.State.Set("setup-home-user", cmd.User)
		var out strings.Builder
		for _, e := range entries {
			if rt.State.Get("own:"+e) != nil {
				out.WriteString("conflict " + e + "\n")
			}
		}
		return backend.ExecResult{Stdout: []byte(out.String())}, nil
	})
	return h, setups
}

// publishSetupRev publishes a setup whose only include entry is home.
func publishSetupRev(t *testing.T, s *agentsetup.Service, name, home, content string) string {
	t.Helper()
	sum := agentsetup.HashBytes([]byte(content))
	rev := agentsetup.Revision{Contract: agentsetup.Contract, Setup: name, Home: []string{home},
		Files: []agentsetup.FileEntry{{Path: "home/" + home + "/file.md", SHA256: sum, Size: int64(len(content)), Mode: 0o644}}}
	if _, err := s.PutBlobs([]agentsetup.BlobPiece{{SHA256: sum, Size: int64(len(content)), Data: []byte(content)}}); err != nil {
		t.Fatal(err)
	}
	res, err := s.Commit(context.Background(), agentsetup.PublishRequest{Owner: "uid=1000", Origin: "laptop", Mode: agentsetup.ModeSync, Revision: rev})
	if err != nil {
		t.Fatal(err)
	}
	return res.RevisionID
}

func runtimeOf(t *testing.T, h *harness, info *SandboxInfo) *fake.Runtime {
	t.Helper()
	runs, err := h.st.ListRuns(h.ctx, info.Sandbox.ID)
	if err != nil || len(runs) == 0 {
		t.Fatalf("runs: %v", err)
	}
	rt := h.be.Runtime(runs[len(runs)-1].RuntimeID)
	if rt == nil {
		t.Fatal("no runtime")
	}
	return rt
}

func TestCreateBindsTheNamedSetupAndStartMountsIt(t *testing.T) {
	h, setups := setupHarness(t)
	rev := publishSetupRev(t, setups, "personal", ".agents", "rules")
	info, err := h.svc.Create(h.ctx, h.oc(), CreateRequest{Name: "demo", Adapter: "fake", Setup: "personal"})
	if err != nil {
		t.Fatal(err)
	}
	if info.Setup == nil || info.Setup.Setup != "personal" || info.Setup.Source != SetupFromFlag || info.Setup.Applied != "" {
		t.Fatalf("after create: %+v", info.Setup)
	}
	started, err := h.svc.Start(h.ctx, h.oc(), "demo", StartOptions{})
	if err != nil {
		t.Fatal(err)
	}
	rt := runtimeOf(t, h, started)
	var mount *backend.MountSpec
	for i, m := range rt.Spec.Mounts {
		if m.ContainerPath == agentsetup.MountPath {
			mount = &rt.Spec.Mounts[i]
		}
	}
	if mount == nil || mount.HostPath != setups.LiveDir("personal") {
		t.Fatalf("mounts = %+v", rt.Spec.Mounts)
	}
	if rt.State.Get("setup-home") != ".agents" || rt.State.Get("setup-home-user") != "dev" {
		t.Fatalf("home script: %v as %v", rt.State.Get("setup-home"), rt.State.Get("setup-home-user"))
	}
	if started.Setup == nil || started.Setup.Applied != rev || len(started.Setup.HomeConflicts) != 0 {
		t.Fatalf("after start: %+v", started.Setup)
	}
}

func TestSetupResolutionFollowsTheDocumentedOrder(t *testing.T) {
	h, setups := setupHarness(t)
	publishSetupRev(t, setups, "personal", ".agents", "p")
	publishSetupRev(t, setups, "work", ".work", "w")
	publishSetupRev(t, setups, "repo-one", ".repo", "r")
	if _, err := setups.SetDefault(h.ctx, "personal"); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	p := &store.Project{ID: "proj-1", Name: "proj", PolicyRevision: 1, CreatedAt: now, UpdatedAt: now,
		ApprovedConfig: "schema_version: 1\nsetup: repo-one\n", Defaults: store.ProjectDefaults{Setup: "work"}}
	if err := h.st.CreateProject(h.ctx, p); err != nil {
		t.Fatal(err)
	}
	bare := &store.Project{ID: "proj-2", Name: "bare", PolicyRevision: 1, CreatedAt: now, UpdatedAt: now, ApprovedConfig: "schema_version: 1\nsetup: repo-one\n"}
	if err := h.st.CreateProject(h.ctx, bare); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		req    CreateRequest
		setup  string
		source string
	}{
		{CreateRequest{Name: "a", Adapter: "fake", Project: "proj", Setup: "personal"}, "personal", SetupFromFlag},
		{CreateRequest{Name: "b", Adapter: "fake", Project: "proj"}, "work", SetupFromProject},
		{CreateRequest{Name: "c", Adapter: "fake", Project: "bare"}, "repo-one", SetupFromRepo},
		{CreateRequest{Name: "d", Adapter: "fake"}, "personal", SetupFromDefault},
		{CreateRequest{Name: "e", Adapter: "fake", Project: "proj", NoSetup: true}, "", ""},
	}
	for _, c := range cases {
		info, err := h.svc.Create(h.ctx, h.oc(), c.req)
		if err != nil {
			t.Fatalf("%s: %v", c.req.Name, err)
		}
		got, src := "", ""
		if info.Setup != nil {
			got, src = info.Setup.Setup, info.Setup.Source
		}
		if got != c.setup || src != c.source {
			t.Errorf("%s: setup %q from %q, want %q from %q", c.req.Name, got, src, c.setup, c.source)
		}
	}
	// A named setup that does not resolve stops the create before anything
	// is recorded; a pinned revision resolves by prefix.
	if _, err := h.svc.Create(h.ctx, h.oc(), CreateRequest{Name: "ghost", Adapter: "fake", Setup: "nope"}); ops.CategoryOf(err) != ops.CategoryNotFound {
		t.Fatalf("unknown setup: %v", err)
	}
	if _, err := h.st.GetSandboxByName(h.ctx, "ghost"); ops.CategoryOf(err) != ops.CategoryNotFound {
		t.Fatalf("a failed create left a sandbox behind: %v", err)
	}
	if _, err := h.svc.Create(h.ctx, h.oc(), CreateRequest{Name: "both", Adapter: "fake", Setup: "personal", NoSetup: true}); ops.CategoryOf(err) != ops.CategoryInvalidInput {
		t.Fatalf("setup and no-setup: %v", err)
	}
	// A default that no longer resolves leaves a sandbox without a setup.
	if _, err := setups.Remove(h.ctx, "uid=1000", "personal", true); err != nil {
		t.Fatal(err)
	}
	if info, err := h.svc.Create(h.ctx, h.oc(), CreateRequest{Name: "f", Adapter: "fake"}); err != nil || info.Setup != nil {
		t.Fatalf("after the default went away: %+v %v", info, err)
	}
}

func TestBindPinsAndConflictsAreReported(t *testing.T) {
	h, setups := setupHarness(t)
	first := publishSetupRev(t, setups, "personal", ".agents", "v1")
	publishSetupRev(t, setups, "personal", ".agents", "v2")
	if _, err := h.svc.Create(h.ctx, h.oc(), CreateRequest{Name: "demo", Adapter: "fake", NoSetup: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.svc.BindSetup(h.ctx, "demo", "personal@"+first[:5]); ops.CategoryOf(err) != ops.CategoryInvalidInput {
		t.Fatalf("short prefix: %v", err)
	}
	info, err := h.svc.BindSetup(h.ctx, "demo", "personal@"+first[:9])
	if err != nil || info.Pinned != first || info.Source != SetupFromBind {
		t.Fatalf("bind: %+v %v", info, err)
	}
	// A removal of the setup refuses while the sandbox uses it.
	if _, err := setups.Remove(h.ctx, "uid=1000", "personal", false); ops.CategoryOf(err) != ops.CategoryConflict || !strings.Contains(err.Error(), "demo") {
		t.Fatalf("remove while bound: %v", err)
	}
	// The pinned revision is mounted from its own tree, and the sandbox's
	// own ~/.agents is reported, not replaced.
	h.be.Handle(SessionInitPath, h.sandboxInit)
	started, err := h.svc.Start(h.ctx, h.oc(), "demo", StartOptions{NoAgent: true})
	if err != nil {
		t.Fatal(err)
	}
	rt := runtimeOf(t, h, started)
	found := false
	for _, m := range rt.Spec.Mounts {
		if m.ContainerPath == agentsetup.MountPath && m.HostPath == setups.RevisionDir("personal", first) {
			found = true
		}
	}
	if !found {
		t.Fatalf("pinned mount missing: %+v", rt.Spec.Mounts)
	}
	rt.State.Set("own:.agents", true)
	if _, err := h.svc.Stop(h.ctx, h.oc(), "demo"); err != nil {
		t.Fatal(err)
	}
	h.be.Handle("/bin/sh", func(_ context.Context, _ *fake.Runtime, cmd backend.Command) (backend.ExecResult, error) {
		return backend.ExecResult{Stdout: []byte("conflict .agents\n")}, nil
	})
	again, err := h.svc.Start(h.ctx, h.oc(), "demo", StartOptions{NoAgent: true})
	if err != nil {
		t.Fatal(err)
	}
	if again.Setup == nil || strings.Join(again.Setup.HomeConflicts, ",") != ".agents" {
		t.Fatalf("conflicts: %+v", again.Setup)
	}
	if _, err := h.svc.BindSetup(h.ctx, "demo", ""); err != nil {
		t.Fatal(err)
	}
	if info, _ := h.svc.Inspect(h.ctx, "demo"); info.Setup != nil {
		t.Fatalf("unbound sandbox still shows a setup: %+v", info.Setup)
	}
}

// memExec is a backend.Executor over an in-memory file system that answers
// the read and write helpers of the sandbox service.
type memExec struct{ files map[string]string }

func (m *memExec) Exec(_ context.Context, cmd backend.Command) (backend.ExecResult, error) {
	if len(cmd.Argv) < 5 || cmd.Argv[0] != "/bin/sh" {
		return backend.ExecResult{ExitCode: 2}, nil
	}
	target := cmd.Argv[4]
	switch {
	case strings.Contains(cmd.Argv[2], "exit 3; cat"):
		v, ok := m.files[target]
		if !ok {
			return backend.ExecResult{ExitCode: 3}, nil
		}
		return backend.ExecResult{Stdout: []byte(v)}, nil
	case strings.Contains(cmd.Argv[2], "smith-tmp"):
		data, _ := io.ReadAll(cmd.Stdin)
		m.files[target] = string(data)
		return backend.ExecResult{}, nil
	}
	return backend.ExecResult{ExitCode: 2}, nil
}

func (m *memExec) Stream(context.Context, backend.Command) (backend.Stream, error) {
	return nil, ops.New(ops.CategoryUnsupported, "no streams")
}

func TestSetupConfigKeepsTheSandboxsOwnInstructionsAndSettings(t *testing.T) {
	ctx := context.Background()
	fs := &memExec{files: map[string]string{
		"/home/dev/.smith/claude/CLAUDE.md":     "# my own notes\n",
		"/home/dev/.smith/claude/settings.json": `{"theme":"dark","model":"local-choice"}`,
	}}
	rev := &agentsetup.Revision{Setup: "personal", Claude: &agentsetup.ClaudePart{Instructions: true,
		Settings: map[string]json.RawMessage{"model": json.RawMessage(`"claude-opus-5-5"`), "hooks": json.RawMessage(`{"SessionStart":[]}`)}}}
	if err := applySetupConfigFor(ctx, fs, rev); err != nil {
		t.Fatal(err)
	}
	md := fs.files["/home/dev/.smith/claude/CLAUDE.md"]
	if !strings.HasPrefix(md, setupBlockBegin+"\n@/opt/smith/setup/claude/CLAUDE.md\n"+setupBlockEnd+"\n") || !strings.HasSuffix(md, "# my own notes\n") {
		t.Fatalf("CLAUDE.md = %q", md)
	}
	var doc map[string]any
	if err := json.Unmarshal([]byte(fs.files["/home/dev/.smith/claude/settings.json"]), &doc); err != nil {
		t.Fatal(err)
	}
	if doc["theme"] != "dark" || doc["model"] != "claude-opus-5-5" || doc["hooks"] == nil {
		t.Fatalf("settings = %v", doc)
	}
	// Applying the same revision again changes nothing; the agent's own
	// addition below the block stays.
	fs.files["/home/dev/.smith/claude/CLAUDE.md"] += "- remember this\n"
	if err := applySetupConfigFor(ctx, fs, rev); err != nil {
		t.Fatal(err)
	}
	if md := fs.files["/home/dev/.smith/claude/CLAUDE.md"]; strings.Count(md, setupBlockBegin) != 1 || !strings.Contains(md, "- remember this") {
		t.Fatalf("second apply: %q", md)
	}
	// A revision without instructions and without hooks takes the block and
	// the key away and leaves the rest.
	next := &agentsetup.Revision{Setup: "personal", Claude: &agentsetup.ClaudePart{Settings: map[string]json.RawMessage{"model": json.RawMessage(`"claude-opus-5-5"`)}}}
	if err := applySetupConfigFor(ctx, fs, next); err != nil {
		t.Fatal(err)
	}
	if md := fs.files["/home/dev/.smith/claude/CLAUDE.md"]; md != "# my own notes\n- remember this\n" {
		t.Fatalf("after the instructions went away: %q", md)
	}
	doc = nil
	_ = json.Unmarshal([]byte(fs.files["/home/dev/.smith/claude/settings.json"]), &doc)
	if doc["hooks"] != nil || doc["theme"] != "dark" {
		t.Fatalf("settings after hooks went away = %v", doc)
	}
	// A settings file that is not JSON is never reset.
	fs.files["/home/dev/.smith/claude/settings.json"] = "{broken"
	if err := applySetupConfigFor(ctx, fs, rev); ops.CategoryOf(err) != ops.CategoryPrecondition {
		t.Fatalf("broken settings: %v", err)
	}
	if fs.files["/home/dev/.smith/claude/settings.json"] != "{broken" {
		t.Fatal("a broken settings file was overwritten")
	}
}

func TestPublishRefreshesRunningSandboxesThatFollowTheSetup(t *testing.T) {
	h, setups := setupHarness(t)
	publishSetupRev(t, setups, "personal", ".agents", "v1")
	first := publishSetupRev(t, setups, "personal", ".old", "old")
	if _, err := h.svc.Create(h.ctx, h.oc(), CreateRequest{Name: "follows", Adapter: "fake", Setup: "personal"}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.svc.Create(h.ctx, h.oc(), CreateRequest{Name: "pinned", Adapter: "fake", Setup: "personal@" + first[:9]}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.svc.Create(h.ctx, h.oc(), CreateRequest{Name: "stopped", Adapter: "fake", Setup: "personal"}); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"follows", "pinned"} {
		if _, err := h.svc.Start(h.ctx, h.oc(), n, StartOptions{NoAgent: true}); err != nil {
			t.Fatal(err)
		}
	}
	// The next revision maps .agents again; only the running sandbox that
	// follows the setup is refreshed.
	sum := agentsetup.HashBytes([]byte("v3"))
	rev := agentsetup.Revision{Contract: agentsetup.Contract, Setup: "personal", Home: []string{".agents"},
		Files: []agentsetup.FileEntry{{Path: "home/.agents/file.md", SHA256: sum, Size: 2, Mode: 0o644}}}
	if _, err := setups.PutBlobs([]agentsetup.BlobPiece{{SHA256: sum, Size: 2, Data: []byte("v3")}}); err != nil {
		t.Fatal(err)
	}
	res, err := setups.Commit(h.ctx, agentsetup.PublishRequest{Owner: "uid=1000", Origin: "laptop", Mode: agentsetup.ModeSync, Revision: rev})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(res.Refreshed, ",") != "follows" {
		t.Fatalf("refreshed = %v", res.Refreshed)
	}
	info, _ := h.svc.Inspect(h.ctx, "follows")
	if rt := runtimeOf(t, h, info); rt.State.Get("setup-home") != ".agents" || info.Setup.Applied != res.RevisionID {
		t.Fatalf("follows after refresh: %v %+v", rt.State.Get("setup-home"), info.Setup)
	}
	pinned, _ := h.svc.Inspect(h.ctx, "pinned")
	if rt := runtimeOf(t, h, pinned); rt.State.Get("setup-home") != ".old" {
		t.Fatalf("pinned sandbox was refreshed: %v", rt.State.Get("setup-home"))
	}
}

// applySetupConfigFor applies a revision the way a Claude launch does.
func applySetupConfigFor(ctx context.Context, fs *memExec, rev *agentsetup.Revision) error {
	_, err := applySetupConfig(ctx, fs, "dev", "/home/dev", claude.New(), agent.Spec{Home: "/home/dev"}, rev)
	return err
}

func TestCodexInstructionsAreLinkedAndAnOwnFileStays(t *testing.T) {
	ctx := context.Background()
	links := map[string]string{}
	own := map[string]bool{}
	exec := execFunc(func(cmd backend.Command) backend.ExecResult {
		if len(cmd.Argv) < 7 || cmd.Argv[3] != "smith-setup-link" {
			return backend.ExecResult{ExitCode: 2}
		}
		target, dest, want := cmd.Argv[4], cmd.Argv[5], cmd.Argv[6]
		switch {
		case want == "1" && own[target]:
			return backend.ExecResult{Stdout: []byte("own\n")}
		case want == "1":
			links[target] = dest
		case links[target] == dest:
			delete(links, target)
		}
		return backend.ExecResult{}
	})
	rev := &agentsetup.Revision{Setup: "personal", Codex: &agentsetup.CodexPart{Instructions: true}}
	conflict, err := applySetupConfig(ctx, exec, "dev", "/home/dev", codex.New(), agent.Spec{Home: "/home/dev"}, rev)
	if err != nil || conflict != "" || links["/home/dev/.codex/AGENTS.md"] != "/opt/smith/setup/codex/AGENTS.md" {
		t.Fatalf("link = %v %q %v", links, conflict, err)
	}
	// Without instructions the link goes; with a file of the sandbox's own
	// the file stays and is reported.
	if _, err := applySetupConfig(ctx, exec, "dev", "/home/dev", codex.New(), agent.Spec{Home: "/home/dev"}, &agentsetup.Revision{Setup: "personal"}); err != nil || len(links) != 0 {
		t.Fatalf("unlink = %v %v", links, err)
	}
	own["/home/dev/.codex/AGENTS.md"] = true
	conflict, err = applySetupConfig(ctx, exec, "dev", "/home/dev", codex.New(), agent.Spec{Home: "/home/dev"}, rev)
	if err != nil || conflict != ".codex/AGENTS.md" {
		t.Fatalf("own file: %q %v", conflict, err)
	}
}

// execFunc is a backend.Executor from a function.
type execFunc func(backend.Command) backend.ExecResult

func (f execFunc) Exec(_ context.Context, cmd backend.Command) (backend.ExecResult, error) {
	return f(cmd), nil
}

func (f execFunc) Stream(context.Context, backend.Command) (backend.Stream, error) {
	return nil, ops.New(ops.CategoryUnsupported, "no streams")
}

// TestSetupLinkScriptsIgnoreInheritedUmask: the setup's home links and the
// instructions link are made through the rootless daemon's exec, which runs
// with umask 0 (finding #91); the directories they create must still be
// 0755 and the link list 0644.
func TestSetupLinkScriptsIgnoreInheritedUmask(t *testing.T) {
	home, root := t.TempDir(), t.TempDir()
	runUnderZeroUmask(t, setupHomeScript, "", home, root, ".agents/skills/probe")
	runUnderZeroUmask(t, instructionsLinkScript, "", filepath.Join(home, ".codex", "AGENTS.md"), filepath.Join(root, "codex", "AGENTS.md"), "1")
	for p, want := range map[string]os.FileMode{
		filepath.Join(home, ".smith"):                0o755,
		filepath.Join(home, ".smith", "setup-links"): 0o644,
		filepath.Join(home, ".agents"):               0o755,
		filepath.Join(home, ".agents", "skills"):     0o755,
		filepath.Join(home, ".codex"):                0o755,
	} {
		if got := modeOf(t, p); got != want {
			t.Errorf("%s: mode %o, want %o", p, got, want)
		}
	}
	if dest, err := os.Readlink(filepath.Join(home, ".agents", "skills", "probe")); err != nil || dest != filepath.Join(root, "home", ".agents", "skills", "probe") {
		t.Fatalf("link = %q %v", dest, err)
	}
}
