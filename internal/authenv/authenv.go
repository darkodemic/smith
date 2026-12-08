// Package authenv is the environment inventory of a managed agent launch
// (pre-v1 auth handover 11.1): the variables that select or carry model
// authentication, routing, provider switches, configuration roots and
// network trust. A managed launch composes these itself, so one that
// arrives from anywhere else is a conflict or is dropped, never a silent
// override.
//
// Each agent adapter has its own list. They live here and not with the
// adapters because the launch wrapper in the runtime image applies them
// too (sessioninit.LaunchEnviron), and that helper links no adapter.
package authenv

import "regexp"

// CodexGatewayKey is the variable a managed Codex launch through a route
// reads its gateway key from (the route's `env_key`).
const CodexGatewayKey = "SMITH_OPENAI_KEY"

var claudePatterns = []*regexp.Regexp{
	regexp.MustCompile(`^ANTHROPIC_`),
	regexp.MustCompile(`^CLAUDE_CODE_OAUTH_TOKEN$`),
	regexp.MustCompile(`^CLAUDE_CODE_USE_`),
	regexp.MustCompile(`^CLAUDE_CODE_SKIP_.*AUTH`),
	regexp.MustCompile(`^CLAUDE_CODE_API_KEY_HELPER`),
	regexp.MustCompile(`^CLAUDE_CODE_DISABLE_EXPERIMENTAL_BETAS$`),
	regexp.MustCompile(`^CLAUDE_CONFIG_DIR$`),
	regexp.MustCompile(`^AWS_`),
	regexp.MustCompile(`^GOOGLE_`),
	regexp.MustCompile(`^GCLOUD_`),
	regexp.MustCompile(`^AZURE_`),
	regexp.MustCompile(`^(HTTP|HTTPS|ALL|NO)_PROXY$`),
	regexp.MustCompile(`^(http|https|all|no)_proxy$`),
	regexp.MustCompile(`^NODE_TLS_REJECT_UNAUTHORIZED$`),
	regexp.MustCompile(`^NODE_EXTRA_CA_CERTS$`),
	regexp.MustCompile(`^(SSL_CERT_FILE|SSL_CERT_DIR|REQUESTS_CA_BUNDLE|CURL_CA_BUNDLE)$`),
}

var codexPatterns = []*regexp.Regexp{
	regexp.MustCompile(`^OPENAI_`),
	regexp.MustCompile(`^CODEX_`),
	regexp.MustCompile(`^` + CodexGatewayKey + `$`),
	regexp.MustCompile(`^(HTTP|HTTPS|ALL|NO)_PROXY$`),
	regexp.MustCompile(`^(http|https|all|no)_proxy$`),
	regexp.MustCompile(`^(SSL_CERT_FILE|SSL_CERT_DIR|REQUESTS_CA_BUNDLE|CURL_CA_BUNDLE)$`),
}

func matches(patterns []*regexp.Regexp, k string) bool {
	for _, re := range patterns {
		if re.MatchString(k) {
			return true
		}
	}
	return false
}

// Claude reports whether a variable belongs to Claude Code's inventory.
func Claude(k string) bool { return matches(claudePatterns, k) }

// Codex reports whether a variable belongs to Codex's inventory.
func Codex(k string) bool { return matches(codexPatterns, k) }

// Managed reports whether a variable belongs to the inventory of any
// adapter. The launch wrapper uses it: the staged launch does not say
// which agent it starts, and no agent needs another agent's credential
// variables from the shell it was started in.
func Managed(k string) bool { return Claude(k) || Codex(k) }
