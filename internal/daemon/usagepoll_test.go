package daemon

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"path/filepath"
	"testing"
	"time"

	"github.com/darkodemic/smith/internal/auth"
	"github.com/darkodemic/smith/internal/auth/secrets"
	"github.com/darkodemic/smith/internal/claudeoauth"
	"github.com/darkodemic/smith/internal/store"
)

// usageAnthropic answers usage polls from a script of results.
type usageAnthropic struct {
	countingAnthropic
	calls   int
	results []error
}

func (u *usageAnthropic) Usage(context.Context, string) (*claudeoauth.Usage, error) {
	u.calls++
	if len(u.results) > 0 {
		err := u.results[0]
		u.results = u.results[1:]
		if err != nil {
			return nil, err
		}
	}
	reset := time.Date(2026, 10, 22, 18, 0, 0, 0, time.UTC)
	return &claudeoauth.Usage{Windows: []claudeoauth.Window{{Kind: claudeoauth.WindowSession, Percent: 42, ResetsAt: &reset},
		{Kind: claudeoauth.WindowWeeklyScoped, Label: "Fable", Percent: 20}}}, nil
}

func TestPollUsageKeepsToItsScheduleAndBacksOffOn429(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	svc := auth.New(st, secrets.NewMemory())
	fake := &usageAnthropic{}
	svc.Login = fake
	now := time.Now()
	doc, _ := (&claudeoauth.Credential{
		OAuth:   claudeoauth.OAuth{AccessToken: "a", RefreshToken: "r", ExpiresAt: now.Add(6 * time.Hour).UnixMilli(), Scopes: []string{"user:inference"}},
		Account: json.RawMessage(`{"accountUuid":"acc","organizationUuid":"org"}`),
	}).Marshal()
	v, err := svc.Add(ctx, auth.AddRequest{Alias: "work", Kind: auth.TypeClaudeSubscription, Credential: auth.CredentialLogin, Secret: doc})
	if err != nil {
		t.Fatal(err)
	}
	d := &Daemon{store: st, auth: svc, logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	d.pollUsage(ctx, now)
	u, err := st.GetClaudeUsage(ctx, v.ID)
	if err != nil || fake.calls != 1 || len(u.Windows) != 2 || u.Windows[0].Percent != 42 || u.Windows[0].Source != store.UsageFromPoll || u.PolledAt == nil {
		t.Fatalf("first poll: calls %d, usage %+v %v", fake.calls, u, err)
	}
	// Nothing runs with the login: the next poll is about ten minutes out.
	if left := u.NextPollAt.Sub(now); left < 9*time.Minute || left > 11*time.Minute {
		t.Fatalf("next poll in %v", left)
	}
	d.pollUsage(ctx, now.Add(time.Minute))
	if fake.calls != 1 {
		t.Fatalf("polled before it was due: %d", fake.calls)
	}
	// A 429 backs off past Retry-After, and further with the next one.
	fake.results = []error{&claudeoauth.UsageError{Status: 429, RetryAfter: 10 * time.Minute}, &claudeoauth.UsageError{Status: 429}}
	later := now.Add(11 * time.Minute)
	d.pollUsage(ctx, later)
	u, _ = st.GetClaudeUsage(ctx, v.ID)
	if fake.calls != 2 || u.PollError == "" || u.BackoffSeconds != 630 || len(u.Windows) != 2 {
		t.Fatalf("after 429: calls %d, usage %+v", fake.calls, u)
	}
	d.pollUsage(ctx, later.Add(12*time.Minute))
	u, _ = st.GetClaudeUsage(ctx, v.ID)
	if fake.calls != 3 || u.BackoffSeconds != 945 {
		t.Fatalf("second 429: calls %d, backoff %d", fake.calls, u.BackoffSeconds)
	}
	// A good answer clears the backoff.
	d.pollUsage(ctx, later.Add(40*time.Minute))
	if u, _ = st.GetClaudeUsage(ctx, v.ID); fake.calls != 4 || u.BackoffSeconds != 0 || u.PollError != "" {
		t.Fatalf("recovered: calls %d, usage %+v", fake.calls, u)
	}
	// A quarantined login is never polled.
	l, _ := st.GetClaudeLogin(ctx, v.ID)
	l.RefreshErrorCode, l.RefreshError = "invalid_grant", "dead"
	if err := st.PutClaudeLogin(ctx, l); err != nil {
		t.Fatal(err)
	}
	d.pollUsage(ctx, later.Add(2*time.Hour))
	if fake.calls != 4 {
		t.Fatalf("a quarantined login was polled: %d", fake.calls)
	}
}
