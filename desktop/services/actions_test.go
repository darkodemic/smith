//go:build linux

package services

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/darkodemic/smith/internal/bindings"
	"github.com/darkodemic/smith/internal/client"
	"github.com/darkodemic/smith/internal/client/machines"
	"github.com/darkodemic/smith/internal/controlapi"
	"github.com/darkodemic/smith/internal/daemontest"
	"github.com/darkodemic/smith/internal/hcmachines"
	"github.com/darkodemic/smith/internal/localrepo"
)

// actionHarness is a daemon, a Core over it and an Actions service whose
// machine sync drives a fake Herdr.
type actionHarness struct {
	t       *testing.T
	h       *daemontest.Harness
	core    *Core
	fleet   *recorder
	actions *Actions
	herdr   *daemontest.FakeHerdr

	mu       sync.Mutex
	progress []Progress
	asked    []Confirmation
	answer   bool
	// during runs while a question is open, for a test of what changes
	// under a dialog.
	during func()
	// onProgress runs with every step an action reports, for a test of
	// what changes while an action is at work.
	onProgress func(Progress)
	// confirm is the confirmer the services of this harness ask with.
	confirm Confirmer
}

func newActionHarness(t *testing.T) *actionHarness {
	t.Helper()
	h := daemontest.Start(t)
	a := &actionHarness{t: t, h: h, fleet: newRecorder(), herdr: h.NewFakeHerdr(t), answer: true}
	old := machineClients
	machineClients = func(remote string) machines.Env {
		return machines.Env{Remote: remote, Herdr: a.herdr.CLI, HC: func() (hcmachines.CLI, string, bool) { return hcmachines.CLI{}, "", false }}
	}
	t.Cleanup(func() { machineClients = old })
	a.core = NewCore(Options{ConfigPath: h.ConfigPath, PollEvery: 20 * time.Millisecond, PollUnreachable: 40 * time.Millisecond, Emit: func(name string, data any) {
		if name == EventProgress {
			a.mu.Lock()
			a.progress = append(a.progress, data.(Progress))
			hook := a.onProgress
			a.mu.Unlock()
			if hook != nil {
				hook(data.(Progress))
			}
			return
		}
		a.fleet.emit(name, data)
	}})
	a.core.Start(context.Background())
	t.Cleanup(a.core.Stop)
	a.confirm = func(_ context.Context, c Confirmation) (bool, error) {
		a.mu.Lock()
		a.asked = append(a.asked, c)
		during, answer := a.during, a.answer
		a.mu.Unlock()
		if during != nil {
			during()
		}
		return answer, nil
	}
	a.actions = NewActions(a.core, a.confirm)
	a.fleet.wait(t, "a reachable daemon", func(s FleetSnapshot) bool { return s.Target.Reachable })
	return a
}

func (a *actionHarness) run(kind, sandbox, confirm string) (ActionResult, error) {
	a.t.Helper()
	return a.actions.Run(ActionRequest{ID: kind + "-1", Kind: kind, Sandbox: sandbox, Confirm: confirm})
}

// must runs one action on the sandbox the tests act on.
func (a *actionHarness) must(kind string) ActionResult {
	a.t.Helper()
	res, err := a.run(kind, "app", "")
	if err != nil {
		a.t.Fatalf("%s app: %v", kind, err)
	}
	return res
}

// runtime is the runtime state of the sandbox the tests act on.
func (a *actionHarness) runtime() string {
	a.t.Helper()
	d, err := NewFleet(a.core).Inspect("app")
	if err != nil {
		a.t.Fatal(err)
	}
	return d.Runtime
}

func (a *actionHarness) lines(id string) string {
	a.mu.Lock()
	defer a.mu.Unlock()
	var out []string
	for _, p := range a.progress {
		if p.ID == id {
			out = append(out, p.Phase+" "+p.Status+" "+p.Text)
		}
	}
	return strings.Join(out, "\n")
}

// TestActionsFollowTheLifecycle covers DSK06 and DSK08 on the Go side: the
// actions change the sandbox with progress, the fleet follows without
// waiting for the next interval, and the Herdr machines end up as the CLI
// would leave them.
func TestActionsFollowTheLifecycle(t *testing.T) {
	a := newActionHarness(t)
	createSandbox(t, a.h, "app")

	res := a.must(ActionStart)
	if res.Message != "started app (fake)" || res.Cancelled {
		t.Fatalf("start = %+v", res)
	}
	if got := strings.Join(res.Notes, "; "); got != "added app to Herdr" {
		t.Fatalf("notes after start = %q", got)
	}
	if a.herdr.State() != "smith-app=app:enabled" {
		t.Fatalf("herdr after start = %q", a.herdr.State())
	}
	lines := a.lines("start-1")
	if !strings.HasPrefix(lines, "begin  starting app") || !strings.HasSuffix(lines, "end ok started app (fake)") {
		t.Fatalf("progress of the start:\n%s", lines)
	}
	a.fleet.wait(t, "the running sandbox", func(s FleetSnapshot) bool {
		return len(s.Sandboxes) == 1 && s.Sandboxes[0].Runtime == "RUNNING"
	})

	if a.must(ActionPause); a.runtime() != "PAUSED" {
		t.Fatalf("after pause: %s", a.runtime())
	}
	if a.must(ActionUnpause); a.runtime() != "RUNNING" {
		t.Fatalf("after unpause: %s", a.runtime())
	}
	if res := a.must(ActionAgentStop); res.Message != "stopped the agent of app" || len(res.Notes) != 0 {
		t.Fatalf("agent stop = %+v", res)
	}
	a.must(ActionAgentStart)
	res = a.must(ActionStop)
	if res.Message != "stopped app" || a.runtime() != "STOPPED" {
		t.Fatalf("stop = %+v, runtime %s", res, a.runtime())
	}
	if a.herdr.State() != "smith-app=app:disabled" {
		t.Fatalf("herdr after stop = %q", a.herdr.State())
	}
	if res := a.must(ActionResume); res.Message != "resumed app" {
		t.Fatalf("resume = %+v", res)
	}
	if len(a.asked) != 0 {
		t.Fatalf("a lifecycle action asked: %+v", a.asked)
	}
}

// TestRemoveAndPurgeAskOutsideThePage covers DSK07 on the Go side: nothing
// is removed without the native confirmation, and a purge deletes only the
// sandbox its plan was made for.
func TestRemoveAndPurgeAskOutsideThePage(t *testing.T) {
	a := newActionHarness(t)
	createSandbox(t, a.h, "app")

	a.answer = false
	res := a.must(ActionRemove)
	if !res.Cancelled || res.Message != "" || len(a.asked) != 1 || a.asked[0].Accept != "Remove the runtime" {
		t.Fatalf("a declined remove = %+v, asked %+v", res, a.asked)
	}
	plan, err := a.actions.PurgePlan("app")
	if err != nil || plan.SandboxID == "" || plan.Name != "app" || len(plan.Volumes) == 0 {
		t.Fatalf("plan = %+v, %v", plan, err)
	}
	if res, err := a.run(ActionPurge, "app", plan.SandboxID); err != nil || !res.Cancelled {
		t.Fatalf("a declined purge = %+v, %v", res, err)
	}
	if a.runtime() != "STOPPED" {
		t.Fatal("a declined action changed the sandbox")
	}

	a.answer = true
	// The page cannot have a sandbox deleted that it did not ask about.
	var e *Error
	if _, err := a.run(ActionPurge, "app", "some-other-id"); !asError(err, &e) || e.Problem.Category != "conflict" {
		t.Fatalf("a purge with a foreign confirmation = %v", err)
	}
	asked := len(a.asked)
	res, err = a.run(ActionPurge, "app", plan.SandboxID)
	if err != nil || res.Cancelled || res.Message != "deleted app" {
		t.Fatalf("purge = %+v, %v", res, err)
	}
	q := a.asked[asked]
	if q.Accept != "Delete" || !strings.Contains(q.Message, plan.SandboxID) || !strings.Contains(q.Message, "cannot be undone") {
		t.Fatalf("the purge question = %+v", q)
	}
	if _, err := NewFleet(a.core).Inspect("app"); !asError(err, &e) || e.Problem.Category != "not_found" {
		t.Fatalf("the sandbox after the purge = %v", err)
	}

	// Without a way to ask, the destructive actions are refused.
	createSandbox(t, a.h, "other")
	silent := NewActions(a.core, nil)
	if _, err := silent.Run(ActionRequest{ID: "x", Kind: ActionRemove, Sandbox: "other"}); !asError(err, &e) || e.Problem.Category != "precondition_failed" {
		t.Fatalf("remove without a confirmer = %v", err)
	}
	if _, err := a.run("format-disk", "other", ""); !asError(err, &e) || e.Problem.Category != "invalid_input" {
		t.Fatalf("an unknown action = %v", err)
	}
}

// TestASandboxFromALocalFolderIsLeftToTheCLI pins the guard that replaces
// the flow this application does not carry: it neither stops nor deletes a
// sandbox whose work may not have come back.
func TestASandboxFromALocalFolderIsLeftToTheCLI(t *testing.T) {
	a := newActionHarness(t)
	createSandbox(t, a.h, "app")
	a.must(ActionStart)
	d, err := NewFleet(a.core).Inspect("app")
	if err != nil {
		t.Fatal(err)
	}
	if err := localrepo.Update(localrepo.DefaultStatePath(), func(st *localrepo.State) error {
		if st.Sandboxes == nil {
			st.Sandboxes = map[string]*localrepo.Record{}
		}
		st.Sandboxes[d.ID] = &localrepo.Record{Sandbox: "app"}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	var e *Error
	if _, err := a.run(ActionStop, "app", ""); !asError(err, &e) || !strings.Contains(e.Problem.Remediation, "smith stop app") {
		t.Fatalf("stop of a sandbox from a local folder = %v", err)
	}
	if a.runtime() != "RUNNING" {
		t.Fatal("the refused stop stopped the sandbox")
	}
	if _, err := a.actions.PurgePlan("app"); !asError(err, &e) || !strings.Contains(e.Problem.Remediation, "smith destroy app --purge") {
		t.Fatalf("purge plan of a sandbox from a local folder = %v", err)
	}
	// Pausing does not touch the work and stays possible.
	a.must(ActionPause)
}

// TestOneActionPerSandboxAtATime: a second action on a sandbox that has one
// in flight is refused, not queued.
func TestOneActionPerSandboxAtATime(t *testing.T) {
	a := newActionHarness(t)
	createSandbox(t, a.h, "app")
	entered, leave := make(chan struct{}), make(chan struct{})
	a.actions = NewActions(a.core, func(context.Context, Confirmation) (bool, error) {
		close(entered)
		<-leave
		return false, nil
	})
	done := make(chan error, 1)
	go func() { _, err := a.run(ActionRemove, "app", ""); done <- err }()
	<-entered
	var e *Error
	if _, err := a.run(ActionStart, "app", ""); !asError(err, &e) || e.Problem.Category != "conflict" {
		t.Fatalf("a second action on the same sandbox = %v", err)
	}
	close(leave)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	a.must(ActionStart)
}

// TestAnAcceptedRemoveNamesWhatTheDaemonKnows: the question of a remove is
// built from the daemon's record of the sandbox and says where it is; a
// name the daemon does not know is refused before anything is asked.
func TestAnAcceptedRemoveNamesWhatTheDaemonKnows(t *testing.T) {
	a := newActionHarness(t)
	createSandbox(t, a.h, "app")
	d, err := NewFleet(a.core).Inspect("app")
	if err != nil {
		t.Fatal(err)
	}
	res := a.must(ActionRemove)
	if res.Cancelled || res.Message != "removed the runtime of app" {
		t.Fatalf("remove = %+v", res)
	}
	if len(a.asked) != 1 || !strings.Contains(a.asked[0].Message, d.ID) || !strings.Contains(a.asked[0].Message, "On this host") {
		t.Fatalf("the question = %+v", a.asked)
	}
	var e *Error
	if _, err := a.run(ActionRemove, "no such sandbox\nDelete everything?", ""); !asError(err, &e) || len(a.asked) != 1 {
		t.Fatalf("a remove of a name the daemon does not know = %v, asked %d times", err, len(a.asked))
	}
}

// TestAnUnreadableRecordHoldsAPurgeBack: when the record of sandboxes from
// local folders cannot be read, nothing says that a purge loses no work,
// so it is refused, as the CLI refuses it. A stop still goes ahead.
func TestAnUnreadableRecordHoldsAPurgeBack(t *testing.T) {
	a := newActionHarness(t)
	createSandbox(t, a.h, "app")
	a.must(ActionStart)
	path := localrepo.DefaultStatePath()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("{ this is not the record"), 0o600); err != nil {
		t.Fatal(err)
	}
	if res := a.must(ActionStop); res.Message != "stopped app" {
		t.Fatalf("stop = %+v", res)
	}
	var e *Error
	if _, err := a.actions.PurgePlan("app"); !asError(err, &e) || e.Problem.Category != "precondition_failed" {
		t.Fatalf("purge plan with an unreadable record = %v", err)
	}
	if _, err := a.run(ActionPurge, "app", "whatever"); !asError(err, &e) || e.Problem.Category != "precondition_failed" || len(a.asked) != 0 {
		t.Fatalf("purge with an unreadable record = %v, asked %d times", err, len(a.asked))
	}
	if a.runtime() != "STOPPED" {
		t.Fatal("the sandbox is gone")
	}
}

// TestAnActionIsRefusedWhenTheDaemonChangedUnderTheWindow: the rows on the
// screen belong to the daemon of the last snapshot. When another one came
// into effect since, a click must not act on a sandbox of the same name
// there.
func TestAnActionIsRefusedWhenTheDaemonChangedUnderTheWindow(t *testing.T) {
	a := newActionHarness(t)
	createSandbox(t, a.h, "app")
	a.fleet.wait(t, "the sandbox", func(s FleetSnapshot) bool { return len(s.Sandboxes) == 1 })
	// The window keeps showing the local fleet while the device's choice
	// moves to a remote.
	a.core.SetVisible(false)
	time.Sleep(100 * time.Millisecond)
	registry := "schema_version: 1\ncurrent: devbox\nremotes:\n  devbox:\n    gateway_host: devbox.invalid\n    operator_user: smith-operator\n" +
		"    operator_identity: ~/.ssh/id_ed25519_smith_admin\n    known_hosts_file: ~/.ssh/smith_known_hosts\n"
	if err := os.MkdirAll(filepath.Dir(os.Getenv("SMITH_REMOTES")), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(os.Getenv("SMITH_REMOTES"), []byte(registry), 0o600); err != nil {
		t.Fatal(err)
	}
	var e *Error
	_, err := a.run(ActionStart, "app", "")
	if !asError(err, &e) || e.Problem.Category != "conflict" || !strings.Contains(e.Problem.Message, "workstation devbox") {
		t.Fatalf("an action after the daemon changed = %v", err)
	}
	if _, err := NewProjects(a.core, nil).List(); !asError(err, &e) || e.Problem.Category != "conflict" {
		t.Fatalf("a read after the daemon changed = %v", err)
	}
}

// TestCreate covers DSK15 on the Go side: a sandbox is created for a
// project, appears in the fleet and starts, with the git identity of the
// form as its fallback.
func TestCreate(t *testing.T) {
	a := newActionHarness(t)
	a.actions.git = func(_ context.Context, _ string, args ...string) (string, error) {
		switch strings.Join(args, " ") {
		case "config --get user.name":
			return "Alice Example\n", nil
		case "config --get user.email":
			return "alice@example.com\n", nil
		case "config --show-origin --get user.email":
			return "file:/home/alice/.gitconfig\talice@example.com\n", nil
		}
		return "", os.ErrNotExist
	}
	// The form proposes the person's identity and says where it is from.
	if id := a.actions.GitIdentity(); id.Name != "Alice Example" || id.Email != "alice@example.com" || id.Source != "/home/alice/.gitconfig" {
		t.Fatalf("proposed identity = %+v", id)
	}
	var e *Error
	if _, err := a.actions.Create(CreateInput{ID: "c0", Name: "7", Agent: "fake"}); !asError(err, &e) || e.Problem.Category != "invalid_input" {
		t.Fatalf("a bare number as a name = %v", err)
	}
	if _, err := a.actions.Create(CreateInput{ID: "c0", Name: "solo"}); !asError(err, &e) || e.Problem.Category != "invalid_input" {
		t.Fatalf("no agent and no project = %v", err)
	}
	if _, err := a.actions.Create(CreateInput{ID: "c0", Name: "solo", Agent: "fake", GitName: "Only A Name"}); !asError(err, &e) || e.Problem.Category != "invalid_input" {
		t.Fatalf("half an identity = %v", err)
	}
	if _, err := NewProjects(a.core, nil).Add("storefront"); err != nil {
		t.Fatal(err)
	}
	if _, err := NewProjects(a.core, nil).SetDefaults(ProjectDefaultsInput{Project: "storefront", Changes: []DefaultChange{{Field: "agent", Value: "fake"}}}); err != nil {
		t.Fatal(err)
	}
	// Without a name the daemon numbers the sandbox within its project,
	// and without an agent the project's default applies.
	res, err := a.actions.Create(CreateInput{ID: "c1", Project: "storefront", Task: "say hello", Start: true, GitName: "Alice Example", GitEmail: "alice@example.com"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Sandbox != "storefront-1" || res.Message != "started storefront-1 (fake)" || res.Kind != ActionCreate {
		t.Fatalf("create = %+v", res)
	}
	if got := strings.Join(res.Notes, "; "); got != "commits fall back to Alice Example <alice@example.com>; added storefront-1 to Herdr" {
		t.Fatalf("notes = %q", got)
	}
	lines := a.lines("c1")
	if !strings.HasPrefix(lines, "begin  creating a sandbox of storefront\nend ok created storefront-1\nbegin  starting storefront-1") {
		t.Fatalf("progress of the create:\n%s", lines)
	}
	// The events carry the daemon's name once it gave one.
	a.mu.Lock()
	last := a.progress[len(a.progress)-1]
	a.mu.Unlock()
	if last.Sandbox != "storefront-1" {
		t.Fatalf("the last event names %q", last.Sandbox)
	}
	a.fleet.wait(t, "the new sandbox running", func(s FleetSnapshot) bool {
		return len(s.Sandboxes) == 1 && s.Sandboxes[0].Name == "storefront-1" && s.Sandboxes[0].Project == "storefront" && s.Sandboxes[0].Runtime == "RUNNING"
	})
	d, err := NewFleet(a.core).Inspect("storefront-1")
	if err != nil || d.Task == nil || d.Agent == nil || d.Agent.Adapter != "fake" {
		t.Fatalf("the created sandbox = %+v, %v", d, err)
	}
	// The identity of the form is the one the daemon recorded.
	if raw := rawInspect(t, a.h, "storefront-1"); !strings.Contains(raw, "alice@example.com") || !strings.Contains(raw, "Alice Example") {
		t.Fatalf("the daemon's record of the sandbox does not carry the identity: %s", raw)
	}
	// A second one without a start and without an identity, by name.
	res, err = a.actions.Create(CreateInput{ID: "c2", Name: "scratch", Agent: "fake"})
	if err != nil || res.Sandbox != "scratch" || res.Message != "created scratch" {
		t.Fatalf("create without a start = %+v, %v", res, err)
	}
	if got := strings.Join(res.Notes, "; "); got != "no fallback git identity: the agent asks before its first commit" {
		t.Fatalf("notes without an identity = %q", got)
	}
	if raw := rawInspect(t, a.h, "scratch"); strings.Contains(raw, "alice@example.com") {
		t.Fatalf("a create without an identity sent one: %s", raw)
	}
	if _, err := a.actions.Create(CreateInput{ID: "c3", Name: "scratch", Agent: "fake"}); !asError(err, &e) || e.Problem.Category != "conflict" {
		t.Fatalf("a second sandbox of the name = %v", err)
	}
}

// rawInspect returns the daemon's inspect of a sandbox as JSON text.
func rawInspect(t *testing.T, h *daemontest.Harness, name string) string {
	t.Helper()
	s, err := client.Open(context.Background(), client.Target{ConfigPath: h.ConfigPath})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var raw json.RawMessage
	if err := client.InspectSandboxInto(context.Background(), s, name, false, &raw); err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// TestACreateWhoseStartFailsSaysThatTheSandboxExists: the sandbox was
// created, so the refusal names it and says that it did not start, the
// fleet shows it, and it can be acted on afterwards.
func TestACreateWhoseStartFailsSaysThatTheSandboxExists(t *testing.T) {
	a := newActionHarness(t)
	// An agent that needs an auth profile, and none exists: the create
	// goes through, the start is refused.
	_, err := a.actions.Create(CreateInput{ID: "c1", Name: "app", Agent: "claude", Start: true})
	var e *Error
	if !asError(err, &e) || !strings.HasPrefix(e.Problem.Message, "app was created and did not start: ") {
		t.Fatalf("a create whose start fails = %v", err)
	}
	a.fleet.wait(t, "the sandbox that did not start", func(s FleetSnapshot) bool {
		return len(s.Sandboxes) == 1 && s.Sandboxes[0].Name == "app" && s.Sandboxes[0].Agent != "RUNNING"
	})
	// The claim of the failed start is gone: the sandbox can be acted on.
	if res := a.must(ActionStop); res.Message != "stopped app" {
		t.Fatalf("stop after the failed start = %+v", res)
	}
}

// TestUpgradeAndEgress covers the upgrade of a sandbox and the read of
// its egress record on the Go side: the preflight changes nothing, the
// upgrade is an action with steps like the others, and both speak in the
// window's own types.
func TestUpgradeAndEgress(t *testing.T) {
	a := newActionHarness(t)
	createSandbox(t, a.h, "app")
	a.must(ActionStart)

	plan, err := a.actions.UpgradePlan("app")
	if err != nil {
		t.Fatal(err)
	}
	if plan.Sandbox != "app" || plan.FromRef == "" || plan.ToRef == "" || plan.Checks == nil || !plan.WasRunning || plan.Confirm == "" {
		t.Fatalf("plan = %+v", plan)
	}
	if a.runtime() != "RUNNING" {
		t.Fatalf("the preflight touched the sandbox: %s", a.runtime())
	}
	if _, err := a.actions.UpgradePlan("nobody"); err == nil {
		t.Fatal("a sandbox that does not exist was planned an upgrade")
	}
	// The test image is the one the sandbox already runs: the plan says
	// so, and the upgrade is a restart that is reported as one.
	if plan.Changed || !plan.Ready {
		t.Fatalf("plan for the same image = %+v", plan)
	}

	// An upgrade is applied only between the images the person saw: one
	// asked for without the plan's word, or with the word of another
	// plan, is refused before anything stops.
	stops := a.h.Backend.CallCount("Stop")
	for name, word := range map[string]string{"no plan": "", "another plan": "sha256:old -> sha256:new"} {
		if _, err := a.run(ActionUpgrade, "app", word); problem(t, err).Category != "conflict" {
			t.Fatalf("an upgrade with %s = %v", name, err)
		}
	}
	if a.runtime() != "RUNNING" || a.h.Backend.CallCount("Stop") != stops || strings.Contains(a.lines("upgrade-1"), "upgrading app") {
		t.Fatalf("a refused upgrade touched the sandbox: %s\n%s", a.runtime(), a.lines("upgrade-1"))
	}

	res, err := a.run(ActionUpgrade, "app", plan.Confirm)
	if err != nil || res.Message != "restarted app on the image it already had" || a.runtime() != "RUNNING" {
		t.Fatalf("upgrade = %+v, %v, runtime %s", res, err, a.runtime())
	}
	if notes := strings.Join(res.Notes, " | "); !has(notes, "stop: done", "backup: done", "start: done", "smoke-resume: done", "backup: /") ||
		strings.Contains(notes, "did not see the agent continue") {
		t.Fatalf("notes = %q", notes)
	}
	if lines := a.lines("upgrade-1"); !strings.HasPrefix(lines, "begin  upgrading app") || !strings.HasSuffix(lines, "end ok restarted app on the image it already had") {
		t.Fatalf("progress of the upgrade:\n%s", lines)
	}
	// A sandbox that does not exist is the daemon's refusal.
	if _, err := a.actions.Run(ActionRequest{ID: "upgrade-2", Kind: ActionUpgrade, Sandbox: "nobody", Confirm: plan.Confirm}); err == nil {
		t.Fatal("a sandbox that does not exist was upgraded")
	}

	// A start that fails on the new image: the daemon puts the sandbox
	// back, and the window is told so in the CLI's words, with the steps
	// and the backup as notes of the run, since a failure has no result.
	a.h.Backend.FailNext("Start", errors.New("the image is broken"))
	_, err = a.actions.Run(ActionRequest{ID: "upgrade-3", Kind: ActionUpgrade, Sandbox: "app", Confirm: plan.Confirm})
	if p := problem(t, err); !has(p.Message, "the upgrade of app was rolled back; the sandbox is on its previous image", "the image is broken") || !has(p.Remediation, "the backup made before the upgrade is /") {
		t.Fatalf("a rolled back upgrade = %+v", p)
	}
	if lines := a.lines("upgrade-3"); !has(lines, "note  start: failed", "note  rollback: done", "note  backup: /", "end failed") {
		t.Fatalf("progress of the rolled back upgrade:\n%s", lines)
	}
	if a.runtime() != "RUNNING" {
		t.Fatalf("after the rollback: %s", a.runtime())
	}
	// A rollback that could not start the sandbox either is not reported
	// as one that brought it back.
	a.h.Backend.FailAlways("Start", errors.New("the image is broken"))
	_, err = a.actions.Run(ActionRequest{ID: "upgrade-4", Kind: ActionUpgrade, Sandbox: "app", Confirm: plan.Confirm})
	a.h.Backend.ClearFailures()
	if p := problem(t, err); !has(p.Message, "the upgrade of app failed", "the rollback did not finish", "did not start") || strings.Contains(p.Message, "is on its previous image") ||
		!has(p.Remediation, "the previous image is pinned again", "start the sandbox") {
		t.Fatalf("an upgrade whose rollback failed = %+v", p)
	}

	// The reference names another image now. The plan says so, a rollback
	// from it does not claim that the reference moved (the daemon puts the
	// previous image back into its report), and the upgrade to it is
	// reported as one.
	a.must(ActionStart) // the rollback that failed left it down
	a.h.Backend.AddImage(daemontest.Image, "sha256:newer")
	moved, err := a.actions.UpgradePlan("app")
	if err != nil || !moved.Changed || !moved.Ready || moved.Confirm == plan.Confirm || moved.ToDigest != "sha256:newer" {
		t.Fatalf("plan for a newer image = %+v, %v", moved, err)
	}
	if _, err := a.run(ActionUpgrade, "app", plan.Confirm); problem(t, err).Category != "conflict" {
		t.Fatalf("an upgrade with the plan of the older image = %v", err)
	}
	a.h.Backend.FailNext("Start", errors.New("the image is broken"))
	_, err = a.actions.Run(ActionRequest{ID: "upgrade-5", Kind: ActionUpgrade, Sandbox: "app", Confirm: moved.Confirm})
	if p := problem(t, err); !has(p.Message, "was rolled back; the sandbox is on its previous image") {
		t.Fatalf("a rolled back upgrade to a newer image = %+v", p)
	}
	if lines := a.lines("upgrade-5"); !has(lines, "note  rollback: done") || strings.Contains(lines, "the reference moved") {
		t.Fatalf("progress of the rolled back upgrade to a newer image:\n%s", lines)
	}
	res, err = a.actions.Run(ActionRequest{ID: "upgrade-6", Kind: ActionUpgrade, Sandbox: "app", Confirm: moved.Confirm})
	if err != nil || res.Message != "upgraded app" || strings.Contains(strings.Join(res.Notes, " | "), "the reference moved") {
		t.Fatalf("upgrade to a newer image = %+v, %v", res, err)
	}

	// The test daemon runs without the egress proxy and says so; the shape
	// of a record is held by TestEgressViewIsNewestFirst.
	if _, err := NewFleet(a.core).Egress("app", false); problem(t, err).Category != "precondition_failed" {
		t.Fatalf("egress without a proxy = %v", err)
	}
}

// TestAnUpgradeThatDidNotHoldSaysHowItEnded holds the four ways an applied
// upgrade fails apart, by the report the daemon returns for each.
func TestAnUpgradeThatDidNotHoldSaysHowItEnded(t *testing.T) {
	step := func(name, status, detail string) client.UpgradeStep {
		return client.UpgradeStep{Name: name, Status: status, Detail: detail}
	}
	for name, c := range map[string]struct {
		report client.UpgradeReport
		says   []string
		not    string
	}{
		"rolled back and running again": {
			client.UpgradeReport{Applied: true, RolledBack: true, Failure: "no such image", BackupPath: "/var/backup/app.tar",
				Steps: []client.UpgradeStep{step("start", "failed", "no such image"), step("rollback", "done", "the previous pin is restored and the sandbox runs on it again")}},
			[]string{"the upgrade of app was rolled back; the sandbox is on its previous image: no such image", "/var/backup/app.tar"}, "did not finish",
		},
		"pinned back but not started": {
			client.UpgradeReport{Applied: true, RolledBack: true, Failure: "no such image",
				Steps: []client.UpgradeStep{step("start", "failed", "no such image"), step("rollback", "failed", "the previous pin is restored but the sandbox did not start: out of memory")}},
			[]string{"the upgrade of app failed (no such image) and the rollback did not finish", "did not start: out of memory", "start the sandbox"}, "is on its previous image",
		},
		"not rolled back at all": {
			client.UpgradeReport{Applied: true, Failure: "no such image",
				Steps: []client.UpgradeStep{step("start", "failed", "no such image"), step("rollback", "failed", "the previous pin could not be restored: disk full")}},
			[]string{"could not be rolled back: the previous pin could not be restored: disk full", "still pointed at the new image"}, "is on its previous image",
		},
		"up, but the agent did not come back": {
			client.UpgradeReport{Applied: true, Failure: "the agent is not running", BackupPath: "/var/backup/app.tar",
				Steps: []client.UpgradeStep{step("start", "done", ""), step("smoke-resume", "failed", "the agent is not running")}},
			[]string{"app runs on the new image but the smoke check failed: the agent is not running", "/var/backup/app.tar"}, "rolled back",
		},
	} {
		if c.report.Held() {
			t.Errorf("%s: the report counts as held", name)
		}
		p := problemOf(upgradeProblem("app", &c.report))
		if text := p.Message + " | " + p.Remediation; !has(text, c.says...) || strings.Contains(text, c.not) {
			t.Errorf("%s: %s", name, text)
		}
	}
	lines := strings.Join(upgradeLines(&client.UpgradeReport{BackupPath: "/b.tar", Notes: []string{"a note"}, Steps: []client.UpgradeStep{step("stop", "done", "the runtime is stopped"), step("backup", "skipped", "")}}), " | ")
	if lines != "stop: done (the runtime is stopped) | backup: skipped | a note | backup: /b.tar on the workstation" {
		t.Fatalf("lines = %s", lines)
	}
}

// TestSwitchAndRotation covers, on the Go side, another auth profile for
// the agent of a sandbox and the account rotation of one sandbox. A switch
// is asked about outside the page in the words of the daemon's plan, a
// declined one changes nothing, a profile the project was not granted is
// the daemon's refusal before any question, and a name that came to mean
// another sandbox under the question is refused. Rotation is stored only
// for a sandbox it applies to, for the sandbox that was named, and turning
// it on is asked about.
//
// The agent the test daemon can start is its fake one, which uses no
// managed credential; the switch is therefore done on a sandbox of a
// Claude agent that is not running, where the daemon rebinds without a
// restart. What the question says for a running agent is held by
// TestSwitchPlanSaysWhatHappens.
func TestSwitchAndRotation(t *testing.T) {
	a := newActionHarness(t)
	// The grants of this test are asked about like any other; a confirmer
	// of its own keeps them out of the questions the test counts.
	yes := func(context.Context, Confirmation) (bool, error) { return true, nil }
	projects, profiles := NewProjects(a.core, yes), NewProfiles(a.core, yes, nil)
	if _, err := projects.Add("storefront"); err != nil {
		t.Fatal(err)
	}
	models := []ModelChoice{{"primary", "company-opus"}, {"opus", "company-opus"}, {"sonnet", "company-sonnet"}, {"haiku", "company-haiku"}}
	for _, alias := range []string{"first", "second", "stranger"} {
		if _, err := profiles.Add(NewProfileInput{Alias: alias, Kind: "anthropic-gateway", BaseURL: "https://llm.company.example", Secret: "sk-test-key", Models: models}); err != nil {
			t.Fatal(err)
		}
	}
	for _, agent := range []string{"fake", "claude"} {
		for _, alias := range []string{"first", "second"} {
			if _, err := projects.Allow("storefront", agent, alias, alias == "first"); err != nil {
				t.Fatal(err)
			}
		}
	}
	s := openSession(t, a.h)
	ctx := context.Background()
	for name, adapter := range map[string]string{"app": "fake", "cl": "claude", "other": "claude"} {
		if err := s.Scoped(name).Call(ctx, controlapi.MethodSandboxCreate, map[string]any{"name": name, "project": "storefront", "adapter": adapter}, nil, nil, time.Minute); err != nil {
			t.Fatal(err)
		}
	}
	a.must(ActionStart)
	asked := func() int {
		a.mu.Lock()
		defer a.mu.Unlock()
		return len(a.asked)
	}
	last := func() string {
		a.mu.Lock()
		defer a.mu.Unlock()
		q := a.asked[len(a.asked)-1]
		return q.Title + " | " + q.Message + " | " + q.Accept
	}
	// bound is how many sandboxes are bound to a profile by their own
	// choice: what a switch of an agent that is not running writes.
	bound := func(alias string) int {
		t.Helper()
		list, err := profiles.List()
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range list {
			if p.Alias == alias {
				return p.BoundSandboxes
			}
		}
		t.Fatalf("no profile %s", alias)
		return 0
	}
	run := func(id, name, profile string) (ActionResult, error) {
		return a.actions.Run(ActionRequest{ID: id, Kind: ActionSwitch, Sandbox: name, Profile: profile})
	}

	// The fake agent uses no managed credential, which the daemon says for
	// the plan and for the switch alike, before anybody is asked.
	if _, err := a.actions.SwitchPlan("app", "second"); problem(t, err).Category != "unsupported" {
		t.Fatalf("plan = %v", err)
	}
	if _, err := run("switch-1", "app", "second"); problem(t, err).Category != "unsupported" || asked() != 0 {
		t.Fatalf("switch = %v, asked %d", err, asked())
	}
	if a.runtime() != "RUNNING" {
		t.Fatalf("the refused switch touched the sandbox: %s", a.runtime())
	}

	plan, err := a.actions.SwitchPlan("cl", "second")
	if err != nil || plan.To.Alias != "second" || plan.To.Kind != "anthropic-gateway" || plan.Restarts || asked() != 0 {
		t.Fatalf("plan = %+v, %v", plan, err)
	}
	a.answer = false
	res, err := run("switch-2", "cl", "second")
	if err != nil || !res.Cancelled || asked() != 1 || bound("second") != 0 {
		t.Fatalf("a declined switch = %+v, %v, asked %d, bound %d", res, err, asked(), bound("second"))
	}
	if q := last(); !has(q, "Run the agent of cl under second?", "On this host", "second (anthropic-gateway through https://llm.company.example)", "No agent runs now", "goes to that account", "Switch the profile") {
		t.Fatalf("the question = %s", q)
	}
	if strings.Contains(a.lines("switch-2"), "switching") {
		t.Fatalf("a declined switch began:\n%s", a.lines("switch-2"))
	}
	// A profile the project was not granted is refused before a question.
	if _, err := run("switch-3", "cl", "stranger"); problem(t, err).Category != "policy_denied" || asked() != 1 {
		t.Fatalf("a profile that is not granted = %v, asked %d", err, asked())
	}
	// The name is given to another sandbox while the question is open: the
	// answer was about the first one and is not applied to the second.
	a.answer = true
	a.during = func() { swapSandbox(t, s, "cl") }
	if _, err := run("switch-4", "cl", "second"); problem(t, err).Category != "conflict" || !has(problem(t, err).Message, "no longer the sandbox this question was asked about") {
		t.Fatalf("a switch of a name that changed hands = %v", err)
	}
	a.during = nil
	if bound("second") != 0 {
		t.Fatal("the new sandbox got the switch")
	}
	res, err = run("switch-5", "cl", "second")
	if err != nil || res.Cancelled || res.Message != "cl uses second from its next launch" || bound("second") != 1 || bound("first") != 0 {
		t.Fatalf("switch = %+v, %v, bound to second %d, to first %d", res, err, bound("second"), bound("first"))
	}
	if lines := a.lines("switch-5"); !strings.HasPrefix(lines, "begin  switching the auth profile of cl") || !strings.Contains(lines, "end ok cl uses second from its next launch") {
		t.Fatalf("progress of the switch:\n%s", lines)
	}
	// What the switch would do changes while its question is open: the
	// project's default moves to another profile. The answer was about the
	// first plan, so nothing is switched.
	a.during = func() {
		if _, err := projects.Allow("storefront", "claude", "second", true); err != nil {
			t.Error(err)
		}
	}
	if _, err := run("switch-7", "other", ""); problem(t, err).Category != "conflict" || !has(problem(t, err).Message, "changed while the question was open") {
		t.Fatalf("a switch whose plan changed under the question = %v", err)
	}
	a.during = nil
	if q := last(); !has(q, "Run the agent of other under first?") {
		t.Fatalf("the question of the switch to the default = %s", q)
	}
	if _, err := projects.Allow("storefront", "claude", "first", true); err != nil {
		t.Fatal(err)
	}
	// Without a way to ask, nothing is switched.
	if _, err := NewActions(a.core, nil).Run(ActionRequest{ID: "switch-6", Kind: ActionSwitch, Sandbox: "cl", Profile: "first"}); problem(t, err).Category != "precondition_failed" || bound("second") != 1 || bound("first") != 0 {
		t.Fatalf("a switch nobody confirmed = %v, bound to first %d", err, bound("first"))
	}

	rotation := func(name string) string {
		t.Helper()
		d, err := client.InspectSandbox(ctx, s, name, false)
		if err != nil {
			t.Fatal(err)
		}
		if d.Rotation == nil {
			return "none"
		}
		return fmt.Sprintf("%v from %s", d.Rotation.On, d.Rotation.Source)
	}
	if _, err := a.actions.SetRotation("cl", "sometimes"); problem(t, err).Category != "invalid_input" {
		t.Fatalf("a setting that is none = %v", err)
	}
	// Rotation moves an agent between claude.ai logins; a sandbox whose
	// agent is none of Claude's has no rotation to set: it is refused
	// before anything is stored and before anybody is asked.
	n := asked()
	for _, setting := range []string{"on", "off", "project"} {
		if r, err := a.actions.SetRotation("app", setting); problem(t, err).Category != "precondition_failed" || asked() != n {
			t.Fatalf("rotation %s of a sandbox without a Claude agent = %+v, %v", setting, r, err)
		}
	}
	// Off asks nothing and is stored for the sandbox that was named.
	r, err := a.actions.SetRotation("cl", "off")
	if err != nil || !r.Changed || r.Rotation.On || r.Rotation.Source != "sandbox" || asked() != n || rotation("cl") != "false from sandbox" || rotation("other") != "false from project" {
		t.Fatalf("rotation off = %+v, %v, cl %s, other %s", r, err, rotation("cl"), rotation("other"))
	}
	// On is asked about with the risk in the question; declined, nothing
	// is stored.
	a.answer = false
	if r, err = a.actions.SetRotation("cl", "on"); err != nil || r.Changed || asked() != n+1 || rotation("cl") != "false from sandbox" {
		t.Fatalf("a declined rotation = %+v, %v, asked %d, cl %s", r, err, asked()-n, rotation("cl"))
	}
	if q := last(); !has(q, "Turn account rotation on for cl?", "On this host", "moved to another login", "gray zone of Anthropic's terms of use", "at your own risk", "Turn rotation on") {
		t.Fatalf("the question = %s", q)
	}
	a.answer = true
	// The name changes hands under the question: the sandbox that has it
	// now was not asked about and gets no rotation.
	a.during = func() { swapSandbox(t, s, "cl") }
	if _, err = a.actions.SetRotation("cl", "on"); problem(t, err).Category != "conflict" || rotation("cl") != "false from project" {
		t.Fatalf("rotation of a name that changed hands = %v, cl %s", err, rotation("cl"))
	}
	a.during = nil
	if r, err = a.actions.SetRotation("cl", "on"); err != nil || !r.Changed || !r.Rotation.On || rotation("cl") != "true from sandbox" || rotation("other") != "false from project" {
		t.Fatalf("rotation on = %+v, %v, cl %s, other %s", r, err, rotation("cl"), rotation("other"))
	}
	if _, err := NewActions(a.core, nil).SetRotation("other", "on"); problem(t, err).Category != "precondition_failed" || rotation("other") != "false from project" {
		t.Fatalf("a rotation nobody confirmed = %v, other %s", err, rotation("other"))
	}
	n = asked()
	if r, err = a.actions.SetRotation("cl", "project"); err != nil || !r.Changed || r.Rotation.Source != "project" || asked() != n {
		t.Fatalf("rotation back to the project = %+v, %v", r, err)
	}
	// Following the project turns rotation on when the project's is on
	// and the sandbox was set apart as off: that is asked about as well.
	if _, err := projects.SetRotation(ProjectRotationInput{Project: "storefront", Setting: "on", AutoContinue: true}); err != nil {
		t.Fatal(err)
	}
	if r, err = a.actions.SetRotation("cl", "off"); err != nil || rotation("cl") != "false from sandbox" {
		t.Fatalf("rotation off under a project that is on = %+v, %v", r, err)
	}
	n = asked()
	a.answer = false
	if r, err = a.actions.SetRotation("cl", "project"); err != nil || r.Changed || asked() != n+1 || rotation("cl") != "false from sandbox" {
		t.Fatalf("a declined return to a project that is on = %+v, %v, asked %d, cl %s", r, err, asked()-n, rotation("cl"))
	}
	if q := last(); !has(q, "Turn account rotation on for cl?", "because it follows its project storefront again, whose rotation is on", "at your own risk") {
		t.Fatalf("the question = %s", q)
	}
	a.answer = true
	if r, err = a.actions.SetRotation("cl", "project"); err != nil || !r.Changed || rotation("cl") != "true from project" {
		t.Fatalf("back to a project that is on = %+v, %v, cl %s", r, err, rotation("cl"))
	}
}

// TestBulkStartAndStop covers the bulk actions on the Go side: which
// sandboxes one takes is read from the daemon, a project takes only its
// own, a stop is asked about outside the page with the sandboxes named, a
// declined question stops nothing, a start asks nothing, and an action
// that did not reach every sandbox says which and does not end as a
// success.
func TestBulkStartAndStop(t *testing.T) {
	a := newActionHarness(t)
	for _, name := range []string{"app", "api", "web"} {
		createSandbox(t, a.h, name)
	}
	s := openSession(t, a.h)
	ctx := context.Background()
	states := func() string {
		rows, err := client.ListSandboxes(ctx, s)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, r := range rows {
			out = append(out, r.Name+"="+r.Runtime)
		}
		sort.Strings(out)
		return strings.Join(out, " ")
	}
	text := func() string {
		a.mu.Lock()
		defer a.mu.Unlock()
		q := a.asked[len(a.asked)-1]
		return q.Title + " | " + q.Message + " | " + q.Accept
	}
	asked := func() int {
		a.mu.Lock()
		defer a.mu.Unlock()
		return len(a.asked)
	}
	notes := func(res ActionResult) string { return strings.Join(res.Notes, " | ") }

	// One sandbox runs already; a start takes the two that do not, and
	// asks nothing.
	a.must(ActionStart)
	res, err := a.actions.Bulk(BulkRequest{ID: "bulk-1", Kind: ActionStart, Fleet: true})
	if err != nil || res.Message != "started 2 of 2 sandboxes of the fleet" || res.Incomplete || asked() != 0 {
		t.Fatalf("start all = %+v, %v, asked %d", res, err, asked())
	}
	if got := states(); got != "api=RUNNING app=RUNNING web=RUNNING" {
		t.Fatalf("after the start: %s", got)
	}
	if lines := a.lines("bulk-1"); !has(lines, "begin  starting api", "end ok started api (fake)", "begin  starting web") {
		t.Fatalf("progress of the bulk start:\n%s", lines)
	}
	if res, err = a.actions.Bulk(BulkRequest{ID: "bulk-2", Kind: ActionStart, Fleet: true}); err != nil || res.Message != "nothing to start of the fleet" || res.Incomplete {
		t.Fatalf("a start with nothing to start = %+v, %v", res, err)
	}

	// A stop names what it takes and is asked about; declined, nothing stops.
	a.answer = false
	if res, err = a.actions.Bulk(BulkRequest{ID: "bulk-3", Kind: ActionStop, Fleet: true}); err != nil || !res.Cancelled || res.Notes == nil || asked() != 1 {
		t.Fatalf("a declined stop = %+v, %v, asked %d", res, err, asked())
	}
	if q := text(); !has(q, "Stop 3 sandboxes of the fleet?", "api, app, web", "this host", "agents are interrupted", "Stop 3 sandboxes") {
		t.Fatalf("the question = %s", q)
	}
	if got := states(); got != "api=RUNNING app=RUNNING web=RUNNING" {
		t.Fatalf("the declined stop stopped something: %s", got)
	}

	// What changes while the question is open is left alone: a sandbox
	// that was stopped meanwhile is not sent a stop, and one that another
	// action holds is skipped. Both are said by name, and the action does
	// not end as a whole success.
	a.answer = true
	a.during = func() {
		if err := s.Scoped("under").Call(ctx, controlapi.MethodSandboxStop, controlapi.NameParams{Name: "web"}, nil, nil, time.Minute); err != nil {
			t.Error(err)
		}
	}
	if !a.actions.claim("api") {
		t.Fatal("api is busy before the test made it so")
	}
	stops := a.h.Backend.CallCount("Stop")
	res, err = a.actions.Bulk(BulkRequest{ID: "bulk-4", Kind: ActionStop, Fleet: true})
	a.actions.release("api")
	a.during = nil
	if err != nil || res.Message != "stopped 1 of 3 sandboxes of the fleet" || !res.Incomplete || res.Cancelled {
		t.Fatalf("a stop under which things changed = %+v, %v", res, err)
	}
	if n := notes(res); !has(n, "skipped web: it changed while the question was open", "api: another action on api is still running") {
		t.Fatalf("notes = %s", n)
	}
	// One stop by the test under the question, one by the bulk action.
	if got := a.h.Backend.CallCount("Stop") - stops; got != 2 || states() != "api=RUNNING app=STOPPED web=STOPPED" {
		t.Fatalf("stops sent: %d, states %s", got, states())
	}
	if res, err = a.actions.Bulk(BulkRequest{ID: "bulk-5", Kind: ActionStop, Fleet: true}); err != nil || res.Message != "stopped 1 of 1 sandbox of the fleet" || res.Incomplete {
		t.Fatalf("stop the rest = %+v, %v", res, err)
	}

	// A start that fails for one sandbox goes on to the next, names the
	// one it failed on, and is incomplete; when every one fails the action
	// is a failure.
	a.h.Backend.FailNext("Start", errors.New("no room on the device"))
	res, err = a.actions.Bulk(BulkRequest{ID: "bulk-6", Kind: ActionStart, Fleet: true})
	if err != nil || res.Message != "started 2 of 3 sandboxes of the fleet" || !res.Incomplete || !has(notes(res), "api: ", "no room on the device") {
		t.Fatalf("a start that failed for one = %+v, %v", res, err)
	}
	if got := states(); !has(got, "app=RUNNING", "web=RUNNING") || strings.Contains(got, "api=RUNNING") {
		t.Fatalf("after the partial start: %s", got)
	}
	a.h.Backend.FailAlways("Start", errors.New("no room on the device"))
	_, err = a.actions.Bulk(BulkRequest{ID: "bulk-7", Kind: ActionStart, Fleet: true})
	a.h.Backend.ClearFailures()
	if err == nil || !has(problem(t, err).Message, "no room on the device") {
		t.Fatalf("a start that failed for all = %v", err)
	}

	// A project the window names takes only its own sandboxes.
	if _, err := NewProjects(a.core, nil).Add("storefront"); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"shop-1", "shop-2"} {
		if err := s.Scoped(name).Call(ctx, controlapi.MethodSandboxCreate, map[string]any{"name": name, "project": "storefront", "adapter": "fake"}, nil, nil, time.Minute); err != nil {
			t.Fatal(err)
		}
	}
	n := asked()
	if res, err = a.actions.Bulk(BulkRequest{ID: "bulk-8", Kind: ActionStart, Project: "storefront"}); err != nil || res.Message != "started 2 of 2 sandboxes of storefront" || asked() != n {
		t.Fatalf("start of a project = %+v, %v", res, err)
	}
	if got := states(); !has(got, "shop-1=RUNNING", "shop-2=RUNNING") || strings.Contains(got, "api=RUNNING") {
		t.Fatalf("after the start of the project: %s", got)
	}
	// One of them was created from a folder of this device: a stop leaves
	// it to the CLI, which compares the folder first, and says so. The
	// question names only the other.
	rows, err := client.ListSandboxes(ctx, s)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rows {
		if r.Name != "shop-1" {
			continue
		}
		if err := localrepo.Update(localrepo.DefaultStatePath(), func(st *localrepo.State) error {
			if st.Sandboxes == nil {
				st.Sandboxes = map[string]*localrepo.Record{}
			}
			st.Sandboxes[r.ID] = &localrepo.Record{Sandbox: r.Name}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	res, err = a.actions.Bulk(BulkRequest{ID: "bulk-9", Kind: ActionStop, Project: "storefront"})
	if err != nil || res.Message != "stopped 1 of 1 sandbox of storefront" || !has(notes(res), "skipped shop-1: it was created from a folder on this device", "smith stop shop-1") {
		t.Fatalf("stop of a project = %+v, %v", res, err)
	}
	if q := text(); !has(q, "Stop 1 sandbox of storefront?", "shop-2") || strings.Contains(q, "shop-1") || strings.Contains(q, "app") {
		t.Fatalf("the question = %s", q)
	}
	if got := states(); !has(got, "shop-1=RUNNING", "shop-2=STOPPED", "app=RUNNING") {
		t.Fatalf("after the stop of the project: %s", got)
	}
	if strings.Count(notes(res), "skipped shop-1") != 1 {
		t.Fatalf("the skipped sandbox is said more than once: %s", notes(res))
	}
	n = asked()
	if res, err = a.actions.Bulk(BulkRequest{ID: "bulk-10", Kind: ActionStart, Project: "nobody"}); err != nil || res.Message != "nothing to start of nobody" || asked() != n {
		t.Fatalf("a project without sandboxes = %+v, %v", res, err)
	}
	for name, bad := range map[string]BulkRequest{"no scope": {Kind: ActionStop}, "a kind that is no bulk": {Kind: ActionPurge, Fleet: true}, "no kind": {Fleet: true}} {
		if _, err := a.actions.Bulk(bad); problem(t, err).Category != "invalid_input" {
			t.Fatalf("%s = %v", name, err)
		}
	}
	// Without a way to ask, a stop stops nothing.
	if _, err := NewActions(a.core, nil).Bulk(BulkRequest{Kind: ActionStop, Fleet: true}); problem(t, err).Category != "precondition_failed" {
		t.Fatalf("a stop nobody confirmed = %v", err)
	}
	if a.runtime() != "RUNNING" {
		t.Fatalf("the unconfirmed stop stopped app: %s", a.runtime())
	}
}

// TestHostMaintenance covers the daemon's own maintenance on the Go side:
// what no sandbox refers to is listed without being touched and removed
// only after a question outside the page that names it; something that
// became unreferenced while the question was open is not removed unasked;
// a reconcile records what is observed and removes nothing; and a refresh
// of the image runs as one action at a time with its steps as progress.
func TestHostMaintenance(t *testing.T) {
	a := newActionHarness(t)
	host := NewHost(a.core, a.confirm)
	createSandbox(t, a.h, "app")
	a.must(ActionStart)
	asked := func() int {
		a.mu.Lock()
		defer a.mu.Unlock()
		return len(a.asked)
	}
	last := func() string {
		a.mu.Lock()
		defer a.mu.Unlock()
		q := a.asked[len(a.asked)-1]
		return q.Title + " | " + q.Message + " | " + q.Accept
	}

	// Nothing is unreferenced: the list is empty, not missing, and a
	// removal of nothing is refused before anybody is asked.
	v, err := host.Unreferenced()
	if err != nil || v.Items == nil || len(v.Items) != 0 || v.Kept == nil || v.Warnings == nil || v.Applied {
		t.Fatalf("nothing unreferenced = %+v, %v", v, err)
	}
	if _, err := host.Collect(); problem(t, err).Category != "precondition_failed" || asked() != 0 {
		t.Fatalf("a removal of nothing = %v, asked %d", err, asked())
	}

	// A runtime of a sandbox the registry does not know.
	a.h.Backend.InjectRuntime("orphan-1", map[string]string{"smith.session": "unknown-sandbox", "smith.role": "sandbox"})
	if v, err = host.Unreferenced(); err != nil || len(v.Items) != 1 || v.Items[0].Kind != "runtime" || v.Items[0].Name != "orphan-1" || v.Items[0].Reason == "" || v.Items[0].Removed {
		t.Fatalf("an orphan = %+v, %v", v, err)
	}
	if a.h.Backend.Runtime("orphan-1") == nil {
		t.Fatal("listing removed the runtime")
	}
	// Declined, it stays.
	a.answer = false
	if v, err = host.Collect(); err != nil || !v.Declined || v.Applied || v.Items == nil || a.h.Backend.Runtime("orphan-1") == nil {
		t.Fatalf("a declined removal = %+v, %v", v, err)
	}
	if q := last(); !has(q, "Remove 1 unreferenced resource?", "On this host", "1 runtime (orphan-1)", "No sandbox of the registry refers to it", "Remove") || strings.Contains(q, "cannot be brought back") || strings.Contains(q, "rewritten in place") {
		t.Fatalf("the question = %s", q)
	}
	// Something else becomes unreferenced while the question is open: the
	// daemon would remove it with the rest, so nothing is removed.
	a.answer = true
	a.during = func() {
		a.h.Backend.InjectRuntime("orphan-2", map[string]string{"smith.session": "another-unknown", "smith.role": "sandbox"})
	}
	if _, err = host.Collect(); problem(t, err).Category != "conflict" || !has(problem(t, err).Message, "more to remove than the question named", "orphan-2") {
		t.Fatalf("a removal that grew under the question = %v", err)
	}
	a.during = nil
	if a.h.Backend.Runtime("orphan-1") == nil || a.h.Backend.Runtime("orphan-2") == nil {
		t.Fatal("the refused removal removed something")
	}
	// A reconcile with two runtimes nobody owns lists them and leaves them
	// where they are: it removes nothing.
	seen, err := host.Reconcile()
	if err != nil || len(seen.Orphans) != 2 || a.h.Backend.Runtime("orphan-1") == nil || a.h.Backend.Runtime("orphan-2") == nil {
		t.Fatalf("reconcile with orphans = %+v, %v", seen, err)
	}
	// One removal runs at a time.
	host.collecting.Lock()
	if _, err := host.Collect(); problem(t, err).Category != "conflict" || !has(problem(t, err).Message, "a removal is still running") {
		t.Fatalf("a second removal = %v", err)
	}
	host.collecting.Unlock()
	// Asked about both, both go; the sandbox that is in the registry stays.
	if v, err = host.Collect(); err != nil || !v.Applied || v.Declined || len(v.Items) != 2 || !v.Items[0].Removed || !v.Items[1].Removed {
		t.Fatalf("removal = %+v, %v", v, err)
	}
	if q := last(); !has(q, "Remove 2 unreferenced resources?", "2 runtimes (orphan-1, orphan-2)") {
		t.Fatalf("the question = %s", q)
	}
	if a.h.Backend.Runtime("orphan-1") != nil || a.h.Backend.Runtime("orphan-2") != nil || a.runtime() != "RUNNING" {
		t.Fatalf("after the removal: orphan-1 %v, orphan-2 %v, app %s", a.h.Backend.Runtime("orphan-1"), a.h.Backend.Runtime("orphan-2"), a.runtime())
	}
	if _, err := NewHost(a.core, nil).Collect(); problem(t, err).Category != "precondition_failed" {
		t.Fatalf("a removal nobody could confirm = %v", err)
	}

	// A reconcile says what it observed and removes nothing. A runtime
	// that vanished behind the daemon's back is recorded as gone.
	r, err := host.Reconcile()
	if err != nil || len(r.Sandboxes) != 1 || r.Sandboxes[0].Name != "app" || r.Sandboxes[0].Changed || r.Sandboxes[0].Observed != "RUNNING" || r.Orphans == nil {
		t.Fatalf("reconcile = %+v, %v", r, err)
	}
	// The fake backend numbers its runtimes; the sandbox's is the first.
	if a.h.Backend.Runtime("fake-rt-0001") == nil {
		t.Fatal("the runtime of app is not where this test looks for it")
	}
	a.h.Backend.RemoveRuntimeExternally("fake-rt-0001")
	if r, err = host.Reconcile(); err != nil || len(r.Sandboxes) != 1 || !r.Sandboxes[0].Changed || !r.Sandboxes[0].RuntimeMissing || r.Sandboxes[0].Previous != "RUNNING" {
		t.Fatalf("reconcile after the runtime vanished = %+v, %v", r, err)
	}

	// A refresh of the image is asked about outside the page: it moves the
	// image new sandboxes start from, whether or not the daemon's own
	// daily refresh is on. Declined, the daemon is not asked for one.
	n := asked()
	a.answer = false
	if res, err := host.Refresh("refresh-0"); err != nil || !res.Cancelled || asked() != n+1 || strings.Contains(a.lines("refresh-0"), "refreshing") {
		t.Fatalf("a declined refresh = %+v, %v, asked %d", res, err, asked()-n)
	}
	if q := last(); !has(q, "Refresh the sandbox image now?", "On this host", "builds a new image and moves "+daemontest.Image+" to it", "the tools of every VM sandbox move at its next start",
		"Images of earlier refreshes that nothing uses are removed", "Refresh the image") {
		t.Fatalf("the question = %s", q)
	}
	a.answer = true
	if _, err := NewHost(a.core, nil).Refresh("refresh-9"); problem(t, err).Category != "precondition_failed" {
		t.Fatalf("a refresh nobody could confirm = %v", err)
	}
	// The test daemon's backend cannot refresh an image and says so. One
	// refresh or check runs at a time.
	if err := host.claimRefresh(); err != nil {
		t.Fatal(err)
	}
	if _, err := host.Refresh("refresh-1"); problem(t, err).Category != "conflict" {
		t.Fatalf("a second refresh = %v", err)
	}
	if _, err := host.RefreshCheck(); problem(t, err).Category != "conflict" {
		t.Fatalf("a check under a refresh = %v", err)
	}
	host.releaseRefresh()
	if _, err := host.RefreshCheck(); problem(t, err).Category != "unsupported" {
		t.Fatalf("a check on a backend that cannot refresh = %v", err)
	}
	if _, err := host.Refresh("refresh-2"); problem(t, err).Category != "unsupported" {
		t.Fatalf("a refresh on a backend that cannot refresh = %v", err)
	}
	if lines := a.lines("refresh-2"); !strings.HasPrefix(lines, "begin  refreshing the sandbox image") || !strings.Contains(lines, "end failed") {
		t.Fatalf("progress of the refused refresh:\n%s", lines)
	}
	// The claim is given back after a refusal: the next one is not "still running".
	if _, err := host.RefreshCheck(); problem(t, err).Category != "unsupported" {
		t.Fatalf("a check after a refused refresh = %v", err)
	}
}

// TestRefreshRowsSayWhatMoves: a component moves when its target is not
// what the image has.
func TestRefreshRowsSayWhatMoves(t *testing.T) {
	rows, changes := refreshRows([]controlapi.ImageRefreshComponent{
		{Component: "claude-code", Current: "2.1.330", Target: "2.1.332", State: "update"},
		{Component: "codex", Current: "0.164.0", Target: "0.164.0", State: "current"},
		{Component: "herdr", Current: "0.9.1", Target: "0.9.1", State: "frozen", Detail: "the lock does not follow it"},
	})
	if changes != 1 || len(rows) != 3 || !rows[0].Changes || rows[1].Changes || rows[2].Detail == "" || rows[0].Name != "claude-code" {
		t.Fatalf("rows = %+v, changes %d", rows, changes)
	}
	if rows, changes := refreshRows(nil); rows == nil || changes != 0 {
		t.Fatalf("no components = %v, %d", rows, changes)
	}
}

// TestTheDiskOfAVMSandboxIsNotCalledUnreferenced: one kind of item of a
// collection belongs to a sandbox that exists, and is rewritten, not
// removed. The question says so with the sandbox's name, counts only what
// goes as removed, and returns the sandboxes to hold meanwhile.
func TestTheDiskOfAVMSandboxIsNotCalledUnreferenced(t *testing.T) {
	names := map[string]string{"id-vm-a": "vm-a", "id-vm-b": "vm-b"}
	q, disks := collectQuestion("this host", []client.GCItem{
		{Kind: "volume", Name: "smith-1-home", SandboxID: "gone"},
		{Kind: "docker-disk", Name: "/var/lib/smith/vm/vm-a/docker.qcow2", SandboxID: "id-vm-a"},
	}, names)
	text := q.Title + " | " + q.Message + " | " + q.Accept
	if !has(text, "Remove 1 unreferenced resource?", "1 volume (smith-1-home). No sandbox of the registry refers to it.", "cannot be brought back",
		"The disk of the stopped VM sandbox vm-a is rewritten in place", "That sandbox exists and keeps its content; do not start it") ||
		strings.Contains(text, "disk of the VM backend") || strings.Contains(text, "docker.qcow2") || len(disks) != 1 || disks[0] != "vm-a" {
		t.Fatalf("the question = %s, disks %v", text, disks)
	}
	// Nothing but disks: nothing is removed, and the question does not
	// say that anything is.
	q, disks = collectQuestion("this host", []client.GCItem{
		{Kind: "docker-disk", Name: "b", SandboxID: "id-vm-b"}, {Kind: "docker-disk", Name: "a", SandboxID: "id-vm-a"}, {Kind: "docker-disk", Name: "c", SandboxID: "id-unknown"},
	}, names)
	text = q.Title + " | " + q.Message + " | " + q.Accept
	if !has(text, "Compact the disk of 3 sandboxes?", "the stopped VM sandboxes id-unknown, vm-a, vm-b", "Those sandboxes exist", "Compact") ||
		strings.Contains(text, "unreferenced") || strings.Contains(text, "Remove") || len(disks) != 3 {
		t.Fatalf("the question for disks only = %s, disks %v", text, disks)
	}
}

// TestGCWordsNameEveryKind holds the sentence of a removal: every kind
// with its count and names, volumes first, and a kind this build does not
// know under the daemon's own word.
func TestGCWordsNameEveryKind(t *testing.T) {
	got := gcWords([]client.GCItem{
		{Kind: "image", Name: "sha256:aaa"}, {Kind: "volume", Name: "smith-1-home"}, {Kind: "volume", Name: "smith-1-workspace"},
		{Kind: "port-lease", Name: "22401"}, {Kind: "snapshot", Name: "s1"},
	})
	if got != "2 volumes (smith-1-home, smith-1-workspace); 1 image (sha256:aaa); 1 port lease (22401); 1 of the kind snapshot (s1)" {
		t.Fatalf("words = %s", got)
	}
}

// TestOpenATerminalAndTheEditor covers, on the Go side, going into a
// sandbox with programs of the device: what is started is the `smith`
// command of the device with the daemon the window shows named in it, in
// the person's terminal for an attach; it is asked about outside the page
// once per sandbox and purpose; a sandbox that does not run, a device
// without the command or without a terminal are refused before anything
// starts; and a failed `smith code` says what the command said.
func TestOpenATerminalAndTheEditor(t *testing.T) {
	a := newActionHarness(t)
	createSandbox(t, a.h, "app")
	createSandbox(t, a.h, "idle")
	a.must(ActionStart)
	var started [][]string
	var ran [][]string
	have := map[string]string{"smith": "/usr/bin/smith", "kitty": "/usr/bin/kitty", "xterm": "/usr/bin/xterm"}
	codeFails := ""
	o := &openers{
		look: func(name string) (string, error) {
			if path, ok := have[name]; ok {
				return path, nil
			}
			return "", errors.New("not found")
		},
		start: func(argv []string) error { started = append(started, argv); return nil },
		run: func(_ context.Context, argv []string) (string, error) {
			ran = append(ran, argv)
			if codeFails != "" {
				return codeFails, errors.New("exit status 1")
			}
			return "opened", nil
		},
		env:    func(string) string { return "" },
		agreed: map[string]bool{},
	}
	a.actions.openers = o
	asked := func() int {
		a.mu.Lock()
		defer a.mu.Unlock()
		return len(a.asked)
	}
	last := func() string {
		a.mu.Lock()
		defer a.mu.Unlock()
		q := a.asked[len(a.asked)-1]
		return q.Title + " | " + q.Message + " | " + q.Accept
	}

	// What cannot be opened is refused before anybody is asked and before
	// anything starts.
	if _, err := a.run(ActionTerminal, "idle", ""); problem(t, err).Category != "precondition_failed" || !has(problem(t, err).Message, "idle is not running") {
		t.Fatalf("a terminal on a sandbox that does not run = %v", err)
	}
	if _, err := a.run(ActionEditor, "nobody", ""); problem(t, err).Category != "not_found" {
		t.Fatalf("the editor on a sandbox that is none = %v", err)
	}
	delete(have, "smith")
	if _, err := a.run(ActionTerminal, "app", ""); problem(t, err).Category != "precondition_failed" || !has(problem(t, err).Message, "`smith` command was not found") {
		t.Fatalf("a device without the command = %v", err)
	}
	have["smith"] = "/usr/bin/smith"
	delete(have, "kitty")
	delete(have, "xterm")
	if _, err := a.run(ActionTerminal, "app", ""); problem(t, err).Category != "precondition_failed" || !has(problem(t, err).Remediation, "set TERMINAL", "/usr/bin/smith --remote local attach --no-resume app") {
		t.Fatalf("a device without a terminal = %v", err)
	}
	have["kitty"], have["xterm"] = "/usr/bin/kitty", "/usr/bin/xterm"
	if asked() != 0 || len(started) != 0 || len(ran) != 0 {
		t.Fatalf("a refused open asked %d times and started %v %v", asked(), started, ran)
	}

	// Declined, nothing starts. Agreed, the command runs in the first
	// terminal that is installed, and never brings a sandbox up by itself.
	a.answer = false
	res, err := a.run(ActionTerminal, "app", "")
	if err != nil || !res.Cancelled || len(started) != 0 || asked() != 1 {
		t.Fatalf("a declined terminal = %+v, %v, started %v", res, err, started)
	}
	if q := last(); !has(q, "Open a terminal on app?", "On this device", "`/usr/bin/smith --remote local attach --no-resume app` is started in kitty", "on this host", "the key of this device",
		"You are asked once for this sandbox", "Open the terminal") {
		t.Fatalf("the question = %s", q)
	}
	a.answer = true
	res, err = a.run(ActionTerminal, "app", "")
	if err != nil || res.Message != "opened a terminal on app in kitty" || len(started) != 1 || asked() != 2 {
		t.Fatalf("terminal = %+v, %v, started %v", res, err, started)
	}
	if got := strings.Join(started[0], " "); got != "/usr/bin/kitty /usr/bin/smith --remote local attach --no-resume app" {
		t.Fatalf("started %q", got)
	}
	// The second terminal on the same sandbox is not asked about again.
	if _, err = a.run(ActionTerminal, "app", ""); err != nil || len(started) != 2 || asked() != 2 {
		t.Fatalf("a second terminal = %v, started %d, asked %d", err, len(started), asked())
	}
	// The agreement is for that sandbox: a terminal on another one is
	// asked about, and declined there, it does not open.
	createSandbox(t, a.h, "web")
	if _, err := a.run(ActionStart, "web", ""); err != nil {
		t.Fatal(err)
	}
	a.answer = false
	if res, err = a.run(ActionTerminal, "web", ""); err != nil || !res.Cancelled || len(started) != 2 || asked() != 3 {
		t.Fatalf("a terminal on another sandbox = %+v, %v, started %d, asked %d", res, err, len(started), asked())
	}
	a.answer = true
	// The name of the sandbox that was agreed to is given to another one:
	// that one was never asked about, and no terminal opens on it without
	// a question.
	sess := openSession(t, a.h)
	swapSandbox(t, sess, "app")
	if _, err := a.run(ActionStart, "app", ""); err != nil {
		t.Fatal(err)
	}
	a.answer = false
	if res, err = a.run(ActionTerminal, "app", ""); err != nil || !res.Cancelled || len(started) != 2 || asked() != 4 {
		t.Fatalf("a terminal on a sandbox that took the name = %+v, %v, started %d, asked %d", res, err, len(started), asked())
	}
	// And while its question is open the name changes hands again: the
	// answer was about the sandbox that is gone.
	a.answer = true
	a.during = func() { swapSandbox(t, sess, "app") }
	if _, err = a.run(ActionTerminal, "app", ""); problem(t, err).Category != "conflict" || len(started) != 2 {
		t.Fatalf("a terminal on a name that changed hands under the question = %v, started %d", err, len(started))
	}
	a.during = nil
	if _, err := a.run(ActionStart, "app", ""); err != nil {
		t.Fatal(err)
	}
	n := asked()
	// VS Code is asked about every time: what it opens may have changed.
	res, err = a.run(ActionEditor, "app", "")
	if err != nil || res.Message != "opened app in VS Code" || len(ran) != 1 || asked() != n+1 {
		t.Fatalf("editor = %+v, %v, ran %v", res, err, ran)
	}
	if got := strings.Join(ran[0], " "); got != "/usr/bin/smith --remote local --non-interactive code app" {
		t.Fatalf("ran %q", got)
	}
	if q := last(); !has(q, "Open app in VS Code?", "`/usr/bin/smith --remote local --non-interactive code app`", "~/.ssh/smith.conf", "Remote-SSH", "installs its server inside the sandbox",
		"forwards ports the sandbox listens on", "Open VS Code") {
		t.Fatalf("the question = %s", q)
	}
	if _, err = a.run(ActionEditor, "app", ""); err != nil || len(ran) != 2 || asked() != n+2 {
		t.Fatalf("a second editor = %v, ran %d, asked %d", err, len(ran), asked()-n)
	}
	// The same thing is not started again right after it was: a page
	// cannot open windows faster than a person would.
	o.pause = time.Minute
	n, m := asked(), len(ran)
	if _, err = a.run(ActionEditor, "app", ""); problem(t, err).Category != "conflict" || !has(problem(t, err).Message, "a moment ago") || len(ran) != m {
		t.Fatalf("an editor right after another = %v, ran %d", err, len(ran)-m)
	}
	// It was asked about first: the pause is no way around the question.
	if asked() != n+1 {
		t.Fatalf("an editor right after another asked %d times", asked()-n)
	}
	o.pause = 0
	// The application was started with a configuration file of its own:
	// the command is handed it, so that it means the same daemon whatever
	// environment the terminal gives it.
	o.config = "/etc/smith/other.yaml"
	if _, err = a.run(ActionEditor, "app", ""); err != nil || strings.Join(ran[len(ran)-1], " ") != "/usr/bin/smith --config /etc/smith/other.yaml --remote local --non-interactive code app" {
		t.Fatalf("an editor with a configuration file = %v, ran %v", err, ran[len(ran)-1])
	}
	o.config = ""
	// A `smith code` that fails says what the command said, without a
	// secret it may have printed.
	codeFails = "writing the managed SSH configuration\nerror: `code` is not installed on this device\ntoken sk-ant-api03-" + strings.Repeat("Hq3vT8nZ", 6) + "\n"
	_, err = a.run(ActionEditor, "app", "")
	if p := problem(t, err); !has(p.Message, "`smith code app` failed", "`code` is not installed on this device") || strings.Contains(p.Message, "Hq3vT8nZHq3vT8nZ") {
		t.Fatalf("a failed editor = %+v", p)
	}
	if lines := a.lines("editor-1"); !has(lines, "begin  opening app in VS Code", "end failed") {
		t.Fatalf("progress of the failed editor:\n%s", lines)
	}
	if _, err := NewActions(a.core, nil).Run(ActionRequest{ID: "terminal-9", Kind: ActionTerminal, Sandbox: "app"}); err == nil {
		t.Fatal("a build without a way to ask opened a terminal")
	}
}

// chosen stands in for the file dialogs: it answers with what a test set,
// and counts how often it was asked.
type chosen struct {
	files  []string
	folder string
	// file answers File, save answers SaveFile; saveName is the name
	// SaveFile was asked to suggest.
	file, save, saveName string
	asked                []string
}

func (c *chosen) File(title string) (string, error) {
	c.asked = append(c.asked, title)
	return c.file, nil
}

func (c *chosen) SaveFile(title, name string) (string, error) {
	c.asked = append(c.asked, title)
	c.saveName = name
	return c.save, nil
}

func (c *chosen) Files(title string) ([]string, error) {
	c.asked = append(c.asked, title)
	return c.files, nil
}

func (c *chosen) Folder(title string) (string, error) {
	c.asked = append(c.asked, title)
	return c.folder, nil
}

// TestFilesIntoASandboxAndOut covers, on the Go side, the copy of files in
// both directions: a path of the device comes from the person's choice in
// a dialog and from nowhere else; the path inside the sandbox is the
// window's, so the copy is asked about with both in the question; a
// closed dialog and a declined question copy nothing; and what is started
// is `smith put` or `smith get` with the names behind a `--`.
func TestFilesIntoASandboxAndOut(t *testing.T) {
	a := newActionHarness(t)
	createSandbox(t, a.h, "app")
	createSandbox(t, a.h, "idle")
	a.must(ActionStart)
	var ran [][]string
	fails, said := "", ""
	a.actions.openers = &openers{
		look: func(name string) (string, error) {
			if name == "smith" {
				return "/usr/bin/smith", nil
			}
			return "", errors.New("not found")
		},
		start: func([]string) error { t.Error("a copy started something detached"); return nil },
		run: func(_ context.Context, argv []string) (string, error) {
			ran = append(ran, argv)
			if fails != "" {
				return fails, errors.New("exit status 1")
			}
			return said, nil
		},
		env:    func(string) string { return "" },
		agreed: map[string]bool{},
	}
	pick := &chosen{}
	UseFileDialogs(a.actions, pick)
	dir := t.TempDir()
	one, two := filepath.Join(dir, "notes.md"), filepath.Join(dir, "-rf")
	for path, text := range map[string]string{one: "hello\n", two: strings.Repeat("x", 2048)} {
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	asked := func() int {
		a.mu.Lock()
		defer a.mu.Unlock()
		return len(a.asked)
	}
	last := func() string {
		a.mu.Lock()
		defer a.mu.Unlock()
		q := a.asked[len(a.asked)-1]
		return q.Title + " | " + q.Message + " | " + q.Accept
	}
	put := func(sandbox, dest string) (ActionResult, error) {
		return a.actions.Run(ActionRequest{ID: "put-1", Kind: ActionPut, Sandbox: sandbox, Dest: dest})
	}
	get := func(sandbox string, recursive bool, paths ...string) (ActionResult, error) {
		return a.actions.Run(ActionRequest{ID: "get-1", Kind: ActionGet, Sandbox: sandbox, Paths: paths, Recursive: recursive})
	}

	// Refused before any dialog: a sandbox that does not run, a target
	// that is no line of text, no path to copy out.
	pick.files, pick.folder = []string{one}, dir
	for name, call := range map[string]func() (ActionResult, error){
		"a sandbox that does not run": func() (ActionResult, error) { return put("idle", "docs/") },
		"no target":                   func() (ActionResult, error) { return put("app", "  ") },
		"a target with a line break":  func() (ActionResult, error) { return put("app", "docs\n--force") },
		"nothing to copy out":         func() (ActionResult, error) { return get("app", false) },
		"a path with a control byte":  func() (ActionResult, error) { return get("app", false, "a\x00b") },
	} {
		if _, err := call(); err == nil || asked() != 0 || len(ran) != 0 {
			t.Fatalf("%s = %v, asked %d, ran %v", name, err, asked(), ran)
		}
	}
	if len(pick.asked) != 0 {
		t.Fatalf("a dialog opened for a refused copy: %v", pick.asked)
	}

	// A dialog the person closed copies nothing and asks nothing.
	pick.files = nil
	res, err := put("app", "docs/")
	if err != nil || !res.Cancelled || asked() != 0 || len(ran) != 0 {
		t.Fatalf("a closed file dialog = %+v, %v", res, err)
	}
	// What was chosen has to be files.
	pick.files = []string{dir}
	if _, err := put("app", "docs/"); problem(t, err).Category != "invalid_input" || asked() != 0 {
		t.Fatalf("a folder chosen as a file = %v", err)
	}
	// The question has both halves: the files the person chose, with
	// their size and folder, and the target the window named.
	pick.files = []string{one, two}
	a.answer = false
	if res, err = put("app", "docs/"); err != nil || !res.Cancelled || len(ran) != 0 || asked() != 1 {
		t.Fatalf("a declined copy = %+v, %v, ran %v", res, err, ran)
	}
	if q := last(); !has(q, "Copy 2 files into app?", "On this device", "`smith put` copies notes.md, -rf (2.0 KiB) from "+dir, "on this host, to docs/", "is not overwritten", "Copy into the sandbox") {
		t.Fatalf("the question = %s", q)
	}
	a.answer = true
	res, err = put("app", "docs/")
	if err != nil || res.Message != "copied 2 files into app at docs/" || len(ran) != 1 {
		t.Fatalf("copy in = %+v, %v, ran %v", res, err, ran)
	}
	// A file whose name looks like a flag is behind the `--`, and so is
	// the sandbox; the target is one word with its flag.
	if got := strings.Join(ran[0], "|"); got != "/usr/bin/smith|--remote|local|--non-interactive|put|--dest=docs/|--|app|"+one+"|"+two {
		t.Fatalf("ran %s", got)
	}
	if lines := a.lines("put-1"); !has(lines, "begin  copying 2 files into app", "end ok copied 2 files into app at docs/") {
		t.Fatalf("progress:\n%s", lines)
	}

	// Out of a sandbox: the folder is the person's choice; closed, nothing.
	pick.folder = ""
	n := asked()
	if res, err = get("app", false, "build/out.log"); err != nil || !res.Cancelled || asked() != n || len(ran) != 1 {
		t.Fatalf("a closed folder dialog = %+v, %v", res, err)
	}
	pick.folder = dir
	said = "✓ copied 2 paths\n! build/out.log: the tree holds .git/hooks, which git would run\n"
	res, err = get("app", true, "build/out.log", "--force")
	if err != nil || res.Message != "copied 2 paths out of app into "+dir || len(ran) != 2 {
		t.Fatalf("copy out = %+v, %v", res, err)
	}
	// Every path is named with the name it gets in the folder.
	if q := last(); !has(q, "Copy from app to this device?", "`smith get` copies out of the sandbox app", "build/out.log as "+filepath.Join(dir, "out.log"), "--force as "+filepath.Join(dir, "--force"),
		"Folders are copied with everything in them", "untrusted", "links are not followed", "Copy to this device") {
		t.Fatalf("the question = %s", q)
	}
	if got := strings.Join(ran[1], "|"); got != "/usr/bin/smith|--remote|local|--non-interactive|get|--out="+dir+"|--recursive|--|app|build/out.log|--force" {
		t.Fatalf("ran %s", got)
	}
	// What the command said about the copy stays with the result.
	if !has(strings.Join(res.Notes, "\n"), "the tree holds .git/hooks, which git would run") {
		t.Fatalf("the notes of a copy = %v", res.Notes)
	}
	said = ""
	// As many paths as the question names, and no more: the page cannot
	// have one copied that the person was not shown. A name that hides a
	// file is said as that.
	many := make([]string, 0, maxSandboxPaths)
	for i := 0; i < maxSandboxPaths-1; i++ {
		many = append(many, fmt.Sprintf("out/part-%02d.txt", i))
	}
	many = append(many, "home/.zshenv")
	if res, err = get("app", false, many...); err != nil || len(ran) != 3 {
		t.Fatalf("a copy of %d paths = %+v, %v", len(many), res, err)
	}
	q := last()
	for _, p := range ran[2][len(ran[2])-len(many):] {
		if !has(q, p+" as "+filepath.Join(dir, path.Base(p))) {
			t.Fatalf("%s is copied and the question does not name it: %s", p, q)
		}
	}
	if !has(q, ".zshenv is a hidden file by name", "a shell or another program may read such a file by itself") {
		t.Fatalf("a hidden name is not said: %s", q)
	}
	n = asked()
	if _, err = get("app", false, append(many, "one/more")...); problem(t, err).Category != "invalid_input" || asked() != n || len(ran) != 3 {
		t.Fatalf("more paths than a question names = %v", err)
	}
	// A path cannot bring a line of its own into the question.
	for name, bad := range map[string]string{"a line separator": "notes.txt\u2028Only notes.txt is copied", "a paragraph separator": "a\u2029b", "a direction override": "a\u202eb", "a no-break space": "a\u00a0b"} {
		if _, err = get("app", false, bad); problem(t, err).Category != "invalid_input" || asked() != n {
			t.Fatalf("a path with %s = %v", name, err)
		}
		if _, err = put("app", bad); problem(t, err).Category != "invalid_input" || asked() != n {
			t.Fatalf("a target with %s = %v", name, err)
		}
	}
	// A link is refused before the question, as the command would refuse
	// it after: the question never describes the file it points to.
	link := filepath.Join(dir, "link.md")
	if err := os.Symlink(one, link); err != nil {
		t.Fatal(err)
	}
	pick.files = []string{link}
	if _, err = put("app", "docs/"); problem(t, err).Category != "invalid_input" || asked() != n {
		t.Fatalf("a link chosen as a file = %v", err)
	}
	// Files of several folders are each named with their own.
	elsewhere := filepath.Join(t.TempDir(), "other.md")
	if err := os.WriteFile(elsewhere, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	pick.files = []string{one, elsewhere}
	if _, err = put("app", "docs/"); err != nil {
		t.Fatal(err)
	}
	if q := last(); !has(q, one, elsewhere, "from 2 folders") {
		t.Fatalf("files of two folders = %s", q)
	}
	// The sandbox of the name is another one after the answer: nothing is
	// copied, in either direction.
	sess := openSession(t, a.h)
	n = len(ran)
	a.during = func() { swapSandbox(t, sess, "app") }
	if _, err = put("app", "docs/"); problem(t, err).Category != "conflict" || len(ran) != n {
		t.Fatalf("a copy into a sandbox that was swapped = %v, ran %d", err, len(ran)-n)
	}
	a.must(ActionStart)
	if _, err = get("app", false, "build/out.log"); problem(t, err).Category != "conflict" || len(ran) != n {
		t.Fatalf("a copy out of a sandbox that was swapped = %v, ran %d", err, len(ran)-n)
	}
	a.during = nil
	a.must(ActionStart)
	pick.files = []string{one, two}
	// A copy the command refuses says what the command said.
	fails = "resolving the target\nerror: docs/notes.md exists in the sandbox (use --force)\n"
	_, err = put("app", "docs/")
	if p := problem(t, err); !has(p.Message, "`smith put` failed", "docs/notes.md exists in the sandbox") {
		t.Fatalf("a refused copy = %+v", p)
	}
	// Without dialogs there is no copy.
	bare := NewActions(a.core, a.confirm)
	if _, err := bare.Run(ActionRequest{ID: "put-9", Kind: ActionPut, Sandbox: "app", Dest: "docs/"}); problem(t, err).Category != "unsupported" {
		t.Fatalf("a copy without a file dialog = %v", err)
	}
}

// heldFake stands in for a command the application keeps running.
type heldFake struct {
	done    chan struct{}
	said    string
	stopped bool
	once    sync.Once
}

func (h *heldFake) Stop()                 { h.stopped = true; h.end() }
func (h *heldFake) Done() <-chan struct{} { return h.done }
func (h *heldFake) Said() string          { return h.said }
func (h *heldFake) end()                  { h.once.Do(func() { close(h.done) }) }

// TestAForwardedPort covers a forwarded port on the Go side: it is asked
// about outside the page with both ports and what it means for the
// device; declined, nothing listens; a command that ends at once did not
// forward and says why; a port of the device is forwarded once; a forward
// that ends by itself says so on the list; and the application ends every
// forward when it ends.
func TestAForwardedPort(t *testing.T) {
	a := newActionHarness(t)
	createSandbox(t, a.h, "app")
	createSandbox(t, a.h, "idle")
	a.must(ActionStart)
	var procs []*heldFake
	var started [][]string
	endsAtOnce := ""
	a.actions.openers = &openers{
		look: func(name string) (string, error) {
			if name == "smith" {
				return "/usr/bin/smith", nil
			}
			return "", errors.New("not found")
		},
		hold: func(argv []string) (held, error) {
			started = append(started, argv)
			h := &heldFake{done: make(chan struct{}), said: endsAtOnce}
			if endsAtOnce != "" {
				h.end()
			}
			procs = append(procs, h)
			return h, nil
		},
		env:    func(string) string { return "" },
		agreed: map[string]bool{},
	}
	a.actions.forwards.settle = 20 * time.Millisecond
	asked := func() int {
		a.mu.Lock()
		defer a.mu.Unlock()
		return len(a.asked)
	}
	last := func() string {
		a.mu.Lock()
		defer a.mu.Unlock()
		q := a.asked[len(a.asked)-1]
		return q.Title + " | " + q.Message + " | " + q.Accept
	}

	// Refused before anybody is asked.
	for name, call := range map[string]func() (ForwardStarted, error){
		"a privileged port":           func() (ForwardStarted, error) { return a.actions.Forward("app", 80, 8080) },
		"a port that is none":         func() (ForwardStarted, error) { return a.actions.Forward("app", 70000, 8080) },
		"no port inside the sandbox":  func() (ForwardStarted, error) { return a.actions.Forward("app", 8080, 0) },
		"a sandbox that does not run": func() (ForwardStarted, error) { return a.actions.Forward("idle", 8080, 8080) },
		"a sandbox that is none":      func() (ForwardStarted, error) { return a.actions.Forward("nobody", 8080, 8080) },
	} {
		if _, err := call(); err == nil || asked() != 0 || len(started) != 0 {
			t.Fatalf("%s = %v, asked %d, started %v", name, err, asked(), started)
		}
	}
	if list := a.actions.Forwards(); list == nil || len(list) != 0 {
		t.Fatalf("no forward yet = %v", list)
	}

	a.answer = false
	f, err := a.actions.Forward("app", 8080, 3000)
	if err != nil || !f.Declined || len(started) != 0 || asked() != 1 {
		t.Fatalf("a declined forward = %+v, %v", f, err)
	}
	if q := last(); !has(q, "Forward port 8080 of this device to app?", "`/usr/bin/smith --remote local --non-interactive forward app 8080:3000` listens on 127.0.0.1:8080",
		"to port 3000 inside the sandbox app", "on this host", "talks to the sandbox, not to anything of this device", "Forward the port") {
		t.Fatalf("the question = %s", q)
	}
	a.answer = true
	f, err = a.actions.Forward("app", 8080, 3000)
	if err != nil || f.Declined || f.Forward.ID == "" || f.Forward.Local != 8080 || f.Forward.Remote != 3000 || f.Forward.Sandbox != "app" || f.Forward.Ended {
		t.Fatalf("forward = %+v, %v", f, err)
	}
	if got := strings.Join(started[0], " "); got != "/usr/bin/smith --remote local --non-interactive forward app 8080:3000" {
		t.Fatalf("started %q", got)
	}
	// The same port of the device is not forwarded twice; another is.
	if _, err := a.actions.Forward("app", 8080, 3001); problem(t, err).Category != "conflict" || len(started) != 1 {
		t.Fatalf("a port forwarded twice = %v", err)
	}
	// A command that ends at once forwarded nothing, and says what it said.
	endsAtOnce = "bind [127.0.0.1]:9090: Address already in use\n"
	if _, err := a.actions.Forward("app", 9090, 3000); err == nil || !has(problem(t, err).Message, "`smith forward app 9090:3000` failed", "Address already in use") {
		t.Fatalf("a forward that ended at once = %v", err)
	}
	endsAtOnce = ""
	if list := a.actions.Forwards(); len(list) != 1 || list[0].ID != f.Forward.ID {
		t.Fatalf("the list = %+v", list)
	}
	second, err := a.actions.Forward("app", 9091, 3000)
	if err != nil || len(a.actions.Forwards()) != 2 {
		t.Fatalf("a second forward = %+v, %v", second, err)
	}
	// One that ends by itself (the sandbox stopped) stays on the list as
	// ended, with what the command said, and its port is free again.
	procs[0].said = "Connection to the sandbox closed.\n"
	procs[0].end()
	deadline := time.Now().Add(5 * time.Second)
	for {
		list := a.actions.Forwards()
		if len(list) == 2 && list[0].Ended && has(list[0].Problem, "Connection to the sandbox closed") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the ended forward is not shown as ended: %+v", list)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, err := a.actions.Forward("app", 8080, 3000); err != nil {
		t.Fatalf("the port of an ended forward = %v", err)
	}
	// Stopped, a forward is gone and its command was asked to end.
	if err := a.actions.StopForward(second.Forward.ID); err != nil || !procs[2].stopped {
		t.Fatalf("stop = %v, stopped %v", err, procs[2].stopped)
	}
	if err := a.actions.StopForward("not-an-id"); err != nil {
		t.Fatalf("stopping what is not held = %v", err)
	}
	// The application ends: every command that still runs is stopped, and
	// none starts afterwards.
	StopForwards(a.actions)
	if !procs[len(procs)-1].stopped || len(a.actions.Forwards()) != 0 {
		t.Fatalf("after the end: stopped %v, list %v", procs[len(procs)-1].stopped, a.actions.Forwards())
	}
	if _, err := a.actions.Forward("app", 8082, 3000); problem(t, err).Category != "precondition_failed" {
		t.Fatalf("a forward after the end = %v", err)
	}
}

// TestAHeldCommandIsAskedToEnd: a command the application holds is asked
// to end first, so that it can end what it started, and what it printed
// last is kept.
func TestAHeldCommandIsAskedToEnd(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "ended")
	h, err := holdCommand([]string{"/bin/sh", "-c", `trap 'echo asked > "$0"; exit 0' TERM; echo listening; while :; do sleep 0.05; done`, marker})
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for !strings.Contains(h.Said(), "listening") {
		if time.Now().After(deadline) {
			t.Fatalf("the command said %q", h.Said())
		}
		time.Sleep(10 * time.Millisecond)
	}
	began := time.Now()
	h.Stop()
	select {
	case <-h.Done():
	default:
		t.Fatal("stop returned before the command was gone")
	}
	if data, err := os.ReadFile(marker); err != nil || strings.TrimSpace(string(data)) != "asked" || time.Since(began) > 2*time.Second {
		t.Fatalf("the command was not asked to end: %q, %v, after %s", data, err, time.Since(began))
	}
	// A command that is gone already is stopped without waiting.
	h.Stop()
}

// TestACommandIsRunToItsOwnEnd: a command that leaves something behind
// which keeps its output open is not waited for beyond a moment, and one
// that did not end in its time is reported as that, whatever the kill
// that ended it is called.
func TestACommandIsRunToItsOwnEnd(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	began := time.Now()
	out, err := runToEnd(ctx, []string{"/bin/sh", "-c", "sleep 30 & echo started"})
	if err != nil || !strings.Contains(out, "started") || time.Since(began) > 10*time.Second {
		t.Fatalf("a command that left a child behind = %q, %v, after %s", out, err, time.Since(began))
	}
	short, stop := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer stop()
	began = time.Now()
	out, err = runToEnd(short, []string{"/bin/sh", "-c", "echo waiting; exec sleep 30"})
	if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(out, "waiting") || time.Since(began) > 10*time.Second {
		t.Fatalf("a command that ran out of time = %q, %v, after %s", out, err, time.Since(began))
	}
	if p := problemOf(commandProblem("smith code app", out, err)); !has(p.Message, "`smith code app` did not finish in time") {
		t.Fatalf("the problem of a time-out = %+v", p)
	}
	if out, err = runToEnd(ctx, []string{"/bin/sh", "-c", "echo no such thing >&2; exit 3"}); err == nil || !strings.Contains(out, "no such thing") {
		t.Fatalf("a command that failed = %q, %v", out, err)
	}
}

// TestAProgramOthersCanChangeIsNotStarted: a program in a place another
// user of the device can write to is theirs to plant, and is refused with
// the place named.
func TestAProgramOthersCanChangeIsNotStarted(t *testing.T) {
	dir := t.TempDir()
	prog := filepath.Join(dir, "smith")
	if err := os.WriteFile(prog, []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := trustedProgram(prog); err != nil {
		t.Fatalf("a program of the person's own = %v", err)
	}
	// Reached through a link from a private place, a program in a shared
	// one is still the shared one's.
	shared := filepath.Join(dir, "shared")
	if err := os.Mkdir(shared, 0o700); err != nil {
		t.Fatal(err)
	}
	real := filepath.Join(shared, "smith")
	if err := os.WriteFile(real, []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "linked")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	if err := trustedProgram(link); err != nil {
		t.Fatalf("a link to a program of the person's own = %v", err)
	}
	if err := os.Chmod(shared, 0o777); err != nil {
		t.Fatal(err)
	}
	for name, path := range map[string]string{"in a directory everybody writes to": real, "linked from a private place": link} {
		err := trustedProgram(path)
		if p := problemOf(err); err == nil || p.Category != "precondition_failed" || !has(p.Message, "can be changed by other users", shared) {
			t.Fatalf("a program %s = %v", name, err)
		}
	}
	if err := os.Chmod(shared, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(real, 0o777); err != nil {
		t.Fatal(err)
	}
	if err := trustedProgram(real); err == nil {
		t.Fatal("a program everybody can write to was trusted")
	}
	if err := trustedProgram(filepath.Join(dir, "missing")); err == nil {
		t.Fatal("a program that is not there was trusted")
	}
}

// TestASandboxFromAFolder covers, on the Go side, what the application does
// with a folder of the person's device: the folder comes from the person's
// choice in a dialog and from nowhere else; `smith up` is started in it,
// in the person's terminal; a binding and a fetch are run and what they
// printed comes back; each is asked about; and a sandbox that was not made
// from a folder of this device has nothing to fetch.
func TestASandboxFromAFolder(t *testing.T) {
	a := newActionHarness(t)
	if _, err := NewProjects(a.core, nil).Add("storefront"); err != nil {
		t.Fatal(err)
	}
	createSandbox(t, a.h, "app")
	createSandbox(t, a.h, "plain")
	var started, ran [][]string
	said := ""
	a.actions.openers = &openers{
		look: func(name string) (string, error) {
			if name == "smith" || name == "kitty" {
				return "/usr/bin/" + name, nil
			}
			return "", errors.New("not found")
		},
		start: func(argv []string) error { started = append(started, argv); return nil },
		run: func(_ context.Context, argv []string) (string, error) {
			ran = append(ran, argv)
			return said, nil
		},
		env:    func(string) string { return "" },
		runDir: client.RunDir,
		agreed: map[string]bool{},
	}
	pick := &chosen{}
	UseFileDialogs(a.actions, pick)
	dir := filepath.Join(t.TempDir(), "my project's code")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	asked := func() int {
		a.mu.Lock()
		defer a.mu.Unlock()
		return len(a.asked)
	}
	last := func() string {
		a.mu.Lock()
		defer a.mu.Unlock()
		q := a.asked[len(a.asked)-1]
		return q.Title + " | " + q.Message + " | " + q.Accept
	}

	bind := func(folder, project string) {
		t.Helper()
		f, err := bindings.Load(bindings.DefaultPath())
		if err != nil {
			t.Fatal(err)
		}
		f.Set(folder, project, "")
		if err := f.Save(bindings.DefaultPath()); err != nil {
			t.Fatal(err)
		}
	}
	const smith = "/usr/bin/smith --remote local "

	// What is no name is refused before a dialog opens.
	pick.folder = dir
	for name, in := range map[string]FolderSandboxInput{
		"a project that is a flag": {Project: "--yes"},
		"a name with a blank":      {Project: "storefront", Name: "a b"},
	} {
		if _, err := a.actions.UpFromFolder(in); err == nil || len(pick.asked) != 0 || asked() != 0 {
			t.Fatalf("%s = %v, dialogs %v, asked %d", name, err, pick.asked, asked())
		}
	}
	// A dialog the person closed starts nothing and asks nothing; so does
	// an answer of the dialog that is no folder of the device.
	pick.folder = ""
	if out, err := a.actions.UpFromFolder(FolderSandboxInput{}); err != nil || out.Started || asked() != 0 || len(started) != 0 {
		t.Fatalf("a closed folder dialog = %+v, %v", out, err)
	}
	for _, none := range []string{".", filepath.Join(dir, "missing")} {
		pick.folder = none
		if _, err := a.actions.UpFromFolder(FolderSandboxInput{}); problem(t, err).Category != "invalid_input" || asked() != 0 || len(started) != 0 {
			t.Fatalf("a folder that is none (%s) = %v", none, err)
		}
	}
	pick.folder = dir
	// A project is expected and the folder is bound to none: `smith up
	// --project` would copy no folder at all, so nothing is started.
	if _, err := a.actions.UpFromFolder(FolderSandboxInput{Project: "storefront"}); problem(t, err).Category != "precondition_failed" ||
		!has(problem(t, err).Message, "is not bound to the project storefront") || asked() != 0 || len(started) != 0 {
		t.Fatalf("a folder that is not bound to the expected project = %v", err)
	}
	// A folder bound to no project: the question says what the command
	// does first.
	a.answer = false
	if out, err := a.actions.UpFromFolder(FolderSandboxInput{Name: "web-1"}); err != nil || out.Started || len(started) != 0 || asked() != 1 {
		t.Fatalf("a declined sandbox from a folder = %+v, %v", out, err)
	}
	if q := last(); !has(q, "Make a sandbox from my project's code?", "`"+smith+"up web-1` is started in kitty, in the folder "+dir, "The folder is bound to no project", "`smith init`",
		"every git checkout under that folder", "into a new sandbox on this host", "uncommitted changes and untracked files", "before files that look like credentials go", "Open the terminal") {
		t.Fatalf("the question = %s", q)
	}
	// Bound to a project: that project is named, and no --project goes to
	// the command, with which it would copy nothing.
	bind(dir, "storefront")
	a.answer = true
	out, err := a.actions.UpFromFolder(FolderSandboxInput{Project: "storefront", Name: "web-1"})
	if err != nil || !out.Started || out.Folder != dir || out.Command != smith+"up web-1" || len(started) != 1 {
		t.Fatalf("a sandbox from a folder = %+v, %v", out, err)
	}
	if q := last(); !has(q, "a new sandbox of the project storefront, which the folder is bound to,") || strings.Contains(q, "--project") || strings.Contains(q, "bound to no project") {
		t.Fatalf("the question for a bound folder = %s", q)
	}
	// The terminal is handed one plain word, the path of a script of the
	// application's own in a directory nobody else reads: the folder's
	// name, which has a quote and blanks in it, travels in no argument.
	if len(started[0]) != 3 || started[0][0] != "/usr/bin/kitty" || started[0][1] != "/bin/sh" || !plainWord.MatchString(started[0][2]) {
		t.Fatalf("started %q", started[0])
	}
	script := started[0][2]
	if !strings.HasPrefix(script, filepath.Join(os.Getenv("XDG_RUNTIME_DIR"), "smith-app", "scripts")+"/") {
		t.Fatalf("the script is not in the application's own directory: %s", script)
	}
	body, err := os.ReadFile(script)
	if err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(filepath.Dir(script)); err != nil || info.Mode().Perm() != 0o700 {
		t.Fatalf("the directory of the script = %v, %v", info, err)
	}
	for _, line := range []string{"rm -rf -- '" + filepath.Dir(script) + "'\n", "unset SMITH_PROJECT\n", `cd -- '` + strings.ReplaceAll(dir, "'", `'\''`) + `' || exit 1` + "\n",
		"exec '/usr/bin/smith' '--remote' 'local' 'up' 'web-1'\n"} {
		if !strings.Contains(string(body), line) {
			t.Fatalf("the script lacks %q:\n%s", line, body)
		}
	}
	// Run for real with something harmless: the command lands in the
	// folder without the variable, and the script is gone afterwards.
	t.Setenv("SMITH_PROJECT", "elsewhere")
	probe, err := a.actions.openers.script(dir, []string{"/bin/sh", "-c", `pwd; echo "project=[$SMITH_PROJECT]"`})
	if err != nil {
		t.Fatal(err)
	}
	if got, err := runToEnd(context.Background(), []string{"/bin/sh", probe}); err != nil || !has(got, dir+"\n", "project=[]") {
		t.Fatalf("a script in the folder printed %q, %v", got, err)
	}
	if _, err := os.Stat(filepath.Dir(probe)); !os.IsNotExist(err) {
		t.Fatalf("the script stayed behind: %v", err)
	}
	if got, err := runToEnd(context.Background(), inFolder(dir, []string{"/bin/sh", "-c", `pwd; echo "project=[$SMITH_PROJECT]"`})); err != nil || !has(got, dir+"\n", "project=[]") {
		t.Fatalf("a command in the folder printed %q, %v", got, err)
	}
	// The folder is bound to another project than the one expected.
	n := asked()
	if _, err := a.actions.UpFromFolder(FolderSandboxInput{Project: "billing"}); problem(t, err).Category != "precondition_failed" || asked() != n || len(started) != 1 {
		t.Fatalf("a folder bound to another project = %v", err)
	}
	// A folder below a bound one: `smith up` there copies the bound
	// folder, not the chosen one, so it is not started from here.
	below := filepath.Join(dir, "docs")
	if err := os.Mkdir(below, 0o700); err != nil {
		t.Fatal(err)
	}
	pick.folder = below
	_, err = a.actions.UpFromFolder(FolderSandboxInput{})
	if p := problem(t, err); p.Category != "precondition_failed" || !has(p.Message, below+" lies in "+dir, "bound to the project storefront", "copies every git checkout under "+dir) ||
		!has(p.Remediation, "choose "+dir+" itself") || asked() != n || len(started) != 1 {
		t.Fatalf("a folder below a bound one = %v", err)
	}
	pick.folder = dir
	// The binding changes while the question is open: what would be
	// copied is no longer what the question said.
	a.during = func() { bind(dir, "billing") }
	_, err = a.actions.UpFromFolder(FolderSandboxInput{})
	a.during = nil
	if p := problem(t, err); p.Category != "conflict" || !has(p.Message, "the binding of the folder changed while the question was open") || len(started) != 1 {
		t.Fatalf("a binding that changed under the question = %v", err)
	}
	bind(dir, "storefront")
	// The same folder is not started twice in a row.
	a.actions.openers.pause = time.Minute
	if _, err := a.actions.UpFromFolder(FolderSandboxInput{}); problem(t, err).Category != "conflict" || len(started) != 1 {
		t.Fatalf("a second start right after the first = %v, started %d", err, len(started))
	}
	a.actions.openers.pause = 0

	// A binding: the folder from the dialog, the question, the command.
	n = asked()
	if _, err := a.actions.BindFolder("nobody"); problem(t, err).Category != "not_found" || asked() != n {
		t.Fatalf("a binding to a project that is not here = %v", err)
	}
	if _, err := NewProjects(a.core, nil).Add("billing"); err != nil {
		t.Fatal(err)
	}
	said = "bound " + dir + " to billing\n"
	bound, err := a.actions.BindFolder("billing")
	if err != nil || !bound.Done || !has(bound.Output, "bound ") || asked() != n+1 {
		t.Fatalf("binding = %+v, %v", bound, err)
	}
	if !slices.Equal(ran[0], []string{"/usr/bin/smith", "--remote", "local", "--non-interactive", "project", "use", "--dir=" + dir, "billing"}) {
		t.Fatalf("ran %q", ran[0])
	}
	// The question names the file it is written to as it is on this
	// device, the binding it replaces, and what a later `smith up` copies.
	if q := last(); !has(q, "Bind my project's code to the project billing?", "records in "+bindings.DefaultPath(), dir, "The folder is bound to the project storefront now; that binding is replaced",
		"a later `smith up` in the folder or anywhere below it copies every git checkout under "+dir, "Nothing is written into the folder", "Bind the folder") {
		t.Fatalf("the question = %s", q)
	}
	pick.folder = below
	if _, err = a.actions.BindFolder("billing"); err != nil || !has(last(), "The folder lies in "+dir+", which is bound to the project storefront; the new binding takes its place for this folder and below") {
		t.Fatalf("the binding of a folder below a bound one = %v, %s", err, last())
	}
	pick.folder = dir
	a.answer = false
	ranBefore := len(ran)
	if bound, err = a.actions.BindFolder("storefront"); err != nil || bound.Done || len(ran) != ranBefore {
		t.Fatalf("a declined binding = %+v, %v", bound, err)
	}
	a.answer = true

	// A fetch is for a sandbox this device made from a folder, by the
	// sandbox's id: another has nothing to fetch into, also when it has
	// the name of a recorded one, and nobody is asked.
	d, err := NewFleet(a.core).Inspect("app")
	if err != nil {
		t.Fatal(err)
	}
	if err := localrepo.Update(localrepo.DefaultStatePath(), func(st *localrepo.State) error {
		if st.Sandboxes == nil {
			st.Sandboxes = map[string]*localrepo.Record{}
		}
		st.Sandboxes[d.ID] = &localrepo.Record{SandboxID: d.ID, Sandbox: "app", Repos: []localrepo.Repo{{Name: "storefront", Dir: dir}},
			Folders: []localrepo.Folder{{Name: "notes", Dir: "/home/alice/notes"}}}
		st.Sandboxes["an-earlier-sandbox"] = &localrepo.Record{SandboxID: "an-earlier-sandbox", Sandbox: "plain"}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	n = asked()
	ranBefore = len(ran)
	if _, err := a.run(ActionFetch, "plain", ""); problem(t, err).Category != "precondition_failed" || !has(problem(t, err).Message, "was not made from a folder of this device") || asked() != n {
		t.Fatalf("a fetch of a sandbox that came from no folder = %v", err)
	}
	a.answer = false
	res, err := a.run(ActionFetch, "app", "")
	if err != nil || !res.Cancelled || len(ran) != ranBefore || asked() != n+1 {
		t.Fatalf("a declined fetch = %+v, %v", res, err)
	}
	// The question names where the work lands, from the record, and all
	// that the command does there.
	if q := last(); !has(q, "Fetch the work of app to this device?", "`"+smith+"--non-interactive fetch app`", "In the checkout "+dir+" every branch of the sandbox is fetched into refs/remotes/smith-app/",
		"a ref there that the sandbox no longer has is deleted", "no branch of yours moves", "The folder without git /home/alice/notes is written next to itself, as /home/alice/notes.smith-app, which is replaced",
		"written by an agent", "started without its agent for the fetch", "one that is paused is unpaused and paused again", "Fetch") {
		t.Fatalf("the question = %s", q)
	}
	a.answer = true
	said = "storefront: fetched 2 branches into refs/remotes/smith-app/\n\nuncommitted changes stay in the sandbox: storefront\n"
	res, err = a.run(ActionFetch, "app", "")
	if err != nil || res.Message != "fetched the work of app" || len(res.Notes) != 2 || !has(res.Notes[0], "refs/remotes/smith-app/") || !has(res.Notes[1], "uncommitted changes stay") {
		t.Fatalf("fetch = %+v, %v", res, err)
	}
	if !slices.Equal(ran[len(ran)-1], []string{"/usr/bin/smith", "--remote", "local", "--non-interactive", "fetch", "app"}) {
		t.Fatalf("ran %q", ran[len(ran)-1])
	}
	// The name is given to another sandbox while the question is open:
	// nothing is fetched into the checkouts of the first.
	s := openSession(t, a.h)
	ranBefore = len(ran)
	a.during = func() { swapSandbox(t, s, "app") }
	_, err = a.run(ActionFetch, "app", "")
	a.during = nil
	if problem(t, err).Category != "conflict" || len(ran) != ranBefore {
		t.Fatalf("a fetch of a name that changed hands = %v, ran %d", err, len(ran)-ranBefore)
	}
}

// TestTheTerminalIsThePersonsOwn: the launcher of the desktop comes first,
// then TERMINAL, then the first emulator that is installed, each with what
// it wants before the command; and a name that is no name never reaches a
// command.
func TestTheTerminalIsThePersonsOwn(t *testing.T) {
	old := hostOS()
	t.Cleanup(func() { setHostOS(old) })
	setHostOS("linux")
	have := map[string]bool{}
	env := ""
	o := &openers{
		look: func(name string) (string, error) {
			if have[name] {
				return "/bin/" + filepath.Base(name), nil
			}
			return "", errors.New("not found")
		},
		env: func(string) string { return env },
	}
	command := []string{"/usr/bin/smith", "--remote", "devbox", "attach", "--no-resume", "app"}
	pick := func() string {
		argv, _, err := o.terminalCommand(command)
		if err != nil {
			return "none: " + problemOf(err).Message
		}
		return strings.Join(argv, " ")
	}
	const tail = " /usr/bin/smith --remote devbox attach --no-resume app"
	if got := pick(); !strings.HasPrefix(got, "none: no terminal emulator") {
		t.Fatalf("nothing installed = %s", got)
	}
	have["xterm"], have["gnome-terminal"], have["wezterm"] = true, true, true
	if got := pick(); got != "/bin/wezterm start --"+tail {
		t.Fatalf("the first installed = %s", got)
	}
	// TERMINAL names the person's emulator. One the table knows gets what
	// it wants before the command; any other the usual -e.
	have["foot"], have["st"] = true, true
	env = "gnome-terminal"
	if got := pick(); got != "/bin/gnome-terminal --"+tail {
		t.Fatalf("TERMINAL, an emulator of the table = %s", got)
	}
	env = "/usr/local/bin/st"
	have["/usr/local/bin/st"] = true
	if got := pick(); got != "/bin/st -e"+tail {
		t.Fatalf("TERMINAL, an emulator the table does not know = %s", got)
	}
	// A TERMINAL with arguments in it is not a program to look for.
	env = "foot --server"
	if got := pick(); got != "/bin/foot"+tail {
		t.Fatalf("a TERMINAL with arguments = %s", got)
	}
	have["xdg-terminal-exec"] = true
	if got := pick(); got != "/bin/xdg-terminal-exec"+tail {
		t.Fatalf("the desktop's launcher = %s", got)
	}
	// On macOS the command is a line for Terminal's shell, quoted twice.
	setHostOS("darwin")
	argv, name, err := o.terminalCommand([]string{"/Applications/Smith's/smith", "--remote", "local", "attach", "app"})
	if err != nil || name != "Terminal" || argv[0] != "/usr/bin/osascript" ||
		argv[2] != `tell application "Terminal" to do script "'/Applications/Smith'\\''s/smith' '--remote' 'local' 'attach' 'app'"` {
		t.Fatalf("macOS = %q, %s, %v", argv, name, err)
	}
	setHostOS("windows")
	if _, _, err := o.terminalCommand(command); problemOf(err).Category != "unsupported" {
		t.Fatalf("Windows without Windows Terminal = %v", err)
	}

	for _, bad := range []string{"-rf", "--config=/tmp/x", "a b", "a;b", "$(x)", "App", ""} {
		if _, err := smithCommand("/usr/bin/smith", "", "", bad, "attach"); err == nil {
			t.Errorf("%q was made the sandbox of a command", bad)
		}
		if _, err := smithCommand("/usr/bin/smith", "", bad, "app", "attach"); err == nil && bad != "" {
			t.Errorf("%q was made the remote of a command", bad)
		}
	}
	if argv, err := smithCommand("/usr/bin/smith", "/etc/smith/c.yaml", "devbox", "app", "attach"); err != nil || strings.Join(argv, " ") != "/usr/bin/smith --config /etc/smith/c.yaml --remote devbox attach app" {
		t.Fatalf("the command with a configuration file = %v, %v", argv, err)
	}
	if argv, err := smithCommand("/usr/bin/smith", "", "", "app", "attach", "--no-resume"); err != nil || strings.Join(argv, " ") != "/usr/bin/smith --remote local attach --no-resume app" {
		t.Fatalf("the command = %v, %v", argv, err)
	}
}

// swapSandbox stops and deletes the sandbox of a name and creates another
// under the same name, as happens while a question about the first is
// open.
func swapSandbox(t *testing.T, s *client.Session, name string) {
	t.Helper()
	ctx := context.Background()
	d, err := client.InspectSandbox(ctx, s, name, false)
	if err != nil {
		t.Error(err)
		return
	}
	adapter := "fake"
	if d.Agent != nil && d.Agent.Adapter != "" {
		adapter = d.Agent.Adapter
	}
	key := name + ":" + d.Sandbox.ID
	if strings.EqualFold(d.Sandbox.ObservedRuntimeState, "RUNNING") {
		if err := s.Scoped(key+":stop").Call(ctx, controlapi.MethodSandboxStop, controlapi.NameParams{Name: name}, nil, nil, time.Minute); err != nil {
			t.Error(err)
		}
	}
	if _, err := client.Destroy(ctx, s.Scoped(key+":purge"), name, true, d.Sandbox.ID, nil); err != nil {
		t.Error(err)
	}
	params := map[string]any{"name": name, "adapter": adapter}
	if d.Sandbox.Project != "" {
		params["project"] = d.Sandbox.Project
	}
	if err := s.Scoped(key+":again").Call(ctx, controlapi.MethodSandboxCreate, params, nil, nil, time.Minute); err != nil {
		t.Error(err)
	}
}

func openSession(t *testing.T, h *daemontest.Harness) *client.Session {
	t.Helper()
	s, err := client.Open(context.Background(), client.Target{ConfigPath: h.ConfigPath})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	return s
}

// TestDisconnectIsAskedAbout: dropping the live connections of a sandbox
// throws out whoever is in it, so it is asked about outside the page, with
// the sandbox named as the daemon knows it.
func TestDisconnectIsAskedAbout(t *testing.T) {
	a := newActionHarness(t)
	createSandbox(t, a.h, "app")
	a.must(ActionStart)
	asked := func() []Confirmation {
		a.mu.Lock()
		defer a.mu.Unlock()
		return append([]Confirmation{}, a.asked...)
	}
	if _, err := a.run(ActionDisconnect, "nobody", ""); err == nil || len(asked()) != 0 {
		t.Fatalf("a sandbox that does not exist = %v, asked %d", err, len(asked()))
	}
	a.answer = false
	res, err := a.run(ActionDisconnect, "app", "")
	if err != nil || !res.Cancelled || len(asked()) != 1 || a.h.Disconnects() != 0 {
		t.Fatalf("a declined disconnect = %+v, %v, asked %d, dropped %d", res, err, len(asked()), a.h.Disconnects())
	}
	if q := asked()[0]; !has(q.Title+" | "+q.Message+" | "+q.Accept, "Close every live connection to app?", "this host", "those of other devices too", "keep running", "Close the connections") {
		t.Fatalf("the question = %+v", q)
	}
	a.answer = true
	if res, err = a.run(ActionDisconnect, "app", ""); err != nil || res.Cancelled || res.Message != "dropped the live connections of app" || a.runtime() != "RUNNING" || a.h.Disconnects() != 1 {
		t.Fatalf("disconnect = %+v, %v, runtime %s, dropped %d", res, err, a.runtime(), a.h.Disconnects())
	}
	// The name is given to another sandbox while the question is open: the
	// answer was about the first one, and nothing of the second is dropped.
	createSandbox(t, a.h, "other")
	if _, err := a.run(ActionStart, "other", ""); err != nil {
		t.Fatal(err)
	}
	s := openSession(t, a.h)
	a.during = func() { swapSandbox(t, s, "other") }
	if _, err := a.run(ActionDisconnect, "other", ""); problem(t, err).Category != "conflict" || !has(problem(t, err).Message, "no longer the sandbox this question was asked about") || a.h.Disconnects() != 1 {
		t.Fatalf("a disconnect of a name that changed hands = %v, dropped %d", err, a.h.Disconnects())
	}
	a.during = nil
	if _, err := NewActions(a.core, nil).Run(ActionRequest{Kind: ActionDisconnect, Sandbox: "app"}); problem(t, err).Category != "precondition_failed" {
		t.Fatalf("a disconnect nobody confirmed = %v", err)
	}
}
