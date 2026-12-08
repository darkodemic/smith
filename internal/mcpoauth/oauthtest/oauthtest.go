// Package oauthtest is a fake MCP server with its own OAuth authorization
// server, for tests of the MCP OAuth client and the gateway: protected
// resource and authorization server metadata, dynamic registration, an
// authorization endpoint that approves at once, a token endpoint with PKCE,
// resource checks and refresh token rotation, and a Streamable HTTP MCP
// endpoint with three tools that answers in JSON or as an event stream.
package oauthtest

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"time"
)

// Tools are the tools the fake MCP server offers.
var Tools = []string{"read_issue", "search", "delete_issue"}

// Options shape the fake.
type Options struct {
	// Localhost names the server localhost instead of 127.0.0.1, for paths
	// through the egress proxy, which refuses IP literals.
	Localhost bool
	// ExpiresIn is the access token lifetime in seconds; zero is 3600.
	ExpiresIn int
	// NoRotation keeps the refresh token unchanged on refresh.
	NoRotation bool
	// SSE answers MCP requests as an event stream instead of JSON.
	SSE bool
	// NoMetadata leaves out the protected resource metadata, as a server
	// of the March 2025 specification (Atlassian's, checked 2026-10-11)
	// does; the fake then refuses a resource indicator.
	NoMetadata bool
	// ClientAuth is the token endpoint authentication the server assigns
	// at registration (RFC 7591 lets it override the request): none
	// (default), client_secret_basic or client_secret_post, which come with
	// a secret the token endpoint then demands; any other value is handed
	// back as is, for a client that must refuse it.
	ClientAuth string
	// OmitAuthMethod leaves token_endpoint_auth_method out of the
	// registration response, so the client infers it from the secret.
	OmitAuthMethod bool
	// IssuerMismatch makes the metadata name another issuer.
	IssuerMismatch bool
	// NoS256 advertises only the plain PKCE method; NoCodeFlow only the
	// implicit response type.
	NoS256, NoCodeFlow bool
	// RefuseAuthorize makes the authorization endpoint redirect with this
	// error instead of a code.
	RefuseAuthorize string
	// WrongIss puts another issuer into the redirect's iss parameter.
	WrongIss bool
	// IssuerPath puts the issuer at a path (a tenant); the metadata then
	// sits at the RFC 8414 path-inserted location, or, with
	// OpenIDUnderPath, only at <issuer>/.well-known/openid-configuration.
	IssuerPath      string
	OpenIDUnderPath bool
	// NoChallengeScope leaves the scope out of the 401 challenge, so the
	// client falls back to the metadata's scopes.
	NoChallengeScope bool
}

// Server is a running fake.
type Server struct {
	*httptest.Server
	// Base is the server's origin; MCP is the MCP endpoint.
	Base string
	MCP  string
	opts Options

	mu        sync.Mutex
	clients   map[string]string // client_id -> redirect_uri ("*": any)
	secrets   map[string]string // client_id -> client_secret
	codes     map[string]codeGrant
	access    map[string]time.Time
	refresh   map[string]bool
	refreshes int
	// Calls records the tool names of tools/call requests that reached the
	// server, and Auth the last Authorization header the MCP endpoint saw.
	Calls []string
	Auth  string
	// refuseAll makes mcp refuse every token (RefuseAccess).
	refuseAll bool
	// Sandboxes records any X-Smith-Sandbox header that reached the server,
	// which must never happen.
	Sandboxes     []string
	registrations int
	tokenAuth     string
	lastScope     string
}

// Registrations counts dynamic registrations.
func (s *Server) Registrations() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.registrations
}

// TokenAuth is how the last token request authenticated: none, basic or
// post.
func (s *Server) TokenAuth() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.tokenAuth
}

// LastScope is the scope of the last authorization request.
func (s *Server) LastScope() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lastScope
}

type codeGrant struct {
	client, redirect, challenge, resource string
}

// New starts a fake.
func New(opts Options) *Server {
	s := &Server{opts: opts, clients: map[string]string{}, secrets: map[string]string{}, codes: map[string]codeGrant{}, access: map[string]time.Time{}, refresh: map[string]bool{}}
	mux := http.NewServeMux()
	mux.HandleFunc("/.well-known/oauth-protected-resource/mcp", s.prm)
	switch {
	case opts.IssuerPath == "":
		mux.HandleFunc("/.well-known/oauth-authorization-server", s.metadata)
	case opts.OpenIDUnderPath:
		mux.HandleFunc(opts.IssuerPath+"/.well-known/openid-configuration", s.metadata)
	default:
		mux.HandleFunc("/.well-known/oauth-authorization-server"+opts.IssuerPath, s.metadata)
	}
	mux.HandleFunc("/register", s.register)
	mux.HandleFunc("/authorize", s.authorize)
	mux.HandleFunc("/token", s.token)
	mux.HandleFunc("/mcp", s.mcp)
	s.Server = httptest.NewServer(mux)
	s.Base = s.URL
	if opts.Localhost {
		s.Base = strings.Replace(s.URL, "127.0.0.1", "localhost", 1)
	}
	s.MCP = s.Base + "/mcp"
	return s
}

// Issuer is the authorization server's issuer: the origin, or the origin
// plus IssuerPath.
func (s *Server) Issuer() string {
	return s.Base + s.opts.IssuerPath
}

// Preregister makes id a known public client that may use any redirect
// URI, as a client registered with the provider beforehand.
func (s *Server) Preregister(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.clients[id] = "*"
}

// Refreshes counts successful refresh grants.
func (s *Server) Refreshes() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.refreshes
}

// RefuseAccess makes the MCP endpoint refuse every token, valid or not,
// while on: a server that flaps or has lost its session store.
func (s *Server) RefuseAccess(on bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.refuseAll = on
}

// ExpireAccess makes every access token issued so far invalid.
func (s *Server) ExpireAccess() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.access = map[string]time.Time{}
}

// RevokeRefresh makes every refresh token issued so far invalid.
func (s *Server) RevokeRefresh() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.refresh = map[string]bool{}
}

// Issue mints a token pair directly, for tests that do not run a login.
func (s *Server) Issue() (access, refresh string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.issueLocked()
}

func (s *Server) issueLocked() (string, string) {
	a, r := random(), random()
	exp := s.opts.ExpiresIn
	if exp == 0 {
		exp = 3600
	}
	s.access[a] = time.Now().Add(time.Duration(exp) * time.Second)
	s.refresh[r] = true
	return a, r
}

func random() string {
	b := make([]byte, 18)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func (s *Server) prm(w http.ResponseWriter, r *http.Request) {
	if s.opts.NoMetadata {
		http.NotFound(w, r)
		return
	}
	writeJSON(w, 200, map[string]any{"resource": s.MCP, "authorization_servers": []string{s.Issuer()}, "scopes_supported": []string{"read", "write"}})
}

func (s *Server) metadata(w http.ResponseWriter, _ *http.Request) {
	issuer := s.Issuer()
	if s.opts.IssuerMismatch {
		issuer = "https://other.example"
	}
	pkce, responses := []string{"S256"}, []string{"code"}
	if s.opts.NoS256 {
		pkce = []string{"plain"}
	}
	if s.opts.NoCodeFlow {
		responses = []string{"token"}
	}
	auth := s.opts.ClientAuth
	if auth == "" {
		auth = "none"
	}
	writeJSON(w, 200, map[string]any{
		"issuer": issuer, "authorization_endpoint": s.Base + "/authorize", "token_endpoint": s.Base + "/token",
		"registration_endpoint": s.Base + "/register", "code_challenge_methods_supported": pkce,
		"response_types_supported": responses, "token_endpoint_auth_methods_supported": []string{auth},
	})
}

func (s *Server) register(w http.ResponseWriter, r *http.Request) {
	var req struct {
		RedirectURIs []string `json:"redirect_uris"`
		AuthMethod   string   `json:"token_endpoint_auth_method"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || len(req.RedirectURIs) != 1 || req.AuthMethod != "none" {
		writeJSON(w, 400, map[string]string{"error": "invalid_client_metadata"})
		return
	}
	id := "client-" + random()
	method := s.opts.ClientAuth
	if method == "" {
		method = "none"
	}
	resp := map[string]any{"client_id": id, "redirect_uris": req.RedirectURIs}
	if !s.opts.OmitAuthMethod {
		resp["token_endpoint_auth_method"] = method
	}
	s.mu.Lock()
	s.clients[id] = req.RedirectURIs[0]
	s.registrations++
	if method == "client_secret_basic" || method == "client_secret_post" {
		secret := "s3cret+" + random() + "%/&=" // characters the basic scheme must form-encode (a bare + would decode as a space)
		s.secrets[id] = secret
		resp["client_secret"] = secret
	}
	s.mu.Unlock()
	writeJSON(w, 201, resp)
}

func (s *Server) authorize(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	s.mu.Lock()
	redirect, ok := s.clients[q.Get("client_id")]
	s.lastScope = q.Get("scope")
	s.mu.Unlock()
	if redirect == "*" {
		redirect = q.Get("redirect_uri")
	}
	if !ok || redirect != q.Get("redirect_uri") || q.Get("code_challenge_method") != "S256" || q.Get("response_type") != "code" {
		http.Error(w, "bad authorization request", 400)
		return
	}
	u, _ := url.Parse(redirect)
	rq := u.Query()
	rq.Set("state", q.Get("state"))
	iss := s.Issuer()
	if s.opts.WrongIss {
		iss = "https://other.example"
	}
	rq.Set("iss", iss)
	if s.opts.RefuseAuthorize != "" {
		rq.Set("error", s.opts.RefuseAuthorize)
		rq.Set("error_description", "the user said no")
	} else {
		code := random()
		s.mu.Lock()
		s.codes[code] = codeGrant{client: q.Get("client_id"), redirect: redirect, challenge: q.Get("code_challenge"), resource: q.Get("resource")}
		s.mu.Unlock()
		rq.Set("code", code)
	}
	u.RawQuery = rq.Encode()
	http.Redirect(w, r, u.String(), http.StatusFound) //nolint:gosec // G710: a test fake sends the browser stand-in to the loopback callback a preregistered client named
}

func (s *Server) token(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		writeJSON(w, 400, map[string]string{"error": "invalid_request"})
		return
	}
	f := r.PostForm
	s.mu.Lock()
	defer s.mu.Unlock()
	// Client authentication: a client with a secret proves it with the
	// basic scheme (both parts form-encoded, RFC 6749 §2.3.1) or in the
	// form; a public client only names itself.
	clientID, auth := f.Get("client_id"), "none"
	if u, p, ok := r.BasicAuth(); ok {
		id, err1 := url.QueryUnescape(u)
		secret, err2 := url.QueryUnescape(p)
		if err1 != nil || err2 != nil || s.secrets[id] == "" || s.secrets[id] != secret {
			writeJSON(w, 401, map[string]string{"error": "invalid_client"})
			return
		}
		clientID, auth = id, "basic"
	} else if secret := f.Get("client_secret"); secret != "" {
		if s.secrets[clientID] == "" || s.secrets[clientID] != secret {
			writeJSON(w, 401, map[string]string{"error": "invalid_client"})
			return
		}
		auth = "post"
	} else if s.secrets[clientID] != "" {
		writeJSON(w, 401, map[string]string{"error": "invalid_client", "error_description": "the client must authenticate"})
		return
	}
	s.tokenAuth = auth
	// A server with resource metadata wants its resource named; one
	// without it, like Atlassian's, knows no resource indicators, and the
	// fake refuses one to prove the client sends none.
	want := s.MCP
	if s.opts.NoMetadata {
		want = ""
	}
	if _, sent := f["resource"]; f.Get("resource") != want || s.opts.NoMetadata && sent {
		writeJSON(w, 400, map[string]string{"error": "invalid_target"})
		return
	}
	var newRefresh string
	switch f.Get("grant_type") {
	case "authorization_code":
		g, ok := s.codes[f.Get("code")]
		delete(s.codes, f.Get("code"))
		sum := sha256.Sum256([]byte(f.Get("code_verifier")))
		if !ok || g.client != clientID || g.redirect != f.Get("redirect_uri") || g.resource != want ||
			base64.RawURLEncoding.EncodeToString(sum[:]) != g.challenge {
			writeJSON(w, 400, map[string]string{"error": "invalid_grant"})
			return
		}
	case "refresh_token":
		old := f.Get("refresh_token")
		if !s.refresh[old] {
			writeJSON(w, 400, map[string]string{"error": "invalid_grant", "error_description": "refresh token is not active"})
			return
		}
		s.refreshes++
		if s.opts.NoRotation {
			newRefresh = old
		} else {
			delete(s.refresh, old)
		}
	default:
		writeJSON(w, 400, map[string]string{"error": "unsupported_grant_type"})
		return
	}
	a, rt := s.issueLocked()
	if newRefresh != "" {
		delete(s.refresh, rt)
		rt = ""
	}
	exp := s.opts.ExpiresIn
	if exp == 0 {
		exp = 3600
	}
	resp := map[string]any{"access_token": a, "token_type": "Bearer", "expires_in": exp}
	if rt != "" {
		resp["refresh_token"] = rt
	}
	writeJSON(w, 200, resp)
}

func (s *Server) mcp(w http.ResponseWriter, r *http.Request) {
	auth := r.Header.Get("Authorization")
	s.mu.Lock()
	s.Auth = auth
	if v := r.Header.Get("X-Smith-Sandbox"); v != "" {
		s.Sandboxes = append(s.Sandboxes, v)
	}
	exp, ok := s.access[strings.TrimPrefix(auth, "Bearer ")]
	refuse := s.refuseAll
	s.mu.Unlock()
	if refuse || !ok || time.Now().After(exp) {
		challenge := fmt.Sprintf(`Bearer resource_metadata="%s/.well-known/oauth-protected-resource/mcp", scope="read"`, s.Base)
		if s.opts.NoChallengeScope {
			challenge = fmt.Sprintf(`Bearer resource_metadata="%s/.well-known/oauth-protected-resource/mcp"`, s.Base)
		}
		w.Header().Set("WWW-Authenticate", challenge)
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if r.Method == http.MethodGet {
		http.Error(w, "no server stream", http.StatusMethodNotAllowed)
		return
	}
	if r.Method == http.MethodDelete {
		w.WriteHeader(http.StatusOK)
		return
	}
	body, _ := io.ReadAll(r.Body)
	var msg struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
		Params struct {
			Name string `json:"name"`
		} `json:"params"`
	}
	if err := json.Unmarshal(body, &msg); err != nil {
		writeJSON(w, 400, map[string]string{"error": "parse"})
		return
	}
	if len(msg.ID) == 0 {
		w.WriteHeader(http.StatusAccepted)
		return
	}
	var result any
	switch msg.Method {
	case "initialize":
		w.Header().Set("Mcp-Session-Id", "session-1")
		result = map[string]any{"protocolVersion": "2025-06-18", "capabilities": map[string]any{"tools": map[string]any{}}, "serverInfo": map[string]any{"name": "fake", "version": "1"}}
	case "tools/list":
		tools := make([]map[string]any, 0, len(Tools))
		for _, t := range Tools {
			tools = append(tools, map[string]any{"name": t, "inputSchema": map[string]any{"type": "object"}})
		}
		result = map[string]any{"tools": tools}
	case "tools/call":
		s.mu.Lock()
		s.Calls = append(s.Calls, msg.Params.Name)
		s.mu.Unlock()
		result = map[string]any{"content": []map[string]any{{"type": "text", "text": "called " + msg.Params.Name}}}
	default:
		result = map[string]any{}
	}
	out, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": msg.ID, "result": result})
	if s.opts.SSE {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(200)
		_, _ = fmt.Fprintf(w, "event: message\nid: 1\ndata: %s\n\n", out)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(out)
}

// FollowAuthorize stands in for the operator's browser: it opens the
// authorization URL and follows the redirect to the loopback callback.
func FollowAuthorize(authURL string) error {
	resp, err := http.Get(authURL) //nolint:gosec // G107: a test fake's own URL
	if err != nil {
		return err
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	return resp.Body.Close()
}
