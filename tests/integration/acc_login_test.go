//go:build integration

package integration

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/darkodemic/smith/internal/auth"
	"github.com/darkodemic/smith/internal/claudeoauth"
	"github.com/darkodemic/smith/internal/controlapi"
	"github.com/darkodemic/smith/internal/project"
	"github.com/darkodemic/smith/internal/sandbox"
)

// numberedAnthropic stands in for Anthropic: every token belongs to one
// account, and a refresh numbers the tokens.
type numberedAnthropic struct {
	mu        sync.Mutex
	refreshes int
}

func (*numberedAnthropic) Profile(context.Context, string) (*claudeoauth.Profile, error) {
	return &claudeoauth.Profile{AccountUUID: "00000000-0000-4000-8000-0000000000a1", OrganizationUUID: "00000000-0000-4000-8000-0000000000a2",
		Email: "acc@smith.invalid", OrganizationName: "Smith integration", OrganizationType: "claude_team"}, nil
}

func (*numberedAnthropic) Revoke(context.Context, string) error { return nil }

func (n *numberedAnthropic) Refresh(_ context.Context, old claudeoauth.OAuth) (*claudeoauth.Refreshed, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.refreshes++
	next := old
	next.AccessToken = "sk-ant-oat01-integration-refreshed-" + strconv.Itoa(n.refreshes)
	next.RefreshToken = old.RefreshToken + "-r"
	next.ExpiresAt = time.Now().Add(8 * time.Hour).UnixMilli()
	return &claudeoauth.Refreshed{OAuth: next}, nil
}

// TestIntegrationAccLoginReachesTheRealClaude starts the real Claude Code of
// the interactive image with a login profile whose token is made up (ACC03
// shape, ADR-0026 D4). The token is about to end, so the launch refreshes it
// first. What is proven without reaching Anthropic: the credentials file and
// the account block land in CLAUDE_CONFIG_DIR as the sandbox user with
// private modes, without the refresh token, no CLAUDE_CODE_OAUTH_TOKEN
// reaches the agent, and Claude Code itself reads the delivered login as a
// claude.ai Team login.
func TestIntegrationAccLoginReachesTheRealClaude(t *testing.T) {
	anthropic := &numberedAnthropic{}
	h := newHarnessWith(t, harnessOptions{interactive: true, claudeLogin: anthropic})
	doc, err := (&claudeoauth.Credential{
		OAuth: claudeoauth.OAuth{AccessToken: "sk-ant-oat01-integration-original", RefreshToken: "sk-ant-ort01-integration-original",
			ExpiresAt: time.Now().Add(5 * time.Minute).UnixMilli(), RefreshTokenExpiresAt: time.Now().Add(27 * 24 * time.Hour).UnixMilli(),
			Scopes: []string{"user:inference", "user:profile"}, SubscriptionType: "team", RateLimitTier: "default_claude_max_5x"},
		Account: json.RawMessage(`{"accountUuid":"00000000-0000-4000-8000-0000000000a1","organizationUuid":"00000000-0000-4000-8000-0000000000a2","emailAddress":"acc@smith.invalid","organizationName":"Smith integration","organizationType":"claude_team"}`),
	}).Marshal()
	if err != nil {
		t.Fatal(err)
	}
	var view auth.View
	h.mustCall(controlapi.MethodAuthAdd, controlapi.AuthAddParams{Alias: "claude-login", Kind: auth.TypeClaudeSubscription, Credential: auth.CredentialLogin, Secret: string(doc)}, &view)
	if view.Credential != auth.CredentialLogin || view.Login == nil || view.Login.Email != "acc@smith.invalid" {
		t.Fatalf("profile = %+v", view)
	}
	var pv map[string]any
	h.mustCall(controlapi.MethodProjectAdd, controlapi.ProjectAddParams{Name: "acc-demo"}, &pv)
	var granted project.GrantResult
	h.mustCall(controlapi.MethodProjectAuthAllow, controlapi.ProjectGrantParams{Name: "acc-demo", Alias: "claude-login"}, &granted)

	var created, started sandbox.SandboxInfo
	h.mustCall(controlapi.MethodSandboxCreate, sandbox.CreateRequest{Name: "acc-demo", Adapter: "claude", Project: "acc-demo"}, &created)
	h.mustCall(controlapi.MethodSandboxStart, controlapi.StartParams{Name: "acc-demo"}, &started)
	if started.Agent == nil || started.Agent.ObservedAgentState != "RUNNING" || started.Auth == nil || started.Auth.Execution == nil || started.Auth.Execution.Phase != sandbox.ExecActive {
		t.Fatalf("start = agent %+v auth %+v", started.Agent, started.Auth)
	}
	// The token had five minutes left: the launch refreshed it before it
	// wrote it, and the agent runs with the second generation.
	if anthropic.refreshes != 1 || started.Auth.Execution.SecretGeneration != 2 {
		t.Fatalf("refreshes = %d, execution generation = %d", anthropic.refreshes, started.Auth.Execution.SecretGeneration)
	}
	const root = "/home/dev/.smith/claude"
	if out, code := h.exec(started, "/usr/bin/stat", "-c", "%U:%G %a", root, root+"/.credentials.json", root+"/.claude.json"); code != 0 ||
		out != "dev:dev 700\ndev:dev 600\ndev:dev 600" {
		t.Fatalf("modes (exit %d) = %q", code, out)
	}
	creds, _ := h.exec(started, "/bin/cat", root+"/.credentials.json")
	if !strings.Contains(creds, "sk-ant-oat01-integration-refreshed-1") || strings.Contains(creds, "refreshToken") || strings.Contains(creds, "ort01") {
		t.Fatalf("credentials file = %s", creds)
	}
	config, _ := h.exec(started, "/bin/cat", root+"/.claude.json")
	if !strings.Contains(config, `"oauthAccount"`) || !strings.Contains(config, "hasCompletedOnboarding") {
		t.Fatalf("config file = %s", config)
	}
	pid := strconv.Itoa(agentHandle(t, started).PID)
	if environ, _ := h.exec(started, "/bin/sh", "-c", "tr '\\0' '\\n' < /proc/"+pid+"/environ"); strings.Contains(environ, "CLAUDE_CODE_OAUTH_TOKEN") ||
		!strings.Contains(environ, "CLAUDE_CONFIG_DIR="+root) {
		t.Fatalf("agent environ = %s", environ)
	}
	// Claude Code reads the delivered login without a request.
	status, code := h.exec(started, "/bin/sh", "-c", "CLAUDE_CONFIG_DIR="+root+" /usr/local/bin/claude auth status")
	if code != 0 || !strings.Contains(status, `"loggedIn": true`) || !strings.Contains(status, `"authMethod": "claude.ai"`) ||
		!strings.Contains(status, `"email": "acc@smith.invalid"`) || !strings.Contains(status, `"subscriptionType": "team"`) {
		t.Fatalf("claude auth status (exit %d) = %s", code, status)
	}
	// A restart of the agent writes the same, current login again and
	// refreshes nothing: the token is fresh now.
	var stopped, resumed sandbox.SandboxInfo
	h.mustCall(controlapi.MethodAgentStop, controlapi.NameParams{Name: "acc-demo"}, &stopped)
	h.exec(started, "/bin/rm", "-f", root+"/.credentials.json")
	h.mustCall(controlapi.MethodAgentResume, controlapi.NameParams{Name: "acc-demo"}, &resumed)
	if creds, _ := h.exec(started, "/bin/cat", root+"/.credentials.json"); !strings.Contains(creds, "refreshed-1") || anthropic.refreshes != 1 {
		t.Fatalf("after resume: refreshes %d, credentials %s", anthropic.refreshes, creds)
	}
}
