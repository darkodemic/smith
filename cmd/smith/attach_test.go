package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/darkodemic/smith/internal/ops"
)

func TestChooseAttach(t *testing.T) {
	cases := []struct {
		local, remote, onMismatch string
		forceSSH                  bool
		want                      attachMode
		wantErr                   bool
	}{
		{"0.8.2", "0.8.2", "ssh-fallback", false, attachNative, false},
		{"0.8.2", "0.8.2", "ssh-fallback", true, attachSSH, false},
		{"", "0.8.2", "ssh-fallback", false, attachSSH, false},
		{"0.8.2", "", "ssh-fallback", false, attachSSH, false},
		{"0.8.1", "0.8.2", "ssh-fallback", false, attachSSH, false},
		{"0.8.1", "0.8.2", "fail", false, "", true},
		// From Herdr 0.9.0 different versions attach natively (ADR-0027 D1).
		{"0.9.5", "0.9.3", "fail", false, attachNative, false},
		{"0.9.3", "0.9.5", "ssh-fallback", false, attachNative, false},
		{"0.9.5", "0.8.2", "ssh-fallback", false, attachSSH, false},
		{"0.9.5", "0.8.2", "fail", false, "", true},
	}
	for _, c := range cases {
		mode, reason, err := chooseAttach(c.local, c.remote, c.onMismatch, attachOptions{ForceSSH: c.forceSSH})
		if (err != nil) != c.wantErr || mode != c.want {
			t.Errorf("chooseAttach(%q,%q,%q,%v) = %q %q %v", c.local, c.remote, c.onMismatch, c.forceSSH, mode, reason, err)
		}
		if err != nil && ops.CategoryOf(err) != ops.CategoryPrecondition {
			t.Errorf("mismatch failure must be precondition_failed: %v", err)
		}
		if mode == attachSSH && !c.forceSSH && reason == "" {
			t.Errorf("ssh fallback must explain itself: %+v", c)
		}
	}
	if got := strings.Join(sshHerdrArgv("/usr/bin/ssh", "/h/.ssh/smith.conf", "smith-demo"), " "); got != "/usr/bin/ssh -F /h/.ssh/smith.conf -tt -- smith-demo /usr/local/bin/herdr" {
		t.Fatalf("ssh argv = %s", got)
	}
	if got := strings.Join(herdrRemoteArgv("/usr/local/bin/herdr", "smith-demo"), " "); got != "/usr/local/bin/herdr --remote smith-demo" {
		t.Fatalf("herdr argv = %s", got)
	}
	// A herdr-core sandbox (ADR-0038 D8): the agent's terminal while the
	// agent runs, herdr-core's own picker otherwise.
	if got := strings.Join(sshHerdrCoreArgv("/usr/bin/ssh", "/h/.ssh/smith.conf", "smith-demo", true), " "); got != "/usr/bin/ssh -F /h/.ssh/smith.conf -tt -- smith-demo /usr/local/bin/herdr-core attach primary" {
		t.Fatalf("herdr-core argv with a running agent = %s", got)
	}
	if got := strings.Join(sshHerdrCoreArgv("/usr/bin/ssh", "/h/.ssh/smith.conf", "smith-demo", false), " "); got != "/usr/bin/ssh -F /h/.ssh/smith.conf -tt -- smith-demo /usr/local/bin/herdr-core" {
		t.Fatalf("herdr-core argv without an agent = %s", got)
	}
}

// TestChooseAttachInsideALocalHerdrPane covers the operator whose terminal
// is itself a Herdr pane: the native client would be a Herdr inside Herdr,
// which Herdr refuses by default, so the SSH UI is chosen and the reason
// names the knob; an operator who enabled nesting, or insists, gets native.
func TestChooseAttachInsideALocalHerdrPane(t *testing.T) {
	inside := attachOptions{InsideHerdr: true}
	mode, reason, err := chooseAttach("0.8.2", "0.8.2", "ssh-fallback", inside)
	if err != nil || mode != attachSSH || !strings.Contains(reason, "allow_nested") || !strings.Contains(reason, "--native") {
		t.Fatalf("inside herdr = %q %q %v", mode, reason, err)
	}
	allowed := attachOptions{InsideHerdr: true, NestedAllowed: true}
	if mode, _, err := chooseAttach("0.8.2", "0.8.2", "ssh-fallback", allowed); err != nil || mode != attachNative {
		t.Fatalf("nesting allowed = %q %v", mode, err)
	}
	insist := attachOptions{InsideHerdr: true, ForceNative: true}
	if mode, _, err := chooseAttach("0.8.2", "0.8.2", "ssh-fallback", insist); err != nil || mode != attachNative {
		t.Fatalf("--native = %q %v", mode, err)
	}
	// --ssh still wins over everything, and a version mismatch still applies
	// once nesting is allowed.
	if mode, _, _ := chooseAttach("0.8.2", "0.8.2", "ssh-fallback", attachOptions{ForceSSH: true, NestedAllowed: true}); mode != attachSSH {
		t.Fatalf("--ssh = %q", mode)
	}
	if mode, _, _ := chooseAttach("0.8.1", "0.8.2", "ssh-fallback", allowed); mode != attachSSH {
		t.Fatalf("mismatch inside herdr = %q", mode)
	}
}

func TestHerdrAllowsNestedReadsOnlyTheExperimentalKey(t *testing.T) {
	cases := map[string]bool{
		"": false,
		"[experimental]\n# allow_nested = false\n":    false,
		"[experimental]\nallow_nested = false\n":      false,
		"[experimental]\nallow_nested = true\n":       true,
		"[experimental]\n  allow_nested=true # yes\n": true,
		// The same key in another table is not the knob.
		"[ui]\nallow_nested = true\n":                                                   false,
		"[ui]\nallow_nested = true\n[experimental]\nallow_nested = false\n":             false,
		"onboarding = false\n[experimental]\nkitty = true\nallow_nested = true\n[ui]\n": true,
	}
	for cfg, want := range cases {
		if got := herdrAllowsNested(cfg); got != want {
			t.Errorf("%q: got %v, want %v", cfg, got, want)
		}
	}
}

// TestHerdrNestingFollowsHerdrsOwnConfigResolution: outside a pane nothing
// is read; inside, HERDR_CONFIG_PATH wins, then XDG_CONFIG_HOME.
func TestHerdrNestingFollowsHerdrsOwnConfigResolution(t *testing.T) {
	t.Setenv("HERDR_ENV", "")
	if inside, _ := herdrNesting(); inside {
		t.Fatal("no HERDR_ENV means not inside a pane")
	}
	t.Setenv("HERDR_ENV", "1")
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	t.Setenv("HERDR_CONFIG_PATH", "")
	if inside, allowed := herdrNesting(); !inside || allowed {
		t.Fatalf("missing config = %v %v; the default is no nesting", inside, allowed)
	}
	if err := os.MkdirAll(filepath.Join(dir, "herdr"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "herdr", "config.toml"), []byte("[experimental]\nallow_nested = true\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if inside, allowed := herdrNesting(); !inside || !allowed {
		t.Fatalf("xdg config = %v %v", inside, allowed)
	}
	explicit := filepath.Join(dir, "elsewhere.toml")
	if err := os.WriteFile(explicit, []byte("[experimental]\nallow_nested = false\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HERDR_CONFIG_PATH", explicit)
	if _, allowed := herdrNesting(); allowed {
		t.Fatal("HERDR_CONFIG_PATH must take precedence")
	}
}

// TestHerdrMismatchRemedyNamesTheOldSide checks that a refused native attach
// points at the side that is too old: an old sandbox image is moved with
// smith upgrade, an old client is updated on the host.
func TestHerdrMismatchRemedyNamesTheOldSide(t *testing.T) {
	_, _, err := chooseAttach("0.9.5", "0.8.2", "fail", attachOptions{})
	if err == nil || !strings.Contains(ops.Coerce(err).Remediation, "smith upgrade") {
		t.Fatalf("old sandbox: %v / %q", err, ops.Coerce(err).Remediation)
	}
	_, _, err = chooseAttach("0.8.2", "0.9.5", "fail", attachOptions{})
	if err == nil || !strings.Contains(ops.Coerce(err).Remediation, "herdr update") {
		t.Fatalf("old client: %v / %q", err, ops.Coerce(err).Remediation)
	}
}
