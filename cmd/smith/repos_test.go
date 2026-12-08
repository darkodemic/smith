package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/darkodemic/smith/internal/project"
	"github.com/darkodemic/smith/internal/sandbox"
)

// TestProjectRepositoriesAndTaskCommands drives the M10b CLI surface against
// the in-process daemon: project add with --repo, --repos-from-path and
// --primary, project show and repo add/remove, create with repositories and a
// task, and inspect showing both. Starting is not exercised here: the fake
// backend of the CLI harness has no runtime to clone into.
func TestProjectRepositoriesAndTaskCommands(t *testing.T) {
	h := newCLIHarness(t)

	// Flag grammar is checked on the client before anything is sent.
	for _, args := range [][]string{
		{"project", "add", "p", "--repo", "git@github.com:acme/api.git"},
		{"project", "add", "p", "--repo", "https://github.com/acme/api", "--primary", "web"},
		{"project", "add", "p", "--repo", "https://github.com/acme/api", "--repo", "https://github.com/other/api"},
		{"project", "add", "p", "--primary", "api"},
		{"create", "x", "--agent", "fake", "--task", "a", "--task-file", "b"},
		{"create", "x", "--agent", "fake", "--task-file", filepath.Join(t.TempDir(), "missing.md")},
		{"create", "x", "--agent", "fake", "--repo", "http://github.com/acme/api"},
	} {
		if _, errOut, code := h.run(args...); code != 2 {
			t.Fatalf("%v: exit %d (want 2 invalid_input): %s", args, code, errOut)
		}
	}
	big := filepath.Join(t.TempDir(), "big.md")
	if err := os.WriteFile(big, []byte(strings.Repeat("x", sandbox.MaxTaskBytes+1)), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, errOut, code := h.run("create", "x", "--agent", "fake", "--task-file", big); code != 2 || !strings.Contains(errOut, "larger than") {
		t.Fatalf("oversized task file: %d %s", code, errOut)
	}

	// A project with two repositories and an explicit primary.
	var pv project.View
	h.runJSON(&pv, "project", "add", "acme", "--repo", "https://github.com/acme/api#main", "--repo", "web-ui=https://github.com/acme/web", "--primary", "web-ui")
	if len(pv.Repos) != 2 || pv.Repos[0].Name != "api" || pv.Repos[0].Ref != "main" || pv.Repos[0].Primary || pv.Repos[1].Name != "web-ui" || !pv.Repos[1].Primary {
		t.Fatalf("project repos = %+v", pv.Repos)
	}
	show, showErr, code := h.run("project", "show", "acme")
	if code != 0 || !strings.Contains(show, "repositories (2)\nPRIMARY") || !strings.Contains(show, "web-ui") || !strings.Contains(show, "https://github.com/acme/api") || !strings.Contains(showErr, "· no grants: agents of this project cannot select any profile yet") {
		t.Fatalf("show = %d\n%s\n%s", code, show, showErr)
	}
	if list := h.mustRun("project", "list"); !strings.Contains(list, "REPOS") || !strings.Contains(list, "acme") {
		t.Fatalf("list = %s", list)
	}
	// Editing the list afterwards.
	h.runJSON(&pv, "project", "repo", "add", "acme", "https://github.com/acme/shared-libs#v2", "--primary")
	if len(pv.Repos) != 3 || pv.Repos[2].Name != "shared-libs" || !pv.Repos[2].Primary || pv.Repos[1].Primary || pv.PolicyRevision != 2 {
		t.Fatalf("after repo add = %+v rev %d", pv.Repos, pv.PolicyRevision)
	}
	if _, errOut, code := h.run("project", "repo", "add", "acme", "https://github.com/other/api"); code != 2 || !strings.Contains(errOut, "/workspace/api") {
		t.Fatalf("duplicate name through repo add: %d %s", code, errOut)
	}
	h.runJSON(&pv, "project", "repo", "remove", "acme", "shared-libs")
	if len(pv.Repos) != 2 || !pv.Repos[0].Primary {
		t.Fatalf("after repo remove = %+v", pv.Repos)
	}
	if _, _, code := h.run("project", "repo", "remove", "acme", "ghost"); code == 0 {
		t.Fatal("removing an unknown repository must fail")
	}

	// A sandbox of the project inherits the list; inspect shows it pending
	// with the primary marked, and the task with its preview.
	taskFile := filepath.Join(t.TempDir(), "task.md")
	if err := os.WriteFile(taskFile, []byte("# Task\n\nFix the build.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var info sandbox.SandboxInfo
	h.runJSON(&info, "create", "demo", "--agent", "fake", "--project", "acme", "--task-file", taskFile)
	if len(info.Repos) != 2 || info.Repos[0].Name != "api" || !info.Repos[0].Primary || info.Repos[0].Status != "pending" || info.Repos[1].Name != "web-ui" {
		t.Fatalf("sandbox repos = %+v", info.Repos)
	}
	if info.Task == nil || info.Task.Preview != "# Task Fix the build." || info.Task.HandedAt != nil || info.Sandbox.Task != "" {
		t.Fatalf("sandbox task = %+v (sandbox.Task %q)", info.Task, info.Sandbox.Task)
	}
	text := h.mustRun("inspect", "demo")
	if !strings.Contains(text, "repo api") || !strings.Contains(text, "pending") || !strings.Contains(text, "(primary)") || !strings.Contains(text, "Fix the build") || !strings.Contains(text, "not handed over yet") {
		t.Fatalf("inspect text = %s", text)
	}
	// Explicit --repo on create overrides the project's list; --task inline.
	h.runJSON(&info, "create", "adhoc", "--agent", "fake", "--project", "acme", "--repo", "https://github.com/octocat/Hello-World", "--task", "hello task")
	if len(info.Repos) != 1 || info.Repos[0].Name != "Hello-World" || info.Task == nil || info.Task.Preview != "hello task" {
		t.Fatalf("adhoc = %+v %+v", info.Repos, info.Task)
	}
}

// TestProjectAddScansADirectoryOfCheckouts: --repos-from-path rewrites ssh
// origins and combines with explicit --repo entries.
func TestProjectAddScansADirectoryOfCheckouts(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not on PATH")
	}
	h := newCLIHarness(t)
	root := t.TempDir()
	for name, origin := range map[string]string{"api": "git@github.com:acme/api.git", "web": "ssh://git@github.com/acme/web.git", "local": ""} {
		dir := filepath.Join(root, name)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		run := exec.Command("git", "-C", dir, "init", "-q")
		if out, err := run.CombinedOutput(); err != nil {
			t.Fatalf("git init: %v %s", err, out)
		}
		if origin != "" {
			if out, err := exec.Command("git", "-C", dir, "remote", "add", "origin", origin).CombinedOutput(); err != nil {
				t.Fatalf("git remote add: %v %s", err, out)
			}
		}
	}
	var pv project.View
	// Without a terminal a scan is not added unless --yes says so.
	if _, errOut, code := h.run("project", "add", "scanned", "--repos-from-path", root); code != 2 || !strings.Contains(errOut, "found 2 git checkouts and there is no terminal") || !strings.Contains(errOut, "--yes") {
		t.Fatalf("scan without a terminal: %d %s", code, errOut)
	}
	out, errOut, code := h.run("project", "add", "scanned", "--repos-from-path", root, "--yes", "--repo", "api-main=https://github.com/acme/api#main", "--primary", "api-main")
	if code != 0 {
		t.Fatalf("project add --repos-from-path: %d %s %s", code, out, errOut)
	}
	for _, want := range []string{"✓ found 2 git checkouts under " + root, filepath.Join(root, "web") + " → https://github.com/acme/web", "! skipped " + filepath.Join(root, "local") + ": ", "✓ registered project scanned with 2 repositories"} {
		if !strings.Contains(errOut, want) {
			t.Fatalf("scan report lacks %q: %s", want, errOut)
		}
	}
	// With --json stdout is the envelope alone; the skipped checkout is still
	// a note on stderr, while the steps stay quiet.
	out, errOut, code = h.run("--json", "project", "add", "scanned-json", "--repos-from-path", root, "--yes", "--repo", "api-main=https://github.com/acme/api#main", "--primary", "api-main")
	if code != 0 || !strings.HasPrefix(out, "{") || !strings.Contains(errOut, "! skipped "+filepath.Join(root, "local")) || strings.Contains(errOut, "found") {
		t.Fatalf("project add --json: %d\nstdout %s\nstderr %s", code, out, errOut)
	}
	h.runJSON(&pv, "project", "show", "scanned")
	if len(pv.Repos) != 2 || pv.Repos[0].Name != "api-main" || !pv.Repos[0].Primary || pv.Repos[0].Ref != "main" || pv.Repos[1].Name != "web" || pv.Repos[1].URL != "https://github.com/acme/web" {
		t.Fatalf("scanned repos = %+v", pv.Repos)
	}
	// An origin that cannot be rewritten refuses the command with its path.
	bad := filepath.Join(root, "odd")
	if err := os.MkdirAll(bad, 0o755); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("git", "-C", bad, "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("git init: %v %s", err, out)
	}
	if out, err := exec.Command("git", "-C", bad, "remote", "add", "origin", "/srv/git/odd.git").CombinedOutput(); err != nil {
		t.Fatalf("git remote add: %v %s", err, out)
	}
	if _, errOut, code := h.run("project", "add", "refused", "--repos-from-path", root, "--yes"); code != 2 || !strings.Contains(errOut, "odd") {
		t.Fatalf("unnormalizable origin: %d %s", code, errOut)
	}
}

// TestProjectAddAsksForScannedRepositories: on a terminal a scan is
// confirmed before it is added. With more than one checkout Enter declines
// and nothing is registered; an explicit yes adds all of them. A list over
// repos.MaxRepos would be refused without --no-repo-limit, which the unit
// tests of CheckCount cover.
func TestProjectAddAsksForScannedRepositories(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not on PATH")
	}
	h := newCLIHarness(t)
	root := t.TempDir()
	for _, name := range []string{"api", "web"} {
		dir := filepath.Join(root, name)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if out, err := exec.Command("git", "-C", dir, "init", "-q").CombinedOutput(); err != nil {
			t.Fatalf("git init: %v %s", err, out)
		}
		if out, err := exec.Command("git", "-C", dir, "remote", "add", "origin", "https://github.com/acme/"+name).CombinedOutput(); err != nil {
			t.Fatalf("git remote add: %v %s", err, out)
		}
	}
	contextSeams(t, root, true)

	_, errOut, code := h.runStdin("\n", "project", "add", "many", "--repos-from-path", root)
	if code == 0 || !strings.Contains(errOut, "? Found 2 git repositories. Add all 2? [y/N]") || !strings.Contains(errOut, "were not accepted") {
		t.Fatalf("Enter on two scanned repositories: %d %s", code, errOut)
	}
	if _, _, code := h.run("project", "show", "many"); code == 0 {
		t.Fatal("a declined scan registered the project")
	}
	_, errOut, code = h.runStdin("y\n", "project", "add", "many", "--repos-from-path", root)
	if code != 0 || !strings.Contains(errOut, "✓ registered project many with 2 repositories") {
		t.Fatalf("yes on two scanned repositories: %d %s", code, errOut)
	}
}
