package authenv

import "testing"

func TestInventoriesNameTheirOwnVariables(t *testing.T) {
	cases := []struct {
		key                    string
		claude, codex, managed bool
	}{
		{"ANTHROPIC_API_KEY", true, false, true},
		{"ANTHROPIC_BASE_URL", true, false, true},
		{"ANTHROPIC_CUSTOM_HEADERS", true, false, true},
		{"CLAUDE_CODE_USE_BEDROCK", true, false, true},
		{"CLAUDE_CODE_OAUTH_TOKEN", true, false, true},
		{"CLAUDE_CONFIG_DIR", true, false, true},
		{"AWS_PROFILE", true, false, true},
		{"NODE_EXTRA_CA_CERTS", true, false, true},
		{"OPENAI_API_KEY", false, true, true},
		{"CODEX_HOME", false, true, true},
		{CodexGatewayKey, false, true, true},
		{"HTTPS_PROXY", true, true, true},
		{"no_proxy", true, true, true},
		{"SSL_CERT_FILE", true, true, true},
		{"PATH", false, false, false},
		{"HOME", false, false, false},
		{"CLAUDE_CODE_ENTRYPOINT", false, false, false},
		{"MY_ANTHROPIC_NOTE", false, false, false},
	}
	for _, c := range cases {
		if Claude(c.key) != c.claude || Codex(c.key) != c.codex || Managed(c.key) != c.managed {
			t.Errorf("%s: claude %v codex %v managed %v, want %v %v %v", c.key, Claude(c.key), Codex(c.key), Managed(c.key), c.claude, c.codex, c.managed)
		}
	}
}
