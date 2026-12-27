package sandbox

import (
	"context"
	"encoding/json"
	"log/slog"
	"path"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/darkodemic/smith/internal/agent"
	"github.com/darkodemic/smith/internal/agentsetup"
	"github.com/darkodemic/smith/internal/auth"
	"github.com/darkodemic/smith/internal/backend"
	"github.com/darkodemic/smith/internal/config"
	"github.com/darkodemic/smith/internal/gitident"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/project"
	"github.com/darkodemic/smith/internal/store"
)

// OpContext identifies who asked and lets a retried request find its
// recorded outcome through the idempotency key.
type OpContext struct {
	Principal      string
	IdempotencyKey string
	Deadline       time.Time
	// Sensitive marks a request whose parameters carry secrets; the journal
	// records only a placeholder for it (control.Sensitive).
	Sensitive bool
}

// StartOptions tune Start and Resume.
type StartOptions struct {
	// NoAgent brings up the runtime and its services without starting or
	// resuming the primary agent.
	NoAgent bool
	// AuthProfile is an explicit profile alias for adapters that consume
	// Smith-managed credentials; it must be granted to the sandbox's project.
	AuthProfile string
	// NewConversation drops the recorded native conversation and starts a
	// new one instead of resuming. Without it a sandbox whose first launch
	// never wrote agent state can never be resumed (T2 finding #75).
	NewConversation bool
	// Task replaces the sandbox's recorded task text before the agent is
	// launched (ADR-0015 Decision 3). Empty keeps the recorded one.
	Task string
	// ByRotation marks a launch account rotation asked for (the resume on
	// the previous login after a failed move): the binding it records is
	// auth.SourceRotation, a soft one, not the operator's override.
	ByRotation bool
}

// DestroyOptions tune Destroy.
type DestroyOptions struct {
	// Purge deletes persistent data and identities. Without it only the
	// runtime is removed.
	Purge bool
}

// SandboxInfo is the full view of a sandbox returned by lifecycle commands.
type SandboxInfo struct {
	Sandbox  store.Sandbox          `json:"sandbox"`
	Run      *store.Run             `json:"run,omitempty"`
	Agent    *store.AgentBinding    `json:"agent,omitempty"`
	Access   *store.AccessBinding   `json:"access,omitempty"`
	Terminal *store.TerminalBinding `json:"terminal,omitempty"`
	// TerminalProvider is the terminal provider of the sandbox's policy
	// (ADR-0038 D3): herdr-tui or herdr-core for an interactive sandbox,
	// empty for a headless one. Terminal is what the last agent start
	// recorded; this is what the next start and an attach use.
	TerminalProvider string                 `json:"terminal_provider,omitempty"`
	Runtime          *backend.RuntimeStatus `json:"runtime,omitempty"`
	Auth             *AuthInfo              `json:"auth,omitempty"`
	Setup            *SetupInfo             `json:"setup,omitempty"`
	Rotation         *RotationInfo          `json:"rotation,omitempty"`
	Volumes          []string               `json:"volumes"`
	// Repos is what the workspace init did with each repository of the
	// policy, in policy order; Task describes the recorded task text
	// (ADR-0015 Decisions 1 and 3).
	Repos []store.SandboxRepo `json:"repos,omitempty"`
	Task  *TaskInfo           `json:"task,omitempty"`
	// Transfers are the most recent files moved in or out with `smith put`
	// and `smith get` (ADR-0016), newest first; metadata only.
	Transfers []*store.SandboxTransfer `json:"transfers,omitempty"`
	// GitIdentity is whom the sandbox's commits name (ADR-0021 D7): per
	// forge host and the default; absent when nothing sets one.
	GitIdentity *gitident.Plan `json:"git_identity,omitempty"`
	// Warnings are what the checks of an explicit `smith inspect` found
	// inside the running sandbox (InspectChecked); every other result
	// leaves them out.
	Warnings []string `json:"warnings,omitempty"`
}

// Summary is one row of `smith list`.
type Summary struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	// Project is the project name or label the sandbox was created with;
	// the CLI filters `smith list` by it in a project context (ADR-0018 D7).
	Project string `json:"project,omitempty"`
	Runtime string `json:"runtime"`
	// Agent is the agent's state; Adapter names the coding agent (claude,
	// codex, fake) the sandbox was created for, "" before a binding exists.
	Agent   string `json:"agent"`
	Adapter string `json:"adapter,omitempty"`
	Access  string `json:"access"`
	// Auth is the profile alias bound to the agent, "unconfigured" for an
	// adapter that consumes credentials without a binding, "" otherwise.
	Auth    string `json:"auth,omitempty"`
	Backend string `json:"backend"`
	// Terminal is the sandbox's terminal provider (ADR-0038 D3); empty for
	// a headless sandbox.
	Terminal     string    `json:"terminal,omitempty"`
	LastActivity time.Time `json:"last_activity"`
	// OlderImage is true when the sandbox's image reference names a newer
	// image now than the one the sandbox runs, as after an image refresh
	// (ADR-0027 D5); `smith upgrade` moves it.
	OlderImage bool `json:"older_image,omitempty"`
}

// DestroyResult reports what Destroy removed, or what PurgePlan would remove.
type DestroyResult struct {
	SandboxID       string   `json:"sandbox_id"`
	Name            string   `json:"name"`
	RuntimeRemoved  bool     `json:"runtime_removed"`
	VolumesRemoved  []string `json:"volumes_removed,omitempty"`
	SandboxDeleted  bool     `json:"sandbox_deleted"`
	IdentityRemoved bool     `json:"identity_removed"`
}

// ReconcileReport describes what a reconciliation observed and repaired.
type ReconcileReport struct {
	Sandboxes        []SandboxReconcile   `json:"sandboxes"`
	Orphans          []backend.RuntimeRef `json:"orphans,omitempty"`
	OperationsFailed int                  `json:"operations_failed"`
	LocksExpired     int                  `json:"locks_expired"`
	// EgressTokensSwept counts proxy tokens removed because no running
	// sandbox owned them (ADR-0009).
	EgressTokensSwept int `json:"egress_tokens_swept,omitempty"`
}

// SandboxReconcile is one sandbox's reconciliation outcome.
type SandboxReconcile struct {
	SandboxID      string       `json:"sandbox_id"`
	Name           string       `json:"name"`
	Previous       RuntimeState `json:"previous"`
	Observed       RuntimeState `json:"observed"`
	RuntimeMissing bool         `json:"runtime_missing,omitempty"`
	AgentObserved  AgentState   `json:"agent_observed"`
	AccessObserved AccessState  `json:"access_observed,omitempty"`
	AccessError    string       `json:"access_error,omitempty"`
	// Skipped says why the sandbox was left alone: an operation holds its
	// lock, so that operation owns the state and reconcile must not write
	// over it. Observed then repeats Previous.
	Skipped string `json:"skipped,omitempty"`
	// Error is a backend failure for this one sandbox (its runtime could
	// not be inspected). The other sandboxes are still reconciled.
	Error string `json:"error,omitempty"`
}

// Options configure a Service.
type Options struct {
	Store   *store.Store
	Backend backend.Backend
	// Images is the backend that holds the container images and the helper
	// containers, for gc and the image status; defaults to Backend. A daemon
	// with several backends passes the container member of its Set.
	Images   backend.Backend
	Adapters map[string]agent.Adapter
	Launcher AgentLauncher
	// TerminalLauncher runs the primary agent in the terminal provider's
	// pane for interactive sandboxes; headless sandboxes always use Launcher.
	TerminalLauncher AgentLauncher
	// TerminalLaunchers are the launchers by terminal provider identifier
	// (ADR-0038 D3). A provider without an entry gets TerminalLauncher.
	TerminalLaunchers map[string]AgentLauncher
	Config            *config.Config
	// Access owns SSH identities, grants and ingress relays. It is required
	// for the interactive profile; without it interactive sandboxes are
	// refused at create time rather than started without SSH access.
	Access *AccessManager
	// Egress publishes the per-sandbox proxy token and environment
	// (ADR-0009). Nil leaves restricted-egress sandboxes with no proxy
	// variables, which is what a development daemon without smith-egress
	// wants.
	Egress *EgressManager
	// Auth and Projects resolve and authorize credentials for adapters that
	// consume them. Without them such adapters cannot be launched.
	Auth     *auth.Service
	Projects *project.Service
	// Setups serves agent setups (ADR-0025); nil disables them.
	Setups *agentsetup.Service
	// Holder identifies this daemon instance in persisted locks.
	Holder string
	// LockTTL bounds how long a crashed daemon's lock blocks a sandbox.
	LockTTL time.Duration
	// StopGrace is the runtime stop grace period; AgentStopGrace bounds the
	// cooperative agent stop before the process is killed.
	StopGrace      time.Duration
	AgentStopGrace time.Duration
	// PollInterval is the agent observation interval during stops.
	PollInterval time.Duration
	Now          func() time.Time
	NewID        func() string
	// Logger receives the service's own log lines; nil means slog.Default.
	Logger *slog.Logger
	// CloneTimeout bounds one repository clone at start (ADR-0015 M10b);
	// zero means DefaultCloneTimeout.
	CloneTimeout time.Duration
}

// Service orchestrates the lifecycle. All public methods are safe for
// concurrent use; operations on the same sandbox are serialized.
type Service struct {
	store          *store.Store
	backend        backend.Backend
	images         backend.Backend
	adapters       map[string]agent.Adapter
	launcher       AgentLauncher
	terminal       AgentLauncher
	terminals      map[string]AgentLauncher
	access         *AccessManager
	egress         *EgressManager
	auth           *auth.Service
	projects       *project.Service
	setups         *agentsetup.Service
	cfg            *config.Config
	holder         string
	lockTTL        time.Duration
	stopGrace      time.Duration
	agentStopGrace time.Duration
	pollInterval   time.Duration
	now            func() time.Time
	newID          func() string
	log            *slog.Logger
	cloneTimeout   time.Duration
	locks          sync.Map
	// reports holds, per sandbox, what its agent says about its
	// conversation until the binding says it too.
	reportMu    sync.Mutex
	reports     map[string]*agentReports
	followWaits []time.Duration
	// nameMu serializes choosing a sandbox name with inserting it, so two
	// nameless creates of one project never pick the same `<project>-<n>`.
	nameMu sync.Mutex
}

// New validates options and returns a Service.
func New(o Options) (*Service, error) {
	if o.Store == nil || o.Backend == nil || o.Config == nil {
		return nil, ops.New(ops.CategoryInvalidInput, "sandbox service needs a store, a backend and a configuration")
	}
	if len(o.Adapters) == 0 {
		return nil, ops.New(ops.CategoryInvalidInput, "sandbox service needs at least one agent adapter")
	}
	s := &Service{
		store: o.Store, backend: o.Backend, images: firstBackend(o.Images, o.Backend), adapters: o.Adapters, launcher: o.Launcher, terminal: o.TerminalLauncher, terminals: o.TerminalLaunchers, access: o.Access, egress: o.Egress, cfg: o.Config,
		auth: o.Auth, projects: o.Projects, setups: o.Setups,
		holder: o.Holder, lockTTL: o.LockTTL, stopGrace: o.StopGrace, agentStopGrace: o.AgentStopGrace,
		pollInterval: o.PollInterval, now: o.Now, newID: o.NewID, log: o.Logger, cloneTimeout: o.CloneTimeout,
		reports: map[string]*agentReports{}, followWaits: defaultFollowWaits,
	}
	if s.setups != nil {
		// A published revision reaches running sandboxes at once.
		s.setups.SetPublishHook(s.refreshSetup)
		// Setup messages and views name sandboxes, not their IDs.
		s.setups.SetSandboxNames(func(ctx context.Context, id string) string {
			if sb, err := s.store.GetSandbox(ctx, id); err == nil {
				return sb.Name
			}
			return ""
		})
	}
	if s.log == nil {
		s.log = slog.Default()
	}
	if s.cloneTimeout <= 0 {
		s.cloneTimeout = DefaultCloneTimeout
	}
	if s.launcher == nil {
		s.launcher = SupervisorLauncher{}
	}
	if s.holder == "" {
		s.holder = "smithd-" + uuid.NewString()[:8]
	}
	if s.lockTTL <= 0 {
		s.lockTTL = 10 * time.Minute
	}
	if s.stopGrace <= 0 {
		s.stopGrace = 30 * time.Second
	}
	if s.agentStopGrace <= 0 {
		s.agentStopGrace = 30 * time.Second
	}
	if s.pollInterval <= 0 {
		s.pollInterval = 250 * time.Millisecond
	}
	if s.now == nil {
		s.now = time.Now
	}
	if s.newID == nil {
		s.newID = uuid.NewString
	}
	return s, nil
}

// ---- helpers ----------------------------------------------------------------

func (s *Service) adapter(name string) (agent.Adapter, error) {
	ad, ok := s.adapters[name]
	if !ok {
		return nil, ops.Newf(ops.CategoryInvalidInput, "agent adapter %q is not available", name).
			WithRemediation("use one of the configured adapters: " + strings.Join(s.adapterNames(), ", "))
	}
	return ad, nil
}

// ValidateAdapter reports whether this daemon runs the named agent adapter.
func (s *Service) ValidateAdapter(name string) error {
	_, err := s.adapter(name)
	return err
}

func (s *Service) adapterNames() []string {
	out := make([]string, 0, len(s.adapters))
	for name := range s.adapters {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

func (s *Service) probe(ctx context.Context) (backend.Capabilities, error) {
	caps, err := s.backend.Probe(ctx)
	if err != nil {
		return caps, ops.Wrap(ops.CategoryPrecondition, err, "backend probe failed: "+err.Error()).
			WithRemediation("run smith doctor and check the rootless daemon")
	}
	if s.cfg.Runtime.RequireRootless && !caps.Rootless {
		return caps, ops.New(ops.CategoryPrecondition, "backend is not rootless; refusing to create workloads").
			WithRemediation("point the daemon at the dedicated rootless Docker endpoint")
	}
	return caps, nil
}

func volumeNames(sandboxID string) (workspace, home string) {
	return "smith-" + sandboxID + "-workspace", "smith-" + sandboxID + "-home"
}

// sandboxVolumes returns the volumes a sandbox owns. The names recorded at
// create time win, because those are the ones `destroy --purge` removes;
// recomputing them here would let a change to the naming scheme mount one
// set and delete another, leaking the first. The computed names are only a
// fallback for rows written before the columns existed.
func sandboxVolumes(sess *store.Sandbox) (workspace, home string) {
	workspace, home = sess.WorkspaceVolume, sess.HomeVolume
	if workspace == "" || home == "" {
		cw, ch := volumeNames(sess.ID)
		if workspace == "" {
			workspace = cw
		}
		if home == "" {
			home = ch
		}
	}
	return workspace, home
}

func (s *Service) loadPolicy(sess *store.Sandbox) (Policy, error) {
	var p Policy
	if err := json.Unmarshal(sess.Policy, &p); err != nil {
		return p, ops.Wrap(ops.CategoryInternal, err, "stored sandbox policy is corrupt")
	}
	if dropped := p.normalizeLegacyRepo(); dropped != "" {
		s.log.Warn("stored policy carries a repo_url that is not a usable https clone URL; it is ignored", "sandbox", sess.Name, "repo_url", dropped)
	}
	return p, nil
}

func (s *Service) sandboxByName(ctx context.Context, name string) (*store.Sandbox, error) {
	sess, err := s.store.GetSandboxByName(ctx, name)
	if err != nil {
		return nil, err
	}
	if sess.DesiredRuntimeState == string(RuntimeDeleted) {
		return nil, ops.Newf(ops.CategoryNotFound, "sandbox %s has been deleted", name).
			WithRemediation("the purge of this sandbox did not finish; `smith destroy " + name + " --purge` completes it")
	}
	return sess, nil
}

// sandboxForPurge resolves a sandbox for `destroy --purge`, accepting a row
// an earlier purge marked DELETED but did not remove: the daemon died, or
// the SSH identity could not be removed, between the mark and the delete.
// Such a row is invisible to every other command, holds the name, and only
// a purge may finish it.
func (s *Service) sandboxForPurge(ctx context.Context, name string) (*store.Sandbox, error) {
	sess, err := s.sandboxByName(ctx, name)
	if err == nil || ops.CategoryOf(err) != ops.CategoryNotFound {
		return sess, err
	}
	raw, rerr := s.store.GetSandboxByName(ctx, name)
	if rerr != nil || raw.DesiredRuntimeState != string(RuntimeDeleted) {
		return nil, err
	}
	return raw, nil
}

func (s *Service) latestRun(ctx context.Context, sandboxID string) (*store.Run, error) {
	run, err := s.store.LatestRun(ctx, sandboxID)
	if ops.CategoryOf(err) == ops.CategoryNotFound {
		return nil, nil
	}
	return run, err
}

func runtimeRef(sess *store.Sandbox, run *store.Run) (backend.RuntimeRef, bool) {
	if run == nil || run.RuntimeID == "" {
		return backend.RuntimeRef{}, false
	}
	return backend.RuntimeRef{ID: run.RuntimeID, SandboxID: sess.ID, RunID: run.ID, Backend: sess.Backend}, true
}

// backendFor returns the backend that runs profile: the member of a Set,
// or the only backend of a daemon without one (ADR-0037 D8).
func (s *Service) backendFor(profile backend.Profile) (backend.Backend, error) {
	if set, ok := s.backend.(*backend.Set); ok {
		return set.ForProfile(profile)
	}
	return s.backend, nil
}

func firstBackend(bes ...backend.Backend) backend.Backend {
	for _, be := range bes {
		if be != nil {
			return be
		}
	}
	return nil
}

// recordedRuntime returns the runtime of the sandbox's latest run. A sandbox
// the state machine holds in a live state without one is an internal
// inconsistency; state names what the caller relied on ("running",
// "paused").
func (s *Service) recordedRuntime(ctx context.Context, sess *store.Sandbox, state string) (backend.RuntimeRef, error) {
	run, err := s.latestRun(ctx, sess.ID)
	if err != nil {
		return backend.RuntimeRef{}, err
	}
	ref, ok := runtimeRef(sess, run)
	if !ok {
		return backend.RuntimeRef{}, ops.New(ops.CategoryInternal, state+" sandbox has no runtime recorded")
	}
	return ref, nil
}

// pauser returns the backend's pause support, or an Unsupported error that
// names what was wanted of it ("pause runtimes", "unpause runtimes before
// stopping").
func (s *Service) pauser(what string) (backend.Pauser, error) {
	p, ok := s.backend.(backend.Pauser)
	if !ok {
		return nil, ops.New(ops.CategoryUnsupported, "backend cannot "+what)
	}
	return p, nil
}

// setRuntimeState writes a runtime state as observed. Every lifecycle step
// goes through transitionRuntime and the table; only the reconcile calls
// this directly, to record what the backend shows (T-0017).
func (s *Service) setRuntimeState(ctx context.Context, sess *store.Sandbox, observed RuntimeState, desired *RuntimeState) error {
	sess.ObservedRuntimeState = string(observed)
	if desired != nil {
		sess.DesiredRuntimeState = string(*desired)
	}
	sess.UpdatedAt = s.now()
	return s.store.UpdateSandbox(ctx, sess)
}

func (s *Service) transitionRuntime(ctx context.Context, sess *store.Sandbox, ev Event, desired *RuntimeState) error {
	next, err := RuntimeMachine.Transition(RuntimeState(sess.ObservedRuntimeState), ev)
	if err != nil {
		return err
	}
	return s.setRuntimeState(ctx, sess, next, desired)
}

// transitionAgent moves the agent state by an event of AgentMachine and
// writes it. An empty observed state is the fresh binding, NONE.
func (s *Service) transitionAgent(ctx context.Context, b *store.AgentBinding, ev Event, desired *AgentState) error {
	from := AgentState(b.ObservedAgentState)
	if from == "" {
		from = AgentNone
	}
	next, err := AgentMachine.Transition(from, ev)
	if err != nil {
		return err
	}
	return s.setAgentState(ctx, b, next, desired)
}

// setAgentState writes an agent state as observed. The lifecycle goes
// through transitionAgent and the table; the reconcile calls this directly,
// to record what the backend and the terminal show (T-0017).
func (s *Service) setAgentState(ctx context.Context, b *store.AgentBinding, observed AgentState, desired *AgentState) error {
	if observed == AgentStopped || observed == AgentFailed {
		s.endActiveExecution(ctx, b.SandboxID, string(observed))
	}
	b.ObservedAgentState = string(observed)
	if desired != nil {
		b.DesiredAgentState = string(*desired)
	}
	b.UpdatedAt = s.now()
	return s.store.UpsertAgentBinding(ctx, b)
}

func ptr[T any](v T) *T { return &v }

func (s *Service) spec(sess *store.Sandbox, run *store.Run, policy Policy, proxyEnv map[string]string) backend.SandboxSpec {
	workspace, home := sandboxVolumes(sess)
	image := sess.ImageDigest
	if image == "" {
		image = sess.ImageRef
	}
	spec := backend.SandboxSpec{
		SandboxID: sess.ID, RunID: run.ID, Name: sess.Name, Image: image,
		Profile: policy.Profile, Network: policy.Network, User: policy.User, Workspace: policy.Workspace, Home: policy.Home,
		Volumes: []backend.VolumeSpec{{Name: workspace, MountPath: policy.Workspace}, {Name: home, MountPath: policy.Home}},
		// The container environment carries only non-secret, runtime-wide
		// values (ADR-0010). Agent environment travels with the launch.
		Env:    containerEnv(sess, proxyEnv),
		Limits: policy.Limits,
		Labels: map[string]string{"smith.name": sess.Name}, // the backend stamps sandbox, run and role itself
		// tini stays PID 1 for signal forwarding and zombie reaping; the
		// supervisor runs under it and never has to reap orphans itself.
		Entrypoint: []string{"/usr/bin/tini", "--", SessionInitPath},
		Args:       []string{"--profile", string(policy.Profile), "--run-id", run.ID, "--session-id", sess.ID},
	}
	if interactive(policy) {
		spec.Terminal = policy.TerminalProvider()
	}
	if policy.Profile == backend.ProfileInteractive && policy.TerminalProvider() != config.TerminalHerdrTUI {
		// Only a terminal other than the default is named, so that an
		// image built before the supervisor knew the flag keeps starting
		// with the arguments it knows (ADR-0038 D3).
		spec.Args = append(spec.Args, "--terminal", policy.TerminalProvider())
	}
	if sess.CacheVolume != "" {
		spec.Volumes = append(spec.Volumes, backend.VolumeSpec{Name: sess.CacheVolume, MountPath: "/cache"})
	}
	if policy.Profile == backend.ProfileInteractive {
		// The service parent of the interactive container keeps a few
		// capabilities (ADR-0029); the VM's boundary is the guest kernel.
		spec.ServiceCapabilities = append([]string(nil), InteractiveServiceCapabilities...)
	}
	if policy.Profile.Interactive() && s.access != nil {
		spec.Mounts = s.access.Mounts(sess.ID)
	}
	return spec
}

// containerEnv is the environment every process in the runtime sees. It
// never carries agent secrets or per-launch settings. The proxy variables
// (ADR-0009) are the one addition: HTTP_PROXY has to be in the environment
// to reach every process, and the token in it is a per-sandbox audit
// identifier rather than a credential.
func containerEnv(sess *store.Sandbox, proxy map[string]string) map[string]string {
	env := map[string]string{"SMITH_SANDBOX_ID": sess.ID}
	for k, v := range proxy {
		env[k] = v
	}
	return env
}

// prepareEgress publishes the sandbox's proxy token and returns the
// environment for it. Without an egress manager, or for a sandbox with no
// egress at all, there is nothing to publish.
func (s *Service) prepareEgress(sess *store.Sandbox, policy Policy) (map[string]string, error) {
	if s.egress == nil {
		return nil, nil
	}
	return s.egress.Prepare(sess.ID, policy.Network, policy.Egress, policy.EgressPorts)
}

// discardEgress withdraws the sandbox's proxy token. Every path that stops
// or removes a runtime calls it, so a token never outlives the sandbox that
// may use it. A failure here is not fatal to the stop: Reconcile sweeps
// tokens that no running sandbox owns, which repairs it without depending
// on this call having succeeded.
func (s *Service) discardEgress(sandboxID string) {
	if s.egress == nil {
		return
	}
	_ = s.egress.Discard(sandboxID)
}

// interactive reports whether the sandbox needs SSH access material: the
// interactive container and the VM do, the headless container does not.
func interactive(policy Policy) bool { return policy.Profile.Interactive() }

// launcherFor picks the launcher of the sandbox's terminal provider for an
// interactive sandbox (ADR-0038 D3), the one terminal launcher of a daemon
// that was given no launcher per provider, and the supervisor launcher
// otherwise.
func (s *Service) launcherFor(policy Policy) AgentLauncher {
	if !interactive(policy) {
		return s.launcher
	}
	if l, ok := s.terminals[policy.TerminalProvider()]; ok {
		return l
	}
	if s.terminal != nil {
		return s.terminal
	}
	return s.launcher
}

// herdrCoreImageLabel is the label of an interactive image that carries
// herdr-core (images/interactive/Dockerfile). It is the component label of
// the image refresh, spelled out here to keep this package free of it.
const herdrCoreImageLabel = "smith.component.herdr-core"

// requireTerminalImage refuses, before a runtime exists, a sandbox whose
// image cannot run its terminal (ADR-0038 D3): herdr-core is in images
// built since it was pinned, and a supervisor without it would fail the
// start with nothing to tell the operator why. An image whose labels
// cannot be read is left to the start itself.
func (s *Service) requireTerminalImage(ctx context.Context, policy Policy, image string) error {
	if policy.TerminalProvider() != config.TerminalHerdrCore {
		return nil
	}
	be, err := s.backendFor(policy.Profile)
	if err != nil {
		return nil
	}
	if ts, ok := be.(backend.TerminalSupporter); ok {
		return ts.SupportsTerminal(ctx, image, policy.TerminalProvider())
	}
	labeler, ok := be.(backend.ImageLabeler)
	if !ok {
		return nil
	}
	_, labels, err := labeler.ImageLabels(ctx, image)
	if err != nil {
		return nil
	}
	if v := labels[herdrCoreImageLabel]; v != "" && v != "unknown" {
		return nil
	}
	return ops.Newf(ops.CategoryPrecondition, "image %s does not carry herdr-core, the terminal of this sandbox", image).
		WithRemediation("`smith install` builds the image with herdr-core; an existing sandbox moves to it with `smith upgrade NAME`")
}

// requireAccess returns the access manager or a precondition error for
// interactive sandboxes when none is configured.
func (s *Service) requireAccess() (*AccessManager, error) {
	if s.access == nil {
		return nil, ops.New(ops.CategoryPrecondition, "the interactive profile needs the SSH access manager, which this daemon was started without").
			WithRemediation("start smithd with access enabled or create the sandbox with --profile container-headless")
	}
	return s.access, nil
}

// ensureVolumes creates missing volumes and, when the backend needs it, hands
// ownership of the newly created ones to the sandbox user and seeds them.
func (s *Service) ensureVolumes(ctx context.Context, spec backend.SandboxSpec) error {
	vi, ok := s.backend.(backend.VolumeInitializer)
	if !ok {
		return s.backend.EnsureVolumes(ctx, spec)
	}
	if _, err := vi.EnsureVolumesDetailed(ctx, spec); err != nil {
		return err
	}
	// Every volume of the spec goes through the helper, not only the ones
	// this call created: a volume made by an earlier create whose helper
	// then failed (or whose daemon died) is otherwise "existing" forever,
	// root-owned and empty, and the agent cannot write its home. The
	// helper's script is idempotent, it skips a volume that carries the
	// initialised marker, so a start of an initialised sandbox costs one
	// short helper run and changes nothing.
	names := make([]string, 0, len(spec.Volumes))
	for _, v := range spec.Volumes {
		names = append(names, v.Name)
	}
	return vi.InitVolumes(ctx, spec, names)
}

// generationOf reads the conversation generation of a binding, treating an
// unset value as the first one so bindings written before the column existed
// keep the conversation they already have.
func generationOf(b *store.AgentBinding) int {
	if b == nil || b.ConversationGeneration < 1 {
		return 1
	}
	return b.ConversationGeneration
}

// trustPaths lists the directories an agent may trust without a prompt: the
// workspace root and each repository directory of the policy. The sandbox is
// the boundary, so everything under /workspace is the operator's by intent.
func trustPaths(policy Policy) []string {
	out := []string{policy.Workspace}
	for _, r := range policy.Repos {
		if r.Name != "" {
			out = append(out, path.Join(policy.Workspace, r.Name))
		}
	}
	return out
}
