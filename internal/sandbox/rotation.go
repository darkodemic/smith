package sandbox

import (
	"context"

	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/store"
)

// RotationProject is the setting that drops a sandbox's own rotation
// setting, so its project's applies again.
const RotationProject = "project"

// RotationInfo is a sandbox's account rotation (ADR-0026 D8): whether it
// rotates and where that comes from, and what rotation last did, with the
// profiles by alias.
type RotationInfo struct {
	On bool `json:"on"`
	// Source is "sandbox" for the sandbox's own setting, else "project".
	Source string                 `json:"source"`
	State  *store.SandboxRotation `json:"state,omitempty"`
	// From, To and WaitingFor are the aliases of the state's profiles.
	From       string `json:"from,omitempty"`
	To         string `json:"to,omitempty"`
	WaitingFor string `json:"waiting_for,omitempty"`
}

func validRotationSetting(v string, allowProject bool) error {
	switch v {
	case "", store.RotationOn, store.RotationOff:
		return nil
	case RotationProject:
		if allowProject {
			return nil
		}
	}
	want := "on or off"
	if allowProject {
		want = "on, off or project"
	}
	return ops.Newf(ops.CategoryInvalidInput, "rotation %q: must be %s", v, want)
}

// SetRotation sets a sandbox's own account rotation: on or off over its
// project's, or project to follow the project again. It takes effect at
// the next round of rotation; nothing restarts now.
func (s *Service) SetRotation(ctx context.Context, name, setting string) (*SandboxInfo, error) {
	if setting == "" {
		return nil, ops.New(ops.CategoryInvalidInput, "rotation needs on, off or project")
	}
	if err := validRotationSetting(setting, true); err != nil {
		return nil, err
	}
	sess, err := s.sandboxByName(ctx, name)
	if err != nil {
		return nil, err
	}
	if sess.ProjectID == "" {
		return nil, ops.Newf(ops.CategoryPrecondition, "sandbox %s has no project, so it has no accounts to rotate across", sess.Name).
			WithRemediation("rotation moves an agent among the claude.ai logins its project may use; create the sandbox with --project")
	}
	state, err := s.store.GetSandboxRotation(ctx, sess.ID)
	if err != nil {
		return nil, err
	}
	if state == nil {
		state = &store.SandboxRotation{SandboxID: sess.ID}
	}
	state.Setting = setting
	if setting == RotationProject {
		state.Setting = ""
	}
	state.UpdatedAt = s.now()
	if err := s.store.PutSandboxRotation(ctx, state); err != nil {
		return nil, err
	}
	return s.info(ctx, sess)
}

// rotationInfo describes the rotation of a sandbox whose Claude agent has
// a project to rotate in; nil otherwise.
func (s *Service) rotationInfo(ctx context.Context, sess *store.Sandbox, b *store.AgentBinding) *RotationInfo {
	if sess.ProjectID == "" || b == nil || b.Adapter != "claude" {
		return nil
	}
	pr, err := s.store.GetProjectRotation(ctx, sess.ProjectID)
	if err != nil {
		return nil
	}
	ri := &RotationInfo{On: pr.Enabled, Source: "project"}
	state, err := s.store.GetSandboxRotation(ctx, sess.ID)
	if err != nil || state == nil {
		return ri
	}
	ri.State = state
	switch state.Setting {
	case store.RotationOn, store.RotationOff:
		ri.On, ri.Source = state.Setting == store.RotationOn, "sandbox"
	}
	alias := func(id string) string {
		if id == "" {
			return ""
		}
		if p, err := s.store.GetAuthProfile(ctx, id); err == nil {
			return p.Alias
		}
		return id
	}
	ri.From, ri.To, ri.WaitingFor = alias(state.FromProfile), alias(state.ToProfile), alias(state.WaitingFor)
	return ri
}
