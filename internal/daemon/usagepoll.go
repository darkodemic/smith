package daemon

import (
	"context"
	"errors"
	"math/rand/v2"
	"time"

	"github.com/darkodemic/smith/internal/auth"
	"github.com/darkodemic/smith/internal/claudeoauth"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/store"
)

// smithd reads the usage windows of every login itself (ADR-0026 D5), within
// the budget of D9. The endpoint is undocumented and its limit a measurement
// (about 28 to 30 requests per sliding hour per account, which other tools
// and machines on the same account share), so the intervals stay well
// below it: at most twelve requests an hour for an account in use.
const (
	// usageActiveEvery is the interval for a login some agent runs with.
	usageActiveEvery = 5 * time.Minute
	// usageIdleEvery is the interval for a login nothing runs with.
	usageIdleEvery = 10 * time.Minute
	// usagePassiveEvery is the interval while statuslines report the
	// session and weekly windows: only the per-model windows need a request.
	usagePassiveEvery = 15 * time.Minute
	// usagePassiveFresh is how long a statusline report counts as fresh.
	usagePassiveFresh = 3 * time.Minute
	// usageErrorEvery is the interval after a failure other than 429.
	usageErrorEvery = 10 * time.Minute
	// usageMaxBackoff bounds the interval after repeated 429s.
	usageMaxBackoff = 30 * time.Minute
	// usageAccountGap spaces the requests for several accounts.
	usageAccountGap = 250 * time.Millisecond
	// usageFresh is how young a poll's answer is not asked for again (D9).
	usageFresh = 3 * time.Minute
	// usageWaitToken is how soon a login is looked at again while its access
	// token has ended and waits for the refresh.
	usageWaitToken = 2 * time.Minute
	usageTick      = time.Minute
)

// usageLoop polls the usage for the daemon's lifetime, on its own tick, so a
// slow usage endpoint never delays a refresh.
func (d *Daemon) usageLoop(ctx context.Context) {
	tick := time.NewTicker(usageTick)
	defer tick.Stop()
	for {
		d.pollUsage(ctx, time.Now())
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// usageReader is smithd's client for the usage endpoint.
type usageReader interface {
	Usage(ctx context.Context, accessToken string) (*claudeoauth.Usage, error)
}

// pollUsage reads the usage of every login that is due. A request goes out
// with the login's current access token, read under its lock; the request
// itself runs without the lock, so a delivery never waits for it.
func (d *Daemon) pollUsage(ctx context.Context, now time.Time) {
	reader, ok := d.auth.Login.(usageReader)
	if !ok {
		return
	}
	profiles, logins, err := d.store.LiveClaudeLogins(ctx)
	if err != nil {
		d.logger.Warn("cannot list the login profiles", "error", err.Error())
		return
	}
	asked := false
	for i, p := range profiles {
		state := auth.LoginStateOf(logins[i], now)
		if state == auth.LoginQuarantined || state == auth.LoginEnded {
			continue
		}
		u, err := d.store.GetClaudeUsage(ctx, p.ID)
		if store.ErrNotFound(err) {
			u, err = &store.ClaudeUsage{ProfileID: p.ID}, nil
		}
		if err != nil {
			d.logger.Warn("cannot read the usage of a login", "profile", p.Alias, "error", err.Error())
			continue
		}
		if u.NextPollAt != nil && now.Before(*u.NextPollAt) {
			continue
		}
		if asked {
			select {
			case <-ctx.Done():
				return
			case <-time.After(usageAccountGap):
			}
		}
		asked = true
		token, ends, err := d.auth.AccessToken(ctx, p.ID)
		if err != nil || !now.Before(ends) {
			// The refresh loop renews the token; look again soon.
			d.deferPoll(ctx, p.ID, now.Add(usageWaitToken))
			continue
		}
		usage, err := reader.Usage(ctx, token)
		d.recordPoll(ctx, p, usage, err, now)
	}
}

// deferPoll moves the next poll of a login to at.
func (d *Daemon) deferPoll(ctx context.Context, profileID string, at time.Time) {
	d.usageMu.Lock()
	defer d.usageMu.Unlock()
	u, err := d.store.GetClaudeUsage(ctx, profileID)
	if store.ErrNotFound(err) {
		u, err = &store.ClaudeUsage{ProfileID: profileID}, nil
	}
	if err != nil {
		return
	}
	u.NextPollAt = &at
	_ = d.store.PutClaudeUsage(ctx, u)
}

// recordPoll stores one poll's outcome and when the next one is due. The
// row is read again under usageMu, because a statusline or a limit may have
// written it during the request.
func (d *Daemon) recordPoll(ctx context.Context, p *store.AuthProfile, usage *claudeoauth.Usage, err error, now time.Time) {
	d.usageMu.Lock()
	defer d.usageMu.Unlock()
	u, gerr := d.store.GetClaudeUsage(ctx, p.ID)
	if store.ErrNotFound(gerr) {
		u, gerr = &store.ClaudeUsage{ProfileID: p.ID}, nil
	}
	if gerr != nil {
		d.logger.Warn("cannot read the usage of a login", "profile", p.Alias, "error", gerr.Error())
		return
	}
	var next time.Duration
	backoff := false
	if err == nil {
		u.Windows = polledWindows(usage.Windows, now)
		u.PolledAt, u.PollError, u.PollErrorAt, u.BackoffSeconds = &now, "", nil, 0
		next = d.usageInterval(ctx, p.ID, u, now)
	} else {
		u.PollError, u.PollErrorAt = ops.Coerce(err).Message, &now
		var ue *claudeoauth.UsageError
		if errors.As(err, &ue) && ue.Status == 429 {
			// Back off past what the server asked for, and further with
			// every 429 in a row (D9).
			back := time.Duration(u.BackoffSeconds) * time.Second * 3 / 2
			if back < usageActiveEvery {
				back = usageActiveEvery
			}
			if ra := ue.RetryAfter + 30*time.Second; ra > back {
				back = ra
			}
			if back > usageMaxBackoff {
				back = usageMaxBackoff
			}
			u.BackoffSeconds = int(back / time.Second)
			next, backoff = back, true
		} else {
			next = usageErrorEvery
		}
		d.logger.Warn("usage poll failed", "profile", p.Alias, "error", u.PollError)
	}
	// After a 429 the spread only lengthens the wait, so the next request
	// never lands inside the refused window.
	at := now.Add(jitter(next))
	if backoff {
		at = now.Add(next + absDuration(jitter(next)-next))
	}
	u.NextPollAt = &at
	if err := d.store.PutClaudeUsage(ctx, u); err != nil {
		d.logger.Warn("cannot store the usage of a login", "profile", p.Alias, "error", err.Error())
	}
}

// usageInterval picks the interval after a good poll: shorter for a login
// in use, longer while statuslines keep the main windows fresh.
func (d *Daemon) usageInterval(ctx context.Context, profileID string, u *store.ClaudeUsage, now time.Time) time.Duration {
	if u.PassiveAt != nil && now.Sub(*u.PassiveAt) < usagePassiveFresh {
		return usagePassiveEvery
	}
	if execs, err := d.store.ActiveLoginExecutions(ctx, profileID); err == nil && len(execs) > 0 {
		return usageActiveEvery
	}
	return usageIdleEvery
}

// polledWindows records the windows of a poll. They replace every window
// known before, statusline reports included: nothing is newer, and a
// sandbox's report is relevant only until smithd has read the login itself.
func polledWindows(polled []claudeoauth.Window, now time.Time) []store.UsageWindow {
	out := make([]store.UsageWindow, 0, len(polled))
	for _, w := range polled {
		out = append(out, store.UsageWindow{Kind: w.Kind, Label: w.Label, Percent: w.Percent, ResetsAt: w.ResetsAt, Severity: w.Severity,
			Source: store.UsageFromPoll, At: now})
	}
	return out
}

func absDuration(d time.Duration) time.Duration {
	if d < 0 {
		return -d
	}
	return d
}

// jitter spreads an interval by up to a tenth either way (D9).
func jitter(d time.Duration) time.Duration {
	spread := int64(d) / 10
	if spread <= 0 {
		return d
	}
	return d + time.Duration(rand.Int64N(2*spread+1)-spread) //nolint:gosec // G404: jitter for scheduling, not a secret
}
