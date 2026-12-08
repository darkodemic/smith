package rotation

import (
	"fmt"
	"testing"
	"time"

	"github.com/darkodemic/smith/internal/claudeoauth"
)

// The cases are claude-swap's tests (tests/test_autoswitch.py at 3a4e5c1),
// each a failure they measured; the names say which.

var t0 = time.Date(2026, 10, 23, 8, 0, 0, 0, time.UTC)

// usage is claude-swap's test shape: the session window at pct, the week
// empty.
func usage(id string, pct float64, resetIn time.Duration) Account {
	s := Window{Kind: claudeoauth.WindowSession, Percent: pct}
	if resetIn != 0 {
		at := t0.Add(resetIn)
		s.ResetsAt = &at
	}
	return Account{ID: id, Windows: []Window{s, {Kind: claudeoauth.WindowWeeklyAll}}}
}

func decideOne(t *testing.T, p Policy, pool []Account, sb Sandbox) Decision {
	t.Helper()
	return Decide(t0, p, pool, []Sandbox{sb}, nil)[0]
}

// onOne is a sandbox whose agent runs on account 1.
func onOne() Sandbox { return Sandbox{ID: "s1", Current: "1"} }

func TestTheThresholdAndTheHysteresisDecideAProactiveMove(t *testing.T) {
	p := DefaultPolicy("")
	if d := decideOne(t, p, []Account{usage("1", 85, 0), usage("2", 10, 0)}, onOne()); d.To != "" || d.Reason != "below the threshold" {
		t.Fatalf("below the threshold = %+v", d)
	}
	// 95 -> 86 is only 9 points better.
	if d := decideOne(t, p, []Account{usage("1", 95, 0), usage("2", 86, 0), usage("3", 88, 0)}, onOne()); d.To != "" || d.WaitUntil != nil {
		t.Fatalf("marginal candidates = %+v", d)
	}
	if d := decideOne(t, p, []Account{usage("1", 95, 0), usage("2", 84, 0)}, onOne()); d.To != "2" || d.Trigger != TriggerProactive {
		t.Fatalf("a candidate past the margin = %+v", d)
	}
	// A tie goes to the earlier account of the pool.
	if d := decideOne(t, p, []Account{usage("1", 95, 0), usage("2", 30, 0), usage("3", 30, 0)}, onOne()); d.To != "2" {
		t.Fatalf("tie = %+v", d)
	}
	// #115: the 7-day window binds the candidate, the 5-hour one the active.
	a := Account{ID: "1", Windows: []Window{{Kind: claudeoauth.WindowSession, Percent: 99}, {Kind: claudeoauth.WindowWeeklyAll, Percent: 24}}}
	b := Account{ID: "2", Windows: []Window{{Kind: claudeoauth.WindowSession, Percent: 3}, {Kind: claudeoauth.WindowWeeklyAll, Percent: 89}}}
	if d := decideOne(t, p, []Account{a, b}, onOne()); d.To != "2" {
		t.Fatalf("#115 = %+v", d)
	}
	if d := decideOne(t, p, []Account{usage("1", 95, 0), {ID: "2"}, {ID: "3"}}, onOne()); d.To != "" {
		t.Fatalf("unknown candidates = %+v", d)
	}
}

func TestTheCooldownHoldsOnlyAMoveTheLimitDoesNotForce(t *testing.T) {
	p := DefaultPolicy("")
	recent := onOne()
	recent.Last = &Departure{From: "3", To: "1", At: t0.Add(-10 * time.Second), Trigger: TriggerProactive}
	if d := decideOne(t, p, []Account{usage("1", 95, 0), usage("2", 10, 0), usage("3", 10, 0)}, recent); d.To != "" || d.Reason != "cooldown" {
		t.Fatalf("cooldown = %+v", d)
	}
	if d := decideOne(t, p, []Account{usage("1", 100, 0), usage("2", 10, 0), usage("3", 50, 0)}, recent); d.To != "2" || d.Trigger != TriggerAtLimit {
		t.Fatalf("at the limit = %+v", d)
	}
	recent.Last.At = t0.Add(-400 * time.Second)
	if d := decideOne(t, p, []Account{usage("1", 95, 0), usage("2", 10, 0), usage("3", 50, 0)}, recent); d.To != "2" {
		t.Fatalf("after the cooldown = %+v", d)
	}
}

func TestALimitEscapesTheBarsButNeverLandsOnAFullAccount(t *testing.T) {
	p := DefaultPolicy("")
	if d := decideOne(t, p, []Account{usage("1", 100, 0), usage("2", 85, 0), usage("3", 97, 0)}, onOne()); d.To != "2" || d.Trigger != TriggerAtLimit {
		t.Fatalf("at the limit = %+v", d)
	}
	if d := decideOne(t, p, []Account{usage("1", 100, 0), usage("2", 100, 0), usage("3", 99, 0)}, onOne()); d.To != "3" {
		t.Fatalf("never onto a full account = %+v", d)
	}
	// The agent stopped at a limit the numbers do not show yet.
	limited := onOne()
	limited.Limited = true
	if d := decideOne(t, p, []Account{usage("1", 40, 0), usage("2", 60, 0)}, limited); d.To != "2" || d.Trigger != TriggerAtLimit {
		t.Fatalf("a limit the agent reported = %+v", d)
	}
}

func TestWithEveryAccountFullTheSandboxWaitsForTheFirstBack(t *testing.T) {
	p := DefaultPolicy("")
	d := decideOne(t, p, []Account{usage("1", 100, 4*time.Hour), usage("2", 100, 150*time.Minute), usage("3", 100, 3*time.Hour)}, onOne())
	if d.To != "" || d.WaitFor != "2" || d.WaitUntil == nil || !d.WaitUntil.Equal(t0.Add(150*time.Minute)) {
		t.Fatalf("all full = %+v", d)
	}
	// A reset already past is not a time to wait for.
	d = decideOne(t, p, []Account{usage("1", 100, -time.Minute), usage("2", 100, -time.Minute)}, onOne())
	if d.WaitUntil != nil {
		t.Fatalf("past resets = %+v", d)
	}
	// Two full windows: the account is back at the later reset.
	at1, at2 := t0.Add(time.Hour), t0.Add(30*time.Hour)
	dual := Account{ID: "2", Windows: []Window{{Kind: claudeoauth.WindowSession, Percent: 100, ResetsAt: &at1}, {Kind: claudeoauth.WindowWeeklyAll, Percent: 100, ResetsAt: &at2}}}
	d = decideOne(t, p, []Account{usage("1", 100, 10*time.Hour), dual}, onOne())
	if d.WaitFor != "1" || !d.WaitUntil.Equal(t0.Add(10*time.Hour)) {
		t.Fatalf("dual-full candidate = %+v", d)
	}
}

func TestWithEveryAccountAboveTheThresholdTheSoonestBackWins(t *testing.T) {
	p := DefaultPolicy("")
	// 60 s sooner is not worth a move; an hour is.
	if d := decideOne(t, p, []Account{usage("1", 99, 600*time.Second), usage("2", 98, 660*time.Second), usage("3", 100, 600*time.Second)}, onOne()); d.To != "" {
		t.Fatalf("near-equal = %+v", d)
	}
	if d := decideOne(t, p, []Account{usage("1", 99, time.Hour), usage("2", 98, 10*time.Minute), usage("3", 100, time.Minute)}, onOne()); d.To != "2" {
		t.Fatalf("an hour sooner = %+v", d)
	}
	// All spent, days out: go where quota returns first.
	if d := decideOne(t, p, []Account{usage("1", 99, 109*time.Hour), usage("2", 99, 80*time.Hour), usage("3", 99, 50*time.Hour)}, onOne()); d.To != "3" {
		t.Fatalf("all spent = %+v", d)
	}
	if d := decideOne(t, p, []Account{usage("1", 99, 50*time.Hour), usage("2", 99, 80*time.Hour), usage("3", 99, 109*time.Hour)}, onOne()); d.To != "" {
		t.Fatalf("already on the soonest = %+v", d)
	}
	// Above the spent band real headroom beats a sooner reset.
	if d := decideOne(t, p, []Account{usage("1", 98, 109*time.Hour), usage("2", 90, 80*time.Hour), usage("3", 99, 50*time.Hour)}, onOne()); d.To != "2" {
		t.Fatalf("real headroom = %+v", d)
	}
	if d := decideOne(t, p, []Account{usage("1", 97, 50*time.Hour), usage("2", 91, 109*time.Hour), usage("3", 98, 60*time.Hour)}, onOne()); d.To != "2" {
		t.Fatalf("headroom past the horizon = %+v", d)
	}
	// Half a point more must not buy a 490-hour wait.
	if d := decideOne(t, p, []Account{usage("1", 99.5, 300*time.Hour), usage("2", 99.5, 10*time.Hour), usage("3", 99, 500*time.Hour)}, onOne()); d.To != "2" {
		t.Fatalf("spent fleet = %+v", d)
	}
	// Equal headroom past the horizon: the sooner reset breaks the tie.
	if d := decideOne(t, p, []Account{usage("1", 96, 300*time.Hour), usage("2", 92, 500*time.Hour), usage("3", 92, 5*time.Hour)}, onOne()); d.To != "3" {
		t.Fatalf("tie past the horizon = %+v", d)
	}
}

// walk runs rounds over one sandbox, applying each move and letting burn
// change the numbers, and returns the account of each round.
func walk(p Policy, rounds int, pool func(round int) []Account, burn func(active string)) []string {
	sb := onOne()
	var seen []string
	for i := range rounds {
		now := t0.Add(time.Duration(i) * 301 * time.Second)
		d := Decide(now, p, pool(i), []Sandbox{sb}, nil)[0]
		if d.To != "" {
			left := d.Left
			sb.Last = &left
			sb.Current = d.To
		}
		seen = append(seen, sb.Current)
		if burn != nil {
			burn(sb.Current)
		}
	}
	return seen
}

func moves(seen []string) int {
	n := 0
	for i := 1; i < len(seen); i++ {
		if seen[i] != seen[i-1] {
			n++
		}
	}
	return n
}

// The 47-rewrite incident: a pair straddling the horizon must not trade
// places on frozen numbers.
func TestAPairStraddlingTheHorizonDoesNotPingPong(t *testing.T) {
	p := DefaultPolicy("")
	far, near := t0.Add(109*time.Hour), t0.Add(3*time.Hour+30*time.Minute)
	seen := walk(p, 6, func(int) []Account {
		return []Account{
			{ID: "1", Windows: []Window{{Kind: claudeoauth.WindowSession, Percent: 92, ResetsAt: &far}}},
			{ID: "2", Windows: []Window{{Kind: claudeoauth.WindowSession, Percent: 97, ResetsAt: &near}}},
		}
	}, nil)
	for _, s := range seen[1:] {
		if s != seen[0] {
			t.Fatalf("cross-axis oscillation: %v", seen)
		}
	}
}

func TestABurnWalkSettles(t *testing.T) {
	p := DefaultPolicy("")
	for _, shape := range []struct {
		a, b         float64
		resetA, resB time.Duration
		rounds       int
	}{
		{96, 92, 20 * time.Hour, 80 * time.Hour, 24},
		{92, 92, 500 * time.Hour, 400 * time.Hour, 60},
	} {
		t.Run(fmt.Sprintf("%v-%v", shape.a, shape.b), func(t *testing.T) {
			pct := map[string]float64{"1": shape.a, "2": shape.b}
			ra, rb := t0.Add(shape.resetA), t0.Add(shape.resB)
			seen := walk(p, shape.rounds, func(int) []Account {
				return []Account{
					{ID: "1", Windows: []Window{{Kind: claudeoauth.WindowSession, Percent: pct["1"], ResetsAt: &ra}}},
					{ID: "2", Windows: []Window{{Kind: claudeoauth.WindowSession, Percent: pct["2"], ResetsAt: &rb}}},
				}
			}, func(active string) { pct[active] = min(99.95, pct[active]+0.5) })
			t.Logf("trace %v (%d moves)", seen, moves(seen))
			last := seen[len(seen)-8:]
			for _, s := range last {
				if s != last[0] {
					t.Fatalf("the walk never settled: %v (%d moves)", seen, moves(seen))
				}
			}
		})
	}
}

func TestTheAccountJustLeftIsBarredUntilItRecovers(t *testing.T) {
	p := DefaultPolicy("")
	far1, far2 := t0.Add(500*time.Hour), t0.Add(400*time.Hour)
	pool := []Account{
		{ID: "1", Windows: []Window{{Kind: claudeoauth.WindowSession, Percent: 96, ResetsAt: &far1}}},
		{ID: "2", Windows: []Window{{Kind: claudeoauth.WindowSession, Percent: 98, ResetsAt: &far2}}},
	}
	h := 8.0
	sb := Sandbox{ID: "s1", Current: "2", Last: &Departure{From: "1", To: "2", At: t0.Add(-time.Hour), Trigger: TriggerProactive, LeftHeadroom: &h, LeftRecovery: &far1}}
	// Account 1 (4 points) beats the active (2) by the ratio only because
	// the active burned; it did not recover since it was left at 8.
	if d := decideOne(t, p, pool, sb); d.To != "" {
		t.Fatalf("a return that only the active's burn allowed = %+v", d)
	}
	// Moved by hand: the bar protects nothing.
	sb.Last.To = "3"
	if d := decideOne(t, p, pool, sb); d.To != "1" {
		t.Fatalf("after a move by hand = %+v", d)
	}
	// A limit is never barred.
	sb.Last.To = "2"
	sb.Limited = true
	if d := decideOne(t, p, pool, sb); d.To != "1" || d.Trigger != TriggerAtLimit {
		t.Fatalf("at the limit = %+v", d)
	}
	// The left account recovered: its window rolled over.
	sb.Limited = false
	pool[0].Windows[0].Percent = 10
	if d := decideOne(t, p, pool, sb); d.To != "1" {
		t.Fatalf("recovered = %+v", d)
	}
	// A departure that recorded nothing releases the bar: a permanent
	// lockout is the worse failure.
	pool[0].Windows[0].Percent = 96
	sb.Last = &Departure{From: "1", To: "2", At: t0.Add(-time.Hour)}
	if d := decideOne(t, p, pool, sb); d.To != "1" {
		t.Fatalf("no snapshot = %+v", d)
	}
}

func TestConsumeFirstSpendsTheSoonerWeekFirst(t *testing.T) {
	p := DefaultPolicy(StrategyConsumeFirst)
	week := func(id string, pct float64, in time.Duration) Account {
		at := t0.Add(in)
		return Account{ID: id, Windows: []Window{{Kind: claudeoauth.WindowSession, Percent: 10}, {Kind: claudeoauth.WindowWeeklyAll, Percent: pct, ResetsAt: &at}}}
	}
	d := decideOne(t, p, []Account{week("1", 40, 5*24*time.Hour), week("2", 60, 24*time.Hour), week("3", 20, 3*24*time.Hour)}, onOne())
	if d.To != "2" || d.Trigger != TriggerConsumeFirst {
		t.Fatalf("sooner week = %+v", d)
	}
	// A sooner week over the threshold is no landing.
	if d := decideOne(t, p, []Account{week("1", 40, 5*24*time.Hour), week("2", 95, 24*time.Hour)}, onOne()); d.To != "" {
		t.Fatalf("an unhealthy sooner week = %+v", d)
	}
	// Already on the soonest week.
	if d := decideOne(t, p, []Account{week("1", 40, 24*time.Hour), week("2", 10, 3*24*time.Hour)}, onOne()); d.To != "" {
		t.Fatalf("already soonest = %+v", d)
	}
}

func TestOnlyTheModelsOwnWeeklyWindowCounts(t *testing.T) {
	p := DefaultPolicy("")
	fableFull := Account{ID: "1", Windows: []Window{{Kind: claudeoauth.WindowSession, Percent: 20}, {Kind: claudeoauth.WindowWeeklyAll, Percent: 30},
		{Kind: claudeoauth.WindowWeeklyScoped, Label: "Fable", Percent: 100}}}
	free := usage("2", 5, 0)
	opus := Sandbox{ID: "s1", Current: "1", Model: "claude-opus-5-5"}
	if d := decideOne(t, p, []Account{fableFull, free}, opus); d.To != "" {
		t.Fatalf("another model's week moved an Opus agent: %+v", d)
	}
	fable := Sandbox{ID: "s1", Current: "1", Model: "claude-fable-5-1"}
	if d := decideOne(t, p, []Account{fableFull, free}, fable); d.To != "2" || d.Trigger != TriggerAtLimit {
		t.Fatalf("Fable's own week = %+v", d)
	}
}

func TestSandboxesSharingNumbersDoNotAllLandOnOneAccount(t *testing.T) {
	p := DefaultPolicy("")
	pool := []Account{usage("1", 95, 0), usage("2", 10, 0), usage("3", 30, 0)}
	ds := Decide(t0, p, pool, []Sandbox{{ID: "a", Current: "1"}, {ID: "b", Current: "1"}, {ID: "c", Current: "1"}}, nil)
	if ds[0].To != "2" || ds[1].To != "3" || ds[2].To != "" {
		t.Fatalf("proactive moves = %+v", ds)
	}
	// Agents at their limit all move: they would stand otherwise.
	ds = Decide(t0, p, []Account{usage("1", 100, 0), usage("2", 10, 0)}, []Sandbox{{ID: "a", Current: "1"}, {ID: "b", Current: "1"}}, nil)
	if ds[0].To != "2" || ds[1].To != "2" {
		t.Fatalf("at the limit = %+v", ds)
	}
}

func TestTheMoveRecordsWhatItLeft(t *testing.T) {
	p := DefaultPolicy("")
	d := decideOne(t, p, []Account{usage("1", 95, 2*time.Hour), usage("2", 10, 0)}, onOne())
	if d.Left.From != "1" || d.Left.To != "2" || d.Left.Trigger != TriggerProactive || d.Left.LeftHeadroom == nil || *d.Left.LeftHeadroom != 5 ||
		d.Left.LeftRecovery == nil || !d.Left.LeftRecovery.Equal(t0.Add(2*time.Hour)) || !d.Left.At.Equal(t0) {
		t.Fatalf("departure = %+v", d.Left)
	}
}

// A target taken this round is filtered, not forgotten: the next sandbox
// does not see "every account above the threshold" and take a 95% account
// that resets sooner, it waits a round for the free one.
func TestATakenTargetDoesNotChangeTheFleetVerdict(t *testing.T) {
	p := DefaultPolicy("")
	pool := []Account{usage("1", 95, 2*time.Hour), usage("2", 10, 0), usage("3", 95, 100*time.Minute)}
	ds := Decide(t0, p, pool, []Sandbox{{ID: "a", Current: "1"}, {ID: "b", Current: "1"}}, nil)
	if ds[0].To != "2" || ds[1].To != "" {
		t.Fatalf("decisions = %+v", ds)
	}
	// The round's targets carry across calls, for logins projects share.
	taken := map[string]bool{"2": true}
	if d := Decide(t0, p, pool, []Sandbox{{ID: "c", Current: "1"}}, taken)[0]; d.To != "" {
		t.Fatalf("a target another project took = %+v", d)
	}
}

// An agent on a login out of the pool still moves off it; nothing moves onto
// such a login.
func TestALoginOutOfThePoolIsLeftButNeverJoined(t *testing.T) {
	p := DefaultPolicy("")
	parked := usage("1", 95, 0)
	parked.OutOfPool = true
	if d := decideOne(t, p, []Account{parked, usage("2", 10, 0)}, onOne()); d.To != "2" {
		t.Fatalf("off a parked login = %+v", d)
	}
	other := usage("2", 95, 0)
	free := usage("1", 5, 0)
	free.OutOfPool = true
	if d := decideOne(t, p, []Account{free, other}, Sandbox{ID: "s1", Current: "2"}); d.To != "" {
		t.Fatalf("onto a parked login = %+v", d)
	}
}

// A full window a sandbox reported makes the agent's own login a proactive
// move, not a forced one; as a target it is full. The report counts for the
// reporting sandbox alone: another sandbox's statusline is not this one's
// business, and smithd's own newer reading of the window wins over it.
func TestAPassiveFullWindowNeitherForcesNorInvites(t *testing.T) {
	p := DefaultPolicy("")
	passive := func(id string, pct float64, sandboxID string) Account {
		return Account{ID: id, Windows: []Window{{Kind: claudeoauth.WindowSession, Percent: pct, Passive: true, SandboxID: sandboxID, At: t0}}}
	}
	recent := onOne()
	recent.Last = &Departure{From: "3", To: "1", At: t0.Add(-time.Minute), Trigger: TriggerProactive}
	if d := decideOne(t, p, []Account{passive("1", 100, "s1"), usage("2", 10, 0)}, recent); d.To != "" || d.Reason != "cooldown" {
		t.Fatalf("a passive full window forced a move: %+v", d)
	}
	limited := onOne()
	limited.Limited = true
	if d := decideOne(t, p, []Account{usage("1", 100, 0), passive("2", 100, "s1"), usage("3", 97, 0)}, limited); d.To != "3" {
		t.Fatalf("a passive full login was a target: %+v", d)
	}
	// Another sandbox's report says nothing about s1's login.
	if d := decideOne(t, p, []Account{passive("1", 100, "s2"), usage("2", 10, 0)}, onOne()); d.To != "" || d.Reason != "the usage of the current account is not known" {
		t.Fatalf("another sandbox's statusline drove the decision: %+v", d)
	}
	// smithd's own reading, newer than the report, replaces it.
	both := Account{ID: "1", Windows: []Window{
		{Kind: claudeoauth.WindowSession, Percent: 100, Passive: true, SandboxID: "s1", At: t0.Add(-time.Minute)},
		{Kind: claudeoauth.WindowSession, Percent: 20, At: t0},
	}}
	if d := decideOne(t, p, []Account{both, usage("2", 10, 0)}, onOne()); d.To != "" || d.Reason != "below the threshold" {
		t.Fatalf("a stale report outranked smithd's reading: %+v", d)
	}
	// A report older than PassiveWindowFresh is not held against the login.
	stale := Account{ID: "1", Windows: []Window{{Kind: claudeoauth.WindowSession, Percent: 100, Passive: true, SandboxID: "s1", At: t0.Add(-2 * PassiveWindowFresh)}}}
	if d := decideOne(t, p, []Account{stale, usage("2", 10, 0)}, onOne()); d.To != "" || d.Reason != "the usage of the current account is not known" {
		t.Fatalf("a stale report drove the decision: %+v", d)
	}
}

// A login out of the pool is not what a sandbox at its limit waits for.
func TestTheWaitIsForALoginOfThePool(t *testing.T) {
	p := DefaultPolicy("")
	limited := onOne()
	limited.Limited = true
	parked := usage("9", 5, 0)
	parked.OutOfPool = true
	d := decideOne(t, p, []Account{usage("1", 100, 3*time.Hour), usage("2", 100, 2*time.Hour), parked}, limited)
	if d.WaitFor != "2" || !d.WaitUntil.Equal(t0.Add(2*time.Hour)) {
		t.Fatalf("wait = %+v", d)
	}
}
