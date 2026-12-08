package auth

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/store"
)

// GatewayModels is what a gateway answered to GET /v1/models with a key:
// the status, and on a 2xx the model ids the key may use.
type GatewayModels struct {
	Status  int
	Models  []string
	Elapsed time.Duration
}

// GatewayProber asks a gateway which models a key may use (T-0027). The key
// is the probe's alone: never logged, never in the result.
type GatewayProber interface {
	Models(ctx context.Context, baseURL, key string) (*GatewayModels, error)
}

// UpstreamBedrock is the declared upstream for which `smith auth add` turns
// the experimental betas off by default: Bedrock behind a gateway refuses
// the beta fields the gateway does not bridge ("Extra inputs are not
// permitted", LiteLLM in front of AWS Bedrock, 2026-10-24).
const UpstreamBedrock = "aws-bedrock"

// SetExperimentalBetas turns the experimental betas of a gateway route off
// or on (`smith auth set --disable-experimental-betas`,
// `--keep-experimental-betas`). The route changes, the profile's metadata
// revision does not: the flag changes what the agent sends, not whom the
// operator trusts, so the grants stand. Running agents see it at their
// next launch.
func (s *Service) SetExperimentalBetas(ctx context.Context, alias string, disable bool) (*View, error) {
	p, err := s.ByAlias(ctx, alias)
	if err != nil {
		return nil, err
	}
	if p.Type != TypeAPIKey {
		return nil, ops.Newf(ops.CategoryInvalidInput, "auth profile %s is a %s profile, not a gateway; the experimental betas are a gateway route's setting", alias, KindOf(p))
	}
	rt, err := s.store.RouteOf(ctx, p.ID, ProtocolAnthropicMessages)
	if err != nil {
		if store.ErrNotFound(err) {
			return nil, ops.Newf(ops.CategoryInvalidInput, "auth profile %s has no %s route; the experimental betas are Claude Code's", alias, ProtocolAnthropicMessages)
		}
		return nil, err
	}
	if rt.DisableExperimentalBetas != disable {
		rt.DisableExperimentalBetas = disable
		rt.UpdatedAt = s.now()
		if err := s.store.UpdateRoute(ctx, rt); err != nil {
			return nil, err
		}
	}
	return s.view(ctx, p)
}

// GatewayModels asks the gateway at baseURL which models key may use, for
// the model pick of `smith auth add` before a profile exists. A refusal by
// the gateway is an error that names the status, never the key.
func (s *Service) GatewayModels(ctx context.Context, baseURL, key string) ([]string, error) {
	if s.Gateway == nil {
		return nil, probeUnavailable()
	}
	if _, err := ValidateGatewayURL(baseURL, s.AllowInsecureGateway); err != nil {
		return nil, err
	}
	if strings.TrimSpace(key) == "" {
		return nil, ops.New(ops.CategoryInvalidInput, "a credential is required to ask the gateway for its models").WithCode(CodeSecretUnavailable)
	}
	res, err := s.Gateway.Models(ctx, baseURL, key)
	if err != nil {
		return nil, err
	}
	switch {
	case res.Status == 401:
		return nil, ops.New(ops.CategoryPolicy, "the gateway rejected the key (401)").WithCode(CodePolicyDenied).WithRemediation("check the key with the gateway's administrator")
	case res.Status == 403:
		return nil, ops.New(ops.CategoryPolicy, "the gateway knows the key but allows it no model list (403)").WithCode(CodePolicyDenied).WithRemediation("ask the gateway's administrator which models the key may use, or map the models by hand with --model")
	case res.Status < 200 || res.Status > 299:
		return nil, ops.Newf(ops.CategoryBackend, "the gateway answered %d to GET /v1/models", res.Status).WithCode(CodeGatewayUnreachable)
	}
	models := append([]string(nil), res.Models...)
	sort.Strings(models)
	return models, nil
}

func probeUnavailable() error {
	return ops.New(ops.CategoryPrecondition, "this smithd has no smith-egress, so it cannot reach the gateway").WithCode(CodeGatewayUnreachable).
		WithRemediation("the probe needs the installed daemon with the egress proxy; without it `smith auth check` stays local")
}

// Probe reaches each route of a gateway profile once, GET /v1/models with
// the profile's key through smithd's own egress token, and reports what the
// first prompt would meet (T-0027): whether the gateway answers
// (`reachable`), whether it takes the key (`credential`), whether every role
// of the map is a model the key may use (`models`), and whether the start
// models of the configuration and the granting projects are (`start-model`
// against the gateway's list, where the local row compares against the
// map). It is the only network call of `smith auth check`, made on
// --probe alone; a non-gateway profile has nothing to probe. With several
// routes the rows carry the protocol.
func (s *Service) Probe(ctx context.Context, alias string) ([]CheckResult, error) {
	p, err := s.ByAlias(ctx, alias)
	if err != nil {
		return nil, err
	}
	if p.Type != TypeAPIKey {
		return nil, ops.Newf(ops.CategoryInvalidInput, "auth profile %s is a %s profile; only a gateway route can be probed", alias, KindOf(p))
	}
	if s.Gateway == nil {
		return nil, probeUnavailable()
	}
	routes, err := s.store.RoutesOf(ctx, p.ID)
	if err != nil {
		return nil, err
	}
	if len(routes) == 0 {
		return nil, ops.Newf(ops.CategoryPrecondition, "auth profile %s has no route to probe", alias).WithCode(CodeProviderUnsupp)
	}
	secret, err := s.secrets.Resolve(ctx, p.SecretRef, p.SecretGeneration)
	if err != nil {
		return nil, ops.Wrap(ops.CategoryPrecondition, err, "credential of profile "+alias+" is not available").WithCode(CodeSecretUnavailable)
	}
	var out []CheckResult
	for _, rt := range routes {
		name := routeCheckName(routes, rt)
		add := func(check, status, detail string) {
			out = append(out, CheckResult{Check: name(check), Status: status, Detail: detail})
		}
		s.probeRoute(ctx, p, rt, string(secret.Bytes()), alias, add)
	}
	return out, nil
}

// probeRoute is the probe of one route; the rows go through add.
func (s *Service) probeRoute(ctx context.Context, p *store.AuthProfile, rt *store.Route, key, alias string, add func(check, status, detail string)) {
	res, err := s.Gateway.Models(ctx, rt.BaseURL, key)
	if err != nil {
		e := ops.Coerce(err)
		detail := e.Message
		if e.Remediation != "" {
			detail += "; " + e.Remediation
		}
		add("reachable", "FAIL", detail+" ("+CodeGatewayUnreachable+")")
		return
	}
	add("reachable", "PASS", fmt.Sprintf("GET /v1/models answered %d in %s", res.Status, res.Elapsed.Round(time.Millisecond)))
	switch {
	case res.Status == 401:
		add("credential", "FAIL", "the gateway rejected the key (401); import it again with `smith auth import "+alias+"` ("+CodePolicyDenied+")")
		return
	case res.Status == 403:
		add("credential", "FAIL", "the gateway knows the key but allows it no model list (403); ask the gateway's administrator what the key may use ("+CodePolicyDenied+")")
		return
	case res.Status < 200 || res.Status > 299:
		add("credential", "WARN", fmt.Sprintf("the gateway answered %d to the model list, which says nothing about the key", res.Status))
		return
	}
	add("credential", "PASS", "the gateway took the key")
	allowed := map[string]bool{}
	for _, m := range res.Models {
		allowed[m] = true
	}
	var missing []string
	for _, role := range RequiredRolesFor(rt.Protocol) {
		if m := rt.Models[role]; m != "" && !allowed[m] {
			missing = append(missing, role+"="+m)
		}
	}
	list := strings.Join(sortedModels(res.Models), ", ")
	if len(missing) > 0 {
		add("models", "WARN", fmt.Sprintf("the key may not use %s; the gateway lists: %s", strings.Join(missing, ", "), list))
	} else {
		add("models", "PASS", fmt.Sprintf("every role of the map is in the gateway's list of %d models", len(res.Models)))
	}
	starts, err := s.startModelsOf(ctx, p, []string{AgentForProtocol(rt.Protocol)})
	if err != nil {
		add("start-model", "WARN", "the projects granting the profile cannot be listed: "+err.Error())
		return
	}
	var problems []string
	for _, sm := range starts {
		resolved := launchModel(rt.Models, sm.Model)
		if !allowed[resolved] {
			problems = append(problems, fmt.Sprintf("%s starts with %s, which the key may not use", sm.Where, resolved))
		}
	}
	switch {
	case len(problems) > 0:
		add("start-model", "WARN", strings.Join(problems, "; ")+"; the gateway lists: "+list)
	case len(starts) == 0:
		add("start-model", "PASS", "no configured or project start model to compare; the route's primary "+rt.Models[RolePrimary]+" is in the gateway's list: "+fmt.Sprint(allowed[rt.Models[RolePrimary]]))
	default:
		add("start-model", "PASS", fmt.Sprintf("%d start model(s) of the configuration and the granting projects resolve to models the key may use", len(starts)))
	}
}

// launchModel is the model a launch through the route sends for a start
// model, the way RouteStartModel settles it (T-0024): a role name goes
// through the map, a model of the map goes as it is, and anything else is
// dropped for the route's primary (or refused at create, which the local
// start-model row says).
func launchModel(models map[string]string, model string) string {
	if m := models[model]; m != "" && IsModelRole(model) {
		return m
	}
	if _, err := RouteStartModel(models, model); err == nil && model != RolePrimary && model != "" {
		return model
	}
	return models[RolePrimary]
}

func sortedModels(in []string) []string {
	out := append([]string(nil), in...)
	sort.Strings(out)
	return out
}
