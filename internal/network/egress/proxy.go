package egress

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/redact"
)

// Resolver is satisfied by *net.Resolver and by test stubs.
type Resolver interface {
	LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error)
}

// Dialer is satisfied by *net.Dialer and by test stubs.
type Dialer interface {
	DialContext(ctx context.Context, network, address string) (net.Conn, error)
}

// Options configure a Server. Zero values take the documented defaults.
type Options struct {
	// ListenAddr must be a loopback address with a port, for example
	// "127.0.0.1:3128" or "[::1]:3128".
	ListenAddr string
	// Allowlist is used when AllowlistPath is empty; otherwise the path is
	// loaded at start and on Reload.
	Allowlist     *Allowlist
	AllowlistPath string
	// Tokens is the per-sandbox token store; it is reloaded periodically
	// and, bounded, on a lookup miss (TokenStore.LookupPolicyOrReload).
	Tokens              *TokenStore
	TokenReloadInterval time.Duration
	Audit               *Audit
	Logger              *slog.Logger
	Resolver            Resolver
	Dialer              Dialer
	ExtraDeny           []netip.Prefix
	// TelemetrySocket is smithd's OpenTelemetry receiver; tunnels and plain
	// HTTP requests for TelemetryHost go there. Empty refuses them.
	TelemetrySocket string
	// GatewaySocket is smithd's MCP gateway; plain HTTP requests for
	// GatewayHost go there instead of the internet. Empty refuses them.
	GatewaySocket string

	MaxConns           int
	MaxConnsPerSandbox int
	// MaxPreauthConns bounds the connections that have not yet presented
	// a valid token. Every sandbox arrives from the same loopback address,
	// so before the token the proxy cannot tell them apart; a separate,
	// smaller budget keeps one sandbox's half-open connections from
	// starving the authenticated tunnels of the others.
	MaxPreauthConns int
	HeaderTimeout   time.Duration
	ResolveTimeout  time.Duration
	DialTimeout     time.Duration
	IdleTimeout     time.Duration
	// LocalNetworks reads the host's own addresses and on-link prefixes,
	// which no sandbox may reach whatever the allowlist says (see
	// LocalNetworks). Nil means HostNetworks; tests inject a fixed set.
	LocalNetworks func() (LocalNetworks, error)

	// ForTestsAllowLoopback permits loopback destinations so that tests can
	// tunnel to a local fixture. Production binaries must never set it.
	ForTestsAllowLoopback bool
}

// Defaults.
const (
	DefaultMaxConns           = 512
	DefaultMaxConnsPerSandbox = 64
	DefaultMaxPreauthConns    = 64
	// A CONNECT head is a few hundred bytes from a process on the same
	// host; three seconds is generous, and anything slower is a client
	// holding a slot it has not earned.
	DefaultHeaderTimeout = 3 * time.Second
	// LocalNetworksRefresh is how often the proxy re-reads the host's
	// interfaces, so that a new address (a VPN coming up) is denied soon.
	LocalNetworksRefresh = time.Minute
	// maxRejecters bounds the goroutines that answer 503 to clients over
	// the connection limit; past that the connection is just closed.
	maxRejecters          = 32
	DefaultResolveTimeout = 5 * time.Second
	DefaultDialTimeout    = 10 * time.Second
	DefaultIdleTimeout    = 5 * time.Minute
	DefaultTokenReload    = 5 * time.Second
)

// Server is the allowlist proxy: CONNECT tunnels and plain HTTP forwards,
// both under the same host and port decision.
type Server struct {
	opts      Options
	allow     atomic.Pointer[Allowlist]
	resolver  Resolver
	dialer    Dialer
	logger    *slog.Logger
	audit     *Audit
	sem       chan struct{}
	preauth   chan struct{}
	rejecters chan struct{}
	mu        sync.Mutex
	perSess   map[string]int
	conns     map[net.Conn]struct{}
	listener  net.Listener
	addr      atomic.Pointer[net.TCPAddr]
	active    atomic.Int64
	closeOnce sync.Once
	local     atomic.Pointer[LocalNetworks]
}

// NewServer validates options and prepares a server. It does not listen.
func NewServer(opts Options) (*Server, error) {
	if err := validateListenAddr(opts.ListenAddr); err != nil {
		return nil, err
	}
	if opts.Allowlist == nil && opts.AllowlistPath == "" {
		return nil, ops.New(ops.CategoryInvalidInput, "an allowlist or allowlist path is required")
	}
	if opts.Tokens == nil {
		return nil, ops.New(ops.CategoryInvalidInput, "a token store is required")
	}
	if opts.MaxConns <= 0 {
		opts.MaxConns = DefaultMaxConns
	}
	if opts.MaxConnsPerSandbox <= 0 {
		opts.MaxConnsPerSandbox = DefaultMaxConnsPerSandbox
	}
	if opts.MaxPreauthConns <= 0 {
		opts.MaxPreauthConns = DefaultMaxPreauthConns
	}
	if opts.LocalNetworks == nil {
		opts.LocalNetworks = HostNetworks
	}
	if opts.HeaderTimeout <= 0 {
		opts.HeaderTimeout = DefaultHeaderTimeout
	}
	if opts.ResolveTimeout <= 0 {
		opts.ResolveTimeout = DefaultResolveTimeout
	}
	if opts.DialTimeout <= 0 {
		opts.DialTimeout = DefaultDialTimeout
	}
	if opts.IdleTimeout <= 0 {
		opts.IdleTimeout = DefaultIdleTimeout
	}
	if opts.TokenReloadInterval <= 0 {
		opts.TokenReloadInterval = DefaultTokenReload
	}
	s := &Server{
		opts:      opts,
		resolver:  opts.Resolver,
		dialer:    opts.Dialer,
		logger:    opts.Logger,
		audit:     opts.Audit,
		sem:       make(chan struct{}, opts.MaxConns),
		preauth:   make(chan struct{}, opts.MaxPreauthConns),
		rejecters: make(chan struct{}, maxRejecters),
		perSess:   map[string]int{},
		conns:     map[net.Conn]struct{}{},
	}
	s.local.Store(&LocalNetworks{})
	if s.resolver == nil {
		s.resolver = net.DefaultResolver
	}
	if s.dialer == nil {
		s.dialer = &net.Dialer{Timeout: opts.DialTimeout}
	}
	if s.logger == nil {
		s.logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	if s.audit == nil {
		s.audit = NewAudit(io.Discard)
	}
	if opts.Allowlist != nil {
		s.allow.Store(opts.Allowlist)
	}
	if opts.AllowlistPath != "" {
		if err := s.reloadAllowlist(); err != nil {
			return nil, err
		}
	}
	return s, nil
}

func validateListenAddr(addr string) error {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return ops.Newf(ops.CategoryInvalidInput, "listen address %q must be host:port", addr)
	}
	ip, err := netip.ParseAddr(host)
	if err != nil || !ip.IsLoopback() {
		return ops.Newf(ops.CategoryInvalidInput, "listen address %q must bind a loopback address (127.0.0.1 or ::1)", addr).
			WithRemediation("the proxy is reachable only from this host; the firewall rule keys on the runtime UID")
	}
	if p, err := strconv.Atoi(port); err != nil || p < 0 || p > 65535 {
		return ops.Newf(ops.CategoryInvalidInput, "listen address %q has an invalid port", addr)
	}
	return nil
}

// Reload re-reads the allowlist (when a path is configured) and the token
// directory. On failure the previous policy stays in effect.
func (s *Server) Reload() error {
	var errs []error
	if s.opts.AllowlistPath != "" {
		if err := s.reloadAllowlist(); err != nil {
			errs = append(errs, err)
		}
	}
	res, err := s.opts.Tokens.Reload()
	if err != nil {
		errs = append(errs, err)
	} else {
		for _, sk := range res.Skipped {
			s.logger.Warn("token file skipped", "why", redact.Line(sk))
		}
		s.logger.Info("tokens reloaded", "loaded", res.Loaded, "skipped", len(res.Skipped))
	}
	return errors.Join(errs...)
}

func (s *Server) reloadAllowlist() error {
	al, err := LoadAllowlist(s.opts.AllowlistPath)
	if err != nil {
		return err
	}
	s.allow.Store(al)
	s.logger.Info("allowlist loaded", "entries", al.Len(), "path", s.opts.AllowlistPath)
	return nil
}

// Addr returns the bound address once Serve has started.
func (s *Server) Addr() *net.TCPAddr { return s.addr.Load() }

// ListenAndServe binds the configured address and serves until ctx is done.
func (s *Server) ListenAndServe(ctx context.Context) error {
	lc := net.ListenConfig{}
	ln, err := lc.Listen(ctx, "tcp", s.opts.ListenAddr)
	if err != nil {
		return ops.Wrap(ops.CategoryBackend, err, "cannot bind "+s.opts.ListenAddr)
	}
	return s.Serve(ctx, ln)
}

// Serve accepts connections on ln until ctx is done or the listener fails.
// When ctx ends, the listener and every active tunnel are closed.
func (s *Server) Serve(ctx context.Context, ln net.Listener) error {
	if tcp, ok := ln.Addr().(*net.TCPAddr); ok {
		s.addr.Store(tcp)
	}
	s.listener = ln
	if _, err := s.opts.Tokens.Reload(); err != nil {
		s.logger.Warn("initial token load failed", "error", redact.Secrets(err.Error()))
	}
	s.refreshLocalNetworks()
	go s.reloadLoop(ctx)
	go func() {
		<-ctx.Done()
		s.shutdown()
	}()
	var wg sync.WaitGroup
	defer wg.Wait()
	backoff := time.Duration(0)
	for {
		conn, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			// Out of descriptors (a flood of connections from one sandbox)
			// or another transient condition: wait a little and keep
			// serving, as net/http does. Ending Serve here would leave the
			// listener's backlog hanging and, after the tunnels drained,
			// restart the proxy under every sandbox at once.
			var ne net.Error
			if errors.As(err, &ne) && (ne.Timeout() || isTemporaryAccept(err)) {
				backoff = nextAcceptBackoff(backoff)
				s.logger.Warn("accept failed; retrying", "error", err.Error(), "after", backoff.String())
				time.Sleep(backoff)
				continue
			}
			// A fatal listener error: close what is open so the process
			// exits now, not after the longest tunnel has gone idle.
			s.shutdown()
			return ops.Wrap(ops.CategoryBackend, err, "accept failed")
		}
		backoff = 0
		select {
		case s.sem <- struct{}{}:
			wg.Add(1)
			go func() {
				defer wg.Done()
				defer func() { <-s.sem }()
				s.handle(ctx, conn)
			}()
		default:
			select {
			case s.rejecters <- struct{}{}:
				wg.Add(1)
				go func() {
					defer wg.Done()
					defer func() { <-s.rejecters }()
					s.rejectBusy(conn)
				}()
			default:
				_ = conn.Close()
			}
		}
	}
}

// isTemporaryAccept reports whether an accept error is worth retrying: the
// descriptor limits and the conditions net.Error marks as temporary.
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

// refreshLocalNetworks re-reads the host's addresses; a failure keeps the
// previous set, and the very first failure keeps the empty one, which the
// fixed deny ranges then back.
func (s *Server) refreshLocalNetworks() {
	nets, err := s.opts.LocalNetworks()
	if err != nil {
		s.logger.Warn("host networks could not be read; local-network denial unchanged", "error", err.Error())
		return
	}
	s.local.Store(&nets)
}

func (s *Server) shutdown() {
	s.closeOnce.Do(func() {
		if s.listener != nil {
			_ = s.listener.Close()
		}
		s.mu.Lock()
		for c := range s.conns {
			_ = c.Close()
		}
		s.mu.Unlock()
	})
}

func (s *Server) reloadLoop(ctx context.Context) {
	t := time.NewTicker(s.opts.TokenReloadInterval)
	defer t.Stop()
	nets := time.NewTicker(LocalNetworksRefresh)
	defer nets.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if _, err := s.opts.Tokens.Reload(); err != nil {
				s.logger.Warn("token reload failed", "error", redact.Secrets(err.Error()))
			}
		case <-nets.C:
			s.refreshLocalNetworks()
		}
	}
}

func (s *Server) track(c net.Conn) {
	s.mu.Lock()
	s.conns[c] = struct{}{}
	s.mu.Unlock()
	s.active.Add(1)
}

func (s *Server) untrack(c net.Conn) {
	s.mu.Lock()
	delete(s.conns, c)
	s.mu.Unlock()
	s.active.Add(-1)
}

// ActiveConnections reports the number of client connections being served.
func (s *Server) ActiveConnections() int64 { return s.active.Load() }

func (s *Server) rejectBusy(conn net.Conn) {
	defer func() { _ = conn.Close() }()
	_ = conn.SetDeadline(time.Now().Add(2 * time.Second))
	writeResponse(conn, 503, "Service Unavailable", nil, "proxy connection limit reached\n")
	s.audit.Log(Record{Event: "request", Client: conn.RemoteAddr().String(), Decision: "deny", Reason: "server_limit"})
}

// handle serves one client connection end to end.
func (s *Server) handle(ctx context.Context, conn net.Conn) {
	s.track(conn)
	defer s.untrack(conn)
	defer func() { _ = conn.Close() }()
	start := time.Now()
	client := conn.RemoteAddr().String()
	rec := Record{Event: "request", Client: client, Decision: "deny"}
	deny := func(status int, statusText, reason, detail string) {
		rec.Reason, rec.Detail = reason, detail
		rec.DurationMS = time.Since(start).Milliseconds()
		var hdr []string
		if status == 407 {
			hdr = []string{`Proxy-Authenticate: Basic realm="smith-egress"`}
		}
		writeResponse(conn, status, statusText, hdr, reason+"\n")
		s.audit.Log(rec)
	}

	// Until the token is checked this connection competes only with the
	// other unauthenticated ones, never with the authenticated tunnels.
	select {
	case s.preauth <- struct{}{}:
	default:
		deny(503, "Service Unavailable", "preauth_limit", "")
		return
	}
	preauthHeld := true
	releasePreauth := func() {
		if preauthHeld {
			preauthHeld = false
			<-s.preauth
		}
	}
	defer releasePreauth()

	_ = conn.SetDeadline(time.Now().Add(s.opts.HeaderTimeout))
	br := newReader(conn)
	req, err := ReadRequest(br)
	if err != nil {
		var pe *ParseError
		if errors.As(err, &pe) {
			text := "Bad Request"
			if pe.Status == 431 {
				text = "Request Header Fields Too Large"
			}
			deny(pe.Status, text, pe.Reason, pe.Msg)
			return
		}
		rec.Reason = "read_failed"
		rec.DurationMS = time.Since(start).Milliseconds()
		s.audit.Log(rec)
		return
	}
	var host string
	var port int
	var fwd *forwardRequest
	switch req.Method {
	case "CONNECT":
		var err error
		host, port, err = ParseAuthority(req.Target)
		if err != nil {
			var pe *ParseError
			if errors.As(err, &pe) {
				deny(pe.Status, "Bad Request", pe.Reason, pe.Msg)
				return
			}
			deny(400, "Bad Request", "malformed_authority", "")
			return
		}
	default:
		// Anything that is not CONNECT is an absolute-form http:// request
		// or a refusal (forward.go). The destination goes through exactly
		// the same decision as a CONNECT target, so a port the policy lists
		// is usable both ways; there is no separate switch, the port is the
		// decision (ADR-0006 addendum).
		var pe *ParseError
		fwd, pe = parseForward(req)
		if pe != nil {
			// The target of a refused forward may carry what we refuse it
			// for: credentials in the URL, a token in the query. Only the
			// scheme and host go into the audit record.
			rec.Host = refusedTargetForAudit(req.Target)
			text := "Bad Request"
			if pe.Status == 405 {
				text = "Method Not Allowed"
			}
			deny(pe.Status, text, pe.Reason, pe.Msg)
			return
		}
		host, port = fwd.host, fwd.port
		rec.Detail = fwd.auditDetail()
	}
	rec.Host, rec.Port = host, port

	authValue, _ := req.Get("Proxy-Authorization")
	token, ok := ParseBasicProxyAuth(authValue)
	if !ok {
		deny(407, "Proxy Authentication Required", "auth_required", "")
		return
	}
	policy, ok := s.opts.Tokens.LookupPolicyOrReload(token)
	if !ok {
		deny(407, "Proxy Authentication Required", "auth_invalid", "")
		return
	}
	releasePreauth()
	sandbox := policy.Sandbox
	rec.Sandbox = sandbox
	if !s.acquireSandbox(sandbox) {
		deny(429, "Too Many Requests", "sandbox_limit", "")
		return
	}
	defer s.releaseSandbox(sandbox)

	var upstream net.Conn
	var head, preamble []byte
	if strings.EqualFold(host, TelemetryHost) {
		var ok bool
		if upstream, ok = s.dialTelemetry(ctx, port, deny); !ok {
			return
		}
		preamble = TelemetryPreamble(sandbox)
		if fwd != nil {
			head = fwd.head(sandbox)
			rec.Detail = "telemetry " + strings.TrimPrefix(rec.Detail, "http ")
		} else {
			rec.Detail = "telemetry"
		}
	} else if smithdHost(host) {
		var ok bool
		if upstream, ok = s.dialGateway(ctx, fwd, host, port, deny); !ok {
			return
		}
		head = fwd.gatewayHead(sandbox)
		what := "gateway "
		if strings.EqualFold(host, EventsHost) {
			what = "events "
		}
		rec.Detail = what + strings.TrimPrefix(rec.Detail, "http ")
	} else {
		var ok bool
		if upstream, ok = s.dialOrigin(ctx, host, port, policy, &rec, deny); !ok {
			return
		}
		if fwd != nil {
			head = fwd.upstreamHead()
		}
	}
	defer func() { _ = upstream.Close() }()

	_ = conn.SetDeadline(time.Time{})
	if preamble != nil {
		if _, err := upstream.Write(preamble); err != nil {
			deny(502, "Bad Gateway", "telemetry_unavailable", err.Error())
			return
		}
	}
	if fwd != nil {
		// The head goes upstream re-serialised: origin-form target, the
		// proxy's own headers dropped, Connection: close so that one client
		// connection carries exactly one exchange and the response ends the
		// relay. Whatever follows the head (the body) is relayed as is.
		if _, err := upstream.Write(head); err != nil {
			deny(502, "Bad Gateway", "upstream_gone", err.Error())
			return
		}
	} else if _, err := io.WriteString(conn, "HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil {
		rec.Reason = "client_gone"
		rec.DurationMS = time.Since(start).Milliseconds()
		s.audit.Log(rec)
		return
	}
	rec.Decision = "allow"
	rec.Reason = ""
	rec.DurationMS = time.Since(start).Milliseconds()
	s.audit.Log(rec)

	// A client may send bytes right behind the head without waiting for
	// the proxy: tunnel data (typically the TLS ClientHello) behind a
	// CONNECT, the body behind a forwarded request. They sit in the request
	// reader's buffer and must reach the upstream first.
	var early int64
	reason := ""
	if n := br.Buffered(); n > 0 {
		pending, _ := br.Peek(n)
		if _, err := upstream.Write(pending); err != nil {
			// The upstream closed before taking them. An origin that
			// answers from the head alone and closes (the gateway's 403
			// for a token it does not know, a 413) does exactly this, and
			// its answer is already in flight: the relay below still
			// carries it to the client instead of ending the exchange
			// with nothing (T-0016).
			reason = "upstream_gone"
		} else {
			early = int64(n)
		}
	}
	in, out := splice(conn, upstream, s.opts.IdleTimeout)
	out += early
	s.audit.Log(Record{Event: "close", Client: client, Sandbox: sandbox, Host: host, Port: port,
		Decision: "allow", Reason: reason, BytesIn: in, BytesOut: out, DurationMS: time.Since(start).Milliseconds()})
}

// denyFunc answers a refused request and audits it.
type denyFunc func(status int, statusText, reason, detail string)

// dialGateway connects a plain HTTP request for one of smithd's names
// (GatewayHost, EventsHost) to the gateway's socket. It speaks plain HTTP on
// port 80 only: an agent reaches the MCP gateway at
// http://mcp.smith.internal/NAME and the event endpoint at
// http://events.smith.internal/..., and nothing about them is worth a TLS
// tunnel that would end on this host anyway.
func (s *Server) dialGateway(ctx context.Context, fwd *forwardRequest, host string, port int, deny denyFunc) (net.Conn, bool) {
	switch {
	case fwd == nil:
		deny(403, "Forbidden", "gateway_plain_http", strings.ToLower(host)+" is reached with plain http://, not CONNECT")
		return nil, false
	case port != 80:
		deny(403, "Forbidden", "gateway_port", strings.ToLower(host)+" listens on port 80 only")
		return nil, false
	case s.opts.GatewaySocket == "":
		deny(503, "Service Unavailable", "gateway_unavailable", "")
		return nil, false
	}
	dctx, cancel := context.WithTimeout(ctx, s.opts.DialTimeout)
	defer cancel()
	conn, err := (&net.Dialer{}).DialContext(dctx, "unix", s.opts.GatewaySocket)
	if err != nil {
		deny(502, "Bad Gateway", "gateway_unavailable", err.Error())
		return nil, false
	}
	return conn, true
}

// dialTelemetry connects a tunnel or a plain HTTP request for TelemetryHost
// to smithd's OpenTelemetry receiver, on TelemetryPort only.
func (s *Server) dialTelemetry(ctx context.Context, port int, deny denyFunc) (net.Conn, bool) {
	switch {
	case port != TelemetryPort:
		deny(403, "Forbidden", "telemetry_port", TelemetryHost+" listens on port "+strconv.Itoa(TelemetryPort)+" only")
		return nil, false
	case s.opts.TelemetrySocket == "":
		deny(503, "Service Unavailable", "telemetry_unavailable", "")
		return nil, false
	}
	dctx, cancel := context.WithTimeout(ctx, s.opts.DialTimeout)
	defer cancel()
	conn, err := (&net.Dialer{}).DialContext(dctx, "unix", s.opts.TelemetrySocket)
	if err != nil {
		deny(502, "Bad Gateway", "telemetry_unavailable", err.Error())
		return nil, false
	}
	return conn, true
}

// dialOrigin applies the destination policy to an internet host and dials
// one of its checked addresses.
func (s *Server) dialOrigin(ctx context.Context, host string, port int, policy TokenPolicy, rec *Record, deny denyFunc) (net.Conn, bool) {
	if _, err := netip.ParseAddr(strings.Trim(host, "[]")); err == nil {
		deny(403, "Forbidden", "ip_literal", "destinations must be allowlisted hostnames")
		return nil, false
	}
	al := s.allow.Load()
	if al == nil {
		deny(403, "Forbidden", "no_allowlist", "")
		return nil, false
	}
	entry, ok := al.Allows(host, port)
	if !ok {
		// A sandbox in the public mode may reach any host that resolves to
		// public addresses, on the ports its policy lists. The address
		// check below still applies with AllowPrivate false, so the mode
		// opens the internet and never the host or the LAN.
		if !policy.AllowsPublic(port) {
			deny(403, "Forbidden", "not_allowlisted", "")
			return nil, false
		}
		entry = Entry{Host: host, Ports: []int{port}, Description: "public egress mode"}
		if rec.Detail == "" {
			rec.Detail = "public"
		} else {
			rec.Detail += " (public)"
		}
	}

	rctx, cancel := context.WithTimeout(ctx, s.opts.ResolveTimeout)
	addrs, err := s.resolver.LookupNetIP(rctx, "ip", host)
	cancel()
	if err != nil {
		deny(502, "Bad Gateway", "resolve_failed", err.Error())
		return nil, false
	}
	if len(addrs) == 0 {
		deny(502, "Bad Gateway", "resolve_empty", "")
		return nil, false
	}
	checked := make([]netip.Addr, 0, len(addrs))
	local := s.local.Load()
	for _, a := range addrs {
		if reason, denied := CheckAddrPolicy(a, s.opts.ExtraDeny, s.opts.ForTestsAllowLoopback, entry.AllowPrivate); denied {
			deny(403, "Forbidden", "denied_address", reason+": "+a.Unmap().String())
			return nil, false
		}
		// The host's own addresses and the networks it sits on are local
		// whatever their numbering; a public-mode sandbox may reach the
		// internet, never the workstation or its neighbours.
		if local != nil && (!s.opts.ForTestsAllowLoopback || !a.Unmap().IsLoopback()) {
			if reason, denied := local.Check(a, entry.AllowPrivate); denied {
				deny(403, "Forbidden", "denied_address", reason+": "+a.Unmap().String())
				return nil, false
			}
		}
		checked = append(checked, a.Unmap())
	}
	// IPv4 first: a host whose IPv6 is configured but black-holed would
	// otherwise spend a full dial timeout per AAAA record before the first
	// A record is tried. The whole loop shares one DialTimeout budget, so a
	// name with many addresses cannot hold the slot for minutes.
	sort.SliceStable(checked, func(i, j int) bool { return checked[i].Is4() && !checked[j].Is4() })
	var upstream net.Conn
	var dialErr error
	loopCtx, loopCancel := context.WithTimeout(ctx, s.opts.DialTimeout)
	defer loopCancel()
	for i, a := range checked {
		remaining := time.Until(deadlineOf(loopCtx))
		if remaining <= 0 {
			break
		}
		// Spread the budget over the addresses left, but give each at
		// least a second so one slow address does not eat the others.
		per := max(remaining/time.Duration(len(checked)-i), time.Second)
		dctx, cancel := context.WithTimeout(loopCtx, min(per, remaining))
		upstream, dialErr = s.dialer.DialContext(dctx, "tcp", net.JoinHostPort(a.String(), strconv.Itoa(port)))
		cancel()
		if dialErr == nil {
			break
		}
	}
	if dialErr == nil && upstream == nil {
		dialErr = context.DeadlineExceeded
	}
	if dialErr != nil {
		var ne net.Error
		if errors.Is(dialErr, context.DeadlineExceeded) || (errors.As(dialErr, &ne) && ne.Timeout()) {
			deny(504, "Gateway Timeout", "dial_timeout", dialErr.Error())
			return nil, false
		}
		deny(502, "Bad Gateway", "dial_failed", dialErr.Error())
		return nil, false
	}
	return upstream, true
}

func (s *Server) acquireSandbox(sandbox string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.perSess[sandbox] >= s.opts.MaxConnsPerSandbox {
		return false
	}
	s.perSess[sandbox]++
	return true
}

func (s *Server) releaseSandbox(sandbox string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.perSess[sandbox] <= 1 {
		delete(s.perSess, sandbox)
		return
	}
	s.perSess[sandbox]--
}

// splice copies bytes in both directions until both sides are done or the
// tunnel has been idle in both directions for idle. It returns bytes moved
// upstream->client (in) and client->upstream (out).
func splice(client, upstream net.Conn, idle time.Duration) (in, out int64) {
	var last atomic.Int64
	last.Store(time.Now().UnixNano())
	var wg sync.WaitGroup
	wg.Add(2)
	var inN, outN atomic.Int64
	go func() {
		defer wg.Done()
		n := copyHalf(client, upstream, idle, &last)
		inN.Store(n)
		closeWrite(client)
	}()
	go func() {
		defer wg.Done()
		n := copyHalf(upstream, client, idle, &last)
		outN.Store(n)
		closeWrite(upstream)
	}()
	wg.Wait()
	return inN.Load(), outN.Load()
}

// copyHalf copies src to dst with a shared idle clock: a read timeout only
// ends the tunnel when neither direction has moved bytes for the idle period.
func copyHalf(dst, src net.Conn, idle time.Duration, last *atomic.Int64) int64 {
	buf := make([]byte, 32*1024)
	var total int64
	for {
		_ = src.SetReadDeadline(time.Now().Add(idle))
		n, err := src.Read(buf)
		if n > 0 {
			last.Store(time.Now().UnixNano())
			_ = dst.SetWriteDeadline(time.Now().Add(idle))
			if _, werr := dst.Write(buf[:n]); werr != nil {
				return total
			}
			total += int64(n)
		}
		if err != nil {
			var ne net.Error
			if errors.As(err, &ne) && ne.Timeout() {
				if time.Since(time.Unix(0, last.Load())) < idle {
					continue
				}
			}
			return total
		}
	}
}

func closeWrite(c net.Conn) {
	if cw, ok := c.(interface{ CloseWrite() error }); ok {
		_ = cw.CloseWrite()
		return
	}
	_ = c.Close()
}

func writeResponse(w io.Writer, status int, text string, extra []string, body string) {
	var b strings.Builder
	fmt.Fprintf(&b, "HTTP/1.1 %d %s\r\n", status, text)
	b.WriteString("Connection: close\r\n")
	b.WriteString("Content-Type: text/plain; charset=utf-8\r\n")
	for _, h := range extra {
		b.WriteString(h)
		b.WriteString("\r\n")
	}
	fmt.Fprintf(&b, "Content-Length: %d\r\n\r\n", len(body))
	b.WriteString(body)
	_, _ = io.WriteString(w, b.String())
}

// deadlineOf returns the context's deadline, or the zero time.
func deadlineOf(ctx context.Context) time.Time {
	if d, ok := ctx.Deadline(); ok {
		return d
	}
	return time.Time{}
}

// refusedTargetForAudit reduces a request target the proxy refused to its
// scheme and host, so that credentials or tokens it may carry never reach
// the audit log; a target that does not parse is recorded by length only.
func refusedTargetForAudit(target string) string {
	u, err := url.Parse(target)
	if err != nil || u.Host == "" {
		return fmt.Sprintf("<unparsed target, %d bytes>", len(target))
	}
	return u.Scheme + "://" + redact.Line(u.Hostname())
}
