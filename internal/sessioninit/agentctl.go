package sessioninit

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// AgentStateDir holds per-agent pid, exit and log files. It lives on the
// bounded /tmp tmpfs so the unprivileged sandbox user can write it and it
// disappears with the runtime. SMITH_AGENT_STATE_DIR overrides it so that the
// detached monitor and tests share one directory.
var AgentStateDir = agentStateDirDefault()

func agentStateDirDefault() string {
	if v := os.Getenv("SMITH_AGENT_STATE_DIR"); v != "" && filepath.IsAbs(v) {
		return v
	}
	return "/tmp/smith-agents"
}

// SelfCommand returns the argv prefix that re-executes this binary; tests
// override it to route through the test binary.
var SelfCommand = func() []string { return []string{SelfPath} }

var agentNameRE = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)

// Observation is what "agent status" prints; it matches the sandbox
// service's launcher protocol.
type Observation struct {
	State    string `json:"state"`
	PID      int    `json:"pid"`
	ExitCode int    `json:"exit_code"`
}

type exitRecord struct {
	ExitCode int       `json:"exit_code"`
	Signal   string    `json:"signal,omitempty"`
	At       time.Time `json:"at"`
}

// RunAgentCommand implements "agent start|status|kill|monitor".
func RunAgentCommand(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, "usage: smith-session-init agent start|status|kill|stage|launch|unstage ...")
		return 2
	}
	var err error
	switch args[0] {
	case "start":
		err = agentStart(args[1:], stdout)
	case "status":
		err = agentStatus(args[1:], stdout)
	case "kill":
		err = agentKill(args[1:])
	case "monitor":
		err = agentMonitor(args[1:])
	case "stage":
		err = agentStage(args[1:], os.Stdin)
	case "unstage":
		err = agentUnstage(args[1:])
	case "launch":
		err = agentLaunch(args[1:], stdout)
	default:
		err = fmt.Errorf("unknown agent subcommand %q", args[0])
	}
	if err != nil {
		fmt.Fprintf(stderr, "smith-session-init agent: %v\n", err)
		return 1
	}
	return 0
}

type agentArgs struct {
	name   string
	cwd    string
	signal string
	pid    int
	argv   []string
}

func parseAgentArgs(args []string) (agentArgs, error) {
	var a agentArgs
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--name", "--cwd", "--signal", "--pid":
			if i+1 >= len(args) {
				return a, fmt.Errorf("%s needs a value", args[i])
			}
			v := args[i+1]
			i++
			switch args[i-1] {
			case "--name":
				a.name = v
			case "--cwd":
				a.cwd = v
			case "--signal":
				a.signal = v
			case "--pid":
				n, err := strconv.Atoi(v)
				if err != nil || n <= 0 {
					return a, fmt.Errorf("--pid must be a positive integer")
				}
				a.pid = n
			}
		case "--":
			a.argv = args[i+1:]
			i = len(args)
		default:
			return a, fmt.Errorf("unknown argument %q", args[i])
		}
	}
	if !agentNameRE.MatchString(a.name) {
		return a, fmt.Errorf("--name must match %s", agentNameRE.String())
	}
	if a.cwd != "" && !filepath.IsAbs(a.cwd) {
		return a, fmt.Errorf("--cwd must be absolute")
	}
	return a, nil
}

func agentDir(name string) string { return filepath.Join(AgentStateDir, name) }

// stageArgs parses --id and the optional --gid / --dry-run flags shared by
// the staging subcommands.
type stageArgs struct {
	id     string
	gid    int
	dryRun bool
}

func parseStageArgs(args []string) (stageArgs, error) {
	a := stageArgs{gid: DefaultGID}
	for len(args) > 0 {
		flag := args[0]
		args = args[1:]
		switch flag {
		case "--id", "--gid":
			if len(args) == 0 {
				return a, fmt.Errorf("%s needs a value", flag)
			}
			v := args[0]
			args = args[1:]
			if flag == "--id" {
				a.id = v
				continue
			}
			n, err := strconv.Atoi(v)
			if err != nil || n < 0 {
				return a, fmt.Errorf("--gid must be a non-negative integer")
			}
			a.gid = n
		case "--dry-run":
			a.dryRun = true
		default:
			return a, fmt.Errorf("unknown argument %q", flag)
		}
	}
	if !ValidLaunchID(a.id) {
		return a, fmt.Errorf("--id must match %s", launchIDRE.String())
	}
	return a, nil
}

func agentStage(args []string, stdin io.Reader) error {
	a, err := parseStageArgs(args)
	if err != nil {
		return err
	}
	return Stage(a.id, a.gid, stdin)
}

func agentUnstage(args []string) error {
	a, err := parseStageArgs(args)
	if err != nil {
		return err
	}
	return Unstage(a.id)
}

func agentLaunch(args []string, stdout io.Writer) error {
	a, err := parseStageArgs(args)
	if err != nil {
		return err
	}
	return Launch(a.id, a.dryRun, stdout)
}

// agentStart spawns the detached monitor and waits for it to report the
// agent PID.
func agentStart(args []string, stdout io.Writer) error {
	a, err := parseAgentArgs(args)
	if err != nil {
		return err
	}
	if len(a.argv) == 0 || !filepath.IsAbs(a.argv[0]) {
		return errors.New("agent command must start with an absolute executable path after --")
	}
	dir := agentDir(a.name)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create agent dir: %w", err)
	}
	if pid, ok := readPID(dir); ok && processAlive(pid) {
		return fmt.Errorf("agent %q is already running with pid %d", a.name, pid)
	}
	for _, f := range []string{"pid", "exit"} {
		_ = os.Remove(filepath.Join(dir, f))
	}
	logFile, err := os.OpenFile(filepath.Clean(filepath.Join(dir, "log")), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return fmt.Errorf("open agent log: %w", err)
	}
	defer func() { _ = logFile.Close() }()
	monArgv := append(SelfCommand(), "agent", "monitor", "--name", a.name)
	if a.cwd != "" {
		monArgv = append(monArgv, "--cwd", a.cwd)
	}
	monArgv = append(monArgv, "--")
	monArgv = append(monArgv, a.argv...)
	cmd := exec.Command(monArgv[0], monArgv[1:]...)
	cmd.Env = os.Environ()
	cmd.Stdin = nil
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start monitor: %w", err)
	}
	// The monitor is detached: release it so tini reaps it later.
	_ = cmd.Process.Release()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if pid, ok := readPID(dir); ok {
			return json.NewEncoder(stdout).Encode(map[string]int{"pid": pid})
		}
		if _, err := os.Stat(filepath.Join(dir, "exit")); err == nil {
			rec, _ := readExit(dir)
			return fmt.Errorf("agent exited immediately with code %d; see %s", rec.ExitCode, filepath.Join(dir, "log"))
		}
		time.Sleep(50 * time.Millisecond)
	}
	return errors.New("agent did not report a pid within 10s")
}

// agentMonitor runs in the background: it starts the agent through the OOM
// wrapper, records its PID, waits for it and records the exit.
func agentMonitor(args []string) error {
	a, err := parseAgentArgs(args)
	if err != nil {
		return err
	}
	dir := agentDir(a.name)
	argv := append(SelfCommand(), "child", "--oom-score-adj", strconv.Itoa(WorkloadOOMScoreAdj), "--")
	argv = append(argv, a.argv...)
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Env = os.Environ()
	cmd.Dir = a.cwd
	cmd.Stdin = nil
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		_ = writeExit(dir, exitRecord{ExitCode: 127, At: time.Now().UTC()})
		return fmt.Errorf("start agent: %w", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "pid"), []byte(strconv.Itoa(cmd.Process.Pid)), 0o600); err != nil {
		return fmt.Errorf("record pid: %w", err)
	}
	waitErr := cmd.Wait()
	rec := exitRecord{ExitCode: exitCode(waitErr), At: time.Now().UTC()}
	var ee *exec.ExitError
	if errors.As(waitErr, &ee) {
		if st, ok := ee.Sys().(syscall.WaitStatus); ok && st.Signaled() {
			rec.Signal = st.Signal().String()
		}
	}
	return writeExit(dir, rec)
}

func agentStatus(args []string, stdout io.Writer) error {
	a, err := parseAgentArgs(args)
	if err != nil {
		return err
	}
	dir := agentDir(a.name)
	obs := Observation{State: "unknown"}
	if rec, ok := readExit(dir); ok {
		obs.State = "exited"
		obs.ExitCode = rec.ExitCode
		if pid, ok := readPID(dir); ok {
			obs.PID = pid
		}
		return json.NewEncoder(stdout).Encode(obs)
	}
	if pid, ok := readPID(dir); ok {
		obs.PID = pid
		if processAlive(pid) {
			obs.State = "running"
		} else {
			// The monitor has not written the exit record yet.
			obs.State = "unknown"
		}
	}
	return json.NewEncoder(stdout).Encode(obs)
}

func agentKill(args []string) error {
	a, err := parseAgentArgs(args)
	if err != nil {
		return err
	}
	var sig syscall.Signal
	switch a.signal {
	case "", "TERM":
		sig = syscall.SIGTERM
	case "KILL":
		sig = syscall.SIGKILL
	default:
		return fmt.Errorf("--signal must be TERM or KILL")
	}
	dir := agentDir(a.name)
	pid, ok := readPID(dir)
	if !ok {
		return fmt.Errorf("agent %q has no recorded pid", a.name)
	}
	if a.pid != 0 && a.pid != pid {
		return fmt.Errorf("pid %d does not match the recorded pid %d for agent %q", a.pid, pid, a.name)
	}
	if !processAlive(pid) {
		return nil
	}
	if err := syscall.Kill(pid, sig); err != nil && !errors.Is(err, syscall.ESRCH) {
		return fmt.Errorf("signal %s to %d: %w", sig, pid, err)
	}
	return nil
}

func readPID(dir string) (int, bool) {
	data, err := os.ReadFile(filepath.Clean(filepath.Join(dir, "pid")))
	if err != nil {
		return 0, false
	}
	n, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil || n <= 0 {
		return 0, false
	}
	return n, true
}

func readExit(dir string) (exitRecord, bool) {
	data, err := os.ReadFile(filepath.Clean(filepath.Join(dir, "exit")))
	if err != nil {
		return exitRecord{}, false
	}
	var rec exitRecord
	if json.Unmarshal(data, &rec) != nil {
		return exitRecord{}, false
	}
	return rec, true
}

func writeExit(dir string, rec exitRecord) error {
	data, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	tmp := filepath.Join(dir, "exit.tmp")
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(dir, "exit"))
}

func processAlive(pid int) bool {
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

// WaitForExit polls the exit record; used by tests and by the status probe.
func WaitForExit(ctx context.Context, name string) (int, error) {
	dir := agentDir(name)
	for {
		if rec, ok := readExit(dir); ok {
			return rec.ExitCode, nil
		}
		select {
		case <-ctx.Done():
			return -1, ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
}
