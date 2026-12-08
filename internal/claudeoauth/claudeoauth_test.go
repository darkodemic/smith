package claudeoauth

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

const credentialsFile = `{"claudeAiOauth":{"accessToken":"sk-ant-oat01-ACCESS","refreshToken":"sk-ant-ort01-REFRESH","expiresAt":1760000000000,
"refreshTokenExpiresAt":1762500000000,"scopes":["user:inference","user:profile"],"subscriptionType":"team","rateLimitTier":"default_claude_max_5x"},
"mcpOAuth":{"other":"ignored"}}`

const configFile = `{"numStartups":3,"oauthAccount":{"accountUuid":"acc-1","organizationUuid":"org-1","emailAddress":"a@example.com",
"organizationName":"Example","organizationType":"claude_team","seatTier":"team_tier_1"}}`

func TestFromFilesKeepsTheAccountBlockAsWritten(t *testing.T) {
	c, err := FromFiles([]byte(credentialsFile), []byte(configFile))
	if err != nil {
		t.Fatal(err)
	}
	if c.OAuth.RefreshToken != "sk-ant-ort01-REFRESH" || c.OAuth.SubscriptionType != "team" || len(c.OAuth.Scopes) != 2 {
		t.Fatalf("oauth = %+v", c.OAuth)
	}
	a, err := c.AccountInfo()
	if err != nil || a.AccountUUID != "acc-1" || a.OrganizationUUID != "org-1" || a.EmailAddress != "a@example.com" {
		t.Fatalf("account = %+v %v", a, err)
	}
	// Fields Smith does not read travel unchanged, because the sandbox gets
	// the same block.
	if !strings.Contains(string(c.Account), `"seatTier":"team_tier_1"`) {
		t.Fatalf("account block = %s", c.Account)
	}
	b, err := c.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	back, err := Parse(b)
	if err != nil || back.OAuth.AccessToken != c.OAuth.AccessToken || back.OAuth.RefreshToken != c.OAuth.RefreshToken {
		t.Fatalf("round trip: %+v %v", back, err)
	}
	if ba, _ := back.AccountInfo(); ba != a || !strings.Contains(string(back.Account), `"seatTier":"team_tier_1"`) {
		t.Fatalf("round trip account = %s", back.Account)
	}
	if got := c.OAuth.LoginExpiry(); !got.Equal(time.UnixMilli(1762500000000)) {
		t.Fatalf("login expiry = %v", got)
	}
}

func TestValidateRefusesIncompleteLogins(t *testing.T) {
	cases := map[string]struct{ creds, config, want string }{
		"no login":           {`{"other":{}}`, configFile, "claudeAiOauth"},
		"setup token":        {`{"claudeAiOauth":{"accessToken":"sk-ant-oat01-X","expiresAt":1}}`, configFile, "--credential setup-token"},
		"no expiry":          {`{"claudeAiOauth":{"accessToken":"a","refreshToken":"r"}}`, configFile, "expiry"},
		"no account":         {credentialsFile, `{"numStartups":1}`, "no oauthAccount"},
		"account without id": {credentialsFile, `{"oauthAccount":{"emailAddress":"a@example.com"}}`, "names no account"},
		"control characters": {`{"claudeAiOauth":{"accessToken":"a\nb","refreshToken":"r","expiresAt":1}}`, configFile, "control characters"},
		"not json":           {`nope`, configFile, "not JSON"},
	}
	for name, tc := range cases {
		_, err := FromFiles([]byte(tc.creds), []byte(tc.config))
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err = %v, want %q", name, err, tc.want)
		}
	}
}

func testClient(t *testing.T, h http.HandlerFunc) (*Client, *httptest.Server) {
	t.Helper()
	srv := httptest.NewTLSServer(h)
	t.Cleanup(srv.Close)
	return NewWith(Endpoints{Token: srv.URL + "/v1/oauth/token", Profile: srv.URL + "/api/oauth/profile"}, srv.Client().Transport, "smith/test"), srv
}

func TestProfileReadsAccountAndOrganization(t *testing.T) {
	c, _ := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/oauth/profile" || r.Header.Get("Authorization") != "Bearer ACCESS" || r.Header.Get("User-Agent") != "smith/test" {
			t.Errorf("request = %s %v", r.URL.Path, r.Header)
		}
		_, _ = w.Write([]byte(`{"account":{"uuid":"acc-1","email":"a@example.com","full_name":"A"},"organization":{"uuid":"org-1","name":"Example","organization_type":"claude_team","rate_limit_tier":"default_raven"}}`))
	})
	p, err := c.Profile(context.Background(), "ACCESS")
	if err != nil {
		t.Fatal(err)
	}
	if p.AccountUUID != "acc-1" || p.Email != "a@example.com" || p.OrganizationUUID != "org-1" || p.OrganizationType != "claude_team" {
		t.Fatalf("profile = %+v", p)
	}
}

func TestProfileRefusedTokenSaysSignInAgain(t *testing.T) {
	c, _ := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"type":"error","error":{"type":"authentication_error","message":"OAuth access token has been revoked."}}`))
	})
	if _, err := c.Profile(context.Background(), "OLD"); err == nil || !strings.Contains(err.Error(), "sign in again") {
		t.Fatalf("err = %v", err)
	}
}

func TestRefreshRotatesAndKeepsWhatTheAnswerOmits(t *testing.T) {
	var body map[string]string
	c, _ := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.Header.Get("Content-Type") != "application/json" {
			t.Errorf("request = %s %v", r.Method, r.Header)
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"access_token":"NEW-ACCESS","refresh_token":"NEW-REFRESH","expires_in":28800,"refresh_token_expires_in":2000000,
"scope":"user:inference user:profile user:mcp_servers","token_type":"Bearer","account":{"uuid":"acc-1","email_address":"a@example.com"},"organization":{"uuid":"org-1","name":"Example"}}`))
	})
	start := time.Date(2026, 10, 22, 12, 0, 0, 0, time.UTC)
	c.now = func() time.Time { return start }
	old := OAuth{AccessToken: "OLD", RefreshToken: "OLD-REFRESH", ExpiresAt: 1, RefreshTokenExpiresAt: 5, Scopes: []string{"user:inference"},
		SubscriptionType: "team", RateLimitTier: "tier"}
	r, err := c.Refresh(context.Background(), old)
	if err != nil {
		t.Fatal(err)
	}
	if body["grant_type"] != "refresh_token" || body["refresh_token"] != "OLD-REFRESH" || body["client_id"] != ClientID || body["scope"] != "user:inference" {
		t.Fatalf("body = %v", body)
	}
	n := r.OAuth
	if n.AccessToken != "NEW-ACCESS" || n.RefreshToken != "NEW-REFRESH" || n.SubscriptionType != "team" || n.RateLimitTier != "tier" || len(n.Scopes) != 3 {
		t.Fatalf("refreshed = %+v", n)
	}
	if !n.AccessExpiry().Equal(start.Add(8*time.Hour)) || !n.LoginExpiry().Equal(start.Add(2000000*time.Second)) {
		t.Fatalf("expiries = %v %v", n.AccessExpiry(), n.LoginExpiry())
	}
	if r.AccountUUID != "acc-1" || r.OrganizationUUID != "org-1" || r.Email != "a@example.com" || r.OrganizationName != "Example" {
		t.Fatalf("identity = %+v", r)
	}
}

func TestRefreshErrorsAreClassifiedByTheRFCCodeOnly(t *testing.T) {
	cases := []struct {
		status        int
		body          string
		grant, client bool
	}{
		{400, `{"error":"invalid_grant","error_description":"Refresh token not found or invalid"}`, true, false},
		{400, `{"error":"invalid_client"}`, false, true},
		{400, `{"type":"error","error":{"type":"invalid_request_error","message":"invalid_grant"}}`, false, false},
		{503, `upstream down`, false, false},
	}
	for _, tc := range cases {
		c, _ := testClient(t, func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(tc.status)
			_, _ = w.Write([]byte(tc.body))
		})
		_, err := c.Refresh(context.Background(), OAuth{RefreshToken: "R"})
		var te *TokenError
		if !errors.As(err, &te) || te.InvalidGrant() != tc.grant || te.InvalidClient() != tc.client {
			t.Errorf("%d %s: err = %v", tc.status, tc.body, err)
		}
	}
}

func TestClientStaysOnTheEndpointHosts(t *testing.T) {
	c, srv := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "https://elsewhere.example/steal", http.StatusFound)
	})
	// A redirect is never followed, so the bearer token cannot travel on.
	if _, err := c.Profile(context.Background(), "ACCESS"); err == nil || !strings.Contains(err.Error(), "302") {
		t.Fatalf("redirect: %v", err)
	}
	c.ep.Profile = "https://elsewhere.example/api/oauth/profile"
	if _, err := c.Profile(context.Background(), "ACCESS"); err == nil || !strings.Contains(err.Error(), "not one of the Anthropic endpoints") {
		t.Fatalf("other host: %v", err)
	}
	c.ep.Profile = strings.Replace(srv.URL, "https://", "http://", 1) + "/api/oauth/profile"
	if _, err := c.Profile(context.Background(), "ACCESS"); err == nil || !strings.Contains(err.Error(), "not one of the Anthropic endpoints") {
		t.Fatalf("plain http: %v", err)
	}
}

func TestDefaultClientUsesAnthropicHosts(t *testing.T) {
	c := New(nil, "smith/test")
	if !c.allowed["platform.claude.com"] || !c.allowed["api.anthropic.com"] || len(c.allowed) != 2 {
		t.Fatalf("allowed = %v", c.allowed)
	}
}

func TestRevokeSendsTheRefreshTokenToTheTokenURL(t *testing.T) {
	var body map[string]string
	var path string
	c, _ := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		path = r.URL.Path
		_ = json.NewDecoder(r.Body).Decode(&body)
		w.WriteHeader(http.StatusOK)
	})
	if err := c.Revoke(context.Background(), "REFRESH"); err != nil {
		t.Fatal(err)
	}
	if path != "/v1/oauth/token/revoke" || body["token"] != "REFRESH" || body["token_type_hint"] != "refresh_token" || body["client_id"] != ClientID {
		t.Fatalf("path = %s, body = %v", path, body)
	}
	c, _ = testClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":"invalid_grant"}`))
	})
	var te *TokenError
	if err := c.Revoke(context.Background(), "SPENT"); !errors.As(err, &te) || !te.InvalidGrant() {
		t.Fatalf("refused revoke: %v", err)
	}
}

func TestSandboxCredentialsNeverCarryTheRefreshToken(t *testing.T) {
	c, err := FromFiles([]byte(credentialsFile), []byte(configFile))
	if err != nil {
		t.Fatal(err)
	}
	b, err := c.SandboxCredentials()
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "REFRESH") || strings.Contains(string(b), "refreshToken") || !strings.Contains(string(b), `"accessToken":"sk-ant-oat01-ACCESS"`) ||
		!strings.Contains(string(b), `"subscriptionType":"team"`) {
		t.Fatalf("sandbox credentials = %s", b)
	}
	if c.OAuth.RefreshToken == "" {
		t.Fatal("SandboxCredentials changed the credential itself")
	}
}

// The shape of the spike's answer (S4), cut down: limits[] is canonical.
const usageAnswer = `{"five_hour":{"utilization":12,"resets_at":"2026-10-22T18:00:00Z"},"seven_day":{"utilization":40,"resets_at":"2026-10-27T07:00:00Z"},
"limits":[{"kind":"weekly_scoped","group":"g","percent":20,"severity":"normal","resets_at":"2026-10-27T07:00:00Z","scope":{"model":{"display_name":"Fable"}},"is_active":true},
{"kind":"session","group":"g","percent":12,"severity":"normal","resets_at":"2026-10-22T18:00:00Z","is_active":true},
{"kind":"weekly_all","group":"g","percent":41,"severity":"warning","resets_at":"2026-10-27T07:00:00Z","is_active":true}],"extra_usage":{"is_enabled":false}}`

func TestUsageReadsTheLimitsAndAsksWithTheBetaHeader(t *testing.T) {
	c, srv := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/oauth/usage" || r.Header.Get("anthropic-beta") != OAuthBeta || r.Header.Get("Authorization") != "Bearer ACCESS" {
			t.Errorf("request = %s %v", r.URL.Path, r.Header)
		}
		_, _ = w.Write([]byte(usageAnswer))
	})
	c.ep.Usage = srv.URL + "/api/oauth/usage"
	c.allowed[strings.TrimPrefix(srv.URL, "https://")] = true
	u, err := c.Usage(context.Background(), "ACCESS")
	if err != nil {
		t.Fatal(err)
	}
	if len(u.Windows) != 3 {
		t.Fatalf("windows = %+v", u.Windows)
	}
	SortWindows(u.Windows)
	if u.Windows[0].Kind != WindowSession || u.Windows[1].Kind != WindowWeeklyAll || u.Windows[1].Percent != 41 || u.Windows[1].Severity != "warning" ||
		u.Windows[2].Label != "Fable" || u.Windows[2].ResetsAt == nil || u.Windows[2].ResetsAt.Format(time.RFC3339) != "2026-10-27T07:00:00Z" {
		t.Fatalf("windows = %+v", u.Windows)
	}
}

func TestUsageFallsBackToTheOlderBlocksAndReports429(t *testing.T) {
	u, err := ParseUsage([]byte(`{"five_hour":{"utilization":12.5,"resets_at":"2026-10-22T18:00:00Z"},"seven_day":{"utilization":40,"resets_at":null}}`))
	if err != nil || len(u.Windows) != 2 || u.Windows[0].Kind != WindowSession || u.Windows[0].Percent != 12.5 || u.Windows[1].ResetsAt != nil {
		t.Fatalf("legacy = %+v %v", u, err)
	}
	c, srv := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "120")
		w.WriteHeader(http.StatusTooManyRequests)
	})
	c.ep.Usage = srv.URL + "/api/oauth/usage"
	var ue *UsageError
	if _, err := c.Usage(context.Background(), "ACCESS"); !errors.As(err, &ue) || ue.Status != 429 || ue.RetryAfter != 2*time.Minute {
		t.Fatalf("429: %v", err)
	}
	if got := ParseTime(json.RawMessage(`1761156000`)); got == nil || got.Unix() != 1761156000 {
		t.Fatalf("epoch = %v", got)
	}
}
