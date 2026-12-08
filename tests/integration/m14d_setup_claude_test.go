//go:build integration

package integration

import (
	"strconv"
	"strings"
	"testing"

	"github.com/darkodemic/smith/internal/agentsetup"
	"github.com/darkodemic/smith/internal/auth"
	"github.com/darkodemic/smith/internal/controlapi"
	"github.com/darkodemic/smith/internal/project"
	"github.com/darkodemic/smith/internal/sandbox"
)

// TestIntegrationM14dSetupReachesTheRealClaude drives ADR-0025 D5 against
// the pinned Claude Code in the interactive image: the launch carries the
// setup's flags, the user instructions file imports the setup's
// instructions, the settings keys and the hook command land in the user
// settings with the sandbox home, a setup secret reaches the agent's
// environment and not the container's, and a new revision updates the
// settings of the running sandbox.
func TestIntegrationM14dSetupReachesTheRealClaude(t *testing.T) {
	h := newHarnessWith(t, harnessOptions{interactive: true})
	const token = "FAKE-OAUTH-TOKEN-m14d"
	var view auth.View
	h.mustCall(controlapi.MethodAuthAdd, controlapi.AuthAddParams{Alias: "claude-work", Kind: auth.TypeClaudeSubscription, Secret: token}, &view)
	var pv map[string]any
	h.mustCall(controlapi.MethodProjectAdd, controlapi.ProjectAddParams{Name: "setup-demo"}, &pv)
	var granted project.GrantResult
	h.mustCall(controlapi.MethodProjectAuthAllow, controlapi.ProjectGrantParams{Name: "setup-demo", Alias: "claude-work"}, &granted)

	home := t.TempDir()
	writeFixture(t, home, ".agents/AGENTS.md", "MARKER_SHARED_RULES\n")
	writeFixture(t, home, ".claude/CLAUDE.md", "@~/.agents/AGENTS.md\nMARKER_INSTRUCTIONS\n")
	writeFixture(t, home, ".claude/skills/demo/SKILL.md", "---\nname: demo\ndescription: integration skill\n---\n")
	writeFixture(t, home, ".claude/hooks/state.sh", "#!/bin/sh\n")
	writeFixture(t, home, ".claude/settings.json", `{"model":"claude-opus-5-5","env":{"ANTHROPIC_API_KEY":"sk-FIXTURE-SECRET"},"hooks":{"SessionStart":[{"hooks":[{"type":"command","command":"bash '`+home+`/.claude/hooks/state.sh'"}]}]}}`)
	writeFixture(t, home, ".config/smith/setups/personal.mcp.json", `{"mcpServers":{"remote":{"type":"http","url":"http://127.0.0.1:9/mcp","headers":{"Authorization":"Bearer ${SPIKE_TOKEN}"}}}}`)
	m := &agentsetup.Manifest{SchemaVersion: 1, Kind: agentsetup.KindSetup, Name: "personal", Mode: agentsetup.ModeSync,
		Include: []string{"~/.agents", "~/.claude/hooks"},
		Claude: &agentsetup.ClaudeInput{Instructions: "~/.claude/CLAUDE.md", Skills: []string{"~/.claude/skills"},
			SettingsKeys: []string{"model", "hooks"}},
		MCP:     "~/.config/smith/setups/personal.mcp.json",
		Secrets: []string{"SPIKE_TOKEN"}}
	if err := m.Validate(); err != nil {
		t.Fatal(err)
	}
	publishSetup(t, h, home, m)
	var secret agentsetup.SecretState
	h.mustCall(controlapi.MethodSetupSecretSet, controlapi.SetupSecretParams{Setup: "personal", Name: "SPIKE_TOKEN", Value: "tok-m14d-VALUE"}, &secret)

	var created, started sandbox.SandboxInfo
	h.mustCall(controlapi.MethodSandboxCreate, sandbox.CreateRequest{Name: "m14d-demo", Adapter: "claude", Project: "setup-demo", Setup: "personal"}, &created)
	h.mustCall(controlapi.MethodSandboxStart, controlapi.StartParams{Name: "m14d-demo"}, &started)

	handle := agentHandle(t, started)
	pid := strconv.Itoa(handle.PID)
	cmdline, _ := h.exec(started, "/bin/sh", "-c", "tr '\\0' ' ' < /proc/"+pid+"/cmdline")
	for _, want := range []string{"--add-dir /opt/smith/setup/claude", "--mcp-config /opt/smith/setup/mcp.json"} {
		if !strings.Contains(cmdline, want) {
			t.Fatalf("agent cmdline lacks %q: %s", want, cmdline)
		}
	}
	if strings.Contains(cmdline, "tok-m14d") {
		t.Fatal("a setup secret is in the command line")
	}
	environ, _ := h.exec(started, "/bin/sh", "-c", "tr '\\0' '\\n' < /proc/"+pid+"/environ")
	if !strings.Contains(environ, "SPIKE_TOKEN=tok-m14d-VALUE") {
		t.Fatal("the setup secret is missing from the agent's environment")
	}
	if container, _ := h.exec(started, "/bin/sh", "-c", "tr '\\0' '\\n' < /proc/1/environ"); strings.Contains(container, "tok-m14d") {
		t.Fatal("a setup secret is in the container environment")
	}

	cfgRoot := "/home/dev/.smith/claude"
	md, code := h.exec(started, "/bin/cat", cfgRoot+"/CLAUDE.md")
	if code != 0 || !strings.Contains(md, "@/opt/smith/setup/claude/CLAUDE.md") {
		t.Fatalf("user instructions = %q (%d)", md, code)
	}
	if out, _ := h.exec(started, "/bin/cat", "/opt/smith/setup/claude/CLAUDE.md", "/home/dev/.agents/AGENTS.md"); !strings.Contains(out, "MARKER_INSTRUCTIONS") || !strings.Contains(out, "MARKER_SHARED_RULES") {
		t.Fatalf("instructions and the shared rules they import = %q", out)
	}
	settings, code := h.exec(started, "/bin/cat", cfgRoot+"/settings.json")
	if code != 0 || !strings.Contains(settings, `"model": "claude-opus-5-5"`) || !strings.Contains(settings, "bash '/home/dev/.claude/hooks/state.sh'") ||
		strings.Contains(settings, "FIXTURE-SECRET") || strings.Contains(settings, home) {
		t.Fatalf("user settings = %q (%d)", settings, code)
	}

	// A new revision changes a settings key: the running sandbox gets it at
	// once.
	writeFixture(t, home, ".claude/settings.json", `{"model":"claude-sonnet-5-5","hooks":{"SessionStart":[{"hooks":[{"type":"command","command":"bash '`+home+`/.claude/hooks/state.sh'"}]}]}}`)
	publishSetup(t, h, home, m)
	settings, _ = h.exec(started, "/bin/cat", cfgRoot+"/settings.json")
	if !strings.Contains(settings, `"model": "claude-sonnet-5-5"`) {
		t.Fatalf("settings after a new revision = %q", settings)
	}
}
