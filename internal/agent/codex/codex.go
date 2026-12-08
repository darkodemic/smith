// Package codex adapts the OpenAI Codex CLI. A task starts the conversation
// as Codex's [PROMPT] argument (ADR-0015 Decision 3). Codex does not accept a
// caller chosen conversation ID, so the adapter collects the ID after start
// from the name of the rollout file under CODEX_HOME/sessions (the UUID is
// part of the file name; the file content is never parsed) and continues it
// with "codex resume <id>". Codex writes that file at the conversation's
// first turn (0.171.0; earlier versions wrote it at start), so a launch
// without a task has no ID until the first prompt, and the collection says
// so with agent.CodeConversationPending (T-0034). The terminal provider's
// agent_session report, when available, takes precedence and is recorded
// with its own source.
package codex

import (
	"context"
	"path"
	"regexp"
	"strings"
	"time"

	"github.com/darkodemic/smith/internal/agent"
	"github.com/darkodemic/smith/internal/agent/common"
	"github.com/darkodemic/smith/internal/auth"
	"github.com/darkodemic/smith/internal/backend"
	"github.com/darkodemic/smith/internal/config"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/uuidx"
)

// DefaultBinary is the pinned, root-owned install path in the image.
const DefaultBinary = "/usr/local/bin/codex"

// Name is the adapter identifier.
const Name = "codex"

var rolloutRE = regexp.MustCompile(`rollout-[0-9T:-]+-([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})\.jsonl$`)

// Adapter implements agent.Adapter for Codex.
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
	return agent.Capabilities{Name: Name, Version: v, SupportsResume: true, DeterministicSandboxID: false}, nil
}

// CodexHome returns CODEX_HOME for the sandbox.
func CodexHome(home string) string { return path.Join(home, ".codex") }

// SessionsDir returns where Codex keeps its rollout files, one directory per
// day below it. The name is Codex's own; the session-to-sandbox rename of
// ADR-0015 had turned it into "sandboxes", where Codex never writes.
func SessionsDir(home string) string { return path.Join(CodexHome(home), "sessions") }

// env composes the launch environment: the approved sandbox environment,
// the configuration root, the setup's secrets and, for a managed launch,
// the credential (AuthEnv). In a managed launch approved variables that
// compete with the credential or its routing are refused; an unmanaged
// launch keeps the approved environment.
func (a *Adapter) env(spec agent.Spec) ([]string, error) {
	if spec.Auth != nil {
		if conflicts := a.EnvConflicts(spec.Env); len(conflicts) > 0 {
			return nil, ops.Newf(ops.CategoryPolicy, "sandbox environment sets %s, which the managed launch controls", strings.Join(conflicts, ", ")).
				WithCode(auth.CodeConfigConflict).WithRemediation("remove the variable from the sandbox and use an auth profile")
		}
	}
	env := map[string]string{}
	for k, v := range spec.Env {
		env[k] = v
	}
	env["CODEX_HOME"] = CodexHome(spec.Home)
	if spec.Setup != nil {
		// Setup secrets reach Codex by name (bearer_token_env_var, env_vars);
		// none may replace a variable the launch already sets.
		for k, v := range spec.Setup.Secrets {
			if _, taken := env[k]; taken {
				return nil, ops.Newf(ops.CategoryPolicy, "setup secret %s would replace a variable the launch already sets", k)
			}
			env[k] = string(v.Bytes())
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

// launchArgs opens every launch, start and resume alike: the policy
// overrides (policy.go), the route's provider when the launch is managed
// (auth.go) and the setup's MCP overrides.
func (a *Adapter) launchArgs(spec agent.Spec) []string {
	argv := append([]string{a.Binary}, policyOverrides...)
	argv = append(argv, providerOverrides(spec.Auth)...)
	argv = append(argv, setupOverrides(spec)...)
	return append(argv, noteOverrides(spec)...)
}

// noteOverrides hands the launch's git note (commit and tag signing,
// ADR-0035) to Codex as developer_instructions, "additional developer
// instructions injected into the session" in the configuration reference.
// Codex has no file Smith could write the note into: its global AGENTS.md
// is the agent setup's or the sandbox's own. An override wins over a
// developer_instructions in the sandbox's own config.toml for the launch.
func noteOverrides(spec agent.Spec) []string {
	if spec.GitNote == "" {
		return nil
	}
	return []string{"-c", "developer_instructions=" + tomlBasicString(spec.GitNote)}
}

// startModel is the model of a launch, --model on a start and a config
// override on a resume: the sandbox policy's model when it names one, else
// the route's primary for a managed launch (RouteModel dropped the role;
// Codex has no variable that carries it).
func startModel(spec agent.Spec) string {
	if m := spec.Options["model"]; m != "" {
		return m
	}
	if spec.Auth != nil && spec.Auth.Kind == auth.KindOpenAIGateway {
		return spec.Auth.Models[auth.RolePrimary]
	}
	return ""
}

// StartCommand implements agent.Adapter. Every launch opens with the
// policy overrides (policy.go), the route's provider for a managed launch
// (auth.go), then the setup's MCP overrides and the model. A task is the
// initial prompt: `codex [options] -- PROMPT` opens the conversation with
// it submitted. The returned ref is empty; the ID is collected after start.
func (a *Adapter) StartCommand(spec agent.Spec) (backend.Command, agent.NativeSessionRef, error) {
	if spec.SandboxID == "" || !path.IsAbs(spec.Workspace) || !path.IsAbs(spec.Home) {
		return backend.Command{}, agent.NativeSessionRef{}, ops.New(ops.CategoryInvalidInput, "codex adapter needs a sandbox id and absolute workspace and home")
	}
	argv := a.launchArgs(spec)
	if m := startModel(spec); m != "" && config.IsModelToken(m) {
		argv = append(argv, "--model", m)
	}
	if prompt := common.TaskPrompt(spec); prompt != "" {
		// -- ends the options before the prompt, so no option can take the
		// text as its value; the text itself rides in the staged launch
		// document and needs no escaping.
		argv = append(argv, "--", prompt)
	}
	env, err := a.env(spec)
	if err != nil {
		return backend.Command{}, agent.NativeSessionRef{}, err
	}
	return backend.Command{Argv: argv, Env: env, Cwd: spec.Workspace, User: a.User, TTY: true}, agent.NativeSessionRef{}, nil
}

// ResumeCommand implements agent.Adapter. It never uses --last. The first
// prompt of a continued conversation, when the launch has one, is the
// [PROMPT] argument of `codex resume`, after the id. The model rides along
// as a config override: Codex resumes with the configured default model,
// not with the one the rollout records (0.164.0, spike S9 online, 13
// November 2026), and `-c model` is the form every resume accepts, where
// `codex exec resume` has no --model.
func (a *Adapter) ResumeCommand(spec agent.Spec, ref agent.NativeSessionRef) (backend.Command, error) {
	if !uuidx.Valid(ref.ID) {
		return backend.Command{}, ops.New(ops.CategoryPrecondition, "resume unavailable: native conversation id is missing or malformed").
			WithRemediation("inspect the sandbox; start a new conversation only with an explicit request")
	}
	argv := a.launchArgs(spec)
	if m := startModel(spec); m != "" && config.IsModelToken(m) {
		argv = append(argv, "-c", "model="+tomlBasicString(m))
	}
	argv = append(argv, "resume", ref.ID)
	if prompt := spec.ContinuePrompt; prompt != "" {
		argv = append(argv, common.PromptArg(prompt))
	}
	env, err := a.env(spec)
	if err != nil {
		return backend.Command{}, err
	}
	return backend.Command{Argv: argv, Env: env, Cwd: spec.Workspace, User: a.User, TTY: true}, nil
}

// launchSlack is how far before the launch time a rollout's own time may
// lie. The launch time is read from the sandbox's clock right before the
// launch and the rollout carries the start of its Codex process, so the two
// differ by a truncated second at most. Anything wider would take a
// conversation that ended a moment before this launch for the new one.
const launchSlack = 2 * time.Second

// CollectSandboxRef implements agent.Adapter. A rollout file carries the
// start time of its Codex process in its name, whenever the file itself is
// written, as the sandbox's local wall-clock time (OffsetDateTime::now_local
// in codex-rs/rollout/src/recorder.rs, read on 22 November 2026). The launch
// time in Options["started_at"] (RFC 3339) comes from the same clock and
// carries the sandbox's zone, in which the names are read. The conversation
// of a launch is the earliest rollout that is not older than the launch:
// older ones belong to earlier conversations in the same home. A Codex
// somebody starts by hand in the sandbox after the launch is told apart
// only once this launch's own rollout exists; until then its conversation
// would be taken, which is why the caller gives the launch up as soon as
// its agent has ended without one. Without a launch time the adapter
// refuses to guess. No such rollout yet is the code
// agent.CodeConversationPending.
func (a *Adapter) CollectSandboxRef(ctx context.Context, exec backend.Executor, spec agent.Spec) (agent.NativeSessionRef, error) {
	startedAt, err := time.Parse(time.RFC3339, spec.Options["started_at"])
	if err != nil {
		return agent.NativeSessionRef{}, ops.New(ops.CategoryPrecondition, "cannot collect the codex conversation id without the launch time").
			WithRemediation("the sandbox service must record started_at when it launches the agent")
	}
	files, err := common.Glob(ctx, exec, a.User, SessionsDir(spec.Home), "rollout-*.jsonl")
	if err != nil {
		return agent.NativeSessionRef{}, err
	}
	id, earliest := "", time.Time{}
	for _, f := range files {
		m := rolloutRE.FindStringSubmatch(path.Base(f))
		if m == nil {
			continue
		}
		// A name whose time cannot be read cannot be placed after the
		// launch, so it is never taken for this launch's conversation.
		ts, ok := rolloutTime(path.Base(f), startedAt.Location())
		if !ok || ts.Before(startedAt.Add(-launchSlack)) {
			continue
		}
		if id == "" || ts.Before(earliest) {
			id, earliest = m[1], ts
		}
	}
	if id == "" {
		return agent.NativeSessionRef{}, ops.New(ops.CategoryPrecondition, "no codex conversation recorded since launch").WithCode(agent.CodeConversationPending).
			WithRemediation("Codex records a conversation at its first turn; the id is collected after the first prompt")
	}
	return agent.NativeSessionRef{ID: id, Source: "codex-rollout-filename", RecordedAt: time.Now().UTC()}, nil
}

var rolloutTS = regexp.MustCompile(`^rollout-(\d{4}-\d{2}-\d{2}T\d{2}-\d{2}-\d{2})-`)

// rolloutTime reads the time in a rollout's name as wall-clock time in loc.
func rolloutTime(name string, loc *time.Location) (time.Time, bool) {
	m := rolloutTS.FindStringSubmatch(name)
	if m == nil {
		return time.Time{}, false
	}
	t, err := time.ParseInLocation("2006-01-02T15-04-05", m[1], loc)
	if err != nil {
		return time.Time{}, false
	}
	return t, true
}

// ValidateState implements agent.Adapter.
func (a *Adapter) ValidateState(ctx context.Context, exec backend.Executor, spec agent.Spec, ref agent.NativeSessionRef) error {
	if !uuidx.Valid(ref.ID) {
		return ops.New(ops.CategoryPrecondition, "native conversation id is malformed")
	}
	files, err := common.Glob(ctx, exec, a.User, SessionsDir(spec.Home), "rollout-*-"+ref.ID+".jsonl")
	if err != nil {
		return err
	}
	if len(files) == 0 {
		return ops.New(ops.CategoryPrecondition, "conversation state for "+ref.ID+" not found under "+SessionsDir(spec.Home)).WithCode(agent.CodeStateMissing).
			WithRemediation("the persistent home may be missing or from a different sandbox; restore it or start a new conversation explicitly")
	}
	return nil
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

// LocatePersistentState implements agent.Adapter.
func (a *Adapter) LocatePersistentState(spec agent.Spec) []string {
	return []string{CodexHome(spec.Home)}
}

// DescribeAuth implements agent.Adapter.
func (a *Adapter) DescribeAuth(spec agent.Spec) agent.AuthDescription {
	return agent.AuthDescription{
		Mechanism: "a key of an openai-responses route delivered as " + GatewayKeyEnv + " for the launch's model provider (ADR-0032 D3), or a ChatGPT login stored in CODEX_HOME",
		Paths:     []string{path.Join(CodexHome(spec.Home), "auth.json")},
		EnvVars:   []string{GatewayKeyEnv, "OPENAI_API_KEY"},
	}
}

// IsRolloutName reports whether a file name looks like a Codex rollout.
func IsRolloutName(name string) bool { return rolloutRE.MatchString(strings.TrimSpace(name)) }
