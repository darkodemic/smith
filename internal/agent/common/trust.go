package common

import (
	"path"

	"github.com/darkodemic/smith/internal/agent"
)

// TrustedPaths returns the absolute, clean, de-duplicated directories an
// adapter pre-trusts inside the sandbox: the workspace first, then
// spec.TrustPaths (the repository directories). The sandbox is the trust
// boundary (ADR-0010 addendum of 2026-09-11), so the folders are the
// operator's own by construction and a folder-trust dialog would only stop
// a hands-off task. Relative or empty entries are ignored rather than
// trusted by accident.
func TrustedPaths(spec agent.Spec) []string {
	seen := map[string]bool{}
	var out []string
	for _, p := range append([]string{spec.Workspace}, spec.TrustPaths...) {
		if p == "" || !path.IsAbs(p) {
			continue
		}
		p = path.Clean(p)
		if !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	return out
}
