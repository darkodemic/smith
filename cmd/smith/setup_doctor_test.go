package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/darkodemic/smith/internal/cliout/ui"
	"github.com/darkodemic/smith/internal/config"
	"github.com/darkodemic/smith/internal/hostfacts"
	"github.com/darkodemic/smith/internal/imagelock"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/paths"
	"github.com/darkodemic/smith/internal/setup"
	"github.com/darkodemic/smith/internal/version"
)

// These tests exercise the commands against the real host read-only. They
// assert on shapes and exit codes, not on host-specific values.

// testLockPath writes a minimal lock so the tests do not depend on the
// evolving repository lock file.
func testLockPath(t *testing.T) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "versions.lock.yaml")
	content := `schema_version: 1
image:
  name: smith-runtime
  tag: test
  base: {image: ubuntu:26.04, digest: sha256:abc}
components:
  herdr:
    version: "0.8.2"
    protocol: 20
  claude-code:
    version: PIN_REQUIRED
host_components:
  docker-rootless-extras:
    version: 29.7.2
    url: https://download.docker.com/linux/static/stable/x86_64/docker-rootless-extras-29.7.2.tgz
    sha256: 15a5cb81f2c5cf15ea21427f2e8241eac0deb2221175f993b5e76926e705ec6a
`
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestSetupPlanJSONShape(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	var out, errOut bytes.Buffer
	code := run([]string{"--json", "install", "--non-interactive", "--remote-access=no", "--lock", testLockPath(t), "--dist", t.TempDir()}, &out, &errOut)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
	var env struct {
		Hash string `json:"hash"`
		Plan struct {
			Steps []struct {
				ID           string `json:"id"`
				RequiresRoot bool   `json:"requires_root"`
			} `json:"steps"`
			Blockers []string `json:"blockers"`
		} `json:"plan"`
	}
	if err := json.Unmarshal(out.Bytes(), &env); err != nil {
		t.Fatalf("json: %v\n%s", err, out.String())
	}
	if len(env.Hash) != 64 || len(env.Plan.Steps) == 0 {
		t.Fatalf("plan = %+v", env)
	}
	for _, s := range env.Plan.Steps {
		if s.ID == "sshd" {
			t.Fatal("no sshd step without remote access")
		}
	}
	if len(env.Plan.Blockers) == 0 {
		t.Fatal("an empty dist dir must block apply")
	}
}

// The text plan is the document on stdout; what became of the review and
// why there is no apply command yet are steps and notes on stderr.
func TestSetupPlanTextSavesTheReviewAndNamesTheBlockers(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("plans are saved only when reviewed as the operator")
	}
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	var out, errOut bytes.Buffer
	if code := run([]string{"install", "--non-interactive", "--remote-access=no", "--lock", testLockPath(t), "--dist", t.TempDir()}, &out, &errOut); code != 0 {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
	if !strings.Contains(out.String(), "plan hash: ") || !strings.Contains(out.String(), "blockers (apply is refused until resolved):") {
		t.Fatalf("plan document = %s", out.String())
	}
	if !strings.Contains(errOut.String(), "✓ reviewed answers saved in ") || !strings.Contains(errOut.String(), "blockers listed above: apply is refused until") ||
		strings.Contains(errOut.String(), "apply it as root") {
		t.Fatalf("stderr = %s", errOut.String())
	}
}

func TestSetupRejectsBadFlags(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	var out, errOut bytes.Buffer
	if code := run([]string{"install", "--non-interactive", "--remote-access=maybe"}, &out, &errOut); code != 2 {
		t.Fatalf("exit %d, want 2: %s", code, errOut.String())
	}
	out.Reset()
	errOut.Reset()
	if code := run([]string{"install", "--non-interactive", "--remote-access=yes", "--lock", testLockPath(t)}, &out, &errOut); code != 2 || !strings.Contains(errOut.String(), "interface") {
		t.Fatalf("remote access without interface must be invalid_input: %d %s", code, errOut.String())
	}
}

func TestSetupApplyRefusedWithoutRoot(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	if os.Geteuid() == 0 {
		t.Skip("running as root")
	}
	var out, errOut bytes.Buffer
	code := run([]string{"install", "--apply", "--approved", "deadbeef", "--remote-access=no", "--lock", testLockPath(t), "--state", filepath.Join(t.TempDir(), "s.json")}, &out, &errOut)
	if code != 5 {
		t.Fatalf("exit %d, want 5 (unauthorized): %s", code, errOut.String())
	}
	// The applier refuses before its first step, so no step line shows.
	if strings.Contains(errOut.String(), "✓") || strings.Contains(errOut.String(), "[packages]") {
		t.Fatalf("a refused apply shows no steps: %s", errOut.String())
	}
}

// Started by another smith with --ui-events, the root step renders
// nothing: every element, the refusal included, is one event line on
// stderr for the parent to render. The flag is a contract between two
// smith processes, so --help does not list it, and it excludes --json.
func TestSetupApplySendsEventsToTheParent(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	if os.Geteuid() == 0 {
		t.Skip("running as root")
	}
	var out, errOut bytes.Buffer
	code := run([]string{"install", "--apply", "--approved", "deadbeef", "--remote-access=no", "--lock", testLockPath(t), "--state", filepath.Join(t.TempDir(), "s.json"), "--ui-events"}, &out, &errOut)
	if code != 5 || out.Len() != 0 {
		t.Fatalf("exit %d, want 5 (unauthorized), stdout %q: %s", code, out.String(), errOut.String())
	}
	var kinds []string
	for _, line := range strings.Split(strings.TrimSuffix(errOut.String(), "\n"), "\n") {
		var ev struct {
			Kind  string `json:"e"`
			Error *struct {
				Category string `json:"category"`
				Message  string `json:"message"`
			} `json:"error"`
		}
		if err := json.Unmarshal([]byte(line), &ev); err != nil || ev.Kind == "" {
			t.Fatalf("not an event: %q (%v)\n%s", line, err, errOut.String())
		}
		kinds = append(kinds, ev.Kind)
		if ev.Kind == "error" && (ev.Error == nil || ev.Error.Category != "unauthorized" || !strings.Contains(ev.Error.Message, "must run as root")) {
			t.Fatalf("the refusal travels as the error event: %s", line)
		}
	}
	if !slices.Contains(kinds, "error") || !slices.Contains(kinds, "stop") {
		t.Fatalf("events %v: want the error and the final stop", kinds)
	}

	out.Reset()
	errOut.Reset()
	if code := run([]string{"install", "--apply", "--approved", "deadbeef", "--ui-events", "--json"}, &out, &errOut); code != 2 || !strings.Contains(out.String()+errOut.String(), "--ui-events and --json exclude each other") {
		t.Fatalf("--ui-events with --json: exit %d\n%s%s", code, out.String(), errOut.String())
	}
	out.Reset()
	errOut.Reset()
	if code := run([]string{"install", "--help"}, &out, &errOut); code != 0 || strings.Contains(out.String()+errOut.String(), "ui-events") {
		t.Fatalf("--help lists the internal flag (exit %d):\n%s%s", code, out.String(), errOut.String())
	}
}

// The applier logs one "ID STATUS" line per step; each becomes the line of
// that step, labelled the way the plan names it.
func TestApplyProgressTurnsTheApplierLogIntoStepLines(t *testing.T) {
	steps := []setup.Step{{ID: "packages", Title: "Install rootless Docker prerequisites"}, {ID: "client", Title: "Prepare the operator's SSH key"},
		{ID: "state", Title: "Record setup-state"}, {ID: "never", Title: "Never reached"}}
	var buf bytes.Buffer
	u := ui.New(&buf, &buf, ui.Options{Tick: -1, Getenv: func(k string) string {
		if k == "LC_ALL" {
			return "C.UTF-8"
		}
		return ""
	}})
	p := newApplyProgress(u, steps, true)
	_, _ = p.Write([]byte("packages         done\nclient           def"))
	_, _ = p.Write([]byte("erred\nstate            failed\npartial setup-state could not be written: disk full\n"))
	p.close()
	want := "  ✓ install rootless Docker prerequisites [packages]\n" +
		"  · prepare the operator's SSH key [client], deferred: runs as the operator\n" +
		"  ✗ record setup-state [state]\n" +
		"  ! partial setup-state could not be written: disk full\n"
	if buf.String() != want {
		t.Fatalf("apply progress:\n%s\nwant\n%s", buf.String(), want)
	}
	// An apply that is refused before its first step shows nothing.
	buf.Reset()
	p = newApplyProgress(u, steps, false)
	p.close()
	if buf.Len() != 0 {
		t.Fatalf("refused apply: %q", buf.String())
	}
}

func TestDoctorJSONShapeAndExitCode(t *testing.T) {
	var out, errOut bytes.Buffer
	code := run([]string{"--json", "doctor", "--lock", testLockPath(t), "--state", filepath.Join(t.TempDir(), "none.json")}, &out, &errOut)
	if code != 0 && code != 8 {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
	var env struct {
		Kind string `json:"kind"`
		Data struct {
			Checks []struct {
				ID     string `json:"id"`
				Status string `json:"status"`
			} `json:"checks"`
		} `json:"data"`
	}
	if err := json.Unmarshal(out.Bytes(), &env); err != nil || env.Kind != "doctor" || len(env.Data.Checks) == 0 {
		t.Fatalf("json = %q err=%v", out.String(), err)
	}
	failed := false
	for _, c := range env.Data.Checks {
		switch c.Status {
		case "PASS", "WARN", "FAIL", "UNSUPPORTED":
		default:
			t.Fatalf("unknown status %q", c.Status)
		}
		if c.Status == "FAIL" {
			failed = true
		}
	}
	if failed != (code == 8) {
		t.Fatalf("exit code %d does not match failed=%v", code, failed)
	}
}

// The text report is a table on stdout with what to do about each warning
// under it; the tally goes to stderr, marked by the worst status.
func TestDoctorTextReportAndTally(t *testing.T) {
	var out, errOut bytes.Buffer
	code := run([]string{"doctor", "--lock", testLockPath(t), "--state", filepath.Join(t.TempDir(), "none.json")}, &out, &errOut)
	if code != 0 && code != 8 {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
	if !strings.HasPrefix(out.String(), "STATUS ") || !strings.Contains(out.String(), "\nremediation\n") ||
		!strings.Contains(out.String(), "  ! Image lock: resolve PIN_REQUIRED entries") {
		t.Fatalf("report = %s", out.String())
	}
	tally := "! "
	if code == 8 {
		tally = "✗ "
	}
	if !strings.Contains(errOut.String(), "  "+tally) || !strings.Contains(errOut.String(), " pass, ") || !strings.Contains(errOut.String(), " unsupported\n") {
		t.Fatalf("tally = %s", errOut.String())
	}
}

// uninstallStatePath builds an install plan against the real host (read
// only) and saves its state, so that an uninstall plan can be built from a
// state whose host id and manifest match this machine.
func uninstallStatePath(t *testing.T) string {
	t.Helper()
	facts, err := hostfacts.Default().Collect(context.Background(), hostfacts.Options{})
	if err != nil {
		t.Fatal(err)
	}
	dist := t.TempDir()
	var names []string
	for _, n := range []string{"smith", "smithd", "smith-authorized-keys", "smith-control-stdio", "smith-egress", "smith-ingress"} {
		if err := os.WriteFile(filepath.Join(dist, n), []byte("#!/bin/sh\n"), 0o700); err != nil {
			t.Fatal(err)
		}
		names = append(names, n)
	}
	lock, err := imagelock.Load(testLockPath(t))
	if err != nil {
		t.Fatal(err)
	}
	plan, err := setup.Build(setup.Inputs{Config: config.Default(), Lock: lock, Facts: facts, Answers: setup.Answers{}, DistDir: dist, DistFiles: names})
	if err != nil {
		t.Fatal(err)
	}
	st := plan.State
	st.CreatedAt, st.UpdatedAt, st.PlanHash = time.Now().UTC(), time.Now().UTC(), plan.Hash()
	path := filepath.Join(t.TempDir(), "setup-state.json")
	if err := st.Save(path); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestSetupUninstallPlansFromTheStateAndRefusesWithoutIt(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	// No state: nothing to uninstall, and the exit code says not found.
	var out, errOut bytes.Buffer
	code := run([]string{"uninstall", "--purge-data", "no", "--state", filepath.Join(t.TempDir(), "missing.json")}, &out, &errOut)
	if code != ops.CategoryNotFound.ExitCode() || !strings.Contains(errOut.String(), "nothing to uninstall") {
		t.Fatalf("missing state: exit %d, %s", code, errOut.String())
	}

	state := uninstallStatePath(t)
	out.Reset()
	errOut.Reset()
	code = run([]string{"--json", "uninstall", "--purge-data", "no", "--state", state}, &out, &errOut)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
	var env struct {
		Hash string `json:"hash"`
		Plan struct {
			Kind      string `json:"kind"`
			Uninstall struct {
				PurgeData bool `json:"purge_data"`
			} `json:"uninstall"`
			Steps []struct {
				ID        string   `json:"id"`
				DependsOn []string `json:"depends_on"`
			} `json:"steps"`
			Blockers []string `json:"blockers"`
		} `json:"plan"`
	}
	if err := json.Unmarshal(out.Bytes(), &env); err != nil {
		t.Fatalf("json: %v\n%s", err, out.String())
	}
	if env.Plan.Kind != "uninstall" || env.Plan.Uninstall.PurgeData || env.Hash == "" {
		t.Fatalf("plan header = %+v", env.Plan)
	}
	if len(env.Plan.Blockers) != 0 {
		t.Fatalf("a state built on this host must not block: %v", env.Plan.Blockers)
	}
	ids := map[string]bool{}
	var hasPurge bool
	for _, s := range env.Plan.Steps {
		ids[s.ID] = true
		if s.ID == "purge" {
			hasPurge = true
		}
	}
	for _, want := range []string{"sandboxes", "services", "state", "client"} {
		if !ids[want] {
			t.Fatalf("step %s missing: %v", want, ids)
		}
	}
	if hasPurge {
		t.Fatal("purge-data no must not plan a purge")
	}

	// The reviewed plan saved the data decision, so --apply needs no flag and
	// gets as far as the root check. With no saved plan and no flag the
	// decision is demanded.
	out.Reset()
	errOut.Reset()
	code = run([]string{"uninstall", "--apply", "--approved", env.Hash, "--state", state}, &out, &errOut)
	if code != ops.CategoryUnauthorized.ExitCode() || !strings.Contains(errOut.String(), "uninstall --apply must run as root") {
		t.Fatalf("non-root apply from the saved plan: exit %d, %s", code, errOut.String())
	}
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	out.Reset()
	errOut.Reset()
	code = run([]string{"uninstall", "--apply", "--approved", env.Hash, "--state", state}, &out, &errOut)
	if code != ops.CategoryInvalidInput.ExitCode() || !strings.Contains(errOut.String(), "--purge-data") {
		t.Fatalf("apply without the data decision and without a saved plan: exit %d, %s", code, errOut.String())
	}

	// The text plan names the hash and the data decision; the command that
	// applies it closes the output.
	out.Reset()
	errOut.Reset()
	if code := run([]string{"uninstall", "--purge-data", "yes", "--state", state}, &out, &errOut); code != 0 {
		t.Fatalf("text plan: exit %d, %s", code, errOut.String())
	}
	if !strings.Contains(out.String(), "sandbox data: DELETED") || !strings.Contains(out.String(), "(data decision: --purge-data yes)") {
		t.Fatalf("text plan = %s", out.String())
	}
	_, shownHash, _ := strings.Cut(out.String(), "plan hash: ")
	shownHash, _, _ = strings.Cut(shownHash, "\n")
	if os.Geteuid() != 0 && (shownHash == "" || !strings.Contains(errOut.String(), "✓ data decision saved in ") ||
		!strings.Contains(errOut.String(), "→ review the plan above, then apply it as root\n    sudo ") ||
		!strings.HasSuffix(errOut.String(), " uninstall --apply --approved "+shownHash+"\n")) {
		t.Fatalf("text plan stderr = %s", errOut.String())
	}
}

func TestSetupUninstallClientRemovesOperatorFilesOnly(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("the client step refuses to run as root by design")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("SMITH_REMOTES", filepath.Join(home, ".config", "smith", "remotes.yaml"))
	for _, rel := range []string{".ssh/smith.conf", ".ssh/smith_known_hosts", ".ssh/id_ed25519_smith", ".ssh/config", ".config/smith/remotes.yaml"} {
		p := filepath.Join(home, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("x\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	var out, errOut bytes.Buffer
	if code := run([]string{"uninstall", "--client", "--non-interactive", "--purge-data", "no"}, &out, &errOut); code != 0 {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
	for _, gone := range []string{".ssh/smith.conf", ".ssh/smith_known_hosts", ".config/smith/remotes.yaml"} {
		if _, err := os.Stat(filepath.Join(home, gone)); err == nil {
			t.Fatalf("%s must be removed", gone)
		}
		if !strings.Contains(errOut.String(), "✓ removed "+filepath.Join(home, gone)+"\n") {
			t.Fatalf("removal of %s not reported: %s", gone, errOut.String())
		}
	}
	// Without a purge the key stays. A ~/.ssh/config that carries no
	// smith fence is not setup's to touch and stays byte for byte.
	if _, err := os.Stat(filepath.Join(home, ".ssh", "id_ed25519_smith")); err != nil {
		t.Fatalf("the key must be kept: %v", err)
	}
	if data, err := os.ReadFile(filepath.Join(home, ".ssh", "config")); err != nil || string(data) != "x\n" {
		t.Fatalf("an unfenced ssh config must stay as it was: %q %v", data, err)
	}
}

// TestSetupClientOwnsOneFencedIncludeAndKeepsAnAgentHeldKey covers the two
// operator-side behaviours added after the first production walk-through:
// the Include herdr and VS Code need lives in a fenced block setup owns, and
// a key whose private half sits in an SSH agent (only the .pub on disk) is
// recognised instead of being replaced by a fresh pair.
func TestSetupClientOwnsOneFencedIncludeAndKeepsAnAgentHeldKey(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("the client step refuses to run as root by design")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("SMITH_REMOTES", filepath.Join(home, ".config", "smith", "remotes.yaml"))
	sshDir := filepath.Join(home, ".ssh")
	if err := os.MkdirAll(sshDir, 0o700); err != nil {
		t.Fatal(err)
	}
	orig := "Host *\n  IdentityAgent ~/.ssh/agent.sock\n"
	if err := os.WriteFile(filepath.Join(sshDir, "config"), []byte(orig), 0o600); err != nil {
		t.Fatal(err)
	}
	// Only the public half on disk: the private key is in an agent.
	if err := os.WriteFile(filepath.Join(sshDir, "id_ed25519_smith.pub"), []byte("ssh-ed25519 AAAA test\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// The client step reports on stderr; run returns what the operator sees.
	var out, errOut bytes.Buffer
	run := func(args ...string) (string, int) {
		out.Reset()
		errOut.Reset()
		code := run(args, &out, &errOut)
		return out.String() + errOut.String(), code
	}
	seen, code := run("install", "--client", "--non-interactive")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, seen)
	}
	if !strings.Contains(seen, "· ~/.ssh/id_ed25519_smith.pub exists without a private key; treating the key as held by your SSH agent") || strings.Contains(seen, "would run: ssh-keygen") {
		t.Fatalf("an agent-held key must be kept, not regenerated: %s", seen)
	}
	if !strings.Contains(seen, "✓ added a fenced Include of ~/.ssh/smith.conf at the top of ~/.ssh/config") {
		t.Fatalf("the new Include must be reported: %s", seen)
	}
	cfg, err := os.ReadFile(filepath.Join(sshDir, "config"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(cfg), "# BEGIN smith") || !strings.Contains(string(cfg), "\nInclude ~/.ssh/smith.conf\n") || !strings.HasSuffix(string(cfg), orig) {
		t.Fatalf("fenced Include must sit on top of the operator's config:\n%s", cfg)
	}
	if st, _ := os.Stat(filepath.Join(sshDir, "config")); st.Mode().Perm() != 0o600 {
		t.Fatalf("ssh config mode = %o", st.Mode().Perm())
	}
	// Idempotent.
	seen, code = run("install", "--client", "--non-interactive")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, seen)
	}
	again, _ := os.ReadFile(filepath.Join(sshDir, "config"))
	if string(again) != string(cfg) || !strings.Contains(seen, "· ~/.ssh/config already includes ~/.ssh/smith.conf") {
		t.Fatalf("second run must change nothing: %s\n%s", seen, again)
	}

	// Uninstall with purge: the fence goes, the operator's content stays,
	// and the .pub of an agent-held key is not setup's to delete.
	seen, code = run("uninstall", "--client", "--non-interactive", "--purge-data", "yes")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, seen)
	}
	restored, _ := os.ReadFile(filepath.Join(sshDir, "config"))
	if string(restored) != orig {
		t.Fatalf("uninstall must remove exactly the fenced block:\n%q\nwant\n%q", restored, orig)
	}
	if _, err := os.Stat(filepath.Join(sshDir, "id_ed25519_smith.pub")); err != nil {
		t.Fatal("the .pub of an agent-held key must be kept even on purge")
	}
	if !strings.Contains(seen, "agent-held key setup did not create; kept") || !strings.Contains(seen, "✓ removed the fenced Include of ~/.ssh/smith.conf from ~/.ssh/config") {
		t.Fatalf("output = %s", seen)
	}

	// --no-ssh-config leaves the file alone and names the line instead.
	seen, code = run("install", "--client", "--non-interactive", "--no-ssh-config")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, seen)
	}
	untouched, _ := os.ReadFile(filepath.Join(sshDir, "config"))
	if string(untouched) != orig || !strings.Contains(seen, "→ add this line once at the top of ~/.ssh/config (--no-ssh-config: not edited)\n    Include ~/.ssh/smith.conf\n") {
		t.Fatalf("--no-ssh-config: %q / %s", untouched, seen)
	}

	// A pair setup could have generated is removed together on purge.
	for _, f := range []string{"id_ed25519_smith", "id_ed25519_smith.pub"} {
		if err := os.WriteFile(filepath.Join(sshDir, f), []byte("k\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if seen, code := run("uninstall", "--client", "--non-interactive", "--purge-data", "yes"); code != 0 {
		t.Fatalf("exit %d: %s", code, seen)
	}
	for _, f := range []string{"id_ed25519_smith", "id_ed25519_smith.pub"} {
		if _, err := os.Stat(filepath.Join(sshDir, f)); err == nil {
			t.Fatalf("%s must be removed on purge when the pair exists", f)
		}
	}
}

func TestSetupSavesTheReviewedPlanAndApplyReadsIt(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("the saved-plan flow is for the operator")
	}
	state := t.TempDir()
	t.Setenv("XDG_STATE_HOME", state)
	lock := testLockPath(t)
	dist := t.TempDir()
	var out, errOut bytes.Buffer
	code := run([]string{"--json", "install", "--non-interactive", "--remote-access=no", "--lock", lock, "--dist", dist}, &out, &errOut)
	if code != 0 {
		t.Fatalf("plan: exit %d %s", code, errOut.String())
	}
	var env struct {
		Hash string `json:"hash"`
	}
	if err := json.Unmarshal(out.Bytes(), &env); err != nil {
		t.Fatal(err)
	}
	saved := filepath.Join(state, "smith", "last-setup-plan.json")
	data, err := os.ReadFile(saved)
	if err != nil {
		t.Fatalf("the reviewed plan must be saved: %v", err)
	}
	if !strings.Contains(string(data), env.Hash) || !strings.Contains(string(data), lock) {
		t.Fatalf("saved plan = %s", data)
	}
	// Apply without any answer, lock or dist flag: the saved plan supplies
	// them, so the request gets as far as the root check instead of failing
	// on missing answers.
	out.Reset()
	errOut.Reset()
	code = run([]string{"install", "--apply", "--approved", env.Hash}, &out, &errOut)
	if code != ops.CategoryUnauthorized.ExitCode() || strings.Contains(errOut.String(), "needs the answers") {
		t.Fatalf("apply from the saved plan: exit %d %s", code, errOut.String())
	}
	// A reviewed plan for other answers gives another hash; the saved file
	// follows the latest review.
	out.Reset()
	errOut.Reset()
	if code := run([]string{"--json", "install", "--non-interactive", "--remote-access=no", "--adapters", "claude", "--lock", lock, "--dist", dist}, &out, &errOut); code != 0 {
		t.Fatalf("second plan: exit %d %s", code, errOut.String())
	}
	var second struct {
		Hash string `json:"hash"`
	}
	_ = json.Unmarshal(out.Bytes(), &second)
	if second.Hash == env.Hash {
		t.Fatal("different answers must give a different hash")
	}
	data, _ = os.ReadFile(saved)
	if !strings.Contains(string(data), second.Hash) {
		t.Fatalf("the saved plan must follow the latest review: %s", data)
	}
}

// TestExplainRefusedApplyNamesTheRealReason covers the message an operator
// actually reads when an apply is refused. The hash alone cannot say why,
// and the most common cause is planning with one smith and applying with
// another, which the old message blamed on the host.
func TestExplainRefusedApplyNamesTheRealReason(t *testing.T) {
	plan := &setup.Plan{Version: 1, HostID: "h", Family: "arch",
		Steps: []setup.Step{{ID: "packages", Title: "packages"}}}
	approved := plan.Hash()
	planFile := "/home/alice/.local/state/smith/last-setup-plan.json"

	// A different build: the message names both versions and how to fix it.
	saved := &reviewedPlan{Hash: approved, Sections: plan.Sections(),
		Version: "dev", Commit: "abc1234", Binary: "/home/alice/Projects/smith/bin/smith"}
	err := explainRefusedApply(saved, plan, approved, planFile)
	if ops.CategoryOf(err) != ops.CategoryPrecondition {
		t.Fatalf("category = %s", ops.CategoryOf(err))
	}
	for _, want := range []string{"reviewed with smith dev (abc1234)", "this is smith " + version.Version} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("message %q is missing %q", err.Error(), want)
		}
	}
	if !strings.Contains(err.Error(), "sudo /home/alice/Projects/smith/bin/smith install --apply --approved "+approved) {
		t.Fatalf("the remediation must be the command to run: %v", err)
	}

	// Same build, but the plan itself changed: the message says which part.
	saved = &reviewedPlan{Hash: approved, Version: version.Version, Commit: version.Commit,
		Sections: map[string]string{"kind": plan.Sections()["kind"], "host": "other", "answers": plan.Sections()["answers"],
			"allocation": plan.Sections()["allocation"], "steps": "other"}}
	err = explainRefusedApply(saved, plan, approved, planFile)
	if !strings.Contains(err.Error(), "host and steps changed since it was reviewed") {
		t.Fatalf("message = %v", err)
	}

	// The operator passed a hash that is not the saved plan's.
	saved = &reviewedPlan{Hash: "0000", Version: version.Version, Commit: version.Commit}
	err = explainRefusedApply(saved, plan, approved, planFile)
	if !strings.Contains(err.Error(), planFile) || !strings.Contains(err.Error(), "0000") {
		t.Fatalf("message = %v", err)
	}

	// Nothing saved at all: the generic reason, unchanged.
	err = explainRefusedApply(nil, plan, approved, planFile)
	if !strings.Contains(err.Error(), "the host or the inputs changed") {
		t.Fatalf("message = %v", err)
	}
}

// TestPlanSectionsCoverExactlyWhatTheHashCovers keeps the diagnosis honest:
// a change that moves the plan hash must show up as a changed section, or
// the message would claim nothing changed.
func TestPlanSectionsCoverExactlyWhatTheHashCovers(t *testing.T) {
	base := &setup.Plan{Version: 1, HostID: "h", Family: "arch",
		Answers: setup.Answers{GatewayHost: "devbox"},
		Steps:   []setup.Step{{ID: "packages", Title: "packages"}}}
	for name, mutate := range map[string]func(p *setup.Plan){
		"steps":      func(p *setup.Plan) { p.Steps[0].Title = "other" },
		"answers":    func(p *setup.Plan) { p.Answers.GatewayHost = "other" },
		"allocation": func(p *setup.Plan) { p.Allocation.SubUID = setup.IDRange{Start: 200000, Count: 65536} },
		"host":       func(p *setup.Plan) { p.HostID = "other" },
		"kind":       func(p *setup.Plan) { p.Kind = setup.PlanUninstall },
	} {
		changed := *base
		changed.Steps = append([]setup.Step(nil), base.Steps...)
		mutate(&changed)
		if changed.Hash() == base.Hash() {
			t.Fatalf("%s must change the plan hash", name)
		}
		got := setup.ChangedSections(base.Sections(), changed.Sections())
		if len(got) != 1 || got[0] != name {
			t.Fatalf("%s reported as %v", name, got)
		}
	}
	// Notes and the derived state are outside the hash, so they must not be
	// reported as a change either.
	quiet := *base
	quiet.Notes = []string{"herdr is on the operator's PATH"}
	if setup.ChangedSections(base.Sections(), quiet.Sections()) != nil {
		t.Fatal("notes must not look like a change")
	}
}

// TestCheckIdentityAcceptsAnAgentHeldKey pins what attach, ssh, code and
// ssh-config require of the device key: either half on disk. An operator who
// moves the private key into an SSH agent keeps only the .pub, and ssh resolves
// IdentityFile through it; refusing that case broke the first attach after
// exactly that move.
func TestCheckIdentityAcceptsAnAgentHeldKey(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	if err := os.MkdirAll(filepath.Join(home, ".ssh"), 0o700); err != nil {
		t.Fatal(err)
	}
	// Neither half: refused, and the remediation covers both ways out.
	err := checkIdentity("~/.ssh/id_ed25519_smith")
	if ops.CategoryOf(err) != ops.CategoryPrecondition || !strings.Contains(err.Error(), "ssh-add -L") || !strings.Contains(err.Error(), "ssh-keygen") {
		t.Fatalf("missing key = %v", err)
	}
	// Only the public half: accepted.
	if err := os.WriteFile(filepath.Join(home, ".ssh", "id_ed25519_smith.pub"), []byte("ssh-ed25519 AAAA x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := checkIdentity("~/.ssh/id_ed25519_smith"); err != nil {
		t.Fatalf("agent-held key must be accepted: %v", err)
	}
	// Only the private half: accepted as before.
	if err := os.Remove(filepath.Join(home, ".ssh", "id_ed25519_smith.pub")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".ssh", "id_ed25519_smith"), []byte("k\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := checkIdentity("~/.ssh/id_ed25519_smith"); err != nil {
		t.Fatalf("private key on disk must be accepted: %v", err)
	}
	if err := checkIdentity("relative/path"); ops.CategoryOf(err) != ops.CategoryInvalidInput {
		t.Fatalf("relative identity = %v", err)
	}
}

// usePackageBuild makes the running test binary behave like a package build
// for one test: the install paths of a native package and Mode=package.
func usePackageBuild(t *testing.T) {
	t.Helper()
	saved := [6]string{paths.Bindir, paths.Libexecdir, paths.Datadir, paths.Unitdir, paths.Sysconfdir, paths.Mode}
	paths.Bindir, paths.Libexecdir, paths.Datadir = "/usr/bin", "/usr/lib/smith", "/usr/share/smith"
	paths.Unitdir, paths.Sysconfdir, paths.Mode = "/usr/lib/systemd/system", "/etc", paths.ModePackage
	t.Cleanup(func() {
		paths.Bindir, paths.Libexecdir, paths.Datadir, paths.Unitdir, paths.Sysconfdir, paths.Mode = saved[0], saved[1], saved[2], saved[3], saved[4], saved[5]
	})
}

// TestSetupInAPackageBuildRefusesDistAndPlansNoBinaries runs the real command
// against this host as a package build would: --dist is invalid input, and
// the plan carries neither a packages nor a binaries step. The host has no
// package units, so the plan reports them as blockers rather than pretending.
func TestSetupInAPackageBuildRefusesDistAndPlansNoBinaries(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	usePackageBuild(t)
	var out, errOut bytes.Buffer
	if code := run([]string{"install", "--non-interactive", "--remote-access=no", "--lock", testLockPath(t), "--dist", t.TempDir()}, &out, &errOut); code != 2 || !strings.Contains(errOut.String(), "installed by a package") {
		t.Fatalf("--dist in a package build must be invalid_input: %d %s", code, errOut.String())
	}
	out.Reset()
	errOut.Reset()
	code := run([]string{"--json", "install", "--non-interactive", "--remote-access=no", "--lock", testLockPath(t)}, &out, &errOut)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
	var env struct {
		Plan struct {
			Mode  string `json:"mode"`
			Steps []struct {
				ID string `json:"id"`
			} `json:"steps"`
			Blockers []string `json:"blockers"`
		} `json:"plan"`
	}
	if err := json.Unmarshal(out.Bytes(), &env); err != nil {
		t.Fatalf("json: %v\n%s", err, out.String())
	}
	if env.Plan.Mode != paths.ModePackage {
		t.Fatalf("plan mode = %q", env.Plan.Mode)
	}
	for _, s := range env.Plan.Steps {
		if s.ID == "binaries" || s.ID == "packages" {
			t.Fatalf("a package build plans no %s step: %+v", s.ID, env.Plan.Steps)
		}
	}
	unitBlocker := false
	for _, b := range env.Plan.Blockers {
		if strings.Contains(b, "/usr/lib/systemd/system/") && strings.Contains(b, "is missing") {
			unitBlocker = true
		}
		if strings.Contains(b, "--dist") {
			t.Fatalf("a package build must not ask for --dist: %s", b)
		}
	}
	if _, err := os.Stat(setup.StaticUnitPath("smithd.service")); err != nil && !unitBlocker {
		t.Fatalf("this host has no package units, so the plan must say so: %v", env.Plan.Blockers)
	}
}

// TestDoctorInAPackageBuildDefaultsTheLockToThePackagesCopy: without --lock,
// a package build's doctor reads the lock the package installs under its data
// directory when runtime.image_lock is not there (ADR-0017, M12.2), so a host
// installed from a package gets the lock rows without any flag. An explicit
// --lock is still taken as given.
func TestDoctorInAPackageBuildDefaultsTheLockToThePackagesCopy(t *testing.T) {
	usePackageBuild(t)
	paths.Datadir = t.TempDir()
	// No configuration file: runtime.image_lock is the built-in default,
	// which does not exist here, so the package copy is the fallback.
	missingConfig := filepath.Join(t.TempDir(), "none.yaml")
	lockOf := func(args ...string) (string, string) {
		var out, errOut bytes.Buffer
		code := run(append([]string{"--json", "--config", missingConfig, "doctor", "--state", filepath.Join(t.TempDir(), "none.json")}, args...), &out, &errOut)
		if code != 0 && code != 8 {
			t.Fatalf("exit %d: %s", code, errOut.String())
		}
		var env struct {
			Data struct {
				Checks []struct {
					ID     string `json:"id"`
					Status string `json:"status"`
					Detail string `json:"detail"`
				} `json:"checks"`
			} `json:"data"`
		}
		if err := json.Unmarshal(out.Bytes(), &env); err != nil {
			t.Fatalf("json: %v\n%s", err, out.String())
		}
		for _, c := range env.Data.Checks {
			if c.ID == "lock" {
				return c.Status, c.Detail
			}
		}
		t.Fatalf("no lock check in %s", out.String())
		return "", ""
	}

	// The package copy is missing: the report names that path, not the
	// configured one, and does not pretend no lock was provided.
	packageLock := filepath.Join(paths.Datadir, "images", "versions.lock.yaml")
	if status, detail := lockOf(); status != "FAIL" || !strings.Contains(detail, packageLock) {
		t.Fatalf("missing package lock = %s %q", status, detail)
	}
	if err := os.MkdirAll(filepath.Dir(packageLock), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(packageLock, []byte("schema_version: 1\ncomponents:\n  herdr:\n    version: \"0.8.2\"\n    protocol: 20\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if status, detail := lockOf(); status != "PASS" || !strings.Contains(detail, "every component is pinned") {
		t.Fatalf("package lock = %s %q", status, detail)
	}
	// --lock wins over the package copy.
	if status, detail := lockOf("--lock", testLockPath(t)); status != "WARN" || !strings.Contains(detail, "components.claude-code.version") {
		t.Fatalf("explicit --lock = %s %q", status, detail)
	}
}

// TestSetupInAPackageBuildDefaultsTheLockToThePackagesCopy: a package ships
// the version lock under its data directory, so setup needs no --lock there;
// a package without it is a broken install and is named as such.
func TestSetupInAPackageBuildDefaultsTheLockToThePackagesCopy(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	usePackageBuild(t)
	paths.Datadir = t.TempDir()
	var out, errOut bytes.Buffer
	if code := run([]string{"install", "--non-interactive", "--remote-access=no"}, &out, &errOut); code != ops.CategoryPrecondition.ExitCode() || !strings.Contains(errOut.String(), "smith-host") || !strings.Contains(errOut.String(), paths.Datadir) {
		t.Fatalf("a missing package lock must be a precondition naming the package: %d %s", code, errOut.String())
	}
	lockDir := filepath.Join(paths.Datadir, "images")
	if err := os.MkdirAll(lockDir, 0o755); err != nil {
		t.Fatal(err)
	}
	src, err := os.ReadFile(testLockPath(t))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(lockDir, "versions.lock.yaml"), src, 0o600); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	errOut.Reset()
	if code := run([]string{"--json", "install", "--non-interactive", "--remote-access=no"}, &out, &errOut); code != 0 {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
	var env struct {
		Plan struct {
			Steps []struct {
				ID    string `json:"id"`
				Files []struct {
					Path    string `json:"path"`
					Content string `json:"content"`
				} `json:"files"`
			} `json:"steps"`
		} `json:"plan"`
	}
	if err := json.Unmarshal(out.Bytes(), &env); err != nil {
		t.Fatalf("json: %v\n%s", err, out.String())
	}
	// The installed lock copy (ADR-0013) is the package's file.
	found := false
	for _, s := range env.Plan.Steps {
		for _, f := range s.Files {
			if strings.HasSuffix(f.Path, "/images/versions.lock.yaml") && strings.Contains(f.Content, "tag: test") {
				found = true
			}
		}
	}
	if !found {
		t.Fatal("the plan must install the package's lock copy next to the configuration")
	}
}
