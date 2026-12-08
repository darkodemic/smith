package sandbox

import (
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/darkodemic/smith/internal/agent"
	fakeagent "github.com/darkodemic/smith/internal/agent/fake"
	"github.com/darkodemic/smith/internal/ops"
)

// Review findings C1/A2, C3 and C6 (docs/plans-and-decisions/
// 2026-10-22-code-review.md): reconcile must not sweep the token of a
// paused or locked sandbox, and one unreachable runtime must not stop the
// reconciliation of the others.

func newEgressHarness(t *testing.T) (*harness, *Service, string) {
	t.Helper()
	h := newHarness(t)
	tokenDir := filepath.Join(t.TempDir(), "egress-tokens")
	em := NewEgressManager(tokenDir, "10.0.2.2", 3128)
	svc, err := New(Options{Store: h.st, Backend: h.be, Adapters: map[string]agent.Adapter{"fake": fakeagent.New()},
		Config: h.cfg, Egress: em, Holder: "test-daemon",
		AgentStopGrace: 60 * time.Millisecond, PollInterval: 5 * time.Millisecond, StopGrace: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	return h, svc, tokenDir
}

func TestReconcileKeepsTheTokenOfAPausedSandbox(t *testing.T) {
	h, svc, tokenDir := newEgressHarness(t)
	if _, err := svc.Create(h.ctx, h.oc(), CreateRequest{Name: "paused", Adapter: "fake", Project: "demo", Network: "restricted-egress"}); err != nil {
		t.Fatal(err)
	}
	info, err := svc.Start(h.ctx, h.oc(), "paused", StartOptions{NoAgent: true})
	if err != nil {
		t.Fatal(err)
	}
	token := filepath.Join(tokenDir, info.Sandbox.ID)
	if _, err := os.Stat(token); err != nil {
		t.Fatalf("a running sandbox has a token: %v", err)
	}
	if _, err := svc.Pause(h.ctx, h.oc(), "paused"); err != nil {
		t.Fatal(err)
	}
	report, err := svc.Reconcile(h.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if report.EgressTokensSwept != 0 {
		t.Fatalf("reconcile swept %d tokens; a paused runtime still holds its token in its environment", report.EgressTokensSwept)
	}
	if _, err := os.Stat(token); err != nil {
		t.Fatalf("the paused sandbox's token must survive reconcile: %v", err)
	}
	if _, err := svc.Unpause(h.ctx, h.oc(), "paused"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(token); err != nil {
		t.Fatalf("after unpause the token must still be there: %v", err)
	}
}

func TestReconcileKeepsTheTokenOfASandboxUnderAnOperation(t *testing.T) {
	h, svc, tokenDir := newEgressHarness(t)
	if _, err := svc.Create(h.ctx, h.oc(), CreateRequest{Name: "busy", Adapter: "fake", Project: "demo", Network: "restricted-egress"}); err != nil {
		t.Fatal(err)
	}
	info, err := svc.Start(h.ctx, h.oc(), "busy", StartOptions{NoAgent: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Stop(h.ctx, h.oc(), "busy"); err != nil {
		t.Fatal(err)
	}
	// A start in flight has published its token and holds the lock, but the
	// registry does not say RUNNING yet. Reconcile must step aside.
	if _, err := svc.egress.Prepare(info.Sandbox.ID, "restricted-egress", "allowlist", nil); err != nil {
		t.Fatal(err)
	}
	v, _ := svc.locks.LoadOrStore(info.Sandbox.ID, &sync.Mutex{})
	mu := v.(*sync.Mutex)
	mu.Lock()
	report, err := svc.Reconcile(h.ctx)
	mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	if report.Sandboxes[0].Skipped == "" || report.EgressTokensSwept != 0 {
		t.Fatalf("a locked sandbox must be skipped with its token kept: %+v", report)
	}
	if _, err := os.Stat(filepath.Join(tokenDir, info.Sandbox.ID)); err != nil {
		t.Fatalf("token of the sandbox under an operation was swept: %v", err)
	}
	// Once the operation is over and the sandbox is stopped, the stray
	// token goes.
	report, err = svc.Reconcile(h.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if report.EgressTokensSwept != 1 {
		t.Fatalf("a stopped sandbox's token must be swept: %+v", report)
	}
}

func TestReconcileContinuesPastOneUnreachableRuntime(t *testing.T) {
	h := newHarness(t)
	h.create("alpha")
	h.start("alpha", false)
	h.create("beta")
	h.start("beta", false)
	// The first inspect fails; the second sandbox must still be reconciled.
	h.be.FailNext("Inspect", ops.New(ops.CategoryBackend, "overlay: transport is closing"))
	report, err := h.svc.Reconcile(h.ctx)
	if err != nil {
		t.Fatalf("one failing inspect must not abort reconcile: %v", err)
	}
	if len(report.Sandboxes) != 2 {
		t.Fatalf("both sandboxes must be reported: %+v", report.Sandboxes)
	}
	failed, fine := report.Sandboxes[0], report.Sandboxes[1]
	if failed.Error == "" || failed.Observed != failed.Previous {
		t.Fatalf("the unreachable sandbox must carry the error and keep its state: %+v", failed)
	}
	if fine.Error != "" || fine.Observed != RuntimeRunning {
		t.Fatalf("the other sandbox must be reconciled normally: %+v", fine)
	}
}
