package egress

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/darkodemic/smith/internal/ops"
)

// stubResolver returns fixed answers per host.
type stubResolver struct {
	answers map[string][]netip.Addr
	err     error
}

func (r stubResolver) LookupNetIP(_ context.Context, _ string, host string) ([]netip.Addr, error) {
	if r.err != nil {
		return nil, r.err
	}
	a, ok := r.answers[host]
	if !ok {
		return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
	}
	return a, nil
}

// recordingDialer records dialed addresses and delegates to net.Dialer.
type recordingDialer struct {
	mu    sync.Mutex
	addrs []string
	inner net.Dialer
}

func (d *recordingDialer) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	d.mu.Lock()
	d.addrs = append(d.addrs, address)
	d.mu.Unlock()
	return d.inner.DialContext(ctx, network, address)
}

func (d *recordingDialer) dialed() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]string(nil), d.addrs...)
}

type harness struct {
	t        *testing.T
	dir      string
	addr     string
	srv      *Server
	audit    *bytes.Buffer
	auditMu  *sync.Mutex
	dialer   *recordingDialer
	cancel   context.CancelFunc
	fixture  net.Listener
	fixAddr  *net.TCPAddr
	fixtureP int
}

type lockedBuffer struct {
	mu  *sync.Mutex
	buf *bytes.Buffer
}

func (l lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

// echoFixture accepts connections and echoes bytes back, prefixed once with
// a banner so tests can verify both directions.
func echoFixture(t *testing.T) net.Listener {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer func() { _ = c.Close() }()
				_, _ = io.WriteString(c, "BANNER\n")
				_, _ = io.Copy(c, c)
			}(c)
		}
	}()
	return ln
}

func newHarness(t *testing.T, mutate func(*Options)) *harness {
	t.Helper()
	fixture := echoFixture(t)
	fixAddr := fixture.Addr().(*net.TCPAddr)
	dir := t.TempDir()
	writeToken(t, dir, sessA, tokenA, 0o600)
	writeToken(t, dir, sessB, tokenB, 0o600)
	store := NewTokenStore(dir)
	al, err := ParseAllowlist([]byte(fmt.Sprintf("schema_version: 1\nentries:\n  - host: fixture.test\n    ports: [%d]\n  - host: private.test\n    ports: [443]\n  - host: mixed.test\n    ports: [%d]\n", fixAddr.Port, fixAddr.Port)))
	if err != nil {
		t.Fatal(err)
	}
	var auditBuf bytes.Buffer
	var auditMu sync.Mutex
	dialer := &recordingDialer{inner: net.Dialer{Timeout: 2 * time.Second}}
	opts := Options{
		ListenAddr: "127.0.0.1:0",
		Allowlist:  al,
		Tokens:     store,
		Audit:      NewAudit(lockedBuffer{&auditMu, &auditBuf}),
		Resolver: stubResolver{answers: map[string][]netip.Addr{
			"fixture.test": {netip.MustParseAddr("127.0.0.1")},
			"private.test": {netip.MustParseAddr("10.0.0.5")},
			"mixed.test":   {netip.MustParseAddr("127.0.0.1"), netip.MustParseAddr("192.168.0.9")},
		}},
		Dialer:                dialer,
		ForTestsAllowLoopback: true,
		IdleTimeout:           2 * time.Second,
		HeaderTimeout:         2 * time.Second,
		TokenReloadInterval:   time.Hour,
	}
	if mutate != nil {
		mutate(&opts)
	}
	srv, err := NewServer(opts)
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = srv.Serve(ctx, ln)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
		_ = fixture.Close()
	})
	return &harness{t: t, dir: dir, addr: ln.Addr().String(), srv: srv, audit: &auditBuf, auditMu: &auditMu, dialer: dialer, cancel: cancel, fixture: fixture, fixAddr: fixAddr, fixtureP: fixAddr.Port}
}

func (h *harness) dial() net.Conn {
	h.t.Helper()
	c, err := net.DialTimeout("tcp", h.addr, 2*time.Second)
	if err != nil {
		h.t.Fatal(err)
	}
	_ = c.SetDeadline(time.Now().Add(5 * time.Second))
	h.t.Cleanup(func() { _ = c.Close() })
	return c
}

func basicAuth(token string) string {
	return "Basic " + base64.StdEncoding.EncodeToString([]byte("sandbox:"+token))
}

// connect sends a CONNECT and returns the status line.
func (h *harness) connect(c net.Conn, target, auth string) (int, *bufio.Reader) {
	h.t.Helper()
	req := "CONNECT " + target + " HTTP/1.1\r\nHost: " + target + "\r\n"
	if auth != "" {
		req += "Proxy-Authorization: " + auth + "\r\n"
	}
	req += "\r\n"
	if _, err := io.WriteString(c, req); err != nil {
		h.t.Fatal(err)
	}
	br := bufio.NewReader(c)
	line, err := br.ReadString('\n')
	if err != nil {
		h.t.Fatalf("reading status: %v", err)
	}
	var status int
	if _, err := fmt.Sscanf(line, "HTTP/1.1 %d", &status); err != nil {
		h.t.Fatalf("bad status line %q", line)
	}
	// Consume headers up to the blank line.
	for {
		l, err := br.ReadString('\n')
		if err != nil {
			h.t.Fatalf("reading headers: %v", err)
		}
		if l == "\r\n" || l == "\n" {
			break
		}
	}
	return status, br
}

// auditText is the audit log so far, read under the same lock the proxy
// writes through: the close record of a connection lands after the client
// side has gone away, so an unlocked read races with it.
func (h *harness) auditText() string {
	h.auditMu.Lock()
	defer h.auditMu.Unlock()
	return h.audit.String()
}

func (h *harness) records() []Record {
	h.t.Helper()
	h.auditMu.Lock()
	defer h.auditMu.Unlock()
	var out []Record
	dec := json.NewDecoder(bytes.NewReader(h.audit.Bytes()))
	for {
		var r Record
		if err := dec.Decode(&r); err != nil {
			break
		}
		out = append(out, r)
	}
	return out
}

func (h *harness) waitRecords(pred func([]Record) bool) []Record {
	h.t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		recs := h.records()
		if pred(recs) {
			return recs
		}
		time.Sleep(10 * time.Millisecond)
	}
	h.t.Fatalf("audit records did not satisfy predicate: %+v", h.records())
	return nil
}

func TestNewServerValidation(t *testing.T) {
	store := NewTokenStore(t.TempDir())
	al, _ := ParseAllowlist([]byte("schema_version: 1\nentries: []\n"))
	for _, addr := range []string{"0.0.0.0:3128", "192.168.1.1:3128", ":3128", "localhost:3128", "127.0.0.1", "127.0.0.1:70000"} {
		if _, err := NewServer(Options{ListenAddr: addr, Allowlist: al, Tokens: store}); ops.CategoryOf(err) != ops.CategoryInvalidInput {
			t.Errorf("ListenAddr %q: expected invalid_input, got %v", addr, err)
		}
	}
	for _, addr := range []string{"127.0.0.1:3128", "[::1]:3128", "127.0.0.1:0"} {
		if _, err := NewServer(Options{ListenAddr: addr, Allowlist: al, Tokens: store}); err != nil {
			t.Errorf("ListenAddr %q: unexpected %v", addr, err)
		}
	}
	if _, err := NewServer(Options{ListenAddr: "127.0.0.1:0", Tokens: store}); ops.CategoryOf(err) != ops.CategoryInvalidInput {
		t.Errorf("missing allowlist: %v", err)
	}
	if _, err := NewServer(Options{ListenAddr: "127.0.0.1:0", Allowlist: al}); ops.CategoryOf(err) != ops.CategoryInvalidInput {
		t.Errorf("missing tokens: %v", err)
	}
	if _, err := NewServer(Options{ListenAddr: "127.0.0.1:0", AllowlistPath: filepath.Join(t.TempDir(), "x.yaml"), Tokens: store}); ops.CategoryOf(err) != ops.CategoryNotFound {
		t.Errorf("missing allowlist path: %v", err)
	}
}

func TestTunnelEndToEnd(t *testing.T) {
	h := newHarness(t, nil)
	c := h.dial()
	target := fmt.Sprintf("fixture.test:%d", h.fixtureP)
	status, br := h.connect(c, target, basicAuth(tokenA))
	if status != 200 {
		t.Fatalf("status = %d", status)
	}
	banner, err := br.ReadString('\n')
	if err != nil || banner != "BANNER\n" {
		t.Fatalf("banner = %q %v", banner, err)
	}
	payload := strings.Repeat("hello smith egress ", 100)
	if _, err := io.WriteString(c, payload); err != nil {
		t.Fatal(err)
	}
	echo := make([]byte, len(payload))
	if _, err := io.ReadFull(br, echo); err != nil || string(echo) != payload {
		t.Fatalf("echo mismatch: %v", err)
	}
	_ = c.Close()
	recs := h.waitRecords(func(r []Record) bool { return len(r) >= 2 && r[len(r)-1].Event == "close" })
	open, closeRec := recs[0], recs[len(recs)-1]
	if open.Decision != "allow" || open.Sandbox != sessA || open.Host != "fixture.test" || open.Port != h.fixtureP {
		t.Fatalf("open record = %+v", open)
	}
	if closeRec.BytesOut != int64(len(payload)) || closeRec.BytesIn != int64(len(payload)+len("BANNER\n")) {
		t.Fatalf("close record bytes = in %d out %d, want in %d out %d", closeRec.BytesIn, closeRec.BytesOut, len(payload)+7, len(payload))
	}
	if h.dialer.addrs[0] != net.JoinHostPort("127.0.0.1", fmt.Sprint(h.fixtureP)) {
		t.Fatalf("dialed %v, want the checked address", h.dialer.addrs)
	}
	if strings.Contains(h.auditText(), tokenA) {
		t.Fatal("token leaked into audit log")
	}
}

func TestDeniedRequests(t *testing.T) {
	h := newHarness(t, nil)
	fixtureTarget := fmt.Sprintf("fixture.test:%d", h.fixtureP)
	cases := []struct {
		name   string
		target string
		auth   string
		status int
		reason string
	}{
		{"no auth", fixtureTarget, "", 407, "auth_required"},
		{"bad token", fixtureTarget, basicAuth(strings.Repeat("Z", 40)), 407, "auth_invalid"},
		{"wrong user", fixtureTarget, "Basic " + base64.StdEncoding.EncodeToString([]byte("admin:"+tokenA)), 407, "auth_required"},
		{"not allowlisted host", fmt.Sprintf("other.test:%d", h.fixtureP), basicAuth(tokenA), 403, "not_allowlisted"},
		{"not allowlisted port", "fixture.test:22", basicAuth(tokenA), 403, "not_allowlisted"},
		{"ip literal", "127.0.0.1:443", basicAuth(tokenA), 403, "ip_literal"},
		{"ipv6 literal", "[::1]:443", basicAuth(tokenA), 403, "ip_literal"},
		{"private answer", "private.test:443", basicAuth(tokenA), 403, "denied_address"},
		{"any private answer", fmt.Sprintf("mixed.test:%d", h.fixtureP), basicAuth(tokenA), 403, "denied_address"},
		{"bad authority", "fixture.test", basicAuth(tokenA), 400, "malformed_authority"},
	}
	for _, c := range cases {
		before := len(h.records())
		conn := h.dial()
		status, _ := h.connect(conn, c.target, c.auth)
		if status != c.status {
			t.Errorf("%s: status %d, want %d", c.name, status, c.status)
		}
		recs := h.waitRecords(func(r []Record) bool { return len(r) > before })
		last := recs[len(recs)-1]
		if last.Decision != "deny" || last.Reason != c.reason {
			t.Errorf("%s: audit = %+v, want deny/%s", c.name, last, c.reason)
		}
		_ = conn.Close()
	}
	if len(h.dialer.addrs) != 0 {
		t.Fatalf("denied requests must never dial, got %v", h.dialer.addrs)
	}
}

// TestRequestsOutsideTheContractAreRefused: the proxy answers two request
// shapes, a CONNECT tunnel and an absolute-form http:// request, and both go
// through the same host and port decision. Anything else is refused before
// any policy or dial: origin-form and asterisk targets have no host to
// decide on (400), methods outside the forwarded set stay 405. None of it
// needs credentials to be refused.
func TestRequestsOutsideTheContractAreRefused(t *testing.T) {
	h := newHarness(t, nil)
	cases := []struct {
		raw, status, reason string
	}{
		{"POST / HTTP/1.1\r\nHost: x\r\nContent-Length: 3\r\n\r\nabc", "400", "not_absolute_form"},
		{"OPTIONS * HTTP/1.1\r\n\r\n", "400", "not_absolute_form"},
		{"TRACE http://fixture.test/ HTTP/1.1\r\nHost: fixture.test\r\n\r\n", "405", "method_not_allowed"},
	}
	for i, c := range cases {
		conn := h.dial()
		if _, err := io.WriteString(conn, c.raw); err != nil {
			t.Fatal(err)
		}
		line, err := bufio.NewReader(conn).ReadString('\n')
		if err != nil || !strings.HasPrefix(line, "HTTP/1.1 "+c.status+" ") {
			t.Fatalf("raw %q: status %q err %v", c.raw[:8], line, err)
		}
		_ = conn.Close()
		recs := h.waitRecords(func(r []Record) bool { return len(r) >= i+1 })
		if recs[i].Decision != "deny" || recs[i].Reason != c.reason {
			t.Fatalf("raw %q: record = %+v, want deny/%s", c.raw[:8], recs[i], c.reason)
		}
	}
	if len(h.dialer.addrs) != 0 {
		t.Fatalf("refused requests must never dial, got %v", h.dialer.addrs)
	}
}

func TestMalformedRequestGets400(t *testing.T) {
	h := newHarness(t, nil)
	c := h.dial()
	if _, err := io.WriteString(c, "CONNECT "+strings.Repeat("a", 2000)+":443 HTTP/1.1\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	line, err := bufio.NewReader(c).ReadString('\n')
	if err != nil || !strings.HasPrefix(line, "HTTP/1.1 431 ") {
		t.Fatalf("status %q err %v", line, err)
	}
}

func TestResolveFailureIs502(t *testing.T) {
	h := newHarness(t, func(o *Options) { o.Resolver = stubResolver{err: errors.New("dns down")} })
	c := h.dial()
	status, _ := h.connect(c, fmt.Sprintf("fixture.test:%d", h.fixtureP), basicAuth(tokenA))
	if status != 502 {
		t.Fatalf("status = %d", status)
	}
	recs := h.waitRecords(func(r []Record) bool { return len(r) >= 1 })
	if recs[0].Reason != "resolve_failed" || strings.Contains(recs[0].Detail, tokenA) {
		t.Fatalf("record = %+v", recs[0])
	}
}

func TestDialFailureIs502(t *testing.T) {
	h := newHarness(t, nil)
	_ = h.fixture.Close() // nothing listens anymore
	c := h.dial()
	status, _ := h.connect(c, fmt.Sprintf("fixture.test:%d", h.fixtureP), basicAuth(tokenA))
	if status != 502 {
		t.Fatalf("status = %d", status)
	}
}

func TestPerSandboxLimit(t *testing.T) {
	h := newHarness(t, func(o *Options) { o.MaxConnsPerSandbox = 2 })
	target := fmt.Sprintf("fixture.test:%d", h.fixtureP)
	var held []net.Conn
	for i := 0; i < 2; i++ {
		c := h.dial()
		if status, _ := h.connect(c, target, basicAuth(tokenA)); status != 200 {
			t.Fatalf("conn %d status %d", i, status)
		}
		held = append(held, c)
	}
	c := h.dial()
	if status, _ := h.connect(c, target, basicAuth(tokenA)); status != 429 {
		t.Fatalf("third connection status %d, want 429", status)
	}
	// Another sandbox is unaffected.
	c2 := h.dial()
	if status, _ := h.connect(c2, target, basicAuth(tokenB)); status != 200 {
		t.Fatalf("sandbox B status %d", status)
	}
	// Releasing one slot admits a new connection.
	_ = held[0].Close()
	deadline := time.Now().Add(3 * time.Second)
	for {
		c3 := h.dial()
		status, _ := h.connect(c3, target, basicAuth(tokenA))
		if status == 200 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("slot was not released, last status %d", status)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestServerLimitReturns503(t *testing.T) {
	h := newHarness(t, func(o *Options) { o.MaxConns = 1 })
	target := fmt.Sprintf("fixture.test:%d", h.fixtureP)
	first := h.dial()
	if status, _ := h.connect(first, target, basicAuth(tokenA)); status != 200 {
		t.Fatalf("first status %d", status)
	}
	second := h.dial()
	line, err := bufio.NewReader(second).ReadString('\n')
	if err != nil || !strings.HasPrefix(line, "HTTP/1.1 503 ") {
		t.Fatalf("second: %q %v", line, err)
	}
}

func TestShutdownClosesTunnels(t *testing.T) {
	h := newHarness(t, nil)
	c := h.dial()
	status, br := h.connect(c, fmt.Sprintf("fixture.test:%d", h.fixtureP), basicAuth(tokenA))
	if status != 200 {
		t.Fatalf("status %d", status)
	}
	if _, err := br.ReadString('\n'); err != nil {
		t.Fatal(err)
	}
	h.cancel()
	_ = c.SetDeadline(time.Now().Add(3 * time.Second))
	buf := make([]byte, 16)
	if _, err := br.Read(buf); err == nil {
		if _, err = br.Read(buf); err == nil {
			t.Fatal("tunnel should be closed after shutdown")
		}
	}
}

func TestReloadPicksUpAllowlistAndTokens(t *testing.T) {
	dir := t.TempDir()
	allowPath := filepath.Join(dir, "allow.yaml")
	if err := os.WriteFile(allowPath, []byte("schema_version: 1\nentries: []\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	tokDir := filepath.Join(dir, "tokens")
	if err := os.Mkdir(tokDir, 0o700); err != nil {
		t.Fatal(err)
	}
	fixture := echoFixture(t)
	defer func() { _ = fixture.Close() }()
	port := fixture.Addr().(*net.TCPAddr).Port
	store := NewTokenStore(tokDir)
	srv, err := NewServer(Options{
		ListenAddr: "127.0.0.1:0", AllowlistPath: allowPath, Tokens: store,
		Resolver:              stubResolver{answers: map[string][]netip.Addr{"fixture.test": {netip.MustParseAddr("127.0.0.1")}}},
		ForTestsAllowLoopback: true, TokenReloadInterval: time.Hour,
	})
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = srv.Serve(ctx, ln) }()

	connectStatus := func() int {
		c, err := net.Dial("tcp", ln.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = c.Close() }()
		_ = c.SetDeadline(time.Now().Add(3 * time.Second))
		fmt.Fprintf(c, "CONNECT fixture.test:%d HTTP/1.1\r\nProxy-Authorization: %s\r\n\r\n", port, basicAuth(tokenA))
		line, err := bufio.NewReader(c).ReadString('\n')
		if err != nil {
			t.Fatal(err)
		}
		var status int
		_, _ = fmt.Sscanf(line, "HTTP/1.1 %d", &status)
		return status
	}
	if s := connectStatus(); s != 407 {
		t.Fatalf("before tokens: %d", s)
	}
	writeToken(t, tokDir, sessA, tokenA, 0o600)
	if err := os.WriteFile(allowPath, []byte(fmt.Sprintf("schema_version: 1\nentries:\n  - host: fixture.test\n    ports: [%d]\n", port)), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := srv.Reload(); err != nil {
		t.Fatal(err)
	}
	if s := connectStatus(); s != 200 {
		t.Fatalf("after reload: %d", s)
	}
	// A broken allowlist keeps the previous policy.
	if err := os.WriteFile(allowPath, []byte("schema_version: 1\nentries:\n  - host: BAD\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := srv.Reload(); err == nil {
		t.Fatal("reload of a broken allowlist must fail")
	}
	if s := connectStatus(); s != 200 {
		t.Fatalf("previous policy must survive a failed reload: %d", s)
	}
}

func TestAuditRedactsAndSanitizes(t *testing.T) {
	var buf bytes.Buffer
	a := NewAudit(&buf)
	a.Log(Record{Event: "request", Decision: "deny", Reason: "x\x1b[31m", Detail: "token=abcdefghijklmnop sk-abcdefghijklmnopqrstuvwxyz"})
	var r Record
	if err := json.Unmarshal(buf.Bytes(), &r); err != nil {
		t.Fatal(err)
	}
	if r.Reason != "x" || strings.Contains(r.Detail, "abcdefghijklmnop") || r.Time == "" {
		t.Fatalf("record = %+v", r)
	}
}

// TestEarlyTunnelBytesAreForwarded covers clients that send tunnel data in
// the same write as the CONNECT head: the bytes buffered by the request
// reader must reach the upstream instead of being dropped.
func TestEarlyTunnelBytesAreForwarded(t *testing.T) {
	h := newHarness(t, nil)
	c := h.dial()
	target := fmt.Sprintf("fixture.test:%d", h.fixtureP)
	head := "CONNECT " + target + " HTTP/1.1\r\nHost: " + target + "\r\nProxy-Authorization: " + basicAuth(tokenA) + "\r\n\r\n"
	if _, err := io.WriteString(c, head+"EARLY-CLIENT-HELLO"); err != nil {
		t.Fatal(err)
	}
	br := bufio.NewReader(c)
	status, err := br.ReadString('\n')
	if err != nil || !strings.Contains(status, " 200 ") {
		t.Fatalf("status = %q %v", status, err)
	}
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			t.Fatal(err)
		}
		if line == "\r\n" {
			break
		}
	}
	banner, err := br.ReadString('\n')
	if err != nil || banner != "BANNER\n" {
		t.Fatalf("banner = %q %v", banner, err)
	}
	echo := make([]byte, len("EARLY-CLIENT-HELLO"))
	_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, err := io.ReadFull(br, echo); err != nil || string(echo) != "EARLY-CLIENT-HELLO" {
		t.Fatalf("early bytes were not forwarded: %q %v", echo, err)
	}
	_ = c.Close()
	recs := h.waitRecords(func(r []Record) bool { return len(r) >= 2 && r[len(r)-1].Event == "close" })
	if closeRec := recs[len(recs)-1]; closeRec.BytesOut != int64(len("EARLY-CLIENT-HELLO")) {
		t.Fatalf("close record must count the early bytes: %+v", closeRec)
	}
}

// TestPublicModeOpensTheInternetNotTheHost: a sandbox whose token carries
// the public mode reaches a host that is not on the allowlist, on a listed
// port, when it resolves to public addresses; a private answer, an unlisted
// port and an allowlist-mode sandbox are still denied. The audit record of
// an allowed public request says so.
func TestPublicModeOpensTheInternetNotTheHost(t *testing.T) {
	h := newHarness(t, func(o *Options) {
		o.Resolver = stubResolver{answers: map[string][]netip.Addr{
			"fixture.test": {netip.MustParseAddr("127.0.0.1")},
			"other.test":   {netip.MustParseAddr("127.0.0.1")}, // loopback is allowed only through ForTestsAllowLoopback
			"private.test": {netip.MustParseAddr("10.0.0.5")},
		}}
	})
	// Sandbox B goes public on the fixture port; sandbox A stays allowlist.
	if err := os.WriteFile(filepath.Join(h.dir, sessB), []byte(FormatTokenFile(tokenB, ModePublic, []int{h.fixtureP})), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := h.srv.Reload(); err != nil {
		t.Fatal(err)
	}
	other := fmt.Sprintf("other.test:%d", h.fixtureP)

	// Public mode: a host off the allowlist is admitted and the tunnel works.
	conn := h.dial()
	status, _ := h.connect(conn, other, basicAuth(tokenB))
	if status != 200 {
		t.Fatalf("public sandbox to an unlisted host: status %d, want 200", status)
	}
	_ = conn.Close()
	recs := h.waitRecords(func(r []Record) bool { return len(r) > 0 })
	var allowed *Record
	// Two records per tunnel: the decision at request time carries the
	// reason; the close record carries the byte counts.
	for i := range recs {
		if recs[i].Event == "request" && recs[i].Decision == "allow" && recs[i].Host == "other.test" {
			allowed = &recs[i]
		}
	}
	if allowed == nil || allowed.Detail != "public" || allowed.Sandbox != sessB {
		t.Fatalf("the allow record must name the sandbox and the public mode: %+v", recs)
	}

	cases := []struct {
		name   string
		target string
		auth   string
		status int
		reason string
	}{
		{"allowlist sandbox, same host", other, basicAuth(tokenA), 403, "not_allowlisted"},
		{"public sandbox, unlisted port", "other.test:22", basicAuth(tokenB), 403, "not_allowlisted"},
		{"public sandbox, private answer", "private.test:" + fmt.Sprint(h.fixtureP), basicAuth(tokenB), 403, "denied_address"},
		{"public sandbox, ip literal", fmt.Sprintf("8.8.8.8:%d", h.fixtureP), basicAuth(tokenB), 403, "ip_literal"},
	}
	for _, c := range cases {
		before := len(h.records())
		conn := h.dial()
		status, _ := h.connect(conn, c.target, c.auth)
		if status != c.status {
			t.Errorf("%s: status %d, want %d", c.name, status, c.status)
		}
		// The close record of the earlier tunnel may land after this
		// request's decision, so wait for the decision itself.
		recs := h.waitRecords(func(r []Record) bool {
			for _, rec := range r[before:] {
				if rec.Event == "request" {
					return true
				}
			}
			return false
		})
		var decision *Record
		for i := before; i < len(recs); i++ {
			if recs[i].Event == "request" {
				decision = &recs[i]
			}
		}
		if decision == nil || decision.Decision != "deny" || decision.Reason != c.reason {
			t.Errorf("%s: audit = %+v, want deny/%s", c.name, decision, c.reason)
		}
		_ = conn.Close()
	}
}

// forward sends an absolute-form request through the proxy and returns the
// status line the proxy (or the origin, when forwarded) answered with, plus
// the reader positioned after it.
func (h *harness) forward(c net.Conn, method, target, auth string, extra ...string) (string, *bufio.Reader) {
	h.t.Helper()
	req := method + " " + target + " HTTP/1.1\r\n"
	if auth != "" {
		req += "Proxy-Authorization: " + auth + "\r\n"
	}
	for _, e := range extra {
		req += e + "\r\n"
	}
	req += "\r\n"
	if _, err := io.WriteString(c, req); err != nil {
		h.t.Fatal(err)
	}
	br := bufio.NewReader(c)
	line, err := br.ReadString('\n')
	if err != nil {
		h.t.Fatalf("reading first line: %v", err)
	}
	return strings.TrimRight(line, "\r\n"), br
}

// TestPlainHTTPForwardRewritesTheHeadAndKeepsThePolicy is the plain HTTP
// forward end to end against the echo fixture, which returns exactly what it was
// sent: the origin receives an origin-form request with a Host header, no
// proxy headers (the sandbox token above all) and Connection: close; the
// body follows untouched; the audit names the exchange without its query.
func TestPlainHTTPForwardRewritesTheHeadAndKeepsThePolicy(t *testing.T) {
	h := newHarness(t, nil)
	c := h.dial()
	target := fmt.Sprintf("http://fixture.test:%d/path/to?token=secret", h.fixtureP)
	first, br := h.forward(c, "POST", target, basicAuth(tokenA),
		"Host: fixture.test:"+fmt.Sprint(h.fixtureP), "Content-Length: 5", "X-Keep: yes", "Proxy-Connection: keep-alive")
	// The fixture speaks first with its banner, then echoes what it got.
	if first != "BANNER" {
		t.Fatalf("first line from the origin = %q", first)
	}
	if _, err := io.WriteString(c, "hello"); err != nil {
		t.Fatal(err)
	}
	var echoed strings.Builder
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && !strings.HasSuffix(echoed.String(), "hello") {
		_ = c.SetReadDeadline(time.Now().Add(500 * time.Millisecond))
		buf := make([]byte, 4096)
		n, err := br.Read(buf)
		echoed.Write(buf[:n])
		if err != nil && !errors.Is(err, os.ErrDeadlineExceeded) {
			break
		}
	}
	got := echoed.String()
	wantHead := "POST /path/to?token=secret HTTP/1.1\r\nHost: fixture.test:" + fmt.Sprint(h.fixtureP) + "\r\nContent-Length: 5\r\nX-Keep: yes\r\nConnection: close\r\n\r\nhello"
	if got != wantHead {
		t.Fatalf("origin received:\n%q\nwant:\n%q", got, wantHead)
	}
	if strings.Contains(got, "Proxy-") || strings.Contains(got, tokenA) {
		t.Fatalf("proxy headers or the token reached the origin: %q", got)
	}
	_ = c.Close()
	recs := h.waitRecords(func(r []Record) bool { return len(r) >= 1 && r[0].Event == "request" })
	open := recs[0]
	if open.Decision != "allow" || open.Sandbox != sessA || open.Host != "fixture.test" || open.Port != h.fixtureP {
		t.Fatalf("open record = %+v", open)
	}
	if open.Detail != "http POST /path/to" {
		t.Fatalf("audit detail must name the exchange without its query: %q", open.Detail)
	}
	if strings.Contains(h.auditText(), "secret") {
		t.Fatal("the query string leaked into the audit log")
	}
}

// TestPlainHTTPForwardRefusals pins what the plain HTTP forward does not
// do: no https absolute form, no Host that names a different host than the
// URL, no ambiguous body length, no credentials in the URL, and the same
// host and port policy as CONNECT, including the public mode's ports.
func TestPlainHTTPForwardRefusals(t *testing.T) {
	h := newHarness(t, nil)
	fixture := fmt.Sprintf("fixture.test:%d", h.fixtureP)
	cases := []struct {
		name   string
		method string
		target string
		auth   string
		extra  []string
		status string
		reason string
	}{
		{"https absolute form", "GET", "https://" + fixture + "/", basicAuth(tokenA), nil, "400", "unsupported_scheme"},
		{"origin form", "GET", "/index.html", basicAuth(tokenA), nil, "400", "not_absolute_form"},
		{"host mismatch", "GET", "http://" + fixture + "/", basicAuth(tokenA), []string{"Host: evil.test"}, "400", "host_mismatch"},
		{"ambiguous length", "POST", "http://" + fixture + "/", basicAuth(tokenA), []string{"Content-Length: 3", "Transfer-Encoding: chunked"}, "400", "ambiguous_length"},
		{"userinfo", "GET", "http://user:pw@" + fixture + "/", basicAuth(tokenA), nil, "400", "userinfo_in_url"},
		{"unknown method", "TRACE", "http://" + fixture + "/", basicAuth(tokenA), nil, "405", "method_not_allowed"},
		{"no auth", "GET", "http://" + fixture + "/", "", nil, "407", "auth_required"},
		{"not allowlisted", "GET", fmt.Sprintf("http://other.test:%d/", h.fixtureP), basicAuth(tokenA), nil, "403", "not_allowlisted"},
		{"ip literal", "GET", fmt.Sprintf("http://127.0.0.1:%d/", h.fixtureP), basicAuth(tokenA), nil, "403", "ip_literal"},
		{"private answer", "GET", "http://private.test:443/", basicAuth(tokenA), nil, "403", "denied_address"},
	}
	for _, tc := range cases {
		before := len(h.records())
		c := h.dial()
		line, _ := h.forward(c, tc.method, tc.target, tc.auth, tc.extra...)
		if !strings.HasPrefix(line, "HTTP/1.1 "+tc.status) {
			t.Errorf("%s: %q, want status %s", tc.name, line, tc.status)
		}
		recs := h.waitRecords(func(r []Record) bool { return len(r) > before })
		var decision *Record
		for i := before; i < len(recs); i++ {
			if recs[i].Event == "request" {
				decision = &recs[i]
			}
		}
		if decision == nil || decision.Decision != "deny" || decision.Reason != tc.reason {
			t.Errorf("%s: audit = %+v, want deny/%s", tc.name, decision, tc.reason)
		}
		_ = c.Close()
	}
	if len(h.dialer.addrs) != 0 {
		t.Fatalf("refused requests must never dial, got %v", h.dialer.addrs)
	}
}

// TestPlainHTTPHonoursThePublicModePorts: a public-mode sandbox may fetch
// http:// from an unlisted host only when the port is among its public
// ports; 80 is not admitted unless the operator listed it.
func TestPlainHTTPHonoursThePublicModePorts(t *testing.T) {
	h := newHarness(t, func(o *Options) {
		o.Resolver = stubResolver{answers: map[string][]netip.Addr{"other.test": {netip.MustParseAddr("127.0.0.1")}}}
	})
	if err := os.WriteFile(filepath.Join(h.dir, sessB), []byte(FormatTokenFile(tokenB, ModePublic, []int{443})), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := h.srv.Reload(); err != nil {
		t.Fatal(err)
	}
	c := h.dial()
	line, _ := h.forward(c, "GET", fmt.Sprintf("http://other.test:%d/", h.fixtureP), basicAuth(tokenB))
	if !strings.HasPrefix(line, "HTTP/1.1 403") {
		t.Fatalf("a port outside the public ports must be refused: %q", line)
	}
	_ = c.Close()
	if err := os.WriteFile(filepath.Join(h.dir, sessB), []byte(FormatTokenFile(tokenB, ModePublic, []int{443, h.fixtureP})), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := h.srv.Reload(); err != nil {
		t.Fatal(err)
	}
	c = h.dial()
	line, _ = h.forward(c, "GET", fmt.Sprintf("http://other.test:%d/", h.fixtureP), basicAuth(tokenB))
	if line != "BANNER" {
		t.Fatalf("with the port listed the request must reach the origin: %q", line)
	}
	_ = c.Close()
	recs := h.waitRecords(func(r []Record) bool {
		for _, rec := range r {
			if rec.Event == "request" && rec.Decision == "allow" {
				return true
			}
		}
		return false
	})
	for _, rec := range recs {
		if rec.Event == "request" && rec.Decision == "allow" && rec.Detail != "http GET / (public)" {
			t.Fatalf("allow detail = %q", rec.Detail)
		}
	}
}

// TestProxyHonoursTokenPublishedAfterStart pins the first-request case: smithd
// publishes a sandbox's token right before the runtime starts and the
// workspace clone follows within a second, inside the periodic reload
// interval. The proxy must accept it without a reload having run.
func TestProxyHonoursTokenPublishedAfterStart(t *testing.T) {
	tokDir := filepath.Join(t.TempDir(), "tokens")
	if err := os.Mkdir(tokDir, 0o700); err != nil {
		t.Fatal(err)
	}
	fixture := echoFixture(t)
	defer func() { _ = fixture.Close() }()
	port := fixture.Addr().(*net.TCPAddr).Port
	allowPath := filepath.Join(t.TempDir(), "allow.yaml")
	if err := os.WriteFile(allowPath, []byte(fmt.Sprintf("schema_version: 1\nentries:\n  - host: fixture.test\n    ports: [%d]\n", port)), 0o600); err != nil {
		t.Fatal(err)
	}
	store := NewTokenStore(tokDir)
	srv, err := NewServer(Options{
		ListenAddr: "127.0.0.1:0", AllowlistPath: allowPath, Tokens: store,
		Resolver:              stubResolver{answers: map[string][]netip.Addr{"fixture.test": {netip.MustParseAddr("127.0.0.1")}}},
		ForTestsAllowLoopback: true, TokenReloadInterval: time.Hour,
	})
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = srv.Serve(ctx, ln) }()

	connectStatus := func(token string) int {
		c, err := net.Dial("tcp", ln.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = c.Close() }()
		_ = c.SetDeadline(time.Now().Add(3 * time.Second))
		fmt.Fprintf(c, "CONNECT fixture.test:%d HTTP/1.1\r\nProxy-Authorization: %s\r\n\r\n", port, basicAuth(token))
		line, err := bufio.NewReader(c).ReadString('\n')
		if err != nil {
			t.Fatal(err)
		}
		var status int
		_, _ = fmt.Sscanf(line, "HTTP/1.1 %d", &status)
		return status
	}
	// Published after the server loaded an empty directory, never reloaded
	// explicitly: the first request must still succeed.
	writeToken(t, tokDir, sessA, tokenA, 0o640)
	if s := connectStatus(tokenA); s != 200 {
		t.Fatalf("token published after start: %d, want 200", s)
	}
	// An unknown token still fails, and its miss does not make a later
	// legitimate token disappear.
	if s := connectStatus(strings.Repeat("Z", 44)); s != 407 {
		t.Fatalf("unknown token: %d, want 407", s)
	}
	if s := connectStatus(tokenA); s != 200 {
		t.Fatalf("known token after a miss: %d, want 200", s)
	}
}

// TestGatewayHostGoesToTheGatewaySocketWithTheProxysSandbox pins the MCP
// gateway route (ADR-0025 D10): a plain HTTP request for the gateway host
// never resolves or leaves the host, it reaches the socket in the token
// directory with the sandbox the proxy token names, and a header of the
// same name from the client is dropped. CONNECT and other ports are refused,
// and the socket is no token file.
func TestGatewayHostGoesToTheGatewaySocketWithTheProxysSandbox(t *testing.T) {
	var sock string
	h := newHarness(t, func(o *Options) {
		sock = filepath.Join(o.Tokens.dir, GatewaySocketName)
		o.GatewaySocket = sock
	})
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer func() { _ = c.Close() }()
				_, _ = io.WriteString(c, "BANNER\n")
				_, _ = io.Copy(c, c)
			}(c)
		}
	}()
	if res, err := h.srv.opts.Tokens.Reload(); err != nil || len(res.Skipped) != 0 || res.Loaded != 2 {
		t.Fatalf("reload with the socket present = %+v %v", res, err)
	}

	c := h.dial()
	first, br := h.forward(c, "POST", "http://mcp.smith.internal/jira", basicAuth(tokenA),
		"Host: mcp.smith.internal", "Content-Length: 2", "X-Smith-Sandbox: "+sessB, "Authorization: Bearer smcp1.x")
	if first != "BANNER" {
		t.Fatalf("first line from the gateway = %q", first)
	}
	if _, err := io.WriteString(c, "{}"); err != nil {
		t.Fatal(err)
	}
	var got strings.Builder
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && !strings.HasSuffix(got.String(), "{}") {
		_ = c.SetReadDeadline(time.Now().Add(500 * time.Millisecond))
		buf := make([]byte, 4096)
		n, err := br.Read(buf)
		got.Write(buf[:n])
		if err != nil && !errors.Is(err, os.ErrDeadlineExceeded) {
			break
		}
	}
	want := "POST /jira HTTP/1.1\r\nHost: mcp.smith.internal\r\nContent-Length: 2\r\nAuthorization: Bearer smcp1.x\r\nX-Smith-Sandbox: " + sessA + "\r\nConnection: close\r\n\r\n{}"
	if got.String() != want {
		t.Fatalf("gateway received:\n%q\nwant:\n%q", got.String(), want)
	}
	if len(h.dialer.dialed()) != 0 {
		t.Fatalf("the gateway host was dialed on the network: %v", h.dialer.dialed())
	}
	recs := h.waitRecords(func(r []Record) bool { return len(r) >= 1 })
	if recs[0].Decision != "allow" || recs[0].Sandbox != sessA || recs[0].Detail != "gateway POST /jira" {
		t.Fatalf("audit = %+v", recs[0])
	}

	for name, req := range map[string]func(net.Conn) int{
		"connect": func(c net.Conn) int {
			status, _ := h.connect(c, "mcp.smith.internal:443", basicAuth(tokenA))
			return status
		},
		"other port": func(c net.Conn) int {
			line, _ := h.forward(c, "GET", "http://mcp.smith.internal:8080/jira", basicAuth(tokenA))
			var status int
			_, _ = fmt.Sscanf(line, "HTTP/1.1 %d", &status)
			return status
		},
		"no token": func(c net.Conn) int {
			line, _ := h.forward(c, "GET", "http://mcp.smith.internal/jira", "")
			var status int
			_, _ = fmt.Sscanf(line, "HTTP/1.1 %d", &status)
			return status
		},
	} {
		want := 403
		if name == "no token" {
			want = 407
		}
		if status := req(h.dial()); status != want {
			t.Errorf("%s: status %d, want %d", name, status, want)
		}
	}
}

// TestGatewayHostWithoutTheGatewayIsRefused: a proxy without the socket
// answers instead of trying the internet.
func TestGatewayHostWithoutTheGatewayIsRefused(t *testing.T) {
	h := newHarness(t, func(o *Options) { o.GatewaySocket = filepath.Join(o.Tokens.dir, GatewaySocketName) })
	line, _ := h.forward(h.dial(), "POST", "http://mcp.smith.internal/jira", basicAuth(tokenA), "Content-Length: 0")
	if !strings.HasPrefix(line, "HTTP/1.1 502") || len(h.dialer.dialed()) != 0 {
		t.Fatalf("status %q, dialed %v", line, h.dialer.dialed())
	}
}

// TestEventsHostGoesToTheGatewaySocketToo pins the event endpoint route
// (ADR-0026 D7): a hook's plain HTTP request for the events host reaches
// the same socket with the sandbox of the proxy token and its own Host, so
// smithd tells it from the MCP gateway; it is never dialed on the network.
func TestEventsHostGoesToTheGatewaySocketToo(t *testing.T) {
	var sock string
	h := newHarness(t, func(o *Options) {
		sock = filepath.Join(o.Tokens.dir, GatewaySocketName)
		o.GatewaySocket = sock
	})
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	got := make(chan string, 1)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer func() { _ = c.Close() }()
		_ = c.SetReadDeadline(time.Now().Add(3 * time.Second))
		var b strings.Builder
		buf := make([]byte, 4096)
		for !strings.HasSuffix(b.String(), "{}") {
			n, err := c.Read(buf)
			b.Write(buf[:n])
			if err != nil {
				break
			}
		}
		got <- b.String()
		_, _ = io.WriteString(c, "HTTP/1.1 204 No Content\r\n\r\n")
	}()
	if _, err := h.srv.opts.Tokens.Reload(); err != nil {
		t.Fatal(err)
	}
	c := h.dial()
	if _, err := io.WriteString(c, "POST http://events.smith.internal/v1/hook HTTP/1.1\r\nHost: events.smith.internal\r\n"+
		"Proxy-Authorization: "+basicAuth(tokenA)+"\r\nContent-Length: 2\r\nX-Smith-Sandbox: "+sessB+"\r\n\r\n{}"); err != nil {
		t.Fatal(err)
	}
	select {
	case req := <-got:
		if !strings.HasPrefix(req, "POST /v1/hook HTTP/1.1\r\nHost: events.smith.internal\r\n") || !strings.Contains(req, "X-Smith-Sandbox: "+sessA+"\r\n") || strings.Contains(req, sessB) {
			t.Fatalf("the socket received:\n%q", req)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("nothing reached the socket")
	}
	if len(h.dialer.dialed()) != 0 {
		t.Fatalf("the events host was dialed on the network: %v", h.dialer.dialed())
	}
	recs := h.waitRecords(func(r []Record) bool { return len(r) >= 1 })
	if recs[0].Sandbox != sessA || recs[0].Detail != "events POST /v1/hook" {
		t.Fatalf("audit = %+v", recs[0])
	}
	if status, _ := h.connect(h.dial(), "events.smith.internal:443", basicAuth(tokenA)); status != 403 {
		t.Fatalf("CONNECT to the events host: %d", status)
	}
}

// TestTelemetryHostEndsTheTunnelOnTheReceiverSocket pins the route of the
// OpenTelemetry exporter (ADR-0026 D6): a CONNECT to otel.smith.internal:4318
// reaches smithd's receiver socket, which first gets a line naming the
// sandbox of the proxy token and then the tunnel's bytes. Another port is
// refused, and without the socket the host is unavailable.
func TestTelemetryHostEndsTheTunnelOnTheReceiverSocket(t *testing.T) {
	var sock string
	h := newHarness(t, func(o *Options) {
		sock = filepath.Join(o.Tokens.dir, TelemetrySocketName)
		o.TelemetrySocket = sock
	})
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	got := make(chan string, 1)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer func() { _ = c.Close() }()
		_ = c.SetReadDeadline(time.Now().Add(3 * time.Second))
		var b strings.Builder
		buf := make([]byte, 4096)
		for !strings.HasSuffix(b.String(), "PING") {
			n, err := c.Read(buf)
			b.Write(buf[:n])
			if err != nil {
				break
			}
		}
		got <- b.String()
	}()
	if _, err := h.srv.opts.Tokens.Reload(); err != nil {
		t.Fatal(err)
	}
	c := h.dial()
	status, _ := h.connect(c, "otel.smith.internal:4318", basicAuth(tokenA))
	if status != 200 {
		t.Fatalf("CONNECT = %d", status)
	}
	if _, err := io.WriteString(c, "PING"); err != nil {
		t.Fatal(err)
	}
	select {
	case req := <-got:
		if req != "SMITH-SANDBOX "+sessA+"\nPING" {
			t.Fatalf("the receiver got %q", req)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("nothing reached the receiver")
	}
	if len(h.dialer.dialed()) != 0 {
		t.Fatalf("the telemetry host was dialed on the network: %v", h.dialer.dialed())
	}
	if status, _ := h.connect(h.dial(), "otel.smith.internal:443", basicAuth(tokenA)); status != 403 {
		t.Fatalf("other port: %d", status)
	}
	if id, ok := ParseTelemetryPreamble("SMITH-SANDBOX " + sessA + "\n"); !ok || id != sessA {
		t.Fatalf("preamble = %q %v", id, ok)
	}
	if _, ok := ParseTelemetryPreamble("POST /v1/metrics HTTP/1.1\r\n"); ok {
		t.Fatal("a request line read as a preamble")
	}
}

func TestTelemetryHostWithoutTheReceiverIsUnavailable(t *testing.T) {
	h := newHarness(t, nil)
	if status, _ := h.connect(h.dial(), "otel.smith.internal:4318", basicAuth(tokenA)); status != 503 {
		t.Fatalf("without the receiver: %d", status)
	}
}

// A forwarded plain HTTP export reaches the receiver after the sandbox's
// line, without the sandbox header a client sent, and the audit record says
// what it was.
func TestTelemetryHostTakesAForwardedExport(t *testing.T) {
	var sock string
	h := newHarness(t, func(o *Options) {
		sock = filepath.Join(o.Tokens.dir, TelemetrySocketName)
		o.TelemetrySocket = sock
	})
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	got := make(chan string, 1)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer func() { _ = c.Close() }()
		_ = c.SetReadDeadline(time.Now().Add(3 * time.Second))
		var b strings.Builder
		buf := make([]byte, 4096)
		for !strings.HasSuffix(b.String(), "{}") {
			n, err := c.Read(buf)
			b.Write(buf[:n])
			if err != nil {
				break
			}
		}
		got <- b.String()
		_, _ = io.WriteString(c, "HTTP/1.1 200 OK\r\nContent-Length: 2\r\n\r\n{}")
	}()
	if _, err := h.srv.opts.Tokens.Reload(); err != nil {
		t.Fatal(err)
	}
	c := h.dial()
	if _, err := io.WriteString(c, "POST http://otel.smith.internal:4318/v1/metrics HTTP/1.1\r\nHost: otel.smith.internal:4318\r\n"+
		"Proxy-Authorization: "+basicAuth(tokenA)+"\r\nContent-Type: application/json\r\nContent-Length: 2\r\nX-Smith-Sandbox: "+sessB+"\r\n\r\n{}"); err != nil {
		t.Fatal(err)
	}
	select {
	case req := <-got:
		if !strings.HasPrefix(req, "SMITH-SANDBOX "+sessA+"\nPOST /v1/metrics HTTP/1.1\r\n") || strings.Contains(req, sessB) {
			t.Fatalf("the receiver got:\n%q", req)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("nothing reached the receiver")
	}
	recs := h.waitRecords(func(r []Record) bool { return len(r) >= 1 })
	if recs[0].Sandbox != sessA || recs[0].Detail != "telemetry POST /v1/metrics" {
		t.Fatalf("audit = %+v", recs[0])
	}
}

// gatedWriter holds the first audit record of an allowed request until gate
// is closed, so that a test can place the upstream's answer and close in the
// window between the head and the buffered body going upstream.
type gatedWriter struct {
	inner io.Writer
	gate  <-chan struct{}
	once  sync.Once
}

func (g *gatedWriter) Write(p []byte) (int, error) {
	if bytes.Contains(p, []byte(`"decision":"allow"`)) {
		g.once.Do(func() {
			select {
			case <-g.gate:
			case <-time.After(5 * time.Second):
			}
		})
	}
	return g.inner.Write(p)
}

// TestGatewayAnswerBeforeTheBodyStillReachesTheClient (T-0016): an origin
// that answers from the head alone and closes before reading the body, as
// the gateway does with a 403 for a token it does not know, used to leave
// the client with a closed connection and no answer whenever the body was
// still in the proxy's hands: the write of the buffered body failed with the
// upstream gone and the proxy gave up before relaying what the upstream had
// already sent. The answer must reach the client both with the body in the
// same write as the head and with the body sent behind the answer.
func TestGatewayAnswerBeforeTheBodyStillReachesTheClient(t *testing.T) {
	const answer = "HTTP/1.1 403 Forbidden\r\nContent-Length: 6\r\nConnection: close\r\n\r\nforged"
	for name, bodyWithHead := range map[string]bool{"body in the same write as the head": true, "body behind the answer": false} {
		t.Run(name, func(t *testing.T) {
			closed := make(chan struct{})
			var auditMu sync.Mutex
			var auditBuf bytes.Buffer
			var sock string
			h := newHarness(t, func(o *Options) {
				sock = filepath.Join(o.Tokens.dir, GatewaySocketName)
				o.GatewaySocket = sock
				o.Audit = NewAudit(&gatedWriter{inner: lockedBuffer{&auditMu, &auditBuf}, gate: closed})
			})
			ln, err := net.Listen("unix", sock)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = ln.Close() })
			go func() {
				c, err := ln.Accept()
				if err != nil {
					return
				}
				// The head alone decides: answer and close without reading on.
				br := bufio.NewReader(c)
				for {
					line, err := br.ReadString('\n')
					if err != nil || line == "\r\n" {
						break
					}
				}
				_, _ = io.WriteString(c, answer)
				_ = c.Close()
				close(closed)
			}()

			c := h.dial()
			head := "POST http://mcp.smith.internal/jira HTTP/1.1\r\nHost: mcp.smith.internal\r\nProxy-Authorization: " + basicAuth(tokenA) +
				"\r\nContent-Length: 2\r\nAuthorization: Bearer smcp1.forged\r\n\r\n"
			if bodyWithHead {
				head += "{}"
			}
			if _, err := io.WriteString(c, head); err != nil {
				t.Fatal(err)
			}
			if !bodyWithHead {
				<-closed
				if _, err := io.WriteString(c, "{}"); err != nil {
					t.Fatal(err)
				}
			}
			_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
			got, err := io.ReadAll(c)
			_ = c.Close()
			if err != nil || string(got) != answer {
				t.Fatalf("the client read %q (%v), want the gateway's answer", got, err)
			}

			var last Record
			deadline := time.Now().Add(3 * time.Second)
			for time.Now().Before(deadline) && last.Event != "close" {
				auditMu.Lock()
				dec := json.NewDecoder(bytes.NewReader(auditBuf.Bytes()))
				for dec.Decode(&last) == nil {
				}
				auditMu.Unlock()
				time.Sleep(10 * time.Millisecond)
			}
			wantReason := ""
			if bodyWithHead {
				wantReason = "upstream_gone"
			}
			if last.Event != "close" || last.Decision != "allow" || last.Reason != wantReason || last.BytesIn != int64(len(answer)) {
				t.Fatalf("close record = %+v, want reason %q and the answer's %d bytes relayed", last, wantReason, len(answer))
			}
		})
	}
}
