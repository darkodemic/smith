package qemu

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/darkodemic/smith/internal/access"
	"github.com/darkodemic/smith/internal/backend"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/vmseed"
	"github.com/darkodemic/smith/internal/vsock"
)

// The control channel of a VM runtime is an SSH login as root through the
// guest's vsock bridge, with the key Provision generated for the run and
// the guest sshd accepts for root only (ADR-0037 plan P1). The host key is
// the sandbox's own identity, the one the access manager pins for the
// relay too. As in the container, commands run as the sandbox user unless
// argv is one of the root helpers.

// guestSessionInit is the session helper in the guest image; its vm exec
// mode runs every sandbox-user command of the control channel.
const guestSessionInit = "/usr/local/libexec/smith-session-init"

// rootAllowed mirrors the container executor's allowlist: the helpers the
// daemon runs as guest root, and nothing else. vm exec is not in it: the
// executor itself prepends it, a caller asking for root does not get it.
func rootAllowed(argv []string) bool {
	switch argv[0] {
	case "/usr/local/libexec/smith-volume-init", "/usr/local/libexec/smith-sandbox-helper":
		return true
	case guestSessionInit:
		if len(argv) >= 3 && (argv[1] == "agent" || argv[1] == "git-credential" || argv[1] == "git-signing") {
			return argv[2] == "stage" || argv[2] == "unstage"
		}
		if len(argv) >= 3 && argv[1] == "workspace" {
			return argv[2] == "init"
		}
	}
	return false
}

const (
	defaultExecTimeout = 10 * time.Minute
	execOutputLimit    = 4 << 20
)

type executor struct {
	b   *Backend
	ref backend.RuntimeRef
}

// dial opens an SSH client to the guest over vsock.
func (e *executor) dial(ctx context.Context) (*ssh.Client, error) {
	info, err := e.b.readRun(e.ref.SandboxID, e.ref.RunID)
	if err != nil {
		return nil, err
	}
	keyData, err := os.ReadFile(filepath.Join(e.b.runDir(e.ref.SandboxID, e.ref.RunID), controlKeyFile))
	if err != nil {
		return nil, ops.Wrap(ops.CategoryBackend, err, "cannot read the control key of the run")
	}
	signer, err := ssh.ParsePrivateKey(keyData)
	if err != nil {
		return nil, ops.Wrap(ops.CategoryInternal, err, "the control key does not parse")
	}
	id, err := access.LoadHostIdentity(e.b.identityDir(e.ref.SandboxID), e.ref.SandboxID)
	if err != nil {
		return nil, err
	}
	conn, err := vsock.Dial(ctx, info.CID, vmseed.VsockPort)
	if err != nil {
		return nil, ops.Coerce(err).WithRemediation("the guest's session service is not up yet, or the runtime is not running")
	}
	cfg := &ssh.ClientConfig{
		User:            "root",
		Auth:            []ssh.AuthMethod{ssh.PublicKeys(signer)},
		HostKeyCallback: ssh.FixedHostKey(id.PublicKey),
		Timeout:         10 * time.Second,
	}
	sconn, chans, reqs, err := ssh.NewClientConn(conn, "vm", cfg)
	if err != nil {
		_ = conn.Close()
		return nil, ops.Wrap(ops.CategoryBackend, err, "control login to the guest failed")
	}
	return ssh.NewClient(sconn, chans, reqs), nil
}

// commandLine renders a Command for the guest's root shell. A sandbox-user
// command goes through `smith-session-init vm exec`, which gives it the
// workload environment of the session (HOME, PATH, the proxy variables,
// as the container's processes have) and drops to the user; a root helper
// runs directly with the optional directory and environment.
func commandLine(cmd backend.Command, asRoot bool) string {
	var b strings.Builder
	if !asRoot {
		b.WriteString(guestSessionInit + " vm exec")
		if cmd.Cwd != "" {
			b.WriteString(" --cwd " + shellQuote(cmd.Cwd))
		}
		for _, kv := range cmd.Env {
			b.WriteString(" --env " + shellQuote(kv))
		}
		b.WriteString(" --")
		for _, a := range cmd.Argv {
			b.WriteString(" " + shellQuote(a))
		}
		return b.String()
	}
	if cmd.Cwd != "" {
		b.WriteString("cd " + shellQuote(cmd.Cwd) + " && ")
	}
	if len(cmd.Env) > 0 {
		b.WriteString("env")
		for _, kv := range cmd.Env {
			b.WriteString(" " + shellQuote(kv))
		}
		b.WriteString(" ")
	}
	for i, a := range cmd.Argv {
		if i > 0 {
			b.WriteString(" ")
		}
		b.WriteString(shellQuote(a))
	}
	return b.String()
}

func shellQuote(s string) string {
	if s == "" {
		return "''"
	}
	if !strings.ContainsAny(s, " \t\n'\"\\$`!*?[]{}()<>|;&#~") {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func (e *executor) prepare(cmd backend.Command) (string, error) {
	if len(cmd.Argv) == 0 || cmd.Argv[0] == "" {
		return "", ops.New(ops.CategoryInvalidInput, "command argv must not be empty")
	}
	for _, a := range cmd.Argv {
		if strings.Contains(a, "\x00") {
			return "", ops.New(ops.CategoryInvalidInput, "command argv contains a NUL byte")
		}
	}
	asRoot := false
	switch cmd.User {
	case "root", "0":
		if !rootAllowed(cmd.Argv) {
			return "", ops.New(ops.CategoryPolicy, "command "+cmd.Argv[0]+" may not run as guest root").
				WithRemediation("only the Smith helpers run as root in a runtime")
		}
		asRoot = true
	case "", e.b.user, "1000":
	default:
		return "", ops.New(ops.CategoryInvalidInput, "user "+cmd.User+" does not exist in a VM runtime").
			WithRemediation("commands run as the sandbox user " + e.b.user + " or, for the Smith helpers, as root")
	}
	return commandLine(cmd, asRoot), nil
}

// Exec implements backend.Executor.
func (e *executor) Exec(ctx context.Context, cmd backend.Command) (backend.ExecResult, error) {
	line, err := e.prepare(cmd)
	if err != nil {
		return backend.ExecResult{}, err
	}
	timeout := cmd.Timeout
	if timeout <= 0 {
		timeout = defaultExecTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	client, err := e.dial(ctx)
	if err != nil {
		return backend.ExecResult{}, err
	}
	defer func() { _ = client.Close() }()
	sess, err := client.NewSession()
	if err != nil {
		return backend.ExecResult{}, ops.Wrap(ops.CategoryBackend, err, "cannot open a control session")
	}
	defer func() { _ = sess.Close() }()
	var stdout, stderr bytes.Buffer
	sess.Stdin = cmd.Stdin
	sess.Stdout = &limitedWriter{w: &stdout, limit: execOutputLimit}
	sess.Stderr = &limitedWriter{w: &stderr, limit: execOutputLimit}
	done := make(chan error, 1)
	go func() { done <- sess.Run(line) }()
	select {
	case err = <-done:
	case <-ctx.Done():
		_ = sess.Signal(ssh.SIGKILL)
		_ = client.Close()
		return backend.ExecResult{Stdout: stdout.Bytes(), Stderr: stderr.Bytes()}, ops.Wrap(ops.CategoryTimeout, ctx.Err(), "command did not finish within "+timeout.String())
	}
	res := backend.ExecResult{Stdout: stdout.Bytes(), Stderr: stderr.Bytes()}
	var exit *ssh.ExitError
	switch {
	case err == nil:
		res.ExitCode = 0
	case errors.As(err, &exit):
		res.ExitCode = exit.ExitStatus()
	default:
		return res, ops.Wrap(ops.CategoryBackend, err, "control session failed")
	}
	return res, nil
}

// Stream implements backend.Executor: an interactive session with the
// command's stdin and stdout as a stream.
func (e *executor) Stream(ctx context.Context, cmd backend.Command) (backend.Stream, error) {
	line, err := e.prepare(cmd)
	if err != nil {
		return nil, err
	}
	client, err := e.dial(ctx)
	if err != nil {
		return nil, err
	}
	sess, err := client.NewSession()
	if err != nil {
		_ = client.Close()
		return nil, ops.Wrap(ops.CategoryBackend, err, "cannot open a control session")
	}
	if cmd.TTY {
		if err := sess.RequestPty("xterm-256color", 24, 80, ssh.TerminalModes{ssh.ECHO: 1}); err != nil {
			_ = sess.Close()
			_ = client.Close()
			return nil, ops.Wrap(ops.CategoryBackend, err, "cannot allocate a terminal")
		}
	}
	stdin, err := sess.StdinPipe()
	if err != nil {
		_ = sess.Close()
		_ = client.Close()
		return nil, ops.Wrap(ops.CategoryBackend, err, "cannot open stdin")
	}
	stdout, err := sess.StdoutPipe()
	if err != nil {
		_ = sess.Close()
		_ = client.Close()
		return nil, ops.Wrap(ops.CategoryBackend, err, "cannot open stdout")
	}
	sess.Stderr = io.Discard
	if err := sess.Start(line); err != nil {
		_ = sess.Close()
		_ = client.Close()
		return nil, ops.Wrap(ops.CategoryBackend, err, "cannot start the command")
	}
	s := &stream{client: client, sess: sess, stdin: stdin, stdout: stdout, done: make(chan struct{})}
	go func() {
		s.err = sess.Wait()
		close(s.done)
	}()
	return s, nil
}

type stream struct {
	client *ssh.Client
	sess   *ssh.Session
	stdin  io.WriteCloser
	stdout io.Reader
	once   sync.Once
	done   chan struct{}
	err    error
}

func (s *stream) Read(p []byte) (int, error)  { return s.stdout.Read(p) }
func (s *stream) Write(p []byte) (int, error) { return s.stdin.Write(p) }
func (s *stream) CloseWrite() error           { return s.stdin.Close() }

func (s *stream) Wait(ctx context.Context) (int, error) {
	select {
	case <-s.done:
	case <-ctx.Done():
		return -1, ctx.Err()
	}
	var exit *ssh.ExitError
	switch {
	case s.err == nil:
		return 0, nil
	case errors.As(s.err, &exit):
		return exit.ExitStatus(), nil
	default:
		return -1, s.err
	}
}

func (s *stream) Close() error {
	var err error
	s.once.Do(func() {
		_ = s.sess.Close()
		err = s.client.Close()
	})
	return err
}

type limitedWriter struct {
	w     io.Writer
	limit int
	n     int
}

func (l *limitedWriter) Write(p []byte) (int, error) {
	if l.n >= l.limit {
		return len(p), nil
	}
	room := l.limit - l.n
	if len(p) > room {
		p = p[:room]
	}
	n, err := l.w.Write(p)
	l.n += n
	return len(p), err
}
