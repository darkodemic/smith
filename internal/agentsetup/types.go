// Package agentsetup implements ADR-0025 agent setups: a named bundle of the
// operator's agent configuration (instructions, skills, agents, hooks,
// settings keys, MCP servers, plugins) that the client captures from the
// host, smithd stores as immutable revisions, and sandboxes see as a
// read-only mount. The package holds the shared types, the manifest parser
// and the revision rules; the client side lives in agentsetup/collect and
// the daemon side in Service.
package agentsetup

import (
	"encoding/json"

	"github.com/darkodemic/smith/internal/network/egress"
)

// Document identity of the client-side manifest.
const (
	SchemaVersion = 1
	KindSetup     = "AgentSetup"

	// Contract enters every revision ID; it changes when the layout of a
	// revision or the meaning of its projections changes.
	Contract = "setup-1"
)

// Modes. A sync setup is published again by every lifecycle command that
// finds the host changed; a snapshot setup only by an explicit push.
const (
	ModeSync     = "sync"
	ModeSnapshot = "snapshot"
)

// MountPath is where a sandbox sees its setup revision, read-only.
const MountPath = "/opt/smith/setup"

// SandboxHome is the home directory of the agent user in a sandbox; a host
// home path in a hook or MCP command is rewritten to it.
const SandboxHome = "/home/dev"

// Limits of one revision and of the transfer.
const (
	MaxFileBytes     = 4 << 20
	MaxRevisionBytes = 64 << 20
	MaxFiles         = 4096
	// MaxManifestBytes bounds the client YAML document.
	MaxManifestBytes = 256 << 10
	// BlobBatchBytes bounds the content carried by one blob request so that
	// its base64 form plus the envelope stay under the control line limit.
	BlobBatchBytes = 512 << 10
	// MaxPathBytes bounds one path inside a revision.
	MaxPathBytes = 1024
)

// Top-level directories of a revision tree.
const (
	TreeHome   = "home"
	TreeClaude = "claude"
)

// Paths inside the claude part of a revision.
const (
	ClaudeInstructions = "claude/CLAUDE.md"
	ClaudeSkillsDir    = "claude/.claude/skills"
	ClaudeAgentsDir    = "claude/.claude/agents"
	ClaudePluginsDir   = "claude/plugins"
)

// Paths shared by every agent, and the Codex part of a revision.
const (
	// SetupMCP is the setup's MCP configuration, in the mcpServers JSON shape
	// Claude Code reads; the Codex adapter translates it.
	SetupMCP          = "mcp.json"
	CodexInstructions = "codex/AGENTS.md"
	TreeCodex         = "codex"
)

// GatewayTokenVar carries a sandbox's bearer for smithd's MCP gateway in
// the agent's launch environment (ADR-0025 D10).
const GatewayTokenVar = "SMITH_MCP_TOKEN"

// GatewayEntry is the mcp.json entry of an MCP server behind the gateway:
// plain http to the reserved gateway host, which the sandbox's egress proxy
// hands to smithd, with the sandbox's bearer from the environment.
func GatewayEntry(name string) map[string]any {
	return map[string]any{
		"type":    "http",
		"url":     "http://" + egress.GatewayHost + "/" + name,
		"headers": map[string]any{"Authorization": "Bearer ${" + GatewayTokenVar + "}"},
	}
}

// Manifest is the client-side document ~/.config/smith/setups/<name>.yaml.
// Every path starts with ~/ and names something in the operator's home.
type Manifest struct {
	SchemaVersion int    `yaml:"schema_version"`
	Kind          string `yaml:"kind"`
	Name          string `yaml:"name"`
	Mode          string `yaml:"mode"`
	// Include lists files and directories that keep their place relative to
	// the home directory: ~/.agents becomes /home/dev/.agents in a sandbox.
	Include []string `yaml:"include"`
	// MCP is a file with mcpServers in Claude Code's JSON shape; every agent of
	// the setup gets these servers, Codex through a translation.
	MCP string `yaml:"mcp"`
	// OAuthMCP names MCP servers reached through smithd's gateway with the
	// operator's OAuth grant (ADR-0025 D10); the capture adds an entry for
	// each to the setup's MCP configuration.
	OAuthMCP map[string]OAuthMCPInput `yaml:"oauth_mcp"`
	Claude   *ClaudeInput             `yaml:"claude"`
	Codex    *CodexInput              `yaml:"codex"`
	// Secrets names the variables the MCP configuration references as
	// ${VAR}; their values live in Smith's secret store, never here.
	Secrets []string `yaml:"secrets"`
	// Requires names tools the setup expects in the sandbox image.
	Requires []string `yaml:"requires"`
	// AllowSecretLike lists files whose names look like credentials but are
	// not; without an entry here such a file stops the capture.
	AllowSecretLike []string `yaml:"allow_secret_like"`
}

// OAuthMCPInput is one MCP server behind the gateway.
type OAuthMCPInput struct {
	URL string `yaml:"url"`
	// Tools is the allowlist of tool names; empty allows every tool.
	Tools []string `yaml:"tools"`
}

// ClaudeInput selects what Claude Code gets from the host.
type ClaudeInput struct {
	Instructions string   `yaml:"instructions"`
	Skills       []string `yaml:"skills"`
	Agents       []string `yaml:"agents"`
	SettingsKeys []string `yaml:"settings_keys"`
	Plugins      []string `yaml:"plugins"`
	// PermissionMode is the permission mode Claude starts in; empty keeps the
	// sandbox default, bypassPermissions (ADR-0010 addendum).
	PermissionMode string `yaml:"permission_mode"`
}

// CodexInput selects what Codex gets from the host.
type CodexInput struct {
	// Instructions is the global AGENTS.md; in a sandbox it becomes
	// $CODEX_HOME/AGENTS.md.
	Instructions string `yaml:"instructions"`
}

// FileEntry is one file of a revision. Content lives in the blob store under
// its hash; Mode is 0644 or 0755.
type FileEntry struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
	Mode   uint32 `json:"mode"`
}

// ClaudePart says what the claude/ tree of a revision holds.
type ClaudePart struct {
	Instructions   bool                       `json:"instructions,omitempty"`
	Skills         []string                   `json:"skills,omitempty"`
	Agents         []string                   `json:"agents,omitempty"`
	Settings       map[string]json.RawMessage `json:"settings,omitempty"`
	Plugins        []string                   `json:"plugins,omitempty"`
	PermissionMode string                     `json:"permission_mode,omitempty"`
}

// CodexPart says what the codex/ tree of a revision holds.
type CodexPart struct {
	Instructions bool `json:"instructions,omitempty"`
}

// OAuthServer is an MCP server the gateway reaches for a setup: its URL and
// the tools agents may call (empty: all).
type OAuthServer struct {
	URL   string   `json:"url"`
	Tools []string `json:"tools,omitempty"`
}

// Revision is the immutable content of one published setup version. Its ID
// is the hash of its canonical JSON form.
type Revision struct {
	Contract string      `json:"contract"`
	Setup    string      `json:"setup"`
	Files    []FileEntry `json:"files"`
	// Home lists the include entries relative to the home directory; each
	// maps /home/dev/<entry> onto home/<entry> of the mount.
	Home []string `json:"home"`
	// MCP and MCPServers describe mcp.json, which every agent gets.
	MCP        bool     `json:"mcp,omitempty"`
	MCPServers []string `json:"mcp_servers,omitempty"`
	// OAuthMCP lists the MCP servers of mcp.json that go through the
	// gateway; their mcp.json entries point at it.
	OAuthMCP map[string]OAuthServer `json:"oauth_mcp,omitempty"`
	Claude   *ClaudePart            `json:"claude,omitempty"`
	Codex    *CodexPart             `json:"codex,omitempty"`
	Secrets  []string               `json:"secrets,omitempty"`
	Requires []string               `json:"requires,omitempty"`
}

// TotalBytes sums the file sizes of a revision.
func (r *Revision) TotalBytes() int64 {
	var n int64
	for _, f := range r.Files {
		n += f.Size
	}
	return n
}
