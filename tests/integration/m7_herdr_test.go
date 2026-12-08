//go:build integration

package integration

import (
	"encoding/json"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/darkodemic/smith/internal/controlapi"
	"github.com/darkodemic/smith/internal/sandbox"
	"github.com/darkodemic/smith/internal/sessioninit"
	"github.com/darkodemic/smith/internal/terminal/herdrtui"
)

// paneForeground returns argv[0] and pid of the pane's foreground process as
// seen through the Herdr API inside the sandbox.
func paneForeground(t *testing.T, h *harness, info sandbox.SandboxInfo, pane string) (string, int) {
	t.Helper()
	out, code := h.exec(info, herdrtui.DefaultBinary, "pane", "process-info", "--pane", pane)
	if code != 0 {
		t.Fatalf("process-info exit %d: %s", code, out)
	}
	var res struct {
		Result struct {
			ProcessInfo struct {
				Processes []struct {
					PID  int      `json:"pid"`
					Argv []string `json:"argv"`
				} `json:"foreground_processes"`
			} `json:"process_info"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(out), &res); err != nil || len(res.Result.ProcessInfo.Processes) == 0 {
		t.Fatalf("process-info = %s (%v)", out, err)
	}
	p := res.Result.ProcessInfo.Processes[0]
	return p.Argv[0], p.PID
}

func agentHandle(t *testing.T, info sandbox.SandboxInfo) sandbox.AgentHandle {
	t.Helper()
	var launch struct {
		Handle sandbox.AgentHandle `json:"handle"`
	}
	if info.Agent == nil || json.Unmarshal(info.Agent.LaunchConfig, &launch) != nil || launch.Handle.PaneID == "" {
		t.Fatalf("agent binding has no pane handle: %+v", info.Agent)
	}
	return launch.Handle
}

func TestIntegrationM7AgentInHerdrPane(t *testing.T) {
	h := newHarnessWith(t, harnessOptions{interactive: true})
	key := newDeviceKey(t, "laptop")
	h.mustCall(controlapi.MethodAccessKeyAdd, controlapi.AccessKeyAddParams{Device: "laptop", PublicKey: key.line, AllSandboxes: true}, &controlapi.AccessKey{})

	var created, started sandbox.SandboxInfo
	h.mustCall(controlapi.MethodSandboxCreate, sandbox.CreateRequest{Name: "m7-demo", Adapter: "fake"}, &created)
	h.mustCall(controlapi.MethodSandboxStart, controlapi.StartParams{Name: "m7-demo"}, &started)
	if started.Agent.ObservedAgentState != "RUNNING" || started.Terminal == nil || started.Terminal.Provider != "herdr-tui" || started.Terminal.Version != "0.9.5" {
		t.Fatalf("start = agent %+v terminal %+v", started.Agent, started.Terminal)
	}
	handle := agentHandle(t, started)
	nativeID := started.Agent.NativeSessionID

	// The service parent keeps exactly CHOWN, KILL, SETGID, SETUID and
	// SYS_CHROOT, while the agent it runs in the Herdr pane keeps nothing:
	// the negative test handover 11 asks for with every added capability
	// (ADR-0029).
	// Empty inheritable and ambient sets on the parent are what keep KILL
	// out of every dev process but their bounding set.
	if out, _ := h.exec(started, "/bin/grep", "-E", "^(CapInh|CapPrm|CapEff|CapAmb):", "/proc/1/status"); out != "CapInh:\t0000000000000000\nCapPrm:\t00000000000400e1\nCapEff:\t00000000000400e1\nCapAmb:\t0000000000000000" {
		t.Fatalf("service parent capabilities = %q", out)
	}
	agentStatus, _ := h.exec(started, "/bin/grep", "-E", "^(NoNewPrivs|CapInh|CapPrm|CapEff|CapAmb):", "/proc/"+strconv.Itoa(handle.PID)+"/status")
	for _, want := range []string{"NoNewPrivs:\t1", "CapInh:\t0000000000000000", "CapPrm:\t0000000000000000", "CapEff:\t0000000000000000", "CapAmb:\t0000000000000000"} {
		if !strings.Contains(agentStatus, want) {
			t.Fatalf("agent process hardening missing %q in %q", want, agentStatus)
		}
	}

	// The home seed was applied exactly once: managed Herdr config, shell
	// environment and the init marker exist and belong to dev (A44 shape).
	for _, f := range []string{"/home/dev/.config/herdr/config.toml", "/home/dev/.zshenv", "/home/dev/.smith-initialized"} {
		if out, code := h.exec(started, "/usr/bin/stat", "-c", "%U", f); code != 0 || strings.TrimSpace(out) != "dev" {
			t.Fatalf("seeded file %s: owner %q exit %d", f, out, code)
		}
	}
	if out, _ := h.exec(started, "/bin/cat", "/home/dev/.config/herdr/config.toml"); !strings.Contains(out, "resume_agents_on_restore = false") {
		t.Fatalf("seeded herdr config = %q", out)
	}

	// The agent really runs inside the Herdr pane, and its state advances.
	argv0, pid := paneForeground(t, h, started, handle.PaneID)
	if !strings.HasSuffix(argv0, "smith-fake-agent") || pid != handle.PID {
		t.Fatalf("pane foreground = %s pid %d, handle %+v", argv0, pid, handle)
	}
	c1 := counterOf(t, h, started)
	time.Sleep(2500 * time.Millisecond)
	if c2 := counterOf(t, h, started); c2 <= c1 {
		t.Fatalf("counter did not advance in the pane: %d -> %d", c1, c2)
	}

	// The launch went through the root-staged wrapper (ADR-0010): the pane
	// process has exec'd into the agent with the workload OOM preference,
	// the stage was removed again, and the stage root stays root-owned and
	// only traversable for the sandbox user.
	pidS := strconv.Itoa(pid)
	if out, code := h.exec(started, "/bin/sh", "-c", "tr '\\0' ' ' < /proc/"+pidS+"/cmdline"); code != 0 || !strings.Contains(out, "smith-fake-agent run") || strings.Contains(out, "smith-session-init") {
		t.Fatalf("agent cmdline = %q (%d)", out, code)
	}
	if out, code := h.exec(started, "/bin/cat", "/proc/"+pidS+"/oom_score_adj"); code != 0 || strings.TrimSpace(out) != strconv.Itoa(sessioninit.WorkloadOOMScoreAdj) {
		t.Fatalf("agent oom_score_adj = %q (%d)", out, code)
	}
	// The stage survives the launch on purpose: it is what brings the agent
	// back in a shell inside the sandbox. It goes away when the agent stops,
	// which the managed-launch test checks with the credential in it.
	if out, code := h.exec(started, "/bin/ls", "-A", sessioninit.LaunchStageDir); code != 0 || !strings.Contains(out, "primary") {
		t.Fatalf("launch stage must survive the launch: %q (%d)", out, code)
	}
	if out, code := h.exec(started, "/usr/bin/stat", "-c", "%U:%G %a", sessioninit.LaunchStageDir); code != 0 || strings.TrimSpace(out) != "root:root 755" {
		t.Fatalf("launch stage root = %q (%d)", out, code)
	}
	// The wrapper process itself is gone (it exec'd); the pane shell that
	// typed the line may still show the launch id, which is not a secret.
	if out, code := h.exec(started, "/bin/sh", "-c", "for p in /proc/[0-9]*; do tr '\\0' ' ' < $p/cmdline 2>/dev/null; echo; done | grep '^/usr/local/libexec/smith-session-init agent launch' || true"); code != 0 || strings.TrimSpace(out) != "" {
		t.Fatalf("no wrapper process may remain after exec: %q (%d)", out, code)
	}
	if out, _ := h.exec(started, "/bin/sh", "-c", "for p in /proc/[0-9]*; do tr '\\0' ' ' < $p/cmdline 2>/dev/null; echo; done | grep 'agent launch --id' | grep -v 'for p in'"); strings.Contains(out, "DEMO") {
		t.Fatalf("pane processes must carry only the launch id: %q", out)
	} else {
		t.Logf("processes naming the launch id after exec:\n%s", out)
	}

	// A human reaches the same server over SSH; connecting and leaving does
	// not disturb the agent (A29 shape).
	d := h.describe("m7-demo")
	hostKey := hostKeyOf(t, d)
	c, err := sshDial(d.Port, key, hostKey)
	if err != nil {
		t.Fatalf("ssh: %v", err)
	}
	// The agent took the root pane of the managed workspace: the pane list
	// names it and no shell pane beside it.
	var panes struct {
		Result struct {
			Panes []struct {
				PaneID string `json:"pane_id"`
			} `json:"panes"`
		} `json:"result"`
	}
	if out := sshOutput(t, c, herdrtui.DefaultBinary+" pane list"); json.Unmarshal([]byte(out), &panes) != nil || len(panes.Result.Panes) != 1 || panes.Result.Panes[0].PaneID != handle.PaneID {
		t.Fatalf("pane list over ssh must name the agent's pane and no other: %s", out)
	}
	if out := sshOutput(t, c, herdrtui.DefaultBinary+" status server --json"); !strings.Contains(out, `"running":true`) {
		t.Fatalf("status over ssh = %s", out)
	}
	_ = c.Close()
	if _, pidAfter := paneForeground(t, h, started, handle.PaneID); pidAfter != pid {
		t.Fatalf("agent pid changed across an SSH visit: %d -> %d", pid, pidAfter)
	}

	// Agent-only stop leaves the pane shell and SSH alive; resume continues
	// the same conversation in the agent's own pane, back at its shell since
	// the stop (A36).
	var stopped sandbox.SandboxInfo
	if err := h.call(controlapi.MethodAgentStop, controlapi.NameParams{Name: "m7-demo"}, &stopped); err != nil {
		t.Fatalf("agent stop: %v", err)
	}
	if argv0, _ := paneForeground(t, h, stopped, handle.PaneID); strings.HasSuffix(argv0, "smith-fake-agent") {
		t.Fatalf("agent still in the foreground after stop: %s", argv0)
	}
	if out, code := h.exec(stopped, "/bin/cat", herdrtui.ExitFile("primary")); code != 0 || strings.TrimSpace(out) != "0" {
		t.Fatalf("exit record = %q (%d)", out, code)
	}
	var resumed sandbox.SandboxInfo
	h.mustCall(controlapi.MethodAgentResume, controlapi.NameParams{Name: "m7-demo"}, &resumed)
	handle2 := agentHandle(t, resumed)
	if resumed.Agent.NativeSessionID != nativeID || handle2.PaneID != handle.PaneID || handle2.PID == handle.PID {
		t.Fatalf("agent resume = %+v handle %+v", resumed.Agent, handle2)
	}
	c3 := counterOf(t, h, resumed)
	time.Sleep(2500 * time.Millisecond)
	if c4 := counterOf(t, h, resumed); c4 <= c3 {
		t.Fatalf("counter did not advance after agent resume: %d -> %d", c3, c4)
	}

	// Pause freezes SSH and the agent; unpause brings both back (A35). The
	// counter is read before pausing because exec is impossible while paused.
	frozen := counterOf(t, h, resumed)
	var paused sandbox.SandboxInfo
	h.mustCall(controlapi.MethodSandboxPause, controlapi.NameParams{Name: "m7-demo"}, &paused)
	if paused.Sandbox.ObservedRuntimeState != "PAUSED" || paused.Access.State != "READY" {
		t.Fatalf("paused = %s access %+v", paused.Sandbox.ObservedRuntimeState, paused.Access)
	}
	if _, err := sshDial(d.Port, key, hostKey); err == nil {
		t.Fatal("ssh must not complete while the runtime is paused")
	}
	var unpaused sandbox.SandboxInfo
	h.mustCall(controlapi.MethodSandboxUnpause, controlapi.NameParams{Name: "m7-demo"}, &unpaused)
	if unpaused.Sandbox.ObservedRuntimeState != "RUNNING" || unpaused.Agent.ObservedAgentState != "RUNNING" || unpaused.Run.RuntimeID != started.Run.RuntimeID {
		t.Fatalf("unpaused = %+v agent %+v", unpaused.Sandbox, unpaused.Agent)
	}
	c5, err := sshDial(d.Port, key, hostKey)
	if err != nil {
		t.Fatalf("ssh after unpause: %v", err)
	}
	_ = c5.Close()
	time.Sleep(2500 * time.Millisecond)
	if after := counterOf(t, h, unpaused); after <= frozen {
		t.Fatalf("counter did not advance after unpause: %d -> %d", frozen, after)
	}

	// Daemon restart: the pane process is observed, not restarted.
	h.restartDaemon()
	afterRestart := h.inspect("m7-demo")
	if afterRestart.Agent.ObservedAgentState != "RUNNING" || agentHandle(t, afterRestart).PID != handle2.PID {
		t.Fatalf("after daemon restart = %+v", afterRestart.Agent)
	}

	// Cold resume: stop everything, start again, same conversation continues
	// without anybody attaching (A31).
	stopAt := time.Now()
	var coldStop sandbox.SandboxInfo
	h.mustCall(controlapi.MethodSandboxStop, controlapi.NameParams{Name: "m7-demo"}, &coldStop)
	// The supervisor stops Herdr and sshd itself, so the runtime exits 0
	// long before the backend's 30 s stop grace runs out and kills it with
	// 137 (T-0002, ADR-0029).
	if took := time.Since(stopAt); took > 10*time.Second || coldStop.Run == nil || coldStop.Run.ExitCode == nil || *coldStop.Run.ExitCode != 0 || coldStop.Run.UncleanStop {
		t.Fatalf("stop took %s, run %+v", took, coldStop.Run)
	}
	// Exit 0 alone would also follow a Herdr left to the runtime teardown;
	// the supervisor's log shows that the signal reached it.
	var stopLogs controlapi.LogsResult
	h.mustCall(controlapi.MethodSandboxLogs, controlapi.LogsParams{Name: "m7-demo"}, &stopLogs)
	for _, bad := range []string{"cannot be signalled", "ignored stop signal"} {
		if strings.Contains(stopLogs.Stdout+stopLogs.Stderr, bad) {
			t.Fatalf("supervisor log of the stop says %q:\n%s", bad, stopLogs.Stderr)
		}
	}
	var cold sandbox.SandboxInfo
	h.mustCall(controlapi.MethodSandboxStart, controlapi.StartParams{Name: "m7-demo"}, &cold)
	if cold.Agent.NativeSessionID != nativeID || cold.Agent.ObservedAgentState != "RUNNING" || cold.Run.RuntimeID == started.Run.RuntimeID {
		t.Fatalf("cold resume = %+v run %+v", cold.Agent, cold.Run)
	}
	h3 := agentHandle(t, cold)
	if argv0, pid := paneForeground(t, h, cold, h3.PaneID); !strings.HasSuffix(argv0, "smith-fake-agent") || pid != h3.PID {
		t.Fatalf("cold resume pane = %s %d handle %+v", argv0, pid, h3)
	}
	if c6 := counterOf(t, h, cold); c6 < frozen {
		t.Fatalf("counter went backwards across cold resume: %d -> %d", frozen, c6)
	}
	// Exactly one agent process runs: nothing was auto-resumed by Herdr. The
	// bracket keeps pgrep from matching its own command line.
	out, _ := h.exec(cold, "/usr/bin/pgrep", "-c", "-f", "smith-fake-agen[t] run")
	if strings.TrimSpace(out) != "1" {
		t.Fatalf("expected exactly one agent process, pgrep = %q", out)
	}
	_ = ssh.FingerprintSHA256(hostKey)
}
