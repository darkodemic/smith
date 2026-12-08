//go:build integration

package integration

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/darkodemic/smith/internal/agentsetup"
	"github.com/darkodemic/smith/internal/auth"
	"github.com/darkodemic/smith/internal/controlapi"
	"github.com/darkodemic/smith/internal/mcpoauth"
	"github.com/darkodemic/smith/internal/mcpoauth/oauthtest"
	"github.com/darkodemic/smith/internal/network/egress"
	"github.com/darkodemic/smith/internal/project"
	"github.com/darkodemic/smith/internal/sandbox"
	"github.com/darkodemic/smith/internal/store"
)

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// TestIntegrationM14eGateway drives ADR-0025 D10
// through the real pieces on the host: a login against a fake authorization
// server, the grant in smithd, a real sandbox whose Claude launch carries
// the gateway token in the agent's environment only, and smith-egress's
// route for the gateway host handing requests to smithd's gateway, which
// reaches the fake MCP server through the same proxy with its own token.
// The development Docker daemon keeps containers off the host loopback, so
// the test sends the agent's requests from the host with the sandbox's own
// proxy token and gateway token, exactly as the agent would.
func TestIntegrationM14eGateway(t *testing.T) {
	fake := oauthtest.New(oauthtest.Options{Localhost: true})
	t.Cleanup(fake.Close)
	// The fake servers speak plain http on loopback; production refuses
	// that, and its proxy keeps the gateway off loopback anyway.
	mcpoauth.ForTestsAllowLoopbackHTTP = true
	t.Cleanup(func() { mcpoauth.ForTestsAllowLoopbackHTTP = false })
	proxyLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := proxyLn.Addr().(*net.TCPAddr).Port
	h := newHarnessWith(t, harnessOptions{interactive: true, sandboxProxy: true, egressPort: port})

	// smith-egress as production runs it, on the daemon's token directory,
	// with the fake server's port allowlisted and loopback allowed.
	tokenDir := sandbox.EgressTokenDir(filepath.Dir(h.sockPath))
	fakePort := fake.Listener.Addr().(*net.TCPAddr).Port
	al, err := egress.ParseAllowlist([]byte(fmt.Sprintf("schema_version: 1\nentries:\n  - host: localhost\n    ports: [%d]\n", fakePort)))
	if err != nil {
		t.Fatal(err)
	}
	audit := &syncBuffer{}
	srv, err := egress.NewServer(egress.Options{ListenAddr: "127.0.0.1:0", Allowlist: al, Tokens: egress.NewTokenStore(tokenDir),
		Audit: egress.NewAudit(audit), GatewaySocket: filepath.Join(tokenDir, egress.GatewaySocketName),
		ForTestsAllowLoopback: true, TokenReloadInterval: 200 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	pctx, stopProxy := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); _ = srv.Serve(pctx, proxyLn) }()
	t.Cleanup(func() { stopProxy(); <-done })

	var view auth.View
	h.mustCall(controlapi.MethodAuthAdd, controlapi.AuthAddParams{Alias: "claude-work", Kind: auth.TypeClaudeSubscription, Secret: "FAKE-OAUTH-TOKEN-m14e"}, &view)
	var pv map[string]any
	h.mustCall(controlapi.MethodProjectAdd, controlapi.ProjectAddParams{Name: "gw-demo"}, &pv)
	var granted project.GrantResult
	h.mustCall(controlapi.MethodProjectAuthAllow, controlapi.ProjectGrantParams{Name: "gw-demo", Alias: "claude-work"}, &granted)

	home := t.TempDir()
	writeFixture(t, home, ".agents/AGENTS.md", "rules\n")
	m := &agentsetup.Manifest{SchemaVersion: 1, Kind: agentsetup.KindSetup, Name: "gwsetup", Mode: agentsetup.ModeSync,
		Include:  []string{"~/.agents"},
		OAuthMCP: map[string]agentsetup.OAuthMCPInput{"jira": {URL: fake.MCP, Tools: []string{"search", "read_issue"}}}}
	if err := m.Validate(); err != nil {
		t.Fatal(err)
	}
	publishSetup(t, h, home, m)

	// The login as `smith setup oauth login` runs it, with a browser that
	// follows the redirect.
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	res, err := (&mcpoauth.Login{URL: fake.MCP, ClientName: "integration", Present: oauthtest.FollowAuthorize}).Run(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var grant store.AgentSetupGrant
	h.mustCall(controlapi.MethodSetupOAuthPut, controlapi.SetupOAuthParams{Setup: "gwsetup", Server: "jira", URL: fake.MCP,
		Resource: res.Discovery.Resource, Issuer: res.Discovery.Issuer, TokenEndpoint: res.Discovery.TokenEndpoint,
		ClientID: res.Client.ID, AuthMethod: res.Client.AuthMethod, AccessToken: res.Tokens.AccessToken,
		RefreshToken: res.Tokens.RefreshToken, ExpiresAt: res.Tokens.ExpiresAt}, &grant)

	var created, started sandbox.SandboxInfo
	h.mustCall(controlapi.MethodSandboxCreate, sandbox.CreateRequest{Name: "m14e-demo", Adapter: "claude", Project: "gw-demo", Setup: "gwsetup"}, &created)
	h.mustCall(controlapi.MethodSandboxStart, controlapi.StartParams{Name: "m14e-demo"}, &started)
	handle := agentHandle(t, started)
	pid := strconv.Itoa(handle.PID)
	environ, _ := h.exec(started, "/bin/sh", "-c", "tr '\\0' '\\n' < /proc/"+pid+"/environ")
	var gwToken string
	for _, line := range strings.Split(environ, "\n") {
		if v, ok := strings.CutPrefix(line, agentsetup.GatewayTokenVar+"="); ok {
			gwToken = v
		}
	}
	if !strings.HasPrefix(gwToken, "smcp1.") {
		t.Fatalf("the agent has no gateway token: %q", environ)
	}
	if container, _ := h.exec(started, "/bin/sh", "-c", "tr '\\0' '\\n' < /proc/1/environ"); strings.Contains(container, gwToken) {
		t.Fatal("the gateway token is in the container environment")
	}
	if strings.Contains(environ, res.Tokens.AccessToken) {
		t.Fatal("the access token reached the sandbox")
	}
	if mcp, code := h.exec(started, "/bin/cat", agentsetup.MountPath+"/mcp.json"); code != 0 || !strings.Contains(mcp, "http://mcp.smith.internal/jira") {
		t.Fatalf("mount mcp.json = %d %s", code, mcp)
	}
	sandboxID := started.Sandbox.ID
	tokenFile, err := os.ReadFile(filepath.Join(tokenDir, sandboxID))
	if err != nil {
		t.Fatal(err)
	}
	proxyToken := strings.SplitN(strings.TrimSpace(string(tokenFile)), "\n", 2)[0]

	// The agent's side: everything goes through the proxy.
	client := &http.Client{Timeout: 30 * time.Second, Transport: &http.Transport{Proxy: http.ProxyURL(&url.URL{Scheme: "http",
		User: url.UserPassword(egress.ProxyUser, proxyToken), Host: proxyLn.Addr().String()})}}
	call := func(bearer, body string) (int, string) {
		t.Helper()
		req, _ := http.NewRequestWithContext(ctx, http.MethodPost, "http://mcp.smith.internal/jira", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		req.Header.Set("Authorization", "Bearer "+bearer)
		req.Header.Set("X-Smith-Sandbox", "1b6c7d1e-2f3a-4b5c-8d6e-7f8091a2b3c4")
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		data, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(data)
	}
	if status, body := call(gwToken, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`); status != 200 || !strings.Contains(body, "serverInfo") {
		t.Fatalf("initialize through the gateway = %d %s", status, body)
	}
	if fake.Auth != "Bearer "+res.Tokens.AccessToken || len(fake.Sandboxes) != 0 {
		t.Fatalf("the MCP server saw %q and sandbox headers %v", fake.Auth, fake.Sandboxes)
	}
	if _, body := call(gwToken, `{"jsonrpc":"2.0","id":2,"method":"tools/list","params":{}}`); strings.Contains(body, "delete_issue") || !strings.Contains(body, "search") {
		t.Fatalf("tools/list = %s", body)
	}
	if _, body := call(gwToken, `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"delete_issue"}}`); !strings.Contains(body, "-32003") {
		t.Fatalf("denied tool = %s", body)
	}
	fake.ExpireAccess()
	if _, body := call(gwToken, `{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"search"}}`); !strings.Contains(body, "called search") || fake.Refreshes() != 1 {
		t.Fatalf("call after expiry = %s (refreshes %d)", body, fake.Refreshes())
	}
	if status, _ := call("smcp1.forged", `{"jsonrpc":"2.0","id":5,"method":"initialize","params":{}}`); status != http.StatusForbidden {
		t.Fatalf("a forged gateway token got %d", status)
	}

	// The proxy's audit names the sandbox for the agent's requests and the
	// gateway's own identity for the requests it made on their behalf.
	log := audit.String()
	if !strings.Contains(log, `"sandbox":"`+sandboxID+`"`) || !strings.Contains(log, "gateway POST /jira") ||
		!strings.Contains(log, `"sandbox":"`+sandbox.GatewayEgressID+`"`) {
		t.Fatalf("audit = %s", log)
	}
	var grants []store.AgentSetupGrant
	h.mustCall(controlapi.MethodSetupOAuthList, controlapi.SetupOAuthParams{Setup: "gwsetup"}, &grants)
	if len(grants) != 1 || grants[0].Status != store.GrantActive || !grants[0].ExpiresAt.After(grant.ExpiresAt.Add(-time.Second)) {
		t.Fatalf("grants = %+v", grants)
	}
}
