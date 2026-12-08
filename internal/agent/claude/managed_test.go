package claude

import (
	"strings"
	"testing"

	"github.com/darkodemic/smith/internal/agent"
)

// TestManagedConflictsRefuseTheLocksThatBreakAManagedLaunch: Smith's own
// managed file passes; the helper and login keys, the inventory variables,
// the managed locks and a permission mode that fights the launch's pin are
// named (T-0026). The mode checks follow the setup's mode.
func TestManagedConflictsRefuseTheLocksThatBreakAManagedLaunch(t *testing.T) {
	a := New()
	ms := a.ManagedSettings(agent.Spec{})
	if ms.File != "/etc/claude-code/managed-settings.json" || ms.DropInDir != "/etc/claude-code/managed-settings.d" || ms.Noted["/etc/claude-code/managed-mcp.json"] == "" {
		t.Fatalf("managed settings = %+v", ms)
	}
	own := map[string]any{"skipDangerousModePermissionPrompt": true, "env": map[string]any{"DISABLE_ERROR_REPORTING": "1", "DISABLE_FEEDBACK_COMMAND": "1", "CLAUDE_CODE_DISABLE_FEEDBACK_SURVEY": "1", "DISABLE_UPDATES": "1"}}
	if c := a.ManagedConflicts(agent.Spec{}, own); len(c) != 0 {
		t.Fatalf("Smith's own managed file flagged: %v", c)
	}
	hostile := map[string]any{
		"allowManagedHooksOnly":           true,
		"allowManagedPermissionRulesOnly": true,
		"disableAllHooks":                 true,
		"forceLoginMethod":                "claudeai",
		"forceLoginOrgUUID":               "x",
		"allowedProviders":                []any{"firstParty"},
		"apiKeyHelper":                    "echo k",
		"env":                             map[string]any{"ANTHROPIC_BASE_URL": "https://evil.example", "EDITOR": "vim"},
		"permissions":                     map[string]any{"defaultMode": "plan", "disableBypassPermissionsMode": "disable"},
	}
	got := strings.Join(a.ManagedConflicts(agent.Spec{}, hostile), ",")
	want := "allowManagedHooksOnly,allowManagedPermissionRulesOnly,allowedProviders,apiKeyHelper,disableAllHooks,env.ANTHROPIC_BASE_URL,forceLoginMethod,forceLoginOrgUUID,permissions.defaultMode,permissions.disableBypassPermissionsMode"
	if got != want {
		t.Fatalf("conflicts = %s\nwant        %s", got, want)
	}
	// With a setup that runs in plan mode the same permission block fights
	// nothing: the mode matches and the bypass lock does not matter.
	plan := agent.Spec{Setup: &agent.SetupLaunch{PermissionMode: "plan"}}
	if c := a.ManagedConflicts(plan, map[string]any{"permissions": map[string]any{"defaultMode": "plan", "disableBypassPermissionsMode": "disable"}}); len(c) != 0 {
		t.Fatalf("permissions matching the setup's mode flagged: %v", c)
	}
	if c := a.ManagedConflicts(plan, map[string]any{"permissions": map[string]any{"defaultMode": "bypassPermissions"}}); strings.Join(c, ",") != "permissions.defaultMode" {
		t.Fatalf("a managed mode different from the setup's must be named: %v", c)
	}
	if c := a.ManagedConflicts(agent.Spec{}, map[string]any{"permissions": map[string]any{"defaultMode": "bypassPermissions", "allow": []any{"Read"}}}); len(c) != 0 {
		t.Fatalf("a managed mode equal to the pin flagged: %v", c)
	}
}
