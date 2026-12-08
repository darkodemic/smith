package services

import (
	"context"
	"runtime"
	"sync"
	"sync/atomic"
	"time"

	"github.com/darkodemic/smith/internal/client"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/version"
)

// Polling intervals (ADR-0031 D4, which ADR-0041 takes over): the fleet is
// read every two seconds while the window is visible; while smithd does not
// answer, every ten. Nothing is read while the window is hidden.
const (
	pollEvery        = 2 * time.Second
	pollUnreachable  = 10 * time.Second
	pollCallTimeout  = 15 * time.Second
	statsCallTimeout = 10 * time.Second
)

// hostOSName is the operating system this application runs on; a test
// sets another with setHostOS. It is read by the poller while a test may
// set it, so it is held atomically.
var hostOSName atomic.Value

func init() { hostOSName.Store(runtime.GOOS) }

// hostOS is the operating system this application runs on.
func hostOS() string { return hostOSName.Load().(string) }

// setHostOS sets the operating system the application takes itself to run
// on: a seam for tests.
func setHostOS(name string) { hostOSName.Store(name) }

// errClientOnly is what the window shows on a device that cannot have a
// daemon of its own, while no workstation is chosen: smithd runs on Linux
// (ADR-0033), so "this host" is nothing to wait for there.
var errClientOnly = ops.New(ops.CategoryUnsupported, "smithd runs on Linux only: on this device the application is a client of a workstation, and none is chosen").
	WithRemediation("register the workstation under Remotes and use it")

// Options configure the Core.
type Options struct {
	// ConfigPath is the host configuration file that names the local
	// control socket; empty means the default of the client core.
	ConfigPath string
	// Emit sends an event to the window; nil drops events.
	Emit Emitter
	// PollEvery and PollUnreachable replace the intervals in tests.
	PollEvery, PollUnreachable time.Duration
}

// Core is the state the bound services share: which daemon the application
// talks to, the poller and the last snapshot. It is not bound to the
// window; the services that are hold a pointer to it.
//
// The poller owns one long-lived session for its reads. Every other call
// opens a session of its own (Core.open): a session's idempotency key makes
// a repeated method the same request to the daemon, and a long action on
// the poller's connection would stop the polling for its duration.
type Core struct {
	opts Options

	mu       sync.Mutex
	snapshot FleetSnapshot
	visible  bool
	// session is the poller's connection and remote the target it was
	// opened for; a changed target replaces it.
	session *client.Session
	remote  string
	started bool

	wake chan struct{}
	done chan struct{}
	stop context.CancelFunc

	// busy holds the sandboxes something of this application works on
	// now: an action, or a maintenance of the host that touches a
	// sandbox's disk. A second thing on the same sandbox is refused
	// instead of queued behind the first.
	busyMu sync.Mutex
	busy   map[string]bool
	// defaults is held by every call of this application that can change
	// which profile is the default of an agent, or that decides from
	// which one is: the profile calls and the approval of a project's
	// configuration (Profiles and Projects are separate services).
	defaults sync.Mutex
	// held says why a sandbox stays taken after the work that took it: it
	// is not let go for the rest of this run of the application.
	held map[string]string
}

// claim takes a sandbox for one piece of work; false when it is taken.
func (c *Core) claim(sandbox string) bool {
	c.busyMu.Lock()
	defer c.busyMu.Unlock()
	if c.busy[sandbox] {
		return false
	}
	if c.busy == nil {
		c.busy = map[string]bool{}
	}
	c.busy[sandbox] = true
	return true
}

// release lets a sandbox go. One that is kept is not let go.
func (c *Core) release(sandbox string) {
	c.busyMu.Lock()
	defer c.busyMu.Unlock()
	if _, kept := c.held[sandbox]; kept {
		return
	}
	delete(c.busy, sandbox)
}

// keep leaves a sandbox that is taken so for the rest of this run, with
// the reason; no later release lets it go.
func (c *Core) keep(sandbox, why string) {
	c.busyMu.Lock()
	defer c.busyMu.Unlock()
	if c.busy == nil {
		c.busy = map[string]bool{}
	}
	if c.held == nil {
		c.held = map[string]string{}
	}
	c.busy[sandbox], c.held[sandbox] = true, why
}

// heldWhy is why a sandbox is kept, empty when it is not.
func (c *Core) heldWhy(sandbox string) string {
	c.busyMu.Lock()
	defer c.busyMu.Unlock()
	return c.held[sandbox]
}

// busyProblem says why an action on a sandbox that is taken is refused.
func (c *Core) busyProblem(sandbox string) *ops.Error {
	if why := c.heldWhy(sandbox); why != "" {
		return ops.New(ops.CategoryConflict, sandbox+" is held: "+why)
	}
	return ops.New(ops.CategoryConflict, "another action on "+sandbox+" is still running").WithRemediation("wait for it to end")
}

// NewCore returns a Core that does nothing until Start.
func NewCore(opts Options) *Core {
	if opts.PollEvery <= 0 {
		opts.PollEvery = pollEvery
	}
	if opts.PollUnreachable <= 0 {
		opts.PollUnreachable = pollUnreachable
	}
	if opts.Emit == nil {
		opts.Emit = func(string, any) {}
	}
	return &Core{opts: opts, visible: true, wake: make(chan struct{}, 1), snapshot: FleetSnapshot{Sandboxes: []SandboxRow{}, Target: Target{Kind: "local", ClientVersion: version.Version}}}
}

// Start begins polling. It returns at once; the first snapshot follows as
// an event.
func (c *Core) Start(ctx context.Context) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.started {
		return
	}
	c.started = true
	ctx, c.stop = context.WithCancel(ctx)
	c.done = make(chan struct{})
	go c.loop(ctx)
}

// Stop ends the polling and closes the poller's connection.
func (c *Core) Stop() {
	c.mu.Lock()
	stop, done := c.stop, c.done
	c.mu.Unlock()
	if stop == nil {
		return
	}
	stop()
	<-done
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.session != nil {
		c.session.Close()
		c.session = nil
	}
}

// SetVisible tells the poller whether anyone looks at the window. A hidden
// or minimised window is not polled for; becoming visible polls at once.
func (c *Core) SetVisible(visible bool) {
	c.mu.Lock()
	changed := c.visible != visible
	c.visible = visible
	c.mu.Unlock()
	if changed && visible {
		c.Wake()
	}
}

// Wake asks for a poll now instead of at the next interval: after an action
// changed the fleet, or when the person asks for a refresh.
func (c *Core) Wake() {
	select {
	case c.wake <- struct{}{}:
	default:
	}
}

// Snapshot returns the last snapshot the poller took.
func (c *Core) Snapshot() FleetSnapshot {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.snapshot
}

func (c *Core) loop(ctx context.Context) {
	defer close(c.done)
	for {
		wait := c.opts.PollEvery
		c.mu.Lock()
		visible := c.visible
		c.mu.Unlock()
		if visible {
			if snap := c.poll(ctx); !snap.Target.Reachable {
				wait = c.opts.PollUnreachable
			}
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-c.wake:
			timer.Stop()
		case <-timer.C:
		}
	}
}

// poll reads the fleet once, stores the snapshot and emits it.
func (c *Core) poll(loop context.Context) FleetSnapshot {
	ctx, cancel := context.WithTimeout(loop, pollCallTimeout)
	defer cancel()
	target, rows, err := c.read(ctx)

	c.mu.Lock()
	snap := c.snapshot
	if snap.Target.Kind != target.Kind || snap.Target.Name != target.Name {
		// Another daemon: the rows on the screen are not its fleet, and
		// showing them under its name, even as stale, would be a lie that
		// an action could act on.
		snap.Sandboxes, snap.TakenAt = []SandboxRow{}, time.Time{}
	}
	snap.Seq++
	snap.Target = target
	snap.At = time.Now()
	if err == nil {
		snap.Sandboxes, snap.Stale, snap.TakenAt = rows, false, snap.At
	} else {
		// The last known rows stay on the screen, marked as stale.
		snap.Stale = !snap.TakenAt.IsZero()
	}
	c.snapshot = snap
	c.mu.Unlock()

	// A poll that ran into its own deadline is news for the window, which
	// would otherwise keep showing the old rows as live; only a poll that
	// was cut short because the application stops is not.
	if loop.Err() == nil {
		c.opts.Emit(EventFleet, snap)
	}
	return snap
}

// read resolves the target and reads its fleet over the poller's session.
// The returned Target describes the outcome either way.
func (c *Core) read(ctx context.Context) (Target, []SandboxRow, error) {
	target := Target{Kind: "local", ClientVersion: version.Version}
	unreachable := func(err error) (Target, []SandboxRow, error) {
		target.Reachable, target.Problem = false, problemOf(err)
		c.dropSession()
		return target, nil, err
	}
	name, source, err := client.ResolveRemote("")
	if err != nil {
		return unreachable(err)
	}
	if name != "" {
		target.Kind, target.Name, target.Source = "remote", name, source
	}
	clean(&target)
	if name == "" && hostOS() != "linux" {
		target.ClientOnly = true
		return unreachable(errClientOnly)
	}
	s, err := c.pollSession(ctx, name)
	if err != nil {
		return unreachable(err)
	}
	ping, err := client.Ping(ctx, s)
	if err != nil {
		return unreachable(err)
	}
	target.Reachable = true
	target.DaemonVersion, target.Role, target.Starting = ping.Version, ping.Role, ping.Starting
	target.Skew = ping.Version != version.Version
	clean(&target)
	if ping.Starting {
		// Until the reconciliation is over every other call is refused;
		// the window shows "starting" over the last known rows.
		return target, nil, errStarting
	}
	list, err := client.ListSandboxes(ctx, s)
	if err != nil {
		return unreachable(err)
	}
	usage := map[string]*Usage{}
	sctx, cancel := context.WithTimeout(ctx, statsCallTimeout)
	// The statistics sample every running sandbox and may fail on their
	// own; the fleet is shown without them then.
	if stats, err := client.Stats(sctx, s); err == nil {
		for _, st := range stats {
			if st.Sampled {
				usage[st.Name] = &Usage{CPUPercent: st.CPUPercent, MemoryBytes: st.MemoryBytes, MemoryMax: st.MemoryMax, Pids: st.Pids, PidsMax: st.PidsMax}
			}
		}
	}
	cancel()
	rows := make([]SandboxRow, 0, len(list))
	for _, r := range list {
		rows = append(rows, SandboxRow{
			ID: r.ID, Name: r.Name, Project: r.Project, Runtime: r.Runtime, Agent: r.Agent, Adapter: r.Adapter,
			Access: r.Access, Auth: r.Auth, Backend: r.Backend, Terminal: r.Terminal,
			LastActivity: r.LastActivity, OlderImage: r.OlderImage, Usage: usage[r.Name],
		})
	}
	clean(&rows)
	return target, rows, nil
}

// errStarting marks a poll that reached a daemon which is still starting.
var errStarting = &Error{Problem: Problem{Category: "precondition_failed", Message: "smithd is starting"}}

// pollSession returns the poller's session for the remote, opening it when
// there is none or when the target changed since the last poll.
func (c *Core) pollSession(ctx context.Context, remote string) (*client.Session, error) {
	c.mu.Lock()
	s, same := c.session, c.remote == remote
	c.mu.Unlock()
	if s != nil && same {
		return s, nil
	}
	c.dropSession()
	s, err := client.Open(ctx, c.target(remote))
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	c.session, c.remote = s, remote
	c.mu.Unlock()
	return s, nil
}

func (c *Core) dropSession() {
	c.mu.Lock()
	s := c.session
	c.session = nil
	c.mu.Unlock()
	if s != nil {
		s.Close()
	}
}

func (c *Core) target(remote string) client.Target {
	return client.Target{Remote: remote, ConfigPath: c.opts.ConfigPath}
}

// open returns a session of its own for one call of a bound method, on the
// target in effect now. The caller closes it.
func (c *Core) open(ctx context.Context) (*client.Session, error) {
	_, s, err := c.openNamed(ctx)
	return s, err
}

// openNamed is open that also says which remote the session is for; empty
// for the local daemon.
//
// The call is refused when the daemon in effect is no longer the one the
// window shows: after `smith remote use` in a terminal, the rows and lists
// on the screen belong to the previous daemon until the next snapshot, and
// a click on one of them must not act on a sandbox of the same name
// somewhere else. The poller is woken, so the window catches up at once.
func (c *Core) openNamed(ctx context.Context) (string, *client.Session, error) {
	name, _, err := client.ResolveRemote("")
	if err != nil {
		return "", nil, err
	}
	if name == "" && hostOS() != "linux" {
		// No call of a screen dials a local daemon that cannot exist.
		return "", nil, errClientOnly
	}
	c.mu.Lock()
	shown, seen := c.snapshot.Target, c.snapshot.Seq > 0
	c.mu.Unlock()
	if seen && shown.Name != name {
		c.Wake()
		return "", nil, ops.New(ops.CategoryConflict, "the daemon this application talks to changed to "+whereOf(name)+" while the window still showed "+whereOf(shown.Name)).
			WithRemediation("look at the screen again and repeat the action")
	}
	s, err := client.Open(ctx, c.target(name))
	return name, s, err
}

// whereOf names a daemon for a sentence: "this host" or "workstation X".
func whereOf(remote string) string {
	if remote == "" {
		return "this host"
	}
	return "workstation " + remote
}
