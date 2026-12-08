package auth

import (
	"context"
	"time"

	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/store"
)

// UsageView is the usage of one profile as `smith usage` shows it
// (ADR-0026 D5): the windows smithd knows for a login, and the sandboxes
// whose agent stopped at a limit. Profiles of other forms have no windows.
type UsageView struct {
	Alias      string              `json:"alias"`
	Kind       string              `json:"kind"`
	Credential string              `json:"credential,omitempty"`
	Login      *store.ClaudeLogin  `json:"login,omitempty"`
	LoginState string              `json:"login_state,omitempty"`
	Usage      *store.ClaudeUsage  `json:"usage,omitempty"`
	Limited    []UsageLimitedAgent `json:"limited,omitempty"`
	// Rotation lists the sandboxes on this profile that rotation waits for
	// or gave up on (ADR-0026 D8).
	Rotation []UsageRotationNote `json:"rotation,omitempty"`
}

// UsageRotationNote is a sandbox rotation waits for, until an account of
// its project is back, or stopped continuing.
type UsageRotationNote struct {
	Sandbox      string     `json:"sandbox"`
	WaitingUntil *time.Time `json:"waiting_until,omitempty"`
	WaitingFor   string     `json:"waiting_for,omitempty"`
	HaltedAt     *time.Time `json:"halted_at,omitempty"`
	Continues    int        `json:"continues,omitempty"`
}

// UsageLimitedAgent is a sandbox whose agent stopped at a usage limit.
type UsageLimitedAgent struct {
	Sandbox string              `json:"sandbox"`
	Limit   *store.SandboxLimit `json:"limit"`
}

// Usage lists the usage of every live agent profile; git-forge profiles
// pay for nothing and are left out.
func (s *Service) Usage(ctx context.Context) ([]UsageView, error) {
	profiles, err := s.store.ListAuthProfiles(ctx, false)
	if err != nil {
		return nil, err
	}
	limits, err := s.store.SandboxLimits(ctx)
	if err != nil {
		return nil, err
	}
	notes, err := s.rotationNotes(ctx)
	if err != nil {
		return nil, err
	}
	out := []UsageView{}
	for _, p := range profiles {
		if p.Type == TypeGitForge {
			continue
		}
		v := UsageView{Alias: p.Alias, Kind: s.kindOf(ctx, p), Credential: p.Credential}
		if p.Credential == CredentialLogin {
			if l, err := s.store.GetClaudeLogin(ctx, p.ID); err == nil {
				v.Login, v.LoginState = l, LoginStateOf(l, s.now())
			}
			if u, err := s.store.GetClaudeUsage(ctx, p.ID); err == nil {
				v.Usage = u
			}
		}
		for _, l := range limits {
			if l.ProfileID != p.ID {
				continue
			}
			name := l.SandboxID
			if sb, err := s.store.GetSandbox(ctx, l.SandboxID); err == nil {
				name = sb.Name
			}
			v.Limited = append(v.Limited, UsageLimitedAgent{Sandbox: name, Limit: l})
		}
		v.Rotation = notes[p.ID]
		out = append(out, v)
	}
	return out, nil
}

// rotationNotes gathers rotation's waiting and halted sandboxes by the
// profile their agent runs on.
func (s *Service) rotationNotes(ctx context.Context) (map[string][]UsageRotationNote, error) {
	states, err := s.store.SandboxRotationNotes(ctx)
	if err != nil {
		return nil, err
	}
	out := map[string][]UsageRotationNote{}
	for _, st := range states {
		e, err := s.store.LatestAgentExecution(ctx, st.SandboxID)
		if err != nil || e == nil || e.EndedAt != nil {
			continue
		}
		n := UsageRotationNote{Sandbox: st.SandboxID, WaitingUntil: st.WaitingUntil, HaltedAt: st.HaltedAt, Continues: st.Continues}
		if sb, err := s.store.GetSandbox(ctx, st.SandboxID); err == nil {
			n.Sandbox = sb.Name
		}
		if p, err := s.store.GetAuthProfile(ctx, st.WaitingFor); err == nil {
			n.WaitingFor = p.Alias
		}
		out[e.ProfileID] = append(out[e.ProfileID], n)
	}
	return out, nil
}

// UsageHistoryRow is the token usage of one group over a period (ADR-0026
// D6). Kind is set for a profile, and Billed when that profile pays per
// token. Only such a row carries a cost: a subscription's cost would be
// Claude Code's estimate of what the tokens cost elsewhere, not a charge,
// and a project, model or sandbox mixes profiles.
type UsageHistoryRow struct {
	store.AgentUsageTotal
	Kind   string `json:"kind,omitempty"`
	Billed bool   `json:"billed,omitempty"`
}

// UsageGroups are the groupings of the usage history.
var UsageGroups = []string{"profile", "project", "model", "sandbox"}

// UsageHistory sums the token usage since a moment, grouped, with the names
// of the profiles and projects.
func (s *Service) UsageHistory(ctx context.Context, since time.Time, by string) ([]UsageHistoryRow, error) {
	if by == "" {
		by = "profile"
	}
	known := false
	for _, g := range UsageGroups {
		known = known || g == by
	}
	if !known {
		return nil, ops.Newf(ops.CategoryInvalidInput, "usage cannot be grouped by %q; use profile, project, model or sandbox", by)
	}
	totals, err := s.store.AgentUsageHistory(ctx, since, by)
	if err != nil {
		return nil, err
	}
	out := make([]UsageHistoryRow, 0, len(totals))
	for _, t := range totals {
		r := UsageHistoryRow{AgentUsageTotal: t}
		switch by {
		case "profile":
			if p, err := s.store.GetAuthProfile(ctx, t.Key); err == nil {
				r.Name, r.Kind = p.Alias, s.kindOf(ctx, p)
				r.Billed = p.Type == TypeAPIKey
			}
		case "project":
			if p, err := s.store.GetProject(ctx, t.Key); err == nil {
				r.Name = p.Name
			}
		}
		if !r.Billed {
			r.CostUSD = 0
		}
		out = append(out, r)
	}
	return out, nil
}
