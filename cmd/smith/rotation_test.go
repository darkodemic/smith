package main

import (
	"strings"
	"testing"
)

// The flow of ADR-0026 D8 from the CLI: logins granted to a project rotate
// only once the project turns rotation on (which prints the risk warning),
// the project and a single sandbox can change that, and a login can stay
// out of every pool.
func TestRotationIsSetPerProjectSandboxAndLogin(t *testing.T) {
	h := newCLIHarness(t)
	installFakeClaude(t)
	add := func(alias, account string) {
		t.Helper()
		t.Setenv("FAKE_CLAUDE_ACCESS", "access-"+alias)
		t.Setenv("FAKE_CLAUDE_ACCOUNT", account)
		h.anthropic.register("access-"+alias, account)
		h.mustRun("auth", "add", alias)
	}
	add("personal", "acc-p")
	add("second", "acc-s")
	h.mustRun("project", "add", "app")
	h.mustRun("project", "auth", "allow", "app", "personal")
	h.mustRun("project", "auth", "allow", "app", "second")
	show := func() string { t.Helper(); return h.mustRun("project", "show", "app") }
	if out := show(); !strings.Contains(out, "rotation:         off") || strings.Contains(out, "rotation pool") {
		t.Fatalf("rotation is off by default:\n%s", out)
	}
	if _, errOut, code := h.run("project", "set", "app", "--rotation", "on"); code != 0 || !strings.Contains(errOut, "gray zone of Anthropic's terms of use") || !strings.Contains(errOut, "at your own risk") {
		t.Fatalf("turning rotation on warns: %d %s", code, errOut)
	}
	if out := show(); !strings.Contains(out, "on (strategy best, automatic continue on)") || !strings.Contains(out, "personal, second") {
		t.Fatalf("rotation turned on:\n%s", out)
	}
	h.mustRun("project", "set", "app", "--rotation-strategy", "consume-first", "--auto-continue", "off")
	if out := show(); !strings.Contains(out, "on (strategy consume-first, automatic continue off)") {
		t.Fatalf("strategy and continue:\n%s", out)
	}
	h.mustRun("project", "set", "app", "--unset", "rotation-strategy", "--unset", "auto-continue")
	if out := show(); !strings.Contains(out, "on (strategy best, automatic continue on)") {
		t.Fatalf("after --unset:\n%s", out)
	}
	// A login out of rotation leaves the pool but keeps its grant.
	h.mustRun("auth", "set", "second", "--rotation", "off")
	if out := show(); !strings.Contains(out, "personal (one login: nowhere to rotate to)") || !strings.Contains(out, "second") {
		t.Fatalf("second out of rotation:\n%s", out)
	}
	if out := h.mustRun("auth", "inspect", "second"); !strings.Contains(out, "off: rotation never moves an agent onto this login") {
		t.Fatalf("auth inspect:\n%s", out)
	}
	h.mustRun("auth", "set", "second", "--rotation", "on")
	h.mustRun("project", "set", "app", "--rotation", "off")
	if out := show(); !strings.Contains(out, "rotation:         off") || strings.Contains(out, "rotation pool") {
		t.Fatalf("rotation off:\n%s", out)
	}

	// A sandbox sets itself apart, both ways.
	h.mustRun("create", "app-long", "--project", "app", "--agent", "claude", "--rotation", "on")
	if out := h.mustRun("inspect", "app-long"); !strings.Contains(out, "on (this sandbox's setting)") {
		t.Fatalf("created with --rotation on:\n%s", out)
	}
	if _, errOut, code := h.run("agent", "rotation", "app-long", "project"); code != 0 || !strings.Contains(errOut, "rotation off (the project's setting)") {
		t.Fatalf("back to the project's: %d %s", code, errOut)
	}
	if _, errOut, code := h.run("agent", "rotation", "app-long", "on"); code != 0 || !strings.Contains(errOut, "rotation on (this sandbox's setting)") || !strings.Contains(errOut, "at your own risk") {
		t.Fatalf("on again: %d %s", code, errOut)
	}
	for _, bad := range [][]string{
		{"project", "set", "app", "--rotation", "maybe"},
		{"project", "set", "app", "--rotation-strategy", "fastest"},
		{"project", "set", "app", "--rotation", "on", "--unset", "rotation"},
		{"agent", "rotation", "app-long", "sometimes"},
		{"create", "app-x", "--project", "app", "--agent", "claude", "--rotation", "project"},
		{"auth", "set", "personal", "--rotation", "yes"},
		{"auth", "set", "personal", "--rotation", "off", "--git-name", "A", "--git-email", "a@example.com"},
		{"create", "loose", "--agent", "claude", "--rotation", "on"},
	} {
		if _, _, code := h.run(bad...); code == 0 {
			t.Fatalf("%v was accepted", bad)
		}
	}
	// Only a login rotates.
	h.mustRunStdin("sk-ant-oat01-FAKE\n", "auth", "add", "ci", "--credential", "setup-token", "--secret-stdin")
	if _, errOut, code := h.run("auth", "set", "ci", "--rotation", "off"); code == 0 || !strings.Contains(errOut, "only logins rotate") {
		t.Fatalf("setup-token rotation: %d %s", code, errOut)
	}
}
