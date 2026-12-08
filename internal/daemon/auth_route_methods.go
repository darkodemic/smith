package daemon

import (
	"context"

	"github.com/darkodemic/smith/internal/auth"
	"github.com/darkodemic/smith/internal/control"
	"github.com/darkodemic/smith/internal/controlapi"
)

// registerAuthRouteMethods wires the routes of a gateway profile (ADR-0032
// D1): one route per protocol, added, changed and removed by alias and
// protocol. None of them carries a secret.
func (d *Daemon) registerAuthRouteMethods() {
	both := control.WithRoles(control.RoleOperator, control.RoleRemoteOperator)
	d.server.Handle(controlapi.MethodAuthRouteAdd, func(ctx context.Context, call *control.Call) (any, error) {
		var p controlapi.AuthRouteParams
		if err := call.Params(&p); err != nil {
			return nil, err
		}
		spec := &auth.GatewaySpec{Models: p.Models}
		if p.BaseURL != nil {
			spec.BaseURL = *p.BaseURL
		}
		if p.Upstream != nil {
			spec.UpstreamDeclared = *p.Upstream
		}
		if p.DisableExperimentalBetas != nil {
			spec.DisableExperimentalBetas = *p.DisableExperimentalBetas
		}
		return d.auth.RouteAdd(ctx, p.Alias, p.Protocol, spec)
	}, both)
	d.server.Handle(controlapi.MethodAuthRouteSet, func(ctx context.Context, call *control.Call) (any, error) {
		var p controlapi.AuthRouteParams
		if err := call.Params(&p); err != nil {
			return nil, err
		}
		return d.auth.RouteSet(ctx, p.Alias, p.Protocol, auth.RouteUpdate{BaseURL: p.BaseURL, UpstreamDeclared: p.Upstream, Models: p.Models, DisableExperimentalBetas: p.DisableExperimentalBetas})
	}, both)
	d.server.Handle(controlapi.MethodAuthRouteRemove, func(ctx context.Context, call *control.Call) (any, error) {
		var p controlapi.AuthRouteParams
		if err := call.Params(&p); err != nil {
			return nil, err
		}
		return d.auth.RouteRemove(ctx, p.Alias, p.Protocol)
	}, both)
}
