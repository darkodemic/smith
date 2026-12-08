package mcpoauth_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/darkodemic/smith/internal/mcpoauth"
	"github.com/darkodemic/smith/internal/mcpoauth/oauthtest"
	"github.com/darkodemic/smith/internal/ops"
)

// The tests of this file cover the branches T-0021 lists: the client
// authentication methods a server may assign, discovery refusals, the
// token response shapes, and the login's own refusals.

func TestLoginUsesTheClientAuthenticationTheServerAssigns(t *testing.T) {
	for _, tc := range []struct{ method, seen string }{
		{mcpoauth.AuthBasic, "basic"},
		{mcpoauth.AuthSecretPost, "post"},
	} {
		fake := oauthtest.New(oauthtest.Options{ClientAuth: tc.method})
		res, err := login(t, fake, oauthtest.FollowAuthorize)
		if err != nil {
			fake.Close()
			t.Fatalf("%s: %v", tc.method, err)
		}
		if res.Client.AuthMethod != tc.method || res.Client.Secret == "" || fake.TokenAuth() != tc.seen {
			t.Fatalf("%s: client = %+v, token auth seen = %q", tc.method, res.Client, fake.TokenAuth())
		}
		// The refresh grant authenticates the same way.
		if _, err := mcpoauth.Refresh(context.Background(), http.DefaultClient, res.Discovery.TokenEndpoint, res.Discovery.Resource, *res.Client, res.Tokens.RefreshToken); err != nil || fake.TokenAuth() != tc.seen {
			t.Fatalf("%s: refresh = %v, auth seen = %q", tc.method, err, fake.TokenAuth())
		}
		fake.Close()
	}
}

func TestRegisterInfersBasicFromASecretAndRefusesAnUnknownMethod(t *testing.T) {
	fake := oauthtest.New(oauthtest.Options{ClientAuth: mcpoauth.AuthBasic, OmitAuthMethod: true})
	defer fake.Close()
	res, err := login(t, fake, oauthtest.FollowAuthorize)
	if err != nil || res.Client.AuthMethod != mcpoauth.AuthBasic || fake.TokenAuth() != "basic" {
		t.Fatalf("a secret without a method must mean basic: %v %+v %q", err, res, fake.TokenAuth())
	}
	odd := oauthtest.New(oauthtest.Options{ClientAuth: "private_key_jwt"})
	defer odd.Close()
	if _, err := login(t, odd, oauthtest.FollowAuthorize); err == nil || !strings.Contains(err.Error(), "does not speak") {
		t.Fatalf("an unknown method must be refused: %v", err)
	}
}

func TestDiscoverRefusesAnotherIssuerNoS256AndNoCodeFlow(t *testing.T) {
	for _, tc := range []struct {
		opts oauthtest.Options
		want string
	}{
		{oauthtest.Options{IssuerMismatch: true}, "another issuer"},
		{oauthtest.Options{NoS256: true}, "PKCE S256"},
		{oauthtest.Options{NoCodeFlow: true}, "authorization code flow"},
	} {
		fake := oauthtest.New(tc.opts)
		_, err := mcpoauth.Discover(context.Background(), http.DefaultClient, fake.MCP)
		fake.Close()
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("%+v: err = %v, want %q", tc.opts, err, tc.want)
		}
	}
}

func TestDiscoverFindsAnIssuerAtAPath(t *testing.T) {
	for _, opts := range []oauthtest.Options{
		{IssuerPath: "/tenant"},
		{IssuerPath: "/tenant", OpenIDUnderPath: true},
	} {
		fake := oauthtest.New(opts)
		d, err := mcpoauth.Discover(context.Background(), http.DefaultClient, fake.MCP)
		if err != nil {
			fake.Close()
			t.Fatalf("%+v: %v", opts, err)
		}
		if d.Issuer != fake.Issuer() || d.TokenEndpoint != fake.Base+"/token" {
			t.Fatalf("%+v: discovery = %+v", opts, d)
		}
		// The redirect names the path issuer, which the login accepts.
		if res, err := login(t, fake, oauthtest.FollowAuthorize); err != nil || res.Tokens.AccessToken == "" {
			t.Fatalf("%+v: login = %v", opts, err)
		}
		fake.Close()
	}
}

func TestDiscoverRefusesIncompleteMetadata(t *testing.T) {
	var mode string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasPrefix(r.URL.Path, "/.well-known/oauth-protected-resource"):
			servers := `["` + "http://" + r.Host + `"]`
			if mode == "no-server" {
				servers = "[]"
			}
			_, _ = w.Write([]byte(`{"resource":"http://` + r.Host + `/mcp","authorization_servers":` + servers + `}`))
		case strings.HasPrefix(r.URL.Path, "/.well-known/oauth-authorization-server") && mode == "no-endpoints":
			_, _ = w.Write([]byte(`{"issuer":"http://` + r.Host + `","authorization_endpoint":"http://` + r.Host + `/authorize"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	for _, tc := range []struct{ mode, want string }{
		{"no-server", "names no authorization server"},
		{"no-metadata", "publishes no metadata"},
		{"no-endpoints", "names no authorization or token endpoint"},
	} {
		mode = tc.mode
		_, err := mcpoauth.Discover(context.Background(), http.DefaultClient, srv.URL+"/mcp")
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("%s: err = %v, want %q", tc.mode, err, tc.want)
		}
	}
}

func TestTokenErrorsAreParsedAndRevokedIsNarrow(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":"invalid_client","error_description":"the client is gone"}`))
	}))
	defer srv.Close()
	_, err := mcpoauth.Refresh(context.Background(), http.DefaultClient, srv.URL+"/token", "", mcpoauth.Client{ID: "c", AuthMethod: mcpoauth.AuthNone}, "rt")
	var te *mcpoauth.TokenError
	if !errors.As(err, &te) || te.Status != http.StatusUnauthorized || te.Code != "invalid_client" || te.Description != "the client is gone" || !te.Revoked() {
		t.Fatalf("token error = %v", err)
	}
	if !strings.Contains(te.Error(), "401 invalid_client: the client is gone") {
		t.Fatalf("message = %q", te.Error())
	}
	for code, revoked := range map[string]bool{"invalid_grant": true, "unauthorized_client": true, "invalid_request": false, "server_error": false, "": false} {
		if got := (&mcpoauth.TokenError{Status: 400, Code: code}).Revoked(); got != revoked {
			t.Errorf("Revoked(%q) = %v", code, got)
		}
	}
}

func TestTokenResponsesMustBeBearerJSONWithAnAccessToken(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/plain":
			w.Header().Set("Content-Type", "text/plain")
			_, _ = w.Write([]byte("ok"))
			return
		case "/mac":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"access_token":"a","token_type":"MAC"}`))
		case "/empty":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"token_type":"Bearer"}`))
		case "/quoted":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"access_token":"a","token_type":"bearer","expires_in":"3600"}`))
		case "/negative":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"access_token":"a","expires_in":-5}`))
		case "/garbage":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"access_token":"a","expires_in":"soon"}`))
		case "/notype":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"access_token":"a","refresh_token":"r","scope":"read"}`))
		}
	}))
	defer srv.Close()
	cl := mcpoauth.Client{ID: "c", AuthMethod: mcpoauth.AuthNone}
	refresh := func(path string) (*mcpoauth.Tokens, error) {
		return mcpoauth.Refresh(context.Background(), http.DefaultClient, srv.URL+path, "", cl, "rt")
	}
	for path, want := range map[string]string{"/plain": "instead of JSON", "/mac": "bearer token", "/empty": "no access_token"} {
		if _, err := refresh(path); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: err = %v, want %q", path, err, want)
		}
	}
	before := time.Now()
	tok, err := refresh("/quoted")
	if err != nil || tok.ExpiresAt.Before(before.Add(3599*time.Second)) || tok.ExpiresAt.After(time.Now().Add(3601*time.Second)) {
		t.Fatalf("a quoted expires_in must count: %v %+v", err, tok)
	}
	for _, path := range []string{"/negative", "/garbage"} {
		if tok, err := refresh(path); err != nil || !tok.ExpiresAt.IsZero() {
			t.Errorf("%s: an unusable expires_in must leave ExpiresAt zero: %v %+v", path, err, tok)
		}
	}
	if tok, err := refresh("/notype"); err != nil || tok.AccessToken != "a" || tok.RefreshToken != "r" || tok.Scope != "read" {
		t.Fatalf("a response without token_type is a bearer one: %v %+v", err, tok)
	}
}

func TestLoginWithAClientIDSkipsRegistration(t *testing.T) {
	fake := oauthtest.New(oauthtest.Options{})
	defer fake.Close()
	fake.Preregister("pre-client")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	l := &mcpoauth.Login{URL: fake.MCP, ClientID: "pre-client", Present: oauthtest.FollowAuthorize, Timeout: 5 * time.Second}
	res, err := l.Run(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if res.Client.ID != "pre-client" || res.Client.AuthMethod != mcpoauth.AuthNone || fake.Registrations() != 0 || res.Tokens.AccessToken == "" {
		t.Fatalf("client = %+v, registrations = %d", res.Client, fake.Registrations())
	}
}

func TestLoginRefusesAnotherIssuerAndReportsTheServersRefusal(t *testing.T) {
	wrong := oauthtest.New(oauthtest.Options{WrongIss: true})
	defer wrong.Close()
	if _, err := login(t, wrong, oauthtest.FollowAuthorize); err == nil || !strings.Contains(err.Error(), "another issuer") || ops.CategoryOf(err) != ops.CategoryUnauthorized {
		t.Fatalf("a redirect from another issuer must be abandoned: %v", err)
	}
	denied := oauthtest.New(oauthtest.Options{RefuseAuthorize: "access_denied"})
	defer denied.Close()
	_, err := login(t, denied, oauthtest.FollowAuthorize)
	if err == nil || !strings.Contains(err.Error(), "refused: access_denied: the user said no") || ops.CategoryOf(err) != ops.CategoryUnauthorized {
		t.Fatalf("the server's refusal must be reported with its description: %v", err)
	}
}

func TestLoginTimesOutWithoutAnAuthorization(t *testing.T) {
	fake := oauthtest.New(oauthtest.Options{})
	defer fake.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	l := &mcpoauth.Login{URL: fake.MCP, ClientName: "test", Timeout: 50 * time.Millisecond, Present: func(string) error { return nil }}
	_, err := l.Run(ctx)
	if err == nil || !strings.Contains(err.Error(), "no authorization arrived in time") || ops.CategoryOf(err) != ops.CategoryPrecondition {
		t.Fatalf("err = %v", err)
	}
}

func TestLoginScopeComesFromTheFlagThenTheChallengeThenTheMetadata(t *testing.T) {
	run := func(fake *oauthtest.Server, scope string) string {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		l := &mcpoauth.Login{URL: fake.MCP, ClientName: "test", Scope: scope, Present: oauthtest.FollowAuthorize, Timeout: 5 * time.Second}
		if _, err := l.Run(ctx); err != nil {
			t.Fatal(err)
		}
		if l.RequestedScope != fake.LastScope() {
			t.Fatalf("requested %q, the server saw %q", l.RequestedScope, fake.LastScope())
		}
		return l.RequestedScope
	}
	fake := oauthtest.New(oauthtest.Options{})
	defer fake.Close()
	if got := run(fake, "write"); got != "write" {
		t.Fatalf("an explicit scope wins: %q", got)
	}
	if got := run(fake, ""); got != "read" {
		t.Fatalf("the challenge's scope comes next: %q", got)
	}
	quiet := oauthtest.New(oauthtest.Options{NoChallengeScope: true})
	defer quiet.Close()
	if got := run(quiet, ""); got != "read write" {
		t.Fatalf("without a challenge scope the metadata's scopes are asked for: %q", got)
	}
}

func TestParseBearerChallengeKeepsEscapedQuotes(t *testing.T) {
	p, ok := mcpoauth.ParseBearerChallenge(`Bearer realm="a \"quoted\" realm", scope=read`)
	if !ok || p["realm"] != `a "quoted" realm` || p["scope"] != "read" {
		t.Fatalf("params = %v %v", p, ok)
	}
}
