package doctor

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestImageRefreshCheck(t *testing.T) {
	now := time.Date(2026, 10, 22, 12, 0, 0, 0, time.UTC)
	yesterday := now.Add(-9 * time.Hour)
	cases := map[string]struct {
		st     RefreshStatus
		status Status
		detail string
	}{
		"off":     {RefreshStatus{}, StatusPass, "is off"},
		"not yet": {RefreshStatus{Enabled: true, NextRun: now.Add(time.Hour)}, StatusPass, "no refresh yet"},
		"built":   {RefreshStatus{Enabled: true, LastAttempt: yesterday, LastSuccess: yesterday, LastResult: "built", NextRun: now.Add(15 * time.Hour)}, StatusPass, "built; next"},
		"failed":  {RefreshStatus{Enabled: true, LastAttempt: yesterday, LastResult: "failed", LastError: "smoke test"}, StatusWarn, "smoke test"},
		"partial": {RefreshStatus{Enabled: true, LastAttempt: yesterday, LastSuccess: yesterday, LastResult: "partial", LastError: "codex-cli: GitHub"}, StatusWarn, "codex-cli: GitHub"},
		"stale":   {RefreshStatus{Enabled: true, LastAttempt: now.Add(-72 * time.Hour), LastSuccess: now.Add(-72 * time.Hour), LastResult: "unchanged"}, StatusWarn, "no successful refresh since"},
		"policy":  {RefreshStatus{Enabled: true, PolicyError: "image_refresh.components.gh: pinned"}, StatusWarn, "image_refresh.components.gh"},
		"image":   {RefreshStatus{Enabled: true, ImageError: "not present"}, StatusWarn, "not present"},
	}
	for name, c := range cases {
		st := c.st
		r := Run(context.Background(), Inputs{Facts: facts(t), Now: func() time.Time { return now }, RefreshStatus: func(context.Context) (RefreshStatus, error) { return st, nil }})
		got := byID(r, "image-refresh")
		if got.Status != c.status || !strings.Contains(got.Detail, c.detail) {
			t.Errorf("%s: %+v, want %s with %q", name, got, c.status, c.detail)
		}
	}
	r := Run(context.Background(), Inputs{Facts: facts(t), RefreshStatus: func(context.Context) (RefreshStatus, error) { return RefreshStatus{}, errors.New("down") }})
	for _, c := range r.Checks {
		if c.ID == "image-refresh" {
			t.Fatal("a daemon that does not answer leaves the row out")
		}
	}
}
