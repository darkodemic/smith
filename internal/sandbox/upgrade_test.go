package sandbox

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/darkodemic/smith/internal/agent"
	fakeagent "github.com/darkodemic/smith/internal/agent/fake"
	"github.com/darkodemic/smith/internal/backend"
	"github.com/darkodemic/smith/internal/backend/fake"
	"github.com/darkodemic/smith/internal/ops"
)

// checkOf returns one preflight check by name.
func checkOf(t *testing.T, r *UpgradeReport, name string) UpgradeCheck {
	t.Helper()
	for _, c := range r.Checks {
		if c.Name == name {
			return c
		}
	}
	t.Fatalf("check %q is missing from %+v", name, r.Checks)
	return UpgradeCheck{}
}

// stepOf returns one applied step by name.
func stepOf(t *testing.T, r *UpgradeReport, name string) UpgradeStep {
	t.Helper()
	for _, st := range r.Steps {
		if st.Name == name {
			return st
		}
	}
	t.Fatalf("step %q is missing from %+v", name, r.Steps)
	return UpgradeStep{}
}

func TestUpgradePreflightReportsWithoutTouchingTheSandbox(t *testing.T) {
	h := newHarness(t)
	h.create("one")
	info := h.start("one", false)
	before := info.Agent.NativeSessionID
	h.be.AddImage("smith/interactive:next", "sha256:next")

	report, err := h.svc.UpgradePlan(h.ctx, "one", UpgradeOptions{Image: "smith/interactive:next"})
	if err != nil {
		t.Fatal(err)
	}
	if !report.Ready || report.Applied {
		t.Fatalf("a preflight must be ready and must not apply: %+v", report)
	}
	if !report.Changed || report.ToDigest != "sha256:next" {
		t.Fatalf("the target digest was not resolved: %+v", report)
	}
	if report.ConversationBefore != before {
		t.Fatalf("conversation %q was not recorded, got %q", before, report.ConversationBefore)
	}
	for _, name := range []string{"state", "image", "backup", "agent"} {
		if c := checkOf(t, report, name); c.Status == UpgradeFail {
			t.Fatalf("check %s failed unexpectedly: %+v", name, c)
		}
	}
	// Nothing moved: the sandbox still runs on the old digest.
	fresh, err := h.svc.Inspect(h.ctx, "one")
	if err != nil {
		t.Fatal(err)
	}
	if fresh.Sandbox.ObservedRuntimeState != string(RuntimeRunning) {
		t.Fatalf("the preflight changed the runtime state: %s", fresh.Sandbox.ObservedRuntimeState)
	}
	sess, err := h.st.GetSandbox(h.ctx, info.Sandbox.ID)
	if err != nil {
		t.Fatal(err)
	}
	if sess.ImageDigest != "sha256:img" {
		t.Fatalf("the preflight re-pinned the sandbox: %s", sess.ImageDigest)
	}
}

func TestUpgradeRefusesWhenTheTargetImageIsMissing(t *testing.T) {
	h := newHarness(t)
	h.create("one")
	h.start("one", false)

	report, err := h.svc.UpgradePlan(h.ctx, "one", UpgradeOptions{Image: "smith/interactive:nope"})
	if err != nil {
		t.Fatal(err)
	}
	if report.Ready {
		t.Fatalf("an unresolvable image must not be ready: %+v", report)
	}
	if c := checkOf(t, report, "image"); c.Status != UpgradeFail || c.Remediation == "" {
		t.Fatalf("the image check must fail with a remediation: %+v", c)
	}
	// The apply path refuses before it stops anything.
	if _, err := h.svc.Upgrade(h.ctx, h.oc(), "one", UpgradeOptions{Image: "smith/interactive:nope"}); err == nil {
		t.Fatal("an upgrade to a missing image must be refused")
	} else if ops.CategoryOf(err) != ops.CategoryPrecondition {
		t.Fatalf("category = %v, want precondition: %v", ops.CategoryOf(err), err)
	}
	fresh, _ := h.svc.Inspect(h.ctx, "one")
	if fresh.Sandbox.ObservedRuntimeState != string(RuntimeRunning) {
		t.Fatalf("the refused upgrade stopped the sandbox: %s", fresh.Sandbox.ObservedRuntimeState)
	}
}

func TestUpgradeRefusesAPausedSandbox(t *testing.T) {
	h := newHarness(t)
	h.create("one")
	h.start("one", false)
	if _, err := h.svc.Pause(h.ctx, h.oc(), "one"); err != nil {
		t.Fatal(err)
	}
	h.be.AddImage("smith/interactive:next", "sha256:next")

	report, err := h.svc.UpgradePlan(h.ctx, "one", UpgradeOptions{Image: "smith/interactive:next"})
	if err != nil {
		t.Fatal(err)
	}
	if report.Ready {
		t.Fatalf("a paused sandbox must not be upgradable: %+v", report)
	}
	if c := checkOf(t, report, "state"); c.Status != UpgradeFail || !strings.Contains(c.Remediation, "unpause") {
		t.Fatalf("the state check must point at unpause: %+v", c)
	}
}

func TestUpgradeBacksUpRepointsAndKeepsTheConversation(t *testing.T) {
	h := newHarness(t)
	h.create("one")
	info := h.start("one", false)
	before := info.Agent.NativeSessionID
	h.be.AddImage("smith/interactive:next", "sha256:next")

	report, err := h.svc.Upgrade(h.ctx, h.oc(), "one", UpgradeOptions{Image: "smith/interactive:next"})
	if err != nil {
		t.Fatal(err)
	}
	if !report.Applied || report.RolledBack || report.Failure != "" {
		t.Fatalf("the upgrade did not hold: %+v", report)
	}
	if !report.Resumed || report.Conversation != before {
		t.Fatalf("conversation %q was not continued: %+v", before, report)
	}
	for _, name := range []string{"stop", "backup", "repoint", "start", "smoke-resume"} {
		if st := stepOf(t, report, name); st.Status != StepDone {
			t.Fatalf("step %s = %s (%s)", name, st.Status, st.Detail)
		}
	}
	// The backup is a real file under the state directory and nothing else.
	if report.BackupPath == "" {
		t.Fatal("no backup path was reported")
	}
	if !strings.HasPrefix(report.BackupPath, filepath.Join(h.cfg.Runtime.StateDir, "backups")) {
		t.Fatalf("the backup was written outside the state directory: %s", report.BackupPath)
	}
	st, err := os.Stat(report.BackupPath)
	if err != nil {
		t.Fatal(err)
	}
	if st.Size() == 0 {
		t.Fatal("the backup is empty")
	}
	if mode := st.Mode().Perm(); mode != 0o600 {
		t.Fatalf("backup mode = %o, want 600", mode)
	}
	if _, err := os.Stat(report.BackupPath + ".partial"); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("the partial backup file was left behind")
	}
	// The sandbox is pinned to the new image and still running.
	sess, err := h.st.GetSandbox(h.ctx, info.Sandbox.ID)
	if err != nil {
		t.Fatal(err)
	}
	if sess.ImageRef != "smith/interactive:next" || sess.ImageDigest != "sha256:next" {
		t.Fatalf("the sandbox was not re-pinned: %s %s", sess.ImageRef, sess.ImageDigest)
	}
	if RuntimeState(sess.ObservedRuntimeState) != RuntimeRunning {
		t.Fatalf("the sandbox did not come back: %s", sess.ObservedRuntimeState)
	}
}

func TestUpgradeRollsBackWhenTheNewImageDoesNotStart(t *testing.T) {
	h := newHarness(t)
	h.create("one")
	info := h.start("one", false)
	before := info.Agent.NativeSessionID
	h.be.AddImage("smith/interactive:broken", "sha256:broken")
	// The first provision after the stop is the one on the new image.
	h.be.FailNext("Provision", ops.New(ops.CategoryBackend, "the new image cannot be provisioned"))

	report, err := h.svc.Upgrade(h.ctx, h.oc(), "one", UpgradeOptions{Image: "smith/interactive:broken"})
	if err != nil {
		t.Fatal(err)
	}
	if !report.RolledBack || report.Failure == "" {
		t.Fatalf("a failed start must roll back: %+v", report)
	}
	if st := stepOf(t, report, "start"); st.Status != StepFailed {
		t.Fatalf("the start step must be failed: %+v", st)
	}
	if st := stepOf(t, report, "rollback"); st.Status != StepDone {
		t.Fatalf("the rollback did not finish: %+v", st)
	}
	sess, err := h.st.GetSandbox(h.ctx, info.Sandbox.ID)
	if err != nil {
		t.Fatal(err)
	}
	if sess.ImageRef == "smith/interactive:broken" || sess.ImageDigest != "sha256:img" {
		t.Fatalf("the previous pin was not restored: %s %s", sess.ImageRef, sess.ImageDigest)
	}
	if RuntimeState(sess.ObservedRuntimeState) != RuntimeRunning {
		t.Fatalf("the sandbox was left down after a failed upgrade: %s", sess.ObservedRuntimeState)
	}
	binding, err := h.st.GetAgentBinding(h.ctx, info.Sandbox.ID)
	if err != nil {
		t.Fatal(err)
	}
	if binding.NativeSessionID != before {
		t.Fatalf("the rollback started a new conversation %q instead of %q", binding.NativeSessionID, before)
	}
}

func TestUpgradeLeavesAStoppedSandboxStopped(t *testing.T) {
	h := newHarness(t)
	h.create("one")
	info := h.start("one", false)
	h.stop("one")
	h.be.AddImage("smith/interactive:next", "sha256:next")

	report, err := h.svc.Upgrade(h.ctx, h.oc(), "one", UpgradeOptions{Image: "smith/interactive:next"})
	if err != nil {
		t.Fatal(err)
	}
	if report.WasRunning {
		t.Fatalf("the sandbox was stopped before the upgrade: %+v", report)
	}
	if st := stepOf(t, report, "stop"); st.Status != StepSkipped {
		t.Fatalf("a stopped sandbox must not be stopped again: %+v", st)
	}
	if st := stepOf(t, report, "restore-state"); st.Status != StepDone {
		t.Fatalf("the sandbox was not returned to its stopped state: %+v", st)
	}
	if !report.Resumed {
		t.Fatalf("the smoke check did not pass: %+v", report)
	}
	sess, err := h.st.GetSandbox(h.ctx, info.Sandbox.ID)
	if err != nil {
		t.Fatal(err)
	}
	if RuntimeState(sess.ObservedRuntimeState) != RuntimeStopped {
		t.Fatalf("state = %s, want STOPPED", sess.ObservedRuntimeState)
	}
	if sess.ImageDigest != "sha256:next" {
		t.Fatalf("the sandbox was not re-pinned: %s", sess.ImageDigest)
	}
}

func TestUpgradeWithoutBackupSkipsTheExport(t *testing.T) {
	h := newHarness(t)
	h.create("one")
	h.start("one", false)
	h.be.AddImage("smith/interactive:next", "sha256:next")

	report, err := h.svc.Upgrade(h.ctx, h.oc(), "one", UpgradeOptions{Image: "smith/interactive:next", NoBackup: true})
	if err != nil {
		t.Fatal(err)
	}
	if st := stepOf(t, report, "backup"); st.Status != StepSkipped {
		t.Fatalf("--no-backup must skip the export: %+v", st)
	}
	if report.BackupPath != "" {
		t.Fatalf("a backup was written anyway: %s", report.BackupPath)
	}
	if c := checkOf(t, report, "backup"); c.Status != UpgradeWarn {
		t.Fatalf("skipping the backup must warn: %+v", c)
	}
}

func TestUpgradeBackupsOfTheSameSecondDoNotCollide(t *testing.T) {
	h := newHarness(t)
	h.create("one")
	h.start("one", false)
	h.be.AddImage("smith/interactive:next", "sha256:next")
	h.be.AddImage("smith/interactive:later", "sha256:later")

	first, err := h.svc.Upgrade(h.ctx, h.oc(), "one", UpgradeOptions{Image: "smith/interactive:next"})
	if err != nil {
		t.Fatal(err)
	}
	second, err := h.svc.Upgrade(h.ctx, h.oc(), "one", UpgradeOptions{Image: "smith/interactive:later"})
	if err != nil {
		t.Fatal(err)
	}
	if first.BackupPath == second.BackupPath {
		t.Fatalf("both upgrades wrote the same backup file: %s", first.BackupPath)
	}
	for _, p := range []string{first.BackupPath, second.BackupPath} {
		if st, err := os.Stat(p); err != nil || st.Size() == 0 {
			t.Fatalf("backup %s is missing or empty: %v", p, err)
		}
	}
}

func TestUpgradeReportsAFailedBackupAsRecoverable(t *testing.T) {
	h := newHarness(t)
	h.create("one")
	h.start("one", false)
	h.be.AddImage("smith/interactive:next", "sha256:next")
	// A file where the backup directory belongs makes the export impossible.
	if err := os.MkdirAll(h.cfg.Runtime.StateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(h.cfg.Runtime.StateDir, "backups"), []byte("not a directory"), 0o600); err != nil {
		t.Fatal(err)
	}

	report, err := h.svc.UpgradePlan(h.ctx, "one", UpgradeOptions{Image: "smith/interactive:next"})
	if err != nil {
		t.Fatal(err)
	}
	if report.Ready {
		t.Fatalf("an unusable backup directory must fail the preflight: %+v", report)
	}
	if _, err := h.svc.Upgrade(h.ctx, h.oc(), "one", UpgradeOptions{Image: "smith/interactive:next"}); err == nil {
		t.Fatal("the upgrade must be refused")
	}
	// The refusal happens in the preflight, so the sandbox never moved.
	info, err := h.svc.Inspect(h.ctx, "one")
	if err != nil {
		t.Fatal(err)
	}
	if info.Sandbox.ObservedRuntimeState != string(RuntimeRunning) {
		t.Fatalf("the sandbox was disturbed: %s", info.Sandbox.ObservedRuntimeState)
	}
}

func TestUpgradeSmokeCheckFailsWhenTheAgentDiesAfterStart(t *testing.T) {
	h := newHarness(t)
	h.create("one")
	h.start("one", false)
	h.be.AddImage("smith/interactive:next", "sha256:next")
	// The resume on the new image starts an agent that exits at once. The
	// store says RUNNING right after start; only an observation notices.
	h.afterAgentStart = func(_ *fake.Runtime, p *proc) { p.running, p.exit = false, 1 }

	report, err := h.svc.Upgrade(h.ctx, h.oc(), "one", UpgradeOptions{Image: "smith/interactive:next"})
	if err != nil {
		t.Fatal(err)
	}
	if report.Resumed || report.Failure == "" {
		t.Fatalf("a dead agent must fail the smoke check: %+v", report)
	}
	if st := stepOf(t, report, "smoke-resume"); st.Status != StepFailed || !strings.Contains(st.Detail, "STOPPED") {
		t.Fatalf("smoke step = %+v", st)
	}
	if report.RolledBack {
		t.Fatal("a smoke failure is reported, not rolled back: the operator decides")
	}
}

func TestUpgradeRollbackOnAStoppedSandboxLeavesItStopped(t *testing.T) {
	h := newHarness(t)
	h.create("one")
	info := h.start("one", false)
	h.stop("one")
	h.be.AddImage("smith/interactive:broken", "sha256:broken")
	h.be.FailNext("Provision", ops.New(ops.CategoryBackend, "the new image cannot be provisioned"))

	report, err := h.svc.Upgrade(h.ctx, h.oc(), "one", UpgradeOptions{Image: "smith/interactive:broken"})
	if err != nil {
		t.Fatal(err)
	}
	if !report.RolledBack || report.WasRunning {
		t.Fatalf("report = %+v", report)
	}
	sess, err := h.st.GetSandbox(h.ctx, info.Sandbox.ID)
	if err != nil {
		t.Fatal(err)
	}
	if RuntimeState(sess.ObservedRuntimeState) != RuntimeStopped {
		t.Fatalf("a sandbox that was stopped before must be stopped after the rollback, got %s", sess.ObservedRuntimeState)
	}
	if sess.ImageDigest != "sha256:img" {
		t.Fatalf("pin not restored: %s", sess.ImageDigest)
	}
	if report.Info == nil || report.Info.Sandbox.ObservedRuntimeState != string(RuntimeStopped) {
		t.Fatalf("the report must carry the real state: %+v", report.Info)
	}
	if st := stepOf(t, report, "rollback"); st.Status != StepDone || !strings.Contains(st.Detail, "stopped again") {
		t.Fatalf("rollback step = %+v", st)
	}
}

// TestUpgradePreflightChecksTheCurrentImageForTheBackup: the backup exports
// the volumes through a helper on the sandbox's current image and a rollback
// starts it again, so a current image that is gone must fail the preflight,
// not the apply, with a message naming what is missing.
func TestUpgradePreflightChecksTheCurrentImageForTheBackup(t *testing.T) {
	h := newHarness(t)
	h.create("one")
	h.start("one", false)
	h.be.AddImage("smith/interactive:next", "sha256:next")

	report, err := h.svc.UpgradePlan(h.ctx, "one", UpgradeOptions{Image: "smith/interactive:next"})
	if err != nil {
		t.Fatal(err)
	}
	if c := checkOf(t, report, "current-image"); c.Status != UpgradeOK {
		t.Fatalf("a present current image must pass: %+v", c)
	}

	// The pinned image disappears from the backend.
	sess, _ := h.st.GetSandboxByName(h.ctx, "one")
	h.be.RemoveImage(sess.ImageDigest)
	report, err = h.svc.UpgradePlan(h.ctx, "one", UpgradeOptions{Image: "smith/interactive:next"})
	if err != nil {
		t.Fatal(err)
	}
	if report.Ready {
		t.Fatalf("a missing current image must not be ready: %+v", report)
	}
	c := checkOf(t, report, "current-image")
	if c.Status != UpgradeFail || !strings.Contains(c.Detail, "is not present") || !strings.Contains(c.Remediation, "--no-backup") {
		t.Fatalf("current-image = %+v", c)
	}
	// The target image check is unaffected.
	if c := checkOf(t, report, "image"); c.Status != UpgradeOK {
		t.Fatalf("target image = %+v", c)
	}
}

// TestListMarksASandboxOnAnOlderImage covers the mark `smith list` shows
// after an image refresh moved the sandbox's image reference (ADR-0027 D5):
// the same comparison upgrade makes, and it goes once the sandbox moves.
func TestListMarksASandboxOnAnOlderImage(t *testing.T) {
	h := newHarness(t)
	h.create("one")
	older := func() bool {
		t.Helper()
		rows, err := h.svc.List(h.ctx)
		if err != nil || len(rows) != 1 {
			t.Fatalf("list = %+v %v", rows, err)
		}
		return rows[0].OlderImage
	}
	if older() {
		t.Fatal("a sandbox on the image its reference names is not marked")
	}
	h.be.AddImage(h.cfg.SandboxDefaults.Image, "sha256:refreshed")
	if !older() {
		t.Fatal("after the reference moved, the sandbox runs an older image")
	}
	plan, err := h.svc.UpgradePlan(h.ctx, "one", UpgradeOptions{})
	if err != nil || !plan.Changed {
		t.Fatalf("upgrade must agree with the mark: %+v %v", plan, err)
	}
}

// refreshedFake adds the image refresh's capability to the fake backend,
// for gc: images by ID with their tags.
type refreshedFake struct {
	*fake.Backend
	images  []backend.ImageInfo
	removed []string
}

func (f *refreshedFake) RefreshedImages(context.Context) ([]backend.ImageInfo, error) {
	return f.images, nil
}

func (f *refreshedFake) RemoveImage(_ context.Context, id string) error {
	f.removed = append(f.removed, id)
	return nil
}

func (f *refreshedFake) ImageLabels(context.Context, string) (string, map[string]string, error) {
	return "", nil, nil
}

func (f *refreshedFake) CommitLayer(context.Context, string, string, io.Reader, map[string]string, string) (string, error) {
	return "", nil
}

func (f *refreshedFake) RunImageOffline(context.Context, string, []string, time.Duration) (int, []byte, error) {
	return 0, nil, nil
}
func (f *refreshedFake) TagImage(context.Context, string, string) error { return nil }
func (f *refreshedFake) UntagImage(context.Context, string) error       { return nil }

// TestGCRemovesOnlyRefreshedImagesNothingUses covers ADR-0027 D4.1: an
// image a refresh built goes once its tag moved on and no sandbox runs it;
// a tagged one and one a sandbox pins stay.
func TestGCRemovesOnlyRefreshedImagesNothingUses(t *testing.T) {
	h := newHarness(t)
	h.create("one") // pins sha256:img
	wrapped := &refreshedFake{Backend: h.be, images: []backend.ImageInfo{
		{ID: "sha256:img"}, // a sandbox runs it
		{ID: "sha256:current", Tags: []string{"smith-runtime:v1"}}, // the tag names it
		{ID: "sha256:old"}, // nothing uses it
	}}
	svc, err := New(Options{Store: h.st, Backend: wrapped, Adapters: map[string]agent.Adapter{"fake": fakeagent.New()}, Config: h.cfg,
		Holder: "test-daemon", AgentStopGrace: 60 * time.Millisecond, PollInterval: 5 * time.Millisecond, StopGrace: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	plan, err := svc.GC(h.ctx, OpContext{}, GCOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var images []string
	for _, it := range plan.Items {
		if it.Kind == "image" {
			images = append(images, it.Name)
		}
	}
	if len(images) != 1 || images[0] != "sha256:old" || len(wrapped.removed) != 0 {
		t.Fatalf("gc plan images = %v, removed %v", images, wrapped.removed)
	}
	if _, err := svc.GC(h.ctx, OpContext{}, GCOptions{Apply: true}); err != nil {
		t.Fatal(err)
	}
	if len(wrapped.removed) != 1 || wrapped.removed[0] != "sha256:old" {
		t.Fatalf("removed = %v", wrapped.removed)
	}
}

// TestUpgradeContinuesAConversationOfALaterGeneration is finding #94: after
// `smith agent resume --new-conversation` the smoke check compared the
// agent's conversation with the one of the first generation and reported a
// lost conversation although the agent continued the right one.
func TestUpgradeContinuesAConversationOfALaterGeneration(t *testing.T) {
	h := newHarness(t)
	h.create("one")
	first := h.start("one", false).Agent.NativeSessionID
	if _, err := h.svc.AgentStop(h.ctx, h.oc(), "one"); err != nil {
		t.Fatal(err)
	}
	fresh, err := h.svc.AgentResume(h.ctx, h.oc(), "one", StartOptions{NewConversation: true})
	if err != nil || fresh.Agent.NativeSessionID == first {
		t.Fatalf("new conversation = %+v %v", fresh.Agent, err)
	}
	h.be.AddImage("smith/interactive:next", "sha256:next")
	report, err := h.svc.Upgrade(h.ctx, h.oc(), "one", UpgradeOptions{Image: "smith/interactive:next"})
	if err != nil || !report.Resumed || report.ConversationBefore != fresh.Agent.NativeSessionID {
		t.Fatalf("upgrade after a new conversation = %+v %v", report, err)
	}
}

// forgetConversation removes the fake agent's saved state, as if the agent
// had never got a message (Claude writes nothing before the first one).
func forgetConversation(t *testing.T, h *harness, info *SandboxInfo) {
	t.Helper()
	files := h.homeFiles(info)
	dir := "/home/dev/.smith-fake-agent/" + info.Agent.NativeSessionID
	if _, ok := files[dir+"/meta.json"]; !ok {
		t.Fatalf("fixture has no state at %s", dir)
	}
	delete(files, dir+"/meta.json")
	delete(files, dir+"/transcript.jsonl")
}

// TestResumeStartsANeverSavedConversationFresh is finding #93: a sandbox
// whose agent never got a message has a conversation ID but no state, and
// a resume starts that conversation under the same ID instead of failing.
func TestResumeStartsANeverSavedConversationFresh(t *testing.T) {
	h := newHarness(t)
	h.create("demo")
	info := h.start("demo", false)
	id := info.Agent.NativeSessionID
	forgetConversation(t, h, info)
	h.stop("demo")
	resumed, err := h.svc.Resume(h.ctx, h.oc(), "demo")
	if err != nil || resumed.Agent.NativeSessionID != id || resumed.Agent.ObservedAgentState != string(AgentRunning) {
		t.Fatalf("resume of a never-saved conversation = %+v %v", resumed, err)
	}
	if got := h.homeFiles(resumed)["/home/dev/.smith-fake-agent/"+id+"/transcript.jsonl"]; got != "start\n" {
		t.Fatalf("transcript = %q, want a fresh start under the same ID", got)
	}
}

// TestResumeStillRefusesALostConversation keeps the rule for a conversation
// that had state: once seen, missing state is an error, never a fresh start.
func TestResumeStillRefusesALostConversation(t *testing.T) {
	h := newHarness(t)
	h.create("demo")
	h.start("demo", false)
	stopped := h.stop("demo") // the stop sees the saved state
	forgetConversation(t, h, stopped)
	_, err := h.svc.Resume(h.ctx, h.oc(), "demo")
	if ops.CodeOf(err) != agent.CodeStateMissing {
		t.Fatalf("a lost conversation must be refused with %s, got %v", agent.CodeStateMissing, err)
	}
}

// TestUpgradeOfANeverSavedConversation is finding #93 as it was found: the
// upgrade after an image refresh, of a sandbox nobody worked in yet.
func TestUpgradeOfANeverSavedConversation(t *testing.T) {
	h := newHarness(t)
	h.create("one")
	forgetConversation(t, h, h.start("one", false))
	h.be.AddImage("smith/interactive:next", "sha256:next")
	report, err := h.svc.Upgrade(h.ctx, h.oc(), "one", UpgradeOptions{Image: "smith/interactive:next"})
	if err != nil || !report.Resumed || report.RolledBack {
		t.Fatalf("upgrade of a never-saved conversation = %+v %v", report, err)
	}
	if st := stepOf(t, report, "smoke-resume"); !strings.Contains(st.Detail, "no saved state yet") {
		t.Fatalf("smoke step = %+v", st)
	}
}
