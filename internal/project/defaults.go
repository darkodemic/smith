package project

import (
	"context"
	"slices"
	"sort"
	"strings"

	"github.com/darkodemic/smith/internal/agentsetup"
	"github.com/darkodemic/smith/internal/backend"
	"github.com/darkodemic/smith/internal/config"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/store"
)

// Field names of the per-project create defaults (ADR-0018 D2), as the CLI
// names them in `smith project set --unset FIELD`.
const (
	DefaultAgent     = "agent"
	DefaultModel     = "model"
	DefaultEgress    = "egress"
	DefaultProfile   = "profile"
	DefaultTerminal  = "terminal"
	DefaultMemoryMax = "memory-max"
	DefaultSetup     = "setup"
	// The account rotation of the project's sandboxes (ADR-0026 D8).
	RotationEnabled  = "rotation"
	RotationContinue = "auto-continue"
	RotationStrategy = "rotation-strategy"
)

// DefaultFields lists every field `--unset` accepts, in display order.
var DefaultFields = []string{DefaultAgent, DefaultModel, DefaultSetup, DefaultProfile, DefaultTerminal, DefaultEgress, DefaultMemoryMax, RotationEnabled, RotationContinue, RotationStrategy}

// RotationStrategies are the strategies `--rotation-strategy` accepts.
var RotationStrategies = []string{"best", "consume-first"}

// DefaultsUpdate is a partial change of a project's create defaults: a nil
// field is left alone, a set one replaces the stored value, and Unset clears
// the named fields.
type DefaultsUpdate struct {
	Agent     *string
	Model     *string
	Setup     *string
	Profile   *string
	Terminal  *string
	Egress    *string
	MemoryMax *int64
	// Rotation, AutoContinue and RotationStrategy change the project's
	// account rotation rather than a create default.
	Rotation         *bool
	AutoContinue     *bool
	RotationStrategy *string
	Unset            []string
}

func (u DefaultsUpdate) touchesRotation() bool {
	if u.Rotation != nil || u.AutoContinue != nil || u.RotationStrategy != nil {
		return true
	}
	for _, f := range u.Unset {
		if f == RotationEnabled || f == RotationContinue || f == RotationStrategy {
			return true
		}
	}
	return false
}

func (u DefaultsUpdate) touchesDefaults() bool {
	if u.Agent != nil || u.Model != nil || u.Setup != nil || u.Profile != nil || u.Terminal != nil || u.Egress != nil || u.MemoryMax != nil {
		return true
	}
	for _, f := range u.Unset {
		if f != RotationEnabled && f != RotationContinue && f != RotationStrategy {
			return true
		}
	}
	return false
}

// SetDefaults validates and stores a change of the project's create
// defaults and of its account rotation. They are operator choices, not auth
// policy, so the policy revision does not move: the grants already say which
// accounts the project may use. The agent is checked against the daemon's
// adapters by the caller; here only its shape is validated.
func (s *Service) SetDefaults(ctx context.Context, name string, u DefaultsUpdate) (*View, error) {
	return s.SetDefaultsAt(ctx, Expect{}, name, u)
}

// SetDefaultsAt is SetDefaults for a caller that decided on what expect
// says: the change is refused, and nothing written, when the project has
// another policy revision, or other defaults or another rotation than
// expect.Settings. The profile fields of expect are not used.
func (s *Service) SetDefaultsAt(ctx context.Context, expect Expect, name string, u DefaultsUpdate) (*View, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, err := s.ByName(ctx, name)
	if err != nil {
		return nil, err
	}
	if err := expect.check(p, nil); err != nil {
		return nil, err
	}
	if want := expect.Settings; want != nil {
		rot, err := s.store.GetProjectRotation(ctx, p.ID)
		if err != nil {
			return nil, err
		}
		have := Settings{Defaults: p.Defaults, Rotation: rot.Enabled, AutoContinue: rot.AutoContinue, RotationStrategy: rot.Strategy}
		if have != *want {
			return nil, ops.Newf(ops.CategoryConflict, "the defaults or the account rotation of project %s changed since they were read; nothing was changed", p.Name).
				WithCode(CodeProjectChanged).WithRemediation("look at the project again and repeat the change")
		}
	}
	next, err := ApplyDefaultsUpdate(p.Defaults, u)
	if err != nil {
		return nil, err
	}
	if u.touchesRotation() {
		cur, err := s.store.GetProjectRotation(ctx, p.ID)
		if err != nil {
			return nil, err
		}
		rot, err := ApplyRotationUpdate(*cur, u)
		if err != nil {
			return nil, err
		}
		rot.UpdatedAt = s.now()
		if err := s.store.PutProjectRotation(ctx, &rot); err != nil {
			return nil, err
		}
	}
	if u.touchesDefaults() {
		if s.beforeDefaultsWrite != nil {
			s.beforeDefaultsWrite()
		}
		p.Defaults = next
		p.UpdatedAt = s.now()
		if err := s.store.UpdateProject(ctx, p); err != nil {
			return nil, err
		}
	}
	return s.view(ctx, p)
}

// ApplyRotationUpdate returns cur with the rotation part of the update
// applied. An unset field goes back to its default: rotation off, the
// automatic continue on, the best strategy.
func ApplyRotationUpdate(cur store.ProjectRotation, u DefaultsUpdate) (store.ProjectRotation, error) {
	var problems []string
	next := cur
	set := map[string]bool{}
	if u.Rotation != nil {
		set[RotationEnabled], next.Enabled = true, *u.Rotation
	}
	if u.AutoContinue != nil {
		set[RotationContinue], next.AutoContinue = true, *u.AutoContinue
	}
	if u.RotationStrategy != nil {
		set[RotationStrategy] = true
		if !slices.Contains(RotationStrategies, *u.RotationStrategy) {
			problems = append(problems, "--rotation-strategy "+*u.RotationStrategy+": must be "+strings.Join(RotationStrategies, " or "))
		} else {
			next.Strategy = *u.RotationStrategy
		}
	}
	for _, f := range u.Unset {
		if set[f] {
			continue // ApplyDefaultsUpdate reports it
		}
		switch f {
		case RotationEnabled:
			next.Enabled = false
		case RotationContinue:
			next.AutoContinue = true
		case RotationStrategy:
			next.Strategy = store.DefaultRotationStrategy
		}
	}
	if len(problems) > 0 {
		return cur, ops.New(ops.CategoryInvalidInput, "project rotation is invalid:\n  - "+strings.Join(problems, "\n  - "))
	}
	return next, nil
}

// ApplyDefaultsUpdate returns cur with the update applied, or an
// invalid-input error naming every problem.
func ApplyDefaultsUpdate(cur store.ProjectDefaults, u DefaultsUpdate) (store.ProjectDefaults, error) {
	var problems []string
	set := map[string]bool{}
	str := func(field string, v *string, valid func(string) bool, rule string, dst *string) {
		if v == nil {
			return
		}
		set[field] = true
		switch {
		case *v == "":
			problems = append(problems, "--"+field+" is empty; clear a default with --unset "+field)
		case !valid(*v):
			problems = append(problems, "--"+field+" "+*v+": "+rule)
		default:
			*dst = *v
		}
	}
	next := cur
	str(DefaultAgent, u.Agent, agentNameRE.MatchString, "must be an agent adapter name such as claude, codex or fake", &next.Agent)
	str(DefaultModel, u.Model, config.IsModelToken, "must be a plain identifier of letters, digits, '-', '.' or '_'", &next.Model)
	str(DefaultSetup, u.Setup, agentsetup.ValidName, "is not a valid setup name", &next.Setup)
	str(DefaultEgress, u.Egress, func(v string) bool { return v == "allowlist" || v == "public" }, "must be allowlist or public", &next.Egress)
	str(DefaultProfile, u.Profile, func(v string) bool { _, ok := backend.NormalizeProfile(v); return ok }, "must be container-interactive, container-headless or vm-isolated (vm for short)", &next.Profile)
	str(DefaultTerminal, u.Terminal, config.IsTerminalProvider, "must be "+strings.Join(config.TerminalProviders(), " or "), &next.Terminal)
	if next.Profile != "" {
		// Stored canonically, so that "vm" and "vm-isolated" are one default.
		if p, ok := backend.NormalizeProfile(next.Profile); ok {
			next.Profile = string(p)
		}
	}
	for field, given := range map[string]bool{RotationEnabled: u.Rotation != nil, RotationContinue: u.AutoContinue != nil, RotationStrategy: u.RotationStrategy != nil} {
		if given {
			set[field] = true
		}
	}
	if u.MemoryMax != nil {
		set[DefaultMemoryMax] = true
		if *u.MemoryMax <= 0 {
			problems = append(problems, "--memory-max must be positive")
		} else {
			next.MemoryMax = *u.MemoryMax
		}
	}
	for _, f := range u.Unset {
		if set[f] {
			problems = append(problems, "--"+f+" is both set and unset")
			continue
		}
		switch f {
		case DefaultAgent:
			next.Agent = ""
		case DefaultModel:
			next.Model = ""
		case DefaultSetup:
			next.Setup = ""
		case DefaultEgress:
			next.Egress = ""
		case DefaultProfile:
			next.Profile = ""
		case DefaultTerminal:
			next.Terminal = ""
		case DefaultMemoryMax:
			next.MemoryMax = 0
		case RotationEnabled, RotationContinue, RotationStrategy:
			// ApplyRotationUpdate
		default:
			problems = append(problems, "--unset "+f+": unknown field; use one of "+strings.Join(DefaultFields, ", "))
		}
	}
	if len(problems) > 0 {
		sort.Strings(problems)
		return cur, ops.New(ops.CategoryInvalidInput, "project defaults are invalid:\n  - "+strings.Join(problems, "\n  - "))
	}
	if len(set) == 0 && len(u.Unset) == 0 {
		return cur, ops.New(ops.CategoryInvalidInput, "nothing to change").
			WithRemediation("give at least one of --agent, --model, --setup, --profile, --terminal, --egress, --memory-max, --rotation, --auto-continue, --rotation-strategy or --unset FIELD")
	}
	return next, nil
}
