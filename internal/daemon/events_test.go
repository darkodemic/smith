package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/darkodemic/smith/internal/agent"
	fakeagent "github.com/darkodemic/smith/internal/agent/fake"
	"github.com/darkodemic/smith/internal/auth"
	"github.com/darkodemic/smith/internal/auth/secrets"
	"github.com/darkodemic/smith/internal/backend"
	"github.com/darkodemic/smith/internal/backend/fake"
	"github.com/darkodemic/smith/internal/claudeoauth"
	"github.com/darkodemic/smith/internal/config"
	"github.com/darkodemic/smith/internal/network/egress"
	"github.com/darkodemic/smith/internal/sandbox"
	"github.com/darkodemic/smith/internal/store"
)

const eventSandboxID = "11111111-1111-4111-8111-111111111111"

// eventDaemon is a daemon with one login profile, whose access token has
// left to run, and one sandbox whose agent runs with it.
func eventDaemon(t *testing.T, left time.Duration) (*Daemon, *store.Store, string) {
	t.Helper()
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	svc := auth.New(st, secrets.NewMemory())
	svc.Login = &usageAnthropic{}
	now := time.Now()
	doc, _ := (&claudeoauth.Credential{
		OAuth:   claudeoauth.OAuth{AccessToken: "a", RefreshToken: "r", ExpiresAt: now.Add(left).UnixMilli(), Scopes: []string{"user:inference"}},
		Account: json.RawMessage(`{"accountUuid":"acc","organizationUuid":"org"}`),
	}).Marshal()
	v, err := svc.Add(ctx, auth.AddRequest{Alias: "work", Kind: auth.TypeClaudeSubscription, Credential: auth.CredentialLogin, Secret: doc})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.CreateSandbox(ctx, &store.Sandbox{ID: eventSandboxID, Name: "demo", CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	started := now.Add(-time.Minute)
	if err := st.CreateAgentExecution(ctx, &store.AgentExecution{ID: "e1", SandboxID: eventSandboxID, ProfileID: v.ID, SecretGeneration: 1, Phase: "ACTIVE",
		StartedAt: &started, CreatedAt: started, UpdatedAt: started}); err != nil {
		t.Fatal(err)
	}
	d := &Daemon{store: st, auth: svc, logger: slog.New(slog.NewTextHandler(io.Discard, nil)), activity: newAgentActivity(), exports: newExportGate()}
	return d, st, v.ID
}

func post(t *testing.T, h http.Handler, path, sandbox, body string) int {
	t.Helper()
	r := httptest.NewRequest(http.MethodPost, "http://events.smith.internal"+path, bytes.NewBufferString(body))
	if sandbox != "" {
		r.Header.Set(egress.SandboxHeader, sandbox)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w.Code
}

func TestHooksSetAndClearTheUsageLimitOfASandbox(t *testing.T) {
	ctx := context.Background()
	d, st, profileID := eventDaemon(t, 45*time.Minute)
	h := d.eventsHandler()
	reset := time.Date(2026, 10, 22, 18, 0, 0, 0, time.UTC)
	week := time.Date(2026, 10, 27, 7, 0, 0, 0, time.UTC)
	if err := st.PutClaudeUsage(ctx, &store.ClaudeUsage{ProfileID: profileID, Windows: []store.UsageWindow{
		{Kind: "session", Percent: 100, ResetsAt: &reset}, {Kind: "weekly_all", Percent: 64, ResetsAt: &week}}}); err != nil {
		t.Fatal(err)
	}
	if code := post(t, h, "/v1/hook", "", `{"hook_event_name":"Stop"}`); code != http.StatusBadRequest {
		t.Fatalf("no sandbox: %d", code)
	}
	if code := post(t, h, "/v1/hook", eventSandboxID, `not json`); code != http.StatusBadRequest {
		t.Fatalf("not json: %d", code)
	}
	if code := post(t, h, "/v1/hook", eventSandboxID, `{"hook_event_name":"StopFailure","error":"rate_limit","last_assistant_message":"x"}`); code != http.StatusNoContent {
		t.Fatalf("rate limit: %d", code)
	}
	limits, _ := st.SandboxLimits(ctx)
	if len(limits) != 1 || limits[0].ProfileID != profileID || limits[0].ResetsAt == nil || !limits[0].ResetsAt.Equal(reset) {
		t.Fatalf("limits = %+v", limits)
	}
	// The limit asks for a fresh look at the usage.
	if u, _ := st.GetClaudeUsage(ctx, profileID); u.NextPollAt == nil || time.Since(*u.NextPollAt) > time.Minute {
		t.Fatalf("next poll = %v", u.NextPollAt)
	}
	if code := post(t, h, "/v1/hook", eventSandboxID, `{"hook_event_name":"Stop"}`); code != http.StatusNoContent {
		t.Fatalf("stop: %d", code)
	}
	if limits, _ = st.SandboxLimits(ctx); len(limits) != 0 {
		t.Fatalf("a normal end kept the limit: %+v", limits)
	}
}

func TestStatuslineFillsTheSessionAndWeekWindowsAtMostEveryHalfMinute(t *testing.T) {
	ctx := context.Background()
	d, st, profileID := eventDaemon(t, 45*time.Minute)
	h := d.eventsHandler()
	body := `{"five_hour":{"used_percentage":37,"resets_at":1761156000},"seven_day":{"used_percentage":58.5,"resets_at":1761548400}}`
	if code := post(t, h, "/v1/statusline", eventSandboxID, body); code != http.StatusNoContent {
		t.Fatalf("statusline: %d", code)
	}
	u, err := st.GetClaudeUsage(ctx, profileID)
	if err != nil || u.PassiveAt == nil || len(u.Windows) != 2 {
		t.Fatalf("usage = %+v %v", u, err)
	}
	byKind := map[string]store.UsageWindow{}
	for _, w := range u.Windows {
		byKind[w.Kind] = w
	}
	if byKind["session"].Percent != 37 || byKind["weekly_all"].Percent != 58.5 || byKind["session"].Source != store.UsageFromStatusline ||
		byKind["session"].ResetsAt.Unix() != 1761156000 {
		t.Fatalf("windows = %+v", u.Windows)
	}
	// A second report within the half minute is accepted and dropped.
	post(t, h, "/v1/statusline", eventSandboxID, strings.Replace(body, "37", "99", 1))
	if u, _ = st.GetClaudeUsage(ctx, profileID); u.Windows[0].Percent == 99 || u.Windows[1].Percent == 99 {
		t.Fatalf("throttle: %+v", u.Windows)
	}
}

// In the last hour a refresh waits until every agent on the login is
// between turns.
func TestRefreshWaitsForTheAgentsToBeBetweenTurns(t *testing.T) {
	ctx := context.Background()
	d, _, _ := eventDaemon(t, 45*time.Minute)
	fake := d.auth.Login.(*usageAnthropic)
	h := d.eventsHandler()
	now := time.Now()
	warned := map[string]string{}
	// 45 minutes left and nothing heard from the agent: not yet.
	d.refreshDueLogins(ctx, now, warned)
	if len(fake.refreshed) != 0 {
		t.Fatalf("refreshed without a quiet moment: %v", fake.refreshed)
	}
	post(t, h, "/v1/hook", eventSandboxID, `{"hook_event_name":"UserPromptSubmit"}`)
	d.refreshDueLogins(ctx, now, warned)
	if len(fake.refreshed) != 0 {
		t.Fatalf("refreshed during a turn: %v", fake.refreshed)
	}
	post(t, h, "/v1/hook", eventSandboxID, `{"hook_event_name":"Stop"}`)
	d.refreshDueLogins(ctx, now, warned)
	if len(fake.refreshed) != 1 {
		t.Fatalf("not refreshed at the quiet moment: %v", fake.refreshed)
	}
}

func TestRefreshGoesAheadInTheLastQuarterHourAnyway(t *testing.T) {
	ctx := context.Background()
	d, _, _ := eventDaemon(t, 14*time.Minute)
	fake := d.auth.Login.(*usageAnthropic)
	post(t, d.eventsHandler(), "/v1/hook", eventSandboxID, `{"hook_event_name":"UserPromptSubmit"}`)
	d.refreshDueLogins(ctx, time.Now(), map[string]string{})
	if len(fake.refreshed) != 1 {
		t.Fatalf("not refreshed with 14 minutes left: %v", fake.refreshed)
	}
}

func TestLimitResetPicksTheFullWindow(t *testing.T) {
	a := time.Date(2026, 10, 22, 18, 0, 0, 0, time.UTC)
	b := time.Date(2026, 10, 27, 7, 0, 0, 0, time.UTC)
	if got := limitReset([]store.UsageWindow{{Kind: "session", Percent: 40, ResetsAt: &a}, {Kind: "weekly_all", Percent: 100, ResetsAt: &b}}); got == nil || !got.Equal(b) {
		t.Fatalf("full week = %v", got)
	}
	if got := limitReset([]store.UsageWindow{{Kind: "session", Percent: 100, ResetsAt: &a}, {Kind: "weekly_all", Percent: 100, ResetsAt: &b}}); got == nil || !got.Equal(b) {
		t.Fatalf("both full = %v", got)
	}
	if got := limitReset(nil); got != nil {
		t.Fatalf("nothing known = %v", got)
	}
}

// A sandbox that keeps reporting limits cannot make smithd ask Anthropic
// more often than the budget allows.
func TestALimitPullsThePollForwardOnlyWithinTheBudget(t *testing.T) {
	ctx := context.Background()
	d, st, profileID := eventDaemon(t, 45*time.Minute)
	h := d.eventsHandler()
	now := time.Now()
	polled := now.Add(-time.Minute)
	later := now.Add(10 * time.Minute)
	if err := st.PutClaudeUsage(ctx, &store.ClaudeUsage{ProfileID: profileID, PolledAt: &polled, NextPollAt: &later}); err != nil {
		t.Fatal(err)
	}
	post(t, h, "/v1/hook", eventSandboxID, `{"hook_event_name":"StopFailure","error":"rate_limit"}`)
	u, _ := st.GetClaudeUsage(ctx, profileID)
	if u.NextPollAt.Before(polled.Add(usageFresh)) || u.NextPollAt.After(polled.Add(usageFresh).Add(time.Second)) {
		t.Fatalf("next poll %v, want three minutes after the last one (%v)", u.NextPollAt, polled.Add(usageFresh))
	}
	// A 429's backoff stands.
	errAt := now.Add(-time.Minute)
	backoffEnd := errAt.Add(15 * time.Minute)
	if err := st.PutClaudeUsage(ctx, &store.ClaudeUsage{ProfileID: profileID, PolledAt: &polled, PollError: "429", PollErrorAt: &errAt,
		BackoffSeconds: 900, NextPollAt: &backoffEnd}); err != nil {
		t.Fatal(err)
	}
	post(t, h, "/v1/hook", eventSandboxID, `{"hook_event_name":"StopFailure","error":"rate_limit"}`)
	if u, _ = st.GetClaudeUsage(ctx, profileID); u.NextPollAt.Before(backoffEnd) {
		t.Fatalf("the backoff was cut short: %v < %v", u.NextPollAt, backoffEnd)
	}
}

// A hook of the launched agent names the conversation it is in, and smithd
// records it. Entering a conversation is not the end or the start of a
// turn: a login that waits for a quiet moment still sees the last turn's
// end.
func TestHooksRecordTheConversationTheAgentMovedTo(t *testing.T) {
	ctx := context.Background()
	d, st, _ := eventDaemon(t, 45*time.Minute)
	const recorded, moved = "22222222-2222-4222-8222-222222222222", "33333333-3333-4333-8333-333333333333"
	be := fake.New()
	be.InjectRuntime("rt1", nil)
	be.Handle(fakeagent.BinaryPath, func(context.Context, *fake.Runtime, backend.Command) (backend.ExecResult, error) {
		return backend.ExecResult{}, nil
	})
	svc, err := sandbox.New(sandbox.Options{Store: st, Backend: be, Config: config.Default(), Adapters: map[string]agent.Adapter{"fake": fakeagent.New()}, Logger: d.logger})
	if err != nil {
		t.Fatal(err)
	}
	d.service = svc
	sb, err := st.GetSandbox(ctx, eventSandboxID)
	if err != nil {
		t.Fatal(err)
	}
	sb.Policy = json.RawMessage(`{}`)
	if err := st.UpdateSandbox(ctx, sb); err != nil {
		t.Fatal(err)
	}
	if err := st.CreateRun(ctx, &store.Run{ID: "run1", SandboxID: eventSandboxID, RuntimeID: "rt1", StartedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if err := st.UpsertAgentBinding(ctx, &store.AgentBinding{SandboxID: eventSandboxID, Adapter: "fake", NativeSessionID: recorded,
		LaunchConfig: json.RawMessage(`{"handle":{"name":"primary","pid":41}}`), UpdatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	h := d.eventsHandler()
	post(t, h, "/v1/hook", eventSandboxID, `{"hook_event_name":"Stop","session_id":"`+recorded+`","agent_pid":41}`)
	if code := post(t, h, "/v1/hook", eventSandboxID, `{"hook_event_name":"SessionStart","source":"clear","session_id":"`+moved+`","agent_pid":41,"at":1798376442449}`); code != http.StatusNoContent {
		t.Fatalf("session start: %d", code)
	}
	if act, _ := d.activity.get(eventSandboxID); act.event != hookStop {
		t.Fatalf("last turn event = %q", act.event)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		b, err := st.GetAgentBinding(ctx, eventSandboxID)
		if err != nil {
			t.Fatal(err)
		}
		if b.NativeSessionID == moved {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("binding = %+v", b)
		}
		time.Sleep(5 * time.Millisecond)
	}
}
