package remote

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/darkodemic/smith/internal/control"
	"github.com/darkodemic/smith/internal/ops"
)

// Transport carries the control protocol through the operator forced
// command over the local ssh binary. The remote account accepts only the
// request literal; smithd authorizes the relay by its peer credentials.
type Transport struct {
	SSHPath        string
	Remote         Remote
	ConfigFile     string
	RequestLiteral string
	// ConnectTimeout is passed to ssh as ConnectTimeout in seconds.
	ConnectTimeout time.Duration
}

// Argv returns the exact ssh command. Every value is validated so that a
// remotes file cannot inject options.
func (t Transport) Argv() ([]string, error) {
	if err := t.Remote.Validate(); err != nil {
		return nil, err
	}
	ssh := t.SSHPath
	if ssh == "" {
		p, err := exec.LookPath("ssh")
		if err != nil {
			return nil, ops.New(ops.CategoryPrecondition, "ssh binary not found").WithRemediation("install OpenSSH client")
		}
		ssh = p
	}
	cfgFile := t.ConfigFile
	if cfgFile == "" {
		cfgFile = "/dev/null"
	}
	identity, err := ExpandHome(t.Remote.OperatorIdentity)
	if err != nil {
		return nil, err
	}
	knownHosts, err := ExpandHome(t.Remote.KnownHostsFile)
	if err != nil {
		return nil, err
	}
	literal := t.RequestLiteral
	if literal == "" {
		literal = DefaultRequestLiteral
	}
	timeout := int(t.ConnectTimeout / time.Second)
	if timeout <= 0 {
		timeout = 15
	}
	argv := []string{ssh, "-F", cfgFile,
		"-o", "BatchMode=yes",
		"-o", "StrictHostKeyChecking=yes",
		"-o", "UserKnownHostsFile=" + knownHosts,
		"-o", "IdentitiesOnly=yes",
		"-o", "ForwardAgent=no",
		"-o", "ConnectTimeout=" + strconv.Itoa(timeout),
		// A control call can wait minutes for a result; without keepalives a
		// NAT or VPN that drops the idle TCP session leaves ssh blocked and
		// the operator with no error. Three missed probes end the session.
		"-o", "ServerAliveInterval=15",
		"-o", "ServerAliveCountMax=3",
		"-i", identity,
		"-l", t.Remote.OperatorUser,
		"-T",
	}
	if t.Remote.GatewayPort != 0 && t.Remote.GatewayPort != 22 {
		argv = append(argv, "-p", strconv.Itoa(t.Remote.GatewayPort))
	}
	argv = append(argv, "--", t.Remote.GatewayHost, literal)
	return argv, nil
}

// Conn is an open transport: a control client plus the process behind it.
type Conn struct {
	Client *control.Client
	cmd    *exec.Cmd
	stderr *lockedBuffer
	done   chan error
	once   sync.Once
	wait   error
}

// lockedBuffer is a bytes.Buffer safe to read while ssh is still writing.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// stdio joins the process pipes into one ReadWriteCloser.
type stdio struct {
	io.Reader
	io.WriteCloser
}

func (s stdio) Close() error { return s.WriteCloser.Close() }

// Dial starts ssh and returns a connected control client. Errors from the
// ssh process surface through Close, which classifies them.
func (t Transport) Dial(ctx context.Context) (*Conn, error) {
	argv, err := t.Argv()
	if err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, ops.Wrap(ops.CategoryInternal, err, "cannot create ssh stdin pipe")
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, ops.Wrap(ops.CategoryInternal, err, "cannot create ssh stdout pipe")
	}
	stderr := &lockedBuffer{}
	cmd.Stderr = stderr
	if err := cmd.Start(); err != nil {
		return nil, ops.Wrap(ops.CategoryPrecondition, err, "cannot start ssh")
	}
	conn := &Conn{cmd: cmd, stderr: stderr, done: make(chan error, 1)}
	go func() { conn.done <- cmd.Wait() }()
	conn.Client = control.NewClient(stdio{Reader: stdout, WriteCloser: stdin})
	return conn, nil
}

// Close ends the sandbox and returns the classified transport error, if
// ssh failed.
func (c *Conn) Close() error {
	c.once.Do(func() {
		_ = c.Client.Close()
		select {
		case err := <-c.done:
			c.wait = err
		case <-time.After(3 * time.Second):
			_ = c.cmd.Process.Kill()
			c.wait = <-c.done
		}
	})
	return ClassifyError(exitCode(c.wait), c.stderr.String())
}

// Stderr returns what ssh printed, for diagnostics.
func (c *Conn) Stderr() string { return c.stderr.String() }

func exitCode(err error) int {
	if err == nil {
		return 0
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return ee.ExitCode()
	}
	return -1
}

// ClassifyError turns ssh's exit status and stderr into a structured error
// with a specific remediation, so that "host offline", "gateway refused the
// key" and "wrong host key" are never reported as the same failure.
func ClassifyError(code int, stderr string) error {
	if code == 0 {
		return nil
	}
	s := strings.ToLower(stderr)
	switch {
	case strings.Contains(s, "host key verification failed") || strings.Contains(s, "remote host identification has changed"):
		return ops.New(ops.CategoryPrecondition, "the gateway host key is not trusted or has changed").
			WithRemediation("verify the workstation fingerprint out of band and add it to the smith known_hosts file; never disable host key checking")
	case strings.Contains(s, "connection refused") || strings.Contains(s, "connection timed out") || strings.Contains(s, "no route to host") ||
		strings.Contains(s, "could not resolve hostname") || strings.Contains(s, "network is unreachable") || strings.Contains(s, "operation timed out"):
		return ops.New(ops.CategoryPrecondition, "the workstation is unreachable: host offline, VPN down or DNS not resolving").
			WithRemediation("check the VPN connection and the gateway host name")
	case strings.Contains(s, "accepts only the") || strings.Contains(s, "permission denied") || strings.Contains(s, "not allowed"):
		return ops.New(ops.CategoryUnauthorized, "the gateway refused the remote control request").
			WithRemediation("the operator key must be granted remote-control scope; a sandbox access key does not give admin access")
	case strings.Contains(s, "smithd is not reachable"):
		return ops.New(ops.CategoryPrecondition, "smithd is not running on the workstation").
			WithRemediation("start smithd on the workstation")
	}
	msg := strings.TrimSpace(stderr)
	if msg == "" {
		msg = "ssh exited with status " + strconv.Itoa(code)
	}
	return ops.New(ops.CategoryBackend, "remote control transport failed: "+msg)
}
