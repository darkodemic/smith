// Command smith-ingress is the per-sandbox ingress relay process (ADR-0001).
// smithd starts one per running interactive sandbox. It listens on the host
// loopback port leased to the sandbox and, for every accepted connection,
// runs smith-connect inside the sandbox runtime as the sandbox user and
// splices the bytes. SIGHUP drops every live connection (sandbox-level
// lockdown) while the relay keeps serving; SIGTERM stops it.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/darkodemic/smith/internal/access"
	"github.com/darkodemic/smith/internal/backend"
	"github.com/darkodemic/smith/internal/backend/docker"
	"github.com/darkodemic/smith/internal/ingress"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/redact"
)

// options are the validated command-line settings.
type options struct {
	sandboxID   string
	runID       string
	listen      string
	endpoint    string
	expectedUID int
	container   string
	user        string
	maxConns    int
	idleTimeout time.Duration
	auditLog    string
	readyFile   string
	sandboxPort int
	vsockCID    uint
}

// readyRecord is written to --ready-file once the listener is bound.
type readyRecord struct {
	PID    int    `json:"pid"`
	Listen string `json:"listen"`
}

func main() {
	os.Exit(run(os.Args[1:], os.Stderr, nil))
}

func parseFlags(args []string, stderr io.Writer) (options, error) {
	fs := flag.NewFlagSet("smith-ingress", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var o options
	fs.StringVar(&o.sandboxID, "sandbox", "", "sandbox UUID")
	fs.StringVar(&o.runID, "run-id", "", "run identifier (labels audit records)")
	fs.StringVar(&o.listen, "listen", "", "host loopback listen address, for example 127.0.0.1:22101")
	fs.StringVar(&o.endpoint, "docker-endpoint", "", "rootless Docker endpoint (unix://...)")
	fs.IntVar(&o.expectedUID, "expected-uid", -1, "UID that must own the Docker socket")
	fs.StringVar(&o.container, "container", "", "container ID of the sandbox runtime")
	fs.StringVar(&o.user, "user", "dev", "sandbox account that runs smith-connect inside the runtime")
	fs.IntVar(&o.maxConns, "max-conns", 32, "maximum concurrent connections")
	fs.DurationVar(&o.idleTimeout, "idle-timeout", 0, "close idle connections after this duration (0 = never)")
	fs.StringVar(&o.auditLog, "audit-log", "", "append JSON audit records to this file (default stderr)")
	fs.StringVar(&o.readyFile, "ready-file", "", "write {pid, listen} JSON here once listening")
	fs.IntVar(&o.sandboxPort, "sandbox-port", 2222, "sshd port on the container loopback")
	fs.UintVar(&o.vsockCID, "vsock-cid", 0, "VM backend: the guest's vsock CID; connections go to the guest's bridge on --sandbox-port instead of through docker exec (ADR-0037)")
	if err := fs.Parse(args); err != nil {
		return o, err
	}
	if fs.NArg() != 0 {
		return o, fmt.Errorf("unexpected arguments: %s", strings.Join(fs.Args(), " "))
	}
	if !access.ValidUUID(o.sandboxID) {
		return o, fmt.Errorf("--sandbox must be a UUID")
	}
	host, _, err := net.SplitHostPort(o.listen)
	if err != nil {
		return o, fmt.Errorf("--listen must be host:port: %v", err)
	}
	if ip := net.ParseIP(host); ip == nil || !ip.IsLoopback() {
		return o, fmt.Errorf("--listen must use a loopback address, got %q", host)
	}
	if o.vsockCID != 0 {
		if o.vsockCID < 3 || o.vsockCID > 0xffffffff {
			return o, fmt.Errorf("--vsock-cid must be a guest CID (3 or more)")
		}
		if o.endpoint != "" || o.container != "" {
			return o, fmt.Errorf("--vsock-cid excludes --docker-endpoint and --container")
		}
	} else {
		if !strings.HasPrefix(o.endpoint, "unix:///") {
			return o, fmt.Errorf("--docker-endpoint must be a unix:// socket path")
		}
		if o.expectedUID < 0 {
			return o, fmt.Errorf("--expected-uid is required")
		}
		if o.container == "" || strings.ContainsAny(o.container, " \t\r\n/") {
			return o, fmt.Errorf("--container must be a container ID")
		}
	}
	if !access.ValidUnixName(o.user) || o.user == "root" {
		return o, fmt.Errorf("--user must be an unprivileged account name")
	}
	if o.maxConns < 1 || o.maxConns > 4096 {
		return o, fmt.Errorf("--max-conns must be within 1..4096")
	}
	if o.sandboxPort < 1 || o.sandboxPort > 65535 {
		return o, fmt.Errorf("--sandbox-port must be within 1..65535")
	}
	for _, p := range []string{o.auditLog, o.readyFile} {
		if p != "" && !filepath.IsAbs(p) {
			return o, fmt.Errorf("file paths must be absolute: %s", p)
		}
	}
	return o, nil
}

// run parses flags and serves. signals may be provided by tests; when nil the
// process signals SIGTERM, SIGINT and SIGHUP are used.
func run(args []string, stderr io.Writer, signals <-chan os.Signal) int {
	o, err := parseFlags(args, stderr)
	if err != nil {
		fmt.Fprintf(stderr, "smith-ingress: %v\n", err)
		return 2
	}
	logger := slog.New(slog.NewTextHandler(stderr, nil))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var exec backend.Executor
	if o.vsockCID != 0 {
		exec = ingress.VsockExecutor{CID: uint32(o.vsockCID), Port: uint32(o.sandboxPort)} //nolint:gosec // G115: both are range-checked in parseFlags
	} else {
		be, err := docker.New(docker.Options{Endpoint: o.endpoint, ExpectedDaemonUID: o.expectedUID, StateDir: os.TempDir()})
		if err != nil {
			fmt.Fprintf(stderr, "smith-ingress: %v\n", err)
			return ops.CategoryOf(err).ExitCode()
		}
		if _, err := be.Probe(ctx); err != nil {
			fmt.Fprintf(stderr, "smith-ingress: %v\n", err)
			return ops.CategoryOf(err).ExitCode()
		}
		exec = be.Executor(backend.RuntimeRef{ID: o.container, SandboxID: o.sandboxID, RunID: o.runID})
	}
	auditOut := stderr
	if o.auditLog != "" {
		f, err := os.OpenFile(o.auditLog, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
		if err != nil {
			fmt.Fprintf(stderr, "smith-ingress: cannot open audit log: %v\n", err)
			return ops.CategoryPrecondition.ExitCode()
		}
		defer func() { _ = f.Close() }()
		auditOut = f
	}
	relay := &ingress.Relay{
		SandboxID:   o.sandboxID,
		Listen:      o.listen,
		Exec:        exec,
		SandboxPort: o.sandboxPort,
		User:        o.user,
		MaxConns:    o.maxConns,
		IdleTimeout: o.idleTimeout,
		Audit:       auditWriter(auditOut, o.runID),
		Logger:      logger,
	}
	if err := relay.Validate(); err != nil {
		fmt.Fprintf(stderr, "smith-ingress: %v\n", err)
		return ops.CategoryOf(err).ExitCode()
	}
	ln, err := net.Listen("tcp", o.listen)
	if err != nil {
		fmt.Fprintf(stderr, "smith-ingress: cannot bind %s: %v\n", o.listen, err)
		return ops.CategoryConflict.ExitCode()
	}
	if o.readyFile != "" {
		if err := writeReady(o.readyFile, ln.Addr().String()); err != nil {
			_ = ln.Close()
			fmt.Fprintf(stderr, "smith-ingress: %v\n", err)
			return ops.CategoryPrecondition.ExitCode()
		}
		defer func() { _ = os.Remove(o.readyFile) }() //nolint:gosec // G703: the path is built from validated components, not taken from the request as given
	}
	if signals == nil {
		ch := make(chan os.Signal, 4)
		signal.Notify(ch, syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP)
		signals = ch
	}
	serveErr := make(chan error, 1)
	go func() { serveErr <- relay.Serve(ctx, ln) }()
	logger.Info("smith-ingress listening", "sandbox", o.sandboxID, "listen", ln.Addr().String(), "container", o.container)
	for {
		select {
		case sig := <-signals:
			if sig == syscall.SIGHUP {
				n := relay.Disconnect("lockdown")
				logger.Warn("lockdown: live connections dropped", "sandbox", o.sandboxID, "count", n)
				continue
			}
			logger.Info("smith-ingress stopping", "sandbox", o.sandboxID, "signal", sig.String())
			cancel()
			<-serveErr
			return 0
		case err := <-serveErr:
			if err != nil {
				fmt.Fprintf(stderr, "smith-ingress: %v\n", err)
				return ops.CategoryOf(err).ExitCode()
			}
			return 0
		}
	}
}

func writeReady(path, listen string) error {
	data, err := json.Marshal(readyRecord{PID: os.Getpid(), Listen: listen})
	if err != nil {
		return err
	}
	return access.WriteFileAtomic(path, append(data, '\n'), 0o644)
}

// auditWriter renders relay events as JSON lines without payload data.
func auditWriter(w io.Writer, runID string) func(ingress.Event) {
	enc := json.NewEncoder(w)
	return func(e ingress.Event) {
		_ = enc.Encode(map[string]any{
			"ts":         e.EndedAt.UTC().Format(time.RFC3339Nano),
			"sandbox":    e.SandboxID,
			"run":        runID,
			"remote":     e.Remote,
			"started_at": e.StartedAt.UTC().Format(time.RFC3339Nano),
			"bytes_in":   e.BytesIn,
			"bytes_out":  e.BytesOut,
			"exit_code":  e.ExitCode,
			"reason":     redact.Line(e.Reason),
		})
	}
}
