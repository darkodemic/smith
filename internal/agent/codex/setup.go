package codex

import (
	"path"

	"github.com/darkodemic/smith/internal/agent"
	"github.com/darkodemic/smith/internal/agentsetup"
)

// setupOverrides gives Codex the agent setup's MCP servers as -c overrides
// (ADR-0025 D11); servers that cannot be given without a secret in argv are
// left out. The setup's skills reach Codex without flags: it reads
// ~/.agents/skills, which the setup's home links point at the mount.
func setupOverrides(spec agent.Spec) []string {
	if spec.Setup == nil || len(spec.Setup.MCPServers) == 0 {
		return nil
	}
	args, _ := agentsetup.CodexMCPOverrides(spec.Setup.MCPServers)
	return args
}

// SetupHarness implements agent.SetupConsumer.
func (a *Adapter) SetupHarness() string { return "codex" }

// SetupInstructions implements agent.SetupConsumer: Codex has no import
// syntax, so its global AGENTS.md is linked to the setup's file in the
// mount, unless the sandbox has its own.
func (a *Adapter) SetupInstructions(spec agent.Spec) (string, bool) {
	return path.Join(CodexHome(spec.Home), "AGENTS.md"), false
}

// SetupSettingsFile implements agent.SetupConsumer; Codex settings come
// through overrides at launch, not through a file Smith edits.
func (a *Adapter) SetupSettingsFile(agent.Spec) string { return "" }

var _ agent.SetupConsumer = (*Adapter)(nil)
