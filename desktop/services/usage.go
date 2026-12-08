package services

import (
	"context"
	"fmt"
	"sort"
	"time"

	"github.com/darkodemic/smith/internal/client"
)

// UsageWindowRow is one window of a login: how much of it is used and when
// it resets.
type UsageWindowRow struct {
	Name    string  `json:"name"`
	Percent float64 `json:"percent"`
	// ResetKnown is false when the provider did not say when the window
	// resets; ResetsAt means nothing then.
	ResetKnown bool      `json:"resetKnown"`
	ResetsAt   time.Time `json:"resetsAt"`
	// AheadOfPace says that a weekly window is used faster than an even
	// pace over its seven days would use it.
	AheadOfPace bool `json:"aheadOfPace"`
}

// UsageRow is the usage of one auth profile. Only a claude.ai login has
// windows; State says why another row has none.
type UsageRow struct {
	Alias   string `json:"alias"`
	Account string `json:"account"`
	// Login is true for a claude.ai login, the one kind of profile whose
	// usage smithd reads; the window lists those, and another profile only
	// when it has a note.
	Login bool `json:"login"`
	// State is empty for a login whose windows were read, and otherwise
	// says what is shown instead: "not read yet", that the login has to be
	// made again, or that the kind has no usage to read.
	State   string           `json:"state"`
	Windows []UsageWindowRow `json:"windows"`
	// SeenAt is when the newest number was reported, and Source by whom:
	// smithd's own reading, or the statusline of a sandbox.
	SeenAt time.Time `json:"seenAt"`
	Source string    `json:"source"`
	// Notes say which sandboxes stopped at a limit of the profile, what
	// account rotation waits for, and that the last reading failed.
	Notes []string `json:"notes" redact:"secrets"`
}

// UsageView is the usage of the profiles, with the moment it was read: the
// window shows "resets in" and "seen ... ago" relative to it.
type UsageView struct {
	Rows []UsageRow `json:"rows"`
	At   time.Time  `json:"at"`
}

// Usage returns the usage windows of the auth profiles as smithd knows
// them. It asks no provider: smithd reads the logins on its own schedule.
func (p *Profiles) Usage() (UsageView, error) {
	return with(p.core, func(ctx context.Context, s *client.Session) (UsageView, error) {
		list, err := client.Usage(ctx, s)
		if err != nil {
			return UsageView{}, err
		}
		return usageView(list, time.Now()), nil
	})
}

// until says how long from now a moment is: "in 3h 20m".
func until(d time.Duration) string {
	if d <= 0 {
		return "now"
	}
	h, m := int(d.Hours()), int(d.Minutes())%60
	switch {
	case h >= 48:
		return fmt.Sprintf("in %dd %dh", h/24, h%24)
	case h > 0:
		return fmt.Sprintf("in %dh %dm", h, m)
	}
	return fmt.Sprintf("in %dm", m)
}

func usageView(list []client.ProfileUsage, now time.Time) UsageView {
	out := UsageView{Rows: make([]UsageRow, 0, len(list)), At: now}
	for _, v := range list {
		row := UsageRow{Alias: v.Alias, Login: v.Credential == client.CredentialLogin, Windows: []UsageWindowRow{}, Notes: []string{}}
		if v.Login != nil {
			row.Account = v.Login.Email
		}
		switch {
		case v.Credential != client.CredentialLogin:
			what := v.Credential
			if what == "" {
				what = v.Kind
			}
			row.State = "no usage to read (" + what + ")"
		case v.LoginState == client.LoginQuarantined || v.LoginState == client.LoginEnded:
			row.State = "the login is " + v.LoginState + " and has to be made again"
		case v.Usage == nil || len(v.Usage.Windows) == 0:
			row.State = "not read yet"
		default:
			for _, w := range v.Usage.Windows {
				if w.At.After(row.SeenAt) {
					row.SeenAt, row.Source = w.At, w.Source
				}
			}
			for _, w := range client.DisplayWindows(v.Usage.Windows) {
				r := UsageWindowRow{Name: client.WindowName(w), Percent: w.Percent, AheadOfPace: client.AheadOfPace(w, now)}
				if w.ResetsAt != nil {
					r.ResetKnown, r.ResetsAt = true, *w.ResetsAt
				}
				row.Windows = append(row.Windows, r)
			}
		}
		for _, l := range v.Limited {
			when := "the reset is not known yet"
			if l.Limit != nil && l.Limit.ResetsAt != nil {
				when = "it resets " + until(l.Limit.ResetsAt.Sub(now))
			}
			row.Notes = append(row.Notes, l.Sandbox+" stopped at a usage limit of "+v.Alias+"; "+when)
		}
		for _, n := range v.Rotation {
			switch {
			case n.HaltedAt != nil:
				row.Notes = append(row.Notes, fmt.Sprintf("%s: rotation stopped after %d automatic continues in a row hit the limit again; it starts again after a turn that ends normally", n.Sandbox, n.Continues))
			case n.WaitingUntil != nil:
				row.Notes = append(row.Notes, n.Sandbox+" waits for a reset: every login of its project is at its limit; "+n.WaitingFor+" is back "+until(n.WaitingUntil.Sub(now)))
			}
		}
		if v.Usage != nil && v.Usage.PollError != "" {
			row.Notes = append(row.Notes, "the last usage read failed ("+v.Usage.PollError+"); smithd tries again")
		}
		out.Rows = append(out.Rows, row)
	}
	sort.Slice(out.Rows, func(i, j int) bool { return out.Rows[i].Alias < out.Rows[j].Alias })
	return out
}
