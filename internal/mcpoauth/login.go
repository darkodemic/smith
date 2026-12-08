package mcpoauth

import (
	"bufio"
	"context"
	"fmt"
	"html"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/darkodemic/smith/internal/ops"
)

// Login runs the authorization code flow for one MCP server on the
// operator's device.
type Login struct {
	// HTTP talks to the MCP and authorization servers.
	HTTP *http.Client
	// URL is the MCP server.
	URL string
	// Scope overrides the scope; empty takes the server's challenge, then
	// the scopes the metadata lists.
	Scope string
	// ClientID is a client registered beforehand; empty registers one.
	ClientID string
	// ClientName is shown by the authorization server's consent screen.
	ClientName string
	// Present shows the operator the authorization URL (and may open a
	// browser).
	Present func(authURL string) error
	// Paste, when set, is read for a redirect URL the operator copies from
	// a browser that cannot reach this device's loopback address.
	Paste io.Reader
	// Timeout bounds the wait for the operator; zero is ten minutes.
	Timeout time.Duration
	// RequestedScope is the scope the authorization request asks for, set
	// before Present is called so the operator can see it.
	RequestedScope string
}

// Result is a completed login.
type Result struct {
	Discovery *Discovery
	Client    *Client
	Tokens    *Tokens
}

type callback struct {
	code, state, iss, err string
}

// Run performs discovery, registration, the browser step and the code
// exchange.
func (l *Login) Run(ctx context.Context) (*Result, error) {
	c := l.HTTP
	if c == nil {
		c = &http.Client{Timeout: 30 * time.Second}
	}
	d, err := Discover(ctx, c, l.URL)
	if err != nil {
		return nil, err
	}
	scope := l.Scope
	if scope == "" {
		scope = d.Scope
	}
	if scope == "" {
		scope = strings.Join(d.ScopesSupported, " ")
	}
	l.RequestedScope = scope

	ln, err := (&net.ListenConfig{}).Listen(ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		return nil, ops.Wrap(ops.CategoryBackend, err, "cannot listen on a loopback port for the redirect")
	}
	defer func() { _ = ln.Close() }()
	redirectURI := fmt.Sprintf("http://127.0.0.1:%d/callback", ln.Addr().(*net.TCPAddr).Port)

	var cl *Client
	if l.ClientID != "" {
		cl = &Client{ID: l.ClientID, AuthMethod: AuthNone}
	} else if cl, err = Register(ctx, c, d, redirectURI, l.ClientName, scope); err != nil {
		return nil, err
	}

	verifier, challenge, err := NewPKCE()
	if err != nil {
		return nil, err
	}
	state, err := randomString(24)
	if err != nil {
		return nil, err
	}
	authURL, err := url.Parse(d.AuthorizationEndpoint)
	if err != nil {
		return nil, ops.Wrap(ops.CategoryBackend, err, "bad authorization endpoint")
	}
	q := authURL.Query()
	q.Set("response_type", "code")
	q.Set("client_id", cl.ID)
	q.Set("redirect_uri", redirectURI)
	q.Set("state", state)
	q.Set("code_challenge", challenge)
	q.Set("code_challenge_method", "S256")
	if d.Resource != "" {
		q.Set("resource", d.Resource)
	}
	if scope != "" {
		q.Set("scope", scope)
	}
	authURL.RawQuery = q.Encode()

	got := make(chan callback, 2)
	srv := &http.Server{
		ReadHeaderTimeout: 10 * time.Second,
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/callback" {
				http.NotFound(w, r)
				return
			}
			cb := fromQuery(r.URL.Query())
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			if cb.state != state {
				// Not this login's redirect (another local process, or an
				// old tab): the login keeps waiting for its own.
				w.WriteHeader(http.StatusBadRequest)
				_, _ = io.WriteString(w, "<!doctype html><title>Smith</title><p>This address does not belong to the login in progress.</p>")
				return
			}
			msg := "Smith received the authorization. You can close this tab."
			if cb.err != "" {
				msg = "The authorization server refused: " + cb.err
			}
			_, _ = io.WriteString(w, "<!doctype html><title>Smith</title><p>"+html.EscapeString(msg)+"</p>")
			select {
			case got <- cb:
			default:
			}
		}),
	}
	go func() { _ = srv.Serve(ln) }()
	defer func() { _ = srv.Close() }()
	if l.Paste != nil {
		go readPasted(l.Paste, state, got)
	}

	if err := l.Present(authURL.String()); err != nil {
		return nil, err
	}
	timeout := l.Timeout
	if timeout <= 0 {
		timeout = 10 * time.Minute
	}
	wait, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var cb callback
	select {
	case cb = <-got:
	case <-wait.Done():
		return nil, ops.New(ops.CategoryPrecondition, "no authorization arrived in time").
			WithRemediation("run the login again and finish it in the browser")
	}
	switch {
	case cb.err != "":
		return nil, ops.Newf(ops.CategoryUnauthorized, "the authorization server refused: %s", cb.err)
	case cb.iss != "" && strings.TrimSuffix(cb.iss, "/") != strings.TrimSuffix(d.Issuer, "/"):
		return nil, ops.Newf(ops.CategoryUnauthorized, "the redirect names another issuer (%s); the login is abandoned", cb.iss)
	case cb.code == "":
		return nil, ops.New(ops.CategoryUnauthorized, "the redirect carries no authorization code")
	}
	tok, err := Exchange(ctx, c, d, *cl, cb.code, redirectURI, verifier)
	if err != nil {
		return nil, err
	}
	return &Result{Discovery: d, Client: cl, Tokens: tok}, nil
}

func fromQuery(q url.Values) callback {
	cb := callback{code: q.Get("code"), state: q.Get("state"), iss: q.Get("iss")}
	if e := q.Get("error"); e != "" {
		cb.err = e
		if desc := q.Get("error_description"); desc != "" {
			cb.err += ": " + desc
		}
	}
	return cb
}

// readPasted takes the first line that is this login's redirect URL with a
// code or an error.
func readPasted(r io.Reader, state string, got chan<- callback) {
	sc := bufio.NewScanner(r)
	for sc.Scan() {
		u, err := url.Parse(strings.TrimSpace(sc.Text()))
		if err != nil {
			continue
		}
		cb := fromQuery(u.Query())
		if cb.code == "" && cb.err == "" || cb.state != state {
			continue
		}
		select {
		case got <- cb:
		default:
		}
		return
	}
}
