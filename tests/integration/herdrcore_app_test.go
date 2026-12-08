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
	"github.com/darkodemic/smith/internal/terminal/herdrcore"
)

// hcRecord is the part of a herdr-core terminal record the app tests read.
type hcRecord struct {
	Address string            `json:"address"`
	State   string            `json:"state"`
	PID     int               `json:"pid"`
	Keep    bool              `json:"keep"`
	Argv    []string          `json:"argv"`
	Labels  map[string]string `json:"labels"`
}

func hcPrimary(t *testing.T, h *harness, info sandbox.SandboxInfo) hcRecord {
	t.Helper()
	out, code := h.exec(info, herdrcore.DefaultBinary, "get", "primary", "--json")
	if code != 0 {
		t.Fatalf("herdr-core get primary exit %d: %s", code, out)
	}
	var rec hcRecord
	if err := json.Unmarshal([]byte(out), &rec); err != nil {
		t.Fatalf("herdr-core get primary = %s (%v)", out, err)
	}
	return rec
}

// TestIntegrationHerdrCoreAgentInTheHerdrApp covers what the Herdr app does
// with the agent's terminal, against the real herdr-core of the image. The
// app shows a terminal by its space and tab labels, so every start of the
// agent must carry the same ones. And the app turns keep on for a terminal
// it shows: when the agent of a kept terminal is lost, herdr-core leaves a
// shell under the agent's name, and the next start must end that shell
// instead of failing on a live terminal (both seen on the reference host, 23
// November 2026).
func TestIntegrationHerdrCoreAgentInTheHerdrApp(t *testing.T) {
	h := newHarnessWith(t, harnessOptions{interactive: true})
	var created, started sandbox.SandboxInfo
	h.mustCall(controlapi.MethodSandboxCreate, sandbox.CreateRequest{Name: "hc-app", Adapter: "fake", Terminal: herdrcore.Name}, &created)
	h.mustCall(controlapi.MethodSandboxStart, controlapi.StartParams{Name: "hc-app"}, &started)
	nativeID := started.Agent.NativeSessionID

	first := hcPrimary(t, h, started)
	space, tab := first.Labels[herdrcore.SpaceLabel], first.Labels[herdrcore.TabLabel]
	if !strings.HasPrefix(space, "sp") || len(space) != 34 || !strings.HasPrefix(tab, "tb") || len(tab) != 34 || first.Labels[herdrcore.LabelKey] != "primary" {
		t.Fatalf("labels of the agent's terminal = %v", first.Labels)
	}
	if first.Keep || len(first.Argv) == 0 || first.Argv[0] != sandbox.SessionInitPath {
		t.Fatalf("the agent's terminal starts without keep and under the wrapper's argv: %+v", first)
	}

	// What the app does when it shows the terminal, and then the agent is
	// lost to a signal.
	if out, code := h.exec(started, herdrcore.DefaultBinary, "keep", "primary", "--json"); code != 0 {
		t.Fatalf("herdr-core keep exit %d: %s", code, out)
	}
	if out, code := h.exec(started, "/bin/kill", "-9", strconv.Itoa(first.PID)); code != 0 {
		t.Fatalf("kill -9 %d exit %d: %s", first.PID, code, out)
	}
	var shell hcRecord
	deadline := time.Now().Add(15 * time.Second)
	for {
		shell = hcPrimary(t, h, started)
		if shell.State == "live" && shell.PID != 0 && shell.PID != first.PID {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("herdr-core did not put a shell in the kept terminal: %+v", shell)
		}
		time.Sleep(250 * time.Millisecond)
	}
	if shell.Address != first.Address || len(shell.Argv) == 0 || shell.Argv[0] == sandbox.SessionInitPath {
		t.Fatalf("the kept terminal after the agent was lost = %+v (was %+v)", shell, first)
	}

	// The agent is gone for Smith, and a new start takes the name back.
	var stopped, resumed sandbox.SandboxInfo
	if err := h.call(controlapi.MethodAgentStop, controlapi.NameParams{Name: "hc-app"}, &stopped); err != nil {
		t.Fatalf("agent stop over the shell: %v", err)
	}
	h.mustCall(controlapi.MethodAgentResume, controlapi.NameParams{Name: "hc-app"}, &resumed)
	if resumed.Agent.ObservedAgentState != "RUNNING" || resumed.Agent.NativeSessionID != nativeID {
		t.Fatalf("agent resume = %+v", resumed.Agent)
	}
	again := hcPrimary(t, h, resumed)
	if again.Address == first.Address || again.State != "live" || again.PID != agentHandle(t, resumed).PID || len(again.Argv) == 0 || again.Argv[0] != sandbox.SessionInitPath {
		t.Fatalf("terminal primary after the resume = %+v", again)
	}
	if again.Labels[herdrcore.SpaceLabel] != space || again.Labels[herdrcore.TabLabel] != tab {
		t.Fatalf("the agent must keep its place in the app: %v, was space %s tab %s", again.Labels, space, tab)
	}
	if out, code := h.exec(resumed, herdrcore.DefaultBinary, "ls", "--json", "--all"); code != 0 || strings.Count(out, `"name":"primary"`)+strings.Count(out, `"name": "primary"`) != 1 {
		t.Fatalf("terminals after the resume (exit %d) = %s", code, out)
	}

	// The same loss, and a new start at once: for a second or so the kept
	// terminal is live without a process and without its shell. The start
	// must pass whichever of the two it meets.
	if out, code := h.exec(resumed, herdrcore.DefaultBinary, "keep", "primary", "--json"); code != 0 {
		t.Fatalf("herdr-core keep exit %d: %s", code, out)
	}
	if out, code := h.exec(resumed, "/bin/kill", "-9", strconv.Itoa(again.PID)); code != 0 {
		t.Fatalf("kill -9 %d exit %d: %s", again.PID, code, out)
	}
	deadline = time.Now().Add(15 * time.Second)
	for hcPrimary(t, h, resumed).PID == again.PID {
		if time.Now().After(deadline) {
			t.Fatal("herdr-core did not notice the lost agent")
		}
		time.Sleep(50 * time.Millisecond)
	}
	var atOnce sandbox.SandboxInfo
	if err := h.call(controlapi.MethodAgentStop, controlapi.NameParams{Name: "hc-app"}, &stopped); err != nil {
		t.Fatalf("agent stop right after the loss: %v", err)
	}
	h.mustCall(controlapi.MethodAgentResume, controlapi.NameParams{Name: "hc-app"}, &atOnce)
	last := hcPrimary(t, h, atOnce)
	if atOnce.Agent.ObservedAgentState != "RUNNING" || atOnce.Agent.NativeSessionID != nativeID || last.Address == again.Address || last.PID != agentHandle(t, atOnce).PID {
		t.Fatalf("agent resume right after the loss = %+v, terminal %+v", atOnce.Agent, last)
	}
}
