package daemon

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/darkodemic/smith/internal/backend"
	"github.com/darkodemic/smith/internal/config"
	"github.com/darkodemic/smith/internal/controlapi"
	"github.com/darkodemic/smith/internal/imagerefresh"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/store"
)

func refreshDaemon(t *testing.T) *Daemon {
	t.Helper()
	cfg := config.Default()
	cfg.Runtime.StateDir = t.TempDir()
	return &Daemon{cfg: cfg, logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
}

// TestRecordRefreshKeepsEachOutcome covers what `smith image status` and
// the doctor read: a daily run schedules the next one, a manual run keeps
// the schedule, and a failed source makes a partial run.
func TestRecordRefreshKeepsEachOutcome(t *testing.T) {
	d := refreshDaemon(t)
	built := controlapi.ImageRefreshResult{Built: true, ImageID: "sha256:new", Components: []controlapi.ImageRefreshComponent{
		{Component: "claude-code", Current: "2.1.296", Target: "2.1.304", State: imagerefresh.StateNewer},
		{Component: "herdr", Current: "0.9.5", Target: "0.9.5", State: imagerefresh.StateCurrent},
	}}
	before := time.Now()
	d.recordRefresh(imagerefresh.TriggerDaily, built, nil)
	s, err := imagerefresh.LoadState(filepath.Join(d.cfg.Runtime.StateDir, "images", "refresh-state.json"))
	if err != nil {
		t.Fatal(err)
	}
	if s.LastResult != imagerefresh.ResultBuilt || s.LastChanges != "claude-code 2.1.296 -> 2.1.304" || s.LastSuccess.Before(before) ||
		!s.NextRun.After(before) || s.NextRun.Sub(before) > 30*time.Hour {
		t.Fatalf("after a daily build: %+v", s)
	}
	next := s.NextRun

	d.recordRefresh(imagerefresh.TriggerManual, controlapi.ImageRefreshResult{}, errors.New("smoke test failed"))
	s, _ = imagerefresh.LoadState(d.refreshStatePath())
	if s.LastResult != imagerefresh.ResultFailed || s.LastError != "smoke test failed" || !s.NextRun.Equal(next) || s.LastChanges != built.Components[0].Component+" 2.1.296 -> 2.1.304" {
		t.Fatalf("after a failed manual run: %+v", s)
	}

	partial := controlapi.ImageRefreshResult{Components: []controlapi.ImageRefreshComponent{
		{Component: "codex-cli", Current: "0.153.4", Target: "0.153.4", State: imagerefresh.StateFailed, Detail: "GitHub is down"}}}
	d.recordRefresh(imagerefresh.TriggerManual, partial, nil)
	s, _ = imagerefresh.LoadState(d.refreshStatePath())
	if s.LastResult != imagerefresh.ResultPartial || s.LastError != "codex-cli: GitHub is down" {
		t.Fatalf("after a partial run: %+v", s)
	}
	failing := s.FailingSince
	if failing.IsZero() || failing.After(s.LastAttempt) {
		t.Fatalf("failing since the first failure: %+v", s)
	}
	d.recordRefresh(imagerefresh.TriggerManual, controlapi.ImageRefreshResult{}, nil)
	s, _ = imagerefresh.LoadState(d.refreshStatePath())
	if s.LastResult != imagerefresh.ResultUnchanged || !s.FailingSince.IsZero() {
		t.Fatalf("a full success clears the failure run: %+v", s)
	}
}

func TestSameImageReadsBothPinnedForms(t *testing.T) {
	id := "sha256:7f1eaf1a24e954a438f88460e8feb197a755da2c6ab3938a806f36818cf3117c"
	for pinned, want := range map[string]bool{
		"smith-runtime@" + id: true,
		id:                    true,
		"smith-runtime@sha256:776cdf10741b1da76a68d36a07bae169aaefcf3185968c504aab55fd5e943ae8": false,
		"": false,
	} {
		if got := sameImage(pinned, id); got != want {
			t.Errorf("sameImage(%q) = %v, want %v", pinned, got, want)
		}
	}
}

func TestShortDuration(t *testing.T) {
	for d, want := range map[time.Duration]string{48 * time.Hour: "48h", 90 * time.Minute: "1h30m", 45 * time.Minute: "45m", 30 * time.Second: "30s"} {
		if got := shortDuration(d); got != want {
			t.Errorf("shortDuration(%s) = %s, want %s", d, got, want)
		}
	}
}

// cleanupImages is a backend for the refresh's clean-up: it lists the
// given refreshed images, and the removal of hangs never returns before
// its context ends.
type cleanupImages struct {
	refreshed []backend.ImageInfo
	hangs     string
	mu        sync.Mutex
	removed   []string
}

func (c *cleanupImages) ImageLabels(context.Context, string) (string, map[string]string, error) {
	return "", nil, errors.New("not used")
}
func (c *cleanupImages) TagImage(context.Context, string, string) error { return nil }
func (c *cleanupImages) CommitLayer(context.Context, string, string, io.Reader, map[string]string, string) (string, error) {
	return "", errors.New("not used")
}
func (c *cleanupImages) RunImageOffline(context.Context, string, []string, time.Duration) (int, []byte, error) {
	return 0, nil, errors.New("not used")
}
func (c *cleanupImages) UntagImage(context.Context, string) error { return nil }
func (c *cleanupImages) RefreshedImages(context.Context) ([]backend.ImageInfo, error) {
	return c.refreshed, nil
}
func (c *cleanupImages) RemoveImage(ctx context.Context, id string) error {
	if id == c.hangs {
		<-ctx.Done()
		return ctx.Err()
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.removed = append(c.removed, id)
	return nil
}

// TestRefreshCleanUpRunsAfterTheAnswer covers T-0015: the clean-up starts
// and returns at once, so the refresh answers and records its outcome
// before a delete the daemon never finishes; that delete is given up after
// its own bound, logged, and the other images still go.
func TestRefreshCleanUpRunsAfterTheAnswer(t *testing.T) {
	d := refreshDaemon(t)
	st, err := store.Open(filepath.Join(t.TempDir(), "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	d.store = st
	var logs bytes.Buffer
	d.logger = slog.New(slog.NewTextHandler(&logs, nil))
	saved := backend.RemoveImageTimeout
	t.Cleanup(func() { backend.RemoveImageTimeout = saved })
	backend.RemoveImageTimeout = 300 * time.Millisecond
	day := func(n int) time.Time { return time.Date(2026, 10, n, 3, 0, 0, 0, time.UTC) }
	images := &cleanupImages{
		refreshed: []backend.ImageInfo{{ID: "sha256:previous", Created: day(23)}, {ID: "sha256:stuck", Created: day(22)}, {ID: "sha256:old", Created: day(21)}},
		hangs:     "sha256:stuck",
	}

	start := time.Now()
	done := d.pruneRefreshedImages(images)
	if waited := time.Since(start); waited > 100*time.Millisecond {
		t.Fatalf("the clean-up held the refresh for %v", waited)
	}
	// A refresh that finishes meanwhile does not start a second clean-up.
	select {
	case <-d.pruneRefreshedImages(images):
	case <-time.After(100 * time.Millisecond):
		t.Fatal("a second clean-up must return at once")
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the clean-up did not give up the stuck delete")
	}
	images.mu.Lock()
	removed := strings.Join(images.removed, ",")
	images.mu.Unlock()
	if removed != "sha256:old" {
		t.Fatalf("removed = %s", removed)
	}
	for _, want := range []string{"image refresh clean-up started", "still running", "clean-up kept an image", "image=sha256:stuck", "removed=1 kept=1"} {
		if !strings.Contains(logs.String(), want) {
			t.Fatalf("log is missing %q:\n%s", want, logs.String())
		}
	}
}

// TestToolsOnlyRefreshNeedsTheVMBackend covers ADR-0037 D7 (addendum of
// 26 November 2026): the refresh that builds only the tools generation is
// refused while the VM backend is off,
// before it touches the image or the refresh record, and --check wins over
// it.
func TestToolsOnlyRefreshNeedsTheVMBackend(t *testing.T) {
	d := refreshDaemon(t)
	ctx := context.Background()
	_, err := d.refreshImage(ctx, controlapi.ImageRefreshParams{ToolsOnly: true}, imagerefresh.TriggerManual, nil)
	if ops.CategoryOf(err) != ops.CategoryPrecondition || !strings.Contains(err.Error(), "the VM backend is off") {
		t.Fatalf("tools only without the VM backend: %v", err)
	}
	if _, statErr := os.Stat(d.refreshStatePath()); !os.IsNotExist(statErr) {
		t.Fatalf("a refused tools-only refresh must leave no record: %v", statErr)
	}
	// With Check the request is a plain check, which this daemon without an
	// image backend refuses for its own reason.
	_, err = d.refreshImage(ctx, controlapi.ImageRefreshParams{Check: true, ToolsOnly: true}, imagerefresh.TriggerManual, nil)
	if ops.CategoryOf(err) != ops.CategoryUnsupported {
		t.Fatalf("check with tools only: %v", err)
	}
}
