// Package hcmachines keeps the machines of the operator's herdr-core client
// (`hc`, and the Herdr app on top of it) in step with Smith's sandboxes
// that run herdr-core (ADR-0038 D8): one machine per sandbox, named after
// the sandbox and reached through its SSH alias, added when the sandbox
// first runs and removed when the sandbox is gone.
//
// It is the counterpart of package herdrmachines for the Herdr TUI client,
// and simpler: herdr-core has no enable or disable (a machine whose sandbox
// does not run is `unreachable` and the client retries by itself), and it
// refuses a second add of the same core, so there are no duplicates to
// clean up.
//
// Plan is a pure comparison of the two lists; CLI runs the hc binary that
// carries the changes out. Neither reads herdr-core's own state files.
package hcmachines

import (
	"sort"
	"strings"
)

// Machine is one machine as `hc machine ls --json` reports it (herdr-core
// 0.1.21). ID is the id of the core at the other end, not of the
// connection: herdr-core refuses to add the same core twice by it.
type Machine struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Target  string `json:"target"`
	Session string `json:"session"`
	State   string `json:"state,omitempty"`
	Version string `json:"version,omitempty"`
	// Via is true for a machine reached with a command of the operator's
	// instead of an SSH target; Target then holds that command.
	Via bool `json:"via,omitempty"`
}

// Sandbox is the state of one herdr-core sandbox that the plan needs.
type Sandbox struct {
	// Name is the sandbox name, which becomes the name of a new machine.
	Name string
	// ID is Smith's id of the sandbox. A sandbox created again under the
	// same name has another one, and another core.
	ID string
	// Target is the sandbox's SSH alias in the Smith-managed ssh_config.
	Target string
	// Running is true while the runtime runs and its SSH access is ready.
	Running bool
}

// Kind is what an action does to the machines of the local hc.
type Kind string

const (
	// Add saves a machine for a running sandbox.
	Add Kind = "add"
	// Remove forgets a machine whose sandbox is gone or was created again.
	Remove Kind = "remove"
)

// Action is one change to the machines of the local hc.
type Action struct {
	Kind Kind `json:"action"`
	// Name is the sandbox name for Add, and the machine's name otherwise
	// (the operator may have renamed it).
	Name   string `json:"name"`
	Target string `json:"target"`
	// ID is the machine the action removes; Add has none yet.
	ID string `json:"id,omitempty"`
	// Sandbox is Smith's id of the sandbox an Add is for.
	Sandbox string `json:"sandbox,omitempty"`
	// Replaced marks the removal of a machine whose sandbox was created
	// again under the same name: its core is another one.
	Replaced bool `json:"replaced,omitempty"`
}

// Owned reports whether a machine belongs to Smith: the record of this
// device holds its id under the same target. Every other machine is the
// operator's and is never changed, also one they added through a sandbox
// alias themselves.
func Owned(m Machine, rec *Record) bool {
	r, ok := rec.get(m.ID)
	return ok && r.Target == m.Target && !m.Via
}

// Plan compares the herdr-core sandboxes with the machines of the local hc
// and returns what brings them in step: a running sandbox has a machine at
// its alias, a machine of Smith's whose sandbox is gone is removed, and one
// whose sandbox was created again is removed and added anew. A sandbox that
// does not run keeps its machine and gets none if it has none. A machine
// the operator added at a sandbox's alias counts as that sandbox's machine,
// so Smith adds no second one. Removals come first, each kind sorted by
// target.
func Plan(sandboxes []Sandbox, machines []Machine, rec *Record) []Action {
	byTarget := make(map[string]Sandbox, len(sandboxes))
	for _, s := range sandboxes {
		byTarget[s.Target] = s
	}
	has := map[string]bool{}
	var out []Action
	for _, m := range machines {
		if !Owned(m, rec) {
			if !m.Via {
				has[m.Target] = true
			}
			continue
		}
		s, ok := byTarget[m.Target]
		r, _ := rec.get(m.ID)
		switch {
		case !ok:
			out = append(out, Action{Kind: Remove, Name: m.Name, Target: m.Target, ID: m.ID})
		case r.Sandbox != "" && s.ID != "" && r.Sandbox != s.ID:
			out = append(out, Action{Kind: Remove, Name: m.Name, Target: m.Target, ID: m.ID, Replaced: true})
		default:
			has[m.Target] = true
		}
	}
	for _, s := range sandboxes {
		if s.Running && !has[s.Target] {
			out = append(out, Action{Kind: Add, Name: s.Name, Target: s.Target, Sandbox: s.ID})
		}
	}
	order := map[Kind]int{Remove: 0, Add: 1}
	sort.SliceStable(out, func(i, j int) bool {
		if order[out[i].Kind] != order[out[j].Kind] {
			return order[out[i].Kind] < order[out[j].Kind]
		}
		return out[i].Target < out[j].Target
	})
	return out
}

// Foreign returns the operator's own machines at a sandbox alias, sorted
// by target: the sync leaves them alone and names them.
func Foreign(machines []Machine, prefix string, rec *Record) []Machine {
	var out []Machine
	for _, m := range machines {
		if prefix != "" && !m.Via && strings.HasPrefix(m.Target, prefix) && !Owned(m, rec) {
			out = append(out, m)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Target < out[j].Target })
	return out
}
