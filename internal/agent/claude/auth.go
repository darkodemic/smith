package claude

import (
	"path"
	"sort"
	"strings"

	"github.com/darkodemic/smith/internal/agent"
	"github.com/darkodemic/smith/internal/auth"
	"github.com/darkodemic/smith/internal/authenv"
	"github.com/darkodemic/smith/internal/ops"
)

// settingsAuthKeys are top-level settings keys that run helpers or pick
// credentials; they are conflicts in a managed launch.
var settingsAuthKeys = []string{"apiKeyHelper", "awsAuthRefresh", "awsCredentialExport", "forceLoginMethod", "forceLoginOrgUUID", "otelHeadersHelper"}

// DisableExperimentalBetasEnv keeps Claude Code's beta fields and headers
// (context management, tool strict and defer_loading, output_config.format,
// task_budget, MCP tool search) out of its requests; documented for
// gateways whose upstream refuses them (llm-gateway-connect, 2026-10-25).
const DisableExperimentalBetasEnv = "CLAUDE_CODE_DISABLE_EXPERIMENTAL_BETAS"

// Model role environment variables understood by Claude Code.
var modelRoleEnv = map[string]string{
	"primary": "ANTHROPIC_MODEL",
	"opus":    "ANTHROPIC_DEFAULT_OPUS_MODEL",
	"sonnet":  "ANTHROPIC_DEFAULT_SONNET_MODEL",
	"haiku":   "ANTHROPIC_DEFAULT_HAIKU_MODEL",
}

// IsAuthEnvKey reports whether a variable belongs to the environment
// inventory of a managed Claude Code launch (authenv): anything matching
// that arrives from the approved sandbox environment or from a settings
// file is a conflict, never a silent override.
func IsAuthEnvKey(k string) bool { return authenv.Claude(k) }

// EnvConflicts implements agent.AuthConsumer.
func (a *Adapter) EnvConflicts(env map[string]string) []string {
	var out []string
	for k := range env {
		if IsAuthEnvKey(k) {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}

// AuthEnv implements agent.AuthConsumer. A subscription profile delivers
// only the OAuth token; a gateway profile delivers the approved base URL,
// its virtual key and the model map. Bedrock, Vertex and Foundry selectors
// are never set: the gateway speaks Anthropic Messages.
func (a *Adapter) AuthEnv(la agent.LaunchAuth) (map[string]string, error) {
	// A login reaches Claude Code as files (LoginFiles), so it sets nothing
	// here, and above all no CLAUDE_CODE_OAUTH_TOKEN (ADR-0026 D4).
	if la.Kind == auth.TypeClaudeSubscription && la.Credential == auth.CredentialLogin {
		return map[string]string{}, nil
	}
	if la.Secret.Len() == 0 {
		return nil, ops.New(ops.CategoryPrecondition, "launch credential is empty").WithCode(auth.CodeSecretUnavailable)
	}
	value := string(la.Secret.Bytes())
	if strings.ContainsAny(value, "\x00\n\r") {
		return nil, ops.New(ops.CategoryInvalidInput, "credential contains control characters").WithCode(auth.CodeSecretUnavailable)
	}
	switch la.Kind {
	case auth.TypeClaudeSubscription:
		return map[string]string{"CLAUDE_CODE_OAUTH_TOKEN": value}, nil
	case auth.KindAnthropicGateway:
		if la.BaseURL == "" {
			return nil, ops.New(ops.CategoryPrecondition, "gateway profile has no approved base URL").WithCode(auth.CodeEndpointNotAppr)
		}
		env := map[string]string{"ANTHROPIC_BASE_URL": la.BaseURL, "ANTHROPIC_AUTH_TOKEN": value}
		for _, role := range auth.RequiredModelRoles {
			m := la.Models[role]
			if m == "" {
				return nil, ops.Newf(ops.CategoryPrecondition, "gateway profile maps no model for role %s", role).WithCode(auth.CodeModelMappingMiss)
			}
			env[modelRoleEnv[role]] = m
		}
		// An upstream behind the gateway that refuses Claude Code's beta
		// fields (Bedrock behind LiteLLM: "Extra inputs are not permitted")
		// gets the documented remedy from the route (T-0027).
		if la.DisableExperimentalBetas {
			env[DisableExperimentalBetasEnv] = "1"
		}
		return env, nil
	default:
		return nil, ops.Newf(ops.CategoryUnsupported, "auth kind %q is not supported by the claude adapter", la.Kind).WithCode(auth.CodeProviderUnsupp)
	}
}

// RouteModel implements agent.ModelRouter. Through a gateway the start
// model must be a role name, which Claude Code resolves through the
// ANTHROPIC_DEFAULT_*_MODEL variables AuthEnv fills from the map, or one of
// the map's models; the primary role is dropped, ANTHROPIC_MODEL already
// carries it. Any other identifier would go to the gateway verbatim as
// `--model`, which is stronger than ANTHROPIC_MODEL, and be refused there.
func (a *Adapter) RouteModel(model string, la agent.LaunchAuth) (string, error) {
	if la.Kind != auth.KindAnthropicGateway {
		return model, nil
	}
	return auth.RouteStartModel(la.Models, model)
}

// SettingsFiles implements agent.SettingsGuard: the project and local
// settings in the workspace and the user settings under the config root.
// Enterprise managed settings are not read; the CLI applies them itself.
func (a *Adapter) SettingsFiles(spec agent.Spec) []string {
	return []string{
		ConfigDir(spec.Home) + "/settings.json",
		spec.Workspace + "/.claude/settings.json",
		spec.Workspace + "/.claude/settings.local.json",
	}
}

// SettingsConflicts implements agent.SettingsGuard: helper commands and
// inventory variables under env are conflicts; everything else passes.
func (a *Adapter) SettingsConflicts(doc map[string]any) []string {
	var out []string
	for _, k := range settingsAuthKeys {
		if _, ok := doc[k]; ok {
			out = append(out, k)
		}
	}
	if env, ok := doc["env"].(map[string]any); ok {
		for k := range env {
			if IsAuthEnvKey(k) {
				out = append(out, "env."+k)
			}
		}
	}
	sort.Strings(out)
	return out
}

// MergeSettings implements agent.SettingsGuard with a deliberately small,
// documented merge: later documents win per top-level key, except that
// `permissions` lists (allow, deny, ask, additionalDirectories) are
// concatenated without duplicates and `env` maps are merged. Hooks, MCP and
// every other object are taken from the highest-precedence document that
// defines them. Users see this limitation in the CLI help.
func (a *Adapter) MergeSettings(docs []map[string]any) map[string]any {
	out := map[string]any{}
	for _, doc := range docs {
		for k, v := range doc {
			switch k {
			case "permissions":
				out[k] = mergePermissions(out[k], v)
			case "env":
				out[k] = mergeStringMap(out[k], v)
			default:
				out[k] = v
			}
		}
	}
	return out
}

func mergePermissions(prev, next any) any {
	p, _ := prev.(map[string]any)
	n, ok := next.(map[string]any)
	if !ok {
		return next
	}
	out := map[string]any{}
	for k, v := range p {
		out[k] = v
	}
	for k, v := range n {
		switch k {
		case "allow", "deny", "ask", "additionalDirectories":
			out[k] = appendUnique(out[k], v)
		default:
			out[k] = v
		}
	}
	return out
}

func appendUnique(prev, next any) any {
	seen := map[string]bool{}
	var out []any
	for _, list := range []any{prev, next} {
		items, ok := list.([]any)
		if !ok {
			continue
		}
		for _, it := range items {
			s, isStr := it.(string)
			if !isStr {
				out = append(out, it)
				continue
			}
			if !seen[s] {
				seen[s] = true
				out = append(out, s)
			}
		}
	}
	if out == nil {
		return []any{}
	}
	return out
}

func mergeStringMap(prev, next any) any {
	p, _ := prev.(map[string]any)
	n, ok := next.(map[string]any)
	if !ok {
		return next
	}
	out := map[string]any{}
	for k, v := range p {
		out[k] = v
	}
	for k, v := range n {
		out[k] = v
	}
	return out
}

// ManagedSettingsArgs enables the user scope plus the repo sources the
// binding allows and loads the service-owned snapshot on top. Spike 10
// showed that an empty source list drops every instruction file, so the
// sources are always explicit; the snapshot pins helper commands and the
// approved routing above project and local settings (spike 10, S9/S10).
func ManagedSettingsArgs(snapshot string, repoSources []string) []string {
	sources := []string{"user"}
	for _, s := range repoSources {
		if s == "project" || s == "local" {
			sources = append(sources, s)
		}
	}
	return []string{"--setting-sources", strings.Join(sources, ","), "--settings", snapshot}
}

// DefaultRepoSettingsSources are the repository settings sources a managed
// launch enables next to the user scope: native repo settings stay on.
var DefaultRepoSettingsSources = []string{"project", "local"}

// OfficialBaseURL is pinned for subscription profiles so that no repo
// settings file can redirect the OAuth token elsewhere.
const OfficialBaseURL = "https://api.anthropic.com"

// DefaultPermissionMode is the permission mode a sandboxed Claude starts in.
// The sandbox is the boundary: the runtime, its egress policy and its cgroup
// budget bound what the agent can do, so a per-action prompt inside it only
// stops a hands-off task without adding protection (ADR-0010 addendum,
// 2026-09-11, operator decision). Anthropic documents permissions.defaultMode
// as honoured from the --settings document, which is where this pin lands.
const DefaultPermissionMode = "bypassPermissions"

// PermissionModes are the values Anthropic documents for permissions.defaultMode.
var PermissionModes = []string{"default", "acceptEdits", "plan", "auto", "dontAsk", "bypassPermissions"}

// SnapshotPins implements agent.SettingsGuard: helper commands are disabled,
// the base URL is pinned and the permission mode of the sandbox is set; an
// agent setup may choose another mode (ADR-0025).
func (a *Adapter) SnapshotPins(spec agent.Spec) map[string]any {
	pins := map[string]any{"apiKeyHelper": "", "awsAuthRefresh": "", "awsCredentialExport": ""}
	mode := permissionModeOf(spec)
	pins["permissions"] = map[string]any{"defaultMode": mode}
	if mode == DefaultPermissionMode {
		// The one-time acceptance dialog of this mode would stop the first
		// launch. The image's managed settings skip it as well; this pin
		// covers images built before they existed.
		pins["skipDangerousModePermissionPrompt"] = true
	}
	if spec.Auth != nil {
		base := OfficialBaseURL
		if spec.Auth.BaseURL != "" {
			base = spec.Auth.BaseURL
		}
		pins["env"] = map[string]any{"ANTHROPIC_BASE_URL": base}
	}
	return pins
}

// permissionModeOf is the permission mode a launch pins: the setup's when
// it names a documented one, else DefaultPermissionMode.
func permissionModeOf(spec agent.Spec) string {
	if spec.Setup != nil && isPermissionMode(spec.Setup.PermissionMode) {
		return spec.Setup.PermissionMode
	}
	return DefaultPermissionMode
}

func isPermissionMode(m string) bool {
	for _, k := range PermissionModes {
		if k == m {
			return true
		}
	}
	return false
}

// ConfigRoot implements agent.ConfigConsumer.
func (a *Adapter) ConfigRoot(spec agent.Spec) string { return ConfigDir(spec.Home) }

// EnvironmentRule implements agent.ConfigConsumer: a short context note in
// the reserved namespace, never a policy. The launch's git note (commit and
// tag signing, ADR-0035) follows it when the sandbox signs.
func (a *Adapter) EnvironmentRule(spec agent.Spec) (string, string) {
	content := "# Smith environment\n\nYou run inside an Smith sandbox container. `/workspace` holds the repository and `/home/dev` is a persistent home; both survive stops and recreates of the container. Configuration under `/home/dev/.smith/claude` belongs to this sandbox only. Conversations are resumed by Smith with your native sandbox id; do not start a new conversation to recover state. Host services are not reachable except through approved gateways.\n"
	if spec.GitNote != "" {
		content += "\n" + spec.GitNote
	}
	return "rules/smith/environment.md", content
}

var _ agent.ConfigConsumer = (*Adapter)(nil)
var _ agent.ModelRouter = (*Adapter)(nil)

// eventHooks are the Claude Code hooks Smith adds: the start of a turn, its
// end, and its end on an API error (rate_limit, authentication_failed and
// others, spike S5). Together they tell smithd when the agent is between
// turns and when it stopped at a limit. SessionStart runs when the process
// enters a conversation, also through /clear and /resume; every hook names
// the conversation, so smithd continues the one the agent was last in.
var eventHooks = []string{"SessionStart", "UserPromptSubmit", "Stop", "StopFailure"}

// EventSettings implements agent.EventReporter. The hooks join whatever
// hooks the snapshot already has; the statusline is the helper, which runs
// the one the snapshot had (the operator's, from the agent setup or the
// repository) with the same input. The snapshot is Smith's own file, above
// the user settings an agent setup rewrites, so neither replaces the other.
func (a *Adapter) EventSettings(spec agent.Spec, snapshot map[string]any) string {
	if spec.EventsCommand == "" {
		return ""
	}
	hooks, _ := snapshot["hooks"].(map[string]any)
	if hooks == nil {
		hooks = map[string]any{}
	}
	entry := map[string]any{"hooks": []any{map[string]any{"type": "command", "command": spec.EventsCommand + " hook"}}}
	for _, ev := range eventHooks {
		list, _ := hooks[ev].([]any)
		hooks[ev] = append(list, entry)
	}
	snapshot["hooks"] = hooks
	inner := ""
	statusLine := map[string]any{"type": "command", "command": spec.EventsCommand + " statusline"}
	if sl, ok := snapshot["statusLine"].(map[string]any); ok {
		if c, ok := sl["command"].(string); ok && sl["type"] == "command" {
			inner = c
		}
		if pad, ok := sl["padding"]; ok {
			statusLine["padding"] = pad
		}
	}
	snapshot["statusLine"] = statusLine
	return inner
}

var (
	_ agent.AuthConsumer  = (*Adapter)(nil)
	_ agent.SettingsGuard = (*Adapter)(nil)
	_ agent.EventReporter = (*Adapter)(nil)
)

// SetupHarness implements agent.SetupConsumer.
func (a *Adapter) SetupHarness() string { return "claude" }

// SetupInstructions implements agent.SetupConsumer: Claude Code imports the
// setup's instructions from a block in the user CLAUDE.md, which keeps
// everything else the sandbox writes there (its memory shortcut too).
func (a *Adapter) SetupInstructions(spec agent.Spec) (string, bool) {
	return path.Join(ConfigDir(spec.Home), "CLAUDE.md"), true
}

// SetupSettingsFile implements agent.SetupConsumer.
func (a *Adapter) SetupSettingsFile(spec agent.Spec) string {
	return path.Join(ConfigDir(spec.Home), "settings.json")
}

var _ agent.SetupConsumer = (*Adapter)(nil)
