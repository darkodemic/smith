package auth

import (
	"context"
	"testing"
	"time"

	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/store"
)

// The history names profiles and projects, and only a profile that pays
// per token carries a cost that means money.
func TestUsageHistoryNamesTheGroupsAndMarksWhatIsBilled(t *testing.T) {
	ctx := context.Background()
	s, st := newService(t)
	sub, err := s.Add(ctx, AddRequest{Alias: "claude-work", Kind: TypeClaudeSubscription, Secret: []byte("FAKE-TOKEN")})
	if err != nil {
		t.Fatal(err)
	}
	gw, err := s.Add(ctx, AddRequest{Alias: "litellm-work", Kind: KindAnthropicGateway, Gateway: gateway("http://127.0.0.1:4000/v1"), Secret: []byte("FAKE-KEY")})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	if err := st.CreateProject(ctx, &store.Project{ID: "p1", Name: "demo", CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	at := now.Add(-time.Hour).Truncate(time.Minute)
	if err := st.AddAgentUsage(ctx, []store.AgentUsage{
		{Bucket: at, Span: store.UsageMinute, SandboxID: "s1", ProjectID: "p1", ProfileID: sub.ID, Model: "fable", InputTokens: 900, CostUSD: 4.5},
		{Bucket: at, Span: store.UsageMinute, SandboxID: "s2", ProjectID: "p1", ProfileID: gw.ID, Model: "company-sonnet", InputTokens: 100, CostUSD: 0.25},
	}); err != nil {
		t.Fatal(err)
	}
	rows, err := s.UsageHistory(ctx, now.Add(-24*time.Hour), "")
	if err != nil || len(rows) != 2 {
		t.Fatalf("by profile = %+v %v", rows, err)
	}
	byName := map[string]UsageHistoryRow{}
	for _, r := range rows {
		byName[r.Name] = r
	}
	if r := byName["claude-work"]; r.Kind != TypeClaudeSubscription || r.Billed || r.InputTokens != 900 || r.CostUSD != 0 {
		t.Fatalf("subscription = %+v", r)
	}
	if r := byName["litellm-work"]; r.Kind != KindAnthropicGateway || !r.Billed || r.CostUSD != 0.25 {
		t.Fatalf("gateway = %+v", r)
	}
	rows, err = s.UsageHistory(ctx, now.Add(-24*time.Hour), "project")
	if err != nil || len(rows) != 1 || rows[0].Name != "demo" || rows[0].InputTokens != 1000 {
		t.Fatalf("by project = %+v %v", rows, err)
	}
	if _, err := s.UsageHistory(ctx, now, "account"); ops.CategoryOf(err) != ops.CategoryInvalidInput {
		t.Fatalf("unknown group = %v", err)
	}
}
