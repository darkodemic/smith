//go:build integration

package integration

import (
	"context"
	"encoding/json"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/darkodemic/smith/internal/controlapi"
	"github.com/darkodemic/smith/internal/network/egress"
	"github.com/darkodemic/smith/internal/project"
	"github.com/darkodemic/smith/internal/sandbox"
	"github.com/darkodemic/smith/internal/sessioninit"
	"github.com/darkodemic/smith/internal/store"
)

// hostLANAddr returns the address the host uses towards the internet. A
// sandbox on the dev daemon cannot reach the host's loopback (RootlessKit
// runs with host loopback disabled), but it reaches the host's own LAN
// address like any other destination, which is where the test proxy binds.
func hostLANAddr(t *testing.T) string {
	t.Helper()
	conn, err := net.Dial("udp", "1.1.1.1:53")
	if err != nil {
		t.Skipf("no route to the internet; the public clone test needs one: %v", err)
	}
	defer func() { _ = conn.Close() }()
	return conn.LocalAddr().(*net.UDPAddr).IP.String()
}

// startTestEgressProxy runs the real smith-egress server in-process on the
// host's LAN address with an allowlist of github.com only, reading the
// token files the daemon publishes for its sandboxes. It is the production
// egress path minus the systemd unit and the nftables rule: a sandbox has
// no resolver of its own and reaches GitHub only through CONNECT.
func startTestEgressProxy(t *testing.T, h *harness, lanIP string) (port int) {
	t.Helper()
	ln, err := net.Listen("tcp", net.JoinHostPort(lanIP, "0"))
	if err != nil {
		t.Fatalf("listen on %s: %v", lanIP, err)
	}
	tokenDir := filepath.Join(h.state, "egress-tokens")
	if err := os.MkdirAll(tokenDir, 0o750); err != nil {
		t.Fatal(err)
	}
	allow, err := egress.ParseAllowlist([]byte("schema_version: 1\nentries:\n  - {host: github.com, ports: [443], description: git over HTTPS}\n"))
	if err != nil {
		t.Fatal(err)
	}
	srv, err := egress.NewServer(egress.Options{
		ListenAddr:          "127.0.0.1:0", // validated only; Serve binds the LAN listener
		Allowlist:           allow,
		Tokens:              egress.NewTokenStore(tokenDir),
		TokenReloadInterval: 200 * time.Millisecond,
		Audit:               egress.NewAudit(nil),
		Logger:              slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelWarn})),
		Resolver:            &net.Resolver{},
		Dialer:              &net.Dialer{Timeout: 10 * time.Second},
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	go func() { _ = srv.Serve(ctx, ln) }()
	t.Cleanup(cancel)
	return ln.Addr().(*net.TCPAddr).Port
}

func repoByName(info sandbox.SandboxInfo, name string) store.SandboxRepo {
	for _, r := range info.Repos {
		if r.Name == name {
			return r
		}
	}
	return store.SandboxRepo{}
}

// TestIntegrationM10bReposAndTask is the M10b gate on the development
// daemon: a project with two public GitHub repositories and one that does
// not exist, a sandbox created with a task, the first start cloning through
// the real egress proxy with the sealed resolver, the fake agent receiving
// the task, and a stop plus resume that clones nothing again.
func TestIntegrationM10bReposAndTask(t *testing.T) {
	lanIP := hostLANAddr(t)
	h := newHarnessWith(t, harnessOptions{interactive: true, sandboxProxy: true})
	port := startTestEgressProxy(t, h, lanIP)
	// The daemon is restarted with the proxy address every sandbox gets in
	// HTTP_PROXY: the host's LAN address and the test listener's port.
	h.cfg.Egress.Gateway = lanIP
	h.cfg.Egress.ProxyPort = port
	h.restartDaemon()

	const bogus = "https://github.com/octocat/gitrepos-no-such-repo-smith-xyz"
	var pv project.View
	h.mustCall(controlapi.MethodProjectAdd, controlapi.ProjectAddParams{Name: "gitrepos-proj", Repos: []controlapi.ProjectRepo{
		{Name: "Hello-World", URL: "https://github.com/octocat/Hello-World", Primary: true},
		{Name: "Spoon-Knife", URL: "https://github.com/octocat/Spoon-Knife", Ref: "test-branch"},
		{Name: "missing", URL: bogus},
	}}, &pv)
	if len(pv.Repos) != 3 || !pv.Repos[0].Primary {
		t.Fatalf("project = %+v", pv.Repos)
	}

	var created sandbox.SandboxInfo
	h.mustCall(controlapi.MethodSandboxCreate, sandbox.CreateRequest{Name: "gitrepos-demo", Adapter: "fake", Project: "gitrepos-proj", Task: "hello task"}, &created)
	if len(created.Repos) != 3 || created.Repos[0].Status != store.RepoStatusPending || created.Task == nil || created.Task.HandedAt != nil {
		t.Fatalf("create = repos %+v task %+v", created.Repos, created.Task)
	}

	var started sandbox.SandboxInfo
	h.mustCall(controlapi.MethodSandboxStart, controlapi.StartParams{Name: "gitrepos-demo"}, &started)
	if started.Agent == nil || started.Agent.ObservedAgentState != "RUNNING" {
		t.Fatalf("a failed clone must not stop the agent: %+v", started.Agent)
	}
	hello, spoon, missing := repoByName(started, "Hello-World"), repoByName(started, "Spoon-Knife"), repoByName(started, "missing")
	if hello.Status != store.RepoStatusCloned || hello.Head == "" || !hello.Primary {
		t.Fatalf("Hello-World = %+v", hello)
	}
	if spoon.Status != store.RepoStatusCloned || spoon.Head == "" || spoon.Ref != "test-branch" {
		t.Fatalf("Spoon-Knife = %+v", spoon)
	}
	if missing.Status != store.RepoStatusFailed || !strings.Contains(missing.Reason, "git clone exited") {
		t.Fatalf("missing = %+v", missing)
	}
	// The failure reason is visible and carries no credential-shaped text.
	if strings.Contains(missing.Reason, "@github.com") {
		t.Fatalf("reason must not carry userinfo: %s", missing.Reason)
	}

	// Inside the sandbox: both clones exist, belong to dev, point at the
	// right origin, have the ref checked out and accept pushes into the
	// checked-out branch; the failed one left nothing behind.
	for _, name := range []string{"Hello-World", "Spoon-Knife"} {
		if _, code := h.exec(started, "/usr/bin/test", "-d", "/workspace/"+name+"/.git"); code != 0 {
			t.Fatalf("/workspace/%s/.git missing", name)
		}
		if out, code := h.exec(started, "/usr/bin/stat", "-c", "%U", "/workspace/"+name); code != 0 || out != "dev" {
			t.Fatalf("%s owner = %q (%d)", name, out, code)
		}
		if out, code := h.exec(started, "/usr/bin/git", "-C", "/workspace/"+name, "remote", "get-url", "origin"); code != 0 || out != "https://github.com/octocat/"+name {
			t.Fatalf("%s origin = %q (%d)", name, out, code)
		}
		if out, code := h.exec(started, "/usr/bin/git", "-C", "/workspace/"+name, "config", "receive.denyCurrentBranch"); code != 0 || out != "updateInstead" {
			t.Fatalf("%s receive.denyCurrentBranch = %q (%d)", name, out, code)
		}
	}
	if out, code := h.exec(started, "/usr/bin/git", "-C", "/workspace/Spoon-Knife", "rev-parse", "--abbrev-ref", "HEAD"); code != 0 || out != "test-branch" {
		t.Fatalf("Spoon-Knife branch = %q (%d)", out, code)
	}
	if out, code := h.exec(started, "/usr/bin/git", "-C", "/workspace/Hello-World", "rev-parse", "--short", "HEAD"); code != 0 || out != hello.Head {
		t.Fatalf("Hello-World head = %q, inspect says %q", out, hello.Head)
	}
	if _, code := h.exec(started, "/usr/bin/test", "-e", "/workspace/missing"); code == 0 {
		t.Fatal("a failed clone must leave no directory")
	}
	if out, _ := h.exec(started, "/bin/sh", "-c", "ls -A /workspace"); strings.Contains(out, ".smith-clone-") {
		t.Fatalf("temporary clone directories left behind: %s", out)
	}
	// Markers and status files follow the ready directory convention and
	// show up in `smith-session-init status`.
	ready := sessioninit.DefaultReadyDir
	for _, name := range []string{"Hello-World", "Spoon-Knife"} {
		if _, code := h.exec(started, "/usr/bin/test", "-f", sessioninit.RepoMarkerPath(ready, name)); code != 0 {
			t.Fatalf("marker for %s missing", name)
		}
	}
	if _, code := h.exec(started, "/usr/bin/test", "-e", sessioninit.RepoMarkerPath(ready, "missing")); code == 0 {
		t.Fatal("a failed repository must have no READY marker")
	}
	statusOut, code := h.exec(started, sandbox.SessionInitPath, "status")
	if code != 0 || !strings.Contains(statusOut, `"repo:Hello-World"`) || !strings.Contains(statusOut, `"repo:missing"`) || !strings.Contains(statusOut, `"failed"`) {
		t.Fatalf("session-init status = %s (%d)", statusOut, code)
	}
	// The clone went through the proxy: the sandbox resolves nothing itself.
	if out, _ := h.exec(started, "/bin/sh", "-c", "getent hosts github.com >/dev/null 2>&1 && echo resolved || echo sealed"); out != "sealed" {
		t.Fatalf("the sandbox must not resolve names itself: %q", out)
	}

	// The task reached the agent: the file is in the home, 0600, owned by
	// dev, and the fake agent recorded exactly the text.
	if out, code := h.exec(started, "/usr/bin/stat", "-c", "%U:%G %a", "/home/dev/.smith/task.md"); code != 0 || out != "dev:dev 600" {
		t.Fatalf("task file = %q (%d)", out, code)
	}
	if out, code := h.exec(started, "/bin/cat", "/home/dev/.smith/task.md"); code != 0 || out != "hello task" {
		t.Fatalf("task file content = %q", out)
	}
	if out, code := h.exec(started, "/bin/cat", "/home/dev/.smith-fake-agent/"+started.Agent.NativeSessionID+"/task"); code != 0 || out != "hello task" {
		t.Fatalf("fake agent task record = %q (%d)", out, code)
	}
	if started.Task == nil || started.Task.HandedAt == nil || started.Task.Preview != "hello task" {
		t.Fatalf("task view after start = %+v", started.Task)
	}
	// The task and the repository URLs never enter the container environment.
	inspectJSON, code := h.exec(started, "/bin/sh", "-c", "tr '\\0' '\\n' < /proc/1/environ")
	if code == 0 && (strings.Contains(inspectJSON, "hello task") || strings.Contains(inspectJSON, "octocat")) {
		t.Fatalf("container environment carries task or repository data: %s", inspectJSON)
	}

	// Stop and resume: nothing is cloned again, the heads are unchanged, the
	// task is not handed over a second time.
	h.mustCall(controlapi.MethodSandboxStop, controlapi.NameParams{Name: "gitrepos-demo"}, &sandbox.SandboxInfo{})
	var resumed sandbox.SandboxInfo
	h.mustCall(controlapi.MethodSandboxResume, controlapi.StartParams{Name: "gitrepos-demo"}, &resumed)
	if r := repoByName(resumed, "Hello-World"); r.Status != store.RepoStatusExists || r.Head != hello.Head {
		t.Fatalf("Hello-World after resume = %+v", r)
	}
	if r := repoByName(resumed, "Spoon-Knife"); r.Status != store.RepoStatusExists || r.Head != spoon.Head {
		t.Fatalf("Spoon-Knife after resume = %+v", r)
	}
	if r := repoByName(resumed, "missing"); r.Status != store.RepoStatusFailed {
		t.Fatalf("missing after resume = %+v", r)
	}
	if resumed.Task.HandedAt == nil || !resumed.Task.HandedAt.Equal(*started.Task.HandedAt) || resumed.Agent.NativeSessionID != started.Agent.NativeSessionID {
		t.Fatalf("resume must keep the conversation and the hand-over time: %+v %+v", resumed.Task, resumed.Agent)
	}
	launch := map[string]any{}
	if err := json.Unmarshal(resumed.Agent.LaunchConfig, &launch); err != nil {
		t.Fatal(err)
	}
	if argv, _ := json.Marshal(launch["argv"]); strings.Contains(string(argv), "--task-file") {
		t.Fatalf("a resume must not hand the task over again: %s", argv)
	}
}
