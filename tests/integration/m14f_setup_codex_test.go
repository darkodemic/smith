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

// TestIntegrationM14fSetupReachesTheRealCodex drives ADR-0025 D11 against
// the pinned Codex in the interactive image: the setup's MCP servers arrive
// as -c overrides that Codex itself parses, the global AGENTS.md is a link
// into the mount, the shared skills are where Codex looks for them, and a
// setup secret is in the agent's environment only. The launch is managed
// (ADR-0032 D3): the key of the openai-responses route is in the agent's
// environment as SMITH_OPENAI_KEY, and the route's provider and model are
// in argv without it.
func TestIntegrationM14fSetupReachesTheRealCodex(t *testing.T) {
	h := newHarnessWith(t, harnessOptions{interactive: true})
	var view auth.View
	h.mustCall(controlapi.MethodAuthAdd, controlapi.AuthAddParams{Alias: "codex-work", Kind: auth.KindOpenAIGateway, Secret: "sk-FAKE-m14f",
		BaseURL: "https://api.openai.com/v1", Models: map[string]string{"primary": "gpt-5.4"}}, &view)
	var pv map[string]any
	h.mustCall(controlapi.MethodProjectAdd, controlapi.ProjectAddParams{Name: "codex-demo"}, &pv)
	var granted project.GrantResult
	h.mustCall(controlapi.MethodProjectAuthAllow, controlapi.ProjectGrantParams{Name: "codex-demo", Alias: "codex-work"}, &granted)
	home := t.TempDir()
	writeFixture(t, home, ".agents/AGENTS.md", "MARKER_CODEX_RULES\n")
	writeFixture(t, home, ".agents/skills/demo/SKILL.md", "---\nname: demo\ndescription: integration skill\n---\n")
	writeFixture(t, home, ".config/smith/setups/codex.mcp.json", `{"mcpServers":{"remote":{"type":"http","url":"http://127.0.0.1:9/mcp","headers":{"Authorization":"Bearer ${REMOTE_TOKEN}"}}}}`)
	m := &agentsetup.Manifest{SchemaVersion: 1, Kind: agentsetup.KindSetup, Name: "codexsetup", Mode: agentsetup.ModeSync,
		Include: []string{"~/.agents"}, MCP: "~/.config/smith/setups/codex.mcp.json",
		Codex: &agentsetup.CodexInput{Instructions: "~/.agents/AGENTS.md"}, Secrets: []string{"REMOTE_TOKEN"}}
	if err := m.Validate(); err != nil {
		t.Fatal(err)
	}
	publishSetup(t, h, home, m)
	var secret agentsetup.SecretState
	h.mustCall(controlapi.MethodSetupSecretSet, controlapi.SetupSecretParams{Setup: "codexsetup", Name: "REMOTE_TOKEN", Value: "tok-m14f-VALUE"}, &secret)

	// Without a login Codex records no conversation. That is a running
	// agent whose conversation is collected later (T-0034), so the start
	// needs nothing in place of a first prompt.
	var created, started sandbox.SandboxInfo
	h.mustCall(controlapi.MethodSandboxCreate, sandbox.CreateRequest{Name: "m14f-demo", Adapter: "codex", Project: "codex-demo", Setup: "codexsetup"}, &created)
	h.mustCall(controlapi.MethodSandboxStart, controlapi.StartParams{Name: "m14f-demo"}, &started)

	handle := agentHandle(t, started)
	pid := strconv.Itoa(handle.PID)
	cmdline, _ := h.exec(started, "/bin/sh", "-c", "tr '\\0' ' ' < /proc/"+pid+"/cmdline")
	if !strings.Contains(cmdline, `mcp_servers.remote.bearer_token_env_var="REMOTE_TOKEN"`) || strings.Contains(cmdline, "tok-m14f") {
		t.Fatalf("codex cmdline = %s", cmdline)
	}
	for _, want := range []string{`model_provider="smith"`, `model_providers.smith.base_url="https://api.openai.com/v1"`, `model_providers.smith.env_key="SMITH_OPENAI_KEY"`, "--model gpt-5.4"} {
		if !strings.Contains(cmdline, want) {
			t.Fatalf("codex cmdline lacks %q: %s", want, cmdline)
		}
	}
	if strings.Contains(cmdline, "sk-FAKE") {
		t.Fatalf("the route's key is in argv: %s", cmdline)
	}
	environ, _ := h.exec(started, "/bin/sh", "-c", "tr '\\0' '\\n' < /proc/"+pid+"/environ")
	if !strings.Contains(environ, "REMOTE_TOKEN=tok-m14f-VALUE") {
		t.Fatal("the setup secret is missing from Codex's environment")
	}
	if !strings.Contains(environ, "SMITH_OPENAI_KEY=sk-FAKE-m14f") || strings.Contains(environ, "OPENAI_API_KEY=") {
		t.Fatal("the route's key must reach Codex as SMITH_OPENAI_KEY and nothing else")
	}
	// Codex parses the same overrides itself.
	args, _ := agentsetup.CodexMCPOverrides(map[string]map[string]any{"remote": {"type": "http", "url": "http://127.0.0.1:9/mcp",
		"headers": map[string]any{"Authorization": "Bearer ${REMOTE_TOKEN}"}}})
	argv := append(append([]string{"/usr/local/bin/codex"}, args...), "mcp", "get", "remote")
	if out, code := h.exec(started, argv...); code != 0 || !strings.Contains(out, "http://127.0.0.1:9/mcp") || !strings.Contains(out, "REMOTE_TOKEN") {
		t.Fatalf("codex mcp get = %d %q", code, out)
	}
	if out, code := h.exec(started, "/bin/sh", "-c", "readlink /home/dev/.codex/AGENTS.md && cat /home/dev/.codex/AGENTS.md"); code != 0 ||
		!strings.HasPrefix(out, agentsetup.MountPath+"/codex/AGENTS.md\n") || !strings.Contains(out, "MARKER_CODEX_RULES") {
		t.Fatalf("codex AGENTS.md = %d %q", code, out)
	}
	if out, code := h.exec(started, "/bin/cat", "/home/dev/.agents/skills/demo/SKILL.md"); code != 0 || !strings.Contains(out, "name: demo") {
		t.Fatalf("shared skill = %d %q", code, out)
	}
}
