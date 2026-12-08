package agentsetup

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/darkodemic/smith/internal/auth/secrets"
	"github.com/darkodemic/smith/internal/mcpoauth"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/store"
)

const testSandbox = "0b6c7d1e-2f3a-4b5c-8d6e-7f8091a2b3c4"

// publishOAuthSetup publishes a setup with one MCP server behind the
// gateway and binds a sandbox to it.
func publishOAuthSetup(t *testing.T, s *Service, url string) {
	t.Helper()
	ctx := context.Background()
	home := []byte("# rules\n")
	mcp, _ := json.Marshal(map[string]any{"mcpServers": map[string]any{"jira": GatewayEntry("jira")}})
	rev := Revision{Contract: Contract, Setup: "personal", Home: []string{".agents"}, MCP: true, MCPServers: []string{"jira"},
		OAuthMCP: map[string]OAuthServer{"jira": {URL: url, Tools: []string{"search"}}},
		Files: []FileEntry{
			{Path: "home/.agents/AGENTS.md", SHA256: HashBytes(home), Size: int64(len(home)), Mode: 0o644},
			{Path: SetupMCP, SHA256: HashBytes(mcp), Size: int64(len(mcp)), Mode: 0o644},
		}}
	req := PublishRequest{Owner: "uid=1000", Origin: "laptop-1", Mode: ModeSync, Revision: rev}
	if _, err := s.Begin(ctx, req); err != nil {
		t.Fatal(err)
	}
	for _, b := range [][]byte{home, mcp} {
		if _, err := s.PutBlobs([]BlobPiece{{SHA256: HashBytes(b), Size: int64(len(b)), Data: b}}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.Commit(ctx, req); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if err := s.store.CreateSandbox(ctx, &store.Sandbox{ID: testSandbox, Name: "demo", Project: "demo", Backend: "docker-rootless",
		Profile: "container-headless", Network: "restricted-egress", ImageRef: "img", ImageDigest: "sha256:abc",
		WorkspaceVolume: "w", HomeVolume: "h", DesiredRuntimeState: "STOPPED", ObservedRuntimeState: "STOPPED",
		Policy: json.RawMessage(`{}`), CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	if err := s.store.PutSandboxSetup(ctx, &store.SandboxSetup{SandboxID: testSandbox, Setup: "personal", Source: "flag", UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
}

func grantInput() GrantInput {
	const url = "https://mcp.example/v1/mcp"
	return GrantInput{Setup: "personal", Server: "jira", URL: url, Resource: url, Issuer: "https://auth.example",
		TokenEndpoint: "https://auth.example/token", ClientID: "c1", AuthMethod: mcpoauth.AuthNone,
		Tokens: mcpoauth.Tokens{AccessToken: "at-1", RefreshToken: "rt-1", ExpiresAt: time.Now().Add(time.Hour)}}
}

func TestGrantsBelongToTheSetupOwnerAndKeepTokensInTheSecretStore(t *testing.T) {
	ctx := context.Background()
	s := newService(t)
	sec := secrets.NewMemory()
	s.SetSecretStore(sec)
	const url = "https://mcp.example/v1/mcp"
	publishOAuthSetup(t, s, url)

	if _, err := s.PutGrant(ctx, "uid=2000", grantInput()); ops.CategoryOf(err) != ops.CategoryUnauthorized {
		t.Fatalf("another account's grant: %v", err)
	}
	bad := grantInput()
	bad.TokenEndpoint = "http://auth.example/token"
	if _, err := s.PutGrant(ctx, "uid=1000", bad); err == nil {
		t.Fatal("a token endpoint in the clear must be refused")
	}
	bad = grantInput()
	bad.Resource = "https://elsewhere.example/mcp"
	if _, err := s.PutGrant(ctx, "uid=1000", bad); err == nil {
		t.Fatal("a resource on another origin must be refused")
	}
	g, err := s.PutGrant(ctx, "uid=1000", grantInput())
	if err != nil {
		t.Fatal(err)
	}
	if g.Status != store.GrantActive || g.SecretRef != GrantRef("personal", "jira") {
		t.Fatalf("grant = %+v", g)
	}
	raw, _ := json.Marshal(g)
	if strings.Contains(string(raw), "at-1") || strings.Contains(string(raw), "rt-1") {
		t.Fatalf("the grant view carries a token: %s", raw)
	}

	loaded, err := s.LoadGrant(ctx, "personal", "jira")
	if err != nil || loaded.Secret.AccessToken != "at-1" || loaded.Secret.RefreshToken != "rt-1" || loaded.Generation != 1 {
		t.Fatalf("load = %+v %v", loaded, err)
	}
	loaded.Secret.AccessToken, loaded.Secret.RefreshToken = "at-2", "rt-2"
	if err := s.SaveRefreshed(ctx, loaded); err != nil {
		t.Fatal(err)
	}
	// A refresh that loaded before a new login does not overwrite it.
	stale, _ := s.LoadGrant(ctx, "personal", "jira")
	if _, err := s.PutGrant(ctx, "uid=1000", grantInput()); err != nil {
		t.Fatal(err)
	}
	stale.Secret.AccessToken = "at-stale"
	if err := s.SaveRefreshed(ctx, stale); !errors.Is(err, ErrGrantReplaced) {
		t.Fatalf("stale save = %v", err)
	}
	if err := s.ExpireGrant(ctx, stale, "invalid_grant"); !errors.Is(err, ErrGrantReplaced) {
		t.Fatalf("stale expire = %v", err)
	}
	cur, _ := s.LoadGrant(ctx, "personal", "jira")
	if cur.Secret.AccessToken != "at-1" {
		t.Fatalf("current = %+v", cur.Secret)
	}
	if err := s.ExpireGrant(ctx, cur, "invalid_grant: revoked"); err != nil {
		t.Fatal(err)
	}
	list, err := s.Grants(ctx, "personal")
	if err != nil || len(list) != 1 || list[0].Status != store.GrantExpired || list[0].LastError != "invalid_grant: revoked" {
		t.Fatalf("list = %+v %v", list, err)
	}

	route, err := s.GatewayRoute(ctx, testSandbox, "jira")
	if err != nil || route.Setup != "personal" || route.URL != url || strings.Join(route.Tools, ",") != "search" {
		t.Fatalf("route = %+v %v", route, err)
	}
	if _, err := s.GatewayRoute(ctx, testSandbox, "github"); ops.CategoryOf(err) != ops.CategoryNotFound {
		t.Fatalf("unknown server: %v", err)
	}

	// Removing the setup takes the grant's tokens with it.
	if _, err := s.Remove(ctx, "uid=1000", "personal", true); err != nil {
		t.Fatal(err)
	}
	if _, err := sec.Current(ctx, GrantRef("personal", "jira")); !errors.Is(err, secrets.ErrNotFound) {
		t.Fatalf("grant tokens after the setup went: %v", err)
	}
}

func TestGatewayTokenIsPerSandboxAndSurvivesARestart(t *testing.T) {
	ctx := context.Background()
	sec := secrets.NewMemory()
	s := newService(t)
	s.SetSecretStore(sec)
	a, err := s.GatewayToken(ctx, testSandbox)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := s.GatewayToken(ctx, "1b6c7d1e-2f3a-4b5c-8d6e-7f8091a2b3c4")
	if a == b || !strings.HasPrefix(a, "smcp1.") || len(a) < 40 {
		t.Fatalf("tokens %q %q", a, b)
	}
	again := newService(t)
	again.SetSecretStore(sec)
	if c, _ := again.GatewayToken(ctx, testSandbox); c != a {
		t.Fatal("the token changed with a new daemon on the same secret store")
	}
}
