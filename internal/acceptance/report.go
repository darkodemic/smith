package acceptance

import (
	"fmt"
	"io"
	"sort"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// Results is the document an operator or the test pipeline maintains: one
// entry per acceptance ID that was actually executed. Anything absent stays
// not-tested; nothing here may claim a pass without evidence.
type Results struct {
	Version int               `yaml:"version"`
	Meta    ReportMeta        `yaml:"meta"`
	Results map[string]Result `yaml:"results"`
}

// ReportMeta records what the run was executed against.
type ReportMeta struct {
	Host       string            `yaml:"host,omitempty"`
	Commit     string            `yaml:"commit,omitempty"`
	Date       string            `yaml:"date,omitempty"`
	Versions   map[string]string `yaml:"versions,omitempty"`
	TestTiers  string            `yaml:"test_tiers,omitempty"`
	Limitation []string          `yaml:"limitations,omitempty"`
}

// LoadResults parses a results document strictly.
func LoadResults(r io.Reader) (*Results, error) {
	var res Results
	dec := yaml.NewDecoder(r)
	dec.KnownFields(true)
	if err := dec.Decode(&res); err != nil {
		return nil, fmt.Errorf("acceptance results: %w", err)
	}
	if res.Version != 1 {
		return nil, fmt.Errorf("acceptance results: unsupported version %d", res.Version)
	}
	if res.Results == nil {
		res.Results = map[string]Result{}
	}
	return &res, nil
}

// Merge applies results onto the registry and validates the outcome.
func (m *Matrix) Merge(res *Results) error {
	if m.Results == nil {
		m.Results = map[string]Result{}
	}
	for id, r := range res.Results {
		m.Results[id] = r
	}
	return m.Validate()
}

// Render writes the acceptance report as Markdown. It never turns a skipped
// or missing result into a pass, and the release verdict names every v1 id
// that is not passing.
func (m *Matrix) Render(w io.Writer, meta ReportMeta) error {
	p := func(format string, args ...any) {
		fmt.Fprintf(w, format, args...)
	}
	date := meta.Date
	if date == "" {
		date = time.Now().UTC().Format("2006-01-02")
	}
	p("# Acceptance report\n\n")
	p("Date: %s", date)
	if meta.Host != "" {
		p(" | Host: `%s`", meta.Host)
	}
	if meta.Commit != "" {
		p(" | Commit: `%s`", meta.Commit)
	}
	p("\n\n")
	p("`skipped` and `not-tested` are not `pass`. Every `pass` names its evidence; an ID without a result is `not-tested` and blocks v1 until it is run.\n\n")
	if len(meta.Versions) > 0 {
		p("## Versions\n\n| Component | Version |\n| --- | --- |\n")
		for _, k := range sortedKeys(meta.Versions) {
			p("| %s | %s |\n", k, meta.Versions[k])
		}
		p("\n")
	}
	if meta.TestTiers != "" {
		p("%s\n\n", meta.TestTiers)
	}
	p("## Summary\n\n| Range | pass | fail | skipped | not-tested | total |\n| --- | --- | --- | --- | --- | --- |\n")
	for _, r := range m.Ranges {
		sum := m.rangeSummary(r)
		total := r.To - r.From + 1
		p("| %s%0*d-%s%0*d (%s) | %d | %d | %d | %d | %d |\n", r.Prefix, r.Width, r.From, r.Prefix, r.Width, r.To, r.Scope,
			sum[StatusPass], sum[StatusFail], sum[StatusSkipped], sum[StatusNotTested], total)
	}
	v1 := m.Summary("v1")
	p("| **v1 total** | %d | %d | %d | %d | %d |\n\n", v1[StatusPass], v1[StatusFail], v1[StatusSkipped], v1[StatusNotTested],
		v1[StatusPass]+v1[StatusFail]+v1[StatusSkipped]+v1[StatusNotTested])
	blockers := m.ReleaseBlockers()
	if len(blockers) == 0 {
		p("**Verdict:** all v1 tests pass.\n\n")
	} else {
		p("**Verdict:** v1 is not ready: %d IDs do not pass. First blockers: %s%s\n\n", len(blockers), strings.Join(firstN(blockers, 12), ", "), more(blockers, 12))
		p("The full list of blockers is in the Status column below: every ID that is not `pass`.\n\n")
	}
	if len(meta.Limitation) > 0 {
		p("## Known limitations\n\n")
		for _, l := range meta.Limitation {
			p("- %s\n", l)
		}
		p("\n")
	}
	for _, r := range m.Ranges {
		p("## %s (%s)\n\n_Source: %s_\n\n| ID | Status | Evidence |\n| --- | --- | --- |\n", r.Prefix, r.Scope, r.Source)
		for n := r.From; n <= r.To; n++ {
			id := r.id(n)
			res := m.Results[id]
			status := m.Status(id)
			evidence := strings.ReplaceAll(res.Evidence, "|", "\\|")
			if evidence == "" {
				evidence = "-"
			}
			p("| %s | %s | %s |\n", id, status, evidence)
		}
		p("\n")
	}
	return nil
}

func (m *Matrix) rangeSummary(r Range) map[string]int {
	out := map[string]int{StatusPass: 0, StatusFail: 0, StatusSkipped: 0, StatusNotTested: 0}
	for n := r.From; n <= r.To; n++ {
		out[m.Status(r.id(n))]++
	}
	return out
}

func sortedKeys(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func firstN(list []string, n int) []string {
	if len(list) <= n {
		return list
	}
	return list[:n]
}

func more(list []string, n int) string {
	if len(list) <= n {
		return "."
	}
	return fmt.Sprintf(" and %d more.", len(list)-n)
}
