package codex

import (
	"fmt"
	"path"
	"strings"

	"github.com/darkodemic/smith/internal/agent"
	"github.com/darkodemic/smith/internal/agent/common"
)

// policyOverrides is the launch policy of every Codex launch, start and
// resume alike (ADR-0010 addendum of 2026-10-27, the Codex counterpart of
// Claude Code's bypassPermissions): the sandbox is the trust boundary, so
// the agent asks for nothing inside it. Each entry is a documented config
// key given as a -c override, which Codex applies above every config file
// (learn.chatgpt.com/docs/config-file/config-reference, read 2026-10-27):
//   - approval_policy "never": no approval prompt per command.
//   - sandbox_mode "danger-full-access": Codex's own sandbox (bubblewrap,
//     user namespaces) stays off; it cannot start inside the runtime
//     anyway, and the runtime, the egress proxy and the cgroup budget bound
//     the agent from outside.
//   - notice.hide_full_access_warning: the acknowledgement of the
//     full-access warning, so the TUI does not stop on it.
//   - check_for_update_on_startup false: the image pins the version and
//     `smith image refresh` moves it, as DISABLE_UPDATES does for Claude
//     Code (T-0028).
//   - cli_auth_credentials_store "file": the login lives in
//     $CODEX_HOME/auth.json, where Smith writes it (ADR-0032 D3); the
//     default "auto" tries a keyring first, which the sandbox has not.
var policyOverrides = []string{
	"-c", `approval_policy="never"`,
	"-c", `sandbox_mode="danger-full-access"`,
	"-c", "notice.hide_full_access_warning=true",
	"-c", "check_for_update_on_startup=false",
	"-c", `cli_auth_credentials_store="file"`,
}

// PolicyArgs returns a copy of the launch policy overrides, for tests that
// assert on the whole argv.
func PolicyArgs() []string { return append([]string(nil), policyOverrides...) }

// FirstRunFiles implements agent.FirstRunSeeder: $CODEX_HOME/config.toml,
// written only when absent, pre-trusts the workspace and every repository
// directory of the sandbox through projects."<path>".trust_level, the
// documented way to answer the folder-trust prompt by hand. Trust is keyed
// per directory, so each path gets its own table. Codex keeps its own keys
// in the same file afterwards; a config that already exists is left alone,
// and the launch overrides above do not depend on it. The overrides are not
// in the seed because they must hold in a sandbox whose config predates
// them; the trust is not an override because the -c parser is documented
// for dotted keys only, not for a quoted path segment.
func (a *Adapter) FirstRunFiles(spec agent.Spec) map[string][]byte {
	return map[string][]byte{path.Join(CodexHome(spec.Home), "config.toml"): configSeed(spec)}
}

func configSeed(spec agent.Spec) []byte {
	var b strings.Builder
	b.WriteString("# Written by Smith before the first launch in this sandbox: the folders\n")
	b.WriteString("# below are the sandbox's own, so Codex does not ask whether to trust them.\n")
	for _, p := range common.TrustedPaths(spec) {
		b.WriteString("\n[projects." + tomlBasicString(p) + "]\ntrust_level = \"trusted\"\n")
	}
	return []byte(b.String())
}

// tomlBasicString quotes s as a TOML basic string.
func tomlBasicString(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch {
		case r == '"' || r == '\\':
			b.WriteByte('\\')
			b.WriteRune(r)
		case r == '\n':
			b.WriteString(`\n`)
		case r == '\t':
			b.WriteString(`\t`)
		case r == '\r':
			b.WriteString(`\r`)
		case r < 0x20 || r == 0x7f:
			fmt.Fprintf(&b, `\u%04X`, r)
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte('"')
	return b.String()
}

var _ agent.FirstRunSeeder = (*Adapter)(nil)
