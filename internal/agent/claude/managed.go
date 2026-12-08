package claude

import (
	"sort"

	"github.com/darkodemic/smith/internal/agent"
)

// Managed configuration of Claude Code, applied above user, project, local
// and the --settings snapshot alike. In a sandbox it comes from the image
// (images/interactive/managed-settings.json), so it is part of the trust
// boundary: whoever changes the file in the image changes every agent above
// everything smithd pins (T-0025, T-0026).
const (
	ManagedSettingsFile = "/etc/claude-code/managed-settings.json"
	ManagedSettingsDir  = "/etc/claude-code/managed-settings.d"
	ManagedMCPFile      = "/etc/claude-code/managed-mcp.json"
)

// managedLockKeys are the managed-only keys that break a managed launch:
// hooks reduced to managed ones, which silences the hooks that report to
// smithd (ADR-0026 D5, D7), permission rules reduced to managed ones, all
// hooks off, and the provider allowlist, which can refuse the profile's
// provider. forceLoginMethod and forceLoginOrgUUID are in settingsAuthKeys
// already: they block a session that carries ANTHROPIC_AUTH_TOKEN.
var managedLockKeys = []string{"allowManagedHooksOnly", "allowManagedPermissionRulesOnly", "disableAllHooks", "allowedProviders"}

// ManagedSettings implements agent.ManagedGuard.
func (a *Adapter) ManagedSettings(agent.Spec) agent.ManagedSettings {
	return agent.ManagedSettings{
		File:      ManagedSettingsFile,
		DropInDir: ManagedSettingsDir,
		Noted:     map[string]string{ManagedMCPFile: "the image adds these MCP servers to every claude in the sandbox, next to the setup's own"},
	}
}

// ManagedConflicts implements agent.ManagedGuard: everything
// SettingsConflicts refuses (helper commands, forced login, inventory
// variables), the managed locks, and a permission mode that fights the
// launch's pin: `permissions.defaultMode` different from the pinned mode,
// and `permissions.disableBypassPermissionsMode` when the pinned mode is
// bypassPermissions. Smith's own file passes: it sets only the one-time
// acceptance of that mode and environment variables outside the inventory.
func (a *Adapter) ManagedConflicts(spec agent.Spec, doc map[string]any) []string {
	out := a.SettingsConflicts(doc)
	for _, k := range managedLockKeys {
		if _, ok := doc[k]; ok {
			out = append(out, k)
		}
	}
	mode := permissionModeOf(spec)
	if perms, ok := doc["permissions"].(map[string]any); ok {
		if m, ok := perms["defaultMode"]; ok && m != mode {
			out = append(out, "permissions.defaultMode")
		}
		if _, ok := perms["disableBypassPermissionsMode"]; ok && mode == DefaultPermissionMode {
			out = append(out, "permissions.disableBypassPermissionsMode")
		}
	}
	sort.Strings(out)
	return out
}

var _ agent.ManagedGuard = (*Adapter)(nil)
