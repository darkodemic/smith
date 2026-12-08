package main

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/darkodemic/smith/internal/store"
)

func TestUsageShowsTheWindowsTheDaemonKnows(t *testing.T) {
	h := newCLIHarness(t)
	installFakeClaude(t)
	t.Setenv("FAKE_CLAUDE_ACCESS", "cli-access-u")
	t.Setenv("FAKE_CLAUDE_ACCOUNT", "acc-u")
	h.anthropic.register("cli-access-u", "acc-u")
	h.mustRun("auth", "add", "work")
	h.mustRunStdin("sk-ant-oat01-FAKE\n", "auth", "add", "ci", "--credential", "setup-token", "--secret-stdin")
	if out := h.mustRun("usage"); !strings.Contains(out, "not read yet") || !strings.Contains(out, "n/a (setup-token)") {
		t.Fatalf("before any read:\n%s", out)
	}

	// What smithd's poll and a statusline would have stored.
	ctx := context.Background()
	st, err := store.Open(filepath.Join(h.stateDir(), "registry.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	p, err := st.GetAuthProfileByAlias(ctx, "work")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	session := now.Add(2*time.Hour + 10*time.Minute)
	week := now.Add(4 * 24 * time.Hour) // three of seven days gone
	if err := st.PutClaudeUsage(ctx, &store.ClaudeUsage{ProfileID: p.ID, Windows: []store.UsageWindow{
		{Kind: "session", Percent: 37, ResetsAt: &session, Source: store.UsageFromStatusline, At: now.Add(-20 * time.Second)},
		{Kind: "weekly_all", Percent: 61, ResetsAt: &week, Source: store.UsageFromPoll, At: now.Add(-3 * time.Minute)},
		{Kind: "weekly_scoped", Label: "Fable", Percent: 20, ResetsAt: &week, Source: store.UsageFromPoll, At: now.Add(-3 * time.Minute)},
	}}); err != nil {
		t.Fatal(err)
	}
	out := h.mustRun("usage")
	for _, want := range []string{"work", "acc-u@example.com", "session (5h)", "37%", "in 2h ", "week", "61%", "ahead of pace", "week · Fable", "20%", "statusline 20s ago", "n/a (setup-token)"} {
		if !strings.Contains(out, want) {
			t.Fatalf("usage lacks %q:\n%s", want, out)
		}
	}
	// Fable at 20% of a week three-sevenths gone is not ahead of pace.
	for _, line := range strings.Split(out, "\n") {
		if strings.Contains(line, "Fable") && strings.Contains(line, "ahead of pace") {
			t.Fatalf("Fable marked ahead of pace: %s", line)
		}
	}
	var env struct {
		Data []struct {
			Alias string
			Usage *struct{ Windows []struct{ Kind string } } `json:"usage"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(h.mustRun("--json", "usage")), &env); err != nil || len(env.Data) != 2 {
		t.Fatalf("json = %+v %v", env, err)
	}
	if list := h.mustRun("auth", "list"); !strings.Contains(list, "USAGE") || !strings.Contains(list, "5h 37% · 7d 61%") {
		t.Fatalf("auth list:\n%s", list)
	}
	if insp := h.mustRun("auth", "inspect", "work"); !strings.Contains(insp, "usage week · Fable") {
		t.Fatalf("inspect:\n%s", insp)
	}
	// With --json the error itself is the JSON answer.
	if out, errOut, code := h.run("--json", "usage", "--watch"); code == 0 || !strings.Contains(out+errOut, "--watch") {
		t.Fatalf("--json --watch: %d %s %s", code, out, errOut)
	}
}

func TestUsageHistoryShowsTokensAndNoDollarsForASubscription(t *testing.T) {
	h := newCLIHarness(t)
	h.mustRunStdin("sk-ant-oat01-FAKE\n", "auth", "add", "ci", "--credential", "setup-token", "--secret-stdin")
	if out, errOut, code := h.run("usage", "--history"); code != 0 || !strings.Contains(out+errOut, "no usage recorded") {
		t.Fatalf("empty history: %d %s %s", code, out, errOut)
	}
	ctx := context.Background()
	st, err := store.Open(filepath.Join(h.stateDir(), "registry.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	p, err := st.GetAuthProfileByAlias(ctx, "ci")
	if err != nil {
		t.Fatal(err)
	}
	at := time.Now().Add(-2 * time.Hour)
	old := time.Now().Add(-3 * 24 * time.Hour)
	if err := st.AddAgentUsage(ctx, []store.AgentUsage{
		{Bucket: at, Span: store.UsageMinute, SandboxID: "s1", SandboxName: "demo", ProfileID: p.ID, Model: "claude-fable-5-1",
			InputTokens: 12_345, OutputTokens: 950, CacheReadTokens: 4_560_000, CostUSD: 3.2, ActiveSeconds: 600},
		{Bucket: old, Span: store.UsageMinute, SandboxID: "s1", SandboxName: "demo", ProfileID: p.ID, Model: "claude-fable-5-1", InputTokens: 7},
	}); err != nil {
		t.Fatal(err)
	}
	out := h.mustRun("usage", "--history", "--since", "24h")
	for _, want := range []string{"PROFILE", "ci", "12.3k", "950", "4.56M", "10m0s"} {
		if !strings.Contains(out, want) {
			t.Fatalf("history lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "$") || strings.Contains(out, "12.4k") {
		t.Fatalf("a subscription shows dollars, or the older bucket counted:\n%s", out)
	}
	if out := h.mustRun("usage", "--history", "--since", "7d", "--by", "sandbox"); !strings.Contains(out, "SANDBOX") || !strings.Contains(out, "demo") || !strings.Contains(out, "12.4k") {
		t.Fatalf("by sandbox over a week:\n%s", out)
	}
	if out := h.mustRun("--json", "usage", "--history"); !strings.Contains(out, `"input_tokens": 12352`) || strings.Contains(out, "cost_usd") {
		t.Fatalf("a subscription's JSON carries dollars, or lacks its tokens:\n%s", out)
	}
	for _, bad := range [][]string{
		{"usage", "--since", "7d"},
		{"usage", "--history", "--since", "a week"},
		{"usage", "--history", "--watch"},
		{"usage", "--history", "--by", "account"},
	} {
		if _, _, code := h.run(bad...); code == 0 {
			t.Fatalf("%v was accepted", bad)
		}
	}
}

func TestActiveTextKeepsSecondsWithinAnHour(t *testing.T) {
	for in, want := range map[float64]string{0: "0s", 7.4: "7s", 79.41: "1m19s", 600: "10m0s", 2*3600 + 95: "2h2m0s"} {
		if got := activeText(in); got != want {
			t.Fatalf("activeText(%v) = %q, want %q", in, got, want)
		}
	}
}

func TestParsePeriod(t *testing.T) {
	for in, want := range map[string]time.Duration{"24h": 24 * time.Hour, "7d": 7 * 24 * time.Hour, "90m": 90 * time.Minute} {
		if got, err := parsePeriod(in); err != nil || got != want {
			t.Fatalf("%s = %v %v", in, got, err)
		}
	}
	for _, bad := range []string{"", "0d", "-1h", "d", "week"} {
		if _, err := parsePeriod(bad); err == nil {
			t.Fatalf("%q was accepted", bad)
		}
	}
}
