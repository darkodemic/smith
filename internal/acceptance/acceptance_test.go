package acceptance

import (
	"strings"
	"testing"
)

func TestEmbeddedRegistryReservesEveryStream(t *testing.T) {
	m, err := Embedded()
	if err != nil {
		t.Fatal(err)
	}
	ids := m.IDs()
	if len(ids) != 44+48+55+21+13+20+56+8+12+22 {
		t.Fatalf("reserved ids = %d", len(ids))
	}
	set := map[string]bool{}
	for _, id := range ids {
		if set[id] {
			t.Fatalf("duplicate id %s", id)
		}
		set[id] = true
	}
	for _, want := range []string{"A01", "A44", "C01", "C48", "ACP-T001", "ACP-T055", "SET01", "SET21", "ACC01", "ACC13", "VM01", "VM20", "BYO01", "BYO56", "P01", "P08", "CDX01", "CDX12"} {
		if !set[want] {
			t.Fatalf("missing %s", want)
		}
	}
	if m.Status("C07") != StatusNotTested {
		t.Fatal("ids without a result are not-tested")
	}
	sum := m.Summary("v1")
	if sum[StatusNotTested] != 44+48+21+13+20+12 || sum[StatusPass] != 0 {
		t.Fatalf("v1 summary = %+v", sum)
	}
	if got := len(m.ReleaseBlockers()); got != 44+48+21+13+20+12 {
		t.Fatalf("every untested v1 id blocks the release; packaging, desktop, post-mvp and retired ids do not: %d", got)
	}
	if sum := m.Summary("packaging"); sum[StatusNotTested] != 8 {
		t.Fatalf("packaging summary = %+v", sum)
	}
	if sum := m.Summary("desktop"); sum[StatusNotTested] != 22 {
		t.Fatalf("desktop summary = %+v", sum)
	}
}

func TestLoadRejectsInconsistentDocuments(t *testing.T) {
	base := "version: 1\nranges:\n  - {prefix: A, from: 1, to: 2, width: 2, scope: v1, source: x}\n"
	cases := map[string]string{
		"unknown result id":     base + "results:\n  Z01: {status: pass, evidence: e}\n",
		"bad status":            base + "results:\n  A01: {status: ok}\n",
		"pass without evidence": base + "results:\n  A01: {status: pass}\n",
		"unknown field":         base + "extra: 1\n",
		"duplicate prefix":      base + "  - {prefix: A, from: 3, to: 4, width: 2, scope: v1, source: x}\n",
		"bad scope":             "version: 1\nranges:\n  - {prefix: B, from: 1, to: 2, width: 2, scope: later, source: x}\n",
		"bad bounds":            "version: 1\nranges:\n  - {prefix: B, from: 3, to: 2, width: 2, scope: v1, source: x}\n",
	}
	for name, doc := range cases {
		if _, err := Load(strings.NewReader(doc)); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
	m, err := Load(strings.NewReader(base + "results:\n  A01: {status: skipped, evidence: no daemon}\n  A02: {status: pass, evidence: log}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if b := m.ReleaseBlockers(); len(b) != 1 || b[0] != "A01" {
		t.Fatalf("skipped must block like not-tested: %v", b)
	}
}

func TestRenderReportNeverInventsAPass(t *testing.T) {
	m, err := Embedded()
	if err != nil {
		t.Fatal(err)
	}
	res, err := LoadResults(strings.NewReader("version: 1\nmeta:\n  host: t\n  date: \"2026-09-06\"\n  versions: {Go: \"1.26\"}\n  limitations: [\"T2 waits for setup\"]\nresults:\n  A01: {status: pass, evidence: \"T1 P1\"}\n  A02: {status: skipped, evidence: \"no daemon\"}\n  A03: {status: fail, evidence: \"broken\"}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Merge(res); err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	if err := m.Render(&b, res.Meta); err != nil {
		t.Fatal(err)
	}
	out := b.String()
	for _, want := range []string{"| A01 | pass | T1 P1 |", "| A02 | skipped | no daemon |", "| A03 | fail | broken |", "| A04 | not-tested | - |",
		"| Go | 1.26 |", "T2 waits for setup", "v1 is not ready"} {
		if !strings.Contains(out, want) {
			t.Fatalf("report lacks %q", want)
		}
	}
	if strings.Contains(out, " nije ") || strings.Contains(out, " i ") {
		t.Fatalf("report mixes languages: %s", out)
	}
	sum := m.Summary("v1")
	if sum[StatusPass] != 1 || sum[StatusFail] != 1 || sum[StatusSkipped] != 1 {
		t.Fatalf("summary = %+v", sum)
	}
	// A pass without evidence is refused at merge time.
	bad, _ := LoadResults(strings.NewReader("version: 1\nresults:\n  A05: {status: pass}\n"))
	if err := m.Merge(bad); err == nil {
		t.Fatal("a pass without evidence must be refused")
	}
	if _, err := LoadResults(strings.NewReader("version: 2\n")); err == nil {
		t.Fatal("unsupported results version must be refused")
	}
	if _, err := LoadResults(strings.NewReader("version: 1\nunknown: 1\n")); err == nil {
		t.Fatal("unknown field must be refused")
	}
}
