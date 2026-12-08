// Package mcpgateway is smithd's MCP gateway (ADR-0025 D10). An agent in a
// sandbox reaches an OAuth-protected MCP server at
// http://mcp.smith.internal/NAME; the sandbox's egress proxy hands the
// request to this gateway with the sandbox it came from, and the gateway
// sends it on with the access token of the operator's grant, so the token
// never enters the sandbox. It refreshes tokens (one refresh per grant at a
// time), enforces the setup's tool allowlist on tools/call and filters
// tools/list, and answers a missing or expired grant with a JSON-RPC error
// that says how to renew it, never with a 401 that would start the agent's
// own OAuth flow.
package mcpgateway

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/darkodemic/smith/internal/agentsetup"
	"github.com/darkodemic/smith/internal/mcpoauth"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/store"
	"github.com/darkodemic/smith/internal/uuidx"
)

// SandboxHeader carries the sandbox the egress proxy authenticated. The
// proxy removes any copy a client sends and sets its own.
const SandboxHeader = "X-Smith-Sandbox"

// Limits.
const (
	// MaxRequestBytes bounds one JSON-RPC request body.
	MaxRequestBytes = 8 << 20
	// MaxListBytes bounds a tools/list answer the gateway rewrites.
	MaxListBytes = 16 << 20
	// refreshAhead is how long before expiry a token is refreshed.
	refreshAhead = time.Minute
	// refreshTimeout bounds one refresh at the authorization server.
	refreshTimeout = 30 * time.Second
)

// JSON-RPC error codes of the gateway (implementation-defined range).
const (
	CodeNoGrant     = -32001
	CodeUpstream    = -32002
	CodeToolDenied  = -32003
	CodeInvalidBody = -32700
)

var serverRE = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// Backend is what the gateway needs from the agent setup service.
type Backend interface {
	GatewayToken(ctx context.Context, sandboxID string) (string, error)
	GatewayRoute(ctx context.Context, sandboxID, server string) (*agentsetup.GatewayRoute, error)
	LoadGrant(ctx context.Context, setup, server string) (*agentsetup.Grant, error)
	SaveRefreshed(ctx context.Context, g *agentsetup.Grant) error
	ExpireGrant(ctx context.Context, g *agentsetup.Grant, reason string) error
}

// Gateway serves the gateway's HTTP side.
type Gateway struct {
	Backend Backend
	// Upstream reaches MCP and authorization servers; in smithd it goes
	// through smith-egress with the gateway's own token.
	Upstream *http.Client
	Logger   *slog.Logger
	Now      func() time.Time

	mu    sync.Mutex
	locks map[string]*sync.Mutex
	// refused records, per grant, when the MCP server last refused a token
	// the gateway had just refreshed; until refusedFor passes, a 401 is
	// answered without another refresh, so a flapping server and a rotating
	// authorization server cannot produce a refresh storm.
	refused map[string]time.Time
}

// refusedFor is how long a grant whose fresh token was refused waits before
// the gateway refreshes it again on a 401.
const refusedFor = 5 * time.Minute

// requestHeaders are the client headers that reach the MCP server.
var requestHeaders = []string{"Accept", "Content-Type", "Mcp-Session-Id", "Mcp-Protocol-Version", "Last-Event-ID"}

// responseHeaders are the MCP server's headers that reach the client. A
// WWW-Authenticate never does: it would start the agent's own OAuth flow.
var responseHeaders = []string{"Content-Type", "Mcp-Session-Id", "Cache-Control", "Retry-After"}

func (g *Gateway) now() time.Time {
	if g.Now != nil {
		return g.Now()
	}
	return time.Now()
}

func (g *Gateway) log() *slog.Logger {
	if g.Logger != nil {
		return g.Logger
	}
	return slog.New(slog.DiscardHandler)
}

// lock is the refresh lock of one grant.
func (g *Gateway) recentlyRefused(route *agentsetup.GatewayRoute) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	at, ok := g.refused[route.Setup+"\x00"+route.Server]
	return ok && g.now().Sub(at) < refusedFor
}

func (g *Gateway) markRefused(route *agentsetup.GatewayRoute) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.refused == nil {
		g.refused = map[string]time.Time{}
	}
	g.refused[route.Setup+"\x00"+route.Server] = g.now()
}

func (g *Gateway) clearRefused(route *agentsetup.GatewayRoute) {
	g.mu.Lock()
	defer g.mu.Unlock()
	delete(g.refused, route.Setup+"\x00"+route.Server)
}

func (g *Gateway) lock(setup, server string) *sync.Mutex {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.locks == nil {
		g.locks = map[string]*sync.Mutex{}
	}
	key := setup + "\x00" + server
	l, ok := g.locks[key]
	if !ok {
		l = &sync.Mutex{}
		g.locks[key] = l
	}
	return l
}

// exchange is one request as the gateway sees it, for the log line.
type exchange struct {
	sandbox, setup, server string
	rpc                    []string
	tools                  []string
	status                 int
	note                   string
}

func (g *Gateway) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	start := g.now()
	ex := &exchange{server: strings.TrimPrefix(r.URL.Path, "/"), sandbox: r.Header.Get(SandboxHeader)}
	defer func() {
		g.log().Info("mcp gateway", "sandbox", ex.sandbox, "setup", ex.setup, "server", ex.server, "method", r.Method,
			"rpc", capped(ex.rpc), "tools", capped(ex.tools), "status", ex.status, "note", ex.note,
			"ms", g.now().Sub(start).Milliseconds())
	}()
	plain := func(status int, msg string) {
		ex.status, ex.note = status, msg
		http.Error(w, msg, status)
	}
	if !serverRE.MatchString(ex.server) || r.URL.RawQuery != "" {
		plain(http.StatusNotFound, "the gateway serves /NAME of an MCP server in the sandbox's setup")
		return
	}
	if !uuidx.Valid(ex.sandbox) {
		plain(http.StatusForbidden, "the request did not come through the sandbox's egress proxy")
		return
	}
	ctx := r.Context()
	want, err := g.Backend.GatewayToken(ctx, ex.sandbox)
	if err != nil {
		plain(http.StatusServiceUnavailable, "the gateway cannot check tokens; smithd's log has the reason")
		ex.note = err.Error()
		return
	}
	got, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || subtle.ConstantTimeCompare([]byte(got), []byte(want)) != 1 {
		plain(http.StatusForbidden, "the gateway token does not belong to this sandbox")
		return
	}
	route, err := g.Backend.GatewayRoute(ctx, ex.sandbox, ex.server)
	if err != nil {
		ex.status, ex.note = http.StatusNotFound, err.Error()
		http.Error(w, "the sandbox's setup has no OAuth MCP server "+ex.server, http.StatusNotFound)
		return
	}
	ex.setup = route.Setup

	var body []byte
	var msgs *batch
	switch r.Method {
	case http.MethodPost:
		body, err = io.ReadAll(io.LimitReader(r.Body, MaxRequestBytes+1))
		if err != nil {
			plain(http.StatusBadRequest, "the request body could not be read")
			return
		}
		if len(body) > MaxRequestBytes {
			plain(http.StatusRequestEntityTooLarge, "the request body is too large")
			return
		}
		if msgs, err = parseBatch(body); err != nil {
			ex.status = http.StatusOK
			writeRPC(w, rpcErrors(nil, CodeInvalidBody, "the request is not JSON-RPC"))
			return
		}
		ex.rpc, ex.tools = msgs.methods(), msgs.calledTools()
		if denied := msgs.deniedTools(route.Tools); len(denied) > 0 {
			ex.status, ex.note = http.StatusOK, "tool not allowed: "+strings.Join(denied, ",")
			g.rpcFail(w, msgs, CodeToolDenied, fmt.Sprintf("the setup %s does not allow the tool %s of MCP server %s", route.Setup, strings.Join(denied, ", "), route.Server))
			return
		}
	case http.MethodGet, http.MethodDelete:
	default:
		plain(http.StatusMethodNotAllowed, "the gateway takes POST, GET and DELETE")
		return
	}

	grant, err := g.grant(ctx, route)
	if err != nil {
		ex.note = err.Error()
		if r.Method == http.MethodGet {
			// No grant, no server stream; a 405 is what the transport
			// expects from a server that offers none.
			ex.status = http.StatusMethodNotAllowed
			http.Error(w, publicMessage(err, route), http.StatusMethodNotAllowed)
			return
		}
		ex.status = http.StatusOK
		code := CodeUpstream
		if errors.Is(err, errNoGrant) {
			code = CodeNoGrant
		}
		g.rpcFail(w, msgs, code, publicMessage(err, route))
		return
	}
	resp, err := g.forward(ctx, r, route, grant, body)
	if err == nil && resp.StatusCode == http.StatusUnauthorized {
		_ = resp.Body.Close()
		refusal := &grantError{fmt.Sprintf("MCP server %s refuses the grant's token; renew it with `smith setup oauth login %s %s`", route.Server, route.Setup, route.Server)}
		if g.recentlyRefused(route) {
			err = refusal
		} else if grant, err = g.refresh(ctx, route, grant.Secret.AccessToken); err == nil {
			// The token was refused before its time: refreshed once and
			// retried. A second refusal is remembered.
			resp, err = g.forward(ctx, r, route, grant, body)
			if err == nil && resp.StatusCode == http.StatusUnauthorized {
				_ = resp.Body.Close()
				g.markRefused(route)
				err = refusal
			}
		}
	}
	if err == nil && resp.StatusCode < 300 {
		g.clearRefused(route)
	}
	if err != nil {
		ex.note = err.Error()
		if r.Method == http.MethodGet {
			ex.status = http.StatusBadGateway
			http.Error(w, publicMessage(err, route), http.StatusBadGateway)
			return
		}
		ex.status = http.StatusOK
		code := CodeUpstream
		if errors.Is(err, errNoGrant) {
			code = CodeNoGrant
		}
		g.rpcFail(w, msgs, code, publicMessage(err, route))
		return
	}
	defer func() { _ = resp.Body.Close() }()
	ex.status = resp.StatusCode
	g.relay(w, resp, msgs, route.Tools)
}

// publicMessage is what the agent learns of a failure: the text of a grant
// error, which names the command that fixes it, or a fixed sentence. The
// detail (URLs, transport errors, the authorization server's words) goes
// to smithd's log only.
func publicMessage(err error, route *agentsetup.GatewayRoute) string {
	var ge *grantError
	if errors.As(err, &ge) {
		return ge.msg
	}
	return "MCP server " + route.Server + " could not be reached through Smith's gateway; smithd's log has the reason"
}

// capped joins at most a few entries of a list for a log line, so that a
// large batch cannot make one line as large as the request.
func capped(list []string) string {
	const most = 8
	if len(list) <= most {
		return strings.Join(list, ",")
	}
	return strings.Join(list[:most], ",") + fmt.Sprintf(",... (%d more)", len(list)-most)
}

// errNoGrant marks errors only a new login fixes.
var errNoGrant = errors.New("no usable grant")

type grantError struct{ msg string }

func (e *grantError) Error() string        { return e.msg }
func (e *grantError) Is(target error) bool { return target == errNoGrant }

// grant loads the route's grant and refreshes a token about to end.
func (g *Gateway) grant(ctx context.Context, route *agentsetup.GatewayRoute) (*agentsetup.Grant, error) {
	login := fmt.Sprintf("`smith setup oauth login %s %s`", route.Setup, route.Server)
	gr, err := g.Backend.LoadGrant(ctx, route.Setup, route.Server)
	switch {
	case ops.CategoryOf(err) == ops.CategoryNotFound:
		return nil, &grantError{fmt.Sprintf("setup %s has no OAuth grant for MCP server %s; log in with %s on your client", route.Setup, route.Server, login)}
	case err != nil:
		return nil, err
	case gr.Status == store.GrantExpired:
		return nil, &grantError{fmt.Sprintf("the OAuth grant of MCP server %s in setup %s has expired (%s); renew it with %s", route.Server, route.Setup, gr.LastError, login)}
	case gr.URL != route.URL:
		return nil, &grantError{fmt.Sprintf("the grant of MCP server %s was made for %s, but setup %s now names %s; log in again with %s", route.Server, gr.URL, route.Setup, route.URL, login)}
	}
	if !gr.ExpiresAt.IsZero() && g.now().Add(refreshAhead).After(gr.ExpiresAt) {
		return g.refresh(ctx, route, gr.Secret.AccessToken)
	}
	return gr, nil
}

// refresh renews a grant's access token. One refresh per grant runs at a
// time; a caller that waited finds the token another one obtained and uses
// it, so a rotating refresh token is spent once.
func (g *Gateway) refresh(ctx context.Context, route *agentsetup.GatewayRoute, stale string) (*agentsetup.Grant, error) {
	l := g.lock(route.Setup, route.Server)
	l.Lock()
	defer l.Unlock()
	// A refresh runs to its end even when the agent gives up on the
	// request: a rotating authorization server has spent the old refresh
	// token once it answers, and the new one must be stored.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), refreshTimeout)
	defer cancel()
	login := fmt.Sprintf("`smith setup oauth login %s %s`", route.Setup, route.Server)
	for attempt := 0; attempt < 2; attempt++ {
		gr, err := g.Backend.LoadGrant(ctx, route.Setup, route.Server)
		if err != nil {
			return nil, err
		}
		if gr.Status == store.GrantExpired {
			return nil, &grantError{fmt.Sprintf("the OAuth grant of MCP server %s in setup %s has expired (%s); renew it with %s", route.Server, route.Setup, gr.LastError, login)}
		}
		if gr.Secret.AccessToken != stale && (gr.ExpiresAt.IsZero() || g.now().Add(refreshAhead).Before(gr.ExpiresAt)) {
			return gr, nil
		}
		if gr.Secret.RefreshToken == "" {
			_ = g.Backend.ExpireGrant(ctx, gr, "the authorization server issued no refresh token")
			return nil, &grantError{fmt.Sprintf("the access token of MCP server %s ended and the grant has no refresh token; log in again with %s", route.Server, login)}
		}
		tok, err := mcpoauth.Refresh(ctx, g.Upstream, gr.TokenEndpoint, gr.Resource, gr.Client(), gr.Secret.RefreshToken)
		var te *mcpoauth.TokenError
		if errors.As(err, &te) && te.Revoked() {
			reason := te.Code
			if te.Description != "" {
				reason += ": " + te.Description
			}
			if xerr := g.Backend.ExpireGrant(ctx, gr, reason); errors.Is(xerr, agentsetup.ErrGrantReplaced) {
				continue
			}
			return nil, &grantError{fmt.Sprintf("the authorization server no longer honors the grant of MCP server %s (%s); renew it with %s", route.Server, reason, login)}
		}
		if err != nil {
			return nil, fmt.Errorf("the token of MCP server %s could not be refreshed: %w", route.Server, err)
		}
		gr.Secret.AccessToken = tok.AccessToken
		if tok.RefreshToken != "" {
			gr.Secret.RefreshToken = tok.RefreshToken
		}
		gr.ExpiresAt = tok.ExpiresAt
		if tok.Scope != "" {
			gr.Scope = tok.Scope
		}
		if err := g.Backend.SaveRefreshed(ctx, gr); errors.Is(err, agentsetup.ErrGrantReplaced) {
			// A login landed meanwhile; its tokens win.
			stale = ""
			continue
		} else if err != nil {
			return nil, err
		}
		return gr, nil
	}
	return nil, fmt.Errorf("the grant of MCP server %s changed during the refresh; try again", route.Server)
}

// forward sends the request to the MCP server with the grant's token.
func (g *Gateway) forward(ctx context.Context, r *http.Request, route *agentsetup.GatewayRoute, gr *agentsetup.Grant, body []byte) (*http.Response, error) {
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, r.Method, route.URL, rd)
	if err != nil {
		return nil, err
	}
	for _, h := range requestHeaders {
		if v := r.Header.Values(h); len(v) > 0 {
			req.Header[h] = slices.Clone(v)
		}
	}
	req.Header.Set("Authorization", "Bearer "+gr.Secret.AccessToken)
	// The URL is the one the operator's setup names and the grant was made
	// for; the agent chooses only the server name, which picks the route.
	resp, err := g.Upstream.Do(req) //nolint:gosec // G704: the URL is a configured or discovered endpoint, validated before use
	if err != nil {
		return nil, fmt.Errorf("MCP server %s is unreachable: %w", route.Server, err)
	}
	return resp, nil
}

// relay copies the MCP server's answer to the client, filtering tools/list
// results down to the allowlist.
func (g *Gateway) relay(w http.ResponseWriter, resp *http.Response, msgs *batch, tools []string) {
	for _, h := range responseHeaders {
		if v := resp.Header.Values(h); len(v) > 0 {
			w.Header()[h] = slices.Clone(v)
		}
	}
	ct := strings.ToLower(resp.Header.Get("Content-Type"))
	if len(tools) == 0 || resp.StatusCode != http.StatusOK {
		w.WriteHeader(resp.StatusCode)
		stream(w, resp.Body)
		return
	}
	switch {
	case strings.HasPrefix(ct, "application/json") && msgs.hasList():
		data, err := io.ReadAll(io.LimitReader(resp.Body, MaxListBytes+1))
		if err != nil || len(data) > MaxListBytes {
			g.rpcFail(w, msgs, CodeUpstream, "the MCP server's tool list could not be read")
			return
		}
		out := filterMessage(data, tools)
		w.Header().Del("Content-Length")
		w.WriteHeader(resp.StatusCode)
		_, _ = w.Write(out)
	case strings.HasPrefix(ct, "text/event-stream"):
		w.WriteHeader(resp.StatusCode)
		filterEvents(w, resp.Body, tools)
	default:
		w.WriteHeader(resp.StatusCode)
		stream(w, resp.Body)
	}
}

// stream copies a body and flushes after every read, so an event stream
// reaches the agent as it arrives.
func stream(w http.ResponseWriter, body io.Reader) {
	rc := http.NewResponseController(w)
	buf := make([]byte, 32<<10)
	for {
		n, err := body.Read(buf)
		if n > 0 {
			if _, werr := w.Write(buf[:n]); werr != nil {
				return
			}
			_ = rc.Flush()
		}
		if err != nil {
			return
		}
	}
}

// rpcFail answers every request of a batch with the same JSON-RPC error.
// A body with no request (only notifications) gets a plain 502.
func (g *Gateway) rpcFail(w http.ResponseWriter, msgs *batch, code int, msg string) {
	ids := msgs.requestIDs()
	if len(ids) == 0 {
		http.Error(w, msg, http.StatusBadGateway)
		return
	}
	out := rpcErrors(ids, code, msg)
	if !msgs.array {
		out = out[:1]
	}
	writeRPC(w, out)
}

func writeRPC(w http.ResponseWriter, msgs []json.RawMessage) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	if len(msgs) == 1 {
		_, _ = w.Write(msgs[0])
		return
	}
	data, _ := json.Marshal(msgs)
	_, _ = w.Write(data)
}

func rpcErrors(ids []json.RawMessage, code int, msg string) []json.RawMessage {
	if len(ids) == 0 {
		ids = []json.RawMessage{json.RawMessage("null")}
	}
	out := make([]json.RawMessage, 0, len(ids))
	for _, id := range ids {
		data, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "error": map[string]any{"code": code, "message": msg}})
		out = append(out, data)
	}
	return out
}
