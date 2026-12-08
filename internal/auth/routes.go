package auth

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/store"
)

// Protocols lists the route protocols a gateway profile may carry, one
// route each (ADR-0032 D1), in the order views show them.
var Protocols = []string{ProtocolAnthropicMessages, ProtocolOpenAIResponses}

// AgentForProtocol names the agent adapter a route protocol serves; "" for
// an unknown protocol.
func AgentForProtocol(protocol string) string {
	switch protocol {
	case ProtocolAnthropicMessages:
		return AgentClaude
	case ProtocolOpenAIResponses:
		return AgentCodex
	}
	return ""
}

// ProtocolForAgent is the route protocol an agent adapter speaks; "" for an
// adapter that takes no gateway route of its own (the test adapter).
func ProtocolForAgent(agent string) string {
	switch agent {
	case AgentClaude:
		return ProtocolAnthropicMessages
	case AgentCodex:
		return ProtocolOpenAIResponses
	}
	return ""
}

// KindForProtocol is the user-facing kind of a gateway route: what a profile
// with that single route shows as, and what a launch through it reports.
func KindForProtocol(protocol string) string {
	switch protocol {
	case ProtocolAnthropicMessages:
		return KindAnthropicGateway
	case ProtocolOpenAIResponses:
		return KindOpenAIGateway
	}
	return KindGateway
}

// ProtocolForKind is the protocol a typed kind implies: anthropic-gateway
// and openai-gateway name one, gateway names none and needs --protocol.
func ProtocolForKind(kind string) string {
	switch kind {
	case KindAnthropicGateway:
		return ProtocolAnthropicMessages
	case KindOpenAIGateway:
		return ProtocolOpenAIResponses
	}
	return ""
}

// IsGatewayKind reports whether a kind names a TypeAPIKey profile.
func IsGatewayKind(kind string) bool {
	return kind == KindGateway || kind == KindAnthropicGateway || kind == KindOpenAIGateway
}

// RequiredRolesFor lists the roles a route's model map must fill: Claude
// Code resolves four roles, Codex starts one model.
func RequiredRolesFor(protocol string) []string {
	if protocol == ProtocolOpenAIResponses {
		return []string{RolePrimary}
	}
	return RequiredModelRoles
}

// gatewayProtocol settles the protocol of a new route from the typed kind
// and an explicit --protocol.
func gatewayProtocol(kind, protocol string) (string, error) {
	implied := ProtocolForKind(kind)
	switch {
	case implied != "" && protocol != "" && implied != protocol:
		return "", ops.Newf(ops.CategoryInvalidInput, "--type %s implies the %s protocol, which --protocol %s contradicts", kind, implied, protocol)
	case implied != "":
		return implied, nil
	case protocol == "":
		return "", ops.Newf(ops.CategoryInvalidInput, "a gateway profile needs --protocol %s (Claude Code) or %s (Codex)", ProtocolAnthropicMessages, ProtocolOpenAIResponses).
			WithRemediation("or name the protocol through the type: --type anthropic-gateway, --type openai-gateway")
	case AgentForProtocol(protocol) == "":
		return "", ops.Newf(ops.CategoryInvalidInput, "unknown route protocol %q; use %s", protocol, strings.Join(Protocols, " or "))
	}
	return protocol, nil
}

// buildRoute validates a route specification for a protocol and returns the
// record to store, without its profile. The gateway host gets the same row
// a git-forge host gets: a gateway the proxy does not admit would fail in
// the sandbox at CONNECT, looking like a bad key.
func (s *Service) buildRoute(spec *GatewaySpec, protocol string, now time.Time) (*store.Route, error) {
	u, err := ValidateGatewayURL(spec.BaseURL, s.AllowInsecureGateway)
	if err != nil {
		return nil, err
	}
	if err := validateModels(spec.Models, protocol); err != nil {
		return nil, err
	}
	if spec.DisableExperimentalBetas && protocol != ProtocolAnthropicMessages {
		return nil, ops.Newf(ops.CategoryInvalidInput, "the experimental betas are Claude Code's; they apply to an %s route only", ProtocolAnthropicMessages)
	}
	if _, _, err := s.allowlistStatus(u.Hostname(), gatewayPort(u)); err != nil {
		return nil, err
	}
	return &store.Route{ID: s.newID(), Protocol: protocol, BaseURL: u.String(), Transport: u.Scheme,
		UpstreamDeclared: spec.UpstreamDeclared, TrustDomain: spec.TrustDomain, Models: spec.Models,
		DisableExperimentalBetas: spec.DisableExperimentalBetas, CreatedAt: now, UpdatedAt: now}, nil
}

// routesOf lists the routes of a gateway profile; other types have none.
func (s *Service) routesOf(ctx context.Context, p *store.AuthProfile) ([]*store.Route, error) {
	if p.Type != TypeAPIKey {
		return nil, nil
	}
	return s.store.RoutesOf(ctx, p.ID)
}

// AgentsOf lists the agents a profile serves: the agents of its routes for
// a gateway, else by type.
func (s *Service) AgentsOf(ctx context.Context, p *store.AuthProfile) ([]string, error) {
	routes, err := s.routesOf(ctx, p)
	if err != nil {
		return nil, err
	}
	return AgentsFor(p, routes), nil
}

// kindOf is the user-facing kind with the routes loaded (KindOfRoutes).
func (s *Service) kindOf(ctx context.Context, p *store.AuthProfile) string {
	routes, _ := s.routesOf(ctx, p)
	return KindOfRoutes(p, routes)
}

// routeForAgent picks the route of a gateway profile for an agent: the one
// of the agent's protocol. An adapter without a protocol of its own (a
// test adapter handed a real-typed credential through --agent) takes the
// profile's only route; a profile without a route for the agent cannot
// serve it, and the launch fails closed.
func (s *Service) routeForAgent(ctx context.Context, p *store.AuthProfile, agent string) (*store.Route, error) {
	routes, err := s.store.RoutesOf(ctx, p.ID)
	if err != nil {
		return nil, err
	}
	protocol := ProtocolForAgent(agent)
	for _, rt := range routes {
		if rt.Protocol == protocol {
			return rt, nil
		}
	}
	if protocol == "" && len(routes) == 1 {
		return routes[0], nil
	}
	if protocol == "" {
		return nil, ops.Newf(ops.CategoryPolicy, "auth profile %s has %d routes and %s speaks no protocol of its own", p.Alias, len(routes), agent).WithCode(CodeProviderUnsupp)
	}
	return nil, ops.Newf(ops.CategoryPolicy, "auth profile %s has no %s route, so it cannot serve %s", p.Alias, protocol, agent).WithCode(CodeProviderUnsupp).
		WithRemediation("add one with `smith auth route add " + p.Alias + " " + protocol + " --base-url URL --model primary=NAME`, or bind a profile that serves " + agent)
}

// Kind is the user-facing kind of the binding: the kind of the route the
// launch uses for a gateway profile, else the profile's type.
func (b *Binding) Kind() string {
	if b.Route != nil {
		return KindForProtocol(b.Route.Protocol)
	}
	return KindOf(b.Profile)
}

// gatewayProfile loads a live profile that may carry routes.
func (s *Service) gatewayProfile(ctx context.Context, alias string) (*store.AuthProfile, error) {
	p, err := s.ByAlias(ctx, alias)
	if err != nil {
		return nil, err
	}
	if p.Type != TypeAPIKey {
		return nil, ops.Newf(ops.CategoryInvalidInput, "auth profile %s is a %s profile; routes belong to gateway profiles", alias, KindOf(p)).
			WithRemediation("add a gateway profile with `smith auth add ALIAS --type gateway`")
	}
	return p, nil
}

// RouteAdd gives a gateway profile a route for one more protocol, so that
// the same key serves another agent (ADR-0032 D1). The agent of the new
// route gets the profile as its global default when it has none, as a
// new profile would.
func (s *Service) RouteAdd(ctx context.Context, alias, protocol string, spec *GatewaySpec) (*View, error) {
	p, err := s.gatewayProfile(ctx, alias)
	if err != nil {
		return nil, err
	}
	if AgentForProtocol(protocol) == "" {
		return nil, ops.Newf(ops.CategoryInvalidInput, "unknown route protocol %q; use %s", protocol, strings.Join(Protocols, " or "))
	}
	if spec == nil {
		return nil, ops.New(ops.CategoryInvalidInput, "a route needs --base-url and a model map")
	}
	if _, err := s.store.RouteOf(ctx, p.ID, protocol); err == nil {
		return nil, ops.Newf(ops.CategoryConflict, "auth profile %s already has a %s route", alias, protocol).
			WithRemediation("change it with `smith auth route set " + alias + " " + protocol + "`")
	}
	now := s.now()
	rt, err := s.buildRoute(spec, protocol, now)
	if err != nil {
		return nil, err
	}
	rt.ProfileID = p.ID
	if err := s.store.CreateRoute(ctx, rt); err != nil {
		return nil, err
	}
	notes, err := s.defaultAfterAdd(ctx, p, []string{AgentForProtocol(protocol)}, false)
	if err != nil {
		return nil, err
	}
	v, err := s.view(ctx, p)
	if err != nil {
		return nil, err
	}
	v.Notes = notes
	return v, nil
}

// RouteUpdate carries the fields `auth route set` may change; nil leaves
// the route's value.
type RouteUpdate struct {
	BaseURL                  *string
	UpstreamDeclared         *string
	Models                   map[string]string
	DisableExperimentalBetas *bool
}

// RouteSet changes a route. A new base URL, model map or upstream changes
// what the projects' grants approved, so the profile's metadata revision
// moves and every grant needs re-approval (ADR-0011, resolver); the
// experimental betas flag does not, as with `auth set`.
func (s *Service) RouteSet(ctx context.Context, alias, protocol string, upd RouteUpdate) (*View, error) {
	p, err := s.gatewayProfile(ctx, alias)
	if err != nil {
		return nil, err
	}
	rt, err := s.store.RouteOf(ctx, p.ID, protocol)
	if err != nil {
		if store.ErrNotFound(err) {
			return nil, ops.Newf(ops.CategoryNotFound, "auth profile %s has no %s route", alias, protocol).
				WithRemediation("add it with `smith auth route add " + alias + " " + protocol + " --base-url URL`")
		}
		return nil, err
	}
	if upd.BaseURL == nil && upd.UpstreamDeclared == nil && upd.Models == nil && upd.DisableExperimentalBetas == nil {
		return nil, ops.New(ops.CategoryInvalidInput, "nothing to change").WithRemediation("pass --base-url, --model ROLE=NAME, --upstream, or --disable-experimental-betas|--keep-experimental-betas")
	}
	spec := &GatewaySpec{BaseURL: rt.BaseURL, UpstreamDeclared: rt.UpstreamDeclared, TrustDomain: rt.TrustDomain, Models: rt.Models, DisableExperimentalBetas: rt.DisableExperimentalBetas}
	approved := false
	if upd.BaseURL != nil && *upd.BaseURL != spec.BaseURL {
		spec.BaseURL, approved = *upd.BaseURL, true
	}
	if upd.UpstreamDeclared != nil && *upd.UpstreamDeclared != spec.UpstreamDeclared {
		spec.UpstreamDeclared, approved = *upd.UpstreamDeclared, true
	}
	if upd.Models != nil {
		spec.Models, approved = upd.Models, true
	}
	if upd.DisableExperimentalBetas != nil {
		spec.DisableExperimentalBetas = *upd.DisableExperimentalBetas
	}
	now := s.now()
	next, err := s.buildRoute(spec, protocol, now)
	if err != nil {
		return nil, err
	}
	next.ID, next.ProfileID, next.CreatedAt = rt.ID, rt.ProfileID, rt.CreatedAt
	if err := s.store.UpdateRoute(ctx, next); err != nil {
		return nil, err
	}
	var notes []string
	if approved {
		p.MetadataRevision++
		p.UpdatedAt = now
		if err := s.store.UpdateAuthProfile(ctx, p); err != nil {
			return nil, err
		}
		notes = append(notes, fmt.Sprintf("%s: the %s route changed; every project granting the profile has to approve revision %d again with `smith project auth allow`", alias, protocol, p.MetadataRevision))
	}
	v, err := s.view(ctx, p)
	if err != nil {
		return nil, err
	}
	v.Notes = notes
	return v, nil
}

// RouteRemove takes a route off a gateway profile. The last route stays:
// a gateway without one serves nobody, and removing the profile is the
// command for that. The agent of the removed route loses the profile as
// its global default when it was one.
func (s *Service) RouteRemove(ctx context.Context, alias, protocol string) (*View, error) {
	p, err := s.gatewayProfile(ctx, alias)
	if err != nil {
		return nil, err
	}
	routes, err := s.store.RoutesOf(ctx, p.ID)
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(routes, func(rt *store.Route) bool { return rt.Protocol == protocol })
	if i < 0 {
		return nil, ops.Newf(ops.CategoryNotFound, "auth profile %s has no %s route", alias, protocol)
	}
	if len(routes) == 1 {
		return nil, ops.Newf(ops.CategoryInvalidInput, "the %s route is the only route of %s; a gateway without a route serves nobody", protocol, alias).
			WithRemediation("remove the profile with `smith auth remove " + alias + "`, or add another route first")
	}
	if err := s.store.DeleteRoute(ctx, routes[i].ID); err != nil {
		return nil, err
	}
	var notes []string
	agent := AgentForProtocol(protocol)
	if defaults, err := s.store.AuthDefaults(ctx); err == nil && defaults[agent] == p.ID {
		if err := s.store.ClearAuthDefault(ctx, agent); err != nil {
			return nil, err
		}
		notes = append(notes, fmt.Sprintf("%s: no longer the global default for %s; set another with `smith auth default set %s --profile ALIAS`", alias, agent, agent))
	}
	v, err := s.view(ctx, p)
	if err != nil {
		return nil, err
	}
	v.Notes = notes
	return v, nil
}
