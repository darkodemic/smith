package mcpoauth_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/darkodemic/smith/internal/mcpoauth"
	"github.com/darkodemic/smith/internal/mcpoauth/oauthtest"
)

func login(t *testing.T, fake *oauthtest.Server, present func(string) error) (*mcpoauth.Result, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	l := &mcpoauth.Login{URL: fake.MCP, ClientName: "test", Present: present, Timeout: 5 * time.Second}
	return l.Run(ctx)
}

func TestLoginDiscoversRegistersAndRedeemsWithPKCE(t *testing.T) {
	fake := oauthtest.New(oauthtest.Options{})
	defer fake.Close()
	res, err := login(t, fake, oauthtest.FollowAuthorize)
	if err != nil {
		t.Fatal(err)
	}
	if res.Discovery.Resource != fake.MCP || res.Discovery.Issuer != fake.Base || res.Discovery.Scope != "read" {
		t.Fatalf("discovery = %+v", res.Discovery)
	}
	if res.Client.ID == "" || res.Client.AuthMethod != mcpoauth.AuthNone {
		t.Fatalf("client = %+v", res.Client)
	}
	if res.Tokens.AccessToken == "" || res.Tokens.RefreshToken == "" || res.Tokens.ExpiresAt.IsZero() {
		t.Fatalf("tokens = %+v", res.Tokens)
	}

	// The refresh grant rotates the refresh token and keeps the resource.
	next, err := mcpoauth.Refresh(context.Background(), http.DefaultClient, res.Discovery.TokenEndpoint, res.Discovery.Resource, *res.Client, res.Tokens.RefreshToken)
	if err != nil {
		t.Fatal(err)
	}
	if next.RefreshToken == "" || next.RefreshToken == res.Tokens.RefreshToken {
		t.Fatalf("refresh did not rotate: %+v", next)
	}
	_, err = mcpoauth.Refresh(context.Background(), http.DefaultClient, res.Discovery.TokenEndpoint, res.Discovery.Resource, *res.Client, res.Tokens.RefreshToken)
	var te *mcpoauth.TokenError
	if !errors.As(err, &te) || !te.Revoked() {
		t.Fatalf("a used refresh token = %v", err)
	}
}

// TestLoginWithoutResourceMetadataSendsNoResource is the Atlassian shape:
// no protected resource metadata, the server is its own authorization
// server, and no request carries a resource indicator (the fake refuses
// one), as in the reference MCP SDK.
func TestLoginWithoutResourceMetadataSendsNoResource(t *testing.T) {
	fake := oauthtest.New(oauthtest.Options{NoMetadata: true})
	defer fake.Close()
	res, err := login(t, fake, oauthtest.FollowAuthorize)
	if err != nil {
		t.Fatal(err)
	}
	if res.Discovery.Resource != "" || res.Discovery.Issuer != fake.Base || res.Discovery.TokenEndpoint != fake.Base+"/token" {
		t.Fatalf("discovery = %+v", res.Discovery)
	}
	if _, err := mcpoauth.Refresh(context.Background(), http.DefaultClient, res.Discovery.TokenEndpoint, res.Discovery.Resource, *res.Client, res.Tokens.RefreshToken); err != nil {
		t.Fatalf("refresh without a resource: %v", err)
	}
}

func TestLoginIgnoresAForeignRedirectAndWaitsForItsOwn(t *testing.T) {
	fake := oauthtest.New(oauthtest.Options{})
	defer fake.Close()
	res, err := login(t, fake, func(authURL string) error {
		// Another local process reaches the callback first.
		if err := oauthtest.FollowAuthorize(strings.Replace(authURL, "state=", "state=x", 1)); err != nil {
			return err
		}
		return oauthtest.FollowAuthorize(authURL)
	})
	if err != nil || res.Tokens.AccessToken == "" {
		t.Fatalf("login = %v", err)
	}
}

func TestTokenRequestsDoNotFollowRedirects(t *testing.T) {
	var hits int
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits++ }))
	defer other.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL+"/token", http.StatusTemporaryRedirect)
	}))
	defer srv.Close()
	_, err := mcpoauth.Refresh(context.Background(), http.DefaultClient, srv.URL+"/token", "", mcpoauth.Client{ID: "c", AuthMethod: mcpoauth.AuthNone}, "rt-secret")
	var te *mcpoauth.TokenError
	if !errors.As(err, &te) || te.Status != http.StatusTemporaryRedirect || hits != 0 {
		t.Fatalf("redirected refresh = %v, the other host saw %d requests", err, hits)
	}
}

func TestPlainHTTPOnLoopbackIsForTestsOnly(t *testing.T) {
	mcpoauth.ForTestsAllowLoopbackHTTP = false
	defer func() { mcpoauth.ForTestsAllowLoopbackHTTP = true }()
	for _, u := range []string{"http://127.0.0.1:9/token", "http://localhost/mcp"} {
		if err := mcpoauth.CheckEndpoint("x", u); err == nil {
			t.Errorf("%s accepted", u)
		}
	}
}

func TestLoginTakesAPastedRedirect(t *testing.T) {
	fake := oauthtest.New(oauthtest.Options{})
	defer fake.Close()
	pr, pw := io.Pipe()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	l := &mcpoauth.Login{URL: fake.MCP, ClientName: "test", Paste: pr, Timeout: 5 * time.Second,
		Present: func(authURL string) error {
			// The browser is elsewhere: the operator copies the address the
			// authorization server redirected to.
			c := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
			resp, err := c.Get(authURL) //nolint:noctx // test
			if err != nil {
				return err
			}
			defer func() { _ = resp.Body.Close() }()
			go func() { _, _ = pw.Write([]byte("garbage\n" + resp.Header.Get("Location") + "\n")) }()
			return nil
		}}
	res, err := l.Run(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if res.Tokens.AccessToken == "" {
		t.Fatal("no access token")
	}
}

func TestDiscoverRefusesPlainHTTPOffLoopback(t *testing.T) {
	if _, err := mcpoauth.Discover(context.Background(), http.DefaultClient, "http://mcp.example.com/mcp"); err == nil {
		t.Fatal("plain http to a remote host must be refused")
	}
}

func TestDiscoverRefusesMetadataForAnotherResource(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/.well-known/oauth-protected-resource") {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"resource":"https://elsewhere.example/mcp","authorization_servers":["https://elsewhere.example"]}`))
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()
	_, err := mcpoauth.Discover(context.Background(), http.DefaultClient, srv.URL+"/mcp")
	if err == nil || !strings.Contains(err.Error(), "another resource") {
		t.Fatalf("err = %v", err)
	}
}

func TestParseBearerChallenge(t *testing.T) {
	p, ok := mcpoauth.ParseBearerChallenge(`Bearer error="invalid_token", resource_metadata="https://x/.well-known/oauth-protected-resource", scope="a b",realm=api`)
	if !ok || p["resource_metadata"] != "https://x/.well-known/oauth-protected-resource" || p["scope"] != "a b" || p["realm"] != "api" || p["error"] != "invalid_token" {
		t.Fatalf("params = %v %v", p, ok)
	}
	if _, ok := mcpoauth.ParseBearerChallenge(`Basic realm="x"`); ok {
		t.Fatal("a Basic challenge is not a Bearer one")
	}
}

func TestS256MatchesRFC7636AppendixB(t *testing.T) {
	if got := mcpoauth.S256("dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk"); got != "E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM" {
		t.Fatalf("S256 = %s", got)
	}
}
