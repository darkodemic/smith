package client

import (
	"context"
	"errors"
	"os"
	"regexp"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/darkodemic/smith/internal/config"
	"github.com/darkodemic/smith/internal/control"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/remote"
)

// Target names the daemon a session talks to: the local one, through the
// socket the host configuration names, or a registered workstation, through
// its SSH control channel (ADR-0033). For a remote the configuration file of
// this device is not read at all.
type Target struct {
	// Remote is the name of a registered workstation; empty means the
	// daemon of this host.
	Remote string
	// ConfigPath is the host configuration file that names the control
	// socket; empty means DefaultConfigPath. Unused for a remote.
	ConfigPath string
	// RemotesPath is the registry of workstations; empty means
	// RemotesPath(). Unused for the local daemon.
	RemotesPath string
}

// Dialer opens one transport to a daemon. The returned closer ends it; for
// the SSH transport it returns the classified ssh failure, which is more
// useful than a closed-channel error when the host is offline or the key
// was refused.
type Dialer func(ctx context.Context) (*control.Client, func() error, error)

// Session is the control connection of one invocation of a front end: one
// command of the CLI, one action or one poller of the desktop application.
//
// The transport is shared by every scoped copy and is opened on demand: a
// front end releases it before it waits on a person (smithd closes a
// connection that is silent for five minutes, the SSH relay after fifteen),
// and the next call dials again. A call whose request never reached the
// daemon is sent once more on a fresh connection; a call that was sent is
// not repeated, because the daemon may have carried it out (its idempotency
// key is journaled, but not every method is).
//
// A Session may be used from several goroutines; its calls run one after
// another, because the control protocol carries one request at a time.
// Close and Release end the transport under a call that is in flight on
// another goroutine, which then fails with the transport's error; a front
// end that runs a long action next to other calls gives the action a
// session of its own.
type Session struct {
	conn *conn
	key  string
}

// StaleAfter is how long a connection may sit unused before the next call
// dials a new one instead of trusting it: smithd closes a connection that
// is silent for five minutes, and a request written into a closed socket
// is answered by an end of file, not a refusal that could be retried.
const StaleAfter = 4 * time.Minute

// conn is the one transport behind a session and its scoped copies.
type conn struct {
	mu   sync.Mutex
	dial Dialer
	c    *control.Client
	// lastUsed is when the last call on c finished; the zero value means
	// the connection was never used.
	lastUsed time.Time
	// inflight counts the calls running on c. A connection with a call in
	// flight is in use, however long ago the last call finished: a long
	// call (an image refresh runs for half an hour) must not be closed as
	// stale by another goroutine's next call.
	inflight int
	now      func() time.Time
	closer   func() error
}

// Open returns a session for the target with its transport already dialed,
// so that a missing socket or an unreachable host is reported before the
// caller does anything else.
func Open(ctx context.Context, t Target) (*Session, error) {
	dial, err := t.Dialer()
	if err != nil {
		return nil, err
	}
	s := NewSession(dial)
	c, err := s.conn.acquire(ctx)
	if err != nil {
		return nil, err
	}
	s.conn.release(c)
	return s, nil
}

// NewSession returns a session over dial with a fresh idempotency key. The
// first call dials.
func NewSession(dial Dialer) *Session {
	return &Session{conn: &conn{dial: dial}, key: uuid.NewString()}
}

// Dialer returns the dialer of the target. It reads the configuration (or
// the registry of workstations) once; an unreadable one is reported here.
func (t Target) Dialer() (Dialer, error) {
	if t.Remote != "" {
		return t.remoteDialer()
	}
	return t.localDialer()
}

func (t Target) localDialer() (Dialer, error) {
	configPath := t.ConfigPath
	if configPath == "" {
		configPath = DefaultConfigPath()
	}
	cfg, err := config.Load(configPath)
	if err != nil {
		return nil, err
	}
	path := control.SocketPath(cfg.Runtime.ControlEndpoint)
	return func(ctx context.Context) (*control.Client, func() error, error) {
		if _, err := os.Stat(path); err != nil {
			return nil, nil, ops.New(ops.CategoryPrecondition, "smithd control socket not found at "+path).
				WithRemediation("start smithd (systemctl start smithd) or check runtime.control_endpoint in " + configPath)
		}
		c, err := control.Dial(ctx, path)
		if err != nil {
			return nil, nil, err
		}
		return c, c.Close, nil
	}, nil
}

func (t Target) remoteDialer() (Dialer, error) {
	path := t.RemotesPath
	if path == "" {
		path = RemotesPath()
	}
	reg, err := remote.Load(path)
	if err != nil {
		return nil, err
	}
	r, err := reg.Get(t.Remote)
	if err != nil {
		return nil, err
	}
	return func(ctx context.Context) (*control.Client, func() error, error) {
		conn, err := remote.Transport{Remote: r}.Dial(ctx)
		if err != nil {
			return nil, nil, err
		}
		return conn.Client, conn.Close, nil
	}, nil
}

// acquire returns the open transport with one more call counted on it,
// dialing when there is none or when the one there is has been idle for
// longer than the daemon tolerates. The caller hands it back with done.
//
// The dial runs without the lock, so that a slow SSH dial does not hold up
// Close, Release or the calls of other goroutines on a transport that is
// already there; when two goroutines dial at once, the first transport
// stays and the second is closed.
func (cc *conn) acquire(ctx context.Context) (*control.Client, error) {
	cc.mu.Lock()
	if cc.c != nil && cc.inflight == 0 && !cc.lastUsed.IsZero() && cc.clock().Sub(cc.lastUsed) > StaleAfter {
		_ = cc.dropLocked(nil)
	}
	if cc.c != nil {
		cc.inflight++
		c := cc.c
		cc.mu.Unlock()
		return c, nil
	}
	cc.mu.Unlock()

	// The transport outlives the call that happened to dial it: the SSH
	// transport ties the life of its ssh process to the context it was
	// dialed with, and a call's context ends with the call. A session whose
	// calls each have their own deadline (a poller) would otherwise lose
	// its connection after every call. The transport gets a context of its
	// own, which keeps the caller's values and ends when the transport is
	// closed.
	tctx, end := context.WithCancel(context.WithoutCancel(ctx))
	c, dialed, err := cc.dial(tctx)
	if err != nil {
		end()
		return nil, err
	}
	closer := func() error {
		defer end()
		if dialed == nil {
			return nil
		}
		return dialed()
	}
	cc.mu.Lock()
	defer cc.mu.Unlock()
	if cc.c != nil {
		// Another goroutine dialed meanwhile; one transport is enough.
		_ = closer()
		cc.inflight++
		return cc.c, nil
	}
	cc.c, cc.closer, cc.inflight = c, closer, 1
	return c, nil
}

func (cc *conn) clock() time.Time {
	if cc.now != nil {
		return cc.now()
	}
	return time.Now()
}

// release hands back a transport that was acquired but not called on.
func (cc *conn) release(c *control.Client) {
	cc.mu.Lock()
	defer cc.mu.Unlock()
	if cc.c == c {
		cc.inflight--
	}
}

// done records that a call on c just finished.
func (cc *conn) done(c *control.Client) {
	cc.mu.Lock()
	defer cc.mu.Unlock()
	if cc.c == c {
		cc.inflight--
		cc.lastUsed = cc.clock()
	}
}

// drop closes the transport and forgets it, so that the next call dials
// again. It returns what the closer reported; closing twice is harmless.
func (cc *conn) drop() error {
	cc.mu.Lock()
	defer cc.mu.Unlock()
	return cc.dropLocked(nil)
}

// dropIf drops the transport only when it still is c: a call that failed on
// a transport another goroutine already replaced must not close the new one.
func (cc *conn) dropIf(c *control.Client) error {
	cc.mu.Lock()
	defer cc.mu.Unlock()
	return cc.dropLocked(c)
}

func (cc *conn) dropLocked(only *control.Client) error {
	if cc.c == nil || (only != nil && cc.c != only) {
		return nil
	}
	closer := cc.closer
	cc.c, cc.closer, cc.lastUsed, cc.inflight = nil, nil, time.Time{}, 0
	if closer == nil {
		return nil
	}
	return closer()
}

// Close ends the transport for good at the end of the invocation.
func (s *Session) Close() { _ = s.conn.drop() }

// Release closes the transport before the front end waits on a person; the
// next call opens a new one. A connection held open across a question dies
// at the daemon's idle limit, and the call after the answer with it.
func (s *Session) Release() { _ = s.conn.drop() }

// Scoped returns a session on the same connection whose idempotency keys
// also carry scope. The daemon replays the recorded outcome of a repeated
// key, and refuses one reused on another sandbox, so an invocation that
// runs the same method on several sandboxes (`smith prune`) needs one scope
// per sandbox. Every copy shares the transport; closing any of them closes
// it.
func (s *Session) Scoped(scope string) *Session {
	return &Session{conn: s.conn, key: s.key + ":" + scope}
}

// Call performs one request. The idempotency key is the session's key and
// the method, so a method repeated within one session is the same request
// to the daemon. Progress messages go to progress, which may be nil. When
// the transport itself dies underneath the call, the transport's own
// diagnosis (host offline, key refused, wrong host key) wins; an error the
// daemon returned is reported as is. A request the transport refused to
// carry is sent once more over a new connection.
func (s *Session) Call(ctx context.Context, method string, params, result any, progress func(control.Progress), timeout time.Duration) error {
	opts := &control.CallOptions{IdempotencyKey: s.key + ":" + method, OnProgress: progress, Timeout: timeout}
	for attempt := 0; ; attempt++ {
		c, err := s.conn.acquire(ctx)
		if err != nil {
			return err
		}
		// The transport has a life of its own (acquire), so the end of this
		// call's context has to be carried to it by hand: without this a
		// cancelled call over SSH would wait for ssh to end by itself,
		// where it used to be killed with the context.
		stop := context.AfterFunc(ctx, func() { _ = s.conn.dropIf(c) })
		err = c.Call(ctx, method, params, result, opts)
		stop()
		s.conn.done(c)
		if err == nil || !errors.Is(err, control.ErrTransport) {
			// A daemon that does not know the method is almost always an
			// older build still installed on the host: the two ship together,
			// and the sandbox rename (ADR-0015) moved every method name at
			// once.
			if e := SkewError(method, err); e != nil {
				return e
			}
			return err
		}
		if terr := s.conn.dropIf(c); terr != nil {
			return terr
		}
		if attempt == 0 && errors.Is(err, control.ErrNotSent) && ctx.Err() == nil {
			continue
		}
		return err
	}
}

// CodeDaemonOlder marks the errors of SkewError, so a command with a
// fallback for an older daemon tells them apart without parsing a message.
const CodeDaemonOlder = "DAEMON_OLDER"

// unknownParam is the whole message of control.Call.Params for a field
// the daemon's parameters do not have.
var unknownParam = regexp.MustCompile(`^invalid parameters for ([a-z0-9._-]+): json: unknown field "([a-z0-9_]+)"$`)

// SkewError turns the daemon's "unknown method", and its refusal of a
// parameter it does not know, into a version-skew error, or returns nil
// when the error is something else. Only the daemon's own wording, whole
// and of its category, counts: a refusal that quotes text a sandbox chose
// (a path, a name) can contain the same words.
func SkewError(method string, err error) error {
	var e *ops.Error
	if err == nil || !errors.As(err, &e) {
		return nil
	}
	// The daemon's own refusal stays its answer in the words given here.
	answer := func(e *ops.Error) error {
		if ops.IsAnswer(err) {
			return e.AsAnswer()
		}
		return e
	}
	switch {
	case e.Category == ops.CategoryInvalidInput:
		m := unknownParam.FindStringSubmatch(e.Message)
		if m == nil || m[1] != method {
			return nil
		}
		return answer(ops.Newf(ops.CategoryPrecondition, "the running smithd does not know the parameter %s of %s", m[2], method).
			WithCode(CodeDaemonOlder).
			WithRemediation("the installed daemon is older than this smith; run `sudo smith install --apply` to install the matching pair, then retry"))
	case e.Category == ops.CategoryNotFound && e.Message == "unknown method "+method:
		return answer(ops.Newf(ops.CategoryPrecondition, "the running smithd does not know %s", method).
			WithCode(CodeDaemonOlder).
			WithRemediation("the installed daemon is older than this smith; run `sudo smith install --apply` to install the matching pair, then retry"))
	}
	return nil
}
