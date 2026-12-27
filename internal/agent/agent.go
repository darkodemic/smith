// Package agent defines the adapter contract for coding agents. Smith manages
// the environment and the conversation identity; the adapter knows how one
// vendor CLI starts, resumes, stops and where it keeps state. Adapters never
// parse vendor transcripts as the primary resume mechanism.
package agent

import (
	"context"
	"time"

	"github.com/darkodemic/smith/internal/auth/secrets"
	"github.com/darkodemic/smith/internal/backend"
)

// Capabilities reports what a probed adapter supports in a given runtime.
type Capabilities struct {
	Name    string
	Version string
	// SupportsResume is true when the CLI can continue a conversation by ID.
	SupportsResume bool
	// DeterministicSandboxID is true when Smith can choose the native ID at
	// start (Claude Code --session-id, the fake adapter). Otherwise the ID is
	// collected after start.
	DeterministicSandboxID bool
	// SupportsGracefulStop is true when RequestStop can ask the agent to
	// finish cleanly instead of only signaling the process.
	SupportsGracefulStop bool
}

// Spec is the per-sandbox launch context handed to an adapter.
type Spec struct {
	SandboxID string
	Workspace string
	Home      string
	// Env carries approved environment for the agent process, for example
	// proxy settings. Secrets are never placed here by the sandbox service;
	// the resolved credential travels in Auth.
	Env map[string]string
	// Options are adapter-specific launch options validated by the adapter.
	Options map[string]string
	// Auth is the authorized credential for this launch, nil when the
	// adapter does not consume Smith-managed credentials. It is composed
	// into the launch environment by the adapter and never serialized.
	Auth *LaunchAuth
	// Telemetry is the environment that points the agent's OpenTelemetry
	// exporter at smithd's receiver (ADR-0026 D6); nil without one. The
	// agent's own environment wins over it.
	Telemetry map[string]string
	// EventsCommand is the in-runtime path of the helper that hands hook and
	// statusline input to smithd (ADR-0026 D5, D7); empty when the sandbox
	// has no egress proxy to reach smithd through.
	EventsCommand string
	// SettingsSnapshot is the in-runtime path of the service-owned settings
	// snapshot for a managed launch, empty when none applies.
	SettingsSnapshot string
	// Setup is the agent setup the launch mounts (ADR-0025), nil without one.
	Setup *SetupLaunch
	// Task is the operator's task text for a new conversation (ADR-0015
	// Decision 3); empty on a resume and when no task was given. TaskPath is
	// the in-runtime file the sandbox service wrote it to before the launch,
	// outside every repository, so an adapter can point the agent at the
	// file instead of carrying the whole text in argv. Neither is a secret,
	// and neither is serialized into logs or the journal by the service.
	Task     string
	TaskPath string
	// ContinuePrompt is the first prompt of a resumed conversation: the
	// automatic "continue" after a turn a usage limit interrupted (ADR-0026
	// D8). Empty on every other launch.
	ContinuePrompt string
	// Unanswered is set on the resume of a conversation without an answer
	// (AnswerChecker): the CLI has no model to continue it on, so the
	// adapter passes the start model, as for a new conversation.
	Unanswered bool
	// GitNote is what Smith tells the agent about git in this sandbox: commit
	// and tag signing with the staged key (ADR-0035, gitident.SigningNote).
	// Empty when nothing is signed. An adapter hands it to its agent the way
	// it hands over instructions; an adapter without such a way leaves it out.
	GitNote string
	// TrustPaths are the directories the agent may treat as trusted without
	// asking: the workspace root and every repository the sandbox clones
	// into it. The sandbox is the trust boundary (ADR-0010 addendum of
	// 2026-09-11), so an adapter pre-accepts its own folder-trust prompt for
	// them; nothing outside the sandbox is ever listed here.
	TrustPaths []string
}

// SetupLaunch is what the read-only setup mount holds for an adapter
// (ADR-0025). Secrets are the values of the variables the setup's MCP
// configuration references; like Auth they are composed into the launch
// environment by the adapter and never serialized or placed in Env.
type SetupLaunch struct {
	// Root is the mount path in the runtime.
	Root     string
	Setup    string
	Revision string
	// ClaudeDir is true when the setup has skills or agents for Claude Code
	// under Root/claude/.claude.
	ClaudeDir      bool
	Instructions   bool
	MCP            bool
	Plugins        []string
	PermissionMode string
	Secrets        map[string]secrets.Secret
	// MCPServers is the setup's mcpServers document for adapters that do
	// not read the mount's mcp.json themselves and translate it instead.
	MCPServers map[string]map[string]any
}

// SetupConsumer is implemented by adapters that take an agent setup's
// instructions and settings from their sandbox-local configuration
// (ADR-0025).
type SetupConsumer interface {
	// SetupHarness names the part of a setup the adapter reads: "claude"
	// or "codex".
	SetupHarness() string
	// SetupInstructions is the file the setup's instructions reach the agent
	// through, and whether Smith keeps an import block in it (true) or links
	// it to the instructions file in the mount (false).
	SetupInstructions(spec Spec) (target string, importBlock bool)
	// SetupSettingsFile is the JSON settings file whose keys a setup may own;
	// empty when the adapter takes no settings keys.
	SetupSettingsFile(spec Spec) string
}

// ConfigConsumer is implemented by adapters with a sandbox-local
// configuration root that Smith writes into before a launch: the Smith
// environment rule and the agent setup's instructions block and settings
// keys (ADR-0025).
type ConfigConsumer interface {
	// ConfigRoot is the sandbox-local configuration root inside Home.
	ConfigRoot(spec Spec) string
	// EnvironmentRule is the short Smith environment instruction seeded into
	// the reserved rules namespace; empty disables the seed.
	EnvironmentRule(spec Spec) (relPath string, content string)
}

// LaunchAuth is the resolved, authorized credential of one launch (pre-v1
// auth handover 11.1). Secret refuses default serialization.
type LaunchAuth struct {
	ProfileAlias string
	// Kind is claude-subscription, codex-subscription or a gateway kind.
	Kind string
	// Credential is the form of a claude-subscription credential: a login
	// travels as files (LoginConsumer) and Secret is empty; a setup-token
	// is Secret.
	Credential string
	Secret     secrets.Secret
	// BaseURL and Models are set for gateway kinds only.
	BaseURL string
	Models  map[string]string
	// DisableExperimentalBetas asks the adapter to keep its CLI's beta
	// fields and headers away from the gateway (T-0027).
	DisableExperimentalBetas bool
}

// EventReporter is implemented by adapters whose CLI reports the end of a
// turn, the conversation it is in and its statusline through commands Smith
// configures (ADR-0026 D5, D7; ADR-0005). EventSettings adds the hooks and the statusline for
// spec.EventsCommand to the settings snapshot and returns the statusline
// command the snapshot had, which the helper runs in turn, or "" without
// one.
type EventReporter interface {
	EventSettings(spec Spec, snapshot map[string]any) (inner string)
}

// LoginConsumer is implemented by adapters that take a claude.ai login as
// files in their configuration root instead of an environment variable
// (ADR-0026 D4). Smith writes the access token without the refresh token to
// the credentials file and the account block into the config file, and
// rewrites the credentials file whenever smithd refreshes the login.
type LoginConsumer interface {
	// LoginFiles names the absolute in-runtime paths of the credentials
	// file and of the config file that carries the account block.
	LoginFiles(spec Spec) (credentials, config string)
}

// CredentialFileConsumer is implemented by adapters that take a stored
// credential document as one file in the sandbox home, written as the
// sandbox user before every launch and read and rewritten by the agent
// itself (Codex's auth.json of a ChatGPT login, ADR-0032 D3 and D4). The
// file is taken out again when the sandbox launches with another
// credential.
type CredentialFileConsumer interface {
	// CredentialFile names the absolute in-runtime path of the file.
	CredentialFile(spec Spec) string
}

// FirstRunSeeder is implemented by adapters whose CLI runs an interactive
// first-run flow when its configuration directory is empty. The files are
// written under the sandbox home before the launch and only when they are
// absent, so a fresh sandbox starts the agent instead of asking the operator
// for a theme and a login method (T2 finding #78). Keys are the absolute
// in-runtime paths; the adapter owns their schema.
type FirstRunSeeder interface {
	FirstRunFiles(spec Spec) map[string][]byte
}

// ShellHelperName is the command an operator gets inside a sandbox to put
// the primary agent back in the current shell; the sandbox service writes
// it to ~/.local/bin on every launch.
const ShellHelperName = "smith-agent"

// Launcher is a command file an adapter wants in the sandbox home on every
// launch, and the symbolic link that points at it: a CLI that looks for a
// launcher of its own at a fixed place gets one that behaves (T-0028).
// Nothing in it is a credential; it is rewritten on every launch.
type Launcher struct {
	// Path is the absolute path of the executable script, Content its text.
	Path    string
	Content []byte
	// Link is the absolute path of the symbolic link to Path; empty for
	// none.
	Link string
}

// HomeLauncher is implemented by adapters whose CLI expects a launcher of
// its own in the sandbox home and complains when it is missing.
type HomeLauncher interface {
	HomeLauncher(spec Spec) Launcher
}

// ManagedSettings describes the configuration a CLI applies above every
// other source, which a managed launch therefore has to read before it
// trusts its own snapshot (T-0026): the main file, the directory whose
// *.json drop-ins are merged after it, and files whose presence alone is
// worth a note to the operator, each with the note.
type ManagedSettings struct {
	File      string
	DropInDir string
	Noted     map[string]string
}

// ManagedGuard is implemented by adapters whose CLI has such a managed
// layer. The launch reads the files as the sandbox user and refuses the
// launch when a document would override what the launch pins; it never
// merges them into the snapshot, the CLI applies them itself.
type ManagedGuard interface {
	ManagedSettings(spec Spec) ManagedSettings
	// ManagedConflicts returns the offending keys of one managed document
	// for this launch: what SettingsConflicts refuses, plus the locks that
	// break a managed launch.
	ManagedConflicts(spec Spec, doc map[string]any) []string
}

// AuthConsumer is implemented by adapters whose launches carry a
// Smith-managed credential. Adapters without it (fake, codex) are launched
// as before and never enter auth resolution (C48).
type AuthConsumer interface {
	// AuthEnv composes the vendor environment for the credential. The keys
	// are loggable; the values are not.
	AuthEnv(auth LaunchAuth) (map[string]string, error)
	// EnvConflicts lists approved-environment keys that would compete with
	// the managed credential or routing and must be refused.
	EnvConflicts(env map[string]string) []string
}

// ModelRouter is implemented by adapters whose start model has to agree
// with the model map of a gateway profile (T-0024). RouteModel returns the
// model argument the launch passes: the model itself when the route knows
// it or when it is a role name the adapter resolves through the map's
// environment, empty when the map's primary already carries it, and an
// error with the code MODEL_NOT_IN_ROUTE when the route does not know it.
// Without a gateway profile the model passes unchanged.
type ModelRouter interface {
	RouteModel(model string, auth LaunchAuth) (string, error)
}

// SettingsGuard is implemented by adapters whose CLI reads settings files
// that could redirect auth or routing (Claude Code). The sandbox service
// reads the candidate files, asks for conflicts and stages a snapshot.
type SettingsGuard interface {
	// SettingsFiles lists the files to read, relative to workspace and home.
	SettingsFiles(spec Spec) []string
	// SettingsConflicts returns the offending keys of one settings document.
	SettingsConflicts(doc map[string]any) []string
	// MergeSettings produces the snapshot from the documents in precedence
	// order (lowest first). The result carries no credential.
	MergeSettings(docs []map[string]any) map[string]any
	// SnapshotPins are the keys the snapshot pins above every native
	// settings source: helper commands disabled, the approved routing and
	// the sandbox's launch overrides. Values never include a credential.
	SnapshotPins(spec Spec) map[string]any
}

// NativeSessionRef is the vendor conversation identifier. It is opaque to
// Smith and stored verbatim in the registry.
type NativeSessionRef struct {
	ID         string
	Source     string
	RecordedAt time.Time
}

// AuthDescription tells the operator where an adapter keeps credentials so
// that exports can exclude them and runbooks can explain re-authentication.
type AuthDescription struct {
	Mechanism string
	Paths     []string
	EnvVars   []string
}

// PersistentState describes the durable vendor state of an adapter for
// backup, export and migration planning.
type PersistentState struct {
	// DurablePaths must survive recreate and enter full backups.
	DurablePaths []string
	// AuthExclusions are excluded from portable exports.
	AuthExclusions []string
	// BackupStrategy names the vendor-specific requirement, for example
	// "quiesced copy" or "sqlite backup api".
	BackupStrategy string
}

// PersistentStateDescriber is an optional adapter capability (BYO spec
// chapter 9). Export and migration use it when present and fall back to
// LocatePersistentState plus DescribeAuth otherwise.
type PersistentStateDescriber interface {
	DescribePersistentState(spec Spec) PersistentState
}

// CompatibilityRequest asks whether an adapter version supports a launch
// shape: the wire protocol, auth kind and model requirements of an inference
// route (pre-v1 auth and BYO specifications).
type CompatibilityRequest struct {
	Protocol string
	AuthKind string
	Model    string
}

// Compatibility is the adapter's answer: supported, unsupported or unknown,
// never a silent best effort.
type Compatibility struct {
	Status  string
	Reasons []string
}

// Compatibility statuses.
const (
	CompatibilitySupported   = "supported"
	CompatibilityUnsupported = "unsupported"
	CompatibilityUnknown     = "unknown"
)

// CompatibilityDescriber is an optional adapter capability consulted before
// a launch or switch that binds an inference route.
type CompatibilityDescriber interface {
	DescribeCompatibility(ctx context.Context, exec backend.Executor, req CompatibilityRequest) (Compatibility, error)
}

// LaunchPlan is the non-secret description of one agent launch: what will
// run, where, with which environment names. Secret values are delivered
// separately and never appear here, so the plan may be journalled.
type LaunchPlan struct {
	Argv    []string
	Cwd     string
	EnvKeys []string
	// StateRoot is the adapter's sandbox-local configuration root.
	StateRoot string
}

// LaunchPlanner is an optional adapter capability that renders the launch
// plan for explain and dry-run output without materializing anything.
type LaunchPlanner interface {
	PlanLaunch(spec Spec, ref NativeSessionRef) (LaunchPlan, error)
}

// AnswerChecker is an optional adapter capability for a CLI that resumes a
// conversation on the model of its last answer.
type AnswerChecker interface {
	// HasAnswer reports whether the saved state of a conversation holds an
	// answer of a model, a finished or an interrupted one.
	HasAnswer(ctx context.Context, exec backend.Executor, spec Spec, ref NativeSessionRef) (bool, error)
}

// CodeStateMissing marks a ValidateState error for state that does not
// exist at all, as opposed to state that is malformed or unreadable.
const CodeStateMissing = "conversation_state_missing"

// CodeConversationPending marks a CollectSandboxRef error of an agent that
// has not recorded its conversation yet, as opposed to one whose
// conversation cannot be told at all. Codex writes its conversation file at
// the first turn (0.171.0, T-0034), so a launch without a task has none
// until the operator sends a prompt. The caller keeps the launch and
// collects the ID later.
const CodeConversationPending = "conversation_pending"

// Adapter is implemented per vendor CLI plus the deterministic fake.
type Adapter interface {
	// Name is the stable adapter identifier used in configuration.
	Name() string
	// Probe checks that the CLI is present in the runtime and reports its
	// version and capabilities. It runs as the sandbox user.
	Probe(ctx context.Context, exec backend.Executor) (Capabilities, error)
	// StartCommand returns the command that starts a new conversation. When
	// the adapter can choose the native ID it returns it as well; otherwise
	// the returned ref is empty and CollectSandboxRef is called after start.
	StartCommand(spec Spec) (backend.Command, NativeSessionRef, error)
	// ResumeCommand returns the command that continues the given
	// conversation. It must never fall back to "resume the last one".
	ResumeCommand(spec Spec, ref NativeSessionRef) (backend.Command, error)
	// CollectSandboxRef obtains the native ID of a conversation that was
	// started without a deterministic ID. Options["started_at"] (RFC 3339)
	// is the launch time by the sandbox's clock, in the sandbox's zone. An
	// agent that has not recorded the conversation yet is an error with
	// the code CodeConversationPending; the caller asks again later with
	// the same launch time.
	CollectSandboxRef(ctx context.Context, exec backend.Executor, spec Spec) (NativeSessionRef, error)
	// ValidateState checks that the persistent state for ref exists and is
	// usable. Missing or corrupt state is an error; a silent new
	// conversation is never an acceptable substitute. State that does not
	// exist at all carries the code CodeStateMissing, so the caller can tell
	// a conversation that never got a message (finding #93) from one that is
	// damaged.
	ValidateState(ctx context.Context, exec backend.Executor, spec Spec, ref NativeSessionRef) error
	// RequestStop asks the running agent to stop cleanly.
	RequestStop(ctx context.Context, exec backend.Executor, spec Spec) error
	// LocatePersistentState lists paths under Home that hold conversation
	// state and must survive recreate and enter full backups.
	LocatePersistentState(spec Spec) []string
	// DescribeAuth lists where credentials live for this adapter.
	DescribeAuth(spec Spec) AuthDescription
}
