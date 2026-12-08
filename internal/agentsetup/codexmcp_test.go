package agentsetup

import (
	"strings"
	"testing"
)

func TestCodexMCPOverridesNeverPutASecretInArgv(t *testing.T) {
	servers := map[string]map[string]any{
		"atlassian": {"type": "http", "url": "https://mcp.example/v2/mcp", "headers": map[string]any{"Authorization": "Bearer ${ATLASSIAN_TOKEN}", "X-Team": "core"}},
		"grafana":   {"type": "http", "url": "https://g.example/mcp", "headers": map[string]any{"X-Api-Key": "${GRAFANA_KEY}"}},
		"local":     {"command": "/home/dev/.claude/hooks/run.sh", "args": []any{"--fast", "x y"}, "env": map[string]any{"LOCAL_TOKEN": "${LOCAL_TOKEN}", "MODE": "quiet"}},
		"renamed":   {"command": "tool", "env": map[string]any{"TOKEN": "${OTHER}"}},
		"old":       {"type": "sse", "url": "https://s.example/sse"},
		"varurl":    {"type": "http", "url": "https://${HOST}/mcp"},
	}
	args, skipped := CodexMCPOverrides(servers)
	joined := strings.Join(args, "\n")
	for _, want := range []string{
		`mcp_servers.atlassian.url="https://mcp.example/v2/mcp"`,
		`mcp_servers.atlassian.bearer_token_env_var="ATLASSIAN_TOKEN"`,
		`mcp_servers.atlassian.http_headers={ X-Team = "core" }`,
		`mcp_servers.grafana.env_http_headers={ X-Api-Key = "GRAFANA_KEY" }`,
		`mcp_servers.local.command="/home/dev/.claude/hooks/run.sh"`,
		`mcp_servers.local.args=["--fast", "x y"]`,
		`mcp_servers.local.env_vars=["LOCAL_TOKEN"]`,
		`mcp_servers.local.env={ MODE = "quiet" }`,
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing %s in\n%s", want, joined)
		}
	}
	if strings.Contains(joined, "${") || strings.Contains(joined, "renamed") || strings.Contains(joined, "old") || strings.Contains(joined, "varurl") {
		t.Fatalf("an untranslatable server or a variable reached argv:\n%s", joined)
	}
	for i := 0; i < len(args); i += 2 {
		if args[i] != "-c" {
			t.Fatalf("argv is not -c pairs: %q", args)
		}
	}
	if s := strings.Join(skipped, "\n"); !strings.Contains(s, "renamed: env TOKEN") || !strings.Contains(s, "old: Codex has no SSE") || !strings.Contains(s, "varurl: the URL holds a variable") {
		t.Fatalf("skipped = %q", skipped)
	}
}
