// Package daemon wires configuration, store, backend, adapters and the sandbox
// service into the smithd process and exposes them over the control channel.
// It contains no lifecycle logic of its own: every method is a thin,
// authorized translation from a request to a SandboxService call.
package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net"
	"os"
	"os/user"
	"path/filepath"
	"sort"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/darkodemic/smith/internal/agent"
	"github.com/darkodemic/smith/internal/agent/claude"
	"github.com/darkodemic/smith/internal/agent/codex"
	"github.com/darkodemic/smith/internal/agent/fake"
	"github.com/darkodemic/smith/internal/agentsetup"
	"github.com/darkodemic/smith/internal/auth"
	"github.com/darkodemic/smith/internal/auth/secrets"
	"github.com/darkodemic/smith/internal/backend"
	"github.com/darkodemic/smith/internal/backend/docker"
	"github.com/darkodemic/smith/internal/backend/qemu"
	"github.com/darkodemic/smith/internal/config"
	"github.com/darkodemic/smith/internal/control"
	"github.com/darkodemic/smith/internal/controlapi"
	"github.com/darkodemic/smith/internal/hostid"
	"github.com/darkodemic/smith/internal/imagerefresh"
	"github.com/darkodemic/smith/internal/network/egress"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/project"
	"github.com/darkodemic/smith/internal/redact"
	"github.com/darkodemic/smith/internal/sandbox"
	"github.com/darkodemic/smith/internal/store"
	"github.com/darkodemic/smith/internal/terminal/herdrcore"
	"github.com/darkodemic/smith/internal/terminal/herdrtui"
	"github.com/darkodemic/smith/internal/version"
	"github.com/darkodemic/smith/internal/vmimage"
)

// Options tune the daemon beyond the operator configuration.
type Options struct {
	Config *config.Config
	Logger *slog.Logger
	// Backend overrides the Docker backend, for tests with a fake.
	Backend backend.Backend
	// Backends are further members of the backend Set under their names
	// (backend.BackendQEMU), for tests; production registers the QEMU backend
	// here once it exists (ADR-0037, plan slice 3).
	Backends map[string]backend.Backend
	// RelayLauncher overrides the detached smith-ingress launcher; tests use
	// a fake, integration tests point it at a freshly built binary.
	RelayLauncher sandbox.RelayLauncher
	// Handshake overrides the SSH host key verification through the relay.
	Handshake func(ctx context.Context, port int, hostKey ssh.PublicKey) error
	// AgentLauncher overrides both agent launchers (the supervisor for
	// headless sandboxes and the terminal provider for interactive ones);
	// CLI tests over the fake backend use one that runs nothing.
	AgentLauncher sandbox.AgentLauncher
	// HostUUID overrides the identifier derived from /etc/machine-id.
	HostUUID string
	// ControlGroup is the group whose members may use the control socket.
	ControlGroup string
	// SocketMode is applied to the control socket.
	SocketMode os.FileMode
	// AllowInsecureGateway permits http:// gateway URLs on loopback for
	// isolated test fixtures.
	AllowInsecureGateway bool
	// ClaudeLogin overrides smithd's client for login profiles (ADR-0026),
	// for tests with a fake Anthropic.
	ClaudeLogin auth.LoginVerifier
	// CodexRevoke overrides smithd's client that revokes Codex logins
	// (ADR-0032 D5), for tests.
	CodexRevoke auth.CodexRevoker
	// GatewayProbe overrides smithd's client for gateway probes (T-0027),
	// for tests with a fake gateway.
	GatewayProbe auth.GatewayProber
	// EgressAuditPath overrides where smithd reads the proxy's audit log
	// for `smith egress log`; empty means egress.DefaultAuditPath.
	EgressAuditPath string
	// SocketWait bounds how long New waits for the runtime account's
	// rootless docker socket to appear before giving up. It only applies
	// when the backend is not injected. Zero means DefaultSocketWait, a
	// negative value disables waiting.
	SocketWait time.Duration
}

// DefaultSocketWait is how long smithd waits for the rootless docker socket.
// At boot the system unit is ordered after user@UID.service, which is the
// user *manager*, not the docker.service user unit inside it: rootlesskit
// and dockerd need several seconds more. Without this wait smithd would fail
// instantly, exhaust systemd's default start rate limit within ten seconds
// and stay dead until someone started it by hand.
const DefaultSocketWait = 90 * time.Second

// Daemon is a running smithd.
type Daemon struct {
	cfg     *config.Config
	logger  *slog.Logger
	store   *store.Store
	backend backend.Backend
	// images is the container backend, the one that holds images and helper
	// containers; backend is the Set that routes sandbox operations.
	images   backend.Backend
	service  *sandbox.Service
	auth     *auth.Service
	projects *project.Service
	setups   *agentsetup.Service
	server   *control.Server
	caps     backend.Capabilities
	// backendCaps is what every member of the backend Set reported at the
	// start probe, by name (system.info, doctor's VM rows).
	backendCaps map[string]backend.Capabilities
	uid         int
	uploads     *imageUploads
	// blobs holds the chunked transfers of export and import archives.
	blobs *blobs
	// vmImages is the guest image store of the VM backend.
	vmImages vmimage.Store
	// egress is nil where no sandbox proxy runs; gateway is smithd's MCP
	// gateway behind it (ADR-0025 D10).
	egress  *sandbox.EgressManager
	gateway *gatewayServer
	// telemetry is the OpenTelemetry receiver (ADR-0026 D6).
	telemetry *telemetryServer
	// refresh is the image refresh (ADR-0027 D3), made on first use.
	refresh     *imageRefresh
	refreshErr  error
	refreshOnce sync.Once
	// pruning is held while the refresh's clean-up runs after an answer.
	pruning sync.Mutex
	// activity is what the agents' hooks reported (ADR-0026 D7).
	activity *agentActivity
	// exports bounds what each sandbox's telemetry exporter sends (D6).
	exports *exportGate
	// rotationWake asks the rotation loop for a round now (D8).
	rotationWake chan struct{}
	// loops counts the background loops whose work must end before the
	// store closes (the rotation loop and its moves).
	loops sync.WaitGroup
	// switchAgents stands in for the sandbox service's agent switch in
	// tests; nil uses the service.
	switchAgents agentSwitcher
	// usageMu orders the writes of the usage rows: the poll, the statusline
	// reports and the limits each read and write a whole row.
	usageMu sync.Mutex
}

// waitForBackend retries Probe while it fails because the socket is not there
// yet (backend.CodeSocketMissing). Every other failure is refused
// immediately: a rootful or foreign daemon (a policy failure), a socket that
// answers but reports something unexpected, and a precondition another
// backend reports, such as the VM backend's devices, which waiting cannot
// change and which must reach the journal with its own text.
func waitForBackend(ctx context.Context, be backend.Backend, wait time.Duration, logger *slog.Logger, first error) (backend.Capabilities, error) {
	if wait == 0 {
		wait = DefaultSocketWait
	}
	if wait < 0 || ops.CodeOf(first) != backend.CodeSocketMissing {
		return backend.Capabilities{}, first
	}
	logger.Warn("waiting for the runtime account's docker socket", "timeout", wait.String(), "error", first.Error())
	deadline := time.Now().Add(wait)
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return backend.Capabilities{}, ops.Coerce(first)
		case <-tick.C:
		}
		caps, err := be.Probe(ctx)
		if err == nil {
			logger.Info("docker socket is available")
			return caps, nil
		}
		if ops.CodeOf(err) != backend.CodeSocketMissing || !time.Now().Before(deadline) {
			return backend.Capabilities{}, err
		}
	}
}

// New opens the registry, probes the backend, builds the sandbox service and
// registers the control methods. It does not start serving.
func New(ctx context.Context, o Options) (*Daemon, error) {
	if o.Config == nil {
		return nil, ops.New(ops.CategoryInvalidInput, "daemon needs a configuration")
	}
	if o.Logger == nil {
		o.Logger = slog.Default()
	}
	if o.ControlGroup == "" {
		o.ControlGroup = "smith-control"
	}
	if o.SocketMode == 0 {
		o.SocketMode = 0o660
	}
	cfg := o.Config
	if err := os.MkdirAll(cfg.Runtime.StateDir, 0o750); err != nil {
		return nil, ops.Wrap(ops.CategoryPrecondition, err, "cannot create state directory "+cfg.Runtime.StateDir)
	}
	be := o.Backend
	uid := os.Getuid()
	endpoint := cfg.Runtime.DockerEndpoint
	// The host identity labels every container and volume this daemon owns
	// (smith.instance), so two state directories on one Docker daemon never
	// reconcile or collect each other's resources; it is pinned on disk
	// before the backend exists. Images are not scoped by it: a full build
	// carries the builder's label and is loaded as it is.
	hostUUID := o.HostUUID
	if hostUUID == "" {
		var err error
		hostUUID, err = hostid.Load(cfg.Runtime.StateDir)
		if err != nil {
			return nil, err
		}
	}
	if be == nil {
		ep, daemonUID, err := docker.ResolveEndpoint(cfg.Runtime.Account, cfg.Runtime.DockerEndpoint)
		if err != nil {
			return nil, err
		}
		uid, endpoint = daemonUID, ep
		be, err = docker.New(docker.Options{Endpoint: endpoint, ExpectedDaemonUID: daemonUID, StateDir: cfg.Runtime.StateDir, InstanceID: hostUUID})
		if err != nil {
			return nil, err
		}
	}
	members := map[string]backend.Backend{}
	for name, member := range o.Backends {
		members[name] = member
	}
	if cfg.Backends.QEMU.Enabled {
		if _, ok := members[backend.BackendQEMU]; !ok {
			qb, err := qemu.New(qemu.Options{StateDir: cfg.Runtime.StateDir, Config: cfg.Backends.QEMU,
				Images: vmimage.Store{Dir: filepath.Join(cfg.Runtime.StateDir, "images", "vm")}, User: cfg.SandboxDefaults.User, Logger: o.Logger})
			if err != nil {
				return nil, err
			}
			members[backend.BackendQEMU] = qb
		}
	}
	set := backend.NewSet(be, members)
	be = set
	caps, err := be.Probe(ctx)
	if err != nil && o.Backend == nil {
		caps, err = waitForBackend(ctx, be, o.SocketWait, o.Logger, err)
	}
	if err != nil {
		return nil, err
	}
	backendCaps := set.Capabilities()
	st, err := store.Open(filepath.Join(cfg.Runtime.StateDir, "registry.sqlite"))
	if err != nil {
		return nil, err
	}
	set.Lookup = func(ctx context.Context, sandboxID string) (string, error) {
		sess, err := st.GetSandbox(ctx, sandboxID)
		if err != nil {
			return "", err
		}
		return sess.Backend, nil
	}
	launcher := o.RelayLauncher
	if launcher == nil {
		chosen, why := sandbox.DetectRelayLauncher(sandbox.RelayLauncherOptions{
			Binary: sandbox.DefaultRelayBinary(), Endpoint: endpoint, ExpectedUID: uid})
		o.Logger.Info("relay launcher selected", "how", why)
		launcher = chosen
	}
	// The sandbox proxy is wired only where smith-egress actually runs and
	// the nftables rule is applied; `smith install` writes the switch as true
	// (ADR-0009). Without it a restricted-egress sandbox gets no proxy
	// variables, which is what a development daemon wants.
	var em *sandbox.EgressManager
	if cfg.Egress.SandboxProxy {
		runtimeDir := filepath.Dir(control.SocketPath(cfg.Runtime.ControlEndpoint))
		em = sandbox.NewEgressManager(sandbox.EgressTokenDir(runtimeDir), cfg.Egress.Gateway, cfg.Egress.ProxyPort)
		em.AuditPath = o.EgressAuditPath
		if em.AuditPath == "" {
			em.AuditPath = egress.DefaultAuditPath
		}
	}
	am, err := sandbox.NewAccessManager(sandbox.AccessOptions{Store: st, StateDir: cfg.Runtime.StateDir, HostUUID: hostUUID, Config: cfg, Launcher: launcher, Handshake: o.Handshake, VsockCID: vsockCIDLookup(set)})
	if err != nil {
		_ = st.Close()
		return nil, err
	}
	secretStore, err := openSecretStore(cfg)
	if err != nil {
		_ = st.Close()
		return nil, err
	}
	authSvc := auth.New(st, secretStore)
	authSvc.AllowInsecureGateway = o.AllowInsecureGateway
	// git-forge hosts are checked against the egress allowlist (ADR-0015).
	authSvc.EgressAllowlist = cfg.Egress.Allowlist
	authSvc.EgressProxyEnabled = cfg.Egress.SandboxProxy
	authSvc.EgressMode = cfg.Egress.Mode
	authSvc.StartModels = cfg.SandboxDefaults.AgentModel
	// Login profiles reach Anthropic through smith-egress under smithd's own
	// token (ADR-0026 D9); without the proxy the daemon refuses them.
	switch {
	case o.ClaudeLogin != nil:
		authSvc.Login = o.ClaudeLogin
		authSvc.Codex = o.CodexRevoke
	case em != nil:
		authSvc.Login = &claudeLogin{egress: em}
		authSvc.Codex = &codexRevoke{egress: em}
	}
	// Gateway probes go the same way (T-0027).
	switch {
	case o.GatewayProbe != nil:
		authSvc.Gateway = o.GatewayProbe
	case em != nil:
		authSvc.Gateway = &gatewayProbe{egress: em, allowInsecure: o.AllowInsecureGateway}
	}
	projectSvc := project.New(st, authSvc)
	projectSvc.StartModels = cfg.SandboxDefaults.AgentModel
	setupSvc := agentsetup.NewService(st, filepath.Join(cfg.Runtime.StateDir, "setups"))
	setupSvc.SetSecretStore(authSvc.Secrets())
	host, _ := os.Hostname()
	var agentLauncher, terminalLauncher sandbox.AgentLauncher = sandbox.SupervisorLauncher{}, sandbox.TerminalLauncher{Provider: herdrtui.New(), User: cfg.SandboxDefaults.User}
	// One launcher per terminal provider (ADR-0038 D3); a sandbox's policy
	// names the one it was created with.
	terminalLaunchers := map[string]sandbox.AgentLauncher{
		herdrtui.Name:  terminalLauncher,
		herdrcore.Name: sandbox.TerminalLauncher{Provider: herdrcore.New(), User: cfg.SandboxDefaults.User},
	}
	if o.AgentLauncher != nil {
		agentLauncher, terminalLauncher, terminalLaunchers = o.AgentLauncher, o.AgentLauncher, nil
	}
	svc, err := sandbox.New(sandbox.Options{
		Store:    st,
		Backend:  be,
		Images:   set.Images(),
		Access:   am,
		Egress:   em,
		Logger:   o.Logger,
		Auth:     authSvc,
		Projects: projectSvc,
		Setups:   setupSvc,
		Adapters: map[string]agent.Adapter{
			fake.Name:   fake.New(),
			claude.Name: claude.New(),
			codex.Name:  codex.New(),
		},
		Launcher:          agentLauncher,
		TerminalLauncher:  terminalLauncher,
		TerminalLaunchers: terminalLaunchers,
		Config:            cfg,
		Holder:            fmt.Sprintf("%s:%d", host, os.Getpid()),
		// Longer than the longest operation under a lock (a clone of five
		// minutes, a backup), so that a second daemon never takes a lock
		// over a live one; a crashed daemon's lock is cleared at start.
		LockTTL:        15 * time.Minute,
		StopGrace:      30 * time.Second,
		AgentStopGrace: 20 * time.Second,
		PollInterval:   500 * time.Millisecond,
	})
	if err != nil {
		_ = st.Close()
		return nil, err
	}
	// Every refresh or new login reaches the sandboxes that run with it at
	// once: the refresh revoked the previous access token (ADR-0026 D4).
	authSvc.LoginRefreshed = svc.DeliverLogin
	// Guest images of the VM backend live beside the container images'
	// cache, as files under the state directory (ADR-0037 D2).
	vmImages := vmimage.Store{Dir: filepath.Join(cfg.Runtime.StateDir, "images", "vm")}
	uploads := newImageUploads(filepath.Join(cfg.Runtime.StateDir, "uploads"))
	uploads.vmStore = &vmImages
	d := &Daemon{cfg: cfg, logger: o.Logger, store: st, backend: be, images: set.Images(), service: svc, auth: authSvc, projects: projectSvc, setups: setupSvc, caps: caps, backendCaps: backendCaps, uid: uid,
		uploads: uploads, blobs: newBlobs(filepath.Join(cfg.Runtime.StateDir, "transfers")), vmImages: vmImages, egress: em, activity: newAgentActivity(), exports: newExportGate(),
		rotationWake: make(chan struct{}, 1)}
	authorizer, err := d.authorizer(o.ControlGroup)
	if err != nil {
		_ = st.Close()
		return nil, err
	}
	d.server = control.NewServer(authorizer, o.Logger)
	d.registerMethods()
	d.registerAuthMethods()
	d.registerAuthRouteMethods()
	d.registerSetupMethods()
	d.registerTransferMethods()
	return d, nil
}

// openSecretStore builds the configured credential backend. The file
// backend lives under the state directory unless auth.secret_dir says
// otherwise; it is access control, not encryption at rest.
func openSecretStore(cfg *config.Config) (secrets.Store, error) {
	switch cfg.Auth.SecretStore {
	case "memory":
		return secrets.NewMemory(), nil
	default:
		dir := cfg.Auth.SecretDir
		if dir == "" {
			dir = filepath.Join(cfg.Runtime.StateDir, "secrets")
		}
		st, err := secrets.OpenFile(dir)
		if err != nil {
			return nil, ops.Wrap(ops.CategoryPrecondition, err, "secret store is not usable").
				WithRemediation("the directory must be owned by the daemon account with mode 0700; see auth.secret_dir")
		}
		return st, nil
	}
}

// Service exposes the sandbox service for in-process callers such as tests.
func (d *Daemon) Service() *sandbox.Service { return d.service }

// Close releases the registry.
func (d *Daemon) Close() error {
	d.uploads.closeAll()
	d.blobs.closeAll()
	d.stopGateway()
	d.stopTelemetry()
	// The daemon's own egress identities (image refresh, claude.ai login,
	// gateway probe) die with it; Sweep keeps them, so they are discarded
	// here.
	if d.egress != nil {
		for _, id := range []string{sandbox.ImageRefreshEgressID, sandbox.ClaudeLoginEgressID, sandbox.GatewayProbeEgressID} {
			_ = d.egress.Discard(id)
		}
	}
	return d.store.Close()
}

// Account lookups go through variables so tests can describe a host without
// the Smith accounts on it.
var (
	lookupGroup = user.LookupGroup
	lookupUser  = user.Lookup
)

func (d *Daemon) authorizer(group string) (control.Authorizer, error) {
	a := &control.GroupAuthorizer{}
	if g, err := lookupGroup(group); err == nil {
		if gid, err := strconv.ParseUint(g.Gid, 10, 32); err == nil {
			a.ControlGID = uint32(gid)
		}
	}
	if a.ControlGID == 0 {
		// Development setup without `smith install`: the account running the
		// daemon is the operator. In production the runtime account is not
		// an operator; membership in the control group decides.
		a.ExtraOperatorUIDs = []uint32{uint32(os.Getuid())} //nolint:gosec // G115: the value is bounded before the conversion
		d.logger.Warn("control group not found; granting the daemon account operator access (development mode)", "group", group)
	}
	u, err := lookupUser(d.cfg.RemoteControl.Account)
	switch {
	case err == nil:
		ruid, perr := strconv.ParseUint(u.Uid, 10, 32)
		if perr != nil {
			return nil, ops.Wrap(ops.CategoryInternal, perr, "remote_control.account "+d.cfg.RemoteControl.Account+" has an unreadable UID")
		}
		a.RemoteOperatorUID = uint32(ruid)
		a.RemoteEnabled = true
	case a.ControlGID != 0:
		// A production install (the control group exists) whose configured
		// relay account does not: the account setup created is in
		// smith-control, so a connection from it would be granted the full
		// RoleOperator by group membership instead of the restricted
		// RoleRemoteOperator. Silently disabling the role would widen what
		// remote access can do, so refuse to start instead.
		return nil, ops.Wrap(ops.CategoryPrecondition, err, "remote_control.account "+d.cfg.RemoteControl.Account+" does not exist on this host").
			WithRemediation("set remote_control.account to the account `smith install` created (smith-operator by default), or create that account")
	default:
		d.logger.Warn("remote control account not found; the remote operator role is disabled (development mode)",
			"account", d.cfg.RemoteControl.Account)
	}
	return a, nil
}

// Reconcile compares the registry with the backend once.
func (d *Daemon) Reconcile(ctx context.Context) (*sandbox.ReconcileReport, error) {
	return d.service.Reconcile(ctx)
}

// Startup clears locks left by a previous instance and reconciles; it runs
// once before the control socket is served.
func (d *Daemon) Startup(ctx context.Context) (*sandbox.ReconcileReport, error) {
	// Setup trees heal before any sandbox starts and mounts one (ADR-0025
	// D4); a tree that cannot be written is logged, never fatal.
	if err := d.setups.Reconcile(ctx); err != nil {
		d.logger.Warn("agent setup trees", "error", err)
	}
	// The MCP gateway is an extra; a daemon that cannot start it still
	// serves sandboxes, and agents see the MCP servers fail to connect.
	if err := d.startGateway(); err != nil {
		d.logger.Warn("MCP gateway not started", "error", err.Error())
	}
	// So is the telemetry receiver: without it the usage history has gaps.
	if err := d.startTelemetry(ctx); err != nil {
		d.logger.Warn("telemetry receiver not started", "error", err.Error())
	}
	return d.service.Startup(ctx)
}

// Run listens on the control socket, reconciles and serves until ctx ends.
// The socket is bound before reconciliation so that `smith` gets a real
// answer instead of "smithd is not reachable": until Startup finishes, every
// method except system.info is refused with a precondition error naming the
// reason. Reconciliation can take a while after a reboot, because each
// interactive sandbox waits for its relay to report readiness.
func (d *Daemon) Run(ctx context.Context, socketMode os.FileMode) error {
	if socketMode == 0 {
		socketMode = 0o660
	}
	ln, err := control.ListenUnix(control.SocketPath(d.cfg.Runtime.ControlEndpoint), socketMode)
	if err != nil {
		return err
	}
	var ready atomic.Bool
	d.server.Ready = func() error {
		if ready.Load() {
			return nil
		}
		return ops.New(ops.CategoryPrecondition, "smithd is starting up and still reconciling sandboxes").
			WithCode(control.CodeStartingUp).
			WithRemediation("retry in a moment; `smith info` answers already and confirms the daemon is up")
	}
	started := make(chan struct{})
	go func() {
		defer close(started)
		report, err := d.Startup(ctx)
		ready.Store(true)
		if err != nil {
			d.logger.Error("reconciliation failed", "error", err.Error())
			return
		}
		d.logger.Info("reconciled", "sandboxes", len(report.Sandboxes), "orphans", len(report.Orphans), "operations_failed", report.OperationsFailed)
	}()
	// The daily image refresh (ADR-0027 D4) runs for the daemon's lifetime;
	// tests that serve a listener directly never start it.
	go d.refreshLoop(ctx)
	// Logins are refreshed and delivered for the daemon's lifetime as well
	// (ADR-0026 D3, D4).
	go d.loginLoop(ctx)
	d.logger.Info("smithd listening", "socket", control.SocketPath(d.cfg.Runtime.ControlEndpoint), "version", version.String())
	err = d.server.Serve(ctx, ln)
	// A login refresh that Anthropic already answered must reach the secret
	// store, or the stored refresh token is spent (ADR-0026 D3).
	if !d.auth.WaitForRefreshes(time.Minute) {
		d.logger.Warn("a login refresh did not finish while stopping; the login may need `smith auth import`")
	}
	// Let reconciliation unwind before Close tears down the store, but never
	// hold the shutdown hostage: a step that ignores the cancelled context
	// would otherwise keep the daemon from stopping at all.
	select {
	case <-started:
	case <-time.After(15 * time.Second):
		d.logger.Warn("reconciliation did not finish while stopping")
	}
	// A rotation move in flight finishes on its own budget (G3): an agent
	// stopped for the move must be started again before the store goes.
	loopsDone := make(chan struct{})
	go func() { d.loops.Wait(); close(loopsDone) }()
	select {
	case <-loopsDone:
	case <-time.After(moveTimeout + 5*time.Second):
		d.logger.Warn("a rotation move did not finish while stopping; the sandbox's agent may need `smith agent resume`")
	}
	// Handlers still running write their outcome with a context that
	// survives the cancel; give them a bounded moment before the store goes.
	if !d.server.Drain(15 * time.Second) {
		d.logger.Warn("operations were still running while stopping; their journal entries are failed at the next start")
	}
	return err
}

// ServeListener serves an already bound listener (tests).
func (d *Daemon) ServeListener(ctx context.Context, ln *net.UnixListener) error {
	return d.server.Serve(ctx, ln)
}

// startingUp reports whether the control channel still refuses ordinary
// calls because the daemon reconciles its sandboxes (Run sets the gate).
func (d *Daemon) startingUp() bool {
	return d.server.Ready != nil && d.server.Ready() != nil
}

func opContext(call *control.Call) sandbox.OpContext {
	return sandbox.OpContext{
		Principal:      fmt.Sprintf("%s:uid=%d:pid=%d", call.Principal.Role, call.Principal.UID, call.Principal.PID),
		IdempotencyKey: call.IdempotencyKey,
		Sensitive:      call.Sensitive,
	}
}

func (d *Daemon) registerMethods() {
	both := control.WithRoles(control.RoleOperator, control.RoleRemoteOperator)
	d.server.Handle(controlapi.MethodPing, func(ctx context.Context, call *control.Call) (any, error) {
		return controlapi.PingResult{Version: version.Version, Protocol: control.ProtocolVersion, DaemonUID: d.uid, Time: time.Now().UTC(), Role: string(call.Principal.Role),
			Starting: d.startingUp()}, nil
	}, both, control.DuringStartup())
	d.server.Handle(controlapi.MethodSystemInfo, func(ctx context.Context, call *control.Call) (any, error) {
		return controlapi.SystemInfoResult{
			Version: version.Version, Backend: d.caps.Backend, ServerVersion: d.caps.ServerVersion, APIVersion: d.caps.APIVersion,
			Rootless: d.caps.Rootless, DaemonUID: d.caps.DaemonUID, CgroupVersion: d.caps.CgroupVersion, CgroupDriver: d.caps.CgroupDriver,
			StorageDriver: d.caps.StorageDriver, SupportsPause: d.caps.SupportsPause, StateDir: d.cfg.Runtime.StateDir,
			ControlSocket: control.SocketPath(d.cfg.Runtime.ControlEndpoint), RuntimeAccount: d.cfg.Runtime.Account,
			Backends: backendInfos(d.backendCaps),
		}, nil
		// Answered while the daemon is still reconciling: it reads only the
		// probed capabilities and the configuration, never the registry.
	}, both, control.DuringStartup())
	d.server.Handle(controlapi.MethodSystemReconcile, func(ctx context.Context, call *control.Call) (any, error) {
		return d.service.Reconcile(ctx)
	})
	d.server.Handle(controlapi.MethodSandboxCreate, func(ctx context.Context, call *control.Call) (any, error) {
		var req sandbox.CreateRequest
		if err := call.Params(&req); err != nil {
			return nil, err
		}
		return d.service.Create(ctx, opContext(call), req)
	}, both)
	d.server.Handle(controlapi.MethodSandboxStart, func(ctx context.Context, call *control.Call) (any, error) {
		var p controlapi.StartParams
		if err := call.Params(&p); err != nil {
			return nil, err
		}
		_ = call.Progress(control.Progress{Stage: "starting", Message: "provisioning runtime"})
		return d.service.Start(ctx, opContext(call), p.Name, sandbox.StartOptions{NoAgent: p.NoAgent, AuthProfile: p.AuthProfile, Task: p.Task})
	}, both)
	d.server.Handle(controlapi.MethodSandboxResume, func(ctx context.Context, call *control.Call) (any, error) {
		var p controlapi.StartParams
		if err := call.Params(&p); err != nil {
			return nil, err
		}
		return d.service.Resume(ctx, opContext(call), p.Name)
	}, both)
	d.server.Handle(controlapi.MethodSandboxPause, func(ctx context.Context, call *control.Call) (any, error) {
		var p controlapi.NameParams
		if err := call.Params(&p); err != nil {
			return nil, err
		}
		return d.service.Pause(ctx, opContext(call), p.Name)
	}, both)
	d.server.Handle(controlapi.MethodSandboxUnpause, func(ctx context.Context, call *control.Call) (any, error) {
		var p controlapi.NameParams
		if err := call.Params(&p); err != nil {
			return nil, err
		}
		return d.service.Unpause(ctx, opContext(call), p.Name)
	}, both)
	d.server.Handle(controlapi.MethodSandboxStop, func(ctx context.Context, call *control.Call) (any, error) {
		var p controlapi.NameParams
		if err := call.Params(&p); err != nil {
			return nil, err
		}
		return d.service.Stop(ctx, opContext(call), p.Name)
	}, both)
	d.server.Handle(controlapi.MethodSandboxPurgePlan, func(ctx context.Context, call *control.Call) (any, error) {
		var p controlapi.NameParams
		if err := call.Params(&p); err != nil {
			return nil, err
		}
		return d.service.PurgePlan(ctx, p.Name)
	}, both)
	d.server.Handle(controlapi.MethodSandboxDestroy, func(ctx context.Context, call *control.Call) (any, error) {
		var p controlapi.DestroyParams
		if err := call.Params(&p); err != nil {
			return nil, err
		}
		if p.Purge {
			plan, err := d.service.PurgePlan(ctx, p.Name)
			if err != nil {
				return nil, err
			}
			if p.Confirm != plan.SandboxID {
				return nil, ops.New(ops.CategoryPrecondition, "purge requires confirming the sandbox id "+plan.SandboxID).
					WithRemediation("run `smith destroy NAME --purge` interactively or pass --confirm " + plan.SandboxID)
			}
		}
		return d.service.Destroy(ctx, opContext(call), p.Name, sandbox.DestroyOptions{Purge: p.Purge})
	}, both)
	d.server.Handle(controlapi.MethodSandboxList, func(ctx context.Context, call *control.Call) (any, error) {
		return d.service.List(ctx)
	}, both)
	d.server.Handle(controlapi.MethodSandboxInspect, func(ctx context.Context, call *control.Call) (any, error) {
		var p controlapi.InspectParams
		if err := call.Params(&p); err != nil {
			return nil, err
		}
		if p.Checks {
			return d.service.InspectChecked(ctx, p.Name)
		}
		return d.service.Inspect(ctx, p.Name)
	}, both)
	d.server.Handle(controlapi.MethodAgentStop, func(ctx context.Context, call *control.Call) (any, error) {
		var p controlapi.NameParams
		if err := call.Params(&p); err != nil {
			return nil, err
		}
		return d.service.AgentStop(ctx, opContext(call), p.Name)
	}, both)
	d.server.Handle(controlapi.MethodAgentSwitch, func(ctx context.Context, call *control.Call) (any, error) {
		var p controlapi.AgentSwitchParams
		if err := call.Params(&p); err != nil {
			return nil, err
		}
		return d.service.AgentSwitch(ctx, opContext(call), p.Name, sandbox.SwitchOptions{Profile: p.Profile, Default: p.Default, DryRun: p.DryRun, Force: p.Force, Resume: p.Resume})
	}, both)
	d.server.Handle(controlapi.MethodAgentRotation, func(ctx context.Context, call *control.Call) (any, error) {
		var p controlapi.AgentRotationParams
		if err := call.Params(&p); err != nil {
			return nil, err
		}
		return d.service.SetRotation(ctx, p.Name, p.Setting)
	}, both)
	d.server.Handle(controlapi.MethodAgentResume, func(ctx context.Context, call *control.Call) (any, error) {
		var p controlapi.StartParams
		if err := call.Params(&p); err != nil {
			return nil, err
		}
		return d.service.AgentResume(ctx, opContext(call), p.Name, sandbox.StartOptions{AuthProfile: p.AuthProfile, NewConversation: p.NewConversation})
	}, both)
	d.server.Handle(controlapi.MethodAccessKeyAdd, func(ctx context.Context, call *control.Call) (any, error) {
		var p controlapi.AccessKeyAddParams
		if err := call.Params(&p); err != nil {
			return nil, err
		}
		return d.service.AccessKeyAdd(ctx, p)
	})
	d.server.Handle(controlapi.MethodAccessKeyList, func(ctx context.Context, call *control.Call) (any, error) {
		return d.service.AccessKeyList(ctx)
	}, both)
	d.server.Handle(controlapi.MethodAccessKeyRevoke, func(ctx context.Context, call *control.Call) (any, error) {
		var p controlapi.AccessKeyRevokeParams
		if err := call.Params(&p); err != nil {
			return nil, err
		}
		return d.service.AccessKeyRevoke(ctx, p)
	}, both)
	d.server.Handle(controlapi.MethodAccessDisconnect, func(ctx context.Context, call *control.Call) (any, error) {
		var p controlapi.AccessDisconnectParams
		if err := call.Params(&p); err != nil {
			return nil, err
		}
		return d.service.AccessDisconnect(ctx, p.Name)
	}, both)
	d.server.Handle(controlapi.MethodAccessDescribe, func(ctx context.Context, call *control.Call) (any, error) {
		return d.service.AccessDescribe(ctx)
	}, both)
	d.server.Handle(controlapi.MethodSystemGC, func(ctx context.Context, call *control.Call) (any, error) {
		var p controlapi.GCParams
		if err := call.Params(&p); err != nil {
			return nil, err
		}
		return d.service.GC(ctx, opContext(call), sandbox.GCOptions{Apply: p.Apply})
	}, both)
	d.server.Handle(controlapi.MethodSystemLegacy, func(ctx context.Context, call *control.Call) (any, error) {
		counter, ok := d.images.(backend.LegacyCounter)
		if !ok {
			return controlapi.LegacyInstanceResult{}, nil
		}
		n, err := counter.CountLegacyInstance(ctx)
		if err != nil {
			return nil, err
		}
		return controlapi.LegacyInstanceResult{Supported: true, Containers: n.Containers, Volumes: n.Volumes}, nil
	}, both)
	d.server.Handle(controlapi.MethodSystemManaged, func(ctx context.Context, call *control.Call) (any, error) {
		var p controlapi.ManagedSettingsParams
		if err := call.Params(&p); err != nil {
			return nil, err
		}
		return d.managedSettings(ctx, p.Deep)
	}, both)
	d.server.Handle(controlapi.MethodSystemStats, func(ctx context.Context, call *control.Call) (any, error) {
		return d.service.Stats(ctx)
	}, both)
	d.server.Handle(controlapi.MethodSandboxLogs, func(ctx context.Context, call *control.Call) (any, error) {
		var p controlapi.LogsParams
		if err := call.Params(&p); err != nil {
			return nil, err
		}
		stdout, stderr, err := d.service.Logs(ctx, p.Name, p.Limit)
		if err != nil {
			return nil, err
		}
		return controlapi.LogsResult{Stdout: stdout, Stderr: stderr}, nil
	}, both)
	d.server.Handle(controlapi.MethodEgressLog, func(ctx context.Context, call *control.Call) (any, error) {
		var p controlapi.EgressLogParams
		if err := call.Params(&p); err != nil {
			return nil, err
		}
		o := sandbox.EgressLogOptions{All: p.All, DeniedOnly: p.Denied, Limit: p.Limit}
		var err error
		if o.Since, err = egressLogTime("since", p.Since); err != nil {
			return nil, err
		}
		if o.After, err = egressLogTime("after", p.After); err != nil {
			return nil, err
		}
		return d.service.EgressLog(ctx, p.Name, o)
	}, both)
	d.server.Handle(controlapi.MethodSandboxExport, func(ctx context.Context, call *control.Call) (any, error) {
		var p controlapi.ExportParams
		if err := call.Params(&p); err != nil {
			return nil, err
		}
		if p.Download {
			// The archive goes to a file of the transfers directory, never
			// into memory, and the client reads it in chunks.
			w, publish, drop, err := d.blobs.newDownload(uploadPrincipal(call))
			if err != nil {
				return nil, err
			}
			published := false
			defer func() {
				if !published {
					drop()
				}
			}()
			manifest, err := d.service.Export(ctx, opContext(call), p.Name, w, sandbox.ExportOptions{IncludeCache: p.IncludeCache})
			if err != nil {
				return nil, err
			}
			dl, err := publish()
			if err != nil {
				return nil, err
			}
			published = true
			return controlapi.ExportResult{Manifest: manifest, Download: &dl}, nil
		}
		// A client from before the blob transfers takes the archive in the
		// result, which one line carries only for a nearly empty sandbox;
		// the buffer stops there instead of holding a whole archive.
		var buf bytes.Buffer
		manifest, err := d.service.Export(ctx, opContext(call), p.Name, &countingWriter{w: &buf, limit: inlineArchiveBytes, inline: true}, sandbox.ExportOptions{IncludeCache: p.IncludeCache})
		if err != nil {
			return nil, err
		}
		return controlapi.ExportResult{Manifest: manifest, Archive: buf.Bytes()}, nil
	}, both)
	d.server.Handle(controlapi.MethodSandboxImport, func(ctx context.Context, call *control.Call) (any, error) {
		var p controlapi.ImportParams
		if err := call.Params(&p); err != nil {
			return nil, err
		}
		opts := sandbox.ImportOptions{Name: p.Name, Adapter: p.Adapter, Project: p.Project, DryRun: p.DryRun, Profile: p.Profile}
		if p.UploadID == "" {
			return d.service.Import(ctx, opContext(call), bytes.NewReader(p.Archive), opts)
		}
		if len(p.Archive) > 0 {
			return nil, ops.New(ops.CategoryInvalidInput, "an import names an archive or an upload, not both")
		}
		r, done, err := d.blobs.take(uploadPrincipal(call), p.UploadID)
		if err != nil {
			return nil, err
		}
		// A dry run leaves the upload for the import that follows; an
		// import uses it up, whether it succeeds or not.
		defer done(!p.DryRun)
		return d.service.Import(ctx, opContext(call), r, opts)
	}, both)
	d.server.Handle(controlapi.MethodBlobUploadBegin, func(ctx context.Context, call *control.Call) (any, error) {
		var p controlapi.BlobUploadBeginParams
		if err := call.Params(&p); err != nil {
			return nil, err
		}
		id, err := d.blobs.beginUpload(uploadPrincipal(call), p.Size, p.SHA256)
		if err != nil {
			return nil, err
		}
		return controlapi.BlobUploadBeginResult{UploadID: id, ChunkBytes: controlapi.BlobChunkBytes}, nil
	}, both)
	d.server.Handle(controlapi.MethodBlobUploadChunk, func(ctx context.Context, call *control.Call) (any, error) {
		var p controlapi.BlobUploadChunkParams
		if err := call.Params(&p); err != nil {
			return nil, err
		}
		got, err := d.blobs.chunk(uploadPrincipal(call), p.UploadID, p.Offset, p.Data)
		if err != nil {
			return nil, err
		}
		return controlapi.BlobUploadChunkResult{Received: got}, nil
	}, both)
	d.server.Handle(controlapi.MethodBlobUploadCommit, func(ctx context.Context, call *control.Call) (any, error) {
		var p controlapi.BlobUploadParams
		if err := call.Params(&p); err != nil {
			return nil, err
		}
		return map[string]any{"committed": p.UploadID}, d.blobs.commit(uploadPrincipal(call), p.UploadID)
	}, both)
	d.server.Handle(controlapi.MethodBlobUploadAbort, func(ctx context.Context, call *control.Call) (any, error) {
		var p controlapi.BlobUploadParams
		if err := call.Params(&p); err != nil {
			return nil, err
		}
		return map[string]any{"aborted": p.UploadID}, d.blobs.abortUpload(uploadPrincipal(call), p.UploadID)
	}, both)
	d.server.Handle(controlapi.MethodBlobDownloadChunk, func(ctx context.Context, call *control.Call) (any, error) {
		var p controlapi.BlobDownloadChunkParams
		if err := call.Params(&p); err != nil {
			return nil, err
		}
		data, err := d.blobs.read(uploadPrincipal(call), p.DownloadID, p.Offset)
		if err != nil {
			return nil, err
		}
		return controlapi.BlobDownloadChunkResult{Data: data}, nil
	}, both)
	d.server.Handle(controlapi.MethodBlobDownloadEnd, func(ctx context.Context, call *control.Call) (any, error) {
		var p controlapi.BlobDownloadParams
		if err := call.Params(&p); err != nil {
			return nil, err
		}
		return map[string]any{"ended": p.DownloadID}, d.blobs.endDownload(uploadPrincipal(call), p.DownloadID)
	}, both)
	d.server.Handle(controlapi.MethodSandboxUpgrade, func(ctx context.Context, call *control.Call) (any, error) {
		var p controlapi.UpgradeParams
		if err := call.Params(&p); err != nil {
			return nil, err
		}
		opts := sandbox.UpgradeOptions{Image: p.Image, NoBackup: p.NoBackup, NoAgent: p.NoAgent}
		if !p.Apply {
			return d.service.UpgradePlan(ctx, p.Name, opts)
		}
		return d.service.Upgrade(ctx, opContext(call), p.Name, opts)
	}, both)
	d.server.Handle(controlapi.MethodImageStatus, func(ctx context.Context, call *control.Call) (any, error) {
		var p controlapi.ImageStatusParams
		if err := call.Params(&p); err != nil {
			return nil, err
		}
		return d.imageStatus(ctx, p.Ref)
	}, both)
	d.server.Handle(controlapi.MethodImageRefresh, func(ctx context.Context, call *control.Call) (any, error) {
		var p controlapi.ImageRefreshParams
		if err := call.Params(&p); err != nil {
			return nil, err
		}
		return d.refreshImage(ctx, p, imagerefresh.TriggerManual, func(msg string) {
			_ = call.Progress(control.Progress{Stage: "image refresh", Message: msg})
		})
	}, both)
	d.server.Handle(controlapi.MethodImageRefreshStatus, func(ctx context.Context, _ *control.Call) (any, error) {
		return d.refreshStatus(ctx), nil
	}, both)
	d.server.Handle(controlapi.MethodImageImportBegin, func(ctx context.Context, call *control.Call) (any, error) {
		var p controlapi.ImageImportBeginParams
		if err := call.Params(&p); err != nil {
			return nil, err
		}
		var id string
		var err error
		if p.Kind == controlapi.ImageKindVM {
			id, err = d.uploads.beginVM(uploadPrincipal(call), p.Size, p.SHA256)
		} else {
			id, err = d.uploads.begin(uploadPrincipal(call), p.Size, p.SHA256, d.images)
		}
		if err != nil {
			return nil, err
		}
		return controlapi.ImageImportBeginResult{UploadID: id, ChunkBytes: controlapi.ImageChunkBytes}, nil
	}, both)
	d.server.Handle(controlapi.MethodImageImportChunk, func(ctx context.Context, call *control.Call) (any, error) {
		var p controlapi.ImageImportChunkParams
		if err := call.Params(&p); err != nil {
			return nil, err
		}
		got, err := d.uploads.chunk(uploadPrincipal(call), p.UploadID, p.Offset, p.Data)
		if err != nil {
			return nil, err
		}
		return controlapi.ImageImportChunkResult{Received: got}, nil
	}, both)
	d.server.Handle(controlapi.MethodImageImportCommit, func(ctx context.Context, call *control.Call) (any, error) {
		var p controlapi.ImageImportCommitParams
		if err := call.Params(&p); err != nil {
			return nil, err
		}
		// The load of a multi-gigabyte archive takes minutes; progress frames
		// keep the client's deadline alive and the operator informed.
		last := time.Time{}
		progress := func(line string) {
			if time.Since(last) < 2*time.Second {
				return
			}
			last = time.Now()
			_ = call.Progress(control.Progress{Stage: "loading image", Message: line})
		}
		res, err := d.uploads.commit(ctx, uploadPrincipal(call), p.UploadID, d.images, progress)
		if err != nil {
			return nil, err
		}
		// Sandboxes pin these images later; the journal of who loaded which
		// digest is the daemon log.
		d.logger.Info("image imported", "principal", uploadPrincipal(call), "refs", res.Refs, "digests", res.Digests, "sha256", res.SHA256, "bytes", res.Bytes)
		return res, nil
	}, both)
	d.server.Handle(controlapi.MethodImageImportAbort, func(ctx context.Context, call *control.Call) (any, error) {
		var p controlapi.ImageImportAbortParams
		if err := call.Params(&p); err != nil {
			return nil, err
		}
		return map[string]any{"aborted": p.UploadID}, d.uploads.abort(uploadPrincipal(call), p.UploadID)
	}, both)
	d.server.Handle(controlapi.MethodOperationGet, func(ctx context.Context, call *control.Call) (any, error) {
		var p controlapi.OperationParams
		if err := call.Params(&p); err != nil {
			return nil, err
		}
		op, err := d.service.Operation(ctx, p.ID)
		if err != nil {
			return nil, err
		}
		// Requests may carry env values; redact them before returning.
		return redactOperation(op), nil
	}, both)
}

// egressLogTime reads one of egress.log's timestamps; an empty value is the
// zero time.
func egressLogTime(field, value string) (time.Time, error) {
	if value == "" {
		return time.Time{}, nil
	}
	t, err := time.Parse(time.RFC3339Nano, value)
	if err != nil {
		return time.Time{}, ops.Newf(ops.CategoryInvalidInput, "parameter %s of %s is not an RFC 3339 timestamp: %q", field, controlapi.MethodEgressLog, value)
	}
	return t, nil
}

// redactOperation strips credential-like values from the journalled request
// and result before they reach a client. Secret imports never enter the
// journal at all (control.Sensitive); this covers everything else.
func redactOperation(op *store.Operation) *store.Operation {
	if op == nil {
		return nil
	}
	cp := *op
	if len(op.Request) > 0 {
		cp.Request = redact.JSONKeys(op.Request)
	}
	if len(op.Result) > 0 {
		cp.Result = redact.JSONKeys(op.Result)
	}
	if len(op.Error) > 0 {
		// An error text may quote what failed, and what failed may have
		// been a credential; the live response is redacted by shape, the
		// journal copy gets the same treatment on the way out.
		cp.Error = json.RawMessage(redact.Secrets(string(op.Error)))
	}
	return &cp
}

// vsockCIDLookup asks the QEMU member of the set for a runtime's guest CID,
// for the ingress relay of a VM sandbox (ADR-0037 D4).
func vsockCIDLookup(set *backend.Set) func(ctx context.Context, ref backend.RuntimeRef) (uint32, error) {
	return func(ctx context.Context, ref backend.RuntimeRef) (uint32, error) {
		member, ok := set.Member(ref.Backend)
		if !ok {
			return 0, ops.New(ops.CategoryUnsupported, "backend "+ref.Backend+" is not available on this daemon")
		}
		p, ok := member.(interface {
			VsockCID(ctx context.Context, ref backend.RuntimeRef) (uint32, error)
		})
		if !ok {
			return 0, ops.New(ops.CategoryUnsupported, "backend "+ref.Backend+" has no vsock address")
		}
		return p.VsockCID(ctx, ref)
	}
}

// backendInfos renders the probed capabilities of every backend for
// system.info, the container backend first, the others by name.
func backendInfos(caps map[string]backend.Capabilities) []controlapi.BackendInfoResult {
	if len(caps) == 0 {
		return nil
	}
	names := make([]string, 0, len(caps))
	for name := range caps {
		if name != backend.BackendDocker {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	if _, ok := caps[backend.BackendDocker]; ok {
		names = append([]string{backend.BackendDocker}, names...)
	}
	out := make([]controlapi.BackendInfoResult, 0, len(names))
	for _, name := range names {
		c := caps[name]
		out = append(out, controlapi.BackendInfoResult{Name: name, ServerVersion: c.ServerVersion, StorageDriver: c.StorageDriver, SupportsPause: c.SupportsPause})
	}
	return out
}
