package sandbox

import (
	"context"
	"strings"
	"testing"

	fakeagent "github.com/darkodemic/smith/internal/agent/fake"
	"github.com/darkodemic/smith/internal/backend"
	"github.com/darkodemic/smith/internal/backend/fake"
	"github.com/darkodemic/smith/internal/ops"
)

// TestFaultsLeaveTheSandboxUsable injects the failures the milestone plan
// names and checks that each one is reported with a reason and leaves the
// sandbox in a state the operator can act on: never a half-created sandbox,
// never a silently new conversation, never a lost identity.
func TestFaultsLeaveTheSandboxUsable(t *testing.T) {
	t.Run("image is missing at create", func(t *testing.T) {
		h := newHarness(t)
		if _, err := h.svc.Create(h.ctx, h.oc(), CreateRequest{Name: "demo", Adapter: "fake", Image: "smith-runtime:absent"}); ops.CategoryOf(err) != ops.CategoryNotFound {
			t.Fatalf("missing image = %v", err)
		}
		if _, err := h.svc.Inspect(h.ctx, "demo"); err == nil {
			t.Fatal("a refused create must not leave a sandbox behind")
		}
	})

	t.Run("provision fails", func(t *testing.T) {
		h := newHarness(t)
		h.create("demo")
		h.be.FailNext("Provision", ops.New(ops.CategoryBackend, "no space left on device"))
		if _, err := h.svc.Start(h.ctx, h.oc(), "demo", StartOptions{}); err == nil || !strings.Contains(err.Error(), "no space left") {
			t.Fatalf("provision failure = %v", err)
		}
		info, err := h.svc.Inspect(h.ctx, "demo")
		if err != nil {
			t.Fatal(err)
		}
		if info.Sandbox.ObservedRuntimeState == string(RuntimeRunning) {
			t.Fatalf("a failed provision must not look running: %+v", info.Sandbox)
		}
		// A retry succeeds and keeps the same sandbox identity.
		started := h.start("demo", false)
		if started.Sandbox.ID != info.Sandbox.ID {
			t.Fatal("the retry created another sandbox")
		}
	})

	t.Run("agent start fails", func(t *testing.T) {
		h := newHarness(t)
		h.create("demo")
		h.be.Handle(SessionInitPath, func(ctx context.Context, rt *fake.Runtime, cmd backend.Command) (backend.ExecResult, error) {
			if len(cmd.Argv) > 2 && cmd.Argv[2] == "start" {
				return backend.ExecResult{ExitCode: 1, Stderr: []byte("agent failed to start: exec format error")}, nil
			}
			return h.sandboxInit(ctx, rt, cmd)
		})
		if _, err := h.svc.Start(h.ctx, h.oc(), "demo", StartOptions{}); err == nil {
			t.Fatal("a failing agent start must be reported")
		}
		info, err := h.svc.Inspect(h.ctx, "demo")
		if err != nil {
			t.Fatal(err)
		}
		// The environment stays up so the operator can look at it.
		if info.Sandbox.ObservedRuntimeState != string(RuntimeRunning) || info.Agent.ObservedAgentState != string(AgentFailed) {
			t.Fatalf("runtime %s agent %s", info.Sandbox.ObservedRuntimeState, info.Agent.ObservedAgentState)
		}
	})

	t.Run("stop times out and the agent is killed", func(t *testing.T) {
		h := newHarness(t)
		h.create("demo")
		h.start("demo", false)
		// The agent ignores both the cooperative stop and the signal, as a
		// process stuck in a tool call would.
		h.be.Handle(fakeagent.BinaryPath, func(ctx context.Context, rt *fake.Runtime, cmd backend.Command) (backend.ExecResult, error) {
			if len(cmd.Argv) > 1 && cmd.Argv[1] == "stop" {
				return backend.ExecResult{}, nil
			}
			return h.fakeAgent(ctx, rt, cmd)
		})
		h.be.Handle(SessionInitPath, func(ctx context.Context, rt *fake.Runtime, cmd backend.Command) (backend.ExecResult, error) {
			if len(cmd.Argv) > 2 && cmd.Argv[2] == "kill" {
				return backend.ExecResult{}, nil // pretend to signal, change nothing
			}
			return h.sandboxInit(ctx, rt, cmd)
		})
		_, err := h.svc.AgentStop(h.ctx, h.oc(), "demo")
		if ops.CategoryOf(err) != ops.CategoryTimeout || !strings.Contains(err.Error(), "grace period") {
			t.Fatalf("stop timeout = %v", err)
		}
		info, _ := h.svc.Inspect(h.ctx, "demo")
		if info.Agent.ObservedAgentState == string(AgentRunning) {
			t.Fatalf("the agent still looks running after a forced stop: %+v", info.Agent)
		}
	})

	t.Run("daemon restart during an operation", func(t *testing.T) {
		h := newHarness(t)
		h.create("demo")
		started := h.start("demo", false)
		// A second service over the same store is a restarted daemon.
		next := h.newService(h.st, h.be)
		report, err := next.Startup(h.ctx)
		if err != nil {
			t.Fatal(err)
		}
		if len(report.Sandboxes) != 1 || report.Sandboxes[0].Observed != RuntimeRunning {
			t.Fatalf("reconcile = %+v", report.Sandboxes)
		}
		info, err := next.Inspect(h.ctx, "demo")
		if err != nil || info.Agent.NativeSessionID != started.Agent.NativeSessionID {
			t.Fatalf("the restart lost the conversation: %+v %v", info.Agent, err)
		}
	})

	t.Run("export is interrupted", func(t *testing.T) {
		h := newHarness(t)
		h.create("demo")
		h.start("demo", false)
		h.stop("demo")
		h.be.FailNext("ArchiveVolume", ops.New(ops.CategoryBackend, "connection reset by peer"))
		var sink brokenWriter
		if _, err := h.svc.Export(h.ctx, h.oc(), "demo", &sink, ExportOptions{}); err == nil {
			t.Fatal("an interrupted export must be reported")
		}
		// The sandbox is untouched and a retry works.
		if _, err := h.svc.Export(h.ctx, h.oc(), "demo", &sink, ExportOptions{}); err != nil {
			t.Fatalf("retry after an interrupted export: %v", err)
		}
	})
}

// brokenWriter accepts everything; the failure under test is on the read side.
type brokenWriter struct{ n int }

func (b *brokenWriter) Write(p []byte) (int, error) { b.n += len(p); return len(p), nil }
