package egress

import (
	"bufio"
	"context"
	"fmt"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// redirectDialer connects every address to the echo fixture, so a test can
// check the proxy's decision for addresses nothing listens on.
type redirectDialer struct{ to string }

func (d redirectDialer) DialContext(ctx context.Context, network, _ string) (net.Conn, error) {
	return (&net.Dialer{Timeout: 2 * time.Second}).DialContext(ctx, network, d.to)
}

func decision(t *testing.T, h *harness, host string) Record {
	t.Helper()
	recs := h.waitRecords(func(r []Record) bool {
		for _, rec := range r {
			if rec.Event == "request" && rec.Host == host {
				return true
			}
		}
		return false
	})
	for i := len(recs) - 1; i >= 0; i-- {
		if recs[i].Event == "request" && recs[i].Host == host {
			return recs[i]
		}
	}
	t.Fatalf("no decision for %s in %+v", host, recs)
	return Record{}
}

// Review finding A1: allow_private was parsed and dropped, so the documented
// exception for a private LLM gateway never worked.
func TestAllowPrivateEntryReachesAPrivateAddressThroughTheParser(t *testing.T) {
	var fixture string
	h := newHarness(t, func(o *Options) {
		al, err := ParseAllowlist([]byte("schema_version: 1\nentries:\n  - host: llm.corp.test\n    ports: [443]\n    allow_private: true\n  - host: plain.corp.test\n    ports: [443]\n"))
		if err != nil {
			t.Fatal(err)
		}
		o.Allowlist = al
		o.Resolver = stubResolver{answers: map[string][]netip.Addr{
			"llm.corp.test":   {netip.MustParseAddr("10.20.0.5")},
			"plain.corp.test": {netip.MustParseAddr("10.20.0.6")},
		}}
	})
	fixture = h.fixAddr.String()
	h.srv.dialer = redirectDialer{to: fixture}
	conn := h.dial()
	status, _ := h.connect(conn, "llm.corp.test:443", basicAuth(tokenA))
	_ = conn.Close()
	if status != 200 {
		t.Fatalf("allow_private entry to a private address: status %d, want 200", status)
	}
	conn = h.dial()
	status, _ = h.connect(conn, "plain.corp.test:443", basicAuth(tokenA))
	_ = conn.Close()
	if status != 403 || decision(t, h, "plain.corp.test").Reason != "denied_address" {
		t.Fatalf("an entry without allow_private must still deny a private address: status %d", status)
	}
}

// Review finding A4: a LAN numbered from global space is as local as RFC
// 1918; the host's own addresses are never reachable, its on-link prefixes
// only through an allow_private entry.
func TestLocalNetworksAreDeniedWhateverTheirNumbering(t *testing.T) {
	h := newHarness(t, func(o *Options) {
		al, err := ParseAllowlist([]byte("schema_version: 1\nentries:\n  - host: gateway.lan.test\n    ports: [443]\n    allow_private: true\n"))
		if err != nil {
			t.Fatal(err)
		}
		o.Allowlist = al
		o.Resolver = stubResolver{answers: map[string][]netip.Addr{
			"self.lan.test":      {netip.MustParseAddr("203.0.113.7")},
			"neighbour.lan.test": {netip.MustParseAddr("203.0.113.9")},
			"gateway.lan.test":   {netip.MustParseAddr("203.0.113.1")},
			"far.test":           {netip.MustParseAddr("198.51.100.20")},
			"self6.lan.test":     {netip.MustParseAddr("2001:db8:1::7")},
		}}
		o.LocalNetworks = func() (LocalNetworks, error) {
			return LocalNetworks{
				Addrs:    []netip.Prefix{netip.MustParsePrefix("203.0.113.7/32"), netip.MustParsePrefix("2001:db8:1::7/128")},
				Prefixes: []netip.Prefix{netip.MustParsePrefix("203.0.113.0/24"), netip.MustParsePrefix("2001:db8:1::/64")},
			}, nil
		}
		// Documentation ranges are in the fixed deny list; take them out of
		// it for this test so that only the local-network rule decides.
		o.ExtraDeny = nil
	})
	h.srv.dialer = redirectDialer{to: h.fixAddr.String()}
	saved := denyRanges
	denyRanges = nil
	t.Cleanup(func() { denyRanges = saved })
	if err := os.WriteFile(filepath.Join(h.dir, sessB), []byte(FormatTokenFile(tokenB, ModePublic, []int{443})), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := h.srv.Reload(); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		host, reason string
		status       int
	}{
		{"self.lan.test", "local-address", 403},
		{"self6.lan.test", "local-address", 403},
		{"neighbour.lan.test", "local-network", 403},
		{"far.test", "", 200},
		{"gateway.lan.test", "", 200}, // allow_private opens the on-link prefix for this one host
	}
	for _, c := range cases {
		conn := h.dial()
		status, _ := h.connect(conn, c.host+":443", basicAuth(tokenB))
		_ = conn.Close()
		if status != c.status {
			t.Errorf("%s: status %d, want %d", c.host, status, c.status)
		}
		if c.reason != "" {
			rec := decision(t, h, c.host)
			if rec.Reason != "denied_address" || !strings.HasPrefix(rec.Detail, c.reason) {
				t.Errorf("%s: audit = %+v, want denied_address %s", c.host, rec, c.reason)
			}
		}
	}
	// Even allow_private never opens the host itself.
	h.srv.allow.Store(mustAllowlist(t, "schema_version: 1\nentries:\n  - host: self.lan.test\n    ports: [443]\n    allow_private: true\n"))
	conn := h.dial()
	status, _ := h.connect(conn, "self.lan.test:443", basicAuth(tokenA))
	_ = conn.Close()
	if status != 403 {
		t.Fatalf("the host's own address must stay denied for an allow_private entry: %d", status)
	}
}

func mustAllowlist(t *testing.T, yaml string) *Allowlist {
	t.Helper()
	al, err := ParseAllowlist([]byte(yaml))
	if err != nil {
		t.Fatal(err)
	}
	return al
}

// Review finding A5: connections that have not authenticated share a budget
// of their own, so a sandbox holding half-open connections cannot evict the
// tunnels of the others or make every new client wait out the header
// timeout.
func TestUnauthenticatedConnectionsHaveTheirOwnBudget(t *testing.T) {
	h := newHarness(t, func(o *Options) { o.MaxPreauthConns = 1; o.HeaderTimeout = 5 * time.Second })
	target := fmt.Sprintf("fixture.test:%d", h.fixtureP)
	// An established tunnel first.
	tunnel := h.dial()
	if status, _ := h.connect(tunnel, target, basicAuth(tokenA)); status != 200 {
		t.Fatalf("tunnel status %d", status)
	}
	// One connection that never sends its request holds the only slot.
	idle := h.dial()
	defer func() { _ = idle.Close() }()
	time.Sleep(50 * time.Millisecond)
	// The next one is refused at once, not after the header timeout.
	start := time.Now()
	next := h.dial()
	line, err := bufio.NewReader(next).ReadString('\n')
	if err != nil || !strings.HasPrefix(line, "HTTP/1.1 503 ") || time.Since(start) > 2*time.Second {
		t.Fatalf("over the pre-auth budget: %q %v after %s", line, err, time.Since(start))
	}
	_ = next.Close()
	if rec := decision(t, h, ""); rec.Reason != "preauth_limit" {
		t.Fatalf("audit = %+v", rec)
	}
	// The established tunnel is untouched.
	if _, err := tunnel.Write([]byte("ping\n")); err != nil {
		t.Fatal(err)
	}
	_ = tunnel.SetReadDeadline(time.Now().Add(2 * time.Second))
	buf := make([]byte, 64)
	n, _ := tunnel.Read(buf)
	if !strings.Contains(string(buf[:n]), "BANNER") && !strings.Contains(string(buf[:n]), "ping") {
		t.Fatalf("the tunnel must keep working: %q", buf[:n])
	}
	_ = tunnel.Close()
}

// Review finding A9: the target of a refused forward may carry what it was
// refused for; the audit log keeps only its scheme and host.
func TestRefusedForwardAuditKeepsOnlySchemeAndHost(t *testing.T) {
	h := newHarness(t, nil)
	conn := h.dial()
	req := "GET http://user:sup3rsecret@api.test/x?token=ghp_abcdefghijklmnopqrstuvwxyz HTTP/1.1\r\nHost: api.test\r\nProxy-Authorization: " + basicAuth(tokenA) + "\r\n\r\n"
	if _, err := conn.Write([]byte(req)); err != nil {
		t.Fatal(err)
	}
	line, _ := bufio.NewReader(conn).ReadString('\n')
	_ = conn.Close()
	if !strings.HasPrefix(line, "HTTP/1.1 400 ") {
		t.Fatalf("userinfo in the URL must be refused: %q", line)
	}
	recs := h.waitRecords(func(r []Record) bool { return len(r) > 0 })
	for _, rec := range recs {
		if strings.Contains(rec.Host, "sup3rsecret") || strings.Contains(rec.Host, "token=") || strings.Contains(rec.Detail, "sup3rsecret") {
			t.Fatalf("the audit log carries the refused credential: %+v", rec)
		}
		if rec.Event == "request" && rec.Host != "http://api.test" {
			t.Fatalf("host of a refused forward must be scheme and host only: %+v", rec)
		}
	}
	if refusedTargetForAudit("%%%") != "<unparsed target, 3 bytes>" {
		t.Fatalf("unparsed = %q", refusedTargetForAudit("%%%"))
	}
}
