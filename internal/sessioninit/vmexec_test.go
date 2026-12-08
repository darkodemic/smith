package sessioninit

import (
	"testing"

	"github.com/darkodemic/smith/internal/vmseed"
)

func TestParseVMExecArgs(t *testing.T) {
	cwd, extra, argv, err := parseVMExecArgs([]string{"--cwd", "/workspace", "--env", "A=1", "--env", "B=x=y", "--", "sh", "-c", "--cwd"})
	if err != nil || cwd != "/workspace" || extra["A"] != "1" || extra["B"] != "x=y" || len(argv) != 3 || argv[2] != "--cwd" {
		t.Fatalf("parse = %q %v %q %v", cwd, extra, argv, err)
	}
	for _, bad := range [][]string{{}, {"--"}, {"--env", "novalue", "--", "id"}, {"--bogus", "--", "id"}, {"id"}} {
		if _, _, _, err := parseVMExecArgs(bad); err == nil {
			t.Fatalf("%q must be refused", bad)
		}
	}
}

func TestVMConfigCarriesTheSessionIntoTheWorkloadEnv(t *testing.T) {
	cfg, err := vmConfig(vmseed.Session{SchemaVersion: vmseed.SchemaVersion, SandboxID: "sb", RunID: "r", User: "dev", UID: 1000, GID: 1000,
		Home: "/home/dev", Workspace: "/workspace", Env: map[string]string{"HTTPS_PROXY": "http://10.0.2.2:3128", "SMITH_SANDBOX_ID": "sb"}})
	if err != nil {
		t.Fatal(err)
	}
	env := map[string]bool{}
	for _, kv := range cfg.WorkloadEnv(map[string]string{"EXTRA": "1"}) {
		env[kv] = true
	}
	for _, want := range []string{"HOME=/home/dev", "USER=dev", "HTTPS_PROXY=http://10.0.2.2:3128", "SMITH_SANDBOX_ID=sb", "EXTRA=1", "GIT_TERMINAL_PROMPT=0"} {
		if !env[want] {
			t.Fatalf("workload env lacks %s: %v", want, env)
		}
	}
	if cfg.SSHD.Port != vmseed.SSHPort {
		t.Fatalf("sshd port = %d", cfg.SSHD.Port)
	}
}

// TestVMConfigRunsTheSessionsTerminal (ADR-0038 D9): the guest supervisor
// runs the terminal server the session document names, Herdr TUI when it
// names none, and refuses a name it does not know.
func TestVMConfigRunsTheSessionsTerminal(t *testing.T) {
	session := vmseed.Session{SchemaVersion: vmseed.SchemaVersion, SandboxID: "sb", RunID: "r", User: "dev", UID: 1000, GID: 1000,
		Home: "/home/dev", Workspace: "/workspace"}
	cfg, err := vmConfig(session)
	if err != nil || cfg.Herdr == nil || !cfg.Herdr.Enabled || cfg.HerdrCore != nil {
		t.Fatalf("no terminal named = %+v %+v, %v", cfg.Herdr, cfg.HerdrCore, err)
	}
	session.Terminal = TerminalHerdrCore
	cfg, err = vmConfig(session)
	if err != nil || cfg.Herdr != nil || cfg.HerdrCore == nil || !cfg.HerdrCore.Enabled ||
		cfg.HerdrCore.SocketPath != "/home/dev/"+DefaultHerdrCoreSocket || cfg.HerdrCore.Binary != DefaultHerdrCoreBinary {
		t.Fatalf("herdr-core named = %+v %+v, %v", cfg.Herdr, cfg.HerdrCore, err)
	}
	session.Terminal = "tmux"
	if _, err := vmConfig(session); err == nil {
		t.Fatal("an unknown terminal must stop the guest session")
	}
}
