// Package imagerefresh moves the runtime image's fast-moving components past
// their pins (ADR-0027 D2 to D4). It combines the image lock's policy with
// the operator's configuration, resolves newer releases from their official
// sources, verifies them, and rebuilds the image on top of the last full
// build.
package imagerefresh

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/darkodemic/smith/internal/config"
	"github.com/darkodemic/smith/internal/imagelock"
	"github.com/darkodemic/smith/internal/ops"
)

// Components a refresh can resolve and verify. Every other component stays
// on its pin, whatever the lock or the configuration says.
const (
	ClaudeCode = "claude-code"
	CodexCLI   = "codex-cli"
	Herdr      = "herdr"
	HerdrCore  = "herdr-core"
)

// channels lists the upstream release channels of the components that have
// more than one stream.
var channels = map[string][]string{
	ClaudeCode: {"stable", "latest"},
}

// Policy is the effective refresh policy of one component.
type Policy struct {
	Component string
	// Floor is the lock's pinned version: a refresh never goes below it and
	// never leaves its major version.
	Floor string
	// Follow is false when the component stays on its pin.
	Follow bool
	// Channel is the upstream channel for components that have channels.
	Channel string
	// MinAge is how old a release must be before it is taken.
	MinAge time.Duration
	// EndpointGeneration is Herdr's endpoint generation a release must keep;
	// zero for other components.
	EndpointGeneration int
	// Generation is herdr-core's protocol generation a release must keep
	// (ADR-0038 D6); zero for other components.
	Generation int
	// Configured is true when image_refresh.components changed the lock's
	// policy for this component.
	Configured bool
}

// Policies combines the lock's refresh policies with the operator's
// configuration, one entry per component the lock lets move, sorted by name.
// The configuration may stop a component, pick another of its channels or
// change its minimum age; it may not make a component move that the lock
// pins exactly, and it never decides how a release is verified (ADR-0027
// D2.1).
func Policies(lock *imagelock.Lock, cfg config.ImageRefresh) ([]Policy, error) {
	var problems []string
	add := func(format string, args ...any) { problems = append(problems, fmt.Sprintf(format, args...)) }
	byName := map[string]Policy{}
	for _, name := range sortedNames(lock.Components) {
		comp := lock.Components[name]
		if comp.Refresh == nil {
			continue
		}
		field := "components." + name + ".refresh"
		if !knownComponent(name) {
			add("%s: this smith cannot resolve or verify %s, so it stays on its pin; remove the refresh block", field, name)
			continue
		}
		if comp.Version == "" || comp.Version == imagelock.PinRequired {
			add("components.%s.version must be pinned: it is the floor of the refresh", name)
			continue
		}
		p := Policy{Component: name, Floor: comp.Version, EndpointGeneration: comp.EndpointGeneration, Generation: comp.Generation}
		switch comp.Refresh.Follow {
		case "latest":
			p.Follow = true
		case "none":
		default:
			add("%s.follow must be latest or none, got %q", field, comp.Refresh.Follow)
		}
		p.Channel = comp.Refresh.Channel
		if err := checkChannel(name, p.Channel); err != nil {
			add("%s.channel: %v", field, err)
		}
		p.MinAge, problems = parseMinAge(field+".min_age", comp.Refresh.MinAge, problems)
		if name == Herdr && p.EndpointGeneration < 1 {
			add("components.herdr.endpoint_generation must be set: a refresh follows Herdr only while a release keeps it")
		}
		if name == HerdrCore && p.Generation < 1 {
			add("components.herdr-core.generation must be set: a refresh follows herdr-core only while a release keeps it")
		}
		byName[name] = p
	}
	for _, name := range sortedNames(cfg.Components) {
		choice := cfg.Components[name]
		field := "image_refresh.components." + name
		p, ok := byName[name]
		if !ok {
			add("%s: the image lock pins %s exactly, so there is nothing to choose; components that may move: %s",
				field, name, strings.Join(sortedNames(byName), ", "))
			continue
		}
		switch choice.Follow {
		case "":
		case "none":
			p.Follow = false
		case "latest":
			if !p.Follow {
				add("%s.follow: the image lock keeps %s on its pin; this smith release does not let it move", field, name)
			}
		default:
			add("%s.follow must be latest or none, got %q", field, choice.Follow)
		}
		if choice.Channel != "" {
			if err := checkChannel(name, choice.Channel); err != nil {
				add("%s.channel: %v", field, err)
			}
			p.Channel = choice.Channel
		}
		if choice.MinAge != "" {
			p.MinAge, problems = parseMinAge(field+".min_age", choice.MinAge, problems)
		}
		p.Configured = true
		byName[name] = p
	}
	if len(problems) > 0 {
		return nil, ops.New(ops.CategoryInvalidInput, "image refresh policy:\n  - "+strings.Join(problems, "\n  - "))
	}
	out := make([]Policy, 0, len(byName))
	for _, name := range sortedNames(byName) {
		out = append(out, byName[name])
	}
	return out, nil
}

func knownComponent(name string) bool {
	return name == ClaudeCode || name == CodexCLI || name == Herdr || name == HerdrCore
}

func checkChannel(component, channel string) error {
	allowed := channels[component]
	if channel == "" {
		if len(allowed) > 0 {
			return fmt.Errorf("%s needs a channel: %s", component, strings.Join(allowed, " or "))
		}
		return nil
	}
	for _, a := range allowed {
		if a == channel {
			return nil
		}
	}
	if len(allowed) == 0 {
		return fmt.Errorf("%s has no release channels, got %q", component, channel)
	}
	return fmt.Errorf("must be %s, got %q", strings.Join(allowed, " or "), channel)
}

func parseMinAge(field, value string, problems []string) (time.Duration, []string) {
	if value == "" {
		return 0, problems
	}
	d, err := time.ParseDuration(value)
	if err != nil || d < 0 {
		return 0, append(problems, fmt.Sprintf("%s must be a duration of 0 or more such as 48h, got %q", field, value))
	}
	return d, problems
}

func sortedNames[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// compareVersions compares dotted numeric versions, ignoring a leading "v"
// and anything from the first "-" or "+". ok is false when either side does
// not parse, which callers treat as "not acceptable", never as equal.
func compareVersions(a, b string) (cmp int, ok bool) {
	x, okA := parseVersion(a)
	y, okB := parseVersion(b)
	if !okA || !okB {
		return 0, false
	}
	for i := 0; i < len(x) || i < len(y); i++ {
		var p, q int
		if i < len(x) {
			p = x[i]
		}
		if i < len(y) {
			q = y[i]
		}
		switch {
		case p < q:
			return -1, true
		case p > q:
			return 1, true
		}
	}
	return 0, true
}

func parseVersion(v string) ([]int, bool) {
	v = strings.TrimPrefix(strings.TrimSpace(v), "v")
	if i := strings.IndexAny(v, "-+"); i >= 0 {
		v = v[:i]
	}
	if v == "" {
		return nil, false
	}
	parts := strings.Split(v, ".")
	out := make([]int, 0, len(parts))
	for _, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 {
			return nil, false
		}
		out = append(out, n)
	}
	return out, true
}

// Acceptable reports whether a candidate release may replace the floor: it
// is a plain release (no "-" or "+" suffix, so never a prerelease), is not
// below the floor and keeps the floor's major version.
func (p Policy) Acceptable(version string) bool {
	if strings.ContainsAny(version, "-+") {
		return false
	}
	cmp, ok := compareVersions(version, p.Floor)
	if !ok || cmp < 0 {
		return false
	}
	v, _ := parseVersion(version)
	f, _ := parseVersion(p.Floor)
	return v[0] == f[0]
}
