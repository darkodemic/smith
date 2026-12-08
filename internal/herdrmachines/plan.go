// Package herdrmachines keeps the operator's Herdr saved machines in step
// with Smith's sandboxes (ADR-0028): one profile per interactive sandbox,
// named after the sandbox and pointed at its SSH alias, enabled while the
// sandbox runs, disabled while it does not, and removed together with it.
//
// Plan is a pure comparison of the two lists; CLI runs the herdr binary
// that carries the changes out. Neither reads Herdr's own catalog file,
// whose format Herdr does not document.
package herdrmachines

import (
	"sort"

	"github.com/darkodemic/smith/internal/setup"
)

// Session is the Herdr session every sandbox runs: session-init starts
// `herdr server` on the default socket, which Herdr calls "default".
const Session = "default"

// Profile is one saved machine as `herdr machine list --json` reports it.
type Profile struct {
	ID      string `json:"id"`
	Label   string `json:"label"`
	Target  string `json:"target"`
	Session string `json:"session"`
	Enabled bool   `json:"enabled"`
}

// Sandbox is the state of one interactive sandbox that the plan needs.
type Sandbox struct {
	// Name is the sandbox name, which becomes the label of a new profile.
	Name string
	// Target is the sandbox's SSH alias in the Smith-managed ssh_config.
	Target string
	// Running is true while the runtime runs and its SSH access is ready.
	Running bool
}

// Kind is what an action does to the Herdr catalog.
type Kind string

const (
	// Add saves a new machine for a running sandbox.
	Add Kind = "add"
	// Enable turns a saved machine on again when its sandbox runs.
	Enable Kind = "enable"
	// Disable turns a saved machine off while its sandbox does not run.
	Disable Kind = "disable"
	// Remove deletes a saved machine whose sandbox is gone, or a duplicate.
	Remove Kind = "remove"
)

// Action is one change to the Herdr catalog.
type Action struct {
	Kind Kind `json:"action"`
	// Label is the sandbox name for Add, and the profile's label otherwise.
	Label  string `json:"label"`
	Target string `json:"target"`
	// ID is the profile the action changes; Add has none yet.
	ID string `json:"id,omitempty"`
	// Duplicate marks the removal of a second profile for one target.
	Duplicate bool `json:"duplicate,omitempty"`
}

// Owned reports whether a profile belongs to Smith: the record of this
// device holds its id, because Smith added it or the first sync with a
// record adopted it. Every other profile is the operator's and is never
// changed, also one under a sandbox alias name or for another session of a
// sandbox (ADR-0028 D2, amendment of 2026-10-24).
func Owned(p Profile, rec *Record) bool {
	return rec.Has(p.ID)
}

// Plan compares the sandboxes with the saved profiles and returns what
// brings the catalog in step (ADR-0028 D3): a running sandbox has one
// enabled profile, a sandbox that does not run keeps its profile disabled
// and gets none if it has none, and a profile whose sandbox is gone is
// removed. Herdr saves a second profile when the same target is added
// twice, so a target keeps one Smith profile, an enabled one when there is
// one (it may be connected), and the others are removed. The actions come
// in the order they are best applied: removals, then disables, enables and
// adds, each sorted by target.
func Plan(sandboxes []Sandbox, profiles []Profile, rec *Record) []Action {
	byTarget := make(map[string]Sandbox, len(sandboxes))
	for _, s := range sandboxes {
		byTarget[s.Target] = s
	}
	kept := map[string]Profile{}
	for _, p := range profiles {
		if k, seen := kept[p.Target]; Owned(p, rec) && (!seen || (!k.Enabled && p.Enabled)) {
			kept[p.Target] = p
		}
	}
	var out []Action
	for _, p := range profiles {
		if !Owned(p, rec) {
			continue
		}
		if kept[p.Target].ID != p.ID {
			out = append(out, Action{Kind: Remove, Label: p.Label, Target: p.Target, ID: p.ID, Duplicate: true})
			continue
		}
		s, ok := byTarget[p.Target]
		switch {
		case !ok:
			out = append(out, Action{Kind: Remove, Label: p.Label, Target: p.Target, ID: p.ID})
		case s.Running && !p.Enabled:
			out = append(out, Action{Kind: Enable, Label: p.Label, Target: p.Target, ID: p.ID})
		case !s.Running && p.Enabled:
			out = append(out, Action{Kind: Disable, Label: p.Label, Target: p.Target, ID: p.ID})
		}
	}
	for _, s := range sandboxes {
		if _, ok := kept[s.Target]; !ok && s.Running {
			out = append(out, Action{Kind: Add, Label: s.Name, Target: s.Target})
		}
	}
	order := map[Kind]int{Remove: 0, Disable: 1, Enable: 2, Add: 3}
	sort.SliceStable(out, func(i, j int) bool {
		if order[out[i].Kind] != order[out[j].Kind] {
			return order[out[i].Kind] < order[out[j].Kind]
		}
		return out[i].Target < out[j].Target
	})
	return out
}

// AddAllowed says whether a sandbox may be saved as a machine by the local
// Herdr. The rule is the one native attach uses (ADR-0027 D1): the same
// version, or Herdr 0.9.0 or newer on both sides, where every release has
// the endpoint generation and capabilities that saved machines need. An add
// without a terminal never installs or stops anything on the remote side
// (ADR-0028 D6, checked in the Herdr 0.9.5 source and with a 0.9.3 server);
// outside this rule it would only fail, again after every command that
// syncs. The reason names both versions when the add is not allowed.
func AddAllowed(local, sandbox string) (bool, string) {
	switch {
	case sandbox == "":
		return false, "the sandbox has not reported its Herdr version yet"
	case local == "":
		return false, "the local herdr did not report its version"
	case !setup.HerdrRemoteCompatible(local, sandbox):
		return false, "local herdr " + local + " and the sandbox's " + sandbox + " cannot work together: different versions need Herdr " +
			setup.HerdrRemoteFloor + " or newer on both sides (ADR-0027 D1)"
	}
	return true, ""
}
