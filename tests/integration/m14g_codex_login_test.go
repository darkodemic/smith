//go:build integration

package integration

import (
	"encoding/base64"
	"encoding/json"
	"strconv"
	"strings"
	"testing"

	"github.com/darkodemic/smith/internal/auth"
	"github.com/darkodemic/smith/internal/controlapi"
	"github.com/darkodemic/smith/internal/project"
	"github.com/darkodemic/smith/internal/sandbox"
)

// codexLoginFixture is a Codex auth.json in the shape of 16 November 2026
// with unsigned tokens: enough for Codex to read it as a ChatGPT login
// without a request (the account is in the claims).
func codexLoginFixture(t *testing.T) string {
	t.Helper()
	enc := base64.RawURLEncoding.EncodeToString
	jwt := func(payload map[string]any) string {
		b, _ := json.Marshal(payload)
		return enc([]byte(`{"alg":"RS256","typ":"JWT"}`)) + "." + enc(b) + "." + enc([]byte("sig"))
	}
	access := jwt(map[string]any{"exp": 4102444800, "https://api.openai.com/auth": map[string]any{"chatgpt_account_id": "acct-m14g", "chatgpt_user_id": "user-m14g", "chatgpt_plan_type": "team"},
		"https://api.openai.com/profile": map[string]any{"email": "m14g@smith.invalid", "name": "M14g"}})
	id := jwt(map[string]any{"exp": 4102444800, "email": "m14g@smith.invalid"})
	doc := map[string]any{"auth_mode": "chatgpt", "OPENAI_API_KEY": nil, "tokens": map[string]any{"id_token": id, "access_token": access, "refresh_token": "rt.1.M14G-FAKE", "account_id": "acct-m14g",
		"oauth_provenance": map[string]any{"issuer": "https://auth.openai.com", "client_id": "app_EMoamEEZ73f0CkXaXp7hrann"}}, "last_refresh": "2026-11-16T15:02:18.095712643Z"}
	b, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// TestIntegrationM14gCodexLoginReachesTheSandbox drives ADR-0032 D2 and D3
// against the pinned Codex in the interactive image, without network: a
// codex-subscription profile's file lands as /home/dev/.codex/auth.json
// before the launch, private, the launch carries no provider and no key,
// and Codex itself reads the file as a ChatGPT login (`codex login
// status`, which needs no request). The image also carries the code-mode
// host Codex spawns for its shell tool under such a login (ADR-0027
// amendment of 16 November 2026).
func TestIntegrationM14gCodexLoginReachesTheSandbox(t *testing.T) {
	h := newHarnessWith(t, harnessOptions{interactive: true})
	var view auth.View
	h.mustCall(controlapi.MethodAuthAdd, controlapi.AuthAddParams{Alias: "chatgpt", Kind: auth.TypeCodexSubscription, Secret: codexLoginFixture(t)}, &view)
	if view.AccountLabel != "m14g@smith.invalid (team plan)" || view.Credential != auth.CredentialCodexLogin {
		t.Fatalf("view = %+v", view)
	}
	var pv map[string]any
	h.mustCall(controlapi.MethodProjectAdd, controlapi.ProjectAddParams{Name: "codex-login-demo"}, &pv)
	var granted project.GrantResult
	h.mustCall(controlapi.MethodProjectAuthAllow, controlapi.ProjectGrantParams{Name: "codex-login-demo", Alias: "chatgpt"}, &granted)

	// Codex gets no prompt here, so it records no conversation: the start
	// ends with a running agent and the conversation still to come
	// (T-0034).
	var created, started sandbox.SandboxInfo
	h.mustCall(controlapi.MethodSandboxCreate, sandbox.CreateRequest{Name: "m14g-demo", Adapter: "codex", Project: "codex-login-demo"}, &created)
	h.mustCall(controlapi.MethodSandboxStart, controlapi.StartParams{Name: "m14g-demo"}, &started)
	if started.Agent == nil || started.Agent.ObservedAgentState != string(sandbox.AgentRunning) || started.Agent.NativeSessionID != "" ||
		sandbox.RecordedPendingConversation(started.Agent).Since == "" {
		t.Fatalf("agent after a start without a prompt = %+v", started.Agent)
	}

	handle := agentHandle(t, started)
	pid := strconv.Itoa(handle.PID)
	cmdline, _ := h.exec(started, "/bin/sh", "-c", "tr '\\0' ' ' < /proc/"+pid+"/cmdline")
	// The configured agent model may ride along as --model; the route's
	// provider never does, since a login has no route.
	if strings.Contains(cmdline, "model_provider") || !strings.Contains(cmdline, `cli_auth_credentials_store="file"`) {
		t.Fatalf("codex cmdline = %s", cmdline)
	}
	environ, _ := h.exec(started, "/bin/sh", "-c", "tr '\\0' '\\n' < /proc/"+pid+"/environ")
	if strings.Contains(environ, "SMITH_OPENAI_KEY=") || strings.Contains(environ, "OPENAI_API_KEY=") || strings.Contains(environ, "M14G-FAKE") || !strings.Contains(environ, "CODEX_HOME=/home/dev/.codex") {
		t.Fatalf("codex environ carries a credential or no home: %s", environ)
	}
	if out, code := h.exec(started, "/bin/sh", "-c", "stat -c '%a %U' /home/dev/.codex/auth.json && grep -c M14G-FAKE /home/dev/.codex/auth.json"); code != 0 || !strings.HasPrefix(out, "600 dev\n1") {
		t.Fatalf("auth.json in the sandbox = %d %q", code, out)
	}
	if out, code := h.exec(started, "/bin/sh", "-c", "CODEX_HOME=/home/dev/.codex timeout 20 /usr/local/bin/codex login status 2>&1"); code != 0 || !strings.Contains(out, "Logged in using ChatGPT") {
		t.Fatalf("codex login status = %d %q", code, out)
	}
	if out, code := h.exec(started, "/bin/sh", "-c", "test -x /usr/local/bin/codex-code-mode-host && echo host-present"); code != 0 || !strings.Contains(out, "host-present") {
		t.Fatalf("code-mode host = %d %q", code, out)
	}
	// The first turn: Codex writes the rollout file, named after the start
	// of its process. An explicit inspect (the one `smith inspect` asks for)
	// collects the ID from it, and a stop keeps it.
	const conv = "019a1b2c-3d4e-7f50-8a6b-7c8d9e0f1a2c"
	turn := `d=/home/dev/.codex/sessions/$(date -u +%Y/%m/%d) && mkdir -p "$d" && touch "$d/rollout-$(date -u +%Y-%m-%dT%H-%M-%S)-` + conv + `.jsonl"`
	if out, code := h.exec(started, "/bin/sh", "-c", turn); code != 0 {
		t.Fatalf("write the rollout: %d %s", code, out)
	}
	var seen, stopped sandbox.SandboxInfo
	h.mustCall(controlapi.MethodSandboxInspect, controlapi.InspectParams{Name: "m14g-demo", Checks: true}, &seen)
	if seen.Agent.NativeSessionID != conv || seen.Agent.NativeSource != "codex-rollout-filename" || sandbox.RecordedPendingConversation(seen.Agent).Since != "" {
		t.Fatalf("agent after the first turn = %+v", seen.Agent)
	}
	h.mustCall(controlapi.MethodSandboxStop, controlapi.NameParams{Name: "m14g-demo"}, &stopped)
	if stopped.Agent.NativeSessionID != conv {
		t.Fatalf("agent after the stop = %+v", stopped.Agent)
	}
}
