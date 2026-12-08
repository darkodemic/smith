package daemon

import (
	"context"
	"time"

	"github.com/darkodemic/smith/internal/auth"
	"github.com/darkodemic/smith/internal/claudeoauth"
	"github.com/darkodemic/smith/internal/ops"
)

// smithd keeps the claude.ai logins of its profiles alive (ADR-0026 D3):
// it refreshes a login before its access token ends and hands the new
// token to every sandbox that runs with it (auth.Service.LoginRefreshed),
// checks those deliveries now and then, and warns before a login reaches
// its fixed end.
const (
	loginTick       = time.Minute
	loginCheckEvery = 10 * time.Minute
	// loginRetryAfter spaces the attempts after a refresh failed for a
	// reason that may pass.
	loginRetryAfter = 2 * time.Minute
	// loginWarnAhead is when the warning before the end of a login starts.
	loginWarnAhead = 7 * 24 * time.Hour
)

// loginLoop runs for the daemon's lifetime. It starts with a pass, so a
// token that ended while smithd was down is refreshed at once.
func (d *Daemon) loginLoop(ctx context.Context) {
	if d.auth.Login == nil {
		return
	}
	warned := map[string]string{}
	var lastCheck time.Time
	tick := time.NewTicker(loginTick)
	defer tick.Stop()
	go d.usageLoop(ctx)
	// Rotation reads what the usage poll and the hooks record (D8). Its
	// moves run to their end while smithd stops (withMoveTimeout), so Run
	// waits for the loop before it closes the store.
	d.loops.Add(1)
	go func() {
		defer d.loops.Done()
		d.rotationLoop(ctx)
	}()
	for {
		d.refreshDueLogins(ctx, time.Now(), warned)
		if time.Since(lastCheck) >= loginCheckEvery {
			if n := d.service.CheckLoginDeliveries(ctx); n > 0 {
				d.logger.Info("login deliveries repaired", "sandboxes", n)
			}
			lastCheck = time.Now()
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// refreshDueLogins refreshes every login whose access token ends within
// auth.LoginRefreshAhead, skips the ones only a new login can fix, and
// warns once a day about a login that ends within a week. warned remembers
// the day of the last warning per profile.
func (d *Daemon) refreshDueLogins(ctx context.Context, now time.Time, warned map[string]string) {
	profiles, logins, err := d.store.LiveClaudeLogins(ctx)
	if err != nil {
		d.logger.Warn("cannot list the login profiles", "error", err.Error())
		return
	}
	for i, p := range profiles {
		l := logins[i]
		state := auth.LoginStateOf(l, now)
		if state == auth.LoginQuarantined || state == auth.LoginEnded {
			continue
		}
		if l.LoginExpiresAt != nil && l.LoginExpiresAt.Sub(now) < loginWarnAhead {
			if day := now.Format("2006-01-02"); warned[p.ID] != day {
				warned[p.ID] = day
				d.logger.Warn("login ends soon; sign in again with `smith auth import "+p.Alias+"`", "profile", p.Alias, "ends", l.LoginExpiresAt.Format(time.RFC3339))
			}
		}
		if state == auth.LoginRefreshFailing && l.RefreshErrorAt != nil && now.Sub(*l.RefreshErrorAt) < loginRetryAfter {
			continue
		}
		// In the last hour a refresh waits for a moment when every agent on
		// the login is between turns, because a turn that meets the refresh
		// fails once (D3, spike S2); with LoginRefreshAhead left it goes
		// ahead anyway.
		left := l.AccessExpiresAt.Sub(now)
		if left > loginQuietWindow {
			continue
		}
		ahead := auth.LoginRefreshAhead
		if left > auth.LoginRefreshAhead {
			if !d.loginQuiet(ctx, p.ID) {
				continue
			}
			ahead = loginQuietWindow
		}
		gen := p.SecretGeneration
		err := d.auth.UseLogin(ctx, p.ID, ahead, func(_ *claudeoauth.Credential, g int) error { gen = g; return nil })
		if err != nil {
			d.logger.Warn("login refresh failed", "profile", p.Alias, "error", ops.Coerce(err).Message)
			continue
		}
		if gen != p.SecretGeneration {
			d.logger.Info("login refreshed", "profile", p.Alias, "generation", gen)
		}
	}
}
