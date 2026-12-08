package fake

import (
	"context"
	"strings"
	"testing"

	"github.com/darkodemic/smith/internal/agent"
	"github.com/darkodemic/smith/internal/backend"
	"github.com/darkodemic/smith/internal/ops"
)

type scriptedExec struct {
	calls   [][]string
	results map[string]backend.ExecResult
}

func (e *scriptedExec) Exec(ctx context.Context, cmd backend.Command) (backend.ExecResult, error) {
	e.calls = append(e.calls, cmd.Argv)
	if len(cmd.Argv) < 2 {
		return backend.ExecResult{ExitCode: 2}, nil
	}
	if r, ok := e.results[cmd.Argv[1]]; ok {
		return r, nil
	}
	return backend.ExecResult{}, nil
}

func (e *scriptedExec) Stream(ctx context.Context, cmd backend.Command) (backend.Stream, error) {
	return nil, ops.New(ops.CategoryUnsupported, "no streams")
}

func TestDeterministicNativeID(t *testing.T) {
	a, b := NativeID("11111111-1111-1111-1111-111111111111"), NativeID("11111111-1111-1111-1111-111111111111")
	if a != b || a == NativeID("22222222-2222-2222-2222-222222222222") {
		t.Fatalf("NativeID not deterministic/unique: %s %s", a, b)
	}
}

func TestCommandsUseArgvOnly(t *testing.T) {
	ad := New()
	spec := agent.Spec{SandboxID: "11111111-1111-1111-1111-111111111111", Workspace: "/workspace", Home: "/home/dev", Env: map[string]string{"HTTPS_PROXY": "http://127.0.0.1:3128", "A": "1"}}
	cmd, ref, err := ad.StartCommand(spec)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{BinaryPath, "run", "--state-dir", "/home/dev/.smith-fake-agent", "--session-id", NativeID(spec.SandboxID)}
	if strings.Join(cmd.Argv, " ") != strings.Join(want, " ") || cmd.Cwd != "/workspace" {
		t.Fatalf("start argv = %v cwd=%s", cmd.Argv, cmd.Cwd)
	}
	if ref.ID != NativeID(spec.SandboxID) || ref.Source != "deterministic" {
		t.Fatalf("ref = %+v", ref)
	}
	if strings.Join(cmd.Env, ",") != "A=1,HTTPS_PROXY=http://127.0.0.1:3128" {
		t.Fatalf("env = %v", cmd.Env)
	}
	rcmd, err := ad.ResumeCommand(spec, ref)
	if err != nil || rcmd.Argv[len(rcmd.Argv)-1] != "--resume" {
		t.Fatalf("resume argv = %v %v", rcmd.Argv, err)
	}
	if _, err := ad.ResumeCommand(spec, agent.NativeSessionRef{}); ops.CategoryOf(err) != ops.CategoryPrecondition {
		t.Fatalf("resume without ID must be precondition_failed, got %v", err)
	}
	if _, _, err := ad.StartCommand(agent.Spec{}); ops.CategoryOf(err) != ops.CategoryInvalidInput {
		t.Fatalf("empty spec must be invalid_input, got %v", err)
	}
}

func TestProbeValidateStop(t *testing.T) {
	ad := New()
	ctx := context.Background()
	spec := agent.Spec{SandboxID: "11111111-1111-1111-1111-111111111111", Workspace: "/workspace", Home: "/home/dev"}
	ex := &scriptedExec{results: map[string]backend.ExecResult{"version": {Stdout: []byte("smith-fake-agent 1.0.0\n")}}}
	caps, err := ad.Probe(ctx, ex)
	if err != nil || caps.Version != "1.0.0" || !caps.DeterministicSandboxID || !caps.SupportsResume {
		t.Fatalf("Probe = %+v, %v", caps, err)
	}
	ex.results["version"] = backend.ExecResult{ExitCode: 127, Stderr: []byte("no such file")}
	if _, err := ad.Probe(ctx, ex); ops.CategoryOf(err) != ops.CategoryNotFound {
		t.Fatalf("missing binary must be not_found, got %v", err)
	}
	ref := agent.NativeSessionRef{ID: NativeID(spec.SandboxID)}
	if err := ad.ValidateState(ctx, ex, spec, ref); err != nil {
		t.Fatalf("valid state: %v", err)
	}
	ex.results["validate"] = backend.ExecResult{ExitCode: 8, Stderr: []byte("conversation state is missing")}
	err = ad.ValidateState(ctx, ex, spec, ref)
	if ops.CategoryOf(err) != ops.CategoryPrecondition || !strings.Contains(err.Error(), "missing") {
		t.Fatalf("missing state must be precondition_failed, got %v", err)
	}
	if err := ad.RequestStop(ctx, ex, spec); err != nil {
		t.Fatal(err)
	}
	last := ex.calls[len(ex.calls)-1]
	if last[1] != "stop" || last[5] != NativeID(spec.SandboxID) {
		t.Fatalf("stop argv = %v", last)
	}
	if got := ad.LocatePersistentState(spec); len(got) != 1 || got[0] != "/home/dev/.smith-fake-agent" {
		t.Fatalf("state paths = %v", got)
	}
	if ad.DescribeAuth(spec).Mechanism != "none" || ad.Name() != "fake" {
		t.Fatal("auth/name")
	}
	cref, err := ad.CollectSandboxRef(ctx, ex, spec)
	if err != nil || cref.ID != ref.ID {
		t.Fatalf("CollectSandboxRef = %+v, %v", cref, err)
	}
}

// TestTaskFileIsHandedToTheFakeAgent: a task reaches the fake agent as
// --task-file on the first launch only (ADR-0015 Decision 3).
func TestTaskFileIsHandedToTheFakeAgent(t *testing.T) {
	ad := New()
	spec := agent.Spec{SandboxID: "11111111-1111-1111-1111-111111111111", Workspace: "/workspace", Home: "/home/dev", Task: "hello task", TaskPath: "/home/dev/.smith/task.md"}
	cmd, ref, err := ad.StartCommand(spec)
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(cmd.Argv, " ")
	if !strings.HasSuffix(joined, "--task-file /home/dev/.smith/task.md") || strings.Contains(joined, "hello task") {
		t.Fatalf("start argv = %v", cmd.Argv)
	}
	rcmd, err := ad.ResumeCommand(spec, ref)
	if err != nil || strings.Contains(strings.Join(rcmd.Argv, " "), "--task-file") {
		t.Fatalf("resume argv = %v %v", rcmd.Argv, err)
	}
	// Without a written file there is nothing to point at.
	spec.TaskPath = ""
	if cmd, _, _ = ad.StartCommand(spec); strings.Contains(strings.Join(cmd.Argv, " "), "--task-file") {
		t.Fatalf("no path, no flag: %v", cmd.Argv)
	}
}
