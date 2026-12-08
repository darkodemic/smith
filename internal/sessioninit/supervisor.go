package sessioninit

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// ExitServiceKilled is the exit code of `smith-session-init run` after a
// shutdown that was not clean: a service ignored its stop signal and had to
// be killed, did not exit after SIGKILL, or could not be signalled and was
// left to the runtime's teardown. smithd records such a run as an unclean
// stop (T-0029). The codes 1 (preparation failed) and 2 (usage) are start
// failures a stop never sees.
const ExitServiceKilled = 3

// ErrUncleanShutdown is what Run returns after a shutdown in which at least
// one service did not stop by its signal.
var ErrUncleanShutdown = errors.New("a service did not stop by its signal: killed, or left to the runtime teardown")

// State is the readiness state of one supervised service.
type State string

// Service states. Failed means the service never became ready; Exited means
// it was ready once and then terminated. Neither triggers a restart.
const (
	StateStarting State = "starting"
	StateReady    State = "ready"
	StateFailed   State = "failed"
	StateExited   State = "exited"
	StateStopped  State = "stopped"
	StateDisabled State = "disabled"
)

// Status is the persisted view of one service.
type Status struct {
	Name     string    `json:"name"`
	State    State     `json:"state"`
	PID      int       `json:"pid,omitempty"`
	ExitCode int       `json:"exit_code,omitempty"`
	Error    string    `json:"error,omitempty"`
	At       time.Time `json:"at"`
}

// Service is one supervised process.
type Service struct {
	Name string
	// Argv is executed directly; there is no shell.
	Argv []string
	Env  []string
	Dir  string
	// Credential, when set, runs the process as that uid/gid with an empty
	// supplementary group list. Nil keeps the supervisor's identity, which
	// is only acceptable for sshd in the interactive profile.
	Credential *syscall.Credential
	// Ready reports when the service is usable. It is polled until it
	// returns nil or ReadyTimeout elapses.
	Ready        func(ctx context.Context) error
	ReadyTimeout time.Duration
	// Marker is the readiness marker file name (for example SSH_READY).
	Marker string
	// StopSignal defaults to SIGTERM.
	StopSignal syscall.Signal
	// StopArgv, when set, is a command run before the stop signal, with the
	// service's environment, directory and identity. It is for a service
	// whose workloads live in processes a signal to the service does not
	// reach: herdr-core's terminals belong to holder processes that survive
	// the core, and only `server stop` ends them. The command also runs
	// when the supervised process is already gone, because another process
	// may have taken the service's place (any hc call starts a core).
	StopArgv []string
	// OOMScoreAdj, when non-zero, is applied by the child wrapper before
	// exec so that workloads are preferred OOM victims over sshd and the
	// supervisor (an unprivileged process may only raise its own value).
	OOMScoreAdj int
}

// SelfPath is the supervisor binary used for the child wrapper; tests may
// override it.
var SelfPath = "/proc/self/exe"

// WorkloadOOMScoreAdj is applied to the agent and the terminal server.
const WorkloadOOMScoreAdj = 500

// Supervisor runs services and records their status.
type Supervisor struct {
	cfg    *Config
	logger *slog.Logger

	mu       sync.Mutex
	statuses map[string]*Status
	procs    map[string]*exec.Cmd
	order    []string
	done     chan struct{}
	exited   map[string]chan struct{}

	// signal delivers a signal to a process group; tests replace it.
	signal func(pid int, sig syscall.Signal) error
	// killWait bounds the wait for a service after SIGKILL.
	killWait time.Duration
	// stopSettle bounds the wait for a service to exit by itself after its
	// stop command succeeded, before the stop signal is sent.
	stopSettle time.Duration
}

// New creates a supervisor for the configuration.
func New(cfg *Config, logger *slog.Logger) *Supervisor {
	if logger == nil {
		logger = slog.Default()
	}
	return &Supervisor{
		cfg:        cfg,
		logger:     logger,
		statuses:   map[string]*Status{},
		procs:      map[string]*exec.Cmd{},
		exited:     map[string]chan struct{}{},
		done:       make(chan struct{}),
		signal:     syscall.Kill,
		killWait:   5 * time.Second,
		stopSettle: 5 * time.Second,
	}
}

// Prepare creates the readiness directory and runtime directories that the
// services need. It runs before privileges matter.
func (s *Supervisor) Prepare() error {
	// Readiness markers are read by the sandbox user through the status
	// subcommand, so the directory must be world-readable.
	if err := os.MkdirAll(s.cfg.ReadyDir, 0o755); err != nil {
		return fmt.Errorf("create ready dir: %w", err)
	}
	if s.cfg.SSHD != nil && s.cfg.SSHD.Enabled {
		// OpenSSH privilege separation requires /run/sshd owned by root.
		if err := os.MkdirAll("/run/sshd", 0o755); err != nil {
			return fmt.Errorf("create /run/sshd: %w", err)
		}
		if err := s.writeSSHDEnv(); err != nil {
			return err
		}
	}
	if s.cfg.Herdr != nil && s.cfg.Herdr.Enabled {
		// Herdr is a workload, not a service the runtime depends on: if its
		// socket directory cannot be created, Herdr fails to start and is
		// reported as such while sshd still comes up.
		if err := s.mkdirAsUser(filepath.Dir(s.cfg.Herdr.SocketPath)); err != nil {
			s.logger.Error("herdr socket directory could not be created; herdr will not start", "error", err.Error())
		}
	}
	return nil
}

// mkdirAsUser creates a directory inside the sandbox user's home as that
// user. Container root keeps no CAP_DAC_OVERRIDE in the interactive profile,
// so it cannot write into the dev-owned home itself; the user can, and the
// result is owned correctly without a chown.
func (s *Supervisor) mkdirAsUser(dir string) error {
	if !s.switchesUser() {
		return os.MkdirAll(dir, 0o700)
	}
	mkdir := "/usr/bin/mkdir"
	if _, err := os.Stat(mkdir); err != nil {
		mkdir = "/bin/mkdir"
	}
	cmd := exec.Command(mkdir, "-p", "-m", "0700", "--", dir)
	cmd.Env = []string{"PATH=/usr/bin:/bin"}
	cmd.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: s.cfg.UID, Gid: s.cfg.GID, Groups: []uint32{}}}
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("mkdir as uid %d: %w: %s", s.cfg.UID, err, strings.TrimSpace(string(out)))
	}
	return nil
}

// switchesUser reports whether the supervisor has to change identity to act
// as the sandbox user: it runs as root and the sandbox user is not root.
func (s *Supervisor) switchesUser() bool {
	return os.Geteuid() == 0 && s.cfg.UID != 0
}

// userSocketReady is socketReady for a socket inside a directory only the
// sandbox user may enter. herdr-core keeps its state directory at mode 0700,
// which is what protects its socket, and container root has no
// CAP_DAC_READ_SEARCH in the interactive profile, so the supervisor cannot
// stat the socket itself; the sandbox user can.
func (s *Supervisor) userSocketReady(path string) func(ctx context.Context) error {
	if !s.switchesUser() {
		return socketReady(path)
	}
	test := "/usr/bin/test"
	if _, err := os.Stat(test); err != nil {
		test = "/bin/test"
	}
	return func(ctx context.Context) error {
		cmd := exec.CommandContext(ctx, test, "-S", path)
		cmd.Env = []string{"PATH=/usr/bin:/bin"}
		cmd.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: s.cfg.UID, Gid: s.cfg.GID, Groups: []uint32{}}}
		if err := cmd.Run(); err != nil {
			return errors.New("not a socket yet: " + path)
		}
		return nil
	}
}

// Services derives the service list from the configuration.
func (s *Supervisor) Services() ([]Service, error) {
	var out []Service
	cred := &syscall.Credential{Uid: s.cfg.UID, Gid: s.cfg.GID, Groups: append([]uint32{}, s.cfg.Groups...)}
	if s.cfg.SSHD != nil && s.cfg.SSHD.Enabled {
		if os.Geteuid() != 0 {
			return nil, errors.New("sshd requires the supervisor to start as container root")
		}
		port := strconv.Itoa(s.cfg.SSHD.Port)
		out = append(out, Service{
			Name:         "sshd",
			Argv:         []string{s.cfg.SSHD.Binary, "-D", "-e", "-f", s.cfg.SSHD.Config, "-p", port},
			Env:          []string{"PATH=/usr/sbin:/usr/bin:/bin"},
			Ready:        tcpReady("127.0.0.1:" + port),
			ReadyTimeout: 30 * time.Second,
			Marker:       "SSH_READY",
		})
	}
	if s.cfg.Herdr != nil && s.cfg.Herdr.Enabled {
		argv := append([]string{s.cfg.Herdr.Binary, "server"}, s.cfg.Herdr.Args...)
		out = append(out, Service{
			Name:         "herdr",
			Argv:         argv,
			Env:          s.cfg.WorkloadEnv(map[string]string{"HERDR_SOCKET_PATH": s.cfg.Herdr.SocketPath}),
			Dir:          s.cfg.Workspace,
			Credential:   cred,
			Ready:        socketReady(s.cfg.Herdr.SocketPath),
			ReadyTimeout: 60 * time.Second,
			Marker:       "HERDR_READY",
			OOMScoreAdj:  WorkloadOOMScoreAdj,
		})
	}
	if s.cfg.HerdrCore != nil && s.cfg.HerdrCore.Enabled {
		// `serve` keeps the core in the foreground under the supervisor. The
		// core gets no socket or session variable: it listens where its own
		// defaults put the socket, which is where an SSH client's
		// `herdr-core connect` looks for it.
		out = append(out, Service{
			Name:         TerminalHerdrCore,
			Argv:         []string{s.cfg.HerdrCore.Binary, "serve"},
			Env:          s.cfg.WorkloadEnv(nil),
			Dir:          s.cfg.Workspace,
			Credential:   cred,
			Ready:        s.userSocketReady(s.cfg.HerdrCore.SocketPath),
			ReadyTimeout: 60 * time.Second,
			Marker:       "HERDR_CORE_READY",
			OOMScoreAdj:  WorkloadOOMScoreAdj,
			StopArgv:     []string{s.cfg.HerdrCore.Binary, "server", "stop", "--json"},
		})
	}
	if s.cfg.Agent != nil && s.cfg.Agent.Enabled {
		dir := s.cfg.Agent.Cwd
		if dir == "" {
			dir = s.cfg.Workspace
		}
		out = append(out, Service{
			Name:         "agent",
			Argv:         s.cfg.Agent.Argv,
			Env:          s.cfg.WorkloadEnv(s.cfg.Agent.Env),
			Dir:          dir,
			Credential:   cred,
			Ready:        aliveFor(time.Second),
			ReadyTimeout: 10 * time.Second,
			Marker:       "AGENT_READY",
			OOMScoreAdj:  WorkloadOOMScoreAdj,
		})
	}
	return out, nil
}

// Run starts every service in order, waits for readiness, then blocks until
// ctx is cancelled or all services have exited. It returns nil on a clean
// shutdown and ErrUncleanShutdown when a service had to be killed or was
// left behind.
func (s *Supervisor) Run(ctx context.Context, services []Service) error {
	for _, svc := range services {
		s.start(ctx, svc)
	}
	if len(services) == 0 {
		// Nothing to supervise: keep the runtime alive until told to stop so
		// that the sandbox service can exec the agent into it.
		<-ctx.Done()
		return nil
	}
	select {
	case <-ctx.Done():
	case <-s.allExited(services):
	}
	if !s.Shutdown(services) {
		return ErrUncleanShutdown
	}
	return nil
}

func (s *Supervisor) allExited(services []Service) <-chan struct{} {
	ch := make(chan struct{})
	if len(services) == 0 {
		close(ch)
		return ch
	}
	go func() {
		for _, svc := range services {
			s.mu.Lock()
			ex := s.exited[svc.Name]
			s.mu.Unlock()
			if ex != nil {
				<-ex
			}
		}
		close(ch)
	}()
	return ch
}

func (s *Supervisor) start(ctx context.Context, svc Service) {
	s.setStatus(Status{Name: svc.Name, State: StateStarting})
	// Detach from the supervisor's context: a service must not die because
	// the readiness polling context is cancelled; shutdown is explicit.
	argv := svc.Argv
	if svc.OOMScoreAdj != 0 {
		argv = append([]string{SelfPath, "child", "--oom-score-adj", strconv.Itoa(svc.OOMScoreAdj), "--"}, svc.Argv...)
	}
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Env = svc.Env
	cmd.Dir = svc.Dir
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if svc.Credential != nil {
		cmd.SysProcAttr.Credential = svc.Credential
	}
	exitedCh := make(chan struct{})
	s.mu.Lock()
	s.exited[svc.Name] = exitedCh
	s.order = append(s.order, svc.Name)
	s.mu.Unlock()
	if err := cmd.Start(); err != nil {
		s.logger.Error("service failed to start", "service", svc.Name, "error", err.Error())
		s.setStatus(Status{Name: svc.Name, State: StateFailed, Error: err.Error()})
		close(exitedCh)
		return
	}
	s.mu.Lock()
	s.procs[svc.Name] = cmd
	s.mu.Unlock()
	waitErr := make(chan error, 1)
	go func() { waitErr <- cmd.Wait() }()

	readyCtx, cancel := context.WithTimeout(ctx, svc.ReadyTimeout)
	defer cancel()
	ready := false
	var readyErr error
	for !ready {
		select {
		case err := <-waitErr:
			// Exited before becoming ready.
			code := exitCode(err)
			s.logger.Error("service exited before ready", "service", svc.Name, "exit_code", code)
			s.setStatus(Status{Name: svc.Name, State: StateFailed, PID: cmd.Process.Pid, ExitCode: code, Error: "exited before ready"})
			close(exitedCh)
			return
		default:
		}
		if svc.Ready == nil {
			ready = true
			break
		}
		if err := svc.Ready(readyCtx); err == nil {
			ready = true
			break
		} else {
			readyErr = err
		}
		if readyCtx.Err() != nil {
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	if !ready {
		msg := "readiness timeout"
		if readyErr != nil {
			msg += ": " + readyErr.Error()
		}
		s.logger.Error("service did not become ready", "service", svc.Name, "error", msg)
		s.setStatus(Status{Name: svc.Name, State: StateFailed, PID: cmd.Process.Pid, Error: msg})
	} else {
		s.logger.Info("service ready", "service", svc.Name, "pid", cmd.Process.Pid)
		s.setStatus(Status{Name: svc.Name, State: StateReady, PID: cmd.Process.Pid})
		if svc.Marker != "" {
			s.writeMarker(svc.Marker)
		}
	}
	go func() {
		err := <-waitErr
		code := exitCode(err)
		s.mu.Lock()
		cur := s.statuses[svc.Name]
		stopping := cur != nil && cur.State == StateStopped
		s.mu.Unlock()
		if stopping {
			s.setStatus(Status{Name: svc.Name, State: StateStopped, PID: cmd.Process.Pid, ExitCode: code})
		} else {
			s.logger.Warn("service exited; no automatic restart", "service", svc.Name, "exit_code", code)
			s.setStatus(Status{Name: svc.Name, State: StateExited, PID: cmd.Process.Pid, ExitCode: code})
			if svc.Marker != "" {
				s.removeMarker(svc.Marker)
			}
		}
		close(exitedCh)
	}()
}

// Shutdown stops services in reverse start order: agent first, then the
// terminal server, then sshd, each with the grace period before SIGKILL. A
// service with a stop command gets that first. It reports whether every
// service stopped by its stop command or its signal.
func (s *Supervisor) Shutdown(services []Service) bool {
	grace := s.cfg.StopGrace()
	clean := true
	for i := len(services) - 1; i >= 0; i-- {
		svc := services[i]
		s.mu.Lock()
		cmd := s.procs[svc.Name]
		ex := s.exited[svc.Name]
		cur := s.statuses[svc.Name]
		s.mu.Unlock()
		if cmd == nil || cmd.Process == nil || ex == nil {
			continue
		}
		gone := false
		select {
		case <-ex:
			gone = true
		default:
		}
		if !gone && cur != nil {
			s.setStatus(Status{Name: svc.Name, State: StateStopped, PID: cmd.Process.Pid})
		}
		if len(svc.StopArgv) > 0 && s.runStop(svc, grace) && !gone {
			// The command ended the service; give the process a moment to
			// exit by itself before a signal is sent after it.
			select {
			case <-ex:
				gone = true
			case <-time.After(s.stopSettle):
			}
			if gone && svc.Marker != "" {
				s.removeMarker(svc.Marker)
			}
		}
		if gone {
			continue
		}
		if !s.stopService(svc, cmd.Process.Pid, ex, grace) {
			clean = false
		}
		if svc.Marker != "" {
			s.removeMarker(svc.Marker)
		}
	}
	return clean
}

// runStop runs a service's stop command as the service ran, bounded by the
// grace period, and reports whether it succeeded. A failure is logged and
// the shutdown goes on with the stop signal.
func (s *Supervisor) runStop(svc Service, grace time.Duration) bool {
	ctx, cancel := context.WithTimeout(context.Background(), grace)
	defer cancel()
	cmd := exec.CommandContext(ctx, svc.StopArgv[0], svc.StopArgv[1:]...)
	cmd.Env = svc.Env
	cmd.Dir = svc.Dir
	if svc.Credential != nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{Credential: svc.Credential}
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		s.logger.Warn("service stop command failed; falling back to the stop signal", "service", svc.Name, "error", err.Error(), "output", strings.TrimSpace(string(out)))
		return false
	}
	s.logger.Info("service stop command ran", "service", svc.Name, "output", strings.TrimSpace(string(out)))
	return true
}

// stopService signals one service's process group and waits for it to exit.
// A signal the kernel refuses is logged and the service is left to the
// runtime's teardown: waiting out the grace period cannot help when the
// supervisor may not signal it, and every later service, sshd included,
// would otherwise wait until the backend kills the whole runtime (T-0002).
// It reports whether the service stopped by its stop signal; a kill, a
// service that survived the kill and one left to the teardown are not a
// clean stop (T-0029).
func (s *Supervisor) stopService(svc Service, pid int, ex <-chan struct{}, grace time.Duration) bool {
	sig := svc.StopSignal
	if sig == 0 {
		sig = syscall.SIGTERM
	}
	// Signal the whole sandbox group so helper children stop too.
	if !s.signalGroup(svc.Name, pid, sig) {
		return false
	}
	select {
	case <-ex:
		return true
	case <-time.After(grace):
	}
	s.logger.Warn("service ignored stop signal; killing", "service", svc.Name)
	if !s.signalGroup(svc.Name, pid, syscall.SIGKILL) {
		return false
	}
	select {
	case <-ex:
	case <-time.After(s.killWait):
		s.logger.Error("service did not exit after SIGKILL; continuing the shutdown", "service", svc.Name)
	}
	return false
}

// signalGroup signals the process group led by pid. It reports false when
// the signal could not be delivered to a group that still exists.
func (s *Supervisor) signalGroup(name string, pid int, sig syscall.Signal) bool {
	err := s.signal(-pid, sig)
	if err == nil || errors.Is(err, syscall.ESRCH) {
		return true
	}
	s.logger.Error("service cannot be signalled; leaving it to the runtime teardown", "service", name, "signal", sig.String(), "error", err.Error())
	return false
}

// Statuses returns a snapshot of all service statuses.
func (s *Supervisor) Statuses() []Status {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Status, 0, len(s.order))
	for _, name := range s.order {
		if st := s.statuses[name]; st != nil {
			out = append(out, *st)
		}
	}
	return out
}

func (s *Supervisor) setStatus(st Status) {
	st.At = time.Now().UTC()
	s.mu.Lock()
	s.statuses[st.Name] = &st
	s.mu.Unlock()
	data, err := json.Marshal(st)
	if err != nil {
		return
	}
	path := filepath.Join(s.cfg.ReadyDir, st.Name+".json")
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err == nil {
		_ = os.Rename(tmp, path)
	}
}

func (s *Supervisor) writeMarker(name string) {
	_ = os.WriteFile(filepath.Join(s.cfg.ReadyDir, name), []byte(time.Now().UTC().Format(time.RFC3339)+"\n"), 0o644)
}

func (s *Supervisor) removeMarker(name string) {
	_ = os.Remove(filepath.Join(s.cfg.ReadyDir, name))
}

// ReadStatuses loads persisted statuses from a ready directory; the status
// subcommand and Smith's readiness probe use it.
func ReadStatuses(readyDir string) ([]Status, error) {
	entries, err := os.ReadDir(readyDir)
	if err != nil {
		return nil, err
	}
	var out []Status
	for _, e := range entries {
		if e.IsDir() || filepath.Ext(e.Name()) != ".json" {
			continue
		}
		data, err := os.ReadFile(filepath.Clean(filepath.Join(readyDir, e.Name())))
		if err != nil {
			continue
		}
		var st Status
		if json.Unmarshal(data, &st) == nil {
			out = append(out, st)
		}
	}
	return out, nil
}

func exitCode(err error) int {
	if err == nil {
		return 0
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		if status, ok := ee.Sys().(syscall.WaitStatus); ok && status.Signaled() {
			return 128 + int(status.Signal())
		}
		return ee.ExitCode()
	}
	return -1
}

func tcpReady(addr string) func(ctx context.Context) error {
	return func(ctx context.Context) error {
		d := net.Dialer{Timeout: time.Second}
		conn, err := d.DialContext(ctx, "tcp", addr)
		if err != nil {
			return err
		}
		return conn.Close()
	}
}

func socketReady(path string) func(ctx context.Context) error {
	return func(ctx context.Context) error {
		info, err := os.Stat(path)
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSocket == 0 {
			return errors.New("not a socket: " + path)
		}
		return nil
	}
}

// aliveFor reports ready once the process has survived for the duration
// since the first poll; a fast crash is caught by the exit watcher.
func aliveFor(d time.Duration) func(ctx context.Context) error {
	var first time.Time
	return func(ctx context.Context) error {
		if first.IsZero() {
			first = time.Now()
		}
		if time.Since(first) < d {
			return errors.New("waiting for stable start")
		}
		return nil
	}
}

// SSHDEnvDir is the directory the image's sshd_config includes before its own
// SetEnv fallback. It lives on the /run tmpfs because the rootfs is read-only.
const SSHDEnvDir = "/run/smith-sshd"

// proxyEnvKeys are the variables a restricted-egress sandbox receives from
// smithd (ADR-0009), in both spellings because tooling differs on which it
// reads.
var proxyEnvKeys = []string{"HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY", "http_proxy", "https_proxy", "no_proxy"}

// writeSSHDEnv gives ssh sessions the same proxy environment every other
// process in the runtime has. sshd hands each sandbox a clean environment
// (UsePAM no, PermitUserEnvironment no), so the container environment that
// reaches Herdr panes and the agent never reaches `smith ssh`; a curl run
// over ssh then tries to resolve the host itself and fails, while the same
// command in a pane works. The only channel is sshd's SetEnv, and sshd
// applies the first SetEnv directive it reads and ignores the rest, so the
// drop-in must carry the config's own PATH as well as the proxy variables,
// all in one directive. Without proxy variables nothing is written and the
// fallback in the config applies.
func (s *Supervisor) writeSSHDEnv() error {
	proxy := proxyEnviron(os.Environ())
	if len(proxy) == 0 {
		return nil
	}
	config, err := os.ReadFile(s.cfg.SSHD.Config)
	if err != nil {
		return fmt.Errorf("read sshd config for its SetEnv: %w", err)
	}
	content := sshdEnvDropIn(parseSetEnv(string(config)), proxy)
	if err := os.MkdirAll(SSHDEnvDir, 0o755); err != nil {
		return fmt.Errorf("create %s: %w", SSHDEnvDir, err)
	}
	// 0600: sshd reads the file as root, and nobody else needs it. The
	// proxy URL in it carries the sandbox's egress token, which is an
	// audit identifier for the proxy but also what it honours in the public
	// mode; another uid in the container (sshd's privilege separation
	// user, anything installed with apt) has no business reading it.
	if err := os.WriteFile(filepath.Join(SSHDEnvDir, "10-env.conf"), []byte(content), 0o600); err != nil {
		return fmt.Errorf("write sshd environment drop-in: %w", err)
	}
	return nil
}

// proxyEnviron picks the proxy variables out of an environment, in a stable
// order, as NAME=VALUE entries.
func proxyEnviron(environ []string) []string {
	values := map[string]string{}
	for _, kv := range environ {
		k, v, ok := strings.Cut(kv, "=")
		if ok {
			values[k] = v
		}
	}
	var out []string
	for _, k := range proxyEnvKeys {
		if v, ok := values[k]; ok && v != "" {
			out = append(out, k+"="+v)
		}
	}
	return out
}

// parseSetEnv returns the NAME=VALUE entries of every SetEnv directive in an
// sshd_config text, so the drop-in can repeat them. Comments and blank lines
// are skipped; the keyword is case-insensitive and may be followed by
// whitespace or a single "=", as sshd_config(5) allows.
func parseSetEnv(config string) []string {
	var out []string
	for _, raw := range strings.Split(config, "\n") {
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(strings.Replace(line, "=", " ", 1))
		if len(fields) < 2 || !strings.EqualFold(fields[0], "SetEnv") {
			continue
		}
		rest := strings.TrimSpace(line[len(fields[0]):])
		rest = strings.TrimPrefix(strings.TrimSpace(rest), "=")
		out = append(out, strings.Fields(rest)...)
	}
	return out
}

// sshdEnvDropIn renders the single SetEnv directive: the config's own
// entries first, then the proxy variables. A proxy variable that the config
// also sets is taken from the environment, which is the newer value.
func sshdEnvDropIn(configEntries, proxy []string) string {
	seen := map[string]bool{}
	var entries []string
	for _, e := range proxy {
		k, _, _ := strings.Cut(e, "=")
		seen[k] = true
	}
	for _, e := range configEntries {
		k, _, _ := strings.Cut(e, "=")
		if !seen[k] {
			entries = append(entries, e)
			seen[k] = true
		}
	}
	entries = append(entries, proxy...)
	return "# Written by smith-session-init at start; sshd applies only the first SetEnv directive.\nSetEnv " + strings.Join(entries, " ") + "\n"
}
