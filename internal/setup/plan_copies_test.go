package setup

import (
	"reflect"
	"testing"
)

// TestPlanCopiesListsOnlyTheBinariesCopiedWithInstallC: the up-to-date check
// of `smith install` compares exactly these files, so a copy in another step or
// an install without -C (which would always rewrite) must not appear.
func TestPlanCopiesListsOnlyTheBinariesCopiedWithInstallC(t *testing.T) {
	p := &Plan{Steps: []Step{
		{ID: "directories", Commands: [][]string{{"install", "-C", "-d", "/etc/x", "/etc/y"}}},
		{ID: "binaries", Commands: [][]string{
			{"install", "-C", "-D", "-m", "0755", "-o", "root", "-g", "root", "/src/bin/smithd", "/usr/local/bin/smithd"},
			{"install", "-D", "-m", "0755", "/src/bin/other", "/usr/local/bin/other"},
			{"ln", "-sfn", "/a", "/b"},
			{"install", "-C", "-D", "-m", "0755", "-o", "root", "-g", "root", "/src/bin/smith", "/usr/local/bin/smith"},
		}},
	}}
	want := []Copy{{Src: "/src/bin/smithd", Dst: "/usr/local/bin/smithd"}, {Src: "/src/bin/smith", Dst: "/usr/local/bin/smith"}}
	if got := p.Copies(); !reflect.DeepEqual(got, want) {
		t.Fatalf("Copies() = %v, want %v", got, want)
	}
	if got := (&Plan{}).Copies(); got != nil {
		t.Fatalf("a plan without a binaries step copies nothing, got %v", got)
	}
}
