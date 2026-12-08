// Package ingress implements the host side of the exec relay (ADR-0001): a
// per-sandbox listener on the host loopback that, for every accepted
// connection, runs smith-connect inside the sandbox runtime through the
// backend executor and splices bytes between the two. Because the relay owns
// every live connection of a sandbox it can also terminate them all, which
// is what makes sandbox-level lockdown possible.
package ingress

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/darkodemic/smith/internal/backend"
	"github.com/darkodemic/smith/internal/ops"
)

// DefaultConnectPath is where the image installs smith-connect.
const DefaultConnectPath = "/usr/local/libexec/smith-connect"

// Event is one audit record; it never contains payload bytes.
type Event struct {
	SandboxID string
	Remote    string
	StartedAt time.Time
	EndedAt   time.Time
	BytesIn   int64
	BytesOut  int64
	ExitCode  int
	Reason    string
}

// Relay is one sandbox's ingress listener.
type Relay struct {
	SandboxID string
	// Listen is the host loopback address, for example 127.0.0.1:22101.
	Listen string
	Exec   backend.Executor
	// ConnectArgv defaults to smith-connect 127.0.0.1 <SandboxPort>.
	ConnectArgv []string
	SandboxPort int
	User        string
	MaxConns    int
	IdleTimeout time.Duration
	Audit       func(Event)
	Logger      *slog.Logger

	mu     sync.Mutex
	conns  map[net.Conn]context.CancelFunc
	active atomic.Int64
	ln     net.Listener
}

// Validate checks the relay configuration.
func (r *Relay) Validate() error {
	host, _, err := net.SplitHostPort(r.Listen)
	if err != nil {
		return ops.Wrap(ops.CategoryInvalidInput, err, "relay listen address is invalid")
	}
	ip := net.ParseIP(host)
	if ip == nil || !ip.IsLoopback() {
		return ops.New(ops.CategoryPolicy, "relay must listen on a loopback address, got "+host)
	}
	if r.Exec == nil {
		return ops.New(ops.CategoryInvalidInput, "relay needs an executor")
	}
	if len(r.ConnectArgv) == 0 && (r.SandboxPort < 1 || r.SandboxPort > 65535) {
		return ops.New(ops.CategoryInvalidInput, "relay needs a sandbox port or connect argv")
	}
	return nil
}

func (r *Relay) argv() []string {
	if len(r.ConnectArgv) > 0 {
		return r.ConnectArgv
	}
	return []string{DefaultConnectPath, "127.0.0.1", itoa(r.SandboxPort)}
}

func (r *Relay) logger() *slog.Logger {
	if r.Logger == nil {
		return slog.Default()
	}
	return r.Logger
}

// ListenAndServe binds the listener and serves until ctx is done.
func (r *Relay) ListenAndServe(ctx context.Context) error {
	if err := r.Validate(); err != nil {
		return err
	}
	ln, err := net.Listen("tcp", r.Listen)
	if err != nil {
		return ops.Wrap(ops.CategoryConflict, err, "relay cannot bind "+r.Listen).
			WithRemediation("the port lease may be stale; let the sandbox service pick another port")
	}
	return r.Serve(ctx, ln)
}

// Serve accepts on an existing listener.
func (r *Relay) Serve(ctx context.Context, ln net.Listener) error {
	if err := r.Validate(); err != nil {
		_ = ln.Close()
		return err
	}
	r.mu.Lock()
	r.ln = ln
	if r.conns == nil {
		r.conns = map[net.Conn]context.CancelFunc{}
	}
	r.mu.Unlock()
	go func() {
		<-ctx.Done()
		_ = ln.Close()
		r.Disconnect("relay shutting down")
	}()
	backoff := time.Duration(0)
	for {
		conn, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			// Descriptor exhaustion and other transient conditions are
			// waited out instead of ending the relay, which would drop
			// every live session of the sandbox.
			var ne net.Error
			if errors.As(err, &ne) && (ne.Timeout() || isTemporaryAccept(err)) {
				backoff = nextAcceptBackoff(backoff)
				r.logger().Warn("relay accept failed; retrying", "sandbox", r.SandboxID, "error", err.Error(), "after", backoff.String())
				time.Sleep(backoff)
				continue
			}
			return ops.Wrap(ops.CategoryBackend, err, "relay accept failed")
		}
		backoff = 0
		if r.MaxConns > 0 && int(r.active.Load()) >= r.MaxConns {
			r.logger().Warn("relay connection refused: limit reached", "sandbox", r.SandboxID, "limit", r.MaxConns)
			r.emit(Event{SandboxID: r.SandboxID, Remote: conn.RemoteAddr().String(), StartedAt: time.Now(), EndedAt: time.Now(), Reason: "connection limit"})
			_ = conn.Close()
			continue
		}
		connCtx, cancel := context.WithCancel(ctx)
		r.mu.Lock()
		r.conns[conn] = cancel
		r.mu.Unlock()
		r.active.Add(1)
		go r.handle(connCtx, conn, cancel)
	}
}

// Active returns the number of live connections.
func (r *Relay) Active() int { return int(r.active.Load()) }

// Disconnect closes every live connection and returns how many were closed.
func (r *Relay) Disconnect(reason string) int {
	r.mu.Lock()
	conns := make([]net.Conn, 0, len(r.conns))
	for c, cancel := range r.conns {
		conns = append(conns, c)
		cancel()
	}
	r.mu.Unlock()
	for _, c := range conns {
		_ = c.Close()
	}
	if len(conns) > 0 {
		r.logger().Info("relay disconnected clients", "sandbox", r.SandboxID, "count", len(conns), "reason", reason)
	}
	return len(conns)
}

func (r *Relay) handle(ctx context.Context, conn net.Conn, cancel context.CancelFunc) {
	ev := Event{SandboxID: r.SandboxID, Remote: conn.RemoteAddr().String(), StartedAt: time.Now()}
	defer func() {
		cancel()
		r.mu.Lock()
		delete(r.conns, conn)
		r.mu.Unlock()
		r.active.Add(-1)
		_ = conn.Close()
		ev.EndedAt = time.Now()
		r.emit(ev)
	}()
	user := r.User
	if user == "" {
		user = "dev"
	}
	stream, err := r.Exec.Stream(ctx, backend.Command{Argv: r.argv(), User: user})
	if err != nil {
		ev.Reason = "exec failed: " + err.Error()
		ev.ExitCode = -1
		r.logger().Error("relay exec failed", "sandbox", r.SandboxID, "error", err.Error())
		return
	}
	var wg sync.WaitGroup
	wg.Add(2)
	var in, out int64
	go func() {
		defer wg.Done()
		n, _ := io.Copy(stream, idleReader{conn, r.IdleTimeout})
		in = n
		_ = stream.CloseWrite()
	}()
	go func() {
		defer wg.Done()
		n, _ := io.Copy(conn, stream)
		out = n
		if tcp, ok := conn.(*net.TCPConn); ok {
			_ = tcp.CloseWrite()
		}
		// Unblock the other direction if the client keeps the socket open.
		_ = conn.SetReadDeadline(time.Now())
	}()
	wg.Wait()
	code, werr := stream.Wait(ctx)
	_ = stream.Close()
	ev.BytesIn, ev.BytesOut, ev.ExitCode = in, out, code
	if werr != nil {
		ev.Reason = werr.Error()
	} else {
		ev.Reason = "closed"
	}
}

func (r *Relay) emit(ev Event) {
	if r.Audit != nil {
		r.Audit(ev)
	}
}

// idleReader applies an idle deadline per read when configured.
type idleReader struct {
	c    net.Conn
	idle time.Duration
}

func (i idleReader) Read(p []byte) (int, error) {
	if i.idle > 0 {
		_ = i.c.SetReadDeadline(time.Now().Add(i.idle))
	}
	return i.c.Read(p)
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b [20]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b[i:])
}

// isTemporaryAccept reports whether an accept error is worth retrying.
func isTemporaryAccept(err error) bool {
	if errors.Is(err, syscall.EMFILE) || errors.Is(err, syscall.ENFILE) || errors.Is(err, syscall.ENOBUFS) || errors.Is(err, syscall.ENOMEM) {
		return true
	}
	var te interface{ Temporary() bool }
	return errors.As(err, &te) && te.Temporary()
}

// nextAcceptBackoff doubles the retry delay from 5 ms up to one second.
func nextAcceptBackoff(cur time.Duration) time.Duration {
	if cur == 0 {
		return 5 * time.Millisecond
	}
	return min(cur*2, time.Second)
}
