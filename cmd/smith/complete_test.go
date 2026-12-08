package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestValueCompletion: TAB offers sandbox names (and their numbers in a
// project context), profile aliases, project names and the closed sets of
// flags; without a daemon it offers nothing and fails nothing (ADR-0030 D5,
// T-0014).
func TestValueCompletion(t *testing.T) {
	h := newCLIHarness(t)
	work := filepath.Join(h.home, "Projects", "my-project")
	if err := os.MkdirAll(work, 0o700); err != nil {
		t.Fatal(err)
	}
	contextSeams(t, work, false)
	h.mustRun("project", "add", "my-project")
	h.mustRun("project", "use", "my-project")
	h.mustRun("create", "--project", "my-project", "--agent", "fake")
	h.mustRun("create", "loose", "--agent", "fake")
	if _, errOut, code := h.runStdin("sk-ant-oat01-FAKE\n", "auth", "add", "claude-work", "--type", "claude-subscription", "--credential", "setup-token", "--secret-stdin"); code != 0 {
		t.Fatalf("auth add: %d %s", code, errOut)
	}

	// The completion scripts put __complete right after the program name
	// and the typed words, global flags included, after it.
	complete := func(args ...string) string {
		t.Helper()
		var out, errOut bytes.Buffer
		if code := run(append([]string{"__complete", "--config", h.configPath}, args...), &out, &errOut); code != 0 {
			t.Fatalf("__complete %v: exit %d\n%s", args, code, errOut.String())
		}
		return out.String()
	}
	out := complete("attach", "")
	for _, want := range []string{"1\tmy-project-1\n", "my-project-1\tstopped\n", "loose\tstopped\n", ":4\n"} {
		if !strings.Contains(out, want) {
			t.Fatalf("attach completion lacks %q:\n%s", want, out)
		}
	}
	if out := complete("attach", "my-project-1", ""); strings.Contains(out, "loose") {
		t.Fatalf("a second sandbox argument offered:\n%s", out)
	}
	if out := complete("auth", "inspect", ""); !strings.Contains(out, "claude-work\tclaude-subscription\n") {
		t.Fatalf("profile completion:\n%s", out)
	}
	if out := complete("project", "set", ""); !strings.Contains(out, "my-project\t") {
		t.Fatalf("project completion:\n%s", out)
	}
	if out := complete("project", "auth", "allow", "my-project", ""); !strings.Contains(out, "claude-work\t") {
		t.Fatalf("profiles after the project:\n%s", out)
	}
	if out := complete("project", "set", "my-project", "--agent", ""); !strings.Contains(out, "claude\tClaude Code\n") || !strings.Contains(out, "fake\t") {
		t.Fatalf("agent values:\n%s", out)
	}
	if out := complete("auth", "add", "x", "--type", ""); !strings.Contains(out, "git-forge\t") {
		t.Fatalf("type values:\n%s", out)
	}
	if out := complete("setup", "bind", "my-project-1", ""); !strings.Contains(out, ":4") {
		t.Fatalf("setup completion after the sandbox:\n%s", out)
	}

	// No daemon: nothing offered, nothing printed on stderr by smith.
	var stdout, stderr bytes.Buffer
	if code := run([]string{"__complete", "--config", filepath.Join(t.TempDir(), "none.yaml"), "attach", ""}, &stdout, &stderr); code != 0 {
		t.Fatalf("completion without a daemon: %d\n%s", code, stderr.String())
	}
	if strings.TrimSpace(stdout.String()) != ":4" || strings.Contains(stderr.String(), "error") {
		t.Fatalf("completion without a daemon:\n%s\n%s", stdout.String(), stderr.String())
	}
}

// TestBareSmith: `smith` alone offers the commands of the context on a
// terminal and runs the pick; without a terminal it prints the grouped help.
func TestBareSmith(t *testing.T) {
	h := newCLIHarness(t)
	work := filepath.Join(h.home, "Projects", "my-project")
	if err := os.MkdirAll(work, 0o700); err != nil {
		t.Fatal(err)
	}
	contextSeams(t, work, false)
	out, _, code := h.run()
	if code != 0 || !strings.Contains(out, "Everyday:") || !strings.Contains(out, "Projects, agents and accounts:") || !strings.Contains(out, "Additional Commands:") {
		t.Fatalf("help without a terminal: %d\n%s", code, out)
	}
	h.mustRun("project", "add", "my-project")
	h.mustRun("create", "--project", "my-project", "--agent", "fake")

	// contextSeams gives the test a fresh bindings file, so bind after it.
	contextSeams(t, work, true)
	h.mustRun("project", "use", "my-project")
	// With a bound folder: attach, up, list, fetch, help (nothing runs).
	out, errOut, _, err := h.execIn("3\n")
	if err != nil {
		t.Fatalf("menu: %v\n%s", err, errOut)
	}
	for _, want := range []string{"smith · project my-project (binding ~/Projects/my-project) · 1 sandbox, 0 running", "? What now?", "1) attach", "3) list", "5) help", "same as: smith list"} {
		if !strings.Contains(errOut, want) {
			t.Fatalf("menu lacks %q:\n%s", want, errOut)
		}
	}
	if !strings.Contains(out, "my-project-1") {
		t.Fatalf("the pick ran list:\n%s", out)
	}
	// Without a bound folder: init, list, auth, help.
	setWorkingDir(t.TempDir())
	if _, errOut, _, err := h.execIn("4\n"); err != nil || !strings.Contains(errOut, "no project is bound to this folder") || !strings.Contains(errOut, "1) init") {
		t.Fatalf("menu outside a project: %v\n%s", err, errOut)
	}
}
