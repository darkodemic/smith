package docker

import (
	"context"
	"strings"
	"time"

	"github.com/darkodemic/smith/internal/backend"
	"github.com/darkodemic/smith/internal/backend/docker/engine"
	"github.com/darkodemic/smith/internal/ops"
)

// rootHelperAllowlist lists the only programs that may run as container
// root through the executor. They are root-owned files on the read-only
// image path; user commands never reach this branch.
var rootHelperAllowlist = map[string]bool{
	"/usr/local/libexec/smith-volume-init":    true,
	"/usr/local/libexec/smith-sandbox-helper": true,
}

// rootAllowed reports whether argv may run as container root. Besides the
// fixed helpers, the sandbox supervisor may be invoked as root only for the
// staging subcommands: the agent launch (ADR-0010), the git credential
// (ADR-0015) and the commit signing keys (ADR-0035), all of which place
// root-owned, group-readable files on the /run tmpfs. It is never invoked
// as root to start an agent.
func rootAllowed(argv []string) bool {
	if rootHelperAllowlist[argv[0]] {
		return true
	}
	if argv[0] == "/usr/local/libexec/smith-session-init" && len(argv) >= 3 && (argv[1] == "agent" || argv[1] == "git-credential" || argv[1] == "git-signing") {
		return argv[2] == "stage" || argv[2] == "unstage"
	}
	// ADR-0015 M10b: the workspace init runs as root only to write its
	// per-repository markers into the root-owned ready directory; every git
	// process it starts drops to the sandbox user.
	if argv[0] == "/usr/local/libexec/smith-session-init" && len(argv) >= 3 && argv[1] == "workspace" {
		return argv[2] == "init"
	}
	return false
}

const (
	defaultExecTimeout = 10 * time.Minute
	execOutputLimit    = 4 << 20
)

// executor runs commands inside one runtime.
type executor struct {
	b   *Backend
	ref backend.RuntimeRef
}

// resolveUser decides the exec user: the sandbox user by default, root only
// for allowlisted helpers.
func (e *executor) resolveUser(ctx context.Context, cmd backend.Command) (string, error) {
	if len(cmd.Argv) == 0 || cmd.Argv[0] == "" {
		return "", ops.New(ops.CategoryInvalidInput, "command argv must not be empty")
	}
	for _, a := range cmd.Argv {
		if strings.Contains(a, "\x00") {
			return "", ops.New(ops.CategoryInvalidInput, "command argv contains a NUL byte")
		}
	}
	for _, kv := range cmd.Env {
		k, _, ok := strings.Cut(kv, "=")
		if !ok || !envKeyRE.MatchString(k) || strings.ContainsAny(kv, "\x00\n") {
			// Only the name: the value may be a secret, and this text
			// travels into the operation journal.
			return "", ops.Newf(ops.CategoryInvalidInput, "environment entry %q is not valid (the name must be an identifier and the value must not contain newlines or NUL)", k)
		}
	}
	if cmd.Cwd != "" && !strings.HasPrefix(cmd.Cwd, "/") {
		return "", ops.New(ops.CategoryInvalidInput, "command cwd must be absolute")
	}
	user := cmd.User
	if user == "" {
		insp, err := e.b.client.ContainerInspect(ctx, e.ref.ID)
		if err != nil {
			return "", err
		}
		// The sandbox user is recorded on the container; headless runtimes
		// carry it as the container user, interactive ones through the
		// supervisor. Fall back to the contract default.
		user = insp.Config.User
		if user == "" || user == "root" || user == "0" {
			user = "dev"
		}
	}
	if user == "root" || user == "0" {
		if !rootAllowed(cmd.Argv) {
			return "", ops.Newf(ops.CategoryPolicy, "%q may not run as root inside a sandbox; only fixed service helpers can", cmd.Argv[0])
		}
		return "0:0", nil
	}
	if !unixNameRE.MatchString(user) {
		return "", ops.Newf(ops.CategoryInvalidInput, "exec user %q is not a valid account name", user)
	}
	return user, nil
}

// Exec runs the command to completion with bounded output.
func (e *executor) Exec(ctx context.Context, cmd backend.Command) (backend.ExecResult, error) {
	if err := e.b.ensureProbed(ctx); err != nil {
		return backend.ExecResult{}, err
	}
	if err := e.b.verifyOwnership(ctx, e.ref); err != nil {
		return backend.ExecResult{}, err
	}
	user, err := e.resolveUser(ctx, cmd)
	if err != nil {
		return backend.ExecResult{}, err
	}
	timeout := cmd.Timeout
	if timeout <= 0 {
		timeout = defaultExecTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	res, err := e.b.client.ExecRun(ctx, e.ref.ID, engine.ExecOptions{
		Cmd:         cmd.Argv,
		User:        user,
		Env:         cmd.Env,
		WorkingDir:  cmd.Cwd,
		Stdin:       cmd.Stdin,
		Tty:         cmd.TTY,
		OutputLimit: execOutputLimit,
	})
	if err != nil {
		if ctx.Err() != nil {
			return backend.ExecResult{}, ops.Wrap(ops.CategoryTimeout, err, "command did not finish within "+timeout.String())
		}
		return backend.ExecResult{}, err
	}
	return backend.ExecResult{ExitCode: res.ExitCode, Stdout: res.Stdout, Stderr: res.Stderr}, nil
}

// Stream starts the command and returns its live byte stream.
func (e *executor) Stream(ctx context.Context, cmd backend.Command) (backend.Stream, error) {
	if err := e.b.ensureProbed(ctx); err != nil {
		return nil, err
	}
	if err := e.b.verifyOwnership(ctx, e.ref); err != nil {
		return nil, err
	}
	user, err := e.resolveUser(ctx, cmd)
	if err != nil {
		return nil, err
	}
	execID, err := e.b.client.ExecCreate(ctx, e.ref.ID, engine.ExecCreateRequest{
		AttachStdin:  true,
		AttachStdout: true,
		AttachStderr: true,
		Tty:          cmd.TTY,
		Env:          cmd.Env,
		Cmd:          cmd.Argv,
		User:         user,
		WorkingDir:   cmd.Cwd,
	})
	if err != nil {
		return nil, err
	}
	conn, err := e.b.client.ExecStart(ctx, execID, cmd.TTY)
	if err != nil {
		return nil, err
	}
	return &stream{HijackedConn: conn, client: e.b.client, execID: execID}, nil
}

// stream adapts a hijacked exec connection to backend.Stream.
type stream struct {
	*engine.HijackedConn
	client *engine.Client
	execID string
}

// Wait returns the exit code once the process has finished.
func (s *stream) Wait(ctx context.Context) (int, error) {
	return s.client.WaitExec(ctx, s.execID)
}
