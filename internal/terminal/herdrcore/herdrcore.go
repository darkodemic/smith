// Package herdrcore integrates herdr-core (`hc`), the terminal server the
// Herdr desktop and phone apps are built on, as a second terminal provider
// next to the Herdr TUI adapter (ADR-0038). smith-session-init runs the core
// inside the sandbox; Smith starts the agent as the program of a terminal of
// its own, straight from an argv, and reads the terminal's record afterwards.
// Everything goes through the documented CLI/JSON surface of herdr-core
// 0.1.21 as the sandbox user (docs/observations/herdr-core-spike.md).
//
// Three properties of herdr-core shape this adapter. Any `hc` call starts a
// core when none answers, so "a core answers" never means "the supervisor's
// core runs": EnsureServer reads the supervisor's own record first and
// compares process ids. And a terminal's record outlives its program, with
// the exit code in it, so no exit file and no process probe are needed.
// The third comes from the Herdr app, a client of the same core: it shows
// only terminals that carry its space and tab labels, and it turns herdr-core's
// keep on for a terminal it shows. Launch therefore sets those labels, and a
// kept terminal whose agent was lost holds a shell under the agent's name,
// which is told apart from the agent by the record's argv (appLabels,
// replaced).
package herdrcore

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"path"
	"strings"
	"time"

	"github.com/darkodemic/smith/internal/backend"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/terminal"
)

// Image contract paths and names.
const (
	DefaultBinary      = "/usr/local/bin/herdr-core"
	DefaultUser        = "dev"
	DefaultHome        = "/home/dev"
	DefaultSessionInit = "/usr/local/libexec/smith-session-init"
	// Name is the provider identifier in configuration and bindings.
	Name = "herdr-core"
	// Service is the name smith-session-init supervises the core under
	// (sessioninit.TerminalHerdrCore; the supervisor package is not imported
	// here so that the adapter stays free of the in-image code).
	Service = "herdr-core"
	// LabelKey is the label every terminal Smith starts carries; its value
	// is the launch name.
	LabelKey = "smith"
	// SpaceLabel and TabLabel are the labels the Herdr app places a terminal
	// by: a terminal that carries both shows up in the app under that space
	// and tab, and one without them stays out of the app's screens
	// (defaults/AGENTS.md of the herdr-app repository, read on 23 November
	// 2026). The values are ids local to the machine; an id the app does not
	// know becomes a new space or tab.
	SpaceLabel = "herdr.space"
	TabLabel   = "herdr.tab"
)

// appLabels returns the space and tab labels of the terminal a launch gets
// in a sandbox: one space for the sandbox, and in it one tab for each launch
// name. The ids are derived from the sandbox id and the launch name and from
// nothing else, so every start of the same agent lands in the same space and
// tab of the app, and no state has to be kept for it. They have the shape of
// the app's own ids: a two-letter prefix and 32 hex digits. Without a
// sandbox id there is nothing stable to derive them from, and the terminal
// gets none.
func appLabels(sandboxID, title string) []string {
	if sandboxID == "" {
		return nil
	}
	id := func(of string) string {
		sum := sha256.Sum256([]byte("smith/" + of))
		return hex.EncodeToString(sum[:16])
	}
	return []string{SpaceLabel + "=sp" + id("space/"+sandboxID), TabLabel + "=tb" + id("tab/"+sandboxID+"/"+title)}
}

// Terminal states and error kinds of the herdr-core CLI.
const (
	stateLive     = "live"
	stateFinished = "finished"
	kindNotFound  = "not_found"
)

// Provider implements terminal.Provider for herdr-core.
type Provider struct {
	Binary string
	User   string
	Home   string
	// SessionInit is the in-image supervisor whose `agent launch` wrapper
	// the terminal runs (ADR-0010). It is required: the terminal's argv
	// never carries the agent's own argv or environment.
	SessionInit string
	// LaunchTimeout bounds how long Launch waits for the wrapper to become
	// the agent.
	LaunchTimeout time.Duration
	// ServerTimeout bounds how long EnsureServer waits for the supervisor's
	// core after the runtime came up.
	ServerTimeout time.Duration
	// Now and Sleep are injectable for tests.
	Now   func() time.Time
	Sleep func(time.Duration)
}

// New returns a provider with the image defaults.
func New() *Provider {
	return &Provider{Binary: DefaultBinary, User: DefaultUser, Home: DefaultHome, SessionInit: DefaultSessionInit, LaunchTimeout: 20 * time.Second, ServerTimeout: 45 * time.Second}
}

// Name implements terminal.Provider.
func (p *Provider) Name() string { return Name }

// SocketPath is the socket of the core's default session in the sandbox
// home. SSH clients (`herdr-core connect`) resolve the same path, which is
// why neither HC_SOCKET nor HC_SESSION is ever set for the core.
func (p *Provider) SocketPath() string {
	return path.Join(p.Home, ".local", "state", "herdr-core", "default", "default.sock")
}

func (p *Provider) env() []string {
	return []string{"HOME=" + p.Home, "TERM=xterm-256color", "PATH=/usr/local/bin:/usr/bin:/bin"}
}

// failure is the error document herdr-core prints on stderr with a
// non-zero exit: {"error":{"kind":…,"message":…,"hint":…}}.
type failure struct {
	Kind    string `json:"kind"`
	Message string `json:"message"`
	Hint    string `json:"hint"`
	exit    int
	stderr  string
}

func (f *failure) text() string {
	if f.Message != "" {
		return f.Message
	}
	return strings.TrimSpace(f.stderr)
}

// parseFailure finds the error document among the stderr lines; herdr-core
// may print a plain notice before it (the missing systemd user manager).
func parseFailure(exit int, stderr []byte) *failure {
	f := &failure{exit: exit, stderr: string(stderr)}
	for _, line := range strings.Split(string(stderr), "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "{") {
			continue
		}
		var doc struct {
			Error *failure `json:"error"`
		}
		if json.Unmarshal([]byte(line), &doc) == nil && doc.Error != nil {
			f.Kind, f.Message, f.Hint = doc.Error.Kind, doc.Error.Message, doc.Error.Hint
			break
		}
	}
	return f
}

// call executes a herdr-core subcommand as the sandbox user. A command that
// ran and refused comes back as a failure; err is set only when it could
// not be run at all.
func (p *Provider) call(ctx context.Context, exec backend.Executor, args ...string) ([]byte, *failure, error) {
	argv := append([]string{p.Binary}, args...)
	res, err := exec.Exec(ctx, backend.Command{Argv: argv, Env: p.env(), User: p.User, Timeout: 30 * time.Second})
	if err != nil {
		return nil, nil, ops.Wrap(execCategory(err), err, "herdr-core "+strings.Join(args, " ")+" could not run: "+ops.Coerce(err).Message)
	}
	if res.ExitCode != 0 {
		return nil, parseFailure(res.ExitCode, res.Stderr), nil
	}
	return res.Stdout, nil, nil
}

// run is call for the commands whose refusal is always an error.
func (p *Provider) run(ctx context.Context, exec backend.Executor, args ...string) ([]byte, error) {
	out, fail, err := p.call(ctx, exec, args...)
	if err != nil {
		return nil, err
	}
	if fail != nil {
		return nil, ops.Newf(ops.CategoryBackend, "herdr-core %s exited %d: %s", strings.Join(args, " "), fail.exit, fail.text())
	}
	return out, nil
}

// execCategory keeps the category the backend gave an exec failure, so a
// timeout stays a timeout, and calls anything unclassified a backend error.
func execCategory(err error) ops.Category {
	if e, ok := ops.As(err); ok {
		return e.Category
	}
	return ops.CategoryBackend
}

// Probe implements terminal.Provider. It asks the binary only: a status
// call would start a core, and the supervisor may not have started its own
// yet. The protocol generation is not a number the CLI reports; the image
// lock records it (ADR-0027 D2), so Protocol stays zero.
func (p *Provider) Probe(ctx context.Context, exec backend.Executor) (terminal.Capabilities, error) {
	out, err := p.run(ctx, exec, "--version")
	if err != nil {
		return terminal.Capabilities{}, ops.Coerce(err).WithRemediation("the runtime image must contain the pinned herdr-core binary at " + p.Binary)
	}
	fields := strings.Fields(string(out))
	if len(fields) < 2 {
		return terminal.Capabilities{}, ops.New(ops.CategoryPrecondition, "cannot parse the herdr-core version from "+strings.TrimSpace(string(out)))
	}
	return terminal.Capabilities{Provider: Name, Version: fields[1], Headless: true, Observers: true}, nil
}

// serverStatus is the part of `hc server status --json` (0.1.21) read here.
type serverStatus struct {
	PID     int    `json:"pid"`
	Version string `json:"version"`
}

// EnsureServer implements terminal.Provider. The supervisor owns the core,
// so this waits for the supervisor to report it ready and never asks
// herdr-core before that: the question itself would start a second core.
// Once the supervisor's core is ready, the core that answers must be that
// process. Another one was started by an `hc` call or an SSH client after
// the supervised core ended, and nothing stops its terminals with the
// sandbox, so the launch is refused.
//
// There is no managed configuration to check: herdr-core restores nothing
// by itself unless keep is on for a terminal. Launch never passes --keep,
// and a terminal a client turned it on for comes back as a shell, never as
// the agent (replaced), so cold resume stays Smith's.
func (p *Provider) EnsureServer(ctx context.Context, exec backend.Executor, ref terminal.Ref) (terminal.Ref, error) {
	deadline := p.now().Add(p.serverTimeout())
	supervised := 0
	for {
		sup := p.supervisor(ctx, exec)
		if sup.listed && sup.state == "ready" {
			supervised = sup.pid
			break
		}
		if sup.listed && sup.state != "starting" {
			return ref, ops.Newf(ops.CategoryPrecondition, "the herdr-core server %s inside the sandbox: %s", sup.state, sup.detail).
				WithRemediation("read the sandbox-init log (`smith logs`) and ~/.local/state/herdr-core/default/core.log in the sandbox; `smith stop` and `smith start` bring a supervised core back")
		}
		if sup.known && !sup.listed {
			return ref, ops.New(ops.CategoryPrecondition, "this runtime was not started with the herdr-core terminal").
				WithRemediation("the terminal provider is fixed when the runtime starts: `smith stop` and `smith start` the sandbox")
		}
		if p.now().After(deadline) || ctx.Err() != nil {
			return ref, ops.New(ops.CategoryPrecondition, "the herdr-core server is not ready in the sandbox").
				WithRemediation("smith-session-init starts it with the runtime; check `smith-session-init status` inside the sandbox and the HERDR_CORE_READY marker")
		}
		p.sleep(500 * time.Millisecond)
	}
	out, err := p.run(ctx, exec, "server", "status", "--json")
	if err != nil {
		return ref, err
	}
	var st serverStatus
	if err := json.Unmarshal(out, &st); err != nil {
		return ref, ops.Wrap(ops.CategoryBackend, err, "herdr-core server status is not valid JSON")
	}
	if st.PID != supervised {
		return ref, ops.Newf(ops.CategoryPrecondition, "the herdr-core that answers in the sandbox (pid %d) is not the one smith-session-init started (pid %d)", st.PID, supervised).
			WithRemediation("a client or an `hc` call started a core of its own after the supervised one ended; `smith stop` and `smith start` the sandbox")
	}
	ref.ServerName = "default"
	ref.SocketPath = p.SocketPath()
	return ref, nil
}

// supervised is the supervisor's record of the core service. known is false
// when the supervisor's status could not be read at all, listed when the
// status has an entry for the service.
type supervised struct {
	known, listed bool
	state, detail string
	pid           int
}

// supervisor reads the sandbox-init readiness record of the core. The
// records are world-readable, so the sandbox user can read them.
func (p *Provider) supervisor(ctx context.Context, exec backend.Executor) supervised {
	if p.SessionInit == "" {
		return supervised{}
	}
	res, err := exec.Exec(ctx, backend.Command{Argv: []string{p.SessionInit, "status"}, User: p.User, Timeout: 10 * time.Second})
	if err != nil || res.ExitCode != 0 {
		return supervised{}
	}
	var out struct {
		Services []struct {
			Name     string `json:"name"`
			State    string `json:"state"`
			PID      int    `json:"pid"`
			ExitCode int    `json:"exit_code"`
			Error    string `json:"error"`
		} `json:"services"`
	}
	if json.Unmarshal(res.Stdout, &out) != nil {
		return supervised{}
	}
	for _, s := range out.Services {
		if s.Name != Service {
			continue
		}
		detail := s.Error
		if detail == "" {
			detail = fmt.Sprintf("exit code %d", s.ExitCode)
		}
		return supervised{known: true, listed: true, state: s.State, detail: detail, pid: s.PID}
	}
	// The supervisor writes a service's record before it starts the
	// process, so a status that lists other services and not this one
	// belongs to a runtime started without herdr-core.
	return supervised{known: len(out.Services) > 0}
}

// record is the part of a terminal's record (`hc get --json`) read here.
type record struct {
	Address string `json:"address"`
	Name    string `json:"name"`
	State   string `json:"state"`
	// Argv is the program the terminal runs. It stays the launch wrapper's
	// after the wrapper became the agent, and becomes the shell's when
	// herdr-core puts a shell in place of a lost program (keep).
	Argv       []string          `json:"argv"`
	Labels     map[string]string `json:"labels"`
	PID        int               `json:"pid"`
	ExitCode   *int              `json:"exit_code"`
	Signal     *int              `json:"signal"`
	Reason     string            `json:"reason"`
	Foreground *struct {
		PID  int      `json:"pid"`
		Argv []string `json:"argv"`
	} `json:"foreground"`
	// Status is what the program itself reported through OSC 7501; null
	// for a program that reports nothing.
	Status *struct {
		State string `json:"state"`
	} `json:"status"`
}

// get reads one terminal's record; found is false when the core has no
// terminal at that address.
func (p *Provider) get(ctx context.Context, exec backend.Executor, address string) (rec record, found bool, err error) {
	out, fail, err := p.call(ctx, exec, "get", address, "--json")
	if err != nil {
		return record{}, false, err
	}
	if fail != nil {
		if fail.Kind == kindNotFound {
			return record{}, false, nil
		}
		return record{}, false, ops.Newf(ops.CategoryBackend, "herdr-core get %s exited %d: %s", address, fail.exit, fail.text())
	}
	if err := json.Unmarshal(out, &rec); err != nil {
		return record{}, false, ops.Wrap(ops.CategoryBackend, err, "herdr-core get is not valid JSON")
	}
	return rec, true, nil
}

// listed is one row of `hc ls`. A row is a summary with its own shape: its
// status is the bare state ("done"), where `hc get` has an object, so a row
// is never read as a record (seen with Codex and Claude Code on the
// reference host, 22 November 2026).
type listed struct {
	Address string `json:"address"`
	Name    string `json:"name"`
	State   string `json:"state"`
}

// list returns the terminals with their names and states; all includes the
// finished ones, whose records stay until removed.
func (p *Provider) list(ctx context.Context, exec backend.Executor, all bool) ([]listed, error) {
	args := []string{"ls", "--json"}
	if all {
		args = append(args, "--all")
	}
	out, err := p.run(ctx, exec, args...)
	if err != nil {
		return nil, err
	}
	var doc struct {
		Terminals []listed `json:"terminals"`
	}
	if err := json.Unmarshal(out, &doc); err != nil {
		return nil, ops.Wrap(ops.CategoryBackend, err, "herdr-core ls is not valid JSON")
	}
	return doc.Terminals, nil
}

// replaced reports whether the terminal no longer runs what Smith started in
// it. Launch never passes --keep, but a client can turn keep on afterwards,
// and the Herdr app does so for every terminal it shows. A kept terminal
// whose program was lost (a signal, a core that restarted) stays live with a
// shell in place of the program, under the same name and labels, and its
// record's argv is then the shell's. For a second or so before the shell
// appears the record is live with no process and with the reason of the
// loss, still under the wrapper's argv; that is the same terminal a moment
// earlier, and `hc kill` finishes it as well (both seen on the reference
// host, 23 November 2026). A record without an argv is not judged by it.
func (p *Provider) replaced(rec record) bool {
	if rec.State == stateLive && rec.PID == 0 && rec.Reason != "" {
		return true
	}
	return len(rec.Argv) > 0 && rec.Argv[0] != p.SessionInit
}

// launched reports whether the terminal's program is the agent already. The
// terminal starts as the supervisor's launch wrapper, which execs the agent
// in place (the process id stays), so the launch is complete once the
// terminal's own process no longer is the wrapper. Anything else in the
// foreground is a child of the agent: the wrapper starts none. A terminal
// whose program herdr-core replaced with a shell runs no agent, whatever is
// in its foreground.
func (p *Provider) launched(rec record, agentPath string) bool {
	fg := rec.Foreground
	if rec.State != stateLive || fg == nil || len(fg.Argv) == 0 || p.replaced(rec) {
		return false
	}
	if fg.PID != rec.PID {
		return true
	}
	for _, a := range fg.Argv {
		if a == agentPath {
			return true
		}
	}
	return fg.Argv[0] != p.SessionInit
}

// Launch implements terminal.Provider: one terminal named after the launch
// runs the supervisor's wrapper for the staged launch, started from its argv
// with nothing typed into a shell. The call returns once the wrapper has
// become the agent. The caller stages the launch document before and
// removes it after.
//
// The terminal carries the Herdr app's space and tab labels, so the app
// shows the agent under the sandbox's machine, in the same place after every
// start (appLabels).
//
// A live terminal of that name is never reused or doubled: it is an agent
// the daemon should have found (FindAgent) or something the operator
// started under Smith's name, and either way a second agent beside it would
// be the same conversation twice. The one exception is the shell herdr-core
// put in place of a lost agent in Smith's own terminal (replaced): no agent
// runs there, it holds the agent's name and its place in the app, and it is
// ended and removed like a finished record. Finished records of earlier runs
// are removed, because herdr-core keeps them and resolves a name to any of
// them.
func (p *Provider) Launch(ctx context.Context, exec backend.Executor, ref terminal.Ref, cmd backend.Command, title string) (terminal.AgentRef, error) {
	if len(cmd.Argv) == 0 || !path.IsAbs(cmd.Argv[0]) {
		return terminal.AgentRef{}, ops.New(ops.CategoryInvalidInput, "agent command must start with an absolute executable path")
	}
	if p.SessionInit == "" {
		return terminal.AgentRef{}, ops.New(ops.CategoryPrecondition, "the herdr-core provider needs the sandbox supervisor for the launch wrapper")
	}
	if !validTitle(title) {
		return terminal.AgentRef{}, ops.New(ops.CategoryInvalidInput, "terminal name must be a short identifier")
	}
	cwd := cmd.Cwd
	if cwd == "" {
		cwd = "/workspace"
	}
	terminals, err := p.list(ctx, exec, true)
	if err != nil {
		return terminal.AgentRef{}, err
	}
	for _, t := range terminals {
		if t.Name != title {
			continue
		}
		if t.State != stateFinished {
			ended, err := p.endReplaced(ctx, exec, t.Address, title)
			if err != nil {
				return terminal.AgentRef{}, err
			}
			if !ended {
				return terminal.AgentRef{}, ops.Newf(ops.CategoryConflict, "a live herdr-core terminal named %s (%s) already exists in the sandbox", title, t.Address).
					WithRemediation("attach to the sandbox and look at it; `hc kill " + t.Address + "` inside the sandbox ends its program, and the agent can be started again after that")
			}
		}
		// A record that went away in the meantime is what the removal is for.
		if _, fail, err := p.call(ctx, exec, "rm", t.Address, "--json"); err != nil {
			return terminal.AgentRef{}, err
		} else if fail != nil && fail.Kind != kindNotFound {
			return terminal.AgentRef{}, ops.Newf(ops.CategoryBackend, "herdr-core rm %s exited %d: %s", t.Address, fail.exit, fail.text())
		}
	}
	args := []string{"run", "--bg", "--json", "--name", title, "--cwd", cwd, "--label", LabelKey + "=" + title}
	for _, l := range appLabels(ref.SandboxID, title) {
		args = append(args, "--label", l)
	}
	args = append(args, "--no-parent", "--", p.SessionInit, "agent", "launch", "--id", title)
	out, err := p.run(ctx, exec, args...)
	if err != nil {
		return terminal.AgentRef{}, err
	}
	var started record
	if err := json.Unmarshal(out, &started); err != nil || started.Address == "" {
		return terminal.AgentRef{}, ops.New(ops.CategoryBackend, "herdr-core run returned no terminal address")
	}
	aref := terminal.AgentRef{PaneID: started.Address, Title: title, Command: cmd.Argv[0]}
	deadline := p.now().Add(p.timeout())
	for {
		rec, found, err := p.get(ctx, exec, started.Address)
		switch {
		case err != nil:
			// A failed read is retried until the deadline, like a slow start.
		case !found:
			return terminal.AgentRef{}, ops.Newf(ops.CategoryBackend, "the herdr-core terminal %s disappeared while the agent was starting", started.Address)
		case rec.State == stateFinished:
			// The record stays, with the output on it.
			return terminal.AgentRef{}, ops.Newf(ops.CategoryBackend, "agent exited with status %d before it became ready; `hc read %s` inside the sandbox shows its output", exitCode(rec), started.Address).
				WithRemediation("read the terminal through `smith ssh`, or run the agent command by hand there")
		case p.launched(rec, cmd.Argv[0]):
			aref.PID = rec.PID
			return aref, nil
		}
		if p.now().After(deadline) || ctx.Err() != nil {
			// A wrapper that never became the agent must not keep the name:
			// the next launch would be refused as a conflict.
			_, _, _ = p.call(context.WithoutCancel(ctx), exec, "kill", started.Address, "--json")
			return terminal.AgentRef{}, ops.New(ops.CategoryTimeout, "the agent did not start in the herdr-core terminal "+started.Address).
				WithRemediation("`hc read " + started.Address + "` inside the sandbox shows what the launch wrapper printed")
		}
		p.sleep(250 * time.Millisecond)
	}
}

// endReplaced ends a live terminal when it is Smith's own and herdr-core
// kept it after the agent was lost: the terminal carries Smith's label for
// this launch and holds a shell, or nothing yet (replaced). ended is false for every other live terminal,
// which is left alone. `hc kill` ends a kept terminal for good (it hangs up
// and then escalates). On the reference host the record was finished when
// the call returned; nothing documents that, so the record is read until it
// is. What the kill itself answered does not matter: a shell that ended on
// its own in the meantime is as good, and one that is still there after the
// deadline is reported.
func (p *Provider) endReplaced(ctx context.Context, exec backend.Executor, address, title string) (ended bool, err error) {
	rec, found, err := p.get(ctx, exec, address)
	if err != nil {
		return false, err
	}
	if !found || rec.State == stateFinished {
		return true, nil
	}
	if rec.Labels[LabelKey] != title || !p.replaced(rec) {
		return false, nil
	}
	if _, _, err := p.call(ctx, exec, "kill", address, "--json"); err != nil {
		return false, err
	}
	deadline := p.now().Add(10 * time.Second)
	for {
		// A failed read is retried until the deadline, as in Launch.
		if rec, found, err := p.get(ctx, exec, address); err == nil && (!found || rec.State == stateFinished) {
			return true, nil
		}
		if p.now().After(deadline) || ctx.Err() != nil {
			return false, ops.Newf(ops.CategoryTimeout, "the shell herdr-core left in the agent's terminal %s did not end", address).
				WithRemediation("`hc kill " + address + "` inside the sandbox ends it, and the agent can be started again after that")
		}
		p.sleep(250 * time.Millisecond)
	}
}

// exitCode is the exit status of a finished terminal the way a shell would
// report it: the code, 128 plus the signal for a program a signal ended,
// and -1 when the record has neither.
func exitCode(rec record) int {
	switch {
	case rec.ExitCode != nil:
		return *rec.ExitCode
	case rec.Signal != nil:
		return 128 + *rec.Signal
	}
	return -1
}

// agentState maps the status a program reported about itself (OSC 7501) to
// Smith's display states. A live program that reports nothing counts as
// working, as it does under Herdr TUI.
func agentState(rec record) terminal.AgentState {
	if rec.Status == nil {
		return terminal.AgentWorking
	}
	switch rec.Status.State {
	case "blocked":
		return terminal.AgentBlocked
	case "idle", "done", "error":
		return terminal.AgentIdle
	}
	return terminal.AgentWorking
}

// InspectAgent implements terminal.Provider from the terminal's record. The
// address names one terminal for the lifetime of the core's state, so a
// recycled process id cannot be mistaken for the agent; the process id is
// compared all the same, because a stop signals the recorded one and must
// never reach another program. A terminal the core no longer knows had its
// record removed after the program ended, or lost its home; both read as
// exited. So does a kept terminal whose agent herdr-core replaced with a
// shell; the agent's exit status is not in that record any more.
func (p *Provider) InspectAgent(ctx context.Context, exec backend.Executor, _ terminal.Ref, pane terminal.AgentRef) (terminal.AgentStatus, error) {
	st := terminal.AgentStatus{State: terminal.AgentUnknown, PID: pane.PID, ExitCode: -1}
	if pane.PaneID == "" {
		return st, ops.New(ops.CategoryInvalidInput, "agent reference has no herdr-core terminal address")
	}
	rec, found, err := p.get(ctx, exec, pane.PaneID)
	if err != nil {
		return st, err
	}
	switch {
	case !found:
		st.State = terminal.AgentExited
	case rec.State == stateFinished:
		st.State, st.ExitCode = terminal.AgentExited, exitCode(rec)
	case p.replaced(rec), pane.PID > 0 && rec.PID != pane.PID:
		st.State = terminal.AgentExited
	default:
		st.State = agentState(rec)
	}
	return st, nil
}

// FindAgent implements terminal.Provider: the live terminal with the given
// name, once its program is the agent, for a daemon that lost the handle
// between the launch and its record.
func (p *Provider) FindAgent(ctx context.Context, exec backend.Executor, _ terminal.Ref, title, agentPath string) (terminal.AgentRef, bool, error) {
	terminals, err := p.list(ctx, exec, false)
	if err != nil {
		return terminal.AgentRef{}, false, err
	}
	for _, t := range terminals {
		if t.Name != title || t.State != stateLive {
			continue
		}
		rec, found, err := p.get(ctx, exec, t.Address)
		if err != nil {
			return terminal.AgentRef{}, false, err
		}
		if found && p.launched(rec, agentPath) {
			return terminal.AgentRef{PaneID: rec.Address, Title: title, PID: rec.PID, Command: agentPath}, true, nil
		}
		return terminal.AgentRef{}, false, nil
	}
	return terminal.AgentRef{}, false, nil
}

// StopServer implements terminal.Provider. It ends every terminal's program
// with the core; sandbox stop goes through the supervisor, which runs the
// same command.
func (p *Provider) StopServer(ctx context.Context, exec backend.Executor, _ terminal.Ref) error {
	_, err := p.run(ctx, exec, "server", "stop", "--json")
	return err
}

func (p *Provider) now() time.Time {
	if p.Now != nil {
		return p.Now()
	}
	return time.Now()
}

func (p *Provider) sleep(d time.Duration) {
	if p.Sleep != nil {
		p.Sleep(d)
		return
	}
	time.Sleep(d)
}

func (p *Provider) timeout() time.Duration {
	if p.LaunchTimeout > 0 {
		return p.LaunchTimeout
	}
	return 20 * time.Second
}

func (p *Provider) serverTimeout() time.Duration {
	if p.ServerTimeout > 0 {
		return p.ServerTimeout
	}
	return 45 * time.Second
}

// validTitle is herdr-core's own rule for a terminal name: 1 to 32 of
// a-z, 0-9, "-" and "_".
func validTitle(s string) bool {
	if s == "" || len(s) > 32 {
		return false
	}
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '-', r == '_':
		default:
			return false
		}
	}
	return true
}

var _ terminal.Provider = (*Provider)(nil)
