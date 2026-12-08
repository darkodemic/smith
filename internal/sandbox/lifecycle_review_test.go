package sandbox

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/darkodemic/smith/internal/agent"
	fakeagent "github.com/darkodemic/smith/internal/agent/fake"
	"github.com/darkodemic/smith/internal/auth/secrets"
	"github.com/darkodemic/smith/internal/backend"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/store"
)

// Review findings C2, C4, C5, C8, C14, C15 and B2 (docs/plans-and-decisions/
// 2026-10-22-code-review.md).

func TestAnInterruptedPurgeIsFinishedByPurgeOrStartup(t *testing.T) {
	h := newHarness(t)
	created := h.create("gone")
	h.start("gone", true)
	if _, err := h.svc.Stop(h.ctx, h.oc(), "gone"); err != nil {
		t.Fatal(err)
	}
	// The row an earlier purge marked DELETED and never removed.
	sess, err := h.st.GetSandbox(h.ctx, created.Sandbox.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.svc.setRuntimeState(h.ctx, sess, RuntimeDeleted, ptr(RuntimeDeleted)); err != nil {
		t.Fatal(err)
	}
	if _, err := h.svc.Inspect(h.ctx, "gone"); ops.CategoryOf(err) != ops.CategoryNotFound || !strings.Contains(err.Error(), "--purge") {
		t.Fatalf("a half-purged sandbox must be reported with the way out: %v", err)
	}
	if _, err := h.svc.Destroy(h.ctx, h.oc(), "gone", DestroyOptions{}); ops.CategoryOf(err) != ops.CategoryNotFound {
		t.Fatalf("destroy without --purge cannot finish it: %v", err)
	}
	res, err := h.svc.Destroy(h.ctx, h.oc(), "gone", DestroyOptions{Purge: true})
	if err != nil || !res.SandboxDeleted {
		t.Fatalf("destroy --purge must finish the interrupted purge: %+v %v", res, err)
	}
	if _, err := h.st.GetSandboxByName(h.ctx, "gone"); err == nil {
		t.Fatal("the row must be gone")
	}
	// The name is free again.
	h.create("gone")

	// The same row is finished at the next daemon start on its own.
	other := h.create("other")
	sess, _ = h.st.GetSandbox(h.ctx, other.Sandbox.ID)
	if err := h.svc.setRuntimeState(h.ctx, sess, RuntimeDeleted, ptr(RuntimeDeleted)); err != nil {
		t.Fatal(err)
	}
	restarted := h.newService(h.st, h.be)
	if _, err := restarted.Startup(h.ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := h.st.GetSandboxByName(h.ctx, "other"); err == nil {
		t.Fatal("Startup must finish an interrupted purge")
	}
}

func TestEveryStartRunsTheVolumeInitHelper(t *testing.T) {
	h := newHarness(t)
	h.create("vols")
	h.start("vols", true)
	if _, err := h.svc.Stop(h.ctx, h.oc(), "vols"); err != nil {
		t.Fatal(err)
	}
	before := h.be.CallCount("InitVolumes")
	h.start("vols", true)
	if h.be.CallCount("InitVolumes") != before+1 {
		t.Fatalf("the init helper must run on every start (it skips initialised volumes itself): %d -> %d", before, h.be.CallCount("InitVolumes"))
	}
	var last []any
	for _, c := range h.be.Calls() {
		if c.Method == "InitVolumes" {
			last = c.Args
		}
	}
	names, _ := last[len(last)-1].([]string)
	if len(names) < 2 {
		t.Fatalf("every volume of the spec must be handed to the helper, not only the created ones: %v", last)
	}
}

func TestExportWaitsForTheSandboxLock(t *testing.T) {
	h := newHarness(t)
	created := h.create("ex")
	h.start("ex", true)
	if _, err := h.svc.Stop(h.ctx, h.oc(), "ex"); err != nil {
		t.Fatal(err)
	}
	unlock, err := h.svc.lock(h.ctx, created.Sandbox.ID, "other-op")
	if err != nil {
		t.Fatal(err)
	}
	var buf strings.Builder
	_, err = h.svc.Export(h.ctx, h.oc(), "ex", &buf, ExportOptions{})
	unlock()
	if ops.CategoryOf(err) != ops.CategoryConflict {
		t.Fatalf("an export during another operation must be refused as a conflict, got %v", err)
	}
	ops_, err := h.st.ListOperations(h.ctx, created.Sandbox.ID, 10)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, op := range ops_ {
		found = found || op.Kind == "export"
	}
	if !found {
		t.Fatalf("the export must appear in the journal: %+v", ops_)
	}
}

func TestAPanicInsideAnOperationIsRecordedAsItsFailure(t *testing.T) {
	h := newHarness(t)
	created := h.create("boom")
	err := h.svc.run(h.ctx, h.oc(), "explode", created.Sandbox.ID, map[string]any{}, nil, func(ctx context.Context, op *store.Operation) (any, error) {
		panic("nil map write")
	})
	if ops.CategoryOf(err) != ops.CategoryInternal || !strings.Contains(err.Error(), "nil map write") {
		t.Fatalf("panic must become the operation's error: %v", err)
	}
	list, err := h.st.ListOperations(h.ctx, created.Sandbox.ID, 10)
	if err != nil {
		t.Fatal(err)
	}
	for _, op := range list {
		if op.Kind == "explode" && op.State != store.OpFailed {
			t.Fatalf("the journal must say failed, not %s", op.State)
		}
	}
	// The lock is free again: the next operation on the sandbox runs.
	if _, err := h.svc.Inspect(h.ctx, "boom"); err != nil {
		t.Fatal(err)
	}
	h.start("boom", true)
}

func TestAStartThatStopsAtThePreflightLeavesNoOpenRun(t *testing.T) {
	h := newHarness(t)
	// A token directory that cannot be written: prepareEgress fails before
	// anything is provisioned.
	tokenDir := filepath.Join(t.TempDir(), "egress-tokens")
	if err := os.WriteFile(tokenDir, []byte("not a directory"), 0o600); err != nil {
		t.Fatal(err)
	}
	em := NewEgressManager(tokenDir, "10.0.2.2", 3128)
	svc, err := New(Options{Store: h.st, Backend: h.be, Adapters: map[string]agent.Adapter{"fake": fakeagent.New()},
		Config: h.cfg, Egress: em, Holder: "test-daemon",
		AgentStopGrace: 60 * time.Millisecond, PollInterval: 5 * time.Millisecond, StopGrace: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	info, err := svc.Create(h.ctx, h.oc(), CreateRequest{Name: "pre", Adapter: "fake", Project: "demo", Network: "restricted-egress"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Start(h.ctx, h.oc(), "pre", StartOptions{NoAgent: true}); err == nil {
		t.Fatal("the start must fail at the token")
	}
	sess, _ := h.st.GetSandbox(h.ctx, info.Sandbox.ID)
	if sess.ObservedRuntimeState != string(RuntimeStopped) {
		t.Fatalf("a start that failed before provisioning reverts to STOPPED, got %s", sess.ObservedRuntimeState)
	}
	run, err := svc.latestRun(h.ctx, info.Sandbox.ID)
	if err != nil {
		t.Fatal(err)
	}
	if run != nil && run.StoppedAt == nil {
		t.Fatalf("no run may stay open after a failed preflight: %+v", run)
	}
	if h.be.CallCount("Provision") != 0 {
		t.Fatal("nothing may be provisioned when the preflight fails")
	}
}

func TestGCListsAndRemovesStaleHelperContainers(t *testing.T) {
	h := newHarness(t)
	created := h.create("helped")
	h.be.InjectRuntime("smith-init-stale", map[string]string{"smith.session": created.Sandbox.ID, "smith.role": "helper"})
	rt := h.be.Runtime("smith-init-stale")
	rt.Status.State = backend.RuntimeExited
	h.be.InjectRuntime("smith-export-busy", map[string]string{"smith.session": created.Sandbox.ID, "smith.role": "helper"})
	report, err := h.svc.GC(h.ctx, h.oc(), GCOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var stale, busy bool
	for _, item := range report.Items {
		if item.Kind == "helper" {
			stale = stale || item.Name == "smith-init-stale"
			busy = busy || item.Name == "smith-export-busy"
		}
	}
	if !stale || busy {
		t.Fatalf("gc must list the exited helper and leave the running one: %+v", report.Items)
	}
	if _, err := h.svc.GC(h.ctx, h.oc(), GCOptions{Apply: true}); err != nil {
		t.Fatal(err)
	}
	if h.be.Runtime("smith-init-stale") != nil {
		t.Fatal("the stale helper must be removed by gc --apply")
	}
	if h.be.Runtime("smith-export-busy") == nil {
		t.Fatal("a running helper is not touched")
	}
}

func TestSetupSecretsAreRefusedOnTheHeadlessProfile(t *testing.T) {
	spec := &agent.Spec{Setup: &agent.SetupLaunch{Setup: "personal", Secrets: map[string]secrets.Secret{"NOTION_TOKEN": secrets.New([]byte("x"))}}}
	err := refuseSecretsWithoutStaging(true, spec)
	if ops.CategoryOf(err) != ops.CategoryPrecondition || !strings.Contains(err.Error(), "NOTION_TOKEN") || !strings.Contains(err.Error(), "personal") {
		t.Fatalf("headless + secrets must be refused: %v", err)
	}
	if err := refuseSecretsWithoutStaging(false, spec); err != nil {
		t.Fatalf("the interactive profile stages the document and may carry them: %v", err)
	}
	if err := refuseSecretsWithoutStaging(true, &agent.Spec{Setup: &agent.SetupLaunch{Setup: "plain"}}); err != nil {
		t.Fatalf("a setup without secrets is fine headless: %v", err)
	}
	if err := refuseSecretsWithoutStaging(true, nil); err != nil {
		t.Fatal(err)
	}
	_ = errors.New
}
