// Package rotation decides when a sandbox's agent moves to another claude.ai
// login of its project, and to which (ADR-0026 D8). It is pure: the daemon
// hands it the usage windows smithd knows and the sandbox's last move, and
// acts on the decision.
//
// The rules are claude-swap's (src/claude_swap/autoswitch.py at commit
// 3a4e5c1, read 2026-10-23), whose anti-flap guards each answer a measured
// failure; the comments name the one each guard answers. claude-swap holds
// one active account per host, Smith one per sandbox, so the state the
// guards read (the last move, the cooldown) is the sandbox's.
package rotation

import (
	"math"
	"slices"
	"strings"
	"time"

	"github.com/darkodemic/smith/internal/claudeoauth"
)

// Strategies (D8).
const (
	// StrategyBest moves to the account with the most headroom.
	StrategyBest = "best"
	// StrategyConsumeFirst spends the account whose weekly window resets
	// soonest first, moving to it even below the threshold.
	StrategyConsumeFirst = "consume-first"
)

// Triggers of a move.
const (
	// TriggerProactive: the current account crossed the threshold.
	TriggerProactive = "proactive"
	// TriggerAtLimit: the current account has no headroom left, or the agent
	// stopped at a usage limit.
	TriggerAtLimit = "at-limit"
	// TriggerConsumeFirst: below the threshold, a sooner weekly reset.
	TriggerConsumeFirst = "consume-first"
)

// The anti-flap constants are claude-swap's measurements, not documented
// limits (D9).
const (
	// RecoveryHysteresis is how much sooner a target must come back than the
	// account it replaces when every account is above the threshold, so two
	// accounts whose windows roll over close together cannot trade places on
	// measurement jitter.
	RecoveryHysteresis = 300 * time.Second
	// RecoveryHorizon is how far out a sooner reset is still worth more than
	// real headroom.
	RecoveryHorizon = 4 * time.Hour
	// HeadroomRatio is the margin on the headroom axis, a ratio so a move is
	// one-way: one point more would ping-pong as the target burns it back.
	HeadroomRatio = 2.0
	// SpentHeadroom is the headroom below which an account counts as spent:
	// a point is under ten minutes of work.
	SpentHeadroom = 3.0
)

// Policy is a project's rotation policy.
type Policy struct {
	// Threshold is the utilization, in percent, at which the current
	// account is left.
	Threshold float64
	// Hysteresis is how many points more headroom a target must have than
	// the current account under StrategyBest.
	Hysteresis float64
	// Cooldown is the least time between two moves of one sandbox that are
	// not forced by a limit.
	Cooldown time.Duration
	Strategy string
}

// DefaultPolicy is claude-swap's default policy, which D8 adopts.
func DefaultPolicy(strategy string) Policy {
	if strategy == "" {
		strategy = StrategyBest
	}
	return Policy{Threshold: 90, Hysteresis: 10, Cooldown: 5 * time.Minute, Strategy: strategy}
}

// Window is one usage window of an account, as smithd last saw it.
// Passive marks a window a sandbox reported rather than smithd read: it
// never makes the account an agent runs on full on its own, so it cannot
// force a move; as a target it counts as reported. SandboxID names the
// reporting sandbox of a passive window, and At says when it was reported:
// a sandbox's word counts for its own decision only, and only while smithd
// has no newer reading of the same window (windowsFor).
type Window struct {
	Kind      string
	Label     string
	Percent   float64
	ResetsAt  *time.Time
	Passive   bool
	SandboxID string
	At        time.Time
}

// PassiveWindowFresh is how long a sandbox's report counts; an agent that
// stopped reporting must not pin its login's picture.
const PassiveWindowFresh = time.Hour

// windowsFor filters the windows of an account for the decision about one
// sandbox: smithd's own readings always; a passive window only when the
// sandbox itself reported it, recently, and smithd read nothing newer of
// that window. One sandbox's statusline therefore never moves another
// sandbox's agent, nor keeps a login out as a target for the whole fleet.
func windowsFor(a Account, sandboxID string, now time.Time) Account {
	out := Account{ID: a.ID, OutOfPool: a.OutOfPool}
	newest := map[string]time.Time{}
	for _, w := range a.Windows {
		if !w.Passive {
			out.Windows = append(out.Windows, w)
			if cur, ok := newest[w.Kind+"\x00"+w.Label]; !ok || w.At.After(cur) {
				newest[w.Kind+"\x00"+w.Label] = w.At
			}
		}
	}
	for _, w := range a.Windows {
		if !w.Passive || w.SandboxID != sandboxID {
			continue
		}
		if !w.At.IsZero() && now.Sub(w.At) > PassiveWindowFresh {
			continue
		}
		if cur, ok := newest[w.Kind+"\x00"+w.Label]; ok && !w.At.After(cur) {
			continue
		}
		out.Windows = append(out.Windows, w)
	}
	return out
}

// Account is a login with its last known windows; no windows means its
// usage is not known. OutOfPool marks a login an agent runs on that
// rotation never moves an agent onto: turned out of rotation, disabled, or
// no longer granted. An agent on it still moves off it.
type Account struct {
	ID        string
	Windows   []Window
	OutOfPool bool
}

// Departure is the last move rotation made for a sandbox: the snapshot the
// no-return bar compares against.
type Departure struct {
	From, To string
	At       time.Time
	Trigger  string
	// LeftHeadroom and LeftRecovery are the headroom and the binding
	// window's reset of the account left, when known.
	LeftHeadroom *float64
	LeftRecovery *time.Time
}

// Sandbox is a sandbox whose agent runs on a login of the pool.
type Sandbox struct {
	ID string
	// Current is the profile the agent runs with.
	Current string
	// Model is the model the agent works on; it picks the per-model weekly
	// window that counts. Empty counts none.
	Model string
	// Limited reports that the agent stopped at a usage limit.
	Limited bool
	// Last is rotation's last move of the sandbox, if any.
	Last *Departure
}

// Decision is what rotation decided for one sandbox.
type Decision struct {
	Sandbox string
	// Trigger is set when the sandbox should move; empty means it stays.
	Trigger string
	// To is the target profile; empty when there is none.
	To string
	// Left is the snapshot to record with the move, as Departure.
	Left Departure
	// WaitUntil and WaitFor are set when the agent is at its limit and no
	// account has room: the earliest moment an account of the pool comes
	// back, and which. WaitFor may be the current account.
	WaitUntil *time.Time
	WaitFor   string
	// Reason says why the sandbox stays, for the log.
	Reason string
}

// Decide decides for every sandbox of a pool. A target takes at most one
// move that is not forced by a limit per round, so sandboxes sharing stale
// numbers do not all land on the same account (D8); a sandbox at its limit
// moves wherever the ranking sends it. taken carries the targets of the
// round across calls, for logins several projects share; nil starts afresh.
// A taken target is only filtered out of the ranking: the verdicts that
// read the whole fleet (every account above the threshold, the best
// headroom on offer) still count it, so a sandbox waits a round for it
// rather than landing on a worse account.
func Decide(now time.Time, p Policy, pool []Account, sandboxes []Sandbox, taken map[string]bool) []Decision {
	if taken == nil {
		taken = map[string]bool{}
	}
	out := make([]Decision, 0, len(sandboxes))
	for _, sb := range sandboxes {
		d := decide(now, p, pool, sb, taken)
		if d.To != "" && d.Trigger != TriggerAtLimit {
			taken[d.To] = true
		}
		out = append(out, d)
	}
	return out
}

func decide(now time.Time, p Policy, pool []Account, sb Sandbox, taken map[string]bool) Decision {
	d := Decision{Sandbox: sb.ID}
	// The pool as this sandbox may see it: passive windows of other
	// sandboxes are not its business.
	filtered := make([]Account, 0, len(pool))
	for _, a := range pool {
		filtered = append(filtered, windowsFor(a, sb.ID, now))
	}
	pool = filtered
	byID := map[string]Account{}
	for _, a := range pool {
		byID[a.ID] = a
	}
	activeH := activeHeadroom(byID[sb.Current], sb.Model)
	switch {
	case sb.Limited:
		d.Trigger = TriggerAtLimit
	case activeH == nil:
		d.Reason = "the usage of the current account is not known"
		return d
	case 100-*activeH < p.Threshold:
		if p.Strategy != StrategyConsumeFirst {
			d.Reason = "below the threshold"
			return d
		}
		d.Trigger = TriggerConsumeFirst
	case *activeH <= 0:
		d.Trigger = TriggerAtLimit
	default:
		d.Trigger = TriggerProactive
	}
	if d.Trigger != TriggerAtLimit && sb.Last != nil && now.Sub(sb.Last.At) < p.Cooldown {
		d.Trigger, d.Reason = "", "cooldown"
		return d
	}
	var candidates []string
	for _, a := range pool {
		if a.ID != sb.Current && !a.OutOfPool {
			candidates = append(candidates, a.ID)
		}
	}
	hr := map[string]*float64{}
	for _, id := range candidates {
		hr[id] = headroom(byID[id], sb.Model)
	}
	skip := map[string]bool{}
	if d.Trigger != TriggerAtLimit {
		skip = taken
	}
	r := ranking{now: now, p: p, sb: sb, byID: byID, trigger: d.Trigger, candidates: candidates, headroom: hr, activeH: activeH, taken: skip}
	recovered := r.leftRecovered()
	bar := r.noReturn(recovered)
	ranked := r.rank(bar)
	if bar != "" && len(ranked) == 0 && recovered {
		ranked = r.rank("")
	}
	if len(ranked) > 0 {
		d.To = ranked[0]
		d.Left = Departure{From: sb.Current, To: d.To, At: now, Trigger: d.Trigger, LeftHeadroom: activeH, LeftRecovery: timeOf(bindingRecovery(byID[sb.Current], sb.Model, now))}
		return d
	}
	if d.Trigger != TriggerAtLimit {
		d.Trigger, d.Reason = "", "no account is a better place"
		return d
	}
	// At the limit with nowhere to go: wait for the account that comes back
	// first, the current one included.
	d.Trigger = ""
	best := math.Inf(1)
	for _, a := range pool {
		if a.OutOfPool && a.ID != sb.Current {
			continue // never a place to go
		}
		if at := recoveryOfExhausted(a, sb.Model, now); at < best {
			best, d.WaitFor = at, a.ID
		}
	}
	if math.IsInf(best, 1) {
		d.Reason = "every account is at its limit and no reset is known"
		return d
	}
	d.WaitUntil, d.Reason = timeOf(best), "every account is at its limit"
	return d
}

// ranking holds what one decision's candidate ranking reads.
type ranking struct {
	now        time.Time
	p          Policy
	sb         Sandbox
	byID       map[string]Account
	trigger    string
	candidates []string
	headroom   map[string]*float64
	activeH    *float64
	// taken are the targets this round already moved a sandbox onto.
	taken map[string]bool
}

func (r ranking) proactive() bool {
	return r.trigger == TriggerProactive || r.trigger == TriggerConsumeFirst
}

// rank filters and orders the candidates for the trigger
// (_rank_candidates). bar is the account the sandbox must not return to.
func (r ranking) rank(bar string) []string {
	consumeFirst := r.p.Strategy == StrategyConsumeFirst
	now := float64(r.now.Unix())
	var activeReset *float64
	if consumeFirst {
		activeReset = weeklyReset(r.byID[r.sb.Current], r.now)
	}
	// With every account above the threshold "land somewhere healthy" has
	// no answer, and the goal becomes "soonest back".
	allAbove := r.everyAccountAbove()
	best := 0.0
	for _, id := range r.candidates {
		if h := r.headroom[id]; h != nil && *h > best {
			best = *h
		}
	}
	active := 0.0
	if r.activeH != nil {
		active = *r.activeH
	}
	activeRec := 0.0
	if allAbove {
		activeRec = bindingRecovery(r.byID[r.sb.Current], r.sb.Model, r.now)
	}
	type ranked struct {
		key []float64
		id  string
	}
	var qualifying, fallback []ranked
	for _, id := range r.candidates {
		h := r.headroom[id]
		if h == nil || *h <= 0 || id == bar || r.taken[id] {
			continue
		}
		var reset *float64
		if consumeFirst {
			reset = weeklyReset(r.byID[id], r.now)
		}
		rec := 0.0
		if allAbove {
			rec = bindingRecovery(r.byID[id], r.sb.Model, r.now)
		}
		byRecovery := false
		if r.proactive() {
			// A landing at or over the threshold would trigger again on the
			// next round.
			if 100-*h >= r.p.Threshold && !allAbove {
				continue
			}
			switch {
			case allAbove:
				byRecovery = recoveryIsUseful(rec, activeRec, active, best, now)
				if byRecovery {
					if rec >= activeRec-RecoveryHysteresis.Seconds() {
						continue
					}
				} else if *h < active*HeadroomRatio {
					// The one-way fallback, used only when nothing else
					// qualifies.
					if active <= SpentHeadroom && *h >= active && rec < activeRec-RecoveryHysteresis.Seconds() {
						fallback = append(fallback, ranked{[]float64{0, rec, -*h}, id})
					}
					continue
				}
			case consumeFirst:
				if r.trigger == TriggerConsumeFirst && (reset == nil || activeReset == nil || *reset >= *activeReset) {
					continue
				}
			case r.activeH != nil:
				if *h-active < r.p.Hysteresis {
					continue
				}
			}
		}
		var key []float64
		switch {
		case allAbove && r.proactive():
			// Tiered, so a candidate back inside the horizon beats one
			// that is not, whatever its headroom.
			if byRecovery {
				key = []float64{0, rec, -*h}
			} else {
				key = []float64{1, -*h, rec}
			}
		case consumeFirst:
			k := math.Inf(1)
			if reset != nil {
				k = *reset
			}
			key = []float64{k, -*h}
		default:
			key = []float64{-*h}
		}
		qualifying = append(qualifying, ranked{key, id})
	}
	if len(qualifying) == 0 {
		qualifying = fallback
	}
	slices.SortStableFunc(qualifying, func(a, b ranked) int { return slices.Compare(a.key, b.key) })
	out := make([]string, 0, len(qualifying))
	for _, q := range qualifying {
		out = append(out, q.id)
	}
	return out
}

// everyAccountAbove reports whether the current account and every measured
// candidate are at or over the threshold. An unmeasured candidate does not
// block it as long as one was measured.
func (r ranking) everyAccountAbove() bool {
	if r.activeH == nil || 100-*r.activeH < r.p.Threshold {
		return false
	}
	measured := 0
	for _, id := range r.candidates {
		h := r.headroom[id]
		if h == nil {
			continue
		}
		measured++
		if 100-*h < r.p.Threshold {
			return false
		}
	}
	return measured > 0
}

// recoveryIsUseful decides whether a candidate is ranked by its reset
// rather than its headroom. The axis is a property of the pair: "either side
// inside the horizon" survives the swap a move makes, so the gate that let
// a move out is the one asked about the way back. Keyed on the candidate
// alone, a pair straddling the horizon (8 points back in 109 h, 3 points back
// in 3.5 h) rewrote credentials 47 times in 3.9 hours.
func recoveryIsUseful(candidateRec, activeRec, activeH, bestH, now float64) bool {
	if activeH <= SpentHeadroom && bestH <= SpentHeadroom {
		return true
	}
	return candidateRec-now <= RecoveryHorizon.Seconds() || activeRec-now <= RecoveryHorizon.Seconds()
}

// noReturn is the account the sandbox most recently left while it is still
// barred (_no_return_account). The bar refuses to undo rotation's own last
// move; a move by hand, a limit or a recovered account lifts it. Without it
// a burning pair crosses the boundary between the ratio and the spent gates
// again and again and moves back and forth.
func (r ranking) noReturn(recovered bool) string {
	last := r.sb.Last
	if !r.proactive() || last == nil || last.From == "" {
		return ""
	}
	if last.To != r.sb.Current {
		return ""
	}
	if !recovered {
		return last.From
	}
	if left := r.headroom[last.From]; left != nil {
		if r.activeH != nil {
			if *left >= *r.activeH*HeadroomRatio {
				return ""
			}
		} else if *left > 100-r.p.Threshold {
			return ""
		}
	}
	return last.From
}

// leftRecovered reports whether the account the sandbox left is a better
// proposition than when it left it (_left_account_recovered): it dominates
// the current account, gained headroom against the departure, or comes back
// meaningfully sooner. Burn of the current account alone cannot make it
// true. No snapshot releases: a permanent lockout is the worse failure.
func (r ranking) leftRecovered() bool {
	last := r.sb.Last
	if last == nil || last.From == "" {
		return true
	}
	if last.LeftHeadroom == nil && last.LeftRecovery == nil && last.Trigger == "" {
		return true
	}
	h := r.headroom[last.From]
	if h != nil {
		if r.activeH != nil {
			if *h > *r.activeH*HeadroomRatio+SpentHeadroom {
				return true
			}
		} else if *h > 100-r.p.Threshold {
			return true
		}
	}
	if last.LeftHeadroom != nil && h != nil && *h >= math.Min(*last.LeftHeadroom+SpentHeadroom, 100) {
		return true
	}
	was := math.Inf(1)
	if last.LeftRecovery != nil {
		was = float64(last.LeftRecovery.Unix())
	}
	return bindingRecovery(r.byID[last.From], r.sb.Model, r.now) < was-RecoveryHysteresis.Seconds()
}

// relevant lists the windows that gate an account for a model: the session
// and the week always, a model's weekly window when the model is it.
func relevant(a Account, model string) []Window {
	var out []Window
	m := strings.ToLower(model)
	for _, w := range a.Windows {
		switch w.Kind {
		case claudeoauth.WindowSession, claudeoauth.WindowWeeklyAll:
			out = append(out, w)
		case claudeoauth.WindowWeeklyScoped:
			if m != "" && w.Label != "" && strings.Contains(m, strings.ToLower(w.Label)) {
				out = append(out, w)
			}
		}
	}
	return out
}

// activeHeadroom is the headroom of the account an agent runs on, where a
// passive window at its limit counts as just under it: a sandbox's report
// alone moves the agent as a proactive move, past the cooldown and the
// guards, never as a forced one.
func activeHeadroom(a Account, model string) *float64 {
	h := headroom(a, model)
	if h == nil || *h > 0 {
		return h
	}
	for _, w := range relevant(a, model) {
		if w.Percent >= 100 && !w.Passive {
			return h
		}
	}
	capped := 0.1
	return &capped
}

// Headroom is 100 minus the fullest window that gates an account for a
// model; nil when no such window is known.
func Headroom(a Account, model string) *float64 { return headroom(a, model) }

// headroom is 100 minus the fullest window that gates the account; nil
// when no such window is known.
func headroom(a Account, model string) *float64 {
	ws := relevant(a, model)
	if len(ws) == 0 {
		return nil
	}
	top := ws[0].Percent
	for _, w := range ws[1:] {
		top = math.Max(top, w.Percent)
	}
	h := 100 - top
	return &h
}

// bindingRecovery is when the window holding the account back resets, in
// Unix seconds; +Inf when unknown or past. The binding window is picked
// first: picking among the windows with a known reset let a lower window
// win and report "back in an hour" for an account a week away.
func bindingRecovery(a Account, model string, now time.Time) float64 {
	ws := relevant(a, model)
	if len(ws) == 0 {
		return math.Inf(1)
	}
	top := ws[0]
	for _, w := range ws[1:] {
		if w.Percent > top.Percent {
			top = w
		}
	}
	if top.ResetsAt == nil || !top.ResetsAt.After(now) {
		return math.Inf(1)
	}
	return float64(top.ResetsAt.Unix())
}

// recoveryOfExhausted is when an account at its limit has room again: the
// latest reset among its full windows. +Inf when a full window has no known
// reset; an account with room is back now.
func recoveryOfExhausted(a Account, model string, now time.Time) float64 {
	ws := relevant(a, model)
	if len(ws) == 0 {
		return math.Inf(1)
	}
	latest, full := 0.0, false
	for _, w := range ws {
		if w.Percent < 100 {
			continue
		}
		full = true
		if w.ResetsAt == nil || !w.ResetsAt.After(now) {
			return math.Inf(1)
		}
		latest = math.Max(latest, float64(w.ResetsAt.Unix()))
	}
	if !full {
		return float64(now.Unix())
	}
	return latest
}

// weeklyReset is the reset of the weekly window, which consume-first ranks
// by; a reset already past counts as unknown.
func weeklyReset(a Account, now time.Time) *float64 {
	for _, w := range a.Windows {
		if w.Kind == claudeoauth.WindowWeeklyAll && w.ResetsAt != nil && w.ResetsAt.After(now) {
			t := float64(w.ResetsAt.Unix())
			return &t
		}
	}
	return nil
}

func timeOf(sec float64) *time.Time {
	if math.IsInf(sec, 0) {
		return nil
	}
	t := time.Unix(int64(sec), 0).UTC()
	return &t
}
