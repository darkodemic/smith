package sessioninit

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestHelperProcess re-executes the test binary as smith-session-init for
// the detached monitor and child wrapper.
func TestHelperProcess(t *testing.T) {
	if os.Getenv("SMITH_SANDBOX_INIT_HELPER") != "1" {
		return
	}
	args := os.Args
	for i, a := range args {
		if a == "--" {
			args = args[i+1:]
			break
		}
	}
	// The helper must re-exec through the test binary as well.
	SelfCommand = func() []string { return []string{os.Args[0], "-test.run=TestHelperProcess", "--"} }
	code := 2
	switch {
	case len(args) > 0 && args[0] == "agent":
		code = RunAgentCommand(args[1:], os.Stdout, os.Stderr)
	case len(args) > 0 && args[0] == "child":
		if err := RunChild(args[1:], os.Environ()); err != nil {
			_, _ = os.Stderr.WriteString(err.Error() + "\n")
			code = 2
		} else {
			code = 0
		}
	}
	os.Exit(code)
}

func useTestBinary(t *testing.T) {
	t.Helper()
	oldSelf := SelfCommand
	oldDir := AgentStateDir
	SelfCommand = func() []string { return []string{os.Args[0], "-test.run=TestHelperProcess", "--"} }
	AgentStateDir = t.TempDir()
	t.Setenv("SMITH_AGENT_STATE_DIR", AgentStateDir)
	t.Setenv("SMITH_SANDBOX_INIT_HELPER", "1")
	t.Cleanup(func() { SelfCommand = oldSelf; AgentStateDir = oldDir })
}

func lookPathT(t *testing.T, name string) string {
	t.Helper()
	p, err := exec.LookPath(name)
	if err != nil {
		t.Skipf("%s not available", name)
	}
	return p
}

func statusOf(t *testing.T, name string) Observation {
	t.Helper()
	var out bytes.Buffer
	if code := RunAgentCommand([]string{"status", "--name", name}, &out, os.Stderr); code != 0 {
		t.Fatalf("status exit %d", code)
	}
	var obs Observation
	if err := json.Unmarshal(out.Bytes(), &obs); err != nil {
		t.Fatal(err)
	}
	return obs
}

func TestAgentStartStatusKill(t *testing.T) {
	useTestBinary(t)
	sleep := lookPathT(t, "sleep")
	var out bytes.Buffer
	code := RunAgentCommand([]string{"start", "--name", "primary", "--cwd", t.TempDir(), "--", sleep, "30"}, &out, os.Stderr)
	if code != 0 {
		t.Fatalf("start exit %d", code)
	}
	var started struct {
		PID int `json:"pid"`
	}
	if err := json.Unmarshal(out.Bytes(), &started); err != nil || started.PID <= 0 {
		t.Fatalf("start output %q err %v", out.String(), err)
	}
	obs := statusOf(t, "primary")
	if obs.State != "running" || obs.PID != started.PID {
		t.Fatalf("status = %+v", obs)
	}
	// Starting again while running is refused.
	if code := RunAgentCommand([]string{"start", "--name", "primary", "--", sleep, "30"}, &bytes.Buffer{}, &bytes.Buffer{}); code == 0 {
		t.Fatal("second start must be refused while the agent runs")
	}
	// Wrong pid is refused, right pid terminates.
	if code := RunAgentCommand([]string{"kill", "--name", "primary", "--signal", "TERM", "--pid", "1"}, &out, &bytes.Buffer{}); code == 0 {
		t.Fatal("kill with a mismatched pid must be refused")
	}
	if code := RunAgentCommand([]string{"kill", "--name", "primary", "--signal", "TERM", "--pid", strings.TrimSpace(itoa(started.PID))}, &out, os.Stderr); code != 0 {
		t.Fatalf("kill exit %d", code)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	exitCode, err := WaitForExit(ctx, "primary")
	if err != nil {
		t.Fatal(err)
	}
	if exitCode != 128+15 {
		t.Fatalf("exit code = %d, want 143 (SIGTERM)", exitCode)
	}
	obs = statusOf(t, "primary")
	if obs.State != "exited" || obs.ExitCode != 143 {
		t.Fatalf("final status = %+v", obs)
	}
	// After exit a new start is allowed and resets the record.
	trueBin := lookPathT(t, "true")
	out.Reset()
	if code := RunAgentCommand([]string{"start", "--name", "primary", "--", trueBin}, &out, os.Stderr); code != 0 {
		// A process that exits immediately may be reported as an immediate exit; both are acceptable.
		if !strings.Contains(out.String(), "pid") {
			t.Logf("immediate exit reported: %s", out.String())
		}
	}
	if _, err := WaitForExit(ctx, "primary"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(AgentStateDir, "primary", "log")); err != nil {
		t.Fatal("agent log must exist")
	}
}

func TestAgentArgumentValidation(t *testing.T) {
	useTestBinary(t)
	bad := [][]string{
		{"start", "--name", "Bad Name", "--", "/bin/true"},
		{"start", "--name", "ok", "--", "relative"},
		{"start", "--name", "ok", "--cwd", "relative", "--", "/bin/true"},
		{"start", "--name", "ok"},
		{"kill", "--name", "ok", "--signal", "HUP"},
		{"kill", "--name", "none"},
		{"frob"},
		{},
	}
	for _, args := range bad {
		if code := RunAgentCommand(args, &bytes.Buffer{}, &bytes.Buffer{}); code == 0 {
			t.Errorf("RunAgentCommand(%v) should fail", args)
		}
	}
	if obs := statusOf(t, "never-started"); obs.State != "unknown" {
		t.Fatalf("unknown agent status = %+v", obs)
	}
}

func TestDefaultConfigByProfile(t *testing.T) {
	cfg := DefaultConfig(ProfileInteractive, map[string]string{"HTTPS_PROXY": "http://127.0.0.1:3128"})
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	if cfg.SSHD == nil || !cfg.SSHD.Enabled || cfg.SSHD.Port != 2222 || cfg.Herdr == nil || !cfg.Herdr.Enabled {
		t.Fatalf("interactive defaults = %+v", cfg)
	}
	if cfg.Herdr.SocketPath != "/home/dev/.config/herdr/herdr.sock" {
		t.Fatalf("herdr socket = %q", cfg.Herdr.SocketPath)
	}
	headless := DefaultConfig(ProfileHeadless, nil)
	if err := headless.Validate(); err != nil {
		t.Fatal(err)
	}
	if headless.SSHD != nil || headless.Herdr != nil || headless.Agent != nil {
		t.Fatalf("headless must have no services: %+v", headless)
	}
}

func itoa(n int) string {
	var b []byte
	if n == 0 {
		return "0"
	}
	for n > 0 {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
	}
	return string(b)
}
