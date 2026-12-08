package daemon

import (
	"context"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/darkodemic/smith/internal/claudeoauth"
	"github.com/darkodemic/smith/internal/store"
)

// lockedAnthropic counts refreshes under a lock: the forced refresh runs in
// a goroutine of the daemon while the test reads the count.
type lockedAnthropic struct {
	countingAnthropic
	mu sync.Mutex
	n  int
}

func (l *lockedAnthropic) Refresh(ctx context.Context, old claudeoauth.OAuth) (*claudeoauth.Refreshed, error) {
	l.mu.Lock()
	l.n++
	l.mu.Unlock()
	return l.countingAnthropic.Refresh(ctx, old)
}

func (l *lockedAnthropic) refreshes() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.n
}

// Review finding G4: an agent that keeps ending its turns on a refused
// token while the same generation is delivered has a bad token, not a
// missing file; after three such turns the login is refreshed early, once.
func TestRepeatedRefusedTokensRefreshTheLoginEarly(t *testing.T) {
	d, _, _ := eventDaemon(t, 45*time.Minute)
	h := d.eventsHandler()
	fake := &lockedAnthropic{}
	d.auth.Login = fake
	for i := 0; i < authFailuresBeforeRefresh-1; i++ {
		if code := post(t, h, "/v1/hook", eventSandboxID, `{"hook_event_name":"StopFailure","error":"authentication_failed"}`); code != http.StatusNoContent {
			t.Fatalf("hook: %d", code)
		}
	}
	if fake.refreshes() != 0 {
		t.Fatalf("refreshed before the threshold: %d", fake.refreshes())
	}
	post(t, h, "/v1/hook", eventSandboxID, `{"hook_event_name":"StopFailure","error":"authentication_failed"}`)
	deadline := time.Now().Add(3 * time.Second)
	for fake.refreshes() == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if fake.refreshes() != 1 {
		t.Fatalf("the third refusal refreshes once, got %d", fake.refreshes())
	}
	// More refusals within the hour do not refresh again.
	for i := 0; i < 3; i++ {
		post(t, h, "/v1/hook", eventSandboxID, `{"hook_event_name":"StopFailure","error":"authentication_failed"}`)
	}
	time.Sleep(50 * time.Millisecond)
	if fake.refreshes() != 1 {
		t.Fatalf("a forced refresh is bounded to one an hour, got %d", fake.refreshes())
	}
}

// Review findings G2 and G7: a statusline report is stored under the
// reporting sandbox, never over smithd's own reading, and its numbers are
// clamped to what a window can be.
func TestStatuslineReportsAreKeyedBySandboxAndClamped(t *testing.T) {
	ctx := context.Background()
	d, st, profileID := eventDaemon(t, 45*time.Minute)
	h := d.eventsHandler()
	now := time.Now()
	polled := store.UsageWindow{Kind: "session", Percent: 20, Source: store.UsageFromPoll, At: now}
	if err := st.PutClaudeUsage(ctx, &store.ClaudeUsage{ProfileID: profileID, Windows: []store.UsageWindow{polled}, PolledAt: &now}); err != nil {
		t.Fatal(err)
	}
	far := now.Add(30 * 24 * time.Hour).Unix()
	body := `{"five_hour":{"used_percentage":250,"resets_at":` + itoa64(far) + `},"seven_day":{"used_percentage":-4}}`
	if code := post(t, h, "/v1/statusline", eventSandboxID, body); code != http.StatusNoContent {
		t.Fatalf("statusline: %d", code)
	}
	u, err := st.GetClaudeUsage(ctx, profileID)
	if err != nil || len(u.Windows) != 3 {
		t.Fatalf("usage = %+v %v", u, err)
	}
	for _, w := range u.Windows {
		switch {
		case w.Source == store.UsageFromPoll:
			if w.Percent != 20 || w.SandboxID != "" {
				t.Fatalf("smithd's reading was touched: %+v", w)
			}
		case w.Kind == "session":
			if w.Percent != 100 || w.ResetsAt != nil || w.SandboxID != eventSandboxID {
				t.Fatalf("session report not clamped or not keyed: %+v", w)
			}
		case w.Kind == "weekly_all":
			if w.Percent != 0 || w.SandboxID != eventSandboxID {
				t.Fatalf("week report not clamped or not keyed: %+v", w)
			}
		}
	}
}

func itoa64(n int64) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	for n > 0 {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
	}
	return string(b)
}
