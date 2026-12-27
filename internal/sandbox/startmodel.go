package sandbox

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/darkodemic/smith/internal/agent"
	"github.com/darkodemic/smith/internal/auth"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/store"
)

// StartModel is what a launch passed as the agent's start model and where
// it came from, recorded in the agent binding's launch config so that
// `smith inspect` shows what the conversation actually started with
// (T-0024).
type StartModel struct {
	// Model is the model the agent was started with: the policy's, or the
	// route's primary when the policy's was dropped.
	Model string `json:"start_model,omitempty"`
	// Source is ModelFromRequest, ModelFromProject, ModelFromConfig or
	// ModelFromProfile; empty for a sandbox created before the source was
	// recorded.
	Source string `json:"start_model_source,omitempty"`
	// Resolved is the gateway model a role name stands for, when the model
	// is a role of a gateway profile's map.
	Resolved string `json:"start_model_resolved,omitempty"`
	// Replaced is the policy's model that the route did not know, when the
	// launch dropped it for the route's primary.
	Replaced string `json:"start_model_replaced,omitempty"`
}

// record adds the start model to a launch config document and returns it.
func (m StartModel) record(doc map[string]any) map[string]any {
	if m.Model == "" {
		return doc
	}
	doc["start_model"] = m.Model
	for k, v := range map[string]string{"start_model_source": m.Source, "start_model_resolved": m.Resolved, "start_model_replaced": m.Replaced} {
		if v != "" {
			doc[k] = v
		}
	}
	return doc
}

// RecordedStartModel reads the start model of the last launch from a
// binding's launch config; zero when none was recorded.
func RecordedStartModel(binding *store.AgentBinding) StartModel {
	var m StartModel
	if binding == nil || len(binding.LaunchConfig) == 0 {
		return m
	}
	_ = json.Unmarshal(binding.LaunchConfig, &m)
	return m
}

// lenientModelSource says whether a model the route does not know is
// dropped rather than refused: the configuration's model is set for the
// official API, and a policy from before the source was recorded cannot be
// changed any more.
func lenientModelSource(source string) bool {
	return source == ModelFromConfig || source == ""
}

// routeStartModel settles the start model of a conversation that is about
// to start against the auth profile the launch resolved (spec.Auth). With a
// gateway profile the adapter decides whether the model passes, is dropped
// because the route's primary already carries it, or is refused because the
// route does not know it. A refused model that came from the configuration
// is dropped with a warning instead, and the agent starts with the route's
// primary. The caller runs it for every start, a fresh one and the restart
// of a conversation that was never saved alike, and for the resume of a
// conversation without an answered turn (spec.Unanswered), where a refused
// model is dropped whatever it came from: that agent was running, and a
// switch of its profile must not fail on it. Any other resumed conversation
// keeps its model and gets no --model.
func (s *Service) routeStartModel(sess *store.Sandbox, ad agent.Adapter, spec *agent.Spec, policy Policy) (StartModel, error) {
	start := StartModel{Model: policy.Model, Source: policy.ModelSource}
	model := spec.Options["model"]
	router, ok := ad.(agent.ModelRouter)
	if model == "" || !ok || spec.Auth == nil {
		return start, nil
	}
	routed, err := router.RouteModel(model, *spec.Auth)
	switch {
	case err != nil && (lenientModelSource(policy.ModelSource) || spec.Unanswered):
		delete(spec.Options, "model")
		primary := spec.Auth.Models[auth.RolePrimary]
		s.log.Warn("the start model is not in the route of the gateway profile; the agent starts with the route's primary model",
			"sandbox", sess.Name, "model", model, "profile", spec.Auth.ProfileAlias, "primary", primary)
		return StartModel{Model: primary, Source: ModelFromProfile, Replaced: model}, nil
	case err != nil:
		return start, describeModelRefusal(err, sess.Project, policy, spec.Auth.Models, true)
	case routed == "":
		// The primary role: ANTHROPIC_MODEL carries the map's primary.
		delete(spec.Options, "model")
		start.Resolved = spec.Auth.Models[auth.RolePrimary]
	default:
		spec.Options["model"] = routed
		if auth.IsModelRole(routed) {
			start.Resolved = spec.Auth.Models[routed]
		}
	}
	return start, nil
}

// refuseStartModelOutsideRoute refuses, at create, a start model from the
// request or the project that the gateway profile the sandbox would launch
// with does not know (T-0024), so the operator hears it now and not at the
// first prompt. It is best effort: the profile is resolved as the first
// launch would resolve it, and a resolution that fails, or a profile
// without a route, leaves the decision to the launch.
func (s *Service) refuseStartModelOutsideRoute(ctx context.Context, sandboxID, projectID string, req CreateRequest, policy Policy) error {
	if policy.Model == "" || lenientModelSource(policy.ModelSource) || s.auth == nil || s.projects == nil {
		return nil
	}
	ad, err := s.adapter(req.Adapter)
	if err != nil {
		return nil
	}
	router, ok := ad.(agent.ModelRouter)
	if !ok {
		return nil
	}
	binding, err := s.resolveBinding(ctx, &store.Sandbox{ID: sandboxID, Name: req.Name, Project: req.Project, ProjectID: projectID}, ad.Name(), "", false)
	if err != nil || binding == nil || binding.Route == nil {
		return nil
	}
	la := agent.LaunchAuth{ProfileAlias: binding.Profile.Alias, Kind: binding.Kind(), BaseURL: binding.Route.BaseURL, Models: binding.Route.Models}
	if _, err := router.RouteModel(policy.Model, la); err != nil {
		return describeModelRefusal(err, req.Project, policy, binding.Route.Models, false)
	}
	return nil
}

// describeModelRefusal gives a refused start model the remediation that
// fits where the model came from and when it was caught: the project's
// defaults are changed with `smith project set`, the request's with the
// flag; a sandbox that already exists keeps its model, so at the launch the
// way out is another profile or a new sandbox.
func describeModelRefusal(err error, project string, policy Policy, models map[string]string, atLaunch bool) error {
	e := ops.Coerce(err)
	values := strings.Join(auth.RouteModelValues(models), ", ")
	var fix string
	if policy.ModelSource == ModelFromProject {
		fix = fmt.Sprintf("set the project's default to a role name the profile maps, for example `smith project set %s --model opus`, or to one of the route's models: %s", project, values)
	} else {
		fix = "pass a role name the profile maps, for example `--model opus`, or one of the route's models: " + values
	}
	if atLaunch {
		fix = "the sandbox keeps the model it was created with: start it with a profile whose route knows the model (`--auth-profile ALIAS`), or create it again; " + fix
	}
	return e.WithRemediation(fix)
}
