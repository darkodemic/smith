package auth

import (
	"sort"
	"strings"

	"github.com/darkodemic/smith/internal/ops"
)

// RolePrimary is the role of the model Claude Code starts with when nothing
// names another. Through a gateway it rides as ANTHROPIC_MODEL, so a start
// model that names the role is dropped from the command line: Claude Code
// knows no alias of that name.
const RolePrimary = "primary"

// EgressModePublic is the egress.mode value in which a sandbox created with
// `--egress public` reaches any public host, allowlist or not.
const EgressModePublic = "public"

// IsModelRole reports whether a start model is one of the role names of a
// gateway's model map (primary, opus, sonnet, haiku).
func IsModelRole(model string) bool {
	for _, r := range RequiredModelRoles {
		if r == model {
			return true
		}
	}
	return false
}

// RouteModelValues lists the distinct models a map points at, sorted.
func RouteModelValues(models map[string]string) []string {
	seen := map[string]bool{}
	var out []string
	for _, m := range models {
		if m != "" && !seen[m] {
			seen[m] = true
			out = append(out, m)
		}
	}
	sort.Strings(out)
	return out
}

// RouteStartModel decides what a managed launch through a gateway passes
// as the agent's start model (T-0024). A role name other than primary
// passes as itself: Claude Code resolves it through the
// ANTHROPIC_DEFAULT_*_MODEL variables the map fills. The primary role is
// dropped (empty result): ANTHROPIC_MODEL already carries it. A model the
// map points at passes as itself. Anything else would reach the gateway
// verbatim and be refused there as a model the key may not use, so it is
// refused here, with CodeModelNotInRoute and the names that would work.
func RouteStartModel(models map[string]string, model string) (string, error) {
	switch {
	case model == "", model == RolePrimary:
		return "", nil
	case IsModelRole(model):
		return model, nil
	}
	for _, m := range models {
		if m == model {
			return model, nil
		}
	}
	return "", ops.Newf(ops.CategoryPolicy, "start model %q is not in the model map of the gateway route", model).WithCode(CodeModelNotInRoute).
		WithRemediation("use a role name the profile maps (opus, sonnet or haiku) or one of its models: " + strings.Join(RouteModelValues(models), ", "))
}
