package images

import (
	"os"
	"slices"
	"strings"
	"testing"
)

// TestRecipesInstallPython3ForAgentHooks: a hook of the operator's setup may
// need python3, and a mise shim with no version set has only the system's to
// run (ADR-0025 D7). Both recipes install the package and run it in the build.
func TestRecipesInstallPython3ForAgentHooks(t *testing.T) {
	for _, tc := range []struct {
		file, from, to string // the package list lies between from and to
	}{
		{"interactive/Dockerfile", "bash zsh coreutils", "&& rm -rf"},
		{"vm/user-data.tmpl", "\npackages:\n", "\nwrite_files:"},
	} {
		data, err := os.ReadFile(tc.file)
		if err != nil {
			t.Fatal(err)
		}
		_, rest, ok := strings.Cut(string(data), tc.from)
		list, _, closed := strings.Cut(rest, tc.to)
		if !ok || !closed {
			t.Fatalf("%s: no package list between %q and %q", tc.file, tc.from, tc.to)
		}
		// A line that is commented out installs nothing.
		var packages []string
		for line := range strings.Lines(list) {
			if !strings.HasPrefix(strings.TrimSpace(line), "#") {
				packages = append(packages, strings.Fields(line)...)
			}
		}
		if !slices.Contains(packages, "python3") {
			t.Errorf("%s does not install python3", tc.file)
		}
		if !strings.Contains(string(data), "/usr/bin/python3 --version") {
			t.Errorf("%s does not run /usr/bin/python3 in the build", tc.file)
		}
	}
}
