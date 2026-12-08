package main

import (
	"bytes"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// The tests in this file pin the CLI fixes of the October 2026 code review
// (docs/plans-and-decisions/2026-10-22-code-review.md, group F and the
// ADR-0030 follow-ups H1 to H14).

// TestListNumbersOnlyTheContextProject: the N column is filled only for the
// sandboxes of the context project, also under --all, because a bare number
// on the command line resolves against that project alone (F3).
func TestListNumbersOnlyTheContextProject(t *testing.T) {
	h := newCLIHarness(t)
	work := filepath.Join(h.home, "Projects", "app")
	if err := os.MkdirAll(work, 0o700); err != nil {
		t.Fatal(err)
	}
	contextSeams(t, work, false)
	h.mustRun("project", "add", "app")
	h.mustRun("project", "add", "other")
	h.mustRun("project", "use", "app")
	h.mustRun("create", "--project", "app", "--agent", "fake")
	h.mustRun("create", "--project", "other", "--agent", "fake")
	out := h.mustRun("list", "--all")
	for _, line := range strings.Split(out, "\n") {
		f := strings.Fields(line)
		switch {
		case strings.Contains(line, "other-1") && f[0] != "other-1":
			t.Fatalf("other-1 must have no number in the app context:\n%s", out)
		case strings.Contains(line, "app-1") && f[0] != "1":
			t.Fatalf("app-1 is number 1 in the app context:\n%s", out)
		}
	}
}

// TestCreateRefusesBareNumbers: a sandbox named by digits alone could never
// be addressed, since `smith stop 2` means <project>-2 (F4); the client and
// the daemon both refuse it.
func TestCreateRefusesBareNumbers(t *testing.T) {
	h := newCLIHarness(t)
	h.mustRun("project", "add", "app")
	h.mustFail("bare number", "create", "2", "--agent", "fake")
	h.mustFail("bare number", "create", "007", "--project", "app", "--agent", "fake")
	if names := h.sandboxesByName(); len(names) != 0 {
		t.Fatalf("nothing is created: %v", names)
	}
}

// TestUnknownSubcommandFails: a typo under a group command is an error with
// the invalid-input exit code, as JSON when --json was given (F7, F10).
func TestUnknownSubcommandFails(t *testing.T) {
	h := newCLIHarness(t)
	_, errOut, code := h.run("project", "bogus")
	if code != 2 || !strings.Contains(errOut, `unknown command "bogus" for "smith project"`) {
		t.Fatalf("project bogus: %d\n%s", code, errOut)
	}
	out, errOut, code := h.run("--json", "auth", "default", "sett", "claude")
	if code != 2 || !strings.Contains(out, `"unknown command \"sett\" for \"smith auth default\"`) || errOut != "" {
		t.Fatalf("json unknown subcommand: %d\nstdout: %s\nstderr: %s", code, out, errOut)
	}
	// The group alone still prints its help and succeeds.
	if _, _, code := h.run("project"); code != 0 {
		t.Fatalf("bare group: %d", code)
	}
	if _, _, code := h.run("project", "--help"); code != 0 {
		t.Fatalf("group help: %d", code)
	}
}

// TestRemoteRemove: a registered workstation can be forgotten again (F13).
func TestRemoteRemove(t *testing.T) {
	h := newCLIHarness(t)
	h.mustRun("remote", "add", "devbox", "--gateway", "devbox.example")
	h.mustFail("already exists", "remote", "add", "devbox", "--gateway", "other.example")
	if out := h.mustRunAll("remote", "remove", "devbox"); !strings.Contains(out, "removed remote devbox") {
		t.Fatalf("remove: %s", out)
	}
	if out := h.mustRunAll("remote", "list"); !strings.Contains(out, "no remotes registered") {
		t.Fatalf("list after remove: %s", out)
	}
	h.mustFail("is not registered", "remote", "remove", "devbox")
}

// TestSandboxNumbersEverywhere: upgrade, export, access disconnect and
// setup bind resolve NAME|N like the other commands, and a number with
// leading zeros names the same sandbox (F14).
func TestSandboxNumbersEverywhere(t *testing.T) {
	h := newCLIHarness(t)
	work := filepath.Join(h.home, "Projects", "app")
	if err := os.MkdirAll(work, 0o700); err != nil {
		t.Fatal(err)
	}
	contextSeams(t, work, false)
	h.mustRun("project", "add", "app")
	h.mustRun("project", "use", "app")
	h.mustRun("create", "--project", "app", "--agent", "fake")
	h.mustRun("create", "--project", "app", "--agent", "fake")
	for _, args := range [][]string{{"upgrade", "02"}, {"access", "disconnect", "2"}, {"setup", "bind", "2", "--none"}, {"export", "2", "--out", filepath.Join(h.home, "x.tar")}} {
		out, errOut, _ := h.run(args...)
		if !strings.Contains(out+errOut, "app-2") || strings.Contains(out+errOut, `"2"`) || strings.Contains(out+errOut, `"02"`) {
			t.Fatalf("%v must act on app-2:\n%s%s", args, out, errOut)
		}
	}
}

// TestFlagsThatWereIgnored: the flag combinations the review found silently
// ignored are refused (F15, F16).
func TestFlagsThatWereIgnored(t *testing.T) {
	h := newCLIHarness(t)
	h.mustRun("create", "box", "--agent", "fake")
	h.mustFail("--discard-unfetched only applies with --purge", "destroy", "box", "--discard-unfetched")
	existing := filepath.Join(h.home, "existing.tar")
	if err := os.WriteFile(existing, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	h.mustFail("exists", "export", "box", "--out", existing)
	if data, _ := os.ReadFile(existing); string(data) != "old" {
		t.Fatalf("the existing file was replaced without --force")
	}
	h.mustFail("--state and --lock name files on this host", "--remote", "devbox", "doctor", "--lock", "/tmp/x")
	pub := writeDeviceKey(t, h.home, "dev")
	h.mustFail("local operator command", "--remote", "devbox", "access", "key", "add", "dev", pub, "--all-sandboxes")
}

// TestSecretPromptHonoursJSONAndNonInteractive: the credential prompt reads
// the terminal, so --json and --non-interactive must turn it into the error
// that names --secret-stdin (H2).
func TestSecretPromptHonoursJSONAndNonInteractive(t *testing.T) {
	h := newCLIHarness(t)
	oldSecret := promptSecret
	promptSecret = func(string) (string, error) { t.Fatal("the terminal prompt must not run"); return "", nil }
	t.Cleanup(func() { promptSecret = oldSecret })
	if _, errOut, code := h.runStdin("sk-ant-oat01-FAKE\n", "auth", "add", "claude-work", "--type", "claude-subscription", "--credential", "setup-token", "--secret-stdin"); code != 0 {
		t.Fatalf("auth add: %d %s", code, errOut)
	}
	out, _, code := h.run("--json", "auth", "import", "claude-work")
	if code != 2 || !strings.Contains(out, "the credential is required and --json is set") {
		t.Fatalf("json import without --secret-stdin: %d %s", code, out)
	}
	h.mustFail("the credential is required and --non-interactive is set", "--non-interactive", "auth", "import", "claude-work")
}

// TestDestroyChooserConfirms: the sandbox list of destroy preselects
// nothing and the choice is confirmed before the runtime goes (H3).
func TestDestroyChooserConfirms(t *testing.T) {
	h := newCLIHarness(t)
	work := filepath.Join(h.home, "Projects", "app")
	if err := os.MkdirAll(work, 0o700); err != nil {
		t.Fatal(err)
	}
	contextSeams(t, work, true)
	h.mustRun("project", "add", "app")
	h.mustRun("project", "use", "app")
	h.mustRun("create", "--project", "app", "--agent", "fake")
	_, errOut, _, err := h.execIn("1\nn\n", "destroy")
	if err == nil || !strings.Contains(err.Error(), "destroy not confirmed") {
		t.Fatalf("no confirmation must change nothing: %v\n%s", err, errOut)
	}
	for _, want := range []string{"? Which sandbox?", "choice: ", "? Remove the runtime of app-1 on this host? Its data stays"} {
		if !strings.Contains(errOut, want) {
			t.Fatalf("destroy chooser lacks %q:\n%s", want, errOut)
		}
	}
	if strings.Contains(errOut, "removing the runtime") {
		t.Fatalf("nothing runs before the confirmation:\n%s", errOut)
	}
	if _, errOut, _, err = h.execIn("1\ny\n", "destroy"); err != nil || !strings.Contains(errOut, "there was no runtime to remove") {
		t.Fatalf("confirmed destroy: %v\n%s", err, errOut)
	}
	if _, ok := h.sandboxesByName()["app-1"]; !ok {
		t.Fatalf("destroy without --purge keeps the sandbox: %v", h.sandboxesByName())
	}
}

// TestCompletionOfLaterArgumentsAndPerCommandFlags: after the sandbox, put
// and ssh leave the shell to complete paths and commands; --mode offers
// sync and snapshot only where it means that (H6, H7).
func TestCompletionOfLaterArgumentsAndPerCommandFlags(t *testing.T) {
	h := newCLIHarness(t)
	h.mustRun("create", "box", "--agent", "fake")
	complete := func(args ...string) string {
		t.Helper()
		var out, errOut bytes.Buffer
		if code := run(append([]string{"__complete", "--config", h.configPath}, args...), &out, &errOut); code != 0 {
			t.Fatalf("__complete %v: exit %d\n%s", args, code, errOut.String())
		}
		return out.String()
	}
	if out := complete("put", "box", ""); !strings.HasSuffix(strings.TrimSpace(out), ":0") {
		t.Fatalf("put's local paths are the shell's to complete (directive 0):\n%s", out)
	}
	if out := complete("ssh", "box", ""); !strings.HasSuffix(strings.TrimSpace(out), ":0") {
		t.Fatalf("ssh's command is the shell's to complete (directive 0):\n%s", out)
	}
	if out := complete("get", "box", ""); !strings.HasSuffix(strings.TrimSpace(out), ":4") {
		t.Fatalf("get's remote path gets no file completion (directive 4):\n%s", out)
	}
	if out := complete("attach", "box", ""); !strings.HasSuffix(strings.TrimSpace(out), ":4") {
		t.Fatalf("attach has one argument:\n%s", out)
	}
	if out := complete("put", "box", "--mode", ""); strings.Contains(out, "sync\t") {
		t.Fatalf("put --mode is an octal mode, not sync/snapshot:\n%s", out)
	}
	if out := complete("setup", "init", "x", "--mode", ""); !strings.Contains(out, "sync\t") || !strings.Contains(out, "snapshot\t") {
		t.Fatalf("setup init --mode offers its two values:\n%s", out)
	}
}

// TestAccessKeyListDateOffTerminal: off a terminal the ADDED column shows
// the date alone, as before the relative times of ADR-0030 (H8).
func TestAccessKeyListDateOffTerminal(t *testing.T) {
	h := newCLIHarness(t)
	pub := writeDeviceKey(t, h.home, "dev")
	h.mustRun("access", "key", "add", "dev", pub, "--all-sandboxes")
	out := h.mustRun("access", "key", "list")
	dateOnly := regexp.MustCompile(`\s\d{4}-\d{2}-\d{2}\s*$`)
	for _, line := range strings.Split(out, "\n") {
		if strings.Contains(line, "dev") && !dateOnly.MatchString(line) {
			t.Fatalf("ADDED is the date alone off a terminal:\n%s", out)
		}
	}
}

// TestBareSmithWithoutDaemon: in a bound folder with smithd down, `smith`
// still offers a menu and says why it is short (H9).
func TestBareSmithWithoutDaemon(t *testing.T) {
	h := newCLIHarness(t)
	work := filepath.Join(h.home, "Projects", "app")
	if err := os.MkdirAll(work, 0o700); err != nil {
		t.Fatal(err)
	}
	contextSeams(t, work, true)
	h.mustRun("project", "add", "app")
	h.mustRun("project", "use", "app")
	cfg, err := os.ReadFile(h.configPath)
	if err != nil {
		t.Fatal(err)
	}
	down := filepath.Join(h.home, "down.yaml")
	if err := os.WriteFile(down, []byte(regexp.MustCompile(`control_endpoint: .*`).ReplaceAllString(string(cfg), "control_endpoint: unix:///nonexistent/smith.sock")), 0o600); err != nil {
		t.Fatal(err)
	}
	var out, errOut bytes.Buffer
	if code := runWithStdin([]string{"--config", down}, strings.NewReader("2\n"), &out, &errOut); code != 0 {
		t.Fatalf("menu with smithd down: %d\n%s", code, errOut.String())
	}
	for _, want := range []string{"smith · project app", "smithd is not reachable", "1) doctor", "2) help"} {
		if !strings.Contains(errOut.String(), want) {
			t.Fatalf("menu lacks %q:\n%s", want, errOut.String())
		}
	}
	if !strings.Contains(out.String(), "Everyday:") {
		t.Fatalf("the pick ran help:\n%s", out.String())
	}
}

// TestGrantDefaultNamesOneProfile: --default with several profiles would
// make the last one the default silently; it is refused (H14).
func TestGrantDefaultNamesOneProfile(t *testing.T) {
	h := newCLIHarness(t)
	h.mustRun("project", "add", "app")
	h.mustFail("--default names the one profile", "project", "auth", "allow", "app", "a", "b", "--default")
}

// TestAgentSwitchChooserOffersTheGrants: the switch list compares the
// grants with the sandbox's adapter, not with the agent's state (H1).
func TestAgentSwitchChooserOffersTheGrants(t *testing.T) {
	h := newCLIHarness(t)
	work := filepath.Join(h.home, "Projects", "app")
	if err := os.MkdirAll(work, 0o700); err != nil {
		t.Fatal(err)
	}
	contextSeams(t, work, true)
	if _, errOut, code := h.runStdin("sk-ant-oat01-FAKE\n", "auth", "add", "claude-work", "--type", "claude-subscription", "--credential", "setup-token", "--secret-stdin"); code != 0 {
		t.Fatalf("auth add: %d %s", code, errOut)
	}
	h.mustRun("project", "add", "app")
	h.mustRun("project", "use", "app")
	h.mustRun("project", "auth", "allow", "app", "claude-work")
	h.mustRun("create", "--project", "app", "--agent", "claude")
	_, errOut, _, _ := h.execIn("1\n", "agent", "switch", "1")
	for _, want := range []string{"? Switch the agent of app-1 to", "1) project default", "2) claude-work"} {
		if !strings.Contains(errOut, want) {
			t.Fatalf("switch chooser lacks %q:\n%s", want, errOut)
		}
	}
}
