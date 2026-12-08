//go:build integration

package integration

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/darkodemic/smith/internal/auth"
	"github.com/darkodemic/smith/internal/claudeoauth"
	"github.com/darkodemic/smith/internal/controlapi"
	"github.com/darkodemic/smith/internal/network/egress"
	"github.com/darkodemic/smith/internal/project"
	"github.com/darkodemic/smith/internal/sandbox"
	"github.com/darkodemic/smith/internal/sessioninit"
)

// TestIntegrationAccEventsReachSmithd runs the event path of ADR-0026 D5 and
// D7 against the real Claude Code launch and a real smith-egress: the
// snapshot carries Smith's hooks and statusline, the helper is in the
// sandbox, and a hook's request for events.smith.internal through the
// sandbox's proxy token reaches smithd, which records the sandbox stopped at
// a usage limit, clears it again on a normal end and takes a statusline's
// windows (ACC09, ACC10 shapes). The agent's OpenTelemetry metrics take the
// same proxy to smithd's receiver, which adds them up under the sandbox the
// token names (ACC11 shape). The development Docker daemon keeps
// containers off the host loopback, so the requests are sent from the host
// with the sandbox's own proxy token, as in TestIntegrationM14eGateway.
func TestIntegrationAccEventsReachSmithd(t *testing.T) {
	proxyLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := proxyLn.Addr().(*net.TCPAddr).Port
	h := newHarnessWith(t, harnessOptions{interactive: true, sandboxProxy: true, egressPort: port, claudeLogin: &numberedAnthropic{}})
	tokenDir := sandbox.EgressTokenDir(filepath.Dir(h.sockPath))
	al, err := egress.ParseAllowlist([]byte("schema_version: 1\nentries: []\n"))
	if err != nil {
		t.Fatal(err)
	}
	srv, err := egress.NewServer(egress.Options{ListenAddr: "127.0.0.1:0", Allowlist: al, Tokens: egress.NewTokenStore(tokenDir),
		Audit: egress.NewAudit(&syncBuffer{}), GatewaySocket: filepath.Join(tokenDir, egress.GatewaySocketName),
		TelemetrySocket: filepath.Join(tokenDir, egress.TelemetrySocketName), TokenReloadInterval: 200 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	pctx, stopProxy := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); _ = srv.Serve(pctx, proxyLn) }()
	t.Cleanup(func() { stopProxy(); <-done })

	doc, err := (&claudeoauth.Credential{
		OAuth: claudeoauth.OAuth{AccessToken: "sk-ant-oat01-integration-events", RefreshToken: "sk-ant-ort01-integration-events",
			ExpiresAt: time.Now().Add(6 * time.Hour).UnixMilli(), Scopes: []string{"user:inference"}, SubscriptionType: "team"},
		Account: json.RawMessage(`{"accountUuid":"00000000-0000-4000-8000-0000000000a1","organizationUuid":"00000000-0000-4000-8000-0000000000a2"}`),
	}).Marshal()
	if err != nil {
		t.Fatal(err)
	}
	var view auth.View
	h.mustCall(controlapi.MethodAuthAdd, controlapi.AuthAddParams{Alias: "claude-events", Kind: auth.TypeClaudeSubscription, Credential: auth.CredentialLogin, Secret: string(doc)}, &view)
	var pv map[string]any
	h.mustCall(controlapi.MethodProjectAdd, controlapi.ProjectAddParams{Name: "events-demo"}, &pv)
	var granted project.GrantResult
	h.mustCall(controlapi.MethodProjectAuthAllow, controlapi.ProjectGrantParams{Name: "events-demo", Alias: "claude-events"}, &granted)
	var created, started sandbox.SandboxInfo
	h.mustCall(controlapi.MethodSandboxCreate, sandbox.CreateRequest{Name: "events-demo", Adapter: "claude", Project: "events-demo"}, &created)
	h.mustCall(controlapi.MethodSandboxStart, controlapi.StartParams{Name: "events-demo"}, &started)
	if started.Agent == nil || started.Agent.ObservedAgentState != "RUNNING" {
		t.Fatalf("start = %+v", started.Agent)
	}

	// Smith's hooks and statusline are in the snapshot; the helper is in
	// the home, executable, and returns at once even with no proxy reachable
	// from the container.
	const helper = "/home/dev/.smith/bin/smith-event"
	snapshot, _ := h.exec(started, "/bin/cat", sessioninit.StagedFilePath("primary", "settings.json"))
	for _, want := range []string{`"Stop"`, `"StopFailure"`, `"UserPromptSubmit"`, helper + ` hook`, helper + ` statusline`} {
		if !strings.Contains(snapshot, want) {
			t.Fatalf("snapshot lacks %s: %s", want, snapshot)
		}
	}
	if out, code := h.exec(started, "/usr/bin/stat", "-c", "%U %a", helper); code != 0 || out != "dev 755" {
		t.Fatalf("helper = %q (%d)", out, code)
	}
	// The agent runs with its exporter pointed at smithd's receiver.
	environ, code := h.exec(started, "/bin/sh", "-c", `tr '\0' '\n' < /proc/$(pgrep -x claude | head -n1)/environ`)
	for _, want := range []string{"CLAUDE_CODE_ENABLE_TELEMETRY=1", "OTEL_EXPORTER_OTLP_ENDPOINT=http://otel.smith.internal:4318", "OTEL_EXPORTER_OTLP_PROTOCOL=http/json",
		"OTEL_RESOURCE_ATTRIBUTES=smith.sandbox=" + started.Sandbox.ID} {
		if code != 0 || !strings.Contains(environ, want) {
			t.Fatalf("agent environment lacks %s (%d)", want, code)
		}
	}
	start := time.Now()
	if out, code := h.exec(started, "/bin/sh", "-c", `printf '{"hook_event_name":"Stop"}' | `+helper+` hook`); code != 0 || out != "" || time.Since(start) > 5*time.Second {
		t.Fatalf("hook helper: %q (%d) after %v", out, code, time.Since(start))
	}
	if out, code := h.exec(started, "/bin/sh", "-c", `printf '{"rate_limits":{"five_hour":{"used_percentage":5,"resets_at":1}}}' | `+helper+` statusline`); code != 0 || out != "" {
		t.Fatalf("statusline helper: %q (%d)", out, code)
	}

	// The hook's request as the agent sends it: through the proxy, with
	// the sandbox's own proxy token; a forged sandbox header is ignored.
	sandboxID := started.Sandbox.ID
	tokenFile, err := os.ReadFile(filepath.Join(tokenDir, sandboxID))
	if err != nil {
		t.Fatal(err)
	}
	proxyToken := strings.SplitN(strings.TrimSpace(string(tokenFile)), "\n", 2)[0]
	client := &http.Client{Timeout: 30 * time.Second, Transport: &http.Transport{Proxy: http.ProxyURL(&url.URL{Scheme: "http",
		User: url.UserPassword(egress.ProxyUser, proxyToken), Host: proxyLn.Addr().String()})}}
	post := func(path, body string) int {
		t.Helper()
		req, _ := http.NewRequest(http.MethodPost, "http://events.smith.internal"+path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set(egress.SandboxHeader, "1b6c7d1e-2f3a-4b5c-8d6e-7f8091a2b3c4")
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		_, _ = io.Copy(io.Discard, resp.Body)
		return resp.StatusCode
	}
	usage := func() []auth.UsageView {
		t.Helper()
		var views []auth.UsageView
		h.mustCall(controlapi.MethodAuthUsage, nil, &views)
		return views
	}
	if code := post("/v1/hook", `{"hook_event_name":"StopFailure","error":"rate_limit"}`); code != http.StatusNoContent {
		t.Fatalf("rate limit hook: %d", code)
	}
	if v := usage(); len(v) != 1 || len(v[0].Limited) != 1 || v[0].Limited[0].Sandbox != "events-demo" {
		t.Fatalf("after the limit: %+v", v)
	}
	var inspected sandbox.SandboxInfo
	h.mustCall(controlapi.MethodSandboxInspect, controlapi.NameParams{Name: "events-demo"}, &inspected)
	if inspected.Auth == nil || inspected.Auth.Limit == nil || inspected.Auth.Limit.Reason != "rate_limit" {
		t.Fatalf("inspect = %+v", inspected.Auth)
	}
	if code := post("/v1/hook", `{"hook_event_name":"Stop"}`); code != http.StatusNoContent {
		t.Fatalf("stop hook: %d", code)
	}
	if v := usage(); len(v[0].Limited) != 0 {
		t.Fatalf("a normal end kept the limit: %+v", v[0].Limited)
	}
	if code := post("/v1/statusline", fmt.Sprintf(`{"five_hour":{"used_percentage":37,"resets_at":%d},"seven_day":{"used_percentage":58}}`, time.Now().Add(time.Hour).Unix())); code != http.StatusNoContent {
		t.Fatalf("statusline: %d", code)
	}
	v := usage()
	if v[0].Usage == nil || len(v[0].Usage.Windows) != 2 || v[0].Usage.PassiveAt == nil {
		t.Fatalf("after the statusline: %+v", v[0].Usage)
	}

	// Metrics as Claude Code's exporter sends them, once forwarded as plain
	// HTTP and once through a CONNECT tunnel; the resource attribute claims
	// another sandbox, and smithd keeps them under the token's.
	metrics := func(model string, input int) string {
		return fmt.Sprintf(`{"resourceMetrics":[{"resource":{"attributes":[{"key":"smith.sandbox","value":{"stringValue":"1b6c7d1e-2f3a-4b5c-8d6e-7f8091a2b3c4"}}]},
			"scopeMetrics":[{"metrics":[{"name":"claude_code.token.usage","sum":{"aggregationTemporality":1,"isMonotonic":true,"dataPoints":[
			{"attributes":[{"key":"type","value":{"stringValue":"input"}},{"key":"model","value":{"stringValue":%q}}],"timeUnixNano":"%d","asDouble":%d},
			{"attributes":[{"key":"type","value":{"stringValue":"output"}},{"key":"model","value":{"stringValue":%q}}],"timeUnixNano":"%d","asDouble":40}]}}]}]}]}`,
			model, time.Now().UnixNano(), input, model, time.Now().UnixNano())
	}
	req, _ := http.NewRequest(http.MethodPost, "http://otel.smith.internal:4318/v1/metrics", strings.NewReader(metrics("claude-fable-5-1", 1200)))
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("forwarded metrics: %d", resp.StatusCode)
	}
	tunnel, err := net.DialTimeout("tcp", proxyLn.Addr().String(), 10*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tunnel.Close() }()
	_ = tunnel.SetDeadline(time.Now().Add(30 * time.Second))
	basic := base64.StdEncoding.EncodeToString([]byte(egress.ProxyUser + ":" + proxyToken))
	if _, err := fmt.Fprintf(tunnel, "CONNECT otel.smith.internal:4318 HTTP/1.1\r\nHost: otel.smith.internal:4318\r\nProxy-Authorization: Basic %s\r\n\r\n", basic); err != nil {
		t.Fatal(err)
	}
	br := bufio.NewReader(tunnel)
	connected, err := http.ReadResponse(br, &http.Request{Method: http.MethodConnect})
	if err != nil || connected.StatusCode != http.StatusOK {
		t.Fatalf("CONNECT to the receiver: %v %v", connected, err)
	}
	_ = connected.Body.Close()
	body := metrics("claude-fable-5-1", 800)
	if _, err := fmt.Fprintf(tunnel, "POST /v1/metrics HTTP/1.1\r\nHost: otel.smith.internal:4318\r\nContent-Type: application/json\r\nContent-Length: %d\r\n\r\n%s", len(body), body); err != nil {
		t.Fatal(err)
	}
	tunneled, err := http.ReadResponse(br, &http.Request{Method: http.MethodPost})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, tunneled.Body)
	_ = tunneled.Body.Close()
	if tunneled.StatusCode != http.StatusOK {
		t.Fatalf("tunneled metrics: %d", tunneled.StatusCode)
	}
	var history []auth.UsageHistoryRow
	h.mustCall(controlapi.MethodAuthUsageHistory, controlapi.UsageHistoryParams{Since: time.Now().Add(-time.Hour), By: "sandbox"}, &history)
	if len(history) != 1 || history[0].Key != sandboxID || history[0].Name != "events-demo" || history[0].InputTokens != 2000 || history[0].OutputTokens != 80 {
		t.Fatalf("history by sandbox = %+v", history)
	}
	h.mustCall(controlapi.MethodAuthUsageHistory, controlapi.UsageHistoryParams{Since: time.Now().Add(-time.Hour), By: "profile"}, &history)
	if len(history) != 1 || history[0].Name != "claude-events" || history[0].Billed {
		t.Fatalf("history by profile = %+v", history)
	}

	// CONNECT to the event host is refused: it is plain HTTP only.
	resp, err = (&http.Client{Timeout: 10 * time.Second, Transport: client.Transport}).Get("https://events.smith.internal/v1/hook")
	if err == nil {
		_ = resp.Body.Close()
		t.Fatal("an HTTPS request to the event host went through")
	}
}
