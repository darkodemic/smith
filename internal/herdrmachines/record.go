package herdrmachines

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/darkodemic/smith/internal/atomicfile"
)

// Record is the catalog of the Herdr machines Smith added on this device
// (ADR-0028 D2, amendment of 2026-10-24). Ownership goes by it: a machine
// the operator saved under a sandbox alias name is never Smith's, whatever
// its target looks like.
type Record struct {
	Version  int                        `json:"version"`
	Profiles map[string]RecordedProfile `json:"profiles"`
}

// RecordedProfile is what the record keeps about one machine.
type RecordedProfile struct {
	Target  string    `json:"target"`
	Label   string    `json:"label"`
	AddedAt time.Time `json:"added_at"`
	// Adopted marks a machine the first sync with a record took over by the
	// alias rule ownership went by before the record existed.
	Adopted bool `json:"adopted,omitempty"`
}

const recordVersion = 1

// LoadRecord reads the record at path. exists is false when there is none
// yet, which is the one moment to adopt the machines the alias rule owned.
func LoadRecord(path string) (rec *Record, exists bool, err error) {
	rec = &Record{Version: recordVersion, Profiles: map[string]RecordedProfile{}}
	data, err := os.ReadFile(filepath.Clean(path))
	switch {
	case errors.Is(err, os.ErrNotExist):
		return rec, false, nil
	case err != nil:
		return nil, false, err
	}
	if err := json.Unmarshal(data, rec); err != nil {
		return nil, false, fmt.Errorf("%s is not a record of Smith's Herdr machines: %w", path, err)
	}
	if rec.Profiles == nil {
		rec.Profiles = map[string]RecordedProfile{}
	}
	return rec, true, nil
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

// Has reports whether the machine with this id is Smith's.
func (r *Record) Has(id string) bool {
	if r == nil {
		return false
	}
	_, ok := r.Profiles[id]
	return ok
}

// Add records a machine Smith just saved.
func (r *Record) Add(id, target, label string, now time.Time) {
	r.Profiles[id] = RecordedProfile{Target: target, Label: label, AddedAt: now.UTC()}
}

// Remove forgets a machine Smith removed.
func (r *Record) Remove(id string) {
	delete(r.Profiles, id)
}

// Adopt takes over every profile the alias rule owned before the record
// existed and returns them sorted by target: the one-time migration of a
// device that synced before the record (ADR-0028, amendment of 2026-10-24).
func (r *Record) Adopt(profiles []Profile, prefix string, now time.Time) []Profile {
	var out []Profile
	for _, p := range profiles {
		if AliasOwned(p, prefix) && !r.Has(p.ID) {
			r.Profiles[p.ID] = RecordedProfile{Target: p.Target, Label: p.Label, AddedAt: now.UTC(), Adopted: true}
			out = append(out, p)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Target < out[j].Target })
	return out
}

// Foreign returns the profiles the alias rule would call Smith's that the
// record does not hold: the operator's own machines under a sandbox alias
// name, which the sync leaves alone and names.
func Foreign(profiles []Profile, prefix string, r *Record) []Profile {
	var out []Profile
	for _, p := range profiles {
		if AliasOwned(p, prefix) && !r.Has(p.ID) {
			out = append(out, p)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Target < out[j].Target })
	return out
}

// AliasOwned is the rule ownership went by before the record: the target
// carries the sandbox alias prefix and the session is the default one
// (Herdr lists it since 0.9.0, and an empty one is taken as the default).
// Adopt and Foreign use it, and doctor on a device without a record.
func AliasOwned(p Profile, prefix string) bool {
	return prefix != "" && strings.HasPrefix(p.Target, prefix) && (p.Session == Session || p.Session == "")
}
