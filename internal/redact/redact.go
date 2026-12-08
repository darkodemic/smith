// Package redact removes secrets from text destined for logs and strips
// terminal control sequences from untrusted text destined for the terminal.
// Both functions are conservative: they may redact a little too much, never
// too little for the patterns they know.
package redact

import (
	"encoding/json"
	"regexp"
	"strings"
	"unicode"
)

const placeholder = "[REDACTED]"

var secretPatterns = []*regexp.Regexp{
	// Private key blocks, including OpenSSH and PEM variants.
	regexp.MustCompile(`(?s)-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----.*?-----END [A-Z0-9 ]*PRIVATE KEY-----`),
	// Bearer tokens in headers or logs.
	regexp.MustCompile(`(?i)\bbearer\s+[A-Za-z0-9._~+/=-]{16,}`),
	// Common vendor token shapes.
	regexp.MustCompile(`\bsk-[A-Za-z0-9_-]{16,}`),
	regexp.MustCompile(`\bgh[pousr]_[A-Za-z0-9]{20,}`),
	regexp.MustCompile(`\bgithub_pat_[A-Za-z0-9_]{20,}`),
	regexp.MustCompile(`\bAKIA[0-9A-Z]{16}\b`),
	regexp.MustCompile(`\bxox[baprs]-[A-Za-z0-9-]{10,}`),
	// GitLab personal, deploy and runner tokens.
	regexp.MustCompile(`\bgl(?:pat|dt|rt|soat|cbt)-[A-Za-z0-9_-]{20,}`),
	// Smith's own MCP gateway bearer.
	regexp.MustCompile(`\bsmcp1\.[A-Za-z0-9_-]{20,}`),
	// JSON Web Tokens: three base64url segments, the first a JSON header.
	regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}`),
}

// keyValue matches "key=value" or "key: value" assignments for sensitive key
// names and keeps the key while replacing the value. The key may be the tail
// of a longer name (GH_TOKEN, ANTHROPIC_AUTH_TOKEN, refresh_token,
// client_secret): the group before it takes the start of the text or any
// non-alphanumeric character, which a word boundary would not, since the
// underscore counts as a word character.
var keyValue = regexp.MustCompile(`(?i)(^|[^A-Za-z0-9])(api[_-]?key|access[_-]?key|secret(?:[_-]?key)?|token|passw(?:or)?d|authorization|private[_-]?key)(\s*["']?\s*[:=]\s*["']?)([^\s"',;&]{4,})`)

// Secrets replaces known secret shapes with a placeholder.
func Secrets(s string) string {
	for _, re := range secretPatterns {
		s = re.ReplaceAllString(s, placeholder)
	}
	s = keyValue.ReplaceAllString(s, "${1}${2}${3}"+placeholder)
	return s
}

// ansiSequence matches CSI, OSC and other ESC-initiated sequences. OSC
// sequences end with BEL or ST (ESC \).
var ansiSequence = regexp.MustCompile(`\x1b(?:\[[0-?]*[ -/]*[@-~]|\][^\x07\x1b]*(?:\x07|\x1b\\)|[@-Z\\-_])`)

// Terminal makes untrusted text safe to print in a terminal: escape sequences
// are removed and control characters other than newline and tab are dropped.
func Terminal(s string) string {
	s = ansiSequence.ReplaceAllString(s, "")
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		switch {
		case r == '\n' || r == '\t':
			b.WriteRune(r)
		case r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f):
			// C0 and C1 control characters are dropped.
		case unicode.Is(unicode.Cf, r) && r != '‍':
			// Format characters such as bidi overrides can disguise text.
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// Line applies Terminal and additionally collapses the result to a single
// line for use in tables and log summaries.
func Line(s string) string {
	s = Terminal(s)
	s = strings.ReplaceAll(s, "\n", " ")
	s = strings.ReplaceAll(s, "\t", " ")
	return strings.TrimSpace(s)
}

// sensitiveKey matches JSON object keys whose values are credentials or
// environment maps that may carry them.
var sensitiveKey = regexp.MustCompile(`(?i)(^env$|token|secret|passw|api[_-]?key|apikey|private[_-]?key|credential|authorization)`)

// JSONKeys returns a copy of a JSON document in which the values of
// sensitive keys, at any depth, are replaced by the placeholder. Documents
// that do not parse are returned unchanged; the caller decides whether to
// show them at all.
func JSONKeys(raw []byte) []byte {
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return raw
	}
	changed := redactValue(&v)
	if !changed {
		return raw
	}
	out, err := json.Marshal(v)
	if err != nil {
		return raw
	}
	return out
}

func redactValue(v *any) bool {
	changed := false
	switch t := (*v).(type) {
	case map[string]any:
		for k, val := range t {
			if sensitiveKey.MatchString(k) {
				t[k] = placeholder
				changed = true
				continue
			}
			if redactValue(&val) {
				t[k] = val
				changed = true
			}
		}
	case []any:
		for i := range t {
			if redactValue(&t[i]) {
				changed = true
			}
		}
	}
	return changed
}
