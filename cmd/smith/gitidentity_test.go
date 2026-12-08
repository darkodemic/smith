package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// operatorGitConfig points git at a global configuration with the given
// identity, as the operator's ~/.gitconfig would be, and returns its path.
func operatorGitConfig(t *testing.T, name, email string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "gitconfig")
	if err := os.WriteFile(p, []byte("[user]\n\tname = "+name+"\n\temail = "+email+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_CONFIG_GLOBAL", p)
	return p
}

// TestGitIdentityOfAGitForgeProfile covers ADR-0021 D1 and D2 through the
// CLI: flags, the question on a terminal with the operator's identity as
// the proposal, none, and `auth set`.
func TestGitIdentityOfAGitForgeProfile(t *testing.T) {
	h := newCLIHarness(t)
	_, _ = gitForgeSeams(t, nil)

	h.mustRunStdin("github_pat_FAKE\n", "auth", "add", "gh-acme", "--type", "git-forge", "--secret-stdin",
		"--git-name", "Alice Jones", "--git-email", "alice.jones@acme.example")
	if v := h.inspectGitForge("gh-acme"); v.GitForge.GitName != "Alice Jones" || v.GitForge.GitEmail != "alice.jones@acme.example" {
		t.Fatalf("identity from flags = %+v", v.GitForge)
	}
	if text := h.mustRun("auth", "inspect", "gh-acme"); !strings.Contains(text, "git identity:") || !strings.Contains(text, "Alice Jones <alice.jones@acme.example>") {
		t.Fatalf("inspect text:\n%s", text)
	}
	// Piped, without flags: no question, and the command says so.
	_, errOut, code := h.runStdin("github_pat_FAKE\n", "auth", "add", "gh-piped", "--type", "git-forge", "--secret-stdin")
	if code != 0 || !strings.Contains(errOut, "· no git identity: sandboxes use the project's or yours; set one with `smith auth set gh-piped --git-name NAME --git-email EMAIL`") {
		t.Fatalf("piped add: %d\n%s", code, errOut)
	}
	if _, errOut, code := h.runStdin("t\n", "auth", "add", "claude-x", "--secret-stdin", "--git-email", "a@b"); code == 0 || !strings.Contains(errOut, "--git-email apply to --type git-forge only") {
		t.Fatalf("identity flags on a claude profile: %d %s", code, errOut)
	}

	// On a terminal the question proposes the operator's own identity;
	// Enter takes it, "none" leaves the profile without one, and a typed
	// identity is parsed.
	operatorGitConfig(t, "Alice Jones", "alice@personal.example")
	contextSeams(t, h.home, true)
	promptSecret = func(string) (string, error) { return "github_pat_TTY", nil }
	_, errOut, _, err := h.execIn("\n", "auth", "add", "gh-own", "--type", "git-forge", "--no-open")
	if err != nil || !strings.Contains(errOut, "? Git identity for commits through gh-own [Alice Jones <alice@personal.example>]") {
		t.Fatalf("question: %v\n%s", err, errOut)
	}
	if v := h.inspectGitForge("gh-own"); v.GitForge.GitEmail != "alice@personal.example" {
		t.Fatalf("accepted proposal = %+v", v.GitForge)
	}
	if _, _, _, err := h.execIn("none\n", "auth", "add", "gh-none", "--type", "git-forge", "--no-open"); err != nil {
		t.Fatal(err)
	}
	if v := h.inspectGitForge("gh-none"); v.GitForge.GitEmail != "" {
		t.Fatalf("none = %+v", v.GitForge)
	}
	_, errOut, _, err = h.execIn("Ana\nAna Anić <ana@acme.example>\n", "auth", "add", "gh-ana", "--type", "git-forge", "--no-open")
	if err != nil || !strings.Contains(errOut, `! "Ana" is not a git identity; write it as Name <email>, or none`) {
		t.Fatalf("retyped identity: %v\n%s", err, errOut)
	}
	if v := h.inspectGitForge("gh-ana"); v.GitForge.GitName != "Ana Anić" || v.GitForge.GitEmail != "ana@acme.example" {
		t.Fatalf("typed identity = %+v", v.GitForge)
	}

	// auth set changes and clears it, and refuses what makes no sense.
	errOut = h.mustRunAll("auth", "set", "gh-piped", "--git-name", "Alice Jones", "--git-email", "alice.jones@acme.example")
	if !strings.Contains(errOut, "✓ gh-piped commits as Alice Jones <alice.jones@acme.example>") {
		t.Fatalf("auth set:\n%s", errOut)
	}
	if errOut = h.mustRunAll("auth", "set", "gh-piped", "--no-git-identity"); !strings.Contains(errOut, "✓ gh-piped has no git identity") {
		t.Fatalf("auth set --no-git-identity:\n%s", errOut)
	}
	h.mustFail("pass --git-name and --git-email, --no-git-identity, --signing|--no-signing, --rotation on|off, or --disable-experimental-betas|--keep-experimental-betas", "auth", "set", "gh-piped")
	h.mustFail("both a name and an email", "auth", "set", "gh-piped", "--git-name", "Alice")
	h.mustRunStdin("sk-ant-oat01-FAKE\n", "auth", "add", "claude-own", "--credential", "setup-token", "--secret-stdin")
	h.mustFail("belongs to git-forge profiles", "auth", "set", "claude-own", "--git-name", "A", "--git-email", "a@b")
}

// TestCreateSendsTheOperatorsIdentityAndShowsTheResult covers ADR-0021 D6
// and D7: create sends the identity git resolves in the folder, the
// sandbox shows it with its source, and a project whose git-forge profile
// has an identity commits under that one.
func TestCreateSendsTheOperatorsIdentityAndShowsTheResult(t *testing.T) {
	h := newCLIHarness(t)
	_, _ = gitForgeSeams(t, nil)
	cfg := operatorGitConfig(t, "Alice Jones", "alice@personal.example")
	contextSeams(t, h.home, false)

	errOut := h.mustRunAll("create", "own", "--agent", "fake")
	if !strings.Contains(errOut, "· git identity: Alice Jones <alice@personal.example> (from "+cfg+")") {
		t.Fatalf("create output:\n%s", errOut)
	}
	if text := h.mustRun("inspect", "own"); !strings.Contains(text, "Alice Jones <alice@personal.example> (from the operator's git configuration at create)") {
		t.Fatalf("inspect:\n%s", text)
	}

	h.mustRunStdin("github_pat_FAKE\n", "auth", "add", "gh-acme", "--type", "git-forge", "--secret-stdin",
		"--git-name", "Alice Jones", "--git-email", "alice.jones@acme.example")
	h.mustRun("project", "add", "acme")
	h.mustRun("project", "auth", "allow", "acme", "gh-acme")
	errOut = h.mustRunAll("create", "work", "--agent", "fake", "--project", "acme")
	if !strings.Contains(errOut, "· git identity: Alice Jones <alice.jones@acme.example> (profile gh-acme)") || strings.Contains(errOut, "alice@personal.example") {
		t.Fatalf("create in a project with a profile identity:\n%s", errOut)
	}

	// Without any identity the agent will ask, and create says so.
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	if errOut = h.mustRunAll("create", "anon", "--agent", "fake"); !strings.Contains(errOut, "· no git identity: the agent asks whom to commit as") {
		t.Fatalf("create without identity:\n%s", errOut)
	}
}
