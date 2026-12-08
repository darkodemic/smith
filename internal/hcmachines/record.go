package hcmachines

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/darkodemic/smith/internal/atomicfile"
)

// Record is the catalog of the hc machines Smith added on this device.
// Ownership goes by it, as it does for the Herdr TUI machines (ADR-0028
// D2): a machine the operator added through a sandbox alias is never
// Smith's.
type Record struct {
	Version  int                        `json:"version"`
	Machines map[string]RecordedMachine `json:"machines"`
	// Declined are the adds hc refused for a reason that lasts, by target.
	// The sync that follows another command does not try them again while
	// nothing changed; `smith herdr sync` does.
	Declined map[string]Declined `json:"declined,omitempty"`
}

// RecordedMachine is what the record keeps about one machine, under the id
// of its core.
type RecordedMachine struct {
	Target string `json:"target"`
	Name   string `json:"name"`
	// Sandbox is Smith's id of the sandbox the machine was added for.
	Sandbox string    `json:"sandbox,omitempty"`
	AddedAt time.Time `json:"added_at"`
}

// Declined is one add hc refused, with what it was tried with.
type Declined struct {
	Sandbox string `json:"sandbox,omitempty"`
	// Local and Remote are the herdr-core versions on this device and in
	// the sandbox at the time.
	Local  string    `json:"local,omitempty"`
	Remote string    `json:"remote,omitempty"`
	Reason string    `json:"reason"`
	At     time.Time `json:"at"`
}

const recordVersion = 1

// LoadRecord reads the record at path; a missing file is an empty record.
func LoadRecord(path string) (*Record, error) {
	rec := &Record{Version: recordVersion, Machines: map[string]RecordedMachine{}}
	data, err := os.ReadFile(filepath.Clean(path))
	switch {
	case errors.Is(err, os.ErrNotExist):
		return rec, nil
	case err != nil:
		return nil, err
	}
	if err := json.Unmarshal(data, rec); err != nil {
		return nil, fmt.Errorf("%s is not a record of Smith's hc machines: %w", path, err)
	}
	if rec.Machines == nil {
		rec.Machines = map[string]RecordedMachine{}
	}
	return rec, nil
}

// Save writes the record atomically, readable by the operator only.
func (r *Record) Save(path string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	return atomicfile.Write(path, append(data, '\n'), 0o600)
}

// Empty reports whether the record holds nothing worth keeping.
func (r *Record) Empty() bool {
	return r == nil || len(r.Machines)+len(r.Declined) == 0
}

func (r *Record) get(id string) (RecordedMachine, bool) {
	if r == nil {
		return RecordedMachine{}, false
	}
	m, ok := r.Machines[id]
	return m, ok
}

// Add records a machine Smith just added.
func (r *Record) Add(m Machine, sandbox string, now time.Time) {
	r.Machines[m.ID] = RecordedMachine{Target: m.Target, Name: m.Name, Sandbox: sandbox, AddedAt: now.UTC()}
}

// Remove forgets a machine Smith removed.
func (r *Record) Remove(id string) {
	delete(r.Machines, id)
}

// Prune forgets the recorded machines the local hc no longer has (the
// operator removed them with `hc machine rm`), and the declined adds of
// sandboxes that are gone. It reports whether the record changed.
func (r *Record) Prune(machines []Machine, sandboxes []Sandbox) bool {
	listed := make(map[string]bool, len(machines))
	for _, m := range machines {
		listed[m.ID] = true
	}
	changed := false
	for id := range r.Machines {
		if !listed[id] {
			delete(r.Machines, id)
			changed = true
		}
	}
	targets := make(map[string]bool, len(sandboxes))
	for _, s := range sandboxes {
		targets[s.Target] = true
	}
	for target := range r.Declined {
		if !targets[target] {
			delete(r.Declined, target)
			changed = true
		}
	}
	return changed
}

// Decline remembers an add hc refused.
func (r *Record) Decline(target string, d Declined) {
	if r.Declined == nil {
		r.Declined = map[string]Declined{}
	}
	r.Declined[target] = d
}

// Allow forgets a declined add, after one succeeded. It reports whether
// there was one.
func (r *Record) Allow(target string) bool {
	if _, ok := r.Declined[target]; !ok {
		return false
	}
	delete(r.Declined, target)
	return true
}

// DeclinedFor returns the reason hc refused the add of this sandbox with
// these two versions before, and false when it did not or something
// changed since: another sandbox under the name, or another version on
// either side.
func (r *Record) DeclinedFor(target, sandbox, local, remote string) (string, bool) {
	d, ok := r.Declined[target]
	if !ok || d.Sandbox != sandbox || d.Local != local || d.Remote != remote {
		return "", false
	}
	return d.Reason, true
}
