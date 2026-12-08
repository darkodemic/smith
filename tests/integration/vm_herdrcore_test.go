//go:build integration

package integration

import (
	"context"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/darkodemic/smith/internal/backend"
	"github.com/darkodemic/smith/internal/config"
	"github.com/darkodemic/smith/internal/controlapi"
	"github.com/darkodemic/smith/internal/imagelock"
	"github.com/darkodemic/smith/internal/imagerefresh"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/sandbox"
	"github.com/darkodemic/smith/internal/sessioninit"
	"github.com/darkodemic/smith/internal/terminal/herdrcore"
	"github.com/darkodemic/smith/internal/toolsgen"
)

// pinnedHerdrCore fetches the herdr-core the repository's lock pins, the
// way a refresh goes back to a pin: from the release service, checked
// against the lock's SHA-256.
func pinnedHerdrCore(t *testing.T, ctx context.Context) *imagerefresh.Release {
	t.Helper()
	lock, err := imagelock.Load(filepath.Join(repoRoot(t), "images", "versions.lock.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	all, err := imagerefresh.Policies(lock, config.ImageRefresh{Components: map[string]config.ImageRefreshComponent{imagerefresh.HerdrCore: {Follow: "none"}}})
	if err != nil {
		t.Fatal(err)
	}
	var policies []imagerefresh.Policy
	for _, p := range all {
		if p.Component == imagerefresh.HerdrCore {
			policies = append(policies, p)
		}
	}
	r, err := imagerefresh.NewRefresher(lock, imagerefresh.NewFetcher(nil), t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	rels, err := r.Executables(ctx, policies, r.Check(ctx, policies, imagerefresh.ImageState{}, nil), nil)
	if err != nil || rels[imagerefresh.HerdrCore] == nil {
		t.Fatalf("the pinned herdr-core: %v", err)
	}
	return rels[imagerefresh.HerdrCore]
}

// TestIntegrationVMHerdrCoreAgentThroughTheDaemon is the VM branch of
// ADR-0038 D9: a sandbox of the vm profile created with --terminal
// herdr-core is refused while the tools generation lacks herdr-core, and
// with it the guest supervisor runs herdr-core from /opt/smith-tools in
// place of the Herdr server, the agent is the program of its own terminal,
// and a stop and start bring the same conversation back. It needs a guest
// image built with the herdr-core links (SMITH_TEST_VM_IMAGE).
func TestIntegrationVMHerdrCoreAgentThroughTheDaemon(t *testing.T) {
	// The sandbox proxy is on so that the session has proxy variables for
	// the agent's launch to carry (see the check below).
	h := newHarnessWith(t, harnessOptions{vm: true, sandboxProxy: true})
	src := t.TempDir()
	rels := map[string]*imagerefresh.Release{
		imagerefresh.ClaudeCode: fakeTool(t, src, imagerefresh.ClaudeCode, "1.0"),
		imagerefresh.CodexCLI:   fakeTool(t, src, imagerefresh.CodexCLI, "1.0"),
		imagerefresh.Herdr:      fakeTool(t, src, imagerefresh.Herdr, "1.0"),
	}
	tools := filepath.Join(h.state, "tools")
	if res, err := toolsgen.Build(tools, rels, time.Now()); err != nil || !res.Built {
		t.Fatalf("tools generation without herdr-core: %+v, %v", res, err)
	}
	req := sandbox.CreateRequest{Name: "vm-hc", Adapter: "fake", Terminal: herdrcore.Name}
	var created, started sandbox.SandboxInfo
	err := h.call(controlapi.MethodSandboxCreate, req, &created)
	if ops.CategoryOf(err) != ops.CategoryPrecondition || !strings.Contains(err.Error(), "tools generation") {
		t.Fatalf("create without herdr-core in the tools generation: %v", err)
	}

	rels[imagerefresh.HerdrCore] = pinnedHerdrCore(t, h.ctx)
	if res, err := toolsgen.Build(tools, rels, time.Now().Add(time.Second)); err != nil || !res.Built {
		t.Fatalf("tools generation with herdr-core: %+v, %v", res, err)
	}
	h.mustCall(controlapi.MethodSandboxCreate, req, &created)
	if created.TerminalProvider != herdrcore.Name || created.Sandbox.Profile != string(backend.ProfileVMIsolated) {
		t.Fatalf("created = terminal %q profile %q", created.TerminalProvider, created.Sandbox.Profile)
	}
	h.mustCall(controlapi.MethodSandboxStart, controlapi.StartParams{Name: "vm-hc"}, &started)
	if started.Agent.ObservedAgentState != "RUNNING" || started.Terminal == nil || started.Terminal.Provider != herdrcore.Name || started.Terminal.PaneTitle != "primary" {
		t.Fatalf("start = agent %+v terminal %+v", started.Agent, started.Terminal)
	}
	handle := agentHandle(t, started)
	nativeID := started.Agent.NativeSessionID

	// Both names reach the tools generation's herdr-core, and the guest
	// supervisor runs it and no Herdr server.
	version := rels[imagerefresh.HerdrCore].Version
	if out, code := h.exec(started, "sh", "-c", "herdr-core --version && hc --version && readlink /usr/local/bin/herdr-core /usr/local/bin/hc"); code != 0 ||
		strings.Count(out, "hc "+version) != 2 || !strings.Contains(out, "/opt/smith-tools/herdr-core\nherdr-core") {
		t.Fatalf("herdr-core in the guest (exit %d) = %q", code, out)
	}
	status, code := h.exec(started, sandbox.SessionInitPath, "status")
	if code != 0 || !strings.Contains(status, `"`+sessioninit.TerminalHerdrCore+`"`) || strings.Contains(status, `"name":"herdr"`) {
		t.Fatalf("supervisor status (exit %d) = %s", code, status)
	}
	state, pid, argv0 := hcTerminal(t, h, started)
	if state != "live" || pid != handle.PID || !strings.HasSuffix(argv0, "smith-fake-agent") {
		t.Fatalf("terminal primary = %s pid %d foreground %s, handle %+v", state, pid, argv0, handle)
	}
	// The agent has the session's proxy. The launch wrapper takes the proxy
	// variables from the staged launch only (issue #55), and in a guest the
	// root stage step reads them from the session document of the seed,
	// because its own login is not the session's.
	if out, code := h.exec(started, "sh", "-c", `test -n "$HTTPS_PROXY" && tr '\0' '\n' < /proc/`+strconv.Itoa(handle.PID)+`/environ | grep -cxF "HTTPS_PROXY=$HTTPS_PROXY"`); code != 0 || strings.TrimSpace(out) != "1" {
		t.Fatalf("the agent in the guest does not have the session's proxy: %d %q", code, out)
	}
	c1 := counterOf(t, h, started)
	time.Sleep(2500 * time.Millisecond)
	if c2 := counterOf(t, h, started); c2 <= c1 {
		t.Fatalf("counter did not advance in the terminal: %d -> %d", c1, c2)
	}

	// A stop ends the core by its stop command and counts as clean; the
	// start after it brings the same conversation back in a new terminal.
	var stopped, again sandbox.SandboxInfo
	h.mustCall(controlapi.MethodSandboxStop, controlapi.NameParams{Name: "vm-hc"}, &stopped)
	if stopped.Run == nil || stopped.Run.UncleanStop {
		t.Fatalf("sandbox stop = run %+v", stopped.Run)
	}
	h.mustCall(controlapi.MethodSandboxStart, controlapi.StartParams{Name: "vm-hc"}, &again)
	if again.Agent.ObservedAgentState != "RUNNING" || again.Agent.NativeSessionID != nativeID || again.Terminal == nil || again.Terminal.Provider != herdrcore.Name {
		t.Fatalf("second start = agent %+v terminal %+v", again.Agent, again.Terminal)
	}
	if state, pid, _ := hcTerminal(t, h, again); state != "live" || pid != agentHandle(t, again).PID {
		t.Fatalf("terminal primary after the second start = %s pid %d", state, pid)
	}
}
