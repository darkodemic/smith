package agentsetup

import (
	"encoding/json"
	"strings"
	"testing"
)

const goodManifest = `schema_version: 1
kind: AgentSetup
name: personal
mode: sync
include:
  - ~/.agents
  - ~/.claude/hooks
claude:
  instructions: ~/.claude/CLAUDE.md
  skills: [~/.claude/skills]
  agents: [~/.claude/agents]
  settings_keys: [model, hooks]
  plugins: [cloudflare@cloudflare]
mcp: ~/.config/smith-mcp.json
codex:
  instructions: ~/.codex/AGENTS.md
secrets: [ATLASSIAN_TOKEN]
requires: [node]
oauth_mcp:
  jira:
    url: https://mcp.example.com/v1/mcp
    tools: [search, getJiraIssue]
`

func TestParseManifestAcceptsTheDocumentedShape(t *testing.T) {
	m, err := ParseManifest([]byte(goodManifest))
	if err != nil {
		t.Fatal(err)
	}
	if m.Name != "personal" || m.Mode != ModeSync || len(m.Include) != 2 || m.Claude == nil || len(m.Claude.Plugins) != 1 ||
		len(m.OAuthMCP["jira"].Tools) != 2 {
		t.Fatalf("parsed %+v", m)
	}
}

func TestParseManifestRefusesWhatLeaksOrBreaksASandbox(t *testing.T) {
	edits := map[string]func(string) string{
		"unknown field": func(s string) string { return s + "extra: 1\n" },
		"bad mode":      func(s string) string { return strings.Replace(s, "mode: sync", "mode: follow", 1) },
		"whole home":    func(s string) string { return strings.Replace(s, "~/.agents", "~/", 1) },
		"absolute path": func(s string) string { return strings.Replace(s, "~/.agents", "/home/x/.agents", 1) },
		"denied settings key": func(s string) string {
			return strings.Replace(s, "[model, hooks]", "[model, env]", 1)
		},
		"ssh":               func(s string) string { return strings.Replace(s, "~/.agents", "~/.ssh", 1) },
		"agent home state":  func(s string) string { return strings.Replace(s, "~/.agents", "~/.claude/projects", 1) },
		"claude home whole": func(s string) string { return strings.Replace(s, "~/.agents", "~/.claude", 1) },
		"overlap":           func(s string) string { return strings.Replace(s, "~/.claude/hooks", "~/.agents/skills", 1) },
		"traversal":         func(s string) string { return strings.Replace(s, "~/.agents", "~/x/../.ssh", 1) },
		"literal plugin":    func(s string) string { return strings.Replace(s, "cloudflare@cloudflare", "cloudflare", 1) },
		"lowercase secret var": func(s string) string {
			return strings.Replace(s, "ATLASSIAN_TOKEN", "atlassian_token", 1)
		},
		"oauth over http": func(s string) string {
			return strings.Replace(s, "https://mcp.example.com", "http://mcp.example.com", 1)
		},
		"oauth to the gateway": func(s string) string {
			return strings.Replace(s, "https://mcp.example.com", "https://mcp.smith.internal", 1)
		},
		"oauth credentials in url": func(s string) string {
			return strings.Replace(s, "https://mcp.example.com", "https://u:p@mcp.example.com", 1)
		},
		"oauth bad tool":  func(s string) string { return strings.Replace(s, "getJiraIssue", "get issue", 1) },
		"oauth bad name":  func(s string) string { return strings.Replace(s, "  jira:", "  ji/ra:", 1) },
		"gateway secret":  func(s string) string { return strings.Replace(s, "ATLASSIAN_TOKEN", "SMITH_MCP_TOKEN", 1) },
		"oauth dup tools": func(s string) string { return strings.Replace(s, "getJiraIssue", "search", 1) },
	}
	for name, edit := range edits {
		doc := edit(goodManifest)
		if _, err := ParseManifest([]byte(doc)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestParseManifestRefusesAnchors(t *testing.T) {
	doc := goodManifest + "requires: &r [node]\n"
	if _, err := ParseManifest([]byte(doc)); err == nil {
		t.Fatal("anchor accepted")
	}
}

func revisionFixture() *Revision {
	return &Revision{
		Contract: Contract,
		Setup:    "personal",
		Home:     []string{".agents"},
		Files: []FileEntry{
			{Path: "home/.agents/AGENTS.md", SHA256: strings.Repeat("a", 64), Size: 10, Mode: 0o644},
			{Path: ClaudeInstructions, SHA256: strings.Repeat("b", 64), Size: 5, Mode: 0o644},
			{Path: ClaudeSkillsDir + "/demo/SKILL.md", SHA256: strings.Repeat("c", 64), Size: 5, Mode: 0o644},
			{Path: ClaudeSkillsDir + "/demo/run.sh", SHA256: strings.Repeat("d", 64), Size: 5, Mode: 0o755},
			{Path: ClaudeAgentsDir + "/scout.md", SHA256: strings.Repeat("e", 64), Size: 5, Mode: 0o644},
		},
		Claude: &ClaudePart{Instructions: true, Skills: []string{"demo"}, Agents: []string{"scout.md"},
			Settings: map[string]json.RawMessage{"model": json.RawMessage(`"claude-opus-5-5"`)}},
	}
}

func TestRevisionValidatesAndHasAStableID(t *testing.T) {
	r := revisionFixture()
	if err := r.Validate(); err != nil {
		t.Fatal(err)
	}
	id1, _ := r.ID()
	// Reordering lists does not change the content address.
	r.Files[0], r.Files[4] = r.Files[4], r.Files[0]
	id2, _ := r.ID()
	if id1 != id2 || len(id1) != 64 {
		t.Fatalf("ids %s %s", id1, id2)
	}
	r.Files[1].SHA256 = strings.Repeat("f", 64)
	if id3, _ := r.ID(); id3 == id1 {
		t.Fatal("content change kept the id")
	}
}

func TestRevisionRefusesInconsistentOrUnsafeContent(t *testing.T) {
	cases := map[string]func(*Revision){
		"wrong contract":     func(r *Revision) { r.Contract = "setup-0" },
		"path outside parts": func(r *Revision) { r.Files[0].Path = "etc/passwd" },
		"home file without entry": func(r *Revision) {
			r.Files[0].Path = "home/.bashrc-other"
		},
		"traversal":   func(r *Revision) { r.Files[0].Path = "home/.agents/../../x" },
		"bad mode":    func(r *Revision) { r.Files[0].Mode = 0o777 },
		"too big":     func(r *Revision) { r.Files[0].Size = MaxFileBytes + 1 },
		"bad hash":    func(r *Revision) { r.Files[0].SHA256 = "x" },
		"denied home": func(r *Revision) { r.Home = []string{".ssh"}; r.Files[0].Path = "home/.ssh/id" },
		"undeclared skill": func(r *Revision) {
			r.Files = append(r.Files, FileEntry{Path: ClaudeSkillsDir + "/other/SKILL.md", SHA256: strings.Repeat("a", 64), Size: 1, Mode: 0o644})
		},
		"skill without SKILL.md": func(r *Revision) { r.Claude.Skills = append(r.Claude.Skills, "ghost") },
		"instructions flag":      func(r *Revision) { r.Claude.Instructions = false },
		"denied setting": func(r *Revision) {
			r.Claude.Settings["apiKeyHelper"] = json.RawMessage(`"x"`)
		},
		"file and directory": func(r *Revision) {
			r.Files = append(r.Files, FileEntry{Path: "home/.agents/AGENTS.md/inner", SHA256: strings.Repeat("a", 64), Size: 1, Mode: 0o644})
		},
		"claude files without part": func(r *Revision) { r.Claude = nil },
	}
	for name, edit := range cases {
		r := revisionFixture()
		edit(r)
		if err := r.Validate(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}
