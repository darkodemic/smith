// Package herdrtui integrates the pinned Herdr TUI terminal server that
// smith-session-init runs inside every interactive sandbox (handover 12).
// Smith owns the agent lifecycle: it finds or creates the managed workspace,
// gives the agent a pane of it, types the launch wrapper into that pane and
// observes the process afterwards. Everything goes through the documented
// CLI/JSON surface of Herdr 0.9.5 as the sandbox user; no screen scraping
// decides state, and the server is never started here because the
// supervisor already owns it.
package herdrtui

import (
	"context"
	"encoding/json"
	"fmt"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/darkodemic/smith/internal/backend"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/terminal"
)

// Image contract paths.
const (
	DefaultBinary      = "/usr/local/bin/herdr"
	DefaultUser        = "dev"
	DefaultHome        = "/home/dev"
	DefaultLabel       = "smith"
	DefaultSessionInit = "/usr/local/libexec/smith-session-init"
	// Name is the provider identifier in configuration and bindings.
	Name = "herdr-tui"
)

// Provider implements terminal.Provider for Herdr TUI.
type Provider struct {
	Binary string
	User   string
	Home   string
	// Label names the managed workspace.
	Label string
	// SessionInit is the in-image supervisor whose `agent launch` wrapper
	// the pane runs (ADR-0010). It is required: the pane never sees the
	// agent's argv or environment.
	SessionInit string
	// LaunchTimeout bounds how long Launch waits for the agent process to
	// appear in the pane.
	LaunchTimeout time.Duration
	// ServerTimeout bounds how long EnsureServer waits for the supervisor's
	// Herdr server to start listening after the runtime came up.
	ServerTimeout time.Duration
	// Now and Sleep are injectable for tests.
	Now   func() time.Time
	Sleep func(time.Duration)
}

// New returns a provider with the image defaults.
func New() *Provider {
	return &Provider{Binary: DefaultBinary, User: DefaultUser, Home: DefaultHome, Label: DefaultLabel, SessionInit: DefaultSessionInit, LaunchTimeout: 20 * time.Second, ServerTimeout: 45 * time.Second}
}

// Name implements terminal.Provider.
func (p *Provider) Name() string { return Name }

// ConfigPath is the managed Herdr configuration inside the sandbox home.
func (p *Provider) ConfigPath() string { return path.Join(p.Home, ".config", "herdr", "config.toml") }

func (p *Provider) env() []string {
	return []string{"HOME=" + p.Home, "TERM=xterm-256color", "PATH=/usr/local/bin:/usr/bin:/bin"}
}

// run executes a herdr subcommand as the sandbox user and returns stdout.
func (p *Provider) run(ctx context.Context, exec backend.Executor, args ...string) ([]byte, error) {
	argv := append([]string{p.Binary}, args...)
	res, err := exec.Exec(ctx, backend.Command{Argv: argv, Env: p.env(), User: p.User, Timeout: 30 * time.Second})
	if err != nil {
		return nil, ops.Wrap(execCategory(err), err, "herdr "+strings.Join(args, " ")+" could not run: "+ops.Coerce(err).Message)
	}
	if res.ExitCode != 0 {
		return nil, ops.Newf(ops.CategoryBackend, "herdr %s exited %d: %s", strings.Join(args, " "), res.ExitCode, strings.TrimSpace(string(res.Stderr)))
	}
	return res.Stdout, nil
}

// execCategory keeps the category the backend gave an exec failure, so a
// timeout stays a timeout, and calls anything unclassified a backend error.
func execCategory(err error) ops.Category {
	if e, ok := ops.As(err); ok {
		return e.Category
	}
	return ops.CategoryBackend
}

// serverStatus is the JSON of `herdr status server --json` (0.9.5).
type serverStatus struct {
	Status       string `json:"status"`
	Running      bool   `json:"running"`
	Version      string `json:"version"`
	Protocol     int    `json:"protocol"`
	Socket       string `json:"socket"`
	Capabilities struct {
		DetachedServerDaemon bool `json:"detached_server_daemon"`
		LiveHandoff          bool `json:"live_handoff"`
	} `json:"capabilities"`
}

func (p *Provider) status(ctx context.Context, exec backend.Executor) (serverStatus, error) {
	out, err := p.run(ctx, exec, "status", "server", "--json")
	if err != nil {
		return serverStatus{}, err
	}
	var st serverStatus
	if err := json.Unmarshal(out, &st); err != nil {
		return serverStatus{}, ops.Wrap(ops.CategoryBackend, err, "herdr status is not valid JSON")
	}
	return st, nil
}

// Probe implements terminal.Provider.
func (p *Provider) Probe(ctx context.Context, exec backend.Executor) (terminal.Capabilities, error) {
	out, err := p.run(ctx, exec, "--version")
	if err != nil {
		return terminal.Capabilities{}, ops.Coerce(err).WithRemediation("the runtime image must contain the pinned herdr binary at " + p.Binary)
	}
	fields := strings.Fields(string(out))
	if len(fields) < 2 {
		return terminal.Capabilities{}, ops.New(ops.CategoryPrecondition, "cannot parse herdr version from "+strings.TrimSpace(string(out)))
	}
	caps := terminal.Capabilities{Provider: Name, Version: fields[1]}
	if st, err := p.status(ctx, exec); err == nil && st.Running {
		caps.Protocol = st.Protocol
		caps.Headless = st.Capabilities.DetachedServerDaemon
	}
	return caps, nil
}

// EnsureServer implements terminal.Provider. The supervisor owns the server
// process, so this waits for it to listen (the runtime may have come up a
// moment ago) but never starts a second one; a server the supervisor reports
// as failed is an immediate error, and a managed config that would let Herdr
// resume agents on its own is a conflict (12.2).
func (p *Provider) EnsureServer(ctx context.Context, exec backend.Executor, ref terminal.Ref) (terminal.Ref, error) {
	deadline := p.now().Add(p.serverTimeout())
	var st serverStatus
	for {
		var err error
		st, err = p.status(ctx, exec)
		if err != nil {
			return ref, err
		}
		if st.Running {
			break
		}
		if state, detail, known := p.supervisorState(ctx, exec, "herdr"); known && state != "starting" && state != "ready" {
			return ref, ops.Newf(ops.CategoryPrecondition, "the herdr server %s inside the sandbox: %s", state, detail).
				WithRemediation("read the sandbox-init log (`smith logs`) and the herdr server log under ~/.config/herdr; the agent is not started without its terminal")
		}
		if p.now().After(deadline) || ctx.Err() != nil {
			return ref, ops.New(ops.CategoryPrecondition, "the herdr server is not listening in the sandbox").
				WithRemediation("smith-session-init starts it with the runtime; check `smith-session-init status` inside the sandbox and the HERDR_READY marker")
		}
		p.sleep(500 * time.Millisecond)
	}
	if err := p.checkManagedConfig(ctx, exec); err != nil {
		return ref, err
	}
	ref.ServerName = "default"
	ref.SocketPath = st.Socket
	return ref, nil
}

// supervisorState reads the sandbox-init readiness record of a service. The
// markers are world-readable, so the sandbox user can read them; known is
// false when the supervisor or its status output is unavailable.
func (p *Provider) supervisorState(ctx context.Context, exec backend.Executor, service string) (state, detail string, known bool) {
	if p.SessionInit == "" {
		return "", "", false
	}
	res, err := exec.Exec(ctx, backend.Command{Argv: []string{p.SessionInit, "status"}, User: p.User, Timeout: 10 * time.Second})
	if err != nil || res.ExitCode != 0 {
		return "", "", false
	}
	var out struct {
		Services []struct {
			Name     string `json:"name"`
			State    string `json:"state"`
			ExitCode int    `json:"exit_code"`
			Error    string `json:"error"`
		} `json:"services"`
	}
	if json.Unmarshal(res.Stdout, &out) != nil {
		return "", "", false
	}
	for _, s := range out.Services {
		if s.Name == service {
			detail = s.Error
			if detail == "" {
				detail = fmt.Sprintf("exit code %d", s.ExitCode)
			}
			return s.State, detail, true
		}
	}
	return "", "", false
}

func (p *Provider) serverTimeout() time.Duration {
	if p.ServerTimeout > 0 {
		return p.ServerTimeout
	}
	return 45 * time.Second
}

// checkManagedConfig verifies resume_agents_on_restore = false without
// rewriting the user's file.
func (p *Provider) checkManagedConfig(ctx context.Context, exec backend.Executor) error {
	res, err := exec.Exec(ctx, backend.Command{Argv: []string{"/bin/cat", p.ConfigPath()}, User: p.User, Timeout: 10 * time.Second})
	if err != nil {
		// A timeout says what blocked the read, a FIFO at the config path
		// for one; keep its category and message.
		return ops.Wrap(execCategory(err), err, "cannot read the herdr config "+p.ConfigPath()+": "+ops.Coerce(err).Message)
	}
	if res.ExitCode != 0 {
		return ops.New(ops.CategoryConflict, "the managed herdr config "+p.ConfigPath()+" is missing").
			WithRemediation("the home seed was removed; recreate the file with `[session]` and `resume_agents_on_restore = false` before starting the agent")
	}
	if !ResumeDisabled(string(res.Stdout)) {
		return ops.New(ops.CategoryConflict, "herdr config "+p.ConfigPath()+" does not set resume_agents_on_restore = false").
			WithRemediation("Smith owns cold resume of the primary agent; restore the setting or the same conversation could be started twice")
	}
	return nil
}

// ResumeDisabled reports whether the TOML text sets
// [session] resume_agents_on_restore = false. The parser is deliberately
// tiny: it only has to recognise the one key Smith seeded.
func ResumeDisabled(toml string) bool {
	section := ""
	for _, raw := range strings.Split(toml, "\n") {
		line := strings.TrimSpace(raw)
		if i := strings.IndexByte(line, '#'); i >= 0 {
			line = strings.TrimSpace(line[:i])
		}
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			section = strings.TrimSpace(line[1 : len(line)-1])
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok || strings.TrimSpace(k) != "resume_agents_on_restore" {
			continue
		}
		if section == "session" && strings.TrimSpace(v) == "false" {
			return true
		}
	}
	return false
}

type paneInfo struct {
	PaneID      string `json:"pane_id"`
	Label       string `json:"label"`
	WorkspaceID string `json:"workspace_id"`
	Cwd         string `json:"cwd"`
}

type workspaceInfo struct {
	WorkspaceID string `json:"workspace_id"`
	Label       string `json:"label"`
}

// managedWorkspace is the workspace labelled for Smith with the panes it
// holds. Created is true when the call that returned it had to create the
// workspace, so its only pane is a shell nothing has typed into yet.
type managedWorkspace struct {
	ID      string
	Panes   []paneInfo
	Created bool
}

// ensureWorkspace finds the managed workspace with its panes, or creates it
// with a root pane that is a plain shell.
func (p *Provider) ensureWorkspace(ctx context.Context, exec backend.Executor, cwd string) (managedWorkspace, error) {
	out, err := p.run(ctx, exec, "workspace", "list")
	if err != nil {
		return managedWorkspace{}, err
	}
	var list struct {
		Result struct {
			Workspaces []workspaceInfo `json:"workspaces"`
		} `json:"result"`
	}
	if err := json.Unmarshal(out, &list); err != nil {
		return managedWorkspace{}, ops.Wrap(ops.CategoryBackend, err, "herdr workspace list is not valid JSON")
	}
	for _, w := range list.Result.Workspaces {
		if w.Label != p.Label {
			continue
		}
		panes, err := p.panes(ctx, exec)
		if err != nil {
			return managedWorkspace{}, err
		}
		ws := managedWorkspace{ID: w.WorkspaceID}
		for _, pn := range panes {
			if pn.WorkspaceID == w.WorkspaceID {
				ws.Panes = append(ws.Panes, pn)
			}
		}
		if len(ws.Panes) == 0 {
			return managedWorkspace{}, ops.New(ops.CategoryBackend, "managed herdr workspace has no panes")
		}
		return ws, nil
	}
	out, err = p.run(ctx, exec, "workspace", "create", "--cwd", cwd, "--label", p.Label)
	if err != nil {
		return managedWorkspace{}, err
	}
	var created struct {
		Result struct {
			RootPane  paneInfo      `json:"root_pane"`
			Workspace workspaceInfo `json:"workspace"`
		} `json:"result"`
	}
	if err := json.Unmarshal(out, &created); err != nil || created.Result.RootPane.PaneID == "" {
		return managedWorkspace{}, ops.New(ops.CategoryBackend, "herdr workspace create returned no root pane")
	}
	return managedWorkspace{ID: created.Result.Workspace.WorkspaceID, Panes: []paneInfo{created.Result.RootPane}, Created: true}, nil
}

// agentPane picks the pane the agent runs in, so that the workspace holds
// the agent and no shell beside it: the pane of the agent's last run once
// that pane is back at its shell, the root pane of a workspace this launch
// created, or else a pane split from the workspace, the one case in which
// the call creates a pane (split is true). A pane that is not idle is never
// typed into: an operator may be using it.
func (p *Provider) agentPane(ctx context.Context, exec backend.Executor, ws managedWorkspace, title, cwd string) (pane string, split bool, err error) {
	for _, pn := range ws.Panes {
		if pn.Label != title {
			continue
		}
		// A pane that cannot be asked counts as busy; the launch then goes
		// on in a pane of its own, as it did before the pane was reused.
		if fg, err := p.foreground(ctx, exec, pn.PaneID); err == nil && paneIdle(fg) {
			return pn.PaneID, false, nil
		}
	}
	if ws.Created {
		return ws.Panes[0].PaneID, false, nil
	}
	out, err := p.run(ctx, exec, "pane", "split", ws.Panes[0].PaneID, "--direction", "right", "--cwd", cwd)
	if err != nil {
		return "", false, err
	}
	var res struct {
		Result struct {
			Pane paneInfo `json:"pane"`
		} `json:"result"`
	}
	if err := json.Unmarshal(out, &res); err != nil || res.Result.Pane.PaneID == "" {
		return "", false, ops.New(ops.CategoryBackend, "herdr pane split returned no pane")
	}
	return res.Result.Pane.PaneID, true, nil
}

// paneIdle reports whether nothing but the pane's own shell is in its
// foreground. A previous agent, a wrapper still reading its document, a
// subshell and a command the operator typed all count as busy.
func paneIdle(fg foregroundInfo) bool {
	for _, proc := range fg.Processes {
		if proc.PID != fg.ShellPID {
			return false
		}
	}
	return true
}

func (p *Provider) panes(ctx context.Context, exec backend.Executor) ([]paneInfo, error) {
	out, err := p.run(ctx, exec, "pane", "list")
	if err != nil {
		return nil, err
	}
	var list struct {
		Result struct {
			Panes []paneInfo `json:"panes"`
		} `json:"result"`
	}
	if err := json.Unmarshal(out, &list); err != nil {
		return nil, ops.Wrap(ops.CategoryBackend, err, "herdr pane list is not valid JSON")
	}
	return list.Result.Panes, nil
}

// ExitFile is where the pane records the agent's exit status.
func ExitFile(title string) string { return "/tmp/smith-agent-" + title + ".exit" }

// CommandLine renders the shell line typed into the pane: the supervisor's
// launch wrapper for the staged launch named by title, followed by an
// exit-status record so that the pane's shell survives the agent and the
// outcome stays observable. Argv and environment of the agent never appear
// here; they live in the root-staged launch document (ADR-0010).
func CommandLine(sandboxInit, title string) string {
	var b strings.Builder
	b.WriteString(shellQuote(sandboxInit))
	b.WriteString(" agent launch --id ")
	b.WriteString(shellQuote(title))
	b.WriteString("; echo $? > ")
	b.WriteString(shellQuote(ExitFile(title)))
	b.WriteString("; echo '[smith] agent ")
	b.WriteString(title)
	b.WriteString(" exited'")
	return b.String()
}

// shellQuote wraps s in single quotes for POSIX sh.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// Launch implements terminal.Provider: the agent's pane of the managed
// workspace (agentPane) runs the launch wrapper for the staged launch named
// by title; the call returns once the wrapper has become the agent process (exec
// keeps the PID) and that process is the pane's foreground process. The
// caller stages the launch document before and removes it after.
func (p *Provider) Launch(ctx context.Context, exec backend.Executor, ref terminal.Ref, cmd backend.Command, title string) (terminal.AgentRef, error) {
	if len(cmd.Argv) == 0 || !path.IsAbs(cmd.Argv[0]) {
		return terminal.AgentRef{}, ops.New(ops.CategoryInvalidInput, "agent command must start with an absolute executable path")
	}
	if p.SessionInit == "" {
		return terminal.AgentRef{}, ops.New(ops.CategoryPrecondition, "the herdr provider needs the sandbox supervisor for the launch wrapper")
	}
	if !validTitle(title) {
		return terminal.AgentRef{}, ops.New(ops.CategoryInvalidInput, "pane title must be a short identifier")
	}
	cwd := cmd.Cwd
	if cwd == "" {
		cwd = "/workspace"
	}
	ws, err := p.ensureWorkspace(ctx, exec, cwd)
	if err != nil {
		return terminal.AgentRef{}, err
	}
	pane, split, err := p.agentPane(ctx, exec, ws, title, cwd)
	if err != nil {
		return terminal.AgentRef{}, err
	}
	if _, err := p.run(ctx, exec, "pane", "rename", pane, title); err != nil {
		return terminal.AgentRef{}, err
	}
	// Remove a stale exit record so an old exit is never mistaken for this run.
	_, _ = exec.Exec(ctx, backend.Command{Argv: []string{"/bin/rm", "-f", ExitFile(title)}, User: p.User, Timeout: 10 * time.Second})
	if _, err := p.run(ctx, exec, "pane", "run", pane, CommandLine(p.SessionInit, title)); err != nil {
		return terminal.AgentRef{}, err
	}
	aref := terminal.AgentRef{PaneID: pane, Title: title, Command: cmd.Argv[0]}
	deadline := p.now().Add(p.timeout())
	for {
		fg, err := p.foreground(ctx, exec, pane)
		if err == nil {
			if pid, ok := agentProcess(fg, cmd.Argv[0], p.SessionInit); ok {
				aref.PID = pid
				return aref, nil
			}
			if exited, code := p.exitRecorded(ctx, exec, title); exited {
				// A pane split for this launch goes away with it; a pane
				// the agent already had stays, with the output on it.
				if split {
					_, _ = p.run(ctx, exec, "pane", "close", pane)
				}
				return terminal.AgentRef{}, ops.Newf(ops.CategoryBackend, "agent exited with status %d before it became ready; see the %s pane output", code, title).
					WithRemediation("attach to the sandbox and read the pane, or run the agent command by hand through `smith ssh`")
			}
		}
		if p.now().After(deadline) || ctx.Err() != nil {
			return terminal.AgentRef{}, ops.New(ops.CategoryTimeout, "agent process did not appear in the herdr pane").
				WithRemediation("attach to the sandbox and inspect the " + title + " pane")
		}
		p.sleep(250 * time.Millisecond)
	}
}

// agentProcess picks the agent out of the pane's foreground processes. The
// wrapper execs the agent in place, so the PID is stable; a process is the
// agent once its argv names the agent executable anywhere (interpreters and
// shebang launchers prepend themselves) or once it is neither the pane
// shell nor the wrapper still reading its launch document.
func agentProcess(fg foregroundInfo, agentPath, sandboxInit string) (int, bool) {
	for _, proc := range fg.Processes {
		if proc.PID == fg.ShellPID || len(proc.Argv) == 0 {
			continue
		}
		for _, a := range proc.Argv {
			if a == agentPath {
				return proc.PID, true
			}
		}
		if proc.Argv[0] != sandboxInit && !isShell(proc.Argv[0]) {
			return proc.PID, true
		}
	}
	return 0, false
}

// isShell reports whether argv[0] names a login or POSIX shell, so that a
// subshell of the pane is never mistaken for the agent.
func isShell(argv0 string) bool {
	switch path.Base(strings.TrimPrefix(argv0, "-")) {
	case "sh", "bash", "zsh", "dash", "fish", "ksh":
		return true
	}
	return false
}

type foregroundInfo struct {
	ShellPID  int `json:"shell_pid"`
	Processes []struct {
		PID  int      `json:"pid"`
		Argv []string `json:"argv"`
	} `json:"foreground_processes"`
}

func (p *Provider) foreground(ctx context.Context, exec backend.Executor, pane string) (foregroundInfo, error) {
	out, err := p.run(ctx, exec, "pane", "process-info", "--pane", pane)
	if err != nil {
		return foregroundInfo{}, err
	}
	var info struct {
		Result struct {
			ProcessInfo foregroundInfo `json:"process_info"`
		} `json:"result"`
	}
	if err := json.Unmarshal(out, &info); err != nil {
		return foregroundInfo{}, ops.Wrap(ops.CategoryBackend, err, "herdr process-info is not valid JSON")
	}
	return info.Result.ProcessInfo, nil
}

// exitRecorded reads the pane's exit record when the agent has finished.
func (p *Provider) exitRecorded(ctx context.Context, exec backend.Executor, title string) (bool, int) {
	res, err := exec.Exec(ctx, backend.Command{Argv: []string{"/bin/cat", ExitFile(title)}, User: p.User, Timeout: 10 * time.Second})
	if err != nil || res.ExitCode != 0 {
		return false, -1
	}
	code, err := strconv.Atoi(strings.TrimSpace(string(res.Stdout)))
	if err != nil {
		return true, -1
	}
	return true, code
}

// InspectAgent implements terminal.Provider. A live PID (kill -0 as the
// sandbox user) is the agent only while it is among the pane's own
// foreground processes: the kernel may have handed the number to another
// process after the agent exited, and a stop must never signal a stranger.
// A recycled PID elsewhere in the sandbox therefore reads as exited, and
// the pane's exit record then supplies the code. When the pane cannot be
// asked, the exit record alone decides between exited and working.
func (p *Provider) InspectAgent(ctx context.Context, exec backend.Executor, _ terminal.Ref, pane terminal.AgentRef) (terminal.AgentStatus, error) {
	st := terminal.AgentStatus{State: terminal.AgentUnknown, PID: pane.PID, ExitCode: -1}
	if pane.PID <= 0 {
		return st, ops.New(ops.CategoryInvalidInput, "agent pane reference has no pid")
	}
	res, err := exec.Exec(ctx, backend.Command{Argv: []string{"/bin/kill", "-0", strconv.Itoa(pane.PID)}, User: p.User, Timeout: 10 * time.Second})
	if err != nil {
		return st, ops.Wrap(ops.CategoryBackend, err, "cannot probe the agent process")
	}
	exited := func() (terminal.AgentStatus, error) {
		st.State = terminal.AgentExited
		if ok, code := p.exitRecorded(ctx, exec, pane.Title); ok {
			st.ExitCode = code
		}
		return st, nil
	}
	if res.ExitCode != 0 {
		return exited()
	}
	if pane.PaneID != "" {
		if fg, err := p.foreground(ctx, exec, pane.PaneID); err == nil {
			for _, proc := range fg.Processes {
				if proc.PID == pane.PID {
					st.State = terminal.AgentWorking
					return st, nil
				}
			}
			// The number is alive but not in the agent's pane: the agent
			// is gone and something else wears its PID.
			return exited()
		}
	}
	if ok, code := p.exitRecorded(ctx, exec, pane.Title); ok {
		st.State, st.ExitCode = terminal.AgentExited, code
		return st, nil
	}
	st.State = terminal.AgentWorking
	return st, nil
}

// FindAgent implements terminal.Provider: it looks for a running agent in
// the pane with the given title, for a daemon that lost the handle between
// the launch and its record (a restart in that window). The pane and its
// foreground processes are the evidence, the same the launch itself waits
// for.
func (p *Provider) FindAgent(ctx context.Context, exec backend.Executor, _ terminal.Ref, title, agentPath string) (terminal.AgentRef, bool, error) {
	panes, err := p.panes(ctx, exec)
	if err != nil {
		return terminal.AgentRef{}, false, err
	}
	for _, pane := range panes {
		if pane.Label != title {
			continue
		}
		fg, err := p.foreground(ctx, exec, pane.PaneID)
		if err != nil {
			return terminal.AgentRef{}, false, err
		}
		if pid, ok := agentProcess(fg, agentPath, p.SessionInit); ok {
			return terminal.AgentRef{PaneID: pane.PaneID, Title: title, PID: pid, Command: agentPath}, true, nil
		}
		return terminal.AgentRef{}, false, nil
	}
	return terminal.AgentRef{}, false, nil
}

// StopServer implements terminal.Provider. It is only used by explicit
// operator actions; sandbox stop goes through the supervisor.
func (p *Provider) StopServer(ctx context.Context, exec backend.Executor, _ terminal.Ref) error {
	_, err := p.run(ctx, exec, "server", "stop")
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

// String renders a status line for logs.
func (s serverStatus) String() string {
	return fmt.Sprintf("herdr %s protocol %d running=%v", s.Version, s.Protocol, s.Running)
}

var _ terminal.Provider = (*Provider)(nil)
