package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/darkodemic/smith/internal/agentsetup"
	"github.com/darkodemic/smith/internal/mcpoauth"
	"github.com/darkodemic/smith/internal/mcpoauth/oauthtest"
	"github.com/darkodemic/smith/internal/store"
)

// setupFixture gives the harness home an operator setup: shared agent
// instructions, a skill, a hook, settings with a credential that must stay
// on the host, and one file larger than a blob request.
func setupFixture(t *testing.T, h *cliHarness) []byte {
	t.Helper()
	big := bytes.Repeat([]byte("0123456789abcdef"), (3*agentsetup.BlobBatchBytes)/16)
	files := map[string]string{
		".agents/AGENTS.md":             "# shared rules\n",
		".agents/big.bin":               string(big),
		".claude/CLAUDE.md":             "@~/.agents/AGENTS.md\n",
		".claude/skills/demo/SKILL.md":  "---\nname: demo\n---\nv1\n",
		".claude/hooks/state.sh":        "#!/bin/sh\n",
		".claude/settings.json":         `{"model":"claude-opus-5-5","env":{"ANTHROPIC_API_KEY":"sk-ant-FIXTURE-SECRET"},"hooks":{"SessionStart":[{"hooks":[{"type":"command","command":"bash ~/.claude/hooks/state.sh"}]}]}}`,
		".claude/.credentials.json":     `{"token":"sk-ant-oat01-FIXTURE-SECRET"}`,
		".claude/projects/-w/conv.json": "history\n",
	}
	for rel, content := range files {
		p := filepath.Join(h.home, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return big
}

func TestAgentSetupInitPushListShowAndRemove(t *testing.T) {
	h := newCLIHarness(t)
	big := setupFixture(t, h)

	out := h.mustRunAll("setup", "init", "personal")
	manifest := filepath.Join(h.home, ".config", "smith", "setups", "personal.yaml")
	data, err := os.ReadFile(manifest)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"- ~/.agents", "- ~/.claude/hooks", "instructions: ~/.claude/CLAUDE.md", "skills: [~/.claude/skills]", "settings_keys: [model, hooks]", "mode: sync"} {
		if !strings.Contains(string(data), want) {
			t.Fatalf("manifest lacks %q:\n%s", want, data)
		}
	}
	if !strings.Contains(out, "smith setup push personal --dry-run") {
		t.Fatalf("init = %s", out)
	}
	if _, errOut, code := h.run("setup", "init", "personal"); code == 0 || !strings.Contains(errOut, "already exists") {
		t.Fatalf("second init: %d %s", code, errOut)
	}

	// A dry run shows what leaves the device and publishes nothing.
	dry := h.mustRunAll("setup", "push", "personal", "--dry-run")
	for _, want := range []string{"setup personal (sync): 5 files", "home:      ~/.agents, ~/.claude/hooks", "claude:    instructions, 1 skill", "settings:  hooks, model", "dry run: nothing was published"} {
		if !strings.Contains(dry, want) {
			t.Fatalf("dry run lacks %q:\n%s", want, dry)
		}
	}
	if list := h.mustRun("setup", "list"); !strings.Contains(list, "not published") {
		t.Fatalf("list before publish = %s", list)
	}
	// The first publish needs a confirmation; without a terminal it is refused.
	if _, errOut, code := h.run("setup", "push", "personal"); code == 0 || !strings.Contains(errOut, "--yes") {
		t.Fatalf("first push without a terminal: %d %s", code, errOut)
	}
	pushed := h.mustRunAll("setup", "push", "personal", "--yes")
	if !strings.Contains(pushed, "setup personal published: revision") {
		t.Fatalf("push = %s", pushed)
	}
	if again := h.mustRunAll("setup", "push", "personal"); !strings.Contains(again, "setup personal is up to date") {
		t.Fatalf("second push = %s", again)
	}

	// The workstation has the content, split into pieces on the way, and
	// nothing the host must keep.
	blobDir := filepath.Join(h.stateDir(), "setups", "blobs")
	sum := sha256.Sum256(big)
	stored, err := os.ReadFile(filepath.Join(blobDir, hex.EncodeToString(sum[:])))
	if err != nil || !bytes.Equal(stored, big) {
		t.Fatalf("large file did not arrive whole: %v", err)
	}
	entries, _ := os.ReadDir(blobDir)
	for _, e := range entries {
		b, _ := os.ReadFile(filepath.Join(blobDir, e.Name()))
		if bytes.Contains(b, []byte("FIXTURE-SECRET")) || bytes.Contains(b, []byte("history")) {
			t.Fatalf("blob %s carries host-only content", e.Name())
		}
	}
	db, _ := os.ReadFile(filepath.Join(h.stateDir(), "registry.sqlite"))
	if bytes.Contains(db, []byte("FIXTURE-SECRET")) {
		t.Fatal("a host credential reached the registry")
	}

	// A change on the host shows in diff and becomes a new revision; create
	// publishes it on its own (mode sync).
	skill := filepath.Join(h.home, ".claude", "skills", "demo", "SKILL.md")
	if err := os.WriteFile(skill, []byte("---\nname: demo\n---\nv2, longer\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if diff := h.mustRun("setup", "diff", "personal"); !strings.Contains(diff, "~ claude/.claude/skills/demo/SKILL.md") {
		t.Fatalf("diff = %s", diff)
	}
	created := h.mustRunAll("create", "demo", "--agent", "fake")
	if !strings.Contains(created, "setup personal published: revision") {
		t.Fatalf("create did not publish the changed setup:\n%s", created)
	}
	if again := h.mustRunAll("create", "demo2", "--agent", "fake"); strings.Contains(again, "setup personal") {
		t.Fatalf("an unchanged setup was mentioned:\n%s", again)
	}

	var detail agentsetup.Detail
	h.runJSON(&detail, "setup", "show", "personal", "--files")
	if len(detail.History) != 2 || detail.Claude == nil || strings.Join(detail.Claude.Skills, ",") != "demo" || len(detail.FileList) != 5 {
		t.Fatalf("show = %+v", detail)
	}
	h.mustRun("setup", "default", "personal")
	if list := h.mustRun("setup", "list"); !strings.Contains(list, "default") {
		t.Fatalf("list after default = %s", list)
	}
	if _, errOut, code := h.run("setup", "default"); code == 0 || !strings.Contains(errOut, "--none") {
		t.Fatalf("default without a name: %d %s", code, errOut)
	}

	removed := h.mustRunAll("setup", "remove", "personal", "--yes")
	if !strings.Contains(removed, "removed setup personal (2 revisions)") || !strings.Contains(removed, "stays on this device") {
		t.Fatalf("remove = %s", removed)
	}
	if entries, _ := os.ReadDir(blobDir); len(entries) != 0 {
		t.Fatalf("%d blobs left after the only setup was removed", len(entries))
	}
	if list := h.mustRun("setup", "list"); !strings.Contains(list, "not published") {
		t.Fatalf("list after remove = %s", list)
	}
}

func TestAgentSetupPushRefusesWhatMustStayOnTheHost(t *testing.T) {
	h := newCLIHarness(t)
	setupFixture(t, h)
	dir := filepath.Join(h.home, ".config", "smith", "setups")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	write := func(doc string) {
		if err := os.WriteFile(filepath.Join(dir, "bad.yaml"), []byte(doc), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	base := "schema_version: 1\nkind: AgentSetup\nname: bad\nmode: sync\n"
	write(base + "include: [~/.claude]\n")
	if _, errOut, code := h.run("setup", "push", "bad", "--dry-run"); code == 0 || !strings.Contains(errOut, "history, state and credentials") {
		t.Fatalf("whole ~/.claude: %d %s", code, errOut)
	}
	write(base + "claude:\n  settings_keys: [env]\n")
	if _, errOut, code := h.run("setup", "push", "bad", "--dry-run"); code == 0 || !strings.Contains(errOut, "never leaves the host") {
		t.Fatalf("env key: %d %s", code, errOut)
	}
	if err := os.Symlink(filepath.Join(h.home, ".claude", ".credentials.json"), filepath.Join(h.home, ".agents", "creds")); err != nil {
		t.Fatal(err)
	}
	write(base + "include: [~/.agents]\n")
	if _, errOut, code := h.run("setup", "push", "bad", "--dry-run"); code == 0 || !strings.Contains(errOut, "never enters a sandbox") {
		t.Fatalf("link to credentials: %d %s", code, errOut)
	}
}

func TestAgentSetupBindsSandboxesThroughCreateBindAndRemove(t *testing.T) {
	h := newCLIHarness(t)
	setupFixture(t, h)
	h.mustRun("setup", "init", "personal")
	h.mustRun("setup", "push", "personal", "--yes")

	if _, errOut, code := h.run("create", "x", "--agent", "fake", "--setup", "ghost"); code == 0 || !strings.Contains(errOut, "not published") {
		t.Fatalf("unknown setup: %d %s", code, errOut)
	}
	h.mustRun("create", "demo", "--agent", "fake", "--setup", "personal")
	if out := h.mustRun("inspect", "demo"); !strings.Contains(out, "agent setup") || !strings.Contains(out, "personal, from the next start (flag)") {
		t.Fatalf("inspect = %s", out)
	}
	var detail agentsetup.Detail
	h.runJSON(&detail, "setup", "show", "personal")
	if strings.Join(detail.Sandboxes, ",") != "demo" {
		t.Fatalf("show sandboxes = %v", detail.Sandboxes)
	}
	if _, errOut, code := h.run("setup", "remove", "personal", "--yes"); code == 0 || !strings.Contains(errOut, "used by demo") {
		t.Fatalf("remove while bound: %d %s", code, errOut)
	}
	out := h.mustRunAll("setup", "bind", "demo", "--none")
	if !strings.Contains(out, "demo has no setup from its next start") {
		t.Fatalf("bind --none = %s", out)
	}
	h.mustRun("setup", "bind", "demo", "personal")
	removed := h.mustRunAll("setup", "remove", "personal", "--yes", "--force")
	if !strings.Contains(removed, "demo start without a setup from now on") {
		t.Fatalf("remove --force = %s", removed)
	}
	if out := h.mustRun("inspect", "demo"); strings.Contains(out, "agent setup") {
		t.Fatalf("inspect after remove = %s", out)
	}
}

func TestAgentSetupSecretsAreStoredButNeverShown(t *testing.T) {
	h := newCLIHarness(t)
	setupFixture(t, h)
	dir := filepath.Join(h.home, ".config", "smith", "setups")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	mcp := `{"mcpServers":{"atlassian":{"type":"http","url":"https://mcp.example/v2/mcp","headers":{"Authorization":"Bearer ${ATLASSIAN_TOKEN}"}}}}`
	if err := os.WriteFile(filepath.Join(dir, "personal.mcp.json"), []byte(mcp), 0o600); err != nil {
		t.Fatal(err)
	}
	manifest := "schema_version: 1\nkind: AgentSetup\nname: personal\nmode: sync\ninclude: [~/.agents]\nmcp: ~/.config/smith/setups/personal.mcp.json\nsecrets: [ATLASSIAN_TOKEN]\n"
	if err := os.WriteFile(filepath.Join(dir, "personal.yaml"), []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}
	h.mustRun("setup", "push", "personal", "--yes")
	if list := h.mustRun("setup", "secret", "list", "personal"); !strings.Contains(list, "ATLASSIAN_TOKEN") || !strings.Contains(list, "missing") {
		t.Fatalf("list before set = %s", list)
	}
	if _, errOut, code := h.runStdin("x", "setup", "secret", "set", "personal", "OTHER", "--from-stdin"); code == 0 || !strings.Contains(errOut, "does not declare") {
		t.Fatalf("undeclared secret: %d %s", code, errOut)
	}
	out := h.mustRunStdinAll("tok-FIXTURE-VALUE\n", "setup", "secret", "set", "personal", "ATLASSIAN_TOKEN", "--from-stdin")
	if !strings.Contains(out, "stored ATLASSIAN_TOKEN for setup personal (generation 1)") || strings.Contains(out, "FIXTURE-VALUE") {
		t.Fatalf("set = %s", out)
	}
	if list := h.mustRun("setup", "secret", "list", "personal"); !strings.Contains(list, "set (generation 1)") || strings.Contains(list, "FIXTURE") {
		t.Fatalf("list after set = %s", list)
	}
	db, _ := os.ReadFile(filepath.Join(h.stateDir(), "registry.sqlite"))
	if bytes.Contains(db, []byte("FIXTURE-VALUE")) {
		t.Fatal("a secret value reached the registry")
	}
	h.mustRun("setup", "secret", "remove", "personal", "ATLASSIAN_TOKEN")
	if list := h.mustRun("setup", "secret", "list", "personal"); !strings.Contains(list, "missing") {
		t.Fatalf("list after remove = %s", list)
	}
}

func TestAgentSetupOAuthLoginStoresAGrantTheOperatorNeverSeesAgain(t *testing.T) {
	h := newCLIHarness(t)
	setupFixture(t, h)
	fake := oauthtest.New(oauthtest.Options{})
	t.Cleanup(fake.Close)
	mcpoauth.ForTestsAllowLoopbackHTTP = true
	t.Cleanup(func() { mcpoauth.ForTestsAllowLoopbackHTTP = false })
	dir := filepath.Join(h.home, ".config", "smith", "setups")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	manifest := "schema_version: 1\nkind: AgentSetup\nname: personal\nmode: sync\ninclude: [~/.agents]\noauth_mcp:\n  jira:\n    url: " + fake.MCP + "\n    tools: [search]\n"
	if err := os.WriteFile(filepath.Join(dir, "personal.yaml"), []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}
	h.mustRun("setup", "push", "personal", "--yes")

	// The browser is a client that follows the redirect to the loopback
	// callback.
	oldTTY, oldOpener := stdinIsTerminal, browserOpener
	t.Cleanup(func() { stdinIsTerminal, browserOpener = oldTTY, oldOpener })
	stdinIsTerminal = func() bool { return true }
	browserOpener = func() func(string) error { return oauthtest.FollowAuthorize }

	out, errOut, code := h.run("setup", "oauth", "login", "personal", "jira")
	if code != 0 || !strings.Contains(out+errOut, "granted setup personal access to jira") || !strings.Contains(out+errOut, "opened in your browser") ||
		!strings.Contains(out+errOut, "scope asked for: read") ||
		!strings.Contains(out, fake.Base+"/authorize?") {
		t.Fatalf("login = %d %s %s", code, out, errOut)
	}
	list := h.mustRun("setup", "oauth", "list")
	if !strings.Contains(list, "personal") || !strings.Contains(list, "jira") || !strings.Contains(list, "active") || !strings.Contains(list, fake.MCP) {
		t.Fatalf("list = %s", list)
	}
	db, _ := os.ReadFile(filepath.Join(h.stateDir(), "registry.sqlite"))
	if bytes.Contains(db, []byte("access_token")) || strings.Contains(fake.Auth, "Bearer") && bytes.Contains(db, []byte(strings.TrimPrefix(fake.Auth, "Bearer "))) {
		t.Fatal("a token reached the registry")
	}
	if _, errOut, code := h.run("setup", "oauth", "login", "personal", "github"); code == 0 || !strings.Contains(errOut, "no oauth_mcp server github") {
		t.Fatalf("unknown server = %d %s", code, errOut)
	}
	h.mustRun("setup", "oauth", "remove", "personal", "jira")
	if out, errOut, _ := h.run("setup", "oauth", "list", "personal"); !strings.Contains(out+errOut, "no OAuth grants") {
		t.Fatalf("list after remove = %s %s", out, errOut)
	}
}

func TestAgentSetupRemoveReportsUnreadableRevisions(t *testing.T) {
	h := newCLIHarness(t)
	p := filepath.Join(h.home, ".agents", "AGENTS.md")
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("# shared rules\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	h.mustRunAll("setup", "init", "personal")
	h.mustRunAll("setup", "push", "personal", "--yes")

	// A revision whose manifest no longer decodes, written behind the
	// daemon's back.
	st, err := store.Open(filepath.Join(h.stateDir(), "registry.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	err = st.PutAgentSetupRevision(context.Background(), &store.AgentSetupRevision{ID: "corrupt0123456789", Setup: "personal", Manifest: `{"secrets":[`, CreatedAt: time.Now().UTC()})
	_ = st.Close()
	if err != nil {
		t.Fatal(err)
	}

	removed := h.mustRunAll("setup", "remove", "personal", "--yes")
	for _, want := range []string{"removed setup personal (2 revisions)", "revision corrupt01234 could not be read", "`smith setup secret list personal`"} {
		if !strings.Contains(removed, want) {
			t.Fatalf("remove lacks %q:\n%s", want, removed)
		}
	}
}

func TestAgentSetupPushAndRemoveReportUnreadableRevisionsOfAnotherSetup(t *testing.T) {
	h := newCLIHarness(t)
	p := filepath.Join(h.home, ".agents", "AGENTS.md")
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("# shared rules\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	h.mustRunAll("setup", "init", "work")
	h.mustRunAll("setup", "push", "work", "--yes")

	// A revision of work whose manifest no longer decodes, written behind
	// the daemon's back.
	st, err := store.Open(filepath.Join(h.stateDir(), "registry.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	err = st.PutAgentSetupRevision(context.Background(), &store.AgentSetupRevision{ID: "corrupt0123456789", Setup: "work", Manifest: `{"files":[`, CreatedAt: time.Now().UTC()})
	_ = st.Close()
	if err != nil {
		t.Fatal(err)
	}

	// Publishing and removing another setup both succeed and name it.
	h.mustRunAll("setup", "init", "personal")
	pushed := h.mustRunAll("setup", "push", "personal", "--yes")
	removed := h.mustRunAll("setup", "remove", "personal", "--yes")
	for _, out := range []string{pushed, removed} {
		for _, want := range []string{"revision corrupt01234 of setup work could not be read", "`smith setup remove work`"} {
			if !strings.Contains(out, want) {
				t.Fatalf("output lacks %q:\n%s", want, out)
			}
		}
	}
	if !strings.Contains(pushed, "setup personal published") || !strings.Contains(removed, "removed setup personal (1 revision)") {
		t.Fatalf("push:\n%s\nremove:\n%s", pushed, removed)
	}
}
