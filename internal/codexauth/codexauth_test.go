package codexauth

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/darkodemic/smith/internal/ops"
)

func jwt(t *testing.T, payload map[string]any) string {
	t.Helper()
	b, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	enc := base64.RawURLEncoding.EncodeToString
	return enc([]byte(`{"alg":"RS256","typ":"JWT"}`)) + "." + enc(b) + "." + enc([]byte("sig"))
}

// authJSON builds a file in the shape Codex 0.166.0 writes after
// `codex login` (spike of 16 November 2026).
func authJSON(t *testing.T, exp time.Time, issuer string) []byte {
	t.Helper()
	access := jwt(t, map[string]any{"exp": exp.Unix(), "https://api.openai.com/auth": map[string]any{"chatgpt_account_id": "acct-1", "chatgpt_user_id": "user-1", "chatgpt_plan_type": "team"},
		"https://api.openai.com/profile": map[string]any{"email": "alice@example.com", "name": "Alice"}})
	id := jwt(t, map[string]any{"exp": exp.Add(-time.Hour).Unix(), "email": "alice@example.com", "name": "Alice", "https://api.openai.com/auth": map[string]any{"chatgpt_account_id": "acct-1", "chatgpt_plan_type": "team"}})
	doc := map[string]any{"auth_mode": "chatgpt", "OPENAI_API_KEY": nil, "tokens": map[string]any{"id_token": id, "access_token": access, "refresh_token": "rt.1.SECRET-REFRESH",
		"account_id": "acct-1", "login_owner_id": "owner", "oauth_provenance": map[string]any{"issuer": issuer, "client_id": "app_test"}}, "last_refresh": "2026-11-16T15:02:18.095712643Z"}
	b, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestParseReadsTheAccountFromTheTokens(t *testing.T) {
	exp := time.Date(2026, 11, 26, 15, 2, 18, 0, time.UTC)
	raw := authJSON(t, exp, "https://auth.openai.com/")
	l, err := Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	if l.AccountID != "acct-1" || l.UserID != "user-1" || l.Email != "alice@example.com" || l.Name != "Alice" || l.Plan != "team" || !l.AccessExpiresAt.Equal(exp) ||
		l.Issuer != "https://auth.openai.com" || l.ClientID != "app_test" || l.RefreshToken() != "rt.1.SECRET-REFRESH" || string(l.Raw) != string(raw) {
		t.Fatalf("login = %+v", l)
	}
	if l.LastRefresh.Format(time.RFC3339) != "2026-11-16T15:02:18Z" {
		t.Fatalf("last refresh = %s", l.LastRefresh)
	}
	// Without a provenance the defaults apply.
	var doc map[string]any
	_ = json.Unmarshal(raw, &doc)
	delete(doc["tokens"].(map[string]any), "oauth_provenance")
	b, _ := json.Marshal(doc)
	if l, err := Parse(b); err != nil || l.Issuer != DefaultIssuer || l.ClientID != DefaultClientID {
		t.Fatalf("defaults: %+v %v", l, err)
	}
}

func TestParseRefusesWhatIsNotAChatGPTLogin(t *testing.T) {
	exp := time.Now().Add(time.Hour)
	cases := map[string]string{
		"api key":         `{"auth_mode":"apikey","OPENAI_API_KEY":"sk-x","tokens":null,"last_refresh":"2026-11-16T15:02:18Z"}`,
		"key only":        `{"OPENAI_API_KEY":"sk-x"}`,
		"no tokens":       `{"auth_mode":"chatgpt","tokens":{"id_token":"","access_token":"","refresh_token":""},"last_refresh":"2026-11-16T15:02:18Z"}`,
		"no last refresh": strings.Replace(string(authJSON(t, exp, "https://auth.openai.com")), `"last_refresh": "2026-11-16T15:02:18.095712643Z"`, `"last_refresh": ""`, 1),
		"not json":        `not json`,
		"http issuer":     string(authJSON(t, exp, "http://auth.example")),
		"token not a jwt": withAccessToken(t, authJSON(t, exp, "https://auth.openai.com"), "not-a-jwt"),
	}
	for name, raw := range cases {
		if _, err := Parse([]byte(raw)); err == nil || ops.CategoryOf(err) != ops.CategoryInvalidInput {
			t.Fatalf("%s: err = %v", name, err)
		}
	}
	if _, err := Parse([]byte(cases["api key"])); !strings.Contains(err.Error(), "openai-gateway") {
		t.Fatalf("an API key points at the gateway profile: %v", err)
	}
}

func TestRevokePostsTheRefreshTokenToTheIssuer(t *testing.T) {
	var got map[string]string
	var ua, ct string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/oauth/revoke" || r.Method != http.MethodPost {
			http.Error(w, "wrong call", http.StatusNotFound)
			return
		}
		ua, ct = r.Header.Get("User-Agent"), r.Header.Get("Content-Type")
		_ = json.NewDecoder(r.Body).Decode(&got)
		if got["token"] == "rt.1.REVOKED" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":{"message":"token already revoked"}}`))
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	c := NewWith(http.DefaultTransport, "smith/test", true)
	l := &Login{Issuer: srv.URL, ClientID: "app_test", refreshToken: "rt.1.SECRET-REFRESH"}
	if err := c.Revoke(context.Background(), l); err != nil {
		t.Fatal(err)
	}
	if got["token"] != "rt.1.SECRET-REFRESH" || got["token_type_hint"] != "refresh_token" || got["client_id"] != "app_test" || ua != "smith/test" || ct != "application/json" {
		t.Fatalf("request = %v %q %q", got, ua, ct)
	}
	l.refreshToken = "rt.1.REVOKED"
	if err := c.Revoke(context.Background(), l); err == nil || !strings.Contains(err.Error(), "401") || !strings.Contains(err.Error(), "token already revoked") || strings.Contains(err.Error(), "rt.1.") {
		t.Fatalf("a refused revoke: %v", err)
	}
	// Production refuses an http issuer.
	if err := New(nil, "smith/test").Revoke(context.Background(), &Login{Issuer: srv.URL, refreshToken: "x"}); err == nil || !strings.Contains(err.Error(), "https") {
		t.Fatalf("http issuer: %v", err)
	}
}

func withAccessToken(t *testing.T, raw []byte, token string) string {
	t.Helper()
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	doc["tokens"].(map[string]any)["access_token"] = token
	b, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
