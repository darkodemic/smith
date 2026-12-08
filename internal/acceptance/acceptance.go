// Package acceptance holds the registry of acceptance test IDs across the
// handover and the specification streams. The registry reserves the ID
// space now so that later milestones report against a fixed set; the M9
// report generator fills in results. Anything without a result is
// `not-tested`, and `skipped` never counts as a pass.
package acceptance

import (
	_ "embed"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

//go:embed matrix.yaml
var embedded []byte

// Statuses a result may carry.
const (
	StatusPass      = "pass"
	StatusFail      = "fail"
	StatusSkipped   = "skipped"
	StatusNotTested = "not-tested"
)

// Range reserves a contiguous block of IDs: Prefix plus a zero-padded
// number of Width digits, From..To inclusive.
type Range struct {
	Prefix string `yaml:"prefix"`
	From   int    `yaml:"from"`
	To     int    `yaml:"to"`
	Width  int    `yaml:"width"`
	Scope  string `yaml:"scope"`
	Source string `yaml:"source"`
}

// Result is the recorded outcome for one ID.
type Result struct {
	Status   string `yaml:"status"`
	Evidence string `yaml:"evidence,omitempty"`
}

// Matrix is the registry document.
type Matrix struct {
	Version int               `yaml:"version"`
	Ranges  []Range           `yaml:"ranges"`
	Results map[string]Result `yaml:"results"`
}

// Embedded returns the registry shipped with the binary.
func Embedded() (*Matrix, error) { return Load(strings.NewReader(string(embedded))) }

// Load parses and validates a registry document.
func Load(r io.Reader) (*Matrix, error) {
	var m Matrix
	dec := yaml.NewDecoder(r)
	dec.KnownFields(true)
	if err := dec.Decode(&m); err != nil {
		return nil, fmt.Errorf("acceptance matrix: %w", err)
	}
	if err := m.Validate(); err != nil {
		return nil, err
	}
	return &m, nil
}

// Validate checks the ranges and results for consistency.
func (m *Matrix) Validate() error {
	if m.Version != 1 {
		return fmt.Errorf("acceptance matrix: unsupported version %d", m.Version)
	}
	if len(m.Ranges) == 0 {
		return errors.New("acceptance matrix: no ranges")
	}
	seen := map[string]bool{}
	for _, r := range m.Ranges {
		switch {
		case r.Prefix == "":
			return errors.New("acceptance matrix: range without prefix")
		case r.From < 1 || r.To < r.From:
			return fmt.Errorf("acceptance matrix: range %s has bounds %d..%d", r.Prefix, r.From, r.To)
		case r.Width < 1 || r.Width > 6:
			return fmt.Errorf("acceptance matrix: range %s has width %d", r.Prefix, r.Width)
		case r.Scope != "v1" && r.Scope != "post-mvp" && r.Scope != "packaging" && r.Scope != "desktop" && r.Scope != "retired":
			return fmt.Errorf("acceptance matrix: range %s has scope %q", r.Prefix, r.Scope)
		case seen[r.Prefix]:
			return fmt.Errorf("acceptance matrix: prefix %s is defined twice", r.Prefix)
		}
		seen[r.Prefix] = true
	}
	ids := m.idSet()
	for id, res := range m.Results {
		if !ids[id] {
			return fmt.Errorf("acceptance matrix: result for unknown id %s", id)
		}
		switch res.Status {
		case StatusPass, StatusFail, StatusSkipped, StatusNotTested:
		default:
			return fmt.Errorf("acceptance matrix: id %s has status %q", id, res.Status)
		}
		if res.Status == StatusPass && strings.TrimSpace(res.Evidence) == "" {
			return fmt.Errorf("acceptance matrix: id %s passes without evidence", id)
		}
	}
	return nil
}

func (r Range) id(n int) string { return fmt.Sprintf("%s%0*d", r.Prefix, r.Width, n) }

func (m *Matrix) idSet() map[string]bool {
	set := map[string]bool{}
	for _, r := range m.Ranges {
		for n := r.From; n <= r.To; n++ {
			set[r.id(n)] = true
		}
	}
	return set
}

// IDs lists every reserved ID in range order.
func (m *Matrix) IDs() []string {
	var out []string
	for _, r := range m.Ranges {
		for n := r.From; n <= r.To; n++ {
			out = append(out, r.id(n))
		}
	}
	return out
}

// Status returns the recorded status of an ID, not-tested when none exists.
func (m *Matrix) Status(id string) string {
	if res, ok := m.Results[id]; ok && res.Status != "" {
		return res.Status
	}
	return StatusNotTested
}

// Summary counts IDs per status for one scope ("" means all scopes).
func (m *Matrix) Summary(scope string) map[string]int {
	out := map[string]int{StatusPass: 0, StatusFail: 0, StatusSkipped: 0, StatusNotTested: 0}
	for _, r := range m.Ranges {
		if scope != "" && r.Scope != scope {
			continue
		}
		for n := r.From; n <= r.To; n++ {
			out[m.Status(r.id(n))]++
		}
	}
	return out
}

// ReleaseBlockers lists v1 IDs that are not passing: fail, skipped and
// not-tested all block a v1 release.
func (m *Matrix) ReleaseBlockers() []string {
	var out []string
	for _, r := range m.Ranges {
		if r.Scope != "v1" {
			continue
		}
		for n := r.From; n <= r.To; n++ {
			if id := r.id(n); m.Status(id) != StatusPass {
				out = append(out, id)
			}
		}
	}
	sort.Strings(out)
	return out
}
