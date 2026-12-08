// Package fake is the deterministic agent adapter used for lifecycle tests.
// It drives cmd/smith-fake-agent inside the runtime with fixed argv, chooses
// the native conversation ID deterministically from the sandbox UUID and
// reports missing or corrupt state as a failed precondition.
package fake

import (
	"context"
	"path"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/darkodemic/smith/internal/agent"
	"github.com/darkodemic/smith/internal/backend"
	"github.com/darkodemic/smith/internal/ops"
)

// BinaryPath is where the image installs the fake agent.
const BinaryPath = "/usr/local/libexec/smith-fake-agent"

// Name is the adapter identifier used in configuration and requests.
const Name = "fake"

// Adapter implements agent.Adapter.
type Adapter struct {
	// Binary overrides BinaryPath, mainly for tests.
	Binary string
}

// New returns the fake adapter.
func New() *Adapter { return &Adapter{} }

func (a *Adapter) binary() string {
	if a.Binary != "" {
		return a.Binary
	}
	return BinaryPath
}

// Name implements agent.Adapter.
func (a *Adapter) Name() string { return Name }

// NativeID derives the conversation ID for a sandbox. The same sandbox UUID
// always maps to the same native ID, which is what makes resume provable.
func NativeID(sandboxID string) string { return NativeIDFor(sandboxID, "") }

// NativeIDFor derives the conversation ID for a sandbox and a conversation
// generation. The same pair always maps to the same native ID, which is what
// makes resume provable; a new generation is a new conversation.
func NativeIDFor(sandboxID, generation string) string {
	if generation == "" || generation == "1" {
		return uuid.NewSHA1(uuid.NameSpaceOID, []byte("smith-fake-agent:"+sandboxID)).String()
	}
	return uuid.NewSHA1(uuid.NameSpaceOID, []byte("smith-fake-agent:"+sandboxID+":"+generation)).String()
}

// StateDir returns the conversation state root under the persistent home.
func StateDir(spec agent.Spec) string { return path.Join(spec.Home, ".smith-fake-agent") }

func envSlice(m map[string]string) []string {
	if len(m) == 0 {
		return nil
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]string, 0, len(keys))
	for _, k := range keys {
		out = append(out, k+"="+m[k])
	}
	return out
}

// Probe implements agent.Adapter.
func (a *Adapter) Probe(ctx context.Context, exec backend.Executor) (agent.Capabilities, error) {
	res, err := exec.Exec(ctx, backend.Command{Argv: []string{a.binary(), "version"}})
	if err != nil {
		return agent.Capabilities{}, ops.Wrap(ops.CategoryBackend, err, "fake agent probe failed: "+err.Error())
	}
	if res.ExitCode != 0 {
		return agent.Capabilities{}, ops.Newf(ops.CategoryNotFound, "fake agent binary is not usable in the runtime (exit %d): %s", res.ExitCode, strings.TrimSpace(string(res.Stderr))).
			WithRemediation("rebuild the image with smith-fake-agent at " + a.binary())
	}
	fields := strings.Fields(string(res.Stdout))
	version := "unknown"
	if len(fields) >= 2 {
		version = fields[1]
	}
	return agent.Capabilities{Name: Name, Version: version, SupportsResume: true, DeterministicSandboxID: true, SupportsGracefulStop: true}, nil
}

func (a *Adapter) baseArgv(sub string, spec agent.Spec, id string) []string {
	return []string{a.binary(), sub, "--state-dir", StateDir(spec), "--session-id", id}
}

// StartCommand implements agent.Adapter and returns the deterministic ID. A
// task (ADR-0015 Decision 3) is handed over as --task-file: the fake agent
// copies the file into its conversation state, which is how a test proves
// the delivery without a real model.
func (a *Adapter) StartCommand(spec agent.Spec) (backend.Command, agent.NativeSessionRef, error) {
	if spec.SandboxID == "" {
		return backend.Command{}, agent.NativeSessionRef{}, ops.New(ops.CategoryInvalidInput, "agent spec has no sandbox ID")
	}
	id := NativeIDFor(spec.SandboxID, spec.Options["conversation_generation"])
	argv := a.baseArgv("run", spec, id)
	if spec.Task != "" && spec.TaskPath != "" {
		argv = append(argv, "--task-file", spec.TaskPath)
	}
	cmd := backend.Command{Argv: argv, Env: envSlice(spec.Env), Cwd: spec.Workspace}
	return cmd, agent.NativeSessionRef{ID: id, Source: "deterministic", RecordedAt: time.Now().UTC()}, nil
}

// ResumeCommand implements agent.Adapter; it never guesses a conversation.
func (a *Adapter) ResumeCommand(spec agent.Spec, ref agent.NativeSessionRef) (backend.Command, error) {
	if ref.ID == "" {
		return backend.Command{}, ops.New(ops.CategoryPrecondition, "resume unavailable: no native conversation ID recorded")
	}
	argv := append(a.baseArgv("run", spec, ref.ID), "--resume")
	if spec.ContinuePrompt != "" {
		argv = append(argv, "--continue-prompt", spec.ContinuePrompt)
	}
	return backend.Command{Argv: argv, Env: envSlice(spec.Env), Cwd: spec.Workspace}, nil
}

// CollectSandboxRef implements agent.Adapter. The fake ID is deterministic,
// so collecting it never needs to read files.
func (a *Adapter) CollectSandboxRef(ctx context.Context, exec backend.Executor, spec agent.Spec) (agent.NativeSessionRef, error) {
	if spec.SandboxID == "" {
		return agent.NativeSessionRef{}, ops.New(ops.CategoryInvalidInput, "agent spec has no sandbox ID")
	}
	return agent.NativeSessionRef{ID: NativeIDFor(spec.SandboxID, spec.Options["conversation_generation"]), Source: "deterministic", RecordedAt: time.Now().UTC()}, nil
}

// ValidateState implements agent.Adapter by running the binary's own check.
func (a *Adapter) ValidateState(ctx context.Context, exec backend.Executor, spec agent.Spec, ref agent.NativeSessionRef) error {
	if ref.ID == "" {
		return ops.New(ops.CategoryPrecondition, "resume unavailable: no native conversation ID recorded")
	}
	res, err := exec.Exec(ctx, backend.Command{Argv: a.baseArgv("validate", spec, ref.ID)})
	if err != nil {
		return ops.Wrap(ops.CategoryBackend, err, "fake agent state check could not run: "+err.Error())
	}
	if res.ExitCode != 0 {
		stderr := strings.TrimSpace(string(res.Stderr))
		err := ops.Newf(ops.CategoryPrecondition, "native conversation %s is missing or corrupt: %s", ref.ID, stderr).
			WithRemediation("resume is unavailable; restore the home volume from a backup or create a new sandbox explicitly")
		if strings.Contains(stderr, "conversation state") && strings.Contains(stderr, "is missing") {
			err = err.WithCode(agent.CodeStateMissing)
		}
		return err
	}
	return nil
}

// RequestStop implements agent.Adapter with the cooperative stop flag.
func (a *Adapter) RequestStop(ctx context.Context, exec backend.Executor, spec agent.Spec) error {
	res, err := exec.Exec(ctx, backend.Command{Argv: a.baseArgv("stop", spec, NativeID(spec.SandboxID))})
	if err != nil {
		return ops.Wrap(ops.CategoryBackend, err, "fake agent stop request failed: "+err.Error())
	}
	if res.ExitCode != 0 {
		return ops.Newf(ops.CategoryBackend, "fake agent stop request exited %d: %s", res.ExitCode, strings.TrimSpace(string(res.Stderr)))
	}
	return nil
}

// LocatePersistentState implements agent.Adapter.
func (a *Adapter) LocatePersistentState(spec agent.Spec) []string { return []string{StateDir(spec)} }

// DescribeAuth implements agent.Adapter; the fake agent has no credentials.
func (a *Adapter) DescribeAuth(spec agent.Spec) agent.AuthDescription {
	return agent.AuthDescription{Mechanism: "none"}
}

// DescribePersistentState implements agent.PersistentStateDescriber.
func (a *Adapter) DescribePersistentState(spec agent.Spec) agent.PersistentState {
	return agent.PersistentState{DurablePaths: []string{StateDir(spec)}, BackupStrategy: "plain copy while stopped"}
}

// PlanLaunch implements agent.LaunchPlanner.
func (a *Adapter) PlanLaunch(spec agent.Spec, ref agent.NativeSessionRef) (agent.LaunchPlan, error) {
	var cmd backend.Command
	var err error
	if ref.ID == "" {
		cmd, _, err = a.StartCommand(spec)
	} else {
		cmd, err = a.ResumeCommand(spec, ref)
	}
	if err != nil {
		return agent.LaunchPlan{}, err
	}
	keys := make([]string, 0, len(cmd.Env))
	for _, kv := range cmd.Env {
		k, _, _ := strings.Cut(kv, "=")
		keys = append(keys, k)
	}
	return agent.LaunchPlan{Argv: cmd.Argv, Cwd: cmd.Cwd, EnvKeys: keys, StateRoot: StateDir(spec)}, nil
}

var (
	_ agent.Adapter                  = (*Adapter)(nil)
	_ agent.PersistentStateDescriber = (*Adapter)(nil)
	_ agent.LaunchPlanner            = (*Adapter)(nil)
)
