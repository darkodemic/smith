package doctor

import (
	"context"
	"time"
)

// refreshStaleAfter is how long the daily image refresh may go without a
// successful run before the check warns: one missed night is not news.
const refreshStaleAfter = 48 * time.Hour

// imageRefresh reports the daily image refresh (ADR-0027 D4): its policy,
// and whether the last run succeeded. A failure never breaks anything, since
// the old image stays, so the worst status is a warning.
func (r *runner) imageRefresh(ctx context.Context) {
	if r.in.RefreshStatus == nil {
		return
	}
	st, err := r.in.RefreshStatus(ctx)
	if err != nil {
		return
	}
	now := time.Now()
	if r.in.Now != nil {
		now = r.in.Now()
	}
	when := func(t time.Time) string { return t.Local().Format("2006-01-02 15:04") }
	const id, title = "image-refresh", "Image refresh"
	switch {
	case st.PolicyError != "":
		r.add(id, title, StatusWarn, st.PolicyError, "fix image_refresh in the configuration, or the lock's refresh blocks, then restart smithd")
	case st.ImageError != "":
		r.add(id, title, StatusWarn, "the configured image cannot be read: "+st.ImageError, "`smith install` builds and imports the full image")
	case !st.Enabled:
		r.add(id, title, StatusPass, "the daily refresh is off (image_refresh.enabled); `smith image refresh` refreshes on demand", "")
	case st.LastAttempt.IsZero():
		next := "after smithd has run for a while"
		if !st.NextRun.IsZero() {
			next = "at " + when(st.NextRun)
		}
		r.add(id, title, StatusPass, "no refresh yet; the first daily one runs "+next, "")
	case st.LastResult == "failed":
		r.add(id, title, StatusWarn, "the refresh of "+when(st.LastAttempt)+" failed and the image stayed as it was: "+st.LastError,
			"`smith image refresh --check` shows each source; `journalctl -u smithd` has the details")
	case st.LastResult == "partial":
		r.add(id, title, StatusWarn, "the refresh of "+when(st.LastAttempt)+" could not reach every source; those components stayed: "+st.LastError,
			"`smith image refresh --check` shows each source")
	case now.Sub(st.LastSuccess) > refreshStaleAfter:
		r.add(id, title, StatusWarn, "no successful refresh since "+when(st.LastSuccess), "`smith image status` shows the last runs; `smith image refresh` runs one now")
	default:
		detail := "last refresh " + when(st.LastAttempt) + ": " + st.LastResult
		if st.Enabled && !st.NextRun.IsZero() {
			detail += "; next " + when(st.NextRun)
		}
		r.add(id, title, StatusPass, detail, "")
	}
}
