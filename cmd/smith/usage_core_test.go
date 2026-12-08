package main

import (
	"strings"
	"testing"
	"time"

	"github.com/darkodemic/smith/internal/auth"
	"github.com/darkodemic/smith/internal/claudeoauth"
	core "github.com/darkodemic/smith/internal/client"
	"github.com/darkodemic/smith/internal/store"
)

// TestUsageHelpersOfTheCoreAgreeWithTheCLI holds the client core's reading
// of the usage windows (which window is shown, its name, whether a week
// runs ahead of pace) to the one this command prints. The core has its own
// types of the daemon's JSON; the rules must not drift apart.
func TestUsageHelpersOfTheCoreAgreeWithTheCLI(t *testing.T) {
	if core.WindowSession != claudeoauth.WindowSession || core.WindowWeeklyAll != claudeoauth.WindowWeeklyAll || core.WindowWeeklyScoped != claudeoauth.WindowWeeklyScoped {
		t.Fatal("a window kind differs")
	}
	if core.LoginQuarantined != auth.LoginQuarantined || core.LoginEnded != auth.LoginEnded {
		t.Fatal("a login state differs")
	}
	now := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	at := func(h int) time.Time { return now.Add(-time.Duration(h) * time.Hour) }
	in := func(h int) *time.Time { t := now.Add(time.Duration(h) * time.Hour); return &t }
	windows := []store.UsageWindow{
		{Kind: claudeoauth.WindowSession, Percent: 40, ResetsAt: in(2), Source: store.UsageFromPoll, At: at(1)},
		{Kind: claudeoauth.WindowSession, Percent: 55, ResetsAt: in(2), Source: store.UsageFromStatusline, At: at(0), SandboxID: "a"},
		{Kind: claudeoauth.WindowWeeklyAll, Percent: 80, ResetsAt: in(100), Source: store.UsageFromStatusline, At: at(3), SandboxID: "a"},
		{Kind: claudeoauth.WindowWeeklyAll, Percent: 82, ResetsAt: in(100), Source: store.UsageFromStatusline, At: at(2), SandboxID: "b"},
		{Kind: claudeoauth.WindowWeeklyScoped, Label: "Fable", Percent: 10, ResetsAt: in(160), Source: store.UsageFromPoll, At: at(1)},
		{Kind: claudeoauth.WindowWeeklyScoped, Percent: 99, Source: store.UsageFromPoll, At: at(1)},
		{Kind: "a-new-window", Percent: 1, ResetsAt: in(1), Source: store.UsageFromPoll, At: at(1)},
	}
	mine := make([]core.UsageWindow, 0, len(windows))
	for _, w := range windows {
		mine = append(mine, core.UsageWindow{Kind: w.Kind, Label: w.Label, Percent: w.Percent, ResetsAt: w.ResetsAt, Source: w.Source, At: w.At})
	}
	cli, shown := displayWindows(windows), core.DisplayWindows(mine)
	if len(cli) != len(shown) {
		t.Fatalf("the CLI shows %d windows, the core %d", len(cli), len(shown))
	}
	for i := range cli {
		if cli[i].Kind != shown[i].Kind || cli[i].Label != shown[i].Label || cli[i].Percent != shown[i].Percent || cli[i].Source != shown[i].Source {
			t.Errorf("window %d: the CLI shows %+v, the core %+v", i, cli[i], shown[i])
		}
		if windowName(cli[i]) != core.WindowName(shown[i]) {
			t.Errorf("window %d: the CLI calls it %q, the core %q", i, windowName(cli[i]), core.WindowName(shown[i]))
		}
		ahead := strings.Contains(windowReset(cli[i], now), "ahead of pace")
		if ahead != core.AheadOfPace(shown[i], now) {
			t.Errorf("window %d (%s): ahead of pace is %v for the CLI, %v for the core", i, cli[i].Kind, ahead, core.AheadOfPace(shown[i], now))
		}
	}
}
