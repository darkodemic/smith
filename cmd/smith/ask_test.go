package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestPromptsFillInMissingInput: on a terminal a command asks for the input
// it was not given and shows the equivalent command line; without a
// terminal the same omission is an error that names the flag (ADR-0030
// D1, D3, D4). The answers are typed numbers, the line-mode form of the
// list prompts.
func TestPromptsFillInMissingInput(t *testing.T) {
	h := newCLIHarness(t)
	work := filepath.Join(h.home, "Projects", "my-project")
	if err := os.MkdirAll(work, 0o700); err != nil {
		t.Fatal(err)
	}
	contextSeams(t, work, true)
	oldSecret := promptSecret
	promptSecret = func(string) (string, error) { return "sk-ant-oat01-FAKE", nil }
	t.Cleanup(func() { promptSecret = oldSecret })
	h.mustRun("project", "add", "my-project")
	h.mustRun("project", "use", "my-project")
	h.mustRun("create", "--project", "my-project", "--agent", "fake")
	h.mustRun("create", "--project", "my-project", "--agent", "fake")

	wantAll := func(label, text string, wants ...string) {
		t.Helper()
		for _, w := range wants {
			if !strings.Contains(text, w) {
				t.Fatalf("%s lacks %q:\n%s", label, w, text)
			}
		}
	}

	// A command with [NAME|N] offers the project's sandboxes.
	out, errOut, _, err := h.execIn("2\n", "inspect")
	if err != nil {
		t.Fatalf("inspect: %v\n%s", err, errOut)
	}
	wantAll("inspect", errOut, "? Which sandbox?", "1) my-project-1  stopped · just now", "2) my-project-2  stopped · just now", "choice [1]: ", "same as: smith inspect 2")
	wantAll("inspect result", out, "my-project-2")

	// destroy, which never infers, offers them too.
	if _, errOut, _, err = h.execIn("2\n", "destroy", "--purge", "--yes"); err != nil {
		t.Fatalf("destroy: %v\n%s", err, errOut)
	}
	wantAll("destroy", errOut, "? Which sandbox?", "same as: smith destroy 2")
	if names := h.sandboxesByName(); len(names) != 1 {
		t.Fatalf("after destroy: %v", names)
	}

	// project set without a flag asks for the setting and its value.
	if _, errOut, _, err = h.execIn("1\n3\n", "project", "set", "my-project"); err != nil {
		t.Fatalf("project set: %v\n%s", err, errOut)
	}
	wantAll("project set", errOut, "? Setting of my-project", "1) agent", "? Default agent", "3) fake", "same as: smith project set my-project --agent fake", "✓ updated the settings of my-project")

	// auth add without a type is guided: type, credential form, secret.
	if _, errOut, _, err = h.execIn("1\n3\n", "auth", "add", "claude-work"); err != nil {
		t.Fatalf("auth add: %v\n%s", err, errOut)
	}
	wantAll("auth add", errOut, "? Profile type", "1) claude-subscription", "2) codex-subscription", "4) openai-gateway", "5) git-forge", "? Credential", "2) from this host", "3) setup-token",
		"same as: smith auth add claude-work --type claude-subscription --credential setup-token", "✓ registered profile claude-work")
	// Without an alias it asks for that first; a bad one is asked again.
	if _, errOut, _, err = h.execIn("Bad Alias\nclaude-two\n1\n3\n", "auth", "add"); err != nil {
		t.Fatalf("auth add without alias: %v\n%s", err, errOut)
	}
	wantAll("auth add without alias", errOut, "? Profile alias", "an alias is lowercase letters", "✓ registered profile claude-two")
	// A typed --type keeps its documented defaults: no credential question.
	if _, errOut, _, err = h.execIn("", "auth", "add", "claude-three", "--type", "claude-subscription", "--credential", "setup-token"); err != nil {
		t.Fatalf("auth add with flags: %v\n%s", err, errOut)
	}
	if strings.Contains(errOut, "?") {
		t.Fatalf("flags given, yet a question:\n%s", errOut)
	}

	// project auth allow without profiles offers the ungranted ones, the
	// agent's global default ticked; Enter keeps the ticks.
	if _, errOut, _, err = h.execIn("\n", "project", "auth", "allow"); err != nil {
		t.Fatalf("allow: %v\n%s", err, errOut)
	}
	// The list is in alias order: claude-three, claude-two, claude-work.
	wantAll("allow", errOut, "? Profiles to grant to my-project", "3) [x] claude-work", "becomes the claude default", "2) [ ] claude-two", "choices (numbers, all, none) [3]: ",
		"✓ granted claude-work to project my-project", "same as: smith project auth allow my-project claude-work")
	// Granted profiles are shown but cannot be chosen; two others at once.
	if _, errOut, _, err = h.execIn("1 2\n", "project", "auth", "allow"); err != nil {
		t.Fatalf("allow two: %v\n%s", err, errOut)
	}
	wantAll("allow two", errOut, "3) [ ] claude-work   already granted", "✓ granted claude-two to project my-project", "✓ granted claude-three to project my-project")
	// revoke offers the grants.
	if _, errOut, _, err = h.execIn("1\n", "project", "auth", "revoke"); err != nil {
		t.Fatalf("revoke: %v\n%s", err, errOut)
	}
	wantAll("revoke", errOut, "? Profiles to revoke from my-project", "claude · project default", "✓ revoked claude-")

	// auth default set asks for the profile.
	if _, errOut, _, err = h.execIn("2\n", "auth", "default", "set", "claude"); err != nil {
		t.Fatalf("auth default set: %v\n%s", err, errOut)
	}
	wantAll("auth default set", errOut, "? Default profile for claude", "current default", "same as: smith auth default set claude --profile claude-two")

	// setup default offers none and the published setups.
	if _, errOut, _, err = h.execIn("1\n", "setup", "default"); err != nil {
		t.Fatalf("setup default: %v\n%s", err, errOut)
	}
	wantAll("setup default", errOut, "? Setup new sandboxes get", "1) none", "same as: smith setup default --none")

	// agent switch without a target offers the project's grants.
	h.mustRun("start", "my-project-1")
	_, errOut, _, _ = h.execIn("1\n", "agent", "switch", "my-project-1")
	wantAll("agent switch", errOut, "? Switch the agent of my-project-1 to", "1) project default", "same as: smith agent switch my-project-1 --default")

	// Without a terminal every omission is the error that names the flag.
	contextSeams(t, work, false)
	h.mustFail("a setting is required and there is no terminal to ask on", "project", "set", "my-project")
	h.mustFail("the profile is required", "project", "auth", "allow", "my-project")
	h.mustFail("the profile is required", "auth", "default", "set", "claude")
	h.mustFail("the setup is required", "setup", "default")
	h.mustFail("the profile alias is required", "auth", "add")
	h.mustFail("the target is required", "agent", "switch", "my-project-1")
	h.mustFail("the sandbox is required", "destroy")
}
