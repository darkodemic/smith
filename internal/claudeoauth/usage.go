package claudeoauth

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/darkodemic/smith/internal/ops"
)

// UsageURL is the endpoint Claude Code's /usage reads (spike S4). It is not
// documented, and its budget is a measurement of claude-swap: about 28 to
// 30 requests in a sliding hour per account (ADR-0026 D9).
const UsageURL = "https://api.anthropic.com/api/oauth/usage"

// OAuthBeta is the beta header the usage endpoint wants.
const OAuthBeta = "oauth-2025-04-20"

// Window kinds (ADR-0026 D5): the session window of five hours, the weekly
// window over all models, and weekly windows of one model.
const (
	WindowSession      = "session"
	WindowWeeklyAll    = "weekly_all"
	WindowWeeklyScoped = "weekly_scoped"
)

// Window is one usage window of an account.
type Window struct {
	Kind string `json:"kind"`
	// Label names the model of a scoped window ("Fable").
	Label    string     `json:"label,omitempty"`
	Percent  float64    `json:"percent"`
	ResetsAt *time.Time `json:"resets_at,omitempty"`
	Severity string     `json:"severity,omitempty"`
}

// Usage is what the usage endpoint reports for an account.
type Usage struct {
	Windows []Window `json:"windows"`
}

// UsageError is a refused usage request; RetryAfter is what the server
// asked for on a 429.
type UsageError struct {
	Status     int
	RetryAfter time.Duration
}

func (e *UsageError) Error() string {
	if e.Status == http.StatusTooManyRequests {
		return "the Anthropic usage endpoint asked to slow down (429)"
	}
	return "the Anthropic usage endpoint answered " + strconv.Itoa(e.Status)
}

// Usage reads the usage windows of the account an access token belongs to.
func (c *Client) Usage(ctx context.Context, accessToken string) (*Usage, error) {
	endpoint := c.ep.Usage
	if endpoint == "" {
		endpoint = UsageURL
	}
	if err := c.check(endpoint); err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, ops.Wrap(ops.CategoryInternal, err, "cannot build the usage request")
	}
	req.Header.Set("Authorization", "Bearer "+accessToken)
	req.Header.Set("anthropic-beta", OAuthBeta)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", c.userAgent)
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, ops.Wrap(ops.CategoryBackend, err, "cannot reach the Anthropic usage endpoint")
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := readLimited(resp)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		ue := &UsageError{Status: resp.StatusCode}
		if s, err := strconv.Atoi(strings.TrimSpace(resp.Header.Get("Retry-After"))); err == nil && s > 0 {
			ue.RetryAfter = time.Duration(s) * time.Second
		}
		return nil, ue
	}
	return ParseUsage(body)
}

// ParseUsage reads a usage answer. The canonical part is limits[]; the
// older five_hour and seven_day blocks fill in when it is missing (spike
// S4). Percentages are 0 to 100.
func ParseUsage(body []byte) (*Usage, error) {
	var raw struct {
		Limits []struct {
			Kind     string          `json:"kind"`
			Percent  *float64        `json:"percent"`
			Severity string          `json:"severity"`
			ResetsAt json.RawMessage `json:"resets_at"`
			Scope    *struct {
				Model *struct {
					DisplayName string `json:"display_name"`
				} `json:"model"`
			} `json:"scope"`
		} `json:"limits"`
		FiveHour *legacyWindow `json:"five_hour"`
		SevenDay *legacyWindow `json:"seven_day"`
	}
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil, ops.Wrap(ops.CategoryBackend, err, "the Anthropic usage answer is not JSON")
	}
	u := &Usage{Windows: []Window{}}
	for _, l := range raw.Limits {
		if l.Percent == nil || l.Kind == "" {
			continue
		}
		w := Window{Kind: l.Kind, Percent: *l.Percent, Severity: l.Severity, ResetsAt: ParseTime(l.ResetsAt)}
		if l.Scope != nil && l.Scope.Model != nil {
			w.Label = l.Scope.Model.DisplayName
		}
		u.Windows = append(u.Windows, w)
	}
	if len(u.Windows) == 0 {
		for kind, lw := range map[string]*legacyWindow{WindowSession: raw.FiveHour, WindowWeeklyAll: raw.SevenDay} {
			if lw != nil && lw.Utilization != nil {
				u.Windows = append(u.Windows, Window{Kind: kind, Percent: *lw.Utilization, ResetsAt: ParseTime(lw.ResetsAt)})
			}
		}
		SortWindows(u.Windows)
	}
	return u, nil
}

type legacyWindow struct {
	Utilization *float64        `json:"utilization"`
	ResetsAt    json.RawMessage `json:"resets_at"`
}

// ParseTime reads a reset time written as an RFC 3339 string or as epoch
// seconds (the statusline's form); nil when it is neither.
func ParseTime(raw json.RawMessage) *time.Time {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		if t, err := time.Parse(time.RFC3339, s); err == nil {
			t = t.UTC()
			return &t
		}
		return nil
	}
	var n float64
	if json.Unmarshal(raw, &n) == nil && n > 0 {
		t := time.Unix(int64(n), 0).UTC()
		return &t
	}
	return nil
}

// SortWindows orders windows as people read them: the session, the week,
// then the weeks of single models by name.
func SortWindows(ws []Window) {
	rank := map[string]int{WindowSession: 0, WindowWeeklyAll: 1, WindowWeeklyScoped: 2}
	for i := 1; i < len(ws); i++ {
		for j := i; j > 0; j-- {
			a, b := ws[j-1], ws[j]
			ra, okA := rank[a.Kind]
			rb, okB := rank[b.Kind]
			if !okA {
				ra = 3
			}
			if !okB {
				rb = 3
			}
			if ra < rb || ra == rb && a.Label <= b.Label {
				break
			}
			ws[j-1], ws[j] = b, a
		}
	}
}
