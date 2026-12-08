package mcpgateway

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/darkodemic/smith/internal/agentsetup"
	"github.com/darkodemic/smith/internal/mcpoauth"
	"github.com/darkodemic/smith/internal/mcpoauth/oauthtest"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/store"
)

const (
	sandboxID = "0b6c7d1e-2f3a-4b5c-8d6e-7f8091a2b3c4"
	token     = "smcp1.sandbox-token"
)

// fakeBackend holds one route and one grant in memory, with the secret
// store's generation semantics.
type fakeBackend struct {
	mu      sync.Mutex
	route   *agentsetup.GatewayRoute
	grant   *agentsetup.Grant
	expired string
}

func (b *fakeBackend) GatewayToken(_ context.Context, id string) (string, error) {
	if id != sandboxID {
		return "smcp1.other", nil
	}
	return token, nil
}

func (b *fakeBackend) GatewayRoute(_ context.Context, id, server string) (*agentsetup.GatewayRoute, error) {
	if id != sandboxID || server != b.route.Server {
		return nil, ops.New(ops.CategoryNotFound, "no such server")
	}
	r := *b.route
	return &r, nil
}

func (b *fakeBackend) LoadGrant(context.Context, string, string) (*agentsetup.Grant, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.grant == nil {
		return nil, ops.New(ops.CategoryNotFound, "no grant")
	}
	g := *b.grant
	return &g, nil
}

func (b *fakeBackend) SaveRefreshed(_ context.Context, g *agentsetup.Grant) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if g.Generation != b.grant.Generation {
		return agentsetup.ErrGrantReplaced
	}
	g.Generation++
	cp := *g
	b.grant = &cp
	return nil
}

func (b *fakeBackend) ExpireGrant(_ context.Context, g *agentsetup.Grant, reason string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if g.Generation != b.grant.Generation {
		return agentsetup.ErrGrantReplaced
	}
	b.grant.Status, b.grant.LastError, b.expired = store.GrantExpired, reason, reason
	return nil
}

type rig struct {
	fake    *oauthtest.Server
	backend *fakeBackend
	gw      *httptest.Server
	g       *Gateway
}

func newRig(t *testing.T, opts oauthtest.Options, tools []string) *rig {
	t.Helper()
	fake := oauthtest.New(opts)
	t.Cleanup(fake.Close)
	access, refresh := fake.Issue()
	b := &fakeBackend{
		route: &agentsetup.GatewayRoute{Setup: "personal", Server: "jira", URL: fake.MCP, Tools: tools},
		grant: &agentsetup.Grant{AgentSetupGrant: store.AgentSetupGrant{Setup: "personal", Server: "jira", URL: fake.MCP, Resource: fake.MCP,
			Issuer: fake.Base, TokenEndpoint: fake.Base + "/token", ClientID: "c1", AuthMethod: mcpoauth.AuthNone, Status: store.GrantActive,
			ExpiresAt: time.Now().Add(time.Hour)},
			Secret: agentsetup.GrantSecret{AccessToken: access, RefreshToken: refresh}, Generation: 1},
	}
	g := &Gateway{Backend: b, Upstream: http.DefaultClient}
	gw := httptest.NewServer(g)
	t.Cleanup(gw.Close)
	return &rig{fake: fake, backend: b, gw: gw, g: g}
}

// Review finding B-I4: a server that refuses a token the gateway has just
// refreshed is not asked for another refresh on every request; the grant
// waits refusedFor, then one more refresh is tried.
func TestGatewayDoesNotRefreshAgainWhileTheServerRefusesFreshTokens(t *testing.T) {
	r := newRig(t, oauthtest.Options{}, nil)
	now := time.Now()
	r.g.Now = func() time.Time { return now }
	r.fake.RefuseAccess(true)
	for i := range 3 {
		resp, body := r.call(t, sandboxID, token, "jira", rpc("initialize", i, ""))
		if resp.StatusCode != 200 || !strings.Contains(body, "refuses the grant's token") {
			t.Fatalf("refused request %d = %d %s", i, resp.StatusCode, body)
		}
	}
	if n := r.fake.Refreshes(); n != 1 {
		t.Fatalf("refreshes while refused = %d, want 1", n)
	}
	now = now.Add(refusedFor + time.Second)
	r.call(t, sandboxID, token, "jira", rpc("initialize", 9, ""))
	if n := r.fake.Refreshes(); n != 2 {
		t.Fatalf("refreshes after the wait = %d, want 2", n)
	}
	// The server recovers: the next request succeeds and clears the mark.
	r.fake.RefuseAccess(false)
	if _, body := r.call(t, sandboxID, token, "jira", rpc("initialize", 10, "")); !strings.Contains(body, "serverInfo") {
		t.Fatal(body)
	}
	if r.g.recentlyRefused(r.backend.route) {
		t.Fatal("a success must clear the refusal")
	}
}

// reply is what a call got back.
type reply struct {
	StatusCode int
	Header     http.Header
}

// call posts one JSON-RPC message as the egress proxy would hand it over.
func (r *rig) call(t *testing.T, sandbox, bearer, server, body string) (reply, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, r.gw.URL+"/"+server, strings.NewReader(body)) //nolint:noctx // test
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	if sandbox != "" {
		req.Header.Set(SandboxHeader, sandbox)
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	data, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	return reply{StatusCode: resp.StatusCode, Header: resp.Header}, string(data)
}

func rpc(method string, id int, params string) string {
	if params == "" {
		params = "{}"
	}
	return `{"jsonrpc":"2.0","id":` + itoa(id) + `,"method":"` + method + `","params":` + params + `}`
}

func itoa(i int) string { b, _ := json.Marshal(i); return string(b) }

func TestGatewayAdmitsOnlyTheSandboxsOwnToken(t *testing.T) {
	r := newRig(t, oauthtest.Options{}, nil)
	for name, c := range map[string]struct {
		sandbox, bearer, server string
		status                  int
	}{
		"no sandbox":       {"", token, "jira", 403},
		"bad sandbox":      {"not-a-uuid", token, "jira", 403},
		"wrong token":      {sandboxID, "smcp1.other", "jira", 403},
		"other sandbox":    {"1b6c7d1e-2f3a-4b5c-8d6e-7f8091a2b3c4", token, "jira", 403},
		"unknown server":   {sandboxID, token, "github", 404},
		"path traversal":   {sandboxID, token, "jira/../x", 404},
		"no bearer at all": {sandboxID, "", "jira", 403},
	} {
		resp, _ := r.call(t, c.sandbox, c.bearer, c.server, rpc("initialize", 1, ""))
		if resp.StatusCode != c.status {
			t.Errorf("%s: status %d, want %d", name, resp.StatusCode, c.status)
		}
	}
	if r.fake.Auth != "" {
		t.Fatal("a refused request reached the MCP server")
	}
}

func TestGatewayForwardsWithTheGrantsTokenOnly(t *testing.T) {
	r := newRig(t, oauthtest.Options{}, nil)
	resp, body := r.call(t, sandboxID, token, "jira", rpc("initialize", 1, ""))
	if resp.StatusCode != 200 || resp.Header.Get("Mcp-Session-Id") != "session-1" || !strings.Contains(body, `"serverInfo"`) {
		t.Fatalf("initialize = %d %s %q", resp.StatusCode, resp.Header, body)
	}
	if r.fake.Auth != "Bearer "+r.backend.grant.Secret.AccessToken || len(r.fake.Sandboxes) != 0 {
		t.Fatalf("upstream saw %q and sandbox headers %v", r.fake.Auth, r.fake.Sandboxes)
	}
	// Without an allowlist every tool is listed and callable.
	_, body = r.call(t, sandboxID, token, "jira", rpc("tools/list", 2, ""))
	if !strings.Contains(body, "delete_issue") {
		t.Fatalf("tools/list = %s", body)
	}
}

func TestGatewayEnforcesTheToolAllowlist(t *testing.T) {
	for _, sse := range []bool{false, true} {
		r := newRig(t, oauthtest.Options{SSE: sse}, []string{"read_issue", "search"})
		_, body := r.call(t, sandboxID, token, "jira", rpc("tools/list", 7, ""))
		if strings.Contains(body, "delete_issue") || !strings.Contains(body, "read_issue") || !strings.Contains(body, `"id":7`) {
			t.Fatalf("sse=%v tools/list = %s", sse, body)
		}
		if sse && (!strings.HasPrefix(body, "event: message\nid: 1\ndata: {") || !strings.HasSuffix(body, "}\n\n")) {
			t.Fatalf("the event stream lost its shape: %q", body)
		}
		resp, body := r.call(t, sandboxID, token, "jira", rpc("tools/call", 8, `{"name":"delete_issue","arguments":{}}`))
		if resp.StatusCode != 200 || !strings.Contains(body, `"code":-32003`) || !strings.Contains(body, `"id":8`) {
			t.Fatalf("denied call = %d %s", resp.StatusCode, body)
		}
		_, body = r.call(t, sandboxID, token, "jira", rpc("tools/call", 9, `{"name":"search","arguments":{}}`))
		if !strings.Contains(body, "called search") {
			t.Fatalf("allowed call = %s", body)
		}
		// A batch with a denied call is refused as a whole.
		_, body = r.call(t, sandboxID, token, "jira", "["+rpc("tools/call", 10, `{"name":"search"}`)+","+rpc("tools/call", 11, `{"name":"delete_issue"}`)+"]")
		if !strings.Contains(body, `"id":10`) || !strings.Contains(body, `"id":11`) || strings.Count(body, "-32003") != 2 {
			t.Fatalf("batch = %s", body)
		}
		if strings.Join(r.fake.Calls, ",") != "search" {
			t.Fatalf("sse=%v calls that reached the server: %v", sse, r.fake.Calls)
		}
	}
}

func TestGatewayRefreshesOnceForConcurrentRequestsAndKeepsTheRotatedToken(t *testing.T) {
	r := newRig(t, oauthtest.Options{}, nil)
	firstRefresh := r.backend.grant.Secret.RefreshToken
	r.fake.ExpireAccess()
	var wg sync.WaitGroup
	errs := make(chan string, 8)
	for i := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			resp, body := r.call(t, sandboxID, token, "jira", rpc("tools/list", i, ""))
			if resp.StatusCode != 200 || !strings.Contains(body, "read_issue") {
				errs <- body
			}
		}()
	}
	wg.Wait()
	close(errs)
	for e := range errs {
		t.Errorf("request after expiry: %s", e)
	}
	if n := r.fake.Refreshes(); n != 1 {
		t.Fatalf("refreshes = %d, want 1", n)
	}
	if r.backend.grant.Secret.RefreshToken == firstRefresh || r.backend.grant.Generation != 2 {
		t.Fatalf("rotated refresh token not kept: %+v", r.backend.grant)
	}
}

func TestGatewayRefreshesATokenAboutToEnd(t *testing.T) {
	r := newRig(t, oauthtest.Options{}, nil)
	r.backend.grant.ExpiresAt = time.Now().Add(10 * time.Second)
	if _, body := r.call(t, sandboxID, token, "jira", rpc("initialize", 1, "")); !strings.Contains(body, "serverInfo") {
		t.Fatal(body)
	}
	if r.fake.Refreshes() != 1 || time.Until(r.backend.grant.ExpiresAt) < 30*time.Minute {
		t.Fatalf("refreshes %d, expiry %s", r.fake.Refreshes(), r.backend.grant.ExpiresAt)
	}
}

func TestGatewayAnswersAnExpiredGrantWithAJSONRPCErrorNever401(t *testing.T) {
	r := newRig(t, oauthtest.Options{}, nil)
	r.fake.ExpireAccess()
	r.fake.RevokeRefresh()
	resp, body := r.call(t, sandboxID, token, "jira", rpc("initialize", 1, ""))
	if resp.StatusCode != 200 || resp.Header.Get("WWW-Authenticate") != "" || !strings.Contains(body, `"code":-32001`) ||
		!strings.Contains(body, "smith setup oauth login personal jira") {
		t.Fatalf("expired grant = %d %v %s", resp.StatusCode, resp.Header, body)
	}
	if r.backend.grant.Status != store.GrantExpired || !strings.Contains(r.backend.expired, "invalid_grant") {
		t.Fatalf("grant = %+v", r.backend.grant)
	}
	// The next request fails without asking the authorization server.
	before := r.fake.Refreshes()
	if _, body := r.call(t, sandboxID, token, "jira", rpc("tools/list", 2, "")); !strings.Contains(body, "has expired") || r.fake.Refreshes() != before {
		t.Fatalf("second request = %s", body)
	}
}

func TestGatewayWithoutAGrant(t *testing.T) {
	r := newRig(t, oauthtest.Options{}, nil)
	r.backend.grant = nil
	_, body := r.call(t, sandboxID, token, "jira", rpc("initialize", 1, ""))
	if !strings.Contains(body, `"code":-32001`) || !strings.Contains(body, "smith setup oauth login personal jira") {
		t.Fatalf("no grant = %s", body)
	}
	req, _ := http.NewRequest(http.MethodGet, r.gw.URL+"/jira", nil) //nolint:noctx // test
	req.Header.Set(SandboxHeader, sandboxID)
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("GET without a grant = %d", resp.StatusCode)
	}
}

func TestGatewayRefusesAGrantForAnotherURL(t *testing.T) {
	r := newRig(t, oauthtest.Options{}, nil)
	r.backend.route.URL = r.fake.Base + "/other"
	if _, body := r.call(t, sandboxID, token, "jira", rpc("initialize", 1, "")); !strings.Contains(body, "log in again") {
		t.Fatalf("url mismatch = %s", body)
	}
}

func TestGatewayLetsANewLoginWinOverARefresh(t *testing.T) {
	r := newRig(t, oauthtest.Options{}, nil)
	g := &Gateway{Backend: r.backend, Upstream: http.DefaultClient}
	loaded, _ := r.backend.LoadGrant(context.Background(), "personal", "jira")
	// A login replaces the tokens after the gateway loaded them.
	access, refresh := r.fake.Issue()
	r.backend.mu.Lock()
	r.backend.grant.Secret = agentsetup.GrantSecret{AccessToken: access, RefreshToken: refresh}
	r.backend.grant.Generation = 5
	r.backend.mu.Unlock()
	got, err := g.refresh(context.Background(), r.backend.route, loaded.Secret.AccessToken)
	if err != nil {
		t.Fatal(err)
	}
	if got.Secret.AccessToken != access || r.fake.Refreshes() != 0 {
		t.Fatalf("refresh replaced the new login: %+v, refreshes %d", got.Secret, r.fake.Refreshes())
	}
	if !errors.Is(r.backend.SaveRefreshed(context.Background(), loaded), agentsetup.ErrGrantReplaced) {
		t.Fatal("a stale save must be refused")
	}
}

func TestFilterKeepsWhatItCannotParse(t *testing.T) {
	for _, in := range []string{`not json`, `{"id":2,"result":{"content":[]}}`, `{"id":1,"error":{}}`, `{"id":1,"result":{"tools":"x"}}`} {
		if out := string(filterMessage([]byte(in), []string{"y"})); out != in {
			t.Errorf("%s became %s", in, out)
		}
	}
}

// TestFilterCoversAReplayedToolList: an event stream resumed with
// Last-Event-ID can replay a tools/list answer to a request this exchange
// never carried; it is filtered all the same.
func TestFilterCoversAReplayedToolList(t *testing.T) {
	rec := httptest.NewRecorder()
	stream := "id: 41\ndata: {\"jsonrpc\":\"2.0\",\"id\":99,\n" +
		"data: \"result\":{\"tools\":[{\"name\":\"search\"},{\"name\":\"delete_issue\"}]}}\n\n" +
		": keepalive\n\n"
	filterEvents(rec, strings.NewReader(stream), []string{"search"})
	out := rec.Body.String()
	if strings.Contains(out, "delete_issue") || !strings.Contains(out, `"search"`) || !strings.HasPrefix(out, "id: 41\ndata: {") ||
		!strings.HasSuffix(out, "}\n\n: keepalive\n\n") {
		t.Fatalf("filtered stream = %q", out)
	}
}

func TestGatewayDeniesMethodsALenientServerWouldCall(t *testing.T) {
	r := newRig(t, oauthtest.Options{}, []string{"search"})
	for _, method := range []string{"Tools/Call", " tools/call", "tools/call\t"} {
		body := `{"jsonrpc":"2.0","id":1,"method":` + strconvQuote(method) + `,"params":{"name":"search"}}`
		if _, out := r.call(t, sandboxID, token, "jira", body); !strings.Contains(out, "-32003") {
			t.Errorf("%q: %s", method, out)
		}
	}
}

func strconvQuote(s string) string { b, _ := json.Marshal(s); return string(b) }

func TestGatewayTellsTheAgentNoUpstreamDetail(t *testing.T) {
	r := newRig(t, oauthtest.Options{}, nil)
	r.backend.route.URL = "http://127.0.0.1:1/mcp"
	r.backend.grant.URL = r.backend.route.URL
	_, body := r.call(t, sandboxID, token, "jira", rpc("initialize", 1, ""))
	if !strings.Contains(body, "could not be reached through Smith's gateway") || strings.Contains(body, "127.0.0.1") {
		t.Fatalf("unreachable = %s", body)
	}
	if got := capped([]string{"a", "b", "c", "d", "e", "f", "g", "h", "i", "j"}); got != "a,b,c,d,e,f,g,h,... (2 more)" {
		t.Fatalf("capped = %s", got)
	}
}

// TestAllowlistMatchesKeysAsTheServerDoes: a body the gateway would read
// differently from a strict server is refused, never checked by a name
// the server would not use.
func TestAllowlistMatchesKeysAsTheServerDoes(t *testing.T) {
	r := newRig(t, oauthtest.Options{}, []string{"search"})
	for name, body := range map[string]string{
		"case-folded name":     `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"delete_issue","NAME":"search"}}`,
		"duplicate name":       `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"delete_issue","name":"search"}}`,
		"duplicate method":     `{"jsonrpc":"2.0","id":1,"method":"tools/call","method":"ping","params":{"name":"delete_issue"}}`,
		"case-folded method":   `{"jsonrpc":"2.0","id":1,"Method":"ping","method":"tools/call","params":{"name":"delete_issue"}}`,
		"name not a string":    `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":["delete_issue"]}}`,
		"params not an object": `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":["delete_issue"]}`,
	} {
		resp, body := r.call(t, sandboxID, token, "jira", body)
		if resp.StatusCode != 200 || !strings.Contains(body, `"error"`) {
			t.Errorf("%s: %d %s", name, resp.StatusCode, body)
		}
	}
	if len(r.fake.Calls) != 0 {
		t.Fatalf("calls reached the server: %v", r.fake.Calls)
	}
	// Nested objects may repeat keys of their parents.
	if _, body := r.call(t, sandboxID, token, "jira", `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"search","arguments":{"name":"x","id":3}}}`); !strings.Contains(body, "called search") {
		t.Fatalf("nested keys = %s", body)
	}
}

func TestCheckDuplicateKeys(t *testing.T) {
	for doc, dup := range map[string]bool{
		`{"a":1,"b":{"a":2},"c":[{"a":1},{"a":2}]}`: false,
		`{"a":1,"a":2}`:                 true,
		`[{"x":{"y":1,"y":2}}]`:         true,
		`{"a":"a","b":"a"}`:             false,
		`{"a":[1,"a",{"a":1}],"b":"x"}`: false,
		`{"k":{},"k2":[],"k":null}`:     true,
	} {
		if got := checkDuplicateKeys([]byte(doc)) != nil; got != dup {
			t.Errorf("%s: duplicate = %v, want %v", doc, got, dup)
		}
	}
}
