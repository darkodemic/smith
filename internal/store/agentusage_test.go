package store

import (
	"context"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestAgentUsageAddsUpGroupsAndRollsUp(t *testing.T) {
	ctx := context.Background()
	s, err := Open(filepath.Join(t.TempDir(), "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	m1 := time.Date(2026, 9, 1, 10, 0, 0, 0, time.UTC)
	m2 := m1.Add(time.Minute)
	recent := time.Date(2026, 10, 22, 9, 0, 0, 0, time.UTC)
	rows := []AgentUsage{
		{Bucket: m1, Span: UsageMinute, SandboxID: "s1", SandboxName: "one", ProjectID: "p", ProfileID: "work", Model: "sonnet", InputTokens: 10, OutputTokens: 5},
		{Bucket: m1, Span: UsageMinute, SandboxID: "s1", SandboxName: "one", ProjectID: "p", ProfileID: "work", Model: "sonnet", InputTokens: 1, CacheReadTokens: 100},
		{Bucket: m2, Span: UsageMinute, SandboxID: "s1", SandboxName: "one", ProjectID: "p", ProfileID: "work", Model: "fable", OutputTokens: 7, ActiveSeconds: 12.5},
		{Bucket: recent, Span: UsageMinute, SandboxID: "s2", SandboxName: "two", ProjectID: "q", ProfileID: "ci", Model: "sonnet", InputTokens: 1000, CostUSD: 0.5},
	}
	if err := s.AddAgentUsage(ctx, rows); err != nil {
		t.Fatal(err)
	}
	all, err := s.AgentUsageHistory(ctx, m1.Add(-time.Hour), "profile")
	if err != nil || len(all) != 2 || all[0].Key != "ci" || all[1].Key != "work" || all[1].InputTokens != 11 || all[1].CacheReadTokens != 100 || all[1].OutputTokens != 12 {
		t.Fatalf("by profile = %+v %v", all, err)
	}
	byModel, _ := s.AgentUsageHistory(ctx, m1.Add(-time.Hour), "model")
	if len(byModel) != 2 || byModel[0].Key != "sonnet" || byModel[0].InputTokens != 1011 {
		t.Fatalf("by model = %+v", byModel)
	}
	bySandbox, _ := s.AgentUsageHistory(ctx, m1.Add(-time.Hour), "sandbox")
	if len(bySandbox) != 2 || bySandbox[0].Name != "two" || bySandbox[1].Name != "one" {
		t.Fatalf("by sandbox = %+v", bySandbox)
	}
	if since, _ := s.AgentUsageHistory(ctx, recent.Add(-time.Hour), "profile"); len(since) != 1 || since[0].Key != "ci" {
		t.Fatalf("since = %+v", since)
	}
	// Minutes older than the cut become one day row each; totals stay.
	n, err := s.RollupAgentUsage(ctx, recent.Add(-24*time.Hour))
	if err != nil || n != 2 {
		t.Fatalf("rolled up %d rows: %v", n, err)
	}
	after, _ := s.AgentUsageHistory(ctx, m1.Add(-time.Hour), "profile")
	if len(after) != 2 || after[1].InputTokens != 11 || after[1].OutputTokens != 12 || after[1].ActiveSeconds != 12.5 {
		t.Fatalf("after rollup = %+v", after)
	}
	var minutes, days int
	_ = s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM agent_usage WHERE span = 'minute'`).Scan(&minutes)
	_ = s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM agent_usage WHERE span = 'day'`).Scan(&days)
	if minutes != 1 || days != 2 {
		t.Fatalf("minutes %d, days %d", minutes, days)
	}
	// A second rollup of the same span adds nothing twice.
	if n, _ := s.RollupAgentUsage(ctx, recent.Add(-24*time.Hour)); n != 0 {
		t.Fatalf("second rollup folded %d rows", n)
	}
}

func TestTheSQLCapIsTheRowCap(t *testing.T) {
	want := strconv.FormatInt(UsageRowCap, 10)
	if n := strings.Count(addCapped, ", "+want+")"); n != 4 {
		t.Fatalf("addCapped caps %d columns at %s:\n%s", n, want, addCapped)
	}
}
