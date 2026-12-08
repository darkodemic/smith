package agentsetup

import (
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"
)

// varOnlyRE matches a value that is exactly one variable reference.
var varOnlyRE = regexp.MustCompile(`^\$\{([A-Za-z_][A-Za-z0-9_]*)\}$`)

// bearerRE matches "Bearer ${VAR}".
var bearerRE = regexp.MustCompile(`^Bearer \$\{([A-Za-z_][A-Za-z0-9_]*)\}$`)

// bareKeyRE is a TOML bare key.
var bareKeyRE = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// CodexMCPOverrides translates the setup's mcpServers document (Claude Code's
// shape) into Codex `-c key=value` overrides (ADR-0025 D11). A secret never
// lands in argv: Codex reads it from its own environment by name, so only
// these shapes carry over:
//
//   - stdio: command, args, and env entries whose value is ${KEY} under the
//     same KEY (passed through with env_vars) or a literal;
//   - http: url, "Authorization: Bearer ${VAR}" (bearer_token_env_var), a
//     header that is exactly ${VAR} (env_http_headers), literal headers.
//
// Anything else is left out and named in skipped, so the operator learns that
// Codex starts without it.
func CodexMCPOverrides(servers map[string]map[string]any) (args []string, skipped []string) {
	names := make([]string, 0, len(servers))
	for n := range servers {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, name := range names {
		srv := servers[name]
		if !mcpServerRE.MatchString(name) {
			skipped = append(skipped, fmt.Sprintf("%s: the name is not valid for Codex", name))
			continue
		}
		var set []string
		var problems []string
		prefix := "mcp_servers." + name + "."
		typ, _ := srv["type"].(string)
		url, isHTTP := srv["url"].(string)
		switch {
		case typ == "sse":
			skipped = append(skipped, name+": Codex has no SSE transport")
			continue
		case isHTTP:
			if strings.Contains(url, "${") {
				skipped = append(skipped, name+": the URL holds a variable, which Codex does not expand")
				continue
			}
			set = append(set, prefix+"url="+tomlString(url))
			headers, _ := srv["headers"].(map[string]any)
			envHeaders, literal := map[string]string{}, map[string]string{}
			for _, h := range sortedKeys(headers) {
				v, _ := headers[h].(string)
				switch m := bearerRE.FindStringSubmatch(v); {
				case strings.EqualFold(h, "Authorization") && m != nil:
					set = append(set, prefix+"bearer_token_env_var="+tomlString(m[1]))
				case varOnlyRE.MatchString(v):
					envHeaders[h] = varOnlyRE.FindStringSubmatch(v)[1]
				case !strings.Contains(v, "${"):
					literal[h] = v
				default:
					problems = append(problems, "header "+h)
				}
			}
			if len(envHeaders) > 0 {
				set = append(set, prefix+"env_http_headers="+tomlTable(envHeaders))
			}
			if len(literal) > 0 {
				set = append(set, prefix+"http_headers="+tomlTable(literal))
			}
		default:
			cmd, ok := srv["command"].(string)
			if !ok || cmd == "" {
				skipped = append(skipped, name+": neither a command nor a URL")
				continue
			}
			set = append(set, prefix+"command="+tomlString(cmd))
			if raw, ok := srv["args"].([]any); ok && len(raw) > 0 {
				var list []string
				for _, a := range raw {
					s, _ := a.(string)
					if strings.Contains(s, "${") {
						problems = append(problems, "an argument with a variable")
						continue
					}
					list = append(list, s)
				}
				set = append(set, prefix+"args="+tomlArray(list))
			}
			env, _ := srv["env"].(map[string]any)
			var pass []string
			literal := map[string]string{}
			for _, k := range sortedKeys(env) {
				v, _ := env[k].(string)
				switch m := varOnlyRE.FindStringSubmatch(v); {
				case m != nil && m[1] == k:
					pass = append(pass, k)
				case !strings.Contains(v, "${"):
					literal[k] = v
				default:
					problems = append(problems, "env "+k)
				}
			}
			if len(pass) > 0 {
				set = append(set, prefix+"env_vars="+tomlArray(pass))
			}
			if len(literal) > 0 {
				set = append(set, prefix+"env="+tomlTable(literal))
			}
		}
		if len(problems) > 0 {
			skipped = append(skipped, fmt.Sprintf("%s: %s cannot be given to Codex without the secret in its command line", name, strings.Join(problems, ", ")))
			continue
		}
		for _, s := range set {
			args = append(args, "-c", s)
		}
	}
	return args, skipped
}

// tomlString renders a TOML basic string. JSON escaping is a subset of what
// a TOML basic string accepts.
func tomlString(s string) string {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(s)
	return strings.TrimSuffix(b.String(), "\n")
}

func tomlArray(list []string) string {
	parts := make([]string, 0, len(list))
	for _, s := range list {
		parts = append(parts, tomlString(s))
	}
	return "[" + strings.Join(parts, ", ") + "]"
}

func tomlTable(m map[string]string) string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		key := k
		if !bareKeyRE.MatchString(k) {
			key = tomlString(k)
		}
		parts = append(parts, key+" = "+tomlString(m[k]))
	}
	return "{ " + strings.Join(parts, ", ") + " }"
}

func sortedKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
