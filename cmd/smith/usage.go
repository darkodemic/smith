package main

import (
	"context"
	"fmt"
	"io"
	"math"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	core "github.com/darkodemic/smith/internal/client"

	"github.com/spf13/cobra"

	"github.com/darkodemic/smith/internal/auth"
	"github.com/darkodemic/smith/internal/claudeoauth"
	"github.com/darkodemic/smith/internal/cliout"
	"github.com/darkodemic/smith/internal/store"
)

// usageWatchEvery is how often `smith usage --watch` asks the daemon again.
// The daemon answers from what it already knows, so this costs no request
// to Anthropic.
const usageWatchEvery = 30 * time.Second

func (a *app) usageCommand() *cobra.Command {
	var watch, history bool
	var since, by string
	cmd := &cobra.Command{
		Use:   "usage",
		Short: "Show the usage windows of the claude.ai logins, or with --history the tokens agents used over time",
		Long: "smithd reads the usage of every login profile itself, a few times an hour within a budget Anthropic's limits allow, and takes the session and week windows the sandboxes' statuslines report in between (ADR-0026 D5). " +
			"This command shows what smithd knows and how old it is, never asking Anthropic itself. A week ahead of an even pace is marked. " +
			"Sandboxes whose agent stopped at a usage limit are listed with the reset. Profiles that hold a token from `claude setup-token` or a gateway key have no windows (n/a).\n" +
			"--history shows the tokens the agents used, from what Claude Code's telemetry reports to smithd (ADR-0026 D6), for every profile type, grouped with --by over the period --since names. " +
			"Money is shown only where a profile pays per token (a gateway, as an estimate); a subscription shows tokens, never dollars.",
		Args: noArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			if history {
				if watch {
					return usageError(cmd, fmt.Errorf("--watch shows the windows; it does not go with --history"))
				}
				d, err := parsePeriod(since)
				if err != nil {
					return usageError(cmd, err)
				}
				return a.showUsageHistory(ctx, time.Now().Add(-d), by)
			}
			if cmd.Flags().Changed("since") || cmd.Flags().Changed("by") {
				return usageError(cmd, fmt.Errorf("--since and --by go with --history"))
			}
			if !watch {
				return a.showUsage(ctx)
			}
			if a.json {
				return usageError(cmd, fmt.Errorf("--watch and --json do not go together; poll `smith usage --json` instead"))
			}
			ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
			defer stop()
			for {
				if a.out().Interactive() {
					_, _ = io.WriteString(a.stdout, "\033[H\033[2J")
				}
				if err := a.showUsage(ctx); err != nil {
					return err
				}
				select {
				case <-ctx.Done():
					return nil
				case <-time.After(usageWatchEvery):
				}
			}
		},
	}
	cmd.Flags().BoolVar(&watch, "watch", false, "show the usage again every 30 seconds until interrupted")
	cmd.Flags().BoolVar(&history, "history", false, "show the tokens the agents used over a period instead of the windows")
	cmd.Flags().StringVar(&since, "since", "7d", "--history: the period, as a number of hours or days (24h, 7d, 30d)")
	cmd.Flags().StringVar(&by, "by", "profile", "--history: group by profile, project, model or sandbox")
	return cmd
}

// parsePeriod reads 24h, 7d or any Go duration.
func parsePeriod(s string) (time.Duration, error) {
	s = strings.TrimSpace(s)
	if n, ok := strings.CutSuffix(s, "d"); ok {
		days, err := strconv.Atoi(n)
		if err != nil || days < 1 {
			return 0, fmt.Errorf("--since %q is not a number of days", s)
		}
		return time.Duration(days) * 24 * time.Hour, nil
	}
	d, err := time.ParseDuration(s)
	if err != nil || d <= 0 {
		return 0, fmt.Errorf("--since %q is not a period such as 24h or 7d", s)
	}
	return d, nil
}

func (a *app) showUsageHistory(ctx context.Context, since time.Time, by string) error {
	cl, err := a.connect(ctx)
	if err != nil {
		return err
	}
	defer cl.close()
	var rows []auth.UsageHistoryRow
	if err := core.UsageHistoryInto(ctx, cl.Session, since, by, &rows); err != nil {
		return err
	}
	if a.json {
		return cliout.WriteJSON(a.stdout, "usage_history", rows)
	}
	if len(rows) == 0 {
		a.out().Info("no usage recorded since " + since.Local().Format("2006-01-02 15:04"))
		return nil
	}
	header := strings.ToUpper(by)
	cols := []string{header, "INPUT", "OUTPUT", "CACHE READ", "CACHE WRITE", "ACTIVE"}
	withCost := by == "profile"
	if withCost {
		cols = append(cols, "COST")
	}
	var table [][]string
	for _, r := range rows {
		name := r.Name
		if name == "" {
			name = orDashStr(r.Key)
		}
		line := []string{name, tokens(r.InputTokens), tokens(r.OutputTokens), tokens(r.CacheReadTokens), tokens(r.CacheCreationTokens), activeText(r.ActiveSeconds)}
		if withCost {
			cost := "-"
			if r.Billed && r.CostUSD > 0 {
				cost = fmt.Sprintf("~$%.2f (estimate)", r.CostUSD)
			}
			line = append(line, cost)
		}
		table = append(table, line)
	}
	st := a.out().OutStyle()
	a.out().Table(cols, table, func(_, col int, cell string) string {
		if col == 0 {
			return st.Cyan(cell)
		}
		return cell
	})
	a.out().Info("since " + since.Local().Format("2006-01-02 15:04") + "; from the agents' telemetry, where smithd receives it")
	return nil
}

// activeText shows the agents' active time: to the second within an hour,
// since a turn takes seconds, and to the minute beyond.
func activeText(seconds float64) string {
	d := time.Duration(seconds * float64(time.Second))
	if d < time.Hour {
		return d.Round(time.Second).String()
	}
	return d.Round(time.Minute).String()
}

// tokens shows a token count compactly: 950, 12.3k, 4.56M.
func tokens(n int64) string {
	switch {
	case n >= 1_000_000:
		return fmt.Sprintf("%.2fM", float64(n)/1e6)
	case n >= 10_000:
		return fmt.Sprintf("%.1fk", float64(n)/1e3)
	}
	return strconv.FormatInt(n, 10)
}

func (a *app) showUsage(ctx context.Context) error {
	cl, err := a.connect(ctx)
	if err != nil {
		return err
	}
	defer cl.close()
	var views []auth.UsageView
	if err := core.UsageInto(ctx, cl.Session, &views); err != nil {
		return err
	}
	if a.json {
		return cliout.WriteJSON(a.stdout, "usage", views)
	}
	if len(views) == 0 {
		a.out().Info("no auth profiles")
		return nil
	}
	now := time.Now()
	st := a.out().OutStyle()
	var rows [][]string
	for _, v := range views {
		account := "-"
		if v.Login != nil {
			account = v.Login.Email
		}
		switch {
		case v.Credential != auth.CredentialLogin:
			rows = append(rows, []string{v.Alias, account, "n/a (" + orDashStr(firstNonEmpty(v.Credential, v.Kind)) + ")", "", "", ""})
		case v.LoginState == auth.LoginQuarantined || v.LoginState == auth.LoginEnded:
			rows = append(rows, []string{v.Alias, account, strings.ToUpper(v.LoginState) + ": smith auth import " + v.Alias, "", "", ""})
		case v.Usage == nil || len(v.Usage.Windows) == 0:
			rows = append(rows, []string{v.Alias, account, "not read yet", "", "", usageAge(v.Usage, now)})
		default:
			for i, w := range displayWindows(v.Usage.Windows) {
				name, acct := v.Alias, account
				if i > 0 {
					name, acct = "", ""
				}
				seen := ""
				if i == 0 {
					seen = usageAge(v.Usage, now)
				}
				rows = append(rows, []string{name, acct, windowName(w), fmt.Sprintf("%.0f%%", w.Percent), windowReset(w, now), seen})
			}
		}
	}
	a.out().Table([]string{"PROFILE", "ACCOUNT", "WINDOW", "USED", "RESETS", "SEEN"}, rows, func(_, col int, cell string) string {
		switch {
		case col == 0:
			return st.Cyan(cell)
		case col == 3 && strings.HasSuffix(cell, "%"):
			var p float64
			_, _ = fmt.Sscanf(cell, "%f%%", &p)
			if p >= 90 {
				return st.Red(cell)
			}
		case col == 4 && strings.Contains(cell, "ahead of pace"):
			return st.Yellow(cell)
		}
		return cell
	})
	u := a.out()
	for _, v := range views {
		for _, l := range v.Limited {
			when := "the reset is not known yet"
			if l.Limit.ResetsAt != nil {
				when = "it resets " + l.Limit.ResetsAt.Local().Format("Mon 15:04") + " (" + untilText(l.Limit.ResetsAt.Sub(now)) + ")"
			}
			u.Note(l.Sandbox + " stopped at a usage limit of " + v.Alias + "; " + when)
		}
		for _, n := range v.Rotation {
			switch {
			case n.HaltedAt != nil:
				u.Note(fmt.Sprintf("%s: rotation stopped after %d automatic continues in a row hit the limit again; it starts again after a turn that ends normally", n.Sandbox, n.Continues))
			case n.WaitingUntil != nil:
				u.Note(n.Sandbox + " waits for a reset: every login of its project is at its limit; " + n.WaitingFor + " is back " +
					n.WaitingUntil.Local().Format("Mon 15:04") + " (" + untilText(n.WaitingUntil.Sub(now)) + ")")
			}
		}
		if v.Usage != nil && v.Usage.PollError != "" {
			u.Note(v.Alias + ": the last usage read failed (" + v.Usage.PollError + "); smithd tries again")
		}
	}
	return nil
}

// displayWindows picks the windows worth a row: smithd's own reading of
// each window, or, where there is none, the newest statusline report of it
// (the reports are kept per sandbox; the table is per login).
func displayWindows(ws []store.UsageWindow) []store.UsageWindow {
	best := map[string]store.UsageWindow{}
	var order []string
	for _, w := range ws {
		key := w.Kind + "\x00" + w.Label
		cur, ok := best[key]
		switch {
		case !ok:
			order = append(order, key)
		case cur.Source != store.UsageFromStatusline && w.Source == store.UsageFromStatusline:
			continue
		case cur.Source == w.Source && !w.At.After(cur.At):
			continue
		}
		best[key] = w
	}
	out := make([]store.UsageWindow, 0, len(order))
	for _, key := range order {
		out = append(out, best[key])
	}
	return out
}

func windowName(w store.UsageWindow) string {
	switch w.Kind {
	case claudeoauth.WindowSession:
		return "session (5h)"
	case claudeoauth.WindowWeeklyAll:
		return "week"
	case claudeoauth.WindowWeeklyScoped:
		if w.Label != "" {
			return "week · " + w.Label
		}
		return "week · one model"
	}
	return w.Kind
}

// windowReset shows when a window resets and, for a week, whether its use
// runs ahead of an even pace over the seven days.
func windowReset(w store.UsageWindow, now time.Time) string {
	if w.ResetsAt == nil {
		return "-"
	}
	left := w.ResetsAt.Sub(now)
	out := w.ResetsAt.Local().Format("Mon 15:04") + " (" + untilText(left) + ")"
	if w.Kind == claudeoauth.WindowWeeklyAll || w.Kind == claudeoauth.WindowWeeklyScoped {
		week := 7 * 24 * time.Hour
		elapsed := week - left
		if elapsed > 0 && left > 0 {
			even := 100 * float64(elapsed) / float64(week)
			if w.Percent > even+10 {
				out += " · ahead of pace"
			}
		}
	}
	return out
}

func untilText(d time.Duration) string {
	if d <= 0 {
		return "now"
	}
	h := int(math.Floor(d.Hours()))
	m := int(d.Minutes()) % 60
	switch {
	case h >= 48:
		return fmt.Sprintf("in %dd %dh", h/24, h%24)
	case h > 0:
		return fmt.Sprintf("in %dh %dm", h, m)
	}
	return fmt.Sprintf("in %dm", m)
}

// usageAge says where the newest numbers came from and how old they are.
func usageAge(u *store.ClaudeUsage, now time.Time) string {
	if u == nil {
		return "-"
	}
	var at time.Time
	source := ""
	for _, w := range u.Windows {
		if w.At.After(at) {
			at, source = w.At, w.Source
		}
	}
	if at.IsZero() {
		return "-"
	}
	ago := now.Sub(at).Round(time.Second)
	if ago < time.Minute {
		return source + " " + ago.String() + " ago"
	}
	return source + " " + ago.Round(time.Minute).String() + " ago"
}
