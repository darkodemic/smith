package main

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/darkodemic/smith/internal/localrepo"
	"github.com/darkodemic/smith/internal/sandbox"
)

// sandboxesByName lists every sandbox on the harness daemon.
func (h *cliHarness) sandboxesByName() map[string]sandbox.Summary {
	h.t.Helper()
	var rows []sandbox.Summary
	h.runJSON(&rows, "list", "--all")
	out := map[string]sandbox.Summary{}
	for _, r := range rows {
		out[r.Name] = r
	}
	return out
}

// pruneFixture creates app-1 (running), app-2 (created, never started),
// other-1 (running, another project) and loose (running, no project).
func pruneFixture(t *testing.T, h *cliHarness) {
	t.Helper()
	h.mustRun("create", "--project", "app", "--agent", "fake")
	h.mustRun("create", "--project", "app", "--agent", "fake")
	h.mustRun("create", "--project", "other", "--agent", "fake")
	h.mustRun("create", "loose", "--agent", "fake")
	for _, name := range []string{"app-1", "other-1", "loose"} {
		h.mustRun("start", name, "--no-agent")
	}
	got := h.sandboxesByName()
	if len(got) != 4 || got["app-1"].Runtime != string(sandbox.RuntimeRunning) || got["app-2"].Runtime == string(sandbox.RuntimeRunning) {
		t.Fatalf("fixture = %+v", got)
	}
}

// pruneJSON runs prune with --json and decodes the report, whatever the
// exit code.
func (h *cliHarness) pruneJSON(args ...string) (pruneReport, int) {
	h.t.Helper()
	out, errOut, code := h.run(append([]string{"--json", "prune"}, args...)...)
	var env struct {
		Data pruneReport `json:"data"`
	}
	if err := json.Unmarshal([]byte(out), &env); err != nil {
		h.t.Fatalf("prune %v: %v\nstdout: %s\nstderr: %s", args, err, out, errOut)
	}
	return env.Data, code
}

func TestPruneScopeRules(t *testing.T) {
	h := newCLIHarness(t)
	work := filepath.Join(h.home, "Projects", "app")
	if err := os.MkdirAll(work, 0o700); err != nil {
		t.Fatal(err)
	}
	contextSeams(t, work, false)
	pruneFixture(t, h)

	// Without a scope prune refuses before it connects or lists anything.
	errOut := h.mustFail("needs a scope and there is no project context here", "prune", "--apply", "--yes")
	if !strings.Contains(errOut, "--project NAME") || !strings.Contains(errOut, "--all") {
		t.Fatalf("the refusal must name both scopes: %s", errOut)
	}
	h.mustFail("--all and --project exclude each other", "prune", "--all", "--project", "app")
	h.mustFail("--discard-unfetched only applies with --purge", "prune", "--all", "--discard-unfetched")
	if _, _, code := h.run("prune"); code != 2 {
		t.Fatalf("a missing scope is invalid input, exit %d", code)
	}

	// --project limits the plan to one project.
	rep, code := h.pruneJSON("--project", "app")
	if code != 0 || rep.Scope != "project" || rep.Project != "app" || rep.Applied || len(rep.Sandboxes) != 2 {
		t.Fatalf("--project app = %d %+v", code, rep)
	}
	// --all covers every project and the sandboxes of none.
	rep, _ = h.pruneJSON("--all")
	if rep.Scope != "all" || len(rep.Sandboxes) != 4 {
		t.Fatalf("--all = %+v", rep)
	}

	// The project context narrows the default, and the header says so.
	h.mustRun("project", "add", "app")
	h.mustRun("project", "use", "app")
	out, errOut, code := h.run("prune")
	if code != 0 || !strings.Contains(errOut, "smith prune · project app (binding ~/Projects/app)") ||
		!strings.Contains(out, "app-1") || !strings.Contains(out, "app-2") || strings.Contains(out, "other-1") || strings.Contains(out, "loose") {
		t.Fatalf("prune in a bound folder: %d\n%s\n%s", code, out, errOut)
	}
	// --all is explicit even inside a context.
	_, errOut, _ = h.run("prune", "--all")
	if !strings.Contains(errOut, "smith prune · every sandbox on this host") {
		t.Fatalf("--all header: %s", errOut)
	}
	// A project without sandboxes is not an error.
	if all := h.mustRunAll("prune", "--project", "empty"); !strings.Contains(all, "project empty has no sandbox") {
		t.Fatalf("empty project = %s", all)
	}
}

func TestPruneDryRunListsWithoutRemoving(t *testing.T) {
	h := newCLIHarness(t)
	contextSeams(t, h.home, false)
	pruneFixture(t, h)
	before := h.sandboxesByName()
	calls := h.be.CallCount("DestroyRuntime") + h.be.CallCount("Stop")

	out, errOut, code := h.run("prune", "--project", "app")
	if code != 0 {
		t.Fatalf("dry run: %d %s", code, errOut)
	}
	for _, want := range []string{"NAME", "PROJECT", "RUNTIME", "ACTION", "NOTE", "stop, remove runtime", "remove runtime"} {
		if !strings.Contains(out, want) {
			t.Fatalf("plan lacks %q:\n%s", want, out)
		}
	}
	if !strings.Contains(errOut, "dry run: nothing was stopped or removed") || !strings.Contains(errOut, "smith prune --project app --apply") {
		t.Fatalf("dry run stderr:\n%s", errOut)
	}
	out, _, _ = h.run("prune", "--all", "--purge")
	if !strings.Contains(out, "stop, purge") || !strings.Contains(out, "loose") {
		t.Fatalf("purge plan:\n%s", out)
	}
	rep, _ := h.pruneJSON("--all", "--purge")
	stops := 0
	for _, r := range rep.Sandboxes {
		if r.Stop {
			stops++
		}
		if r.Outcome != "" || r.Result != nil {
			t.Fatalf("a dry run has no outcome: %+v", r)
		}
	}
	if !rep.Purge || rep.Applied || stops != 3 {
		t.Fatalf("json plan = %+v", rep)
	}

	if after := h.sandboxesByName(); len(after) != len(before) || after["app-1"].Runtime != before["app-1"].Runtime {
		t.Fatalf("a dry run must not change anything: %+v", after)
	}
	if got := h.be.CallCount("DestroyRuntime") + h.be.CallCount("Stop"); got != calls {
		t.Fatalf("a dry run reached the backend: %d stop/destroy calls, want %d", got, calls)
	}
}

func TestPruneApplyStopsLiveSandboxesBeforeDestroy(t *testing.T) {
	h := newCLIHarness(t)
	contextSeams(t, h.home, false)
	pruneFixture(t, h)

	out, errOut, code := h.run("prune", "--project", "app", "--apply", "--yes")
	if code != 0 {
		t.Fatalf("apply: %d\n%s\n%s", code, out, errOut)
	}
	stopped := strings.Index(errOut, "✓ stopped app-1")
	removed := strings.Index(errOut, "✓ removed the runtime of app-1")
	if stopped < 0 || removed < 0 || stopped > removed {
		t.Fatalf("app-1 must be stopped before its runtime is removed:\n%s", errOut)
	}
	if strings.Contains(errOut, "stopped app-2") || !strings.Contains(errOut, "✓ removed the runtime of app-2") {
		t.Fatalf("app-2 never ran and needs no stop:\n%s", errOut)
	}
	if !strings.Contains(errOut, "✓ removed the runtimes of 2 sandboxes") || !strings.Contains(errOut, "smith prune --project app --purge") || !strings.Contains(errOut, "smith gc") {
		t.Fatalf("summary and next:\n%s", errOut)
	}
	got := h.sandboxesByName()
	// Without --purge the sandboxes stay, stopped, with their data.
	if len(got) != 4 || got["app-1"].Runtime != string(sandbox.RuntimeStopped) {
		t.Fatalf("after prune without --purge: %+v", got)
	}
	if got["other-1"].Runtime != string(sandbox.RuntimeRunning) || got["loose"].Runtime != string(sandbox.RuntimeRunning) {
		t.Fatalf("sandboxes outside the scope must be untouched: %+v", got)
	}

	// --purge --all removes everything, stopping what still runs; the JSON
	// report carries each outcome.
	rep, code := h.pruneJSON("--all", "--purge", "--apply", "--yes")
	if code != 0 || !rep.Applied || len(rep.Sandboxes) != 4 {
		t.Fatalf("purge all = %d %+v", code, rep)
	}
	for _, r := range rep.Sandboxes {
		if r.Outcome != prunePurged || r.Result == nil || !r.Result.SandboxDeleted {
			t.Fatalf("outcome of %s = %+v", r.Name, r)
		}
	}
	if got := h.sandboxesByName(); len(got) != 0 {
		t.Fatalf("after purge all: %+v", got)
	}
}

func TestPrunePurgeGuardSkipsOneAndContinues(t *testing.T) {
	h := newCLIHarness(t)
	contextSeams(t, h.home, false)
	t.Setenv("SMITH_LOCAL_REPOS", filepath.Join(t.TempDir(), "local-repos.json"))
	for range 3 {
		h.mustRun("create", "--project", "app", "--agent", "fake")
	}
	// app-2 came from a local folder and holds a branch the checkout lacks.
	id := h.sandboxesByName()["app-2"].ID
	checked := time.Now().UTC()
	st := &localrepo.State{SchemaVersion: localrepo.StateSchemaVersion, Sandboxes: map[string]*localrepo.Record{
		id: {SandboxID: id, Sandbox: "app-2", Repos: []localrepo.Repo{{Name: "app", Dir: filepath.Join(h.home, "Projects", "app")}}, CheckedAt: &checked, Unfetched: []string{"app: main"}},
	}}
	if err := st.Save(localrepo.DefaultStatePath()); err != nil {
		t.Fatal(err)
	}

	out, _, _ := h.run("prune", "--project", "app", "--purge")
	if !strings.Contains(out, "skip") || !strings.Contains(out, "purge refused: app-2 holds work that is not local yet: app: main") {
		t.Fatalf("the plan must show the refusal:\n%s", out)
	}

	out, errOut, code := h.run("prune", "--project", "app", "--purge", "--apply", "--yes")
	if code != 8 {
		t.Fatalf("a skipped sandbox must fail the command with precondition_failed, exit %d\n%s\n%s", code, out, errOut)
	}
	for _, want := range []string{"✓ deleted app-1", "✓ deleted app-3", "! skipped app-2, nothing was changed: app-2 holds work that is not local yet: app: main",
		"smith fetch app-2", "✓ deleted 2 of 3 sandboxes", "1 of 3 sandboxes not pruned: app-2 (skipped)"} {
		if !strings.Contains(errOut, want) {
			t.Fatalf("stderr lacks %q:\n%s", want, errOut)
		}
	}
	if got := h.sandboxesByName(); len(got) != 1 || got["app-2"].ID != id {
		t.Fatalf("only app-2 may remain: %+v", got)
	}
	if st, err := localrepo.LoadState(localrepo.DefaultStatePath()); err != nil || st.Sandboxes[id] == nil {
		t.Fatalf("the record of the skipped sandbox must stay: %+v %v", st, err)
	}

	// --discard-unfetched passes through to the guard, as on destroy.
	rep, code := h.pruneJSON("--project", "app", "--purge", "--discard-unfetched", "--apply", "--yes")
	if code != 0 || len(rep.Sandboxes) != 1 || rep.Sandboxes[0].Guard != guardDiscarded || rep.Sandboxes[0].Outcome != prunePurged {
		t.Fatalf("discard = %d %+v", code, rep)
	}
	if st, err := localrepo.LoadState(localrepo.DefaultStatePath()); err != nil || len(st.Sandboxes) != 0 {
		t.Fatalf("the record must go with the purge: %+v %v", st, err)
	}
}

func TestPrunePartialFailureExitsNonZero(t *testing.T) {
	h := newCLIHarness(t)
	contextSeams(t, h.home, false)
	for range 3 {
		h.mustRun("create", "--project", "app", "--agent", "fake")
	}
	// The first sandbox's volumes cannot be removed; the others go on.
	h.be.FailNext("DestroyVolumes", errors.New("disk on fire"))
	rep, code := h.pruneJSON("--project", "app", "--purge", "--apply", "--yes")
	if code != 9 {
		t.Fatalf("a backend failure must give backend_failure, exit %d: %+v", code, rep)
	}
	failed, purged := 0, 0
	for _, r := range rep.Sandboxes {
		switch r.Outcome {
		case pruneFailed:
			failed++
			if r.Error == nil || !strings.Contains(r.Error.Message, "disk on fire") {
				t.Fatalf("failed row = %+v", r)
			}
		case prunePurged:
			purged++
		}
	}
	if failed != 1 || purged != 2 || len(h.sandboxesByName()) != 1 {
		t.Fatalf("outcomes: %d failed, %d purged: %+v", failed, purged, rep)
	}

	// In text the failure is one line with its reason, and the command
	// ends with an error that names what is left.
	_, errOut, code := h.run("prune", "--project", "app", "--apply", "--yes")
	if code != 0 {
		t.Fatalf("the remaining sandbox can still lose its runtime: %d %s", code, errOut)
	}
	h.be.FailNext("DestroyVolumes", errors.New("disk on fire"))
	_, errOut, code = h.run("prune", "--project", "app", "--purge", "--apply", "--yes")
	if code != 9 || !strings.Contains(errOut, "✗ could not delete app-") || !strings.Contains(errOut, "disk on fire") || !strings.Contains(errOut, "1 of 1 sandbox not pruned") {
		t.Fatalf("text failure: %d\n%s", code, errOut)
	}
}

func TestPruneConfirmation(t *testing.T) {
	h := newCLIHarness(t)
	contextSeams(t, h.home, false)
	h.mustRun("create", "--project", "app", "--agent", "fake")
	h.mustRun("create", "--project", "app", "--agent", "fake")

	// No terminal and no --yes: refused before anything changes.
	h.mustFail("there is no terminal to ask on", "prune", "--project", "app", "--apply")
	if _, errOut, code := h.run("--json", "prune", "--project", "app", "--apply"); code != 8 {
		t.Fatalf("JSON mode without --yes: %d %s", code, errOut)
	}
	out, _, _ := h.run("--json", "prune", "--project", "app", "--apply")
	if !strings.Contains(out, "needs --yes in JSON mode") {
		t.Fatalf("JSON refusal = %s", out)
	}

	// On a terminal: no is no, yes removes the runtimes.
	interactiveTerminal = func() bool { return true }
	if _, errOut, _, err := h.execIn("n\n", "prune", "--project", "app", "--apply"); err == nil || !strings.Contains(err.Error(), "prune not confirmed") ||
		!strings.Contains(errOut, "Stop and remove the runtimes of 2 sandboxes on this host?") {
		t.Fatalf("answer no: %v\n%s", err, errOut)
	}
	if _, errOut, _, err := h.execIn("y\n", "prune", "--project", "app", "--apply"); err != nil || !strings.Contains(errOut, "✓ removed the runtime of app-2") {
		t.Fatalf("answer yes: %v\n%s", err, errOut)
	}

	// A purge needs the scope typed out.
	if _, errOut, _, err := h.execIn("yes\n", "prune", "--project", "app", "--purge", "--apply"); err == nil || !strings.Contains(err.Error(), "purge not confirmed") ||
		!strings.Contains(errOut, "this permanently deletes 2 sandboxes") {
		t.Fatalf("purge with the wrong word: %v\n%s", err, errOut)
	}
	if len(h.sandboxesByName()) != 2 {
		t.Fatal("an unconfirmed purge must not delete anything")
	}
	if _, errOut, _, err := h.execIn("app\n", "prune", "--project", "app", "--purge", "--apply"); err != nil || len(h.sandboxesByName()) != 0 {
		t.Fatalf("purge confirmed with the project name: %v\n%s", err, errOut)
	}
	h.mustRun("create", "loose", "--agent", "fake")
	if _, errOut, _, err := h.execIn("app\n", "prune", "--all", "--purge", "--apply"); err == nil || !strings.Contains(errOut, `Type "all" to confirm`) {
		t.Fatalf("--all must ask for the word all: %v\n%s", err, errOut)
	}
	if _, errOut, _, err := h.execIn("all\n", "prune", "--all", "--purge", "--apply"); err != nil || len(h.sandboxesByName()) != 0 {
		t.Fatalf("purge all confirmed: %v\n%s", err, errOut)
	}
}

// TestPruneComparesARunningLocalSandboxBeforeTheStop covers the guard on a
// live sandbox `smith up` created from a bound folder: the comparison runs
// while it still runs, as in `smith stop`, and a refusal leaves it running.
func TestPruneComparesARunningLocalSandboxBeforeTheStop(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	h := newCLIHarness(t)
	t.Setenv("SMITH_LOCAL_REPOS", filepath.Join(t.TempDir(), "local-repos.json"))
	pub := writeDeviceKey(t, filepath.Join(h.home, ".ssh"), "id_ed25519_smith")
	work := filepath.Join(h.home, "Projects", "app")
	if err := os.MkdirAll(work, 0o700); err != nil {
		t.Fatal(err)
	}
	gitIn(t, work, "init", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(work, "main.go"), []byte("package main\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	gitIn(t, work, "add", ".")
	gitIn(t, work, "commit", "-q", "-m", "first")
	head := gitIn(t, work, "rev-parse", "HEAD")
	contextSeams(t, work, false)
	h.mustRun("project", "add", "app")
	h.mustRun("project", "use", "app")
	h.mustRun("project", "set", "app", "--agent", "fake")
	h.mustRun("access", "key", "add", "laptop", pub, "--all-sandboxes")

	s := &localSeams{}
	if _, errOut, err := h.runLocal(s, "up", "--no-attach"); err != nil {
		t.Fatalf("up: %v\n%s", err, errOut)
	}
	if _, errOut, err := h.runLocal(s, "create"); err != nil {
		t.Fatalf("create: %v\n%s", err, errOut)
	}
	// The agent committed something the local checkout lacks.
	s.status = "0123456789abcdef0123456789abcdef01234567 main\n--smith-status--\n0\n"
	out, errOut, err := h.runLocal(s, "prune", "--purge")
	if err != nil || !strings.Contains(out, "stop, purge") || !strings.Contains(out, "compared right before the stop") {
		t.Fatalf("plan: %v\n%s\n%s", err, out, errOut)
	}
	if len(s.scripts) != 2 {
		t.Fatalf("the dry run must not reach the sandbox: %q", s.scripts)
	}
	_, errOut, err = h.runLocal(s, "prune", "--purge", "--apply", "--yes")
	if err == nil || !strings.Contains(err.Error(), "1 of 2 sandboxes not pruned: app-1 (skipped)") {
		t.Fatalf("prune: %v\n%s", err, errOut)
	}
	if !strings.Contains(errOut, "! skipped app-1, nothing was changed: app-1 holds work that is not local yet: app: main") || !strings.Contains(errOut, "✓ deleted app-2") ||
		strings.Contains(errOut, "stopped app-1") {
		t.Fatalf("prune stderr:\n%s", errOut)
	}
	if got := h.sandboxesByName(); len(got) != 1 || got["app-1"].Runtime != string(sandbox.RuntimeRunning) {
		t.Fatalf("a refused live sandbox must keep running: %+v", got)
	}

	// Once the work is local, the same command stops it and purges it.
	s.status = head + " main\n--smith-status--\n0\n"
	_, errOut, err = h.runLocal(s, "prune", "--purge", "--apply", "--yes")
	stopped, deleted := strings.Index(errOut, "✓ stopped app-1"), strings.Index(errOut, "✓ deleted app-1")
	if err != nil || stopped < 0 || deleted < stopped {
		t.Fatalf("prune after the work came back: %v\n%s", err, errOut)
	}
	if got := h.sandboxesByName(); len(got) != 0 {
		t.Fatalf("after prune: %+v", got)
	}
}
