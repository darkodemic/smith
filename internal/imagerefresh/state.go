package imagerefresh

import (
	"encoding/json"
	"errors"
	"io/fs"
	"math/rand/v2"
	"os"
	"path/filepath"
	"time"

	"github.com/darkodemic/smith/internal/atomicfile"
	"github.com/darkodemic/smith/internal/ops"
)

// Results of a refresh that built or tried to build.
const (
	// ResultBuilt: the configured image now names a refreshed image.
	ResultBuilt = "built"
	// ResultUnchanged: every component was already at its target.
	ResultUnchanged = "unchanged"
	// ResultPartial: the refresh finished, but at least one component's
	// source failed and that component stayed where it was.
	ResultPartial = "partial"
	// ResultFailed: no image was built and the old one stays.
	ResultFailed = "failed"
)

// Triggers of a refresh.
const (
	TriggerDaily  = "daily"
	TriggerManual = "manual"
)

// State is what smithd remembers about refreshes between runs
// (/var/lib/smith/images/refresh-state.json). Only refreshes that may
// build are recorded; `--check` changes nothing.
type State struct {
	LastAttempt time.Time `json:"last_attempt,omitzero"`
	// LastSuccess is the last refresh that ended built or unchanged.
	LastSuccess time.Time `json:"last_success,omitzero"`
	LastResult  string    `json:"last_result,omitempty"`
	LastTrigger string    `json:"last_trigger,omitempty"`
	// LastError says why the last refresh failed, or which components'
	// sources failed in a partial one.
	LastError string `json:"last_error,omitempty"`
	// LastChanges names what the last built refresh moved.
	LastChanges string `json:"last_changes,omitempty"`
	// FailingSince is the first of an unbroken run of failed or partial
	// refreshes; zero once one succeeds fully.
	FailingSince time.Time `json:"failing_since,omitzero"`
	// NextRun is when the daily refresh starts next.
	NextRun time.Time `json:"next_run,omitzero"`
}

// LoadState reads the state file; a missing file is a refresh that never
// ran.
func LoadState(path string) (State, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return State{}, nil
	}
	if err != nil {
		return State{}, ops.Wrap(ops.CategoryBackend, err, "cannot read "+path)
	}
	var s State
	if err := json.Unmarshal(data, &s); err != nil {
		return State{}, ops.Wrap(ops.CategoryBackend, err, path+" does not parse")
	}
	return s, nil
}

// Save writes the state file atomically.
func (s State) Save(path string) error {
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return ops.Wrap(ops.CategoryInternal, err, "refresh state does not serialize")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return ops.Wrap(ops.CategoryBackend, err, "cannot create "+filepath.Dir(path))
	}
	return atomicfile.Write(path, append(data, '\n'), 0o640)
}

// NextWindow picks a random instant in the first daily window that starts
// after now. start and end are offsets from local midnight; an end before
// the start is a window that wraps midnight. pick returns a number in
// [0, n); nil uses math/rand.
func NextWindow(now time.Time, start, end time.Duration, pick func(n int64) int64) time.Time {
	if pick == nil {
		pick = rand.Int64N
	}
	length := end - start
	if length <= 0 {
		length += 24 * time.Hour
	}
	y, m, d := now.Date()
	opens := time.Date(y, m, d, 0, 0, 0, 0, now.Location()).Add(start)
	if !opens.After(now) {
		opens = time.Date(y, m, d+1, 0, 0, 0, 0, now.Location()).Add(start)
	}
	return opens.Add(time.Duration(pick(int64(length))))
}

// SettleTime is how long smithd runs before its first daily refresh, so a
// refresh never competes with start-up reconciliation.
const SettleTime = 10 * time.Minute

// Due reports whether the daily refresh should start now: its time has come
// (or passed while the machine slept) and smithd has settled.
func Due(now, started time.Time, s State) bool {
	return !s.NextRun.IsZero() && !now.Before(s.NextRun) && now.Sub(started) >= SettleTime
}
