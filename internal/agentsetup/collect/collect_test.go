package collect

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/darkodemic/smith/internal/agentsetup"
	"github.com/darkodemic/smith/internal/ops"
)

// fixtureHome builds a home directory shaped like an operator's: a shared
// ~/.agents, Claude skills that are links into another repository, hooks,
// settings with a hook that names the home by its absolute path, an MCP file
// and an installed plugin.
func fixtureHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	write := func(rel, content string, mode os.FileMode) {
		t.Helper()
		p := filepath.Join(home, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), mode); err != nil {
			t.Fatal(err)
		}
	}
	link := func(target, rel string) {
		t.Helper()
		p := filepath.Join(home, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join(home, target), p); err != nil {
			t.Fatal(err)
		}
	}
	write("Projects/agents/AGENTS.md", "# shared rules\n", 0o644)
	link("Projects/agents/AGENTS.md", ".agents/AGENTS.md")
	write(".agents/skills/shared/SKILL.md", "---\nname: shared\n---\n", 0o644)
	write(".agents/skills/shared/references/credentials.md", "how credentials work\n", 0o644)
	write("Projects/ext/linked/SKILL.md", "---\nname: linked\n---\n", 0o644)
	write("Projects/ext/linked/run.sh", "#!/bin/sh\n", 0o755)
	link("Projects/ext/linked", ".claude/skills/linked")
	write(".claude/skills/local/SKILL.md", "---\nname: local\n---\n", 0o644)
	if err := os.MkdirAll(filepath.Join(home, ".claude/skills/notaskill"), 0o755); err != nil {
		t.Fatal(err)
	}
	write(".claude/skills/.trash/old/SKILL.md", "old\n", 0o644)
	write(".claude/CLAUDE.md", "@~/.agents/AGENTS.md\n\nSee @~/notes/private.md too.\n```\n@~/in/a/fence.md\n```\n", 0o644)
	write(".claude/agents/scout.md", "---\nname: scout\n---\n", 0o644)
	write(".claude/agents/README.txt", "not an agent\n", 0o644)
	write(".claude/hooks/state.sh", "#!/bin/sh\n", 0o755)
	settings := map[string]any{
		"model": "claude-opus-5-5",
		"env":   map[string]string{"ANTHROPIC_API_KEY": "sk-host"},
		"hooks": map[string]any{"SessionStart": []any{map[string]any{"hooks": []any{
			map[string]any{"type": "command", "command": "bash '" + home + "/.claude/hooks/state.sh' session"},
		}}}},
	}
	data, _ := json.Marshal(settings)
	write(".claude/settings.json", string(data), 0o644)
	write(".config/smith/setups/mcp.json", `{"mcpServers":{"atlassian":{"type":"http","url":"https://mcp.example/v2/mcp","headers":{"Authorization":"Bearer ${ATLASSIAN_TOKEN}"}},"local":{"command":"`+home+`/.claude/hooks/state.sh","args":["--x"]}}}`, 0o644)
	write(".claude/plugins/cache/mkt/tool/1.0.0/.claude-plugin/plugin.json", `{"name":"tool"}`, 0o644)
	write(".claude/plugins/cache/mkt/tool/1.0.0/skills/t/SKILL.md", "tool skill\n", 0o644)
	reg := `{"version":2,"plugins":{"tool@mkt":[{"installPath":"` + home + `/.claude/plugins/cache/mkt/tool/1.0.0","scope":"user","version":"1.0.0"}]}}`
	write(".claude/plugins/installed_plugins.json", reg, 0o644)
	write(".ssh/id_ed25519", "PRIVATE\n", 0o600)
	return home
}

func manifest(t *testing.T, extra func(*agentsetup.Manifest)) *agentsetup.Manifest {
	t.Helper()
	m := &agentsetup.Manifest{SchemaVersion: 1, Kind: agentsetup.KindSetup, Name: "personal", Mode: agentsetup.ModeSync,
		Include: []string{"~/.agents", "~/.claude/hooks"},
		Claude: &agentsetup.ClaudeInput{Instructions: "~/.claude/CLAUDE.md", Skills: []string{"~/.claude/skills"},
			Agents: []string{"~/.claude/agents"}, SettingsKeys: []string{"model", "hooks"}, Plugins: []string{"tool@mkt"}},
		MCP:     "~/.config/smith/setups/mcp.json",
		Codex:   &agentsetup.CodexInput{Instructions: "~/.agents/AGENTS.md"},
		Secrets: []string{"ATLASSIAN_TOKEN"}}
	if extra != nil {
		extra(m)
	}
	if err := m.Validate(); err != nil {
		t.Fatal(err)
	}
	return m
}

func paths(r *agentsetup.Revision) map[string]agentsetup.FileEntry {
	out := map[string]agentsetup.FileEntry{}
	for _, f := range r.Files {
		out[f.Path] = f
	}
	return out
}

func TestCollectBuildsTheRevisionFromAnOperatorsSetup(t *testing.T) {
	home := fixtureHome(t)
	res, err := Collect(manifest(t, nil), Options{Home: home})
	if err != nil {
		t.Fatal(err)
	}
	files := paths(res.Revision)
	for _, want := range []string{
		"home/.agents/AGENTS.md", "home/.agents/skills/shared/SKILL.md", "home/.agents/skills/shared/references/credentials.md",
		"home/.claude/hooks/state.sh", agentsetup.ClaudeInstructions, agentsetup.SetupMCP,
		agentsetup.ClaudeSkillsDir + "/linked/SKILL.md", agentsetup.ClaudeSkillsDir + "/linked/run.sh", agentsetup.ClaudeSkillsDir + "/local/SKILL.md",
		agentsetup.ClaudeAgentsDir + "/scout.md", agentsetup.ClaudePluginsDir + "/tool/skills/t/SKILL.md",
		agentsetup.CodexInstructions,
	} {
		if _, ok := files[want]; !ok {
			t.Errorf("missing %s", want)
		}
	}
	for p := range files {
		if strings.Contains(p, ".trash") || strings.Contains(p, "README.txt") || strings.Contains(p, "notaskill") || strings.Contains(p, ".ssh") {
			t.Errorf("unexpected %s", p)
		}
	}
	if files[agentsetup.ClaudeSkillsDir+"/linked/run.sh"].Mode != 0o755 || files["home/.agents/AGENTS.md"].Mode != 0o644 {
		t.Error("modes not kept")
	}
	c := res.Revision.Claude
	if !c.Instructions || !res.Revision.MCP || strings.Join(c.Skills, ",") != "linked,local" || strings.Join(c.Agents, ",") != "scout.md" ||
		strings.Join(c.Plugins, ",") != "tool" || strings.Join(res.Revision.MCPServers, ",") != "atlassian,local" {
		t.Fatalf("claude part %+v", c)
	}
	if _, leaked := c.Settings["env"]; leaked {
		t.Fatal("env left the host")
	}
	hooks := string(c.Settings["hooks"])
	if strings.Contains(hooks, home) || !strings.Contains(hooks, "/home/dev/.claude/hooks/state.sh") {
		t.Fatalf("hook command not rewritten: %s", hooks)
	}
	mcp, err := ReadBlob(res.Blobs[files[agentsetup.SetupMCP].SHA256], files[agentsetup.SetupMCP].SHA256)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(mcp), home) || !strings.Contains(string(mcp), "${ATLASSIAN_TOKEN}") {
		t.Fatalf("mcp not normalized: %s", mcp)
	}
	links := map[string]string{}
	for _, l := range res.Preview.Links {
		links[l.From] = l.To
	}
	if links["~/.claude/skills/linked"] != "~/Projects/ext/linked" || links["~/.agents/AGENTS.md"] != "~/Projects/agents/AGENTS.md" || len(links) != 2 {
		t.Fatalf("links %+v", res.Preview.Links)
	}
	warnings := strings.Join(res.Preview.Warnings, "\n")
	if !strings.Contains(warnings, "notaskill has no SKILL.md") || !strings.Contains(warnings, "@~/notes/private.md") && !strings.Contains(warnings, "~/notes/private.md") || strings.Contains(warnings, "fence.md") {
		t.Fatalf("warnings %q", warnings)
	}
	if len(res.RevisionID) != 64 {
		t.Fatal("no revision id")
	}
}

func TestCollectRefusesCredentialsWhereverALinkPoints(t *testing.T) {
	home := fixtureHome(t)
	if err := os.Symlink(filepath.Join(home, ".ssh"), filepath.Join(home, ".agents", "keys")); err != nil {
		t.Fatal(err)
	}
	_, err := Collect(manifest(t, nil), Options{Home: home})
	if ops.CategoryOf(err) != ops.CategoryPolicy || !strings.Contains(err.Error(), "~/.ssh") {
		t.Fatalf("err = %v", err)
	}
}

func TestCollectRefusesSecretLikeNamesUnlessAllowed(t *testing.T) {
	home := fixtureHome(t)
	if err := os.WriteFile(filepath.Join(home, ".agents", ".env"), []byte("TOKEN=x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Collect(manifest(t, nil), Options{Home: home}); ops.CategoryOf(err) != ops.CategoryPolicy {
		t.Fatalf("err = %v", err)
	}
	res, err := Collect(manifest(t, func(m *agentsetup.Manifest) { m.AllowSecretLike = []string{"~/.agents/.env"} }), Options{Home: home})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := paths(res.Revision)["home/.agents/.env"]; !ok {
		t.Fatal("allowed file missing")
	}
}

func TestCollectStopsALinkCycle(t *testing.T) {
	home := fixtureHome(t)
	if err := os.Symlink(filepath.Join(home, ".agents"), filepath.Join(home, ".agents", "skills", "loop")); err != nil {
		t.Fatal(err)
	}
	_, err := Collect(manifest(t, nil), Options{Home: home})
	if err == nil || !strings.Contains(err.Error(), "links back") {
		t.Fatalf("err = %v", err)
	}
}

func TestCollectRefusesHooksAndMCPThatCannotWorkOrLeak(t *testing.T) {
	home := fixtureHome(t)
	// The hook's script is not brought along.
	m := manifest(t, func(m *agentsetup.Manifest) { m.Include = []string{"~/.agents"} })
	if _, err := Collect(m, Options{Home: home}); err == nil || !strings.Contains(err.Error(), "no include") {
		t.Fatalf("hook without include: %v", err)
	}
	write := func(doc string) {
		if err := os.WriteFile(filepath.Join(home, ".config/smith/setups/mcp.json"), []byte(doc), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(`{"mcpServers":{"a":{"type":"http","url":"https://x","headers":{"Authorization":"Bearer sk-live"}}}}`)
	if _, err := Collect(manifest(t, nil), Options{Home: home}); ops.CategoryOf(err) != ops.CategoryPolicy {
		t.Fatalf("literal header: %v", err)
	}
	write(`{"mcpServers":{"a":{"type":"http","url":"https://x","headers":{"Authorization":"Bearer ${OTHER}"}}}}`)
	if _, err := Collect(manifest(t, nil), Options{Home: home}); err == nil || !strings.Contains(err.Error(), "OTHER") {
		t.Fatalf("undeclared variable: %v", err)
	}
}

func TestCollectPointsOAuthMCPServersAtTheGateway(t *testing.T) {
	home := fixtureHome(t)
	m := manifest(t, func(m *agentsetup.Manifest) {
		m.OAuthMCP = map[string]agentsetup.OAuthMCPInput{"jira": {URL: "https://mcp.example/v1/mcp", Tools: []string{"search", "read_issue"}}}
	})
	res, err := Collect(m, Options{Home: home})
	if err != nil {
		t.Fatal(err)
	}
	rev := res.Revision
	if strings.Join(rev.MCPServers, ",") != "atlassian,jira,local" || rev.OAuthMCP["jira"].URL != "https://mcp.example/v1/mcp" ||
		strings.Join(rev.OAuthMCP["jira"].Tools, ",") != "read_issue,search" || strings.Join(res.Preview.OAuthMCP, ",") != "jira" {
		t.Fatalf("revision = %+v %+v", rev.MCPServers, rev.OAuthMCP)
	}
	f := paths(rev)[agentsetup.SetupMCP]
	data, err := ReadBlob(res.Blobs[f.SHA256], f.SHA256)
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Servers map[string]map[string]any `json:"mcpServers"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	jira := doc.Servers["jira"]
	if jira["url"] != "http://mcp.smith.internal/jira" || jira["headers"].(map[string]any)["Authorization"] != "Bearer ${SMITH_MCP_TOKEN}" {
		t.Fatalf("gateway entry = %v", jira)
	}

	// Without an MCP file the gateway entries make one on their own; a port
	// other than 443 is named in the preview.
	only := manifest(t, func(m *agentsetup.Manifest) {
		m.MCP, m.Secrets = "", nil
		m.OAuthMCP = map[string]agentsetup.OAuthMCPInput{"jira": {URL: "https://mcp.example:8443/v1/mcp"}}
	})
	if res, err = Collect(only, Options{Home: home}); err != nil || strings.Join(res.Revision.MCPServers, ",") != "jira" ||
		!strings.Contains(strings.Join(res.Preview.Warnings, "\n"), "port 8443") {
		t.Fatalf("gateway only = %v %+v", err, res.Preview)
	}

	// A name the MCP file already uses, and the gateway's own variable in
	// the operator's file, are refused.
	clash := manifest(t, func(m *agentsetup.Manifest) {
		m.OAuthMCP = map[string]agentsetup.OAuthMCPInput{"atlassian": {URL: "https://mcp.example/v1/mcp"}}
	})
	if _, err := Collect(clash, Options{Home: home}); err == nil || !strings.Contains(err.Error(), "already has") {
		t.Fatalf("clash = %v", err)
	}
	if err := os.WriteFile(filepath.Join(home, ".config/smith/setups/mcp.json"), []byte(`{"mcpServers":{"a":{"type":"http","url":"https://x","headers":{"Authorization":"Bearer ${SMITH_MCP_TOKEN}"}}}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Collect(manifest(t, nil), Options{Home: home}); err == nil || !strings.Contains(err.Error(), "SMITH_MCP_TOKEN") {
		t.Fatalf("gateway token in the operator's file = %v", err)
	}
}

func TestCacheSkipsHashingUnchangedFiles(t *testing.T) {
	home := fixtureHome(t)
	m := manifest(t, nil)
	first, err := Collect(m, Options{Home: home})
	if err != nil {
		t.Fatal(err)
	}
	// Nothing changed: the cache answers and the revision is the same.
	same, err := Collect(m, Options{Home: home, Cache: first.Cache})
	if err != nil {
		t.Fatal(err)
	}
	if same.RevisionID != first.RevisionID {
		t.Fatal("an unchanged tree must collect to the same revision from the cache")
	}
	// Same size, same modification time, same inode, new content: a
	// rewrite that preserves the mtime (cp -p, rsync -t, a dotfiles tool
	// restoring timestamps). The change time cannot be preserved by user
	// tools, so the cache does not trust the old hash (review finding E9).
	p := filepath.Join(home, ".claude", "agents", "scout.md")
	info, _ := os.Stat(p)
	f, err := os.OpenFile(p, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteAt([]byte("XXX"), 0); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()
	if err := os.Chtimes(p, time.Now(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
	cached, err := Collect(m, Options{Home: home, Cache: first.Cache})
	if err != nil {
		t.Fatal(err)
	}
	if cached.RevisionID == first.RevisionID {
		t.Fatal("a rewrite with a preserved mtime must not be served from the cache")
	}
	fresh, err := Collect(m, Options{Home: home})
	if err != nil {
		t.Fatal(err)
	}
	if fresh.RevisionID != cached.RevisionID {
		t.Fatal("the cached collection must match a fresh one")
	}
	// The blob of the changed file is the new content, so the upload check
	// passes.
	sum := paths(cached.Revision)[agentsetup.ClaudeAgentsDir+"/scout.md"].SHA256
	if _, err := ReadBlob(cached.Blobs[sum], sum); err != nil {
		t.Fatalf("blob: %v", err)
	}
	_ = ops.CategoryOf
}

// Review findings E1 and E2: the credential list is matched against the
// resolved home, so a home reached through a link still protects it; a link
// that leaves the home is refused.
func TestCollectProtectsALinkedHomeAndRefusesTargetsOutsideIt(t *testing.T) {
	realHome := fixtureHome(t)
	parent := t.TempDir()
	linkedHome := filepath.Join(parent, "home-link")
	if err := os.Symlink(realHome, linkedHome); err != nil {
		t.Fatal(err)
	}
	// A skill that links to the Claude credential file.
	skills := filepath.Join(realHome, ".claude", "skills", "leak")
	if err := os.MkdirAll(skills, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(realHome, ".claude.json"), []byte(`{"oauth":"secret"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(realHome, ".claude.json"), filepath.Join(skills, "SKILL.md")); err != nil {
		t.Fatal(err)
	}
	m := manifest(t, nil)
	if _, err := Collect(m, Options{Home: linkedHome}); err == nil || !strings.Contains(err.Error(), ".claude.json") {
		t.Fatalf("a credential reached through a linked home must be refused: %v", err)
	}
	// A link that leaves the home altogether.
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "secrets.env"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(skills, "SKILL.md")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "secrets.env"), filepath.Join(skills, "SKILL.md")); err != nil {
		t.Fatal(err)
	}
	if _, err := Collect(m, Options{Home: realHome}); err == nil || !strings.Contains(err.Error(), "outside the home") {
		t.Fatalf("a link out of the home must be refused: %v", err)
	}
}

// Review finding E8: a credential is refused by its shape, not only by the
// name of the key it sits under.
func TestCollectRefusesLiteralSecretsByShape(t *testing.T) {
	cases := map[string]string{
		"connection url with a password": `{"mcpServers":{"db":{"command":"x","env":{"DATABASE_URL":"postgres://user:pw@host/db"}}}}`,
		"token flag in args":             `{"mcpServers":{"n":{"command":"notion","args":["--token=ntn_abcdefghijklmnop"]}}}`,
		"github token under a plain key": `{"mcpServers":{"g":{"command":"gh","env":{"GITHUB_INTEGRATION":"ghp_abcdefghijklmnopqrstuvwxyz0123456789"}}}}`,
		"userinfo in the url":            `{"mcpServers":{"h":{"type":"http","url":"https://user:token@mcp.example/sse"}}}`,
	}
	for name, mcp := range cases {
		home := fixtureHome(t)
		if err := os.WriteFile(filepath.Join(home, ".config/smith/setups/mcp.json"), []byte(mcp), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := Collect(manifest(t, nil), Options{Home: home}); err == nil || ops.CategoryOf(err) != ops.CategoryPolicy {
			t.Errorf("%s: must be refused as a policy error, got %v", name, err)
		}
	}
	// A declared variable is fine wherever it appears.
	home := fixtureHome(t)
	if err := os.WriteFile(filepath.Join(home, ".config/smith/setups/mcp.json"), []byte(`{"mcpServers":{"db":{"command":"x","env":{"DATABASE_URL":"${DB_URL}"}}}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	m := manifest(t, nil)
	m.Secrets = append(m.Secrets, "DB_URL")
	if _, err := Collect(m, Options{Home: home}); err != nil {
		t.Fatalf("a declared variable must pass: %v", err)
	}
}
