//go:build integration

package integration

import (
	"encoding/json"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/darkodemic/smith/internal/controlapi"
	"github.com/darkodemic/smith/internal/sandbox"
	"github.com/darkodemic/smith/internal/sessioninit"
	"github.com/darkodemic/smith/internal/terminal/herdrcore"
)

// hcTerminal reads the record of the agent's herdr-core terminal inside the
// sandbox.
func hcTerminal(t *testing.T, h *harness, info sandbox.SandboxInfo) (state string, pid int, argv0 string) {
	t.Helper()
	const terminal = "primary"
	out, code := h.exec(info, herdrcore.DefaultBinary, "get", terminal, "--json")
	if code != 0 {
		t.Fatalf("herdr-core get %s exit %d: %s", terminal, code, out)
	}
	var rec struct {
		State      string `json:"state"`
		PID        int    `json:"pid"`
		Foreground struct {
			Argv []string `json:"argv"`
		} `json:"foreground"`
	}
	if err := json.Unmarshal([]byte(out), &rec); err != nil {
		t.Fatalf("herdr-core get %s = %s (%v)", terminal, out, err)
	}
	if len(rec.Foreground.Argv) > 0 {
		argv0 = rec.Foreground.Argv[0]
	}
	return rec.State, rec.PID, argv0
}

// TestIntegrationHerdrCoreAgentThroughTheDaemon runs a sandbox created with
// --terminal herdr-core on the real image (ADR-0038 D3 to D5): the
// supervisor runs herdr-core in place of the Herdr server, the agent is the
// program of its own terminal, an agent stop and resume keep the
// conversation, and a sandbox stop ends the core by its stop command and
// counts as clean.
func TestIntegrationHerdrCoreAgentThroughTheDaemon(t *testing.T) {
	h := newHarnessWith(t, harnessOptions{interactive: true})
	var created, started sandbox.SandboxInfo
	h.mustCall(controlapi.MethodSandboxCreate, sandbox.CreateRequest{Name: "hc-demo", Adapter: "fake", Terminal: herdrcore.Name}, &created)
	if created.TerminalProvider != herdrcore.Name {
		t.Fatalf("terminal provider of the created sandbox = %q", created.TerminalProvider)
	}
	h.mustCall(controlapi.MethodSandboxStart, controlapi.StartParams{Name: "hc-demo"}, &started)
	if started.Agent.ObservedAgentState != "RUNNING" || started.Terminal == nil || started.Terminal.Provider != herdrcore.Name || started.Terminal.PaneTitle != "primary" {
		t.Fatalf("start = agent %+v terminal %+v", started.Agent, started.Terminal)
	}
	handle := agentHandle(t, started)
	nativeID := started.Agent.NativeSessionID

	// The supervisor runs herdr-core and no Herdr server.
	status, code := h.exec(started, sandbox.SessionInitPath, "status")
	if code != 0 || !strings.Contains(status, `"`+sessioninit.TerminalHerdrCore+`"`) || strings.Contains(status, `"name":"herdr"`) {
		t.Fatalf("supervisor status (exit %d) = %s", code, status)
	}

	// The agent is the terminal's own program: the wrapper exec'd into it,
	// with the workload OOM preference and no capability.
	state, pid, argv0 := hcTerminal(t, h, started)
	if state != "live" || pid != handle.PID || !strings.HasSuffix(argv0, "smith-fake-agent") {
		t.Fatalf("terminal primary = %s pid %d foreground %s, handle %+v", state, pid, argv0, handle)
	}
	pidS := strconv.Itoa(pid)
	if out, code := h.exec(started, "/bin/sh", "-c", "tr '\\0' ' ' < /proc/"+pidS+"/cmdline"); code != 0 || !strings.Contains(out, "smith-fake-agent run") || strings.Contains(out, "smith-session-init") {
		t.Fatalf("agent cmdline = %q (%d)", out, code)
	}
	if out, code := h.exec(started, "/bin/cat", "/proc/"+pidS+"/oom_score_adj"); code != 0 || strings.TrimSpace(out) != strconv.Itoa(sessioninit.WorkloadOOMScoreAdj) {
		t.Fatalf("agent oom_score_adj = %q (%d)", out, code)
	}
	agentStatus, _ := h.exec(started, "/bin/grep", "-E", "^(NoNewPrivs|CapPrm|CapEff|CapAmb):", "/proc/"+pidS+"/status")
	for _, want := range []string{"NoNewPrivs:\t1", "CapPrm:\t0000000000000000", "CapEff:\t0000000000000000", "CapAmb:\t0000000000000000"} {
		if !strings.Contains(agentStatus, want) {
			t.Fatalf("agent process hardening missing %q in %q", want, agentStatus)
		}
	}
	c1 := counterOf(t, h, started)
	time.Sleep(2500 * time.Millisecond)
	if c2 := counterOf(t, h, started); c2 <= c1 {
		t.Fatalf("counter did not advance in the terminal: %d -> %d", c1, c2)
	}

	// Agent stop ends the terminal with the agent; resume starts a new
	// terminal under the same name and continues the same conversation.
	var stopped, resumed sandbox.SandboxInfo
	if err := h.call(controlapi.MethodAgentStop, controlapi.NameParams{Name: "hc-demo"}, &stopped); err != nil {
		t.Fatalf("agent stop: %v", err)
	}
	h.mustCall(controlapi.MethodAgentResume, controlapi.NameParams{Name: "hc-demo"}, &resumed)
	handle2 := agentHandle(t, resumed)
	if resumed.Agent.NativeSessionID != nativeID || handle2.PID == handle.PID || resumed.Agent.ObservedAgentState != "RUNNING" {
		t.Fatalf("agent resume = %+v handle %+v", resumed.Agent, handle2)
	}
	if state, pid, _ := hcTerminal(t, h, resumed); state != "live" || pid != handle2.PID {
		t.Fatalf("terminal primary after resume = %s pid %d, handle %+v", state, pid, handle2)
	}
	// One live terminal carries the name; the finished one was removed.
	if out, code := h.exec(resumed, herdrcore.DefaultBinary, "ls", "--json", "--all"); code != 0 || strings.Count(out, `"name":"primary"`)+strings.Count(out, `"name": "primary"`) != 1 {
		t.Fatalf("terminals after resume (exit %d) = %s", code, out)
	}

	// A sandbox stop is clean and quick: the core ends by its stop command.
	var coldStop, coldStart sandbox.SandboxInfo
	stopAt := time.Now()
	h.mustCall(controlapi.MethodSandboxStop, controlapi.NameParams{Name: "hc-demo"}, &coldStop)
	if took := time.Since(stopAt); took > 10*time.Second || coldStop.Run == nil || coldStop.Run.ExitCode == nil || *coldStop.Run.ExitCode != 0 || coldStop.Run.UncleanStop {
		t.Fatalf("sandbox stop took %s, run %+v", time.Since(stopAt), coldStop.Run)
	}
	h.mustCall(controlapi.MethodSandboxStart, controlapi.StartParams{Name: "hc-demo"}, &coldStart)
	if coldStart.Agent.ObservedAgentState != "RUNNING" || coldStart.Agent.NativeSessionID != nativeID || coldStart.Terminal.Provider != herdrcore.Name {
		t.Fatalf("cold start = agent %+v terminal %+v", coldStart.Agent, coldStart.Terminal)
	}
	if state, pid, _ := hcTerminal(t, h, coldStart); state != "live" || pid != agentHandle(t, coldStart).PID {
		t.Fatalf("terminal primary after the cold start = %s pid %d", state, pid)
	}
}
