package redact

import (
	"strings"
	"testing"
)

func TestSecretsRedactsKnownShapes(t *testing.T) {
	cases := map[string]string{
		"Authorization: Bearer abcdefghijklmnopqrstuvwxyz0123":                        "Authorization: [REDACTED]",
		"key sk-abcdefghijklmnopqrstuvwxyz used":                                      "key [REDACTED] used",
		"ghp_abcdefghijklmnopqrstuvwxyz0123456789":                                    "[REDACTED]",
		"AKIAABCDEFGHIJKLMNOP":                                                        "[REDACTED]",
		"api_key=supersecretvalue":                                                    "api_key=[REDACTED]",
		`"password": "hunter22"`:                                                      `"password": "[REDACTED]"`,
		"-----BEGIN OPENSSH PRIVATE KEY-----\nabc\n-----END OPENSSH PRIVATE KEY-----": "[REDACTED]",
	}
	for in, want := range cases {
		if got := Secrets(in); got != want {
			t.Errorf("Secrets(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestSecretsLeavesOrdinaryTextAlone(t *testing.T) {
	in := "sandbox demo started run 42 with image smith-runtime:ubuntu-26.04-v1"
	if got := Secrets(in); got != in {
		t.Fatalf("Secrets changed ordinary text: %q", got)
	}
}

func TestTerminalStripsEscapesAndControls(t *testing.T) {
	in := "ok\x1b[31mred\x1b[0m\x1b]0;title\x07 tail\x00\x7f\u202e"
	want := "okred tail"
	if got := Terminal(in); got != want {
		t.Fatalf("Terminal() = %q, want %q", got, want)
	}
}

func TestTerminalKeepsNewlinesAndUnicode(t *testing.T) {
	in := "line1\n\tžćč ✓"
	if got := Terminal(in); got != in {
		t.Fatalf("Terminal() = %q, want unchanged", got)
	}
}

func TestLineCollapses(t *testing.T) {
	got := Line("  a\nb\tc \x1b[1m ")
	if got != "a b c" || strings.Contains(got, "\x1b") {
		t.Fatalf("Line() = %q", got)
	}
}

func TestJSONKeysRedactsNestedSecrets(t *testing.T) {
	in := []byte(`{"name":"demo","env":{"API_KEY":"k"},"nested":{"list":[{"token":"t","keep":"v"}],"password":"p"},"count":3}`)
	out := string(JSONKeys(in))
	for _, leaked := range []string{`"k"`, `"t"`, `"p"`} {
		if strings.Contains(out, leaked) {
			t.Fatalf("value %s leaked: %s", leaked, out)
		}
	}
	for _, kept := range []string{`"name":"demo"`, `"keep":"v"`, `"count":3`, `"env":"[REDACTED]"`, `"token":"[REDACTED]"`} {
		if !strings.Contains(out, kept) {
			t.Fatalf("missing %s in %s", kept, out)
		}
	}
	if plain := []byte(`{"a":1}`); string(JSONKeys(plain)) != string(plain) {
		t.Fatal("documents without sensitive keys are returned unchanged")
	}
	if bad := []byte(`not json`); string(JSONKeys(bad)) != "not json" {
		t.Fatal("unparseable input is returned unchanged")
	}
}

func TestSecretsRedactsClaudeAndGatewayTokenShapes(t *testing.T) {
	in := "oauth CLAUDE_CODE_OAUTH_TOKEN=sk-ant-oat01-AbCdEfGhIjKlMnOpQrStUvWxYz0123456789 gateway ANTHROPIC_AUTH_TOKEN=sk-litellm-0123456789abcdefghijklmnop plain sk-ant-api03-ZZZZZZZZZZZZZZZZZZZZ"
	out := Secrets(in)
	for _, leak := range []string{"sk-ant-oat01-AbC", "sk-litellm-0123", "sk-ant-api03-ZZZ"} {
		if strings.Contains(out, leak) {
			t.Fatalf("leaked %s: %s", leak, out)
		}
	}
	if !strings.Contains(out, "CLAUDE_CODE_OAUTH_TOKEN=[REDACTED]") || !strings.Contains(out, "ANTHROPIC_AUTH_TOKEN=[REDACTED]") {
		t.Fatalf("keys must survive, values not: %s", out)
	}
}

// Review finding B5: a sensitive key may be the tail of a longer name
// (GH_TOKEN, ANTHROPIC_AUTH_TOKEN, refresh_token), where a word boundary
// never matched because the underscore is a word character; GitLab, gateway
// and JWT shapes were unknown.
func TestSecretsRedactsSuffixedKeysAndMoreShapes(t *testing.T) {
	cases := map[string]string{
		"GH_TOKEN=abcdefghij":                                       "GH_TOKEN=[REDACTED]",
		"ANTHROPIC_AUTH_TOKEN=vk-0123456789abcdef":                  "ANTHROPIC_AUTH_TOKEN=[REDACTED]",
		`"refresh_token":"rt-abcdefghijklmnop"`:                     `"refresh_token":"[REDACTED]"`,
		"client_secret: s3cretvalue":                                "client_secret: [REDACTED]",
		"SMITH_MCP_TOKEN=whatever1234":                              "SMITH_MCP_TOKEN=[REDACTED]",
		"gitlab glpat-abcdefghijklmnopqrstuvwxyz1234 here":          "gitlab [REDACTED] here",
		"bearer-ish smcp1.AbCdEfGhIjKlMnOpQrStUvWxYz0123456789 end": "bearer-ish [REDACTED] end",
		"jwt eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.SflKxwRJSMeKKF2QT4fwpMeJf36POk6yJV_adQssw5c done": "jwt [REDACTED] done",
	}
	for in, want := range cases {
		if got := Secrets(in); got != want {
			t.Errorf("Secrets(%q) = %q, want %q", in, got, want)
		}
	}
	// Ordinary words that merely contain the key names stay.
	for _, in := range []string{"tokenizer=fast", "the tokens were counted", "secretary: present"} {
		if got := Secrets(in); got != in {
			t.Errorf("Secrets(%q) = %q, want unchanged", in, got)
		}
	}
}
