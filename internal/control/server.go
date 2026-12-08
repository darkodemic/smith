package control

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/redact"
)

// route is a registered method with its allowed roles.
type route struct {
	handler       Handler
	roles         map[Role]bool
	sensitive     bool
	duringStartup bool
}

// Server dispatches control requests to handlers.
type Server struct {
	auth   Authorizer
	logger *slog.Logger

	// IdleTimeout closes connections that send nothing for this long.
	IdleTimeout time.Duration
	// MaxConns bounds concurrently served connections.
	MaxConns int
	// Ready gates dispatch while the daemon is still starting up. When it
	// returns an error, that error is the answer to every method except the
	// ones registered with DuringStartup, and no handler runs. It must be
	// set before Serve and is then only read. Nil means always ready. The
	// refusal carries CodeStartingUp so that a client can wait and retry.
	Ready func() error

	mu     sync.RWMutex
	routes map[string]*route

	connMu sync.Mutex
	conns  map[net.Conn]struct{}

	// handlers counts the requests being served, so that a shutdown can
	// wait for them (Drain) before the daemon closes its store underneath
	// an operation that is recording its outcome.
	handlers sync.WaitGroup
}

// Drain waits up to timeout for the handlers still running to finish and
// reports whether they all did.
func (s *Server) Drain(timeout time.Duration) bool {
	done := make(chan struct{})
	go func() {
		s.handlers.Wait()
		close(done)
	}()
	select {
	case <-done:
		return true
	case <-time.After(timeout):
		return false
	}
}

// NewServer creates a server. All methods require RoleOperator unless
// registered with WithRoles.
func NewServer(auth Authorizer, logger *slog.Logger) *Server {
	if logger == nil {
		logger = slog.Default()
	}
	return &Server{
		auth:        auth,
		logger:      logger,
		IdleTimeout: 5 * time.Minute,
		MaxConns:    64,
		routes:      map[string]*route{},
		conns:       map[net.Conn]struct{}{},
	}
}

// HandleOption customizes a route.
type HandleOption func(*route)

// WithRoles restricts a method to the given roles.
// Sensitive marks a method whose parameters carry secrets: the server never
// logs them and handlers must not journal them. Callers see the flag on
// Call.Sensitive.
func Sensitive() HandleOption {
	return func(r *route) { r.sensitive = true }
}

// CodeStartingUp is the stable code of the refusal Server.Ready returns
// while the daemon is still starting up. No handler ran, so the same call
// can be retried once the daemon is ready.
const CodeStartingUp = "daemon_starting"

// DuringStartup allows a method while Server.Ready still reports that the
// daemon is starting up. Only handlers that touch neither the registry nor
// the backend qualify, because reconciliation is running at that moment.
func DuringStartup() HandleOption {
	return func(r *route) { r.duringStartup = true }
}

func WithRoles(roles ...Role) HandleOption {
	return func(r *route) {
		r.roles = map[Role]bool{}
		for _, role := range roles {
			r.roles[role] = true
		}
	}
}

// Handle registers a method handler.
func (s *Server) Handle(method string, h Handler, opts ...HandleOption) {
	r := &route{handler: h, roles: map[Role]bool{RoleOperator: true}}
	for _, o := range opts {
		o(r)
	}
	s.mu.Lock()
	s.routes[method] = r
	s.mu.Unlock()
}

// ListenUnix creates the control socket with the given mode and group. The
// parent directory must already exist (systemd RuntimeDirectory creates it).
func ListenUnix(path string, mode os.FileMode) (*net.UnixListener, error) {
	if !filepath.IsAbs(path) {
		return nil, ops.New(ops.CategoryInvalidInput, "control socket path must be absolute: "+path)
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, ops.Wrap(ops.CategoryPrecondition, err, "cannot replace stale control socket "+path)
	}
	l, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		return nil, ops.Wrap(ops.CategoryPrecondition, err, "cannot listen on control socket "+path).
			WithRemediation("check that the runtime directory exists and is writable by the daemon account")
	}
	if err := os.Chmod(path, mode); err != nil {
		_ = l.Close()
		return nil, ops.Wrap(ops.CategoryPrecondition, err, "cannot set control socket mode")
	}
	return l, nil
}

// Serve accepts connections until ctx is done or the listener fails.
func (s *Server) Serve(ctx context.Context, l *net.UnixListener) error {
	go func() {
		<-ctx.Done()
		_ = l.Close()
		s.connMu.Lock()
		for c := range s.conns {
			_ = c.Close()
		}
		s.connMu.Unlock()
	}()
	backoff := time.Duration(0)
	for {
		conn, err := l.AcceptUnix()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			// Out of descriptors or another transient condition: wait a
			// little and keep serving, the way net/http does, instead of
			// taking the control channel down with the listener.
			var ne net.Error
			if errors.As(err, &ne) && (ne.Timeout() || isTemporary(err)) {
				backoff = nextBackoff(backoff)
				s.logger.Warn("control socket accept failed; retrying", "error", err.Error(), "after", backoff.String())
				time.Sleep(backoff)
				continue
			}
			return ops.Wrap(ops.CategoryBackend, err, "control socket accept failed")
		}
		backoff = 0
		if !s.track(conn) {
			s.logger.Warn("control connection refused: too many connections")
			_ = conn.Close()
			continue
		}
		go func() {
			defer s.untrack(conn)
			cred, err := peerCredentials(conn)
			if err != nil {
				s.logger.Warn("control connection without credentials", "error", err.Error())
				return
			}
			principal, err := s.auth.Authorize(cred)
			if err != nil {
				s.logger.Warn("control connection rejected", "uid", cred.UID, "pid", cred.PID, "error", redact.Line(err.Error()))
				_ = writeResponse(conn, Response{ID: "", Type: TypeError, Error: ops.Coerce(err)})
				return
			}
			s.ServeConn(ctx, conn, principal)
		}()
	}
}

func (s *Server) track(c net.Conn) bool {
	s.connMu.Lock()
	defer s.connMu.Unlock()
	if len(s.conns) >= s.MaxConns {
		return false
	}
	s.conns[c] = struct{}{}
	return true
}

func (s *Server) untrack(c net.Conn) {
	s.connMu.Lock()
	delete(s.conns, c)
	s.connMu.Unlock()
	_ = c.Close()
}

// deadliner is implemented by net.Conn; stdio pairs do not support it.
type deadliner interface {
	SetReadDeadline(time.Time) error
	SetWriteDeadline(time.Time) error
}

// WriteTimeout bounds every write to a client. A client that stopped
// reading (a suspended laptop behind the relay) would otherwise block the
// handler, which may hold a per-sandbox lock, and keep its connection slot
// for good.
const WriteTimeout = 30 * time.Second

// isTemporary reports whether an accept error is worth retrying: the
// descriptor limits and the conditions net.Error marks as temporary.
func isTemporary(err error) bool {
	if errors.Is(err, syscall.EMFILE) || errors.Is(err, syscall.ENFILE) || errors.Is(err, syscall.ENOBUFS) || errors.Is(err, syscall.ENOMEM) {
		return true
	}
	var te interface{ Temporary() bool }
	return errors.As(err, &te) && te.Temporary()
}

// nextBackoff doubles the accept retry delay from 5 ms up to one second.
func nextBackoff(cur time.Duration) time.Duration {
	if cur == 0 {
		return 5 * time.Millisecond
	}
	if cur >= time.Second {
		return time.Second
	}
	return min(cur*2, time.Second)
}

// ServeConn processes requests from one already-authenticated stream until
// it closes. Requests on a connection are handled sequentially, which keeps
// ordering simple; clients open more connections for concurrency.
func (s *Server) ServeConn(ctx context.Context, rw io.ReadWriter, principal Principal) {
	reader := bufio.NewReaderSize(rw, 64<<10)
	var writeMu sync.Mutex
	d, hasDeadline := rw.(deadliner)
	send := func(resp Response) error {
		writeMu.Lock()
		defer writeMu.Unlock()
		if hasDeadline {
			_ = d.SetWriteDeadline(time.Now().Add(WriteTimeout))
		}
		err := writeResponse(rw, resp)
		if hasDeadline {
			_ = d.SetWriteDeadline(time.Time{})
		}
		if err != nil {
			// A client that cannot be written to is gone for our purposes;
			// closing makes the read loop return and frees the slot.
			if c, ok := rw.(io.Closer); ok {
				_ = c.Close()
			}
		}
		return err
	}
	for {
		if hasDeadline && s.IdleTimeout > 0 {
			_ = d.SetReadDeadline(time.Now().Add(s.IdleTimeout))
		}
		line, err := readLine(reader)
		if err != nil {
			if !errors.Is(err, io.EOF) {
				_ = send(Response{Type: TypeError, Error: ops.Coerce(err)})
			}
			return
		}
		if len(line) == 0 {
			continue
		}
		var req Request
		if err := json.Unmarshal(line, &req); err != nil {
			_ = send(Response{Type: TypeError, Error: ops.Wrap(ops.CategoryInvalidInput, err, "request is not valid JSON")})
			return
		}
		resp := s.dispatch(ctx, principal, &req, func(p Progress) error {
			return send(Response{ID: req.ID, Type: TypeProgress, Progress: &p})
		})
		if err := send(resp); err != nil {
			return
		}
	}
}

func (s *Server) dispatch(ctx context.Context, principal Principal, req *Request, progress func(Progress) error) Response {
	if req.Protocol != ProtocolVersion {
		return Response{ID: req.ID, Type: TypeError, Error: ops.Newf(ops.CategoryUnsupported,
			"control protocol %d is not supported by this daemon (protocol %d)", req.Protocol, ProtocolVersion).
			WithRemediation("upgrade the smith client or the daemon so both use the same protocol")}
	}
	if req.ID == "" || req.Method == "" {
		return Response{ID: req.ID, Type: TypeError, Error: ops.New(ops.CategoryInvalidInput, "request needs id and method")}
	}
	s.mu.RLock()
	r, ok := s.routes[req.Method]
	s.mu.RUnlock()
	if !ok {
		return Response{ID: req.ID, Type: TypeError, Error: ops.New(ops.CategoryNotFound, "unknown method "+redact.Line(req.Method))}
	}
	if !r.roles[principal.Role] {
		return Response{ID: req.ID, Type: TypeError, Error: ops.Newf(ops.CategoryUnauthorized,
			"role %s may not call %s", principal.Role, req.Method)}
	}
	if s.Ready != nil && !r.duringStartup {
		if err := s.Ready(); err != nil {
			return Response{ID: req.ID, Type: TypeError, Error: ops.Coerce(err)}
		}
	}
	call := &Call{
		Principal:      principal,
		Method:         req.Method,
		RequestID:      req.ID,
		IdempotencyKey: req.IdempotencyKey,
		params:         req.Params,
		Sensitive:      r.sensitive,
		progress:       progress,
	}
	s.handlers.Add(1)
	result, err := safeCall(ctx, r.handler, call, s.logger)
	s.handlers.Done()
	if err != nil {
		return Response{ID: req.ID, Type: TypeError, Error: ops.Coerce(err)}
	}
	raw, err := json.Marshal(result)
	if err != nil {
		return Response{ID: req.ID, Type: TypeError, Error: ops.Wrap(ops.CategoryInternal, err, "result is not serializable")}
	}
	return Response{ID: req.ID, Type: TypeResult, Result: raw}
}

func safeCall(ctx context.Context, h Handler, call *Call, logger *slog.Logger) (result any, err error) {
	defer func() {
		if rec := recover(); rec != nil {
			logger.Error("handler panicked", "method", call.Method, "panic", rec)
			err = ops.New(ops.CategoryInternal, "handler failure in "+call.Method)
		}
	}()
	return h(ctx, call)
}

// readLine reads one newline-terminated line bounded by MaxLineBytes.
func readLine(r *bufio.Reader) ([]byte, error) {
	var buf []byte
	for {
		chunk, isPrefix, err := r.ReadLine()
		if err != nil {
			return nil, err
		}
		buf = append(buf, chunk...)
		if len(buf) > MaxLineBytes {
			return nil, ops.Newf(ops.CategoryInvalidInput, "request exceeds %d bytes", MaxLineBytes)
		}
		if !isPrefix {
			return buf, nil
		}
	}
}

func writeResponse(w io.Writer, resp Response) error {
	if resp.Error != nil {
		resp.Error = redactedError(resp.Error)
	}
	data, err := json.Marshal(resp)
	if err != nil {
		return err
	}
	data = append(data, '\n')
	_, err = w.Write(data)
	return err
}

// redactedError returns a copy of the error whose message and remediation
// went through the secret and terminal redaction. Handlers may wrap vendor
// or helper output that carries a token; the client never receives it raw.
func redactedError(e *ops.Error) *ops.Error {
	cp := *e
	cp.Message = redact.Line(redact.Secrets(e.Message))
	cp.Remediation = redact.Line(redact.Secrets(e.Remediation))
	return &cp
}
