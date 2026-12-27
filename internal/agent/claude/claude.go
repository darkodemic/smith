// Package claude adapts Claude Code. Smith chooses the native conversation ID
// at first start with --session-id and continues it with --resume. Every
// managed launch sets CLAUDE_CONFIG_DIR to a stable sandbox-local root inside
// the persistent home (ADR-0010), so the transcript lives under
// <root>/projects/<escaped cwd>/<id>.jsonl, which is stable because the
// working directory is always /workspace, and configuration profiles and
// auth profiles can later be materialized there without moving anything.
package claude

import (
	"context"
	"encoding/json"
	"path"
	"strings"

	"github.com/google/uuid"

	"github.com/darkodemic/smith/internal/agent"
	"github.com/darkodemic/smith/internal/agent/common"
	"github.com/darkodemic/smith/internal/auth"
	"github.com/darkodemic/smith/internal/backend"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/uuidx"
)

// DefaultBinary is the pinned, root-owned install path in the image.
const DefaultBinary = "/usr/local/bin/claude"

// ConfigDirRel is the sandbox-local Claude configuration root relative to
// the persistent home (ADR-0010). It is never a host mount and never changes
// with the auth or configuration profile.
const ConfigDirRel = ".smith/claude"

// ConfigDir returns the absolute CLAUDE_CONFIG_DIR for a sandbox home.
func ConfigDir(home string) string { return path.Join(home, ConfigDirRel) }

// launchEnv adds the config root and, for a managed launch, the credential
// environment to the approved environment. In a managed launch approved
// variables that compete with the credential or its routing are refused;
// an unmanaged (auth-unconfigured) launch keeps the approved environment.
func (a *Adapter) launchEnv(spec agent.Spec) ([]string, error) {
	if spec.Auth != nil {
		if conflicts := a.EnvConflicts(spec.Env); len(conflicts) > 0 {
			return nil, ops.Newf(ops.CategoryPolicy, "sandbox environment sets %s, which the managed launch controls", strings.Join(conflicts, ", ")).
				WithCode(auth.CodeConfigConflict).WithRemediation("remove the variable from the sandbox and use an auth profile")
		}
	}
	env := make(map[string]string, len(spec.Env)+8)
	for k, v := range spec.Env {
		env[k] = v
	}
	env["CLAUDE_CONFIG_DIR"] = ConfigDir(spec.Home)
	if spec.Setup != nil {
		for k, v := range spec.Setup.Secrets {
			if _, taken := env[k]; taken || k == "CLAUDE_CONFIG_DIR" {
				return nil, ops.Newf(ops.CategoryPolicy, "setup secret %s would replace a variable the launch already sets", k)
			}
			env[k] = string(v.Bytes())
		}
	}
	// The telemetry environment fills in only what nothing else set, so a
	// setup secret is never refused for it.
	for k, v := range spec.Telemetry {
		if _, taken := env[k]; !taken {
			env[k] = v
		}
	}
	if spec.Auth != nil {
		ae, err := a.AuthEnv(*spec.Auth)
		if err != nil {
			return nil, err
		}
		for k, v := range ae {
			env[k] = v
		}
	}
	return common.EnvSlice(env), nil
}

// managedArgs appends the settings snapshot flags when the launch is
// managed.
func managedArgs(spec agent.Spec, argv []string) []string {
	if spec.SettingsSnapshot != "" {
		argv = append(argv, ManagedSettingsArgs(spec.SettingsSnapshot, DefaultRepoSettingsSources)...)
	}
	return argv
}

// Name is the adapter identifier.
const Name = "claude"

// namespace derives deterministic conversation IDs from sandbox IDs.
var namespace = uuid.MustParse("6f1c2a4e-3b7d-4c8e-9a1f-2d3e4f5a6b7c")

// Adapter implements agent.Adapter for Claude Code.
type Adapter struct {
	Binary string
	User   string
}

// New returns an adapter with default paths.
func New() *Adapter { return &Adapter{Binary: DefaultBinary, User: "dev"} }

// Name implements agent.Adapter.
func (a *Adapter) Name() string { return Name }

// Probe implements agent.Adapter.
func (a *Adapter) Probe(ctx context.Context, exec backend.Executor) (agent.Capabilities, error) {
	v, err := common.ProbeVersion(ctx, exec, a.Binary, a.User)
	if err != nil {
		return agent.Capabilities{}, err
	}
	return agent.Capabilities{Name: Name, Version: v, SupportsResume: true, DeterministicSandboxID: true, SupportsGracefulStop: false}, nil
}

// ConversationID derives the native ID for a sandbox and conversation
// generation. A new generation is only started by an explicit operator
// action, never because state looked missing.
func ConversationID(sandboxID, generation string) string {
	if generation == "" {
		generation = "1"
	}
	return uuid.NewSHA1(namespace, []byte(sandboxID+":"+generation)).String()
}

func (a *Adapter) ref(spec agent.Spec) agent.NativeSessionRef {
	return agent.NativeSessionRef{ID: ConversationID(spec.SandboxID, spec.Options["conversation_generation"]), Source: "smith-deterministic"}
}

// StartCommand implements agent.Adapter. A task (ADR-0015 Decision 3) is the
// initial prompt: `claude --session-id ID [flags] PROMPT` starts the
// interactive conversation with the prompt already submitted. The text goes
// through the root-staged launch document and syscall.Exec, never through a
// shell line, so newlines and quotes need no escaping.
func (a *Adapter) StartCommand(spec agent.Spec) (backend.Command, agent.NativeSessionRef, error) {
	if spec.SandboxID == "" || !path.IsAbs(spec.Workspace) || !path.IsAbs(spec.Home) {
		return backend.Command{}, agent.NativeSessionRef{}, ops.New(ops.CategoryInvalidInput, "claude adapter needs a sandbox id and absolute workspace and home")
	}
	ref := a.ref(spec)
	argv := []string{a.Binary, "--session-id", ref.ID}
	argv = append(argv, extraArgs(spec)...)
	argv = managedArgs(spec, argv)
	setupArgs := SetupArgs(spec)
	argv = append(argv, setupArgs...)
	if prompt := common.TaskPrompt(spec); prompt != "" {
		// --add-dir and --mcp-config take several values on 2.1.296 and would
		// swallow the prompt as one more; -- ends the options (measured,
		// docs/observations/agent-setup-spike.md).
		if len(setupArgs) > 0 {
			argv = append(argv, "--")
		}
		argv = append(argv, prompt)
	}
	env, err := a.launchEnv(spec)
	if err != nil {
		return backend.Command{}, agent.NativeSessionRef{}, err
	}
	return backend.Command{Argv: argv, Env: env, Cwd: spec.Workspace, User: a.User, TTY: true}, ref, nil
}

// ResumeCommand implements agent.Adapter. It never falls back to --continue.
func (a *Adapter) ResumeCommand(spec agent.Spec, ref agent.NativeSessionRef) (backend.Command, error) {
	if !uuidx.Valid(ref.ID) {
		return backend.Command{}, ops.New(ops.CategoryPrecondition, "resume unavailable: native conversation id is missing or malformed").
			WithRemediation("inspect the sandbox; start a new conversation only with an explicit request")
	}
	if !path.IsAbs(spec.Home) {
		return backend.Command{}, ops.New(ops.CategoryInvalidInput, "claude adapter needs an absolute home")
	}
	// No --model here: Claude Code resumes a conversation on the model of its
	// last answer, ahead of user settings and the --settings snapshot, so a
	// /model switch survives a restart. The configured model only picks the
	// model a new conversation starts with, and one without an answer
	// (HasAnswer), which would come back on the default.
	argv := []string{a.Binary, "--resume", ref.ID}
	if spec.Unanswered {
		argv = append(argv, extraArgs(spec)...)
	}
	argv = managedArgs(spec, argv)
	setupArgs := SetupArgs(spec)
	argv = append(argv, setupArgs...)
	if prompt := spec.ContinuePrompt; prompt != "" {
		// The prompt is Claude Code's [prompt] argument, which it sends as
		// the first turn of the resumed conversation; -- keeps the
		// multi-value setup flags from taking it, as on a start.
		if len(setupArgs) > 0 {
			argv = append(argv, "--")
		}
		argv = append(argv, common.PromptArg(prompt))
	}
	env, err := a.launchEnv(spec)
	if err != nil {
		return backend.Command{}, err
	}
	return backend.Command{Argv: argv, Env: env, Cwd: spec.Workspace, User: a.User, TTY: true}, nil
}

// CollectSandboxRef implements agent.Adapter; the ID is deterministic.
func (a *Adapter) CollectSandboxRef(_ context.Context, _ backend.Executor, spec agent.Spec) (agent.NativeSessionRef, error) {
	return a.ref(spec), nil
}

// TranscriptPath returns where Claude Code stores the conversation under the
// sandbox-local config root.
func TranscriptPath(home, workspace, id string) string {
	escaped := strings.ReplaceAll(workspace, "/", "-")
	return path.Join(ConfigDir(home), "projects", escaped, id+".jsonl")
}

// ValidateState implements agent.Adapter.
func (a *Adapter) ValidateState(ctx context.Context, exec backend.Executor, spec agent.Spec, ref agent.NativeSessionRef) error {
	if !uuidx.Valid(ref.ID) {
		return ops.New(ops.CategoryPrecondition, "native conversation id is malformed")
	}
	p := TranscriptPath(spec.Home, spec.Workspace, ref.ID)
	ok, err := common.FileExists(ctx, exec, a.User, p)
	if err != nil {
		return err
	}
	if !ok {
		return ops.New(ops.CategoryPrecondition, "conversation state not found at "+p).WithCode(agent.CodeStateMissing).
			WithRemediation("the persistent home may be missing or from a different sandbox; restore it, or start a fresh conversation with `smith agent resume NAME --new-conversation`")
	}
	return nil
}

// answerPatterns match a transcript line with an answer of a model. The
// order of the keys varies; the line Claude Code writes for a failed
// request has the model "<synthetic>" (measured on 2.1.358).
var answerPatterns = []string{`"type":"assistant".*"model":"[^<"]`, `"model":"[^<"].*"type":"assistant"`}

// HasAnswer implements agent.AnswerChecker.
func (a *Adapter) HasAnswer(ctx context.Context, exec backend.Executor, spec agent.Spec, ref agent.NativeSessionRef) (bool, error) {
	if !uuidx.Valid(ref.ID) {
		return false, ops.New(ops.CategoryPrecondition, "native conversation id is malformed")
	}
	p := TranscriptPath(spec.Home, spec.Workspace, ref.ID)
	res, err := exec.Exec(ctx, backend.Command{Argv: []string{"/usr/bin/grep", "-qE", "-e", answerPatterns[0], "-e", answerPatterns[1], "--", p}, User: a.User})
	if err != nil {
		return false, ops.Wrap(ops.CategoryBackend, err, "cannot read "+p)
	}
	if res.ExitCode > 1 {
		return false, ops.Newf(ops.CategoryBackend, "reading %s exited with %d", p, res.ExitCode)
	}
	return res.ExitCode == 0, nil
}

// RequestStop implements agent.Adapter.
func (a *Adapter) RequestStop(ctx context.Context, exec backend.Executor, spec agent.Spec) error {
	res, err := exec.Exec(ctx, common.StopCommand(a.User, common.PIDFromOptions(spec.Options), a.Binary))
	if err != nil {
		return ops.Wrap(ops.CategoryBackend, err, "stop signal failed")
	}
	if res.ExitCode != 0 && res.ExitCode != 1 {
		return ops.Newf(ops.CategoryBackend, "stop signal exited with %d", res.ExitCode)
	}
	return nil
}

// LoginFiles implements agent.LoginConsumer: Claude Code reads a claude.ai
// login from .credentials.json and the account from .claude.json, both in
// CLAUDE_CONFIG_DIR (ADR-0010; spike S1 of ADR-0026).
func (a *Adapter) LoginFiles(spec agent.Spec) (credentials, config string) {
	root := ConfigDir(spec.Home)
	return path.Join(root, ".credentials.json"), path.Join(root, ".claude.json")
}

// FirstRunFiles implements agent.FirstRunSeeder. Claude Code shows a theme
// chooser and a login-method chooser the first time it runs against an empty
// configuration directory, even when CLAUDE_CODE_OAUTH_TOKEN is set and valid:
// measured on 2.1.261, where `-p` runs authenticate fine while an interactive
// pane stops at the chooser. Anthropic documents neither a way to skip the
// flow nor the schema of this file, so the marker below is what the CLI itself
// writes once the flow is done, and nothing more: no account, no credential,
// no cached entitlement.
func (a *Adapter) FirstRunFiles(spec agent.Spec) map[string][]byte {
	return map[string][]byte{path.Join(ConfigDir(spec.Home), ".claude.json"): firstRunSeed(spec)}
}

// firstRunSeed renders the .claude.json marker. Besides the onboarding
// marker it pre-accepts the folder-trust dialog for the workspace root and
// every repository directory of the sandbox (spec.TrustPaths): Anthropic
// documents `projects["<path>"].hasTrustDialogAccepted` as the way to trust a
// folder by hand, and inside a sandbox the folder is the operator's own by
// construction, so the dialog would only stop a hands-off task (ADR-0010
// addendum, 2026-09-11). Trust is keyed per directory, and a repository
// nested in the workspace is not covered by the workspace entry, hence one
// entry per path.
func firstRunSeed(spec agent.Spec) []byte {
	doc := map[string]any{"hasCompletedOnboarding": true, "installMethod": "native", "autoUpdates": false}
	projects := map[string]any{}
	for _, p := range common.TrustedPaths(spec) {
		projects[p] = map[string]any{"hasTrustDialogAccepted": true}
	}
	if len(projects) > 0 {
		doc["projects"] = projects
	}
	out, _ := json.Marshal(doc)
	return append(out, '\n')
}

// LocatePersistentState implements agent.Adapter.
func (a *Adapter) LocatePersistentState(spec agent.Spec) []string {
	return []string{ConfigDir(spec.Home)}
}

// DescribeAuth implements agent.Adapter.
func (a *Adapter) DescribeAuth(spec agent.Spec) agent.AuthDescription {
	return agent.AuthDescription{
		Mechanism: "oauth login stored in home, or ANTHROPIC_API_KEY",
		Paths:     []string{path.Join(ConfigDir(spec.Home), ".credentials.json")},
		EnvVars:   []string{"ANTHROPIC_API_KEY"},
	}
}

// extraArgs passes through a small allowlist of launch options.
func extraArgs(spec agent.Spec) []string {
	var out []string
	if m := spec.Options["model"]; m != "" && isSafeToken(m) {
		out = append(out, "--model", m)
	}
	return out
}

func isSafeToken(s string) bool {
	if s == "" || len(s) > 64 {
		return false
	}
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '.', r == '_':
		default:
			return false
		}
	}
	return true
}

// SetupArgs hands the agent setup (ADR-0025 D5) to Claude Code: the
// directory whose .claude/skills and .claude/agents it watches and loads
// with their own names, the MCP servers and the plugins. The paths are in
// the read-only mount; nothing here is a secret.
func SetupArgs(spec agent.Spec) []string {
	s := spec.Setup
	if s == nil {
		return nil
	}
	var argv []string
	if s.ClaudeDir {
		argv = append(argv, "--add-dir", path.Join(s.Root, "claude"))
	}
	if s.MCP {
		argv = append(argv, "--mcp-config", path.Join(s.Root, "mcp.json"))
	}
	for _, p := range s.Plugins {
		argv = append(argv, "--plugin-dir", path.Join(s.Root, "claude", "plugins", p))
	}
	return argv
}
