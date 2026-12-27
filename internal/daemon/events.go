package daemon

import (
	"context"
	"encoding/json"
	"io"
	"math"
	"net/http"
	"sync"
	"time"

	"github.com/darkodemic/smith/internal/auth"
	"github.com/darkodemic/smith/internal/claudeoauth"
	"github.com/darkodemic/smith/internal/network/egress"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/sandbox"
	"github.com/darkodemic/smith/internal/store"
	"github.com/darkodemic/smith/internal/uuidx"
)

// The event endpoint (ADR-0026 D5, D7) is where a sandbox's hooks and
// statusline report what the agent did: http://events.smith.internal/...,
// reached through smith-egress, which names the sandbox from its proxy token
// (egress.SandboxHeader). What a sandbox reports is advisory: it can only
// mislead smithd about itself and about the usage view of its own login,
// never reach another sandbox's credential.
const (
	maxHookBody        = 64 << 10
	maxStatuslineBody  = 16 << 10
	statuslineEvery    = 30 * time.Second
	maxStatuslineReset = 7 * 24 * time.Hour
	redeliverEvery     = 30 * time.Second
	// authFailuresBeforeRefresh is how many turns in a row may end on a
	// refused token, with the same generation delivered each time, before
	// smithd refreshes the login early instead of writing the same token
	// again; forcedRefreshEvery bounds that per login.
	authFailuresBeforeRefresh = 3
	forcedRefreshEvery        = time.Hour
	// forceRefreshAhead is an "ahead" that makes UseLogin refresh now.
	forceRefreshAhead  = 100 * 365 * 24 * time.Hour
	loginQuietWindow   = time.Hour
	hookStop           = "Stop"
	hookStopFailure    = "StopFailure"
	hookPromptSubmit   = "UserPromptSubmit"
	hookSessionStart   = "SessionStart"
	stopRateLimit      = "rate_limit"
	stopAuthentication = "authentication_failed"
)

// agentActivity remembers per sandbox the last hook event, which tells a
// refresh whether the agents of a login are between turns, and when a
// sandbox last reported its statusline or asked for its login again.
type agentActivity struct {
	mu         sync.Mutex
	last       map[string]activity
	statusline map[string]time.Time
	redeliver  map[string]time.Time
	// authFailed counts, per sandbox, the turns in a row that ended on a
	// refused token while the same generation was delivered; a delivery
	// of a newer generation resets it.
	authFailed map[string]authFailures
	// forcedRefresh is when a login was last refreshed early because of
	// those failures.
	forcedRefresh map[string]time.Time
}

type authFailures struct {
	generation int
	count      int
}

type activity struct {
	event string
	at    time.Time
	// limitedAt is when the last turn of the agent Smith launched stopped
	// at a usage limit, zero when it ended otherwise, and conversation is
	// the one that turn was in, empty when the hook did not say. The turns
	// of a background session leave both as they are.
	limitedAt    time.Time
	conversation string
}

func newAgentActivity() *agentActivity {
	return &agentActivity{last: map[string]activity{}, statusline: map[string]time.Time{}, redeliver: map[string]time.Time{},
		authFailed: map[string]authFailures{}, forcedRefresh: map[string]time.Time{}}
}

// authFailure counts one refused-token turn of a sandbox on generation gen
// and returns how many in a row there were on that generation.
func (a *agentActivity) authFailure(sandboxID string, gen int) int {
	a.mu.Lock()
	defer a.mu.Unlock()
	f := a.authFailed[sandboxID]
	if f.generation != gen {
		f = authFailures{generation: gen}
	}
	f.count++
	a.authFailed[sandboxID] = f
	return f.count
}

// record notes a turn event; own is false for one of a background session.
func (a *agentActivity) record(sandboxID string, v activity, own bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if !own {
		last := a.last[sandboxID]
		v.limitedAt, v.conversation = last.limitedAt, last.conversation
	}
	a.last[sandboxID] = v
}

func (a *agentActivity) get(sandboxID string) (activity, bool) {
	if a == nil {
		return activity{}, false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	v, ok := a.last[sandboxID]
	return v, ok
}

// allow reports whether a sandbox may do what is throttled per kind, and
// records it when it may.
func (a *agentActivity) allow(kind map[string]time.Time, sandboxID string, every time.Duration, now time.Time) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if last, ok := kind[sandboxID]; ok && now.Sub(last) < every {
		return false
	}
	kind[sandboxID] = now
	return true
}

// eventsHandler serves the event endpoint.
func (d *Daemon) eventsHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/hook", d.handleHook)
	mux.HandleFunc("POST /v1/statusline", d.handleStatusline)
	return mux
}

func eventSandbox(w http.ResponseWriter, r *http.Request) (string, bool) {
	id := r.Header.Get(egress.SandboxHeader)
	if !uuidx.Valid(id) {
		http.Error(w, "no sandbox", http.StatusBadRequest)
		return "", false
	}
	return id, true
}

// handleHook takes a Claude Code hook input (SessionStart,
// UserPromptSubmit, Stop, StopFailure). A turn that ends normally clears a
// limit; one that ends at a usage limit sets it; one that ends on a refused
// token gets the current login written again (ADR-0026 D4). Every input
// names the conversation the agent is in, which a /clear or a /resume
// changes; the next resume continues that one (ADR-0005).
func (d *Daemon) handleHook(w http.ResponseWriter, r *http.Request) {
	sandboxID, ok := eventSandbox(w, r)
	if !ok {
		return
	}
	var ev struct {
		Event        string `json:"hook_event_name"`
		Error        string `json:"error"`
		Conversation string `json:"session_id"`
		AgentPID     int    `json:"agent_pid"`
		At           int64  `json:"at"`
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, maxHookBody))
	if err != nil || json.Unmarshal(body, &ev) != nil || ev.Event == "" {
		http.Error(w, "not a hook input", http.StatusBadRequest)
		return
	}
	ctx := context.WithoutCancel(r.Context())
	now := time.Now()
	// Before the end of a turn wakes the rotation, whose stop of the agent
	// settles the report. A hook that names no conversation is one of an
	// agent launched before they did.
	own := true
	if d.service != nil && ev.Conversation != "" {
		report := sandbox.ConversationReport{ID: ev.Conversation, PID: ev.AgentPID}
		if ev.At > 0 {
			report.At = time.UnixMilli(ev.At)
		}
		own = d.service.ReportConversation(ctx, sandboxID, report)
	}
	// Entering a conversation neither begins nor ends a turn.
	if ev.Event != hookSessionStart {
		act := activity{event: ev.Event, at: now, conversation: ev.Conversation}
		if ev.Event == hookStopFailure && ev.Error == stopRateLimit {
			act.limitedAt = now
		}
		d.activity.record(sandboxID, act, own)
	}
	switch {
	case ev.Event == hookPromptSubmit:
		// A turn begins; record above marks the agent busy.
	case ev.Event == hookStop:
		_ = d.store.DeleteSandboxLimit(ctx, sandboxID)
		// The end of a turn is where rotation may move the agent (D8).
		d.turnEnded(ctx, sandboxID, now)
		d.wakeRotation()
	case ev.Event == hookStopFailure && ev.Error == stopRateLimit:
		d.markLimited(ctx, sandboxID, now)
		d.wakeRotation()
	case ev.Event == hookStopFailure && ev.Error == stopAuthentication:
		d.refusedToken(ctx, sandboxID, now)
	}
	w.WriteHeader(http.StatusNoContent)
}

// refusedToken handles a turn that ended on a refused token: the current
// login is written into the sandbox again (ADR-0026 D4). When the same
// generation was delivered before each of several refusals in a row, the
// token itself is bad although its expiry has not come: the login is then
// refreshed early, once an hour at most, instead of the same token being
// written for hours. Only a sandbox on a login profile gets either.
func (d *Daemon) refusedToken(ctx context.Context, sandboxID string, now time.Time) {
	p, ok := d.loginOf(ctx, sandboxID)
	if !ok {
		return
	}
	gen := 0
	if e, err := d.store.LatestAgentExecution(ctx, sandboxID); err == nil && e != nil {
		gen = e.SecretGeneration
	}
	if d.activity.authFailure(sandboxID, gen) >= authFailuresBeforeRefresh && d.activity.allow(d.activity.forcedRefresh, p.ID, forcedRefreshEvery, now) {
		d.logger.Warn("the agent keeps reporting a refused token; refreshing the login early", "sandbox", sandboxID, "profile", p.Alias, "generation", gen)
		go func() {
			if err := d.auth.UseLogin(ctx, p.ID, forceRefreshAhead, nil); err != nil {
				d.logger.Warn("early login refresh failed", "profile", p.Alias, "error", ops.Coerce(err).Message)
			}
		}()
		return
	}
	if d.service != nil && d.activity.allow(d.activity.redeliver, sandboxID, redeliverEvery, now) {
		go d.service.RedeliverLogin(ctx, sandboxID)
	}
}

// loginOf finds the login profile a sandbox's agent runs with.
func (d *Daemon) loginOf(ctx context.Context, sandboxID string) (*store.AuthProfile, bool) {
	e, err := d.store.LatestAgentExecution(ctx, sandboxID)
	if err != nil || e == nil || e.EndedAt != nil {
		return nil, false
	}
	p, err := d.store.GetAuthProfile(ctx, e.ProfileID)
	if err != nil || p.RemovedAt != nil || p.Credential != auth.CredentialLogin {
		return nil, false
	}
	return p, true
}

// markLimited records that a sandbox's agent stopped at a usage limit, until
// the reset of the window that is full, and asks for a fresh poll of the
// login's usage. The hook carries no reset time (spike S5), so it comes
// from the usage smithd knows.
func (d *Daemon) markLimited(ctx context.Context, sandboxID string, now time.Time) {
	p, ok := d.loginOf(ctx, sandboxID)
	if !ok {
		if e, err := d.store.LatestAgentExecution(ctx, sandboxID); err == nil && e != nil {
			_ = d.store.PutSandboxLimit(ctx, &store.SandboxLimit{SandboxID: sandboxID, ProfileID: e.ProfileID, LimitedAt: now, Reason: stopRateLimit})
		}
		return
	}
	lim := &store.SandboxLimit{SandboxID: sandboxID, ProfileID: p.ID, LimitedAt: now, Reason: stopRateLimit}
	d.usageMu.Lock()
	if u, err := d.store.GetClaudeUsage(ctx, p.ID); err == nil {
		lim.ResetsAt = limitReset(u.Windows)
		// A fresh look at the usage, but never sooner than the budget
		// allows: an answer younger than usageFresh is not asked for again,
		// and a 429's backoff stands (D9). A sandbox that keeps reporting
		// limits cannot make smithd spend the account's budget.
		next := now
		if u.PolledAt != nil && u.PolledAt.Add(usageFresh).After(next) {
			next = u.PolledAt.Add(usageFresh)
		}
		if u.PollErrorAt != nil && u.BackoffSeconds > 0 {
			if t := u.PollErrorAt.Add(time.Duration(u.BackoffSeconds) * time.Second); t.After(next) {
				next = t
			}
		}
		if u.NextPollAt == nil || next.Before(*u.NextPollAt) {
			u.NextPollAt = &next
			_ = d.store.PutClaudeUsage(ctx, u)
		}
	}
	d.usageMu.Unlock()
	if err := d.store.PutSandboxLimit(ctx, lim); err != nil {
		d.logger.Warn("cannot record a usage limit", "sandbox", sandboxID, "error", err.Error())
		return
	}
	resets := "unknown"
	if lim.ResetsAt != nil {
		resets = lim.ResetsAt.Format(time.RFC3339)
	}
	d.logger.Warn("agent stopped at a usage limit", "sandbox", sandboxID, "profile", p.Alias, "resets", resets, "code", auth.CodeQuotaOrRateLimit)
}

// limitReset picks the reset of the window that stopped the agent: the
// fullest one, and among equally full ones the one that resets last, which
// is when the agent can go on.
func limitReset(ws []store.UsageWindow) *time.Time {
	var best *store.UsageWindow
	for i := range ws {
		w := &ws[i]
		if w.ResetsAt == nil {
			continue
		}
		if best == nil || w.Percent > best.Percent || w.Percent == best.Percent && w.ResetsAt.After(*best.ResetsAt) {
			best = w
		}
	}
	if best == nil {
		return nil
	}
	return best.ResetsAt
}

// handleStatusline takes the rate_limits block of a statusline input: the
// session and weekly windows of the sandbox's login, without a request to
// Anthropic (spike S5; there are no per-model windows in it).
func (d *Daemon) handleStatusline(w http.ResponseWriter, r *http.Request) {
	sandboxID, ok := eventSandbox(w, r)
	if !ok {
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, maxStatuslineBody))
	if err != nil {
		http.Error(w, "unreadable", http.StatusBadRequest)
		return
	}
	var rl map[string]struct {
		Used     *float64        `json:"used_percentage"`
		ResetsAt json.RawMessage `json:"resets_at"`
	}
	if json.Unmarshal(body, &rl) != nil {
		http.Error(w, "not a rate_limits block", http.StatusBadRequest)
		return
	}
	w.WriteHeader(http.StatusNoContent)
	now := time.Now()
	if !d.activity.allow(d.activity.statusline, sandboxID, statuslineEvery, now) {
		return
	}
	ctx := context.WithoutCancel(r.Context())
	p, ok := d.loginOf(ctx, sandboxID)
	if !ok {
		return
	}
	d.usageMu.Lock()
	defer d.usageMu.Unlock()
	u, err := d.store.GetClaudeUsage(ctx, p.ID)
	if store.ErrNotFound(err) {
		u, err = &store.ClaudeUsage{ProfileID: p.ID}, nil
	}
	if err != nil {
		return
	}
	for key, kind := range map[string]string{"five_hour": claudeoauth.WindowSession, "seven_day": claudeoauth.WindowWeeklyAll} {
		v, ok := rl[key]
		if !ok || v.Used == nil || math.IsNaN(*v.Used) || math.IsInf(*v.Used, 0) {
			continue
		}
		// The sandbox's numbers are its word: a percentage outside 0..100
		// is clamped, a reset further than a week ahead is dropped (no
		// window lasts longer), so a misbehaving agent cannot make `smith
		// usage` or rotation read absurd values.
		resets := claudeoauth.ParseTime(v.ResetsAt)
		if resets != nil && resets.After(now.Add(maxStatuslineReset)) {
			resets = nil
		}
		u.Windows = putWindow(u.Windows, store.UsageWindow{Kind: kind, Percent: min(max(*v.Used, 0), 100), ResetsAt: resets, Source: store.UsageFromStatusline, At: now, SandboxID: sandboxID})
	}
	u.PassiveAt = &now
	if err := d.store.PutClaudeUsage(ctx, u); err != nil {
		d.logger.Warn("cannot store a statusline report", "sandbox", sandboxID, "error", err.Error())
	}
}

// putWindow replaces the window of the same kind, label and reporting
// sandbox, or adds it. A sandbox's report therefore never overwrites
// smithd's own reading (SandboxID ""), nor another sandbox's report.
func putWindow(ws []store.UsageWindow, w store.UsageWindow) []store.UsageWindow {
	for i := range ws {
		if ws[i].Kind == w.Kind && ws[i].Label == w.Label && ws[i].SandboxID == w.SandboxID {
			ws[i] = w
			return ws
		}
	}
	return append(ws, w)
}

// loginQuiet reports whether every agent on a login is between turns: its
// last hook event is the end of a turn, and newer than its launch. A login
// no agent runs with is quiet. An agent smithd has heard nothing from since
// it started is not: its hooks may be missing.
func (d *Daemon) loginQuiet(ctx context.Context, profileID string) bool {
	execs, err := d.store.ActiveLoginExecutions(ctx, profileID)
	if err != nil {
		return false
	}
	for _, e := range execs {
		act, ok := d.activity.get(e.SandboxID)
		if !ok || act.event != hookStop && act.event != hookStopFailure {
			return false
		}
		if e.StartedAt != nil && act.at.Before(*e.StartedAt) {
			return false
		}
	}
	return true
}
