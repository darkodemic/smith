package daemon

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/darkodemic/smith/internal/agentsetup"
	"github.com/darkodemic/smith/internal/control"
	"github.com/darkodemic/smith/internal/controlapi"
	"github.com/darkodemic/smith/internal/mcpoauth"
	"github.com/darkodemic/smith/internal/ops"
)

// registerSetupMethods wires agent setups (ADR-0025). Both operator roles
// publish and read setups; the owner of a setup is the account behind the
// control channel, and only the owner replaces or removes it. Blob pieces
// carry the operator's files and are never logged.
func (d *Daemon) registerSetupMethods() {
	both := control.WithRoles(control.RoleOperator, control.RoleRemoteOperator)
	publish := func(call *control.Call) (agentsetup.PublishRequest, error) {
		var p controlapi.SetupPublishParams
		if err := call.Params(&p); err != nil {
			return agentsetup.PublishRequest{}, err
		}
		var rev agentsetup.Revision
		if err := json.Unmarshal(p.Revision, &rev); err != nil {
			return agentsetup.PublishRequest{}, ops.Wrap(ops.CategoryInvalidInput, err, "setup revision does not decode")
		}
		return agentsetup.PublishRequest{Owner: ownerOf(call), Origin: p.Origin, Mode: p.Mode, Revision: rev}, nil
	}
	d.server.Handle(controlapi.MethodSetupPublishBegin, func(ctx context.Context, call *control.Call) (any, error) {
		req, err := publish(call)
		if err != nil {
			return nil, err
		}
		return d.setups.Begin(ctx, req)
	}, both)
	d.server.Handle(controlapi.MethodSetupBlobPut, func(ctx context.Context, call *control.Call) (any, error) {
		var p controlapi.SetupBlobParams
		if err := call.Params(&p); err != nil {
			return nil, err
		}
		pieces := make([]agentsetup.BlobPiece, 0, len(p.Pieces))
		for _, x := range p.Pieces {
			pieces = append(pieces, agentsetup.BlobPiece{SHA256: x.SHA256, Size: x.Size, Offset: x.Offset, Data: x.Data})
		}
		return d.setups.PutBlobs(pieces)
	}, both, control.Sensitive())
	d.server.Handle(controlapi.MethodSetupPublishCommit, func(ctx context.Context, call *control.Call) (any, error) {
		req, err := publish(call)
		if err != nil {
			return nil, err
		}
		res, err := d.setups.Commit(ctx, req)
		if err == nil && len(res.Unread) > 0 {
			d.warnUnreadRevisions(res.Unread)
		}
		return res, err
	}, both)
	d.server.Handle(controlapi.MethodSetupList, func(ctx context.Context, call *control.Call) (any, error) {
		return d.setups.List(ctx)
	}, both)
	d.server.Handle(controlapi.MethodSetupShow, func(ctx context.Context, call *control.Call) (any, error) {
		var p controlapi.SetupShowParams
		if err := call.Params(&p); err != nil {
			return nil, err
		}
		return d.setups.Show(ctx, p.Name, p.Files)
	}, both)
	d.server.Handle(controlapi.MethodSetupDefaultSet, func(ctx context.Context, call *control.Call) (any, error) {
		var p controlapi.SetupDefaultParams
		if err := call.Params(&p); err != nil {
			return nil, err
		}
		name, err := d.setups.SetDefault(ctx, p.Name)
		return map[string]string{"default": name}, err
	}, both)
	d.server.Handle(controlapi.MethodSetupRemove, func(ctx context.Context, call *control.Call) (any, error) {
		var p controlapi.SetupRemoveParams
		if err := call.Params(&p); err != nil {
			return nil, err
		}
		res, err := d.setups.Remove(ctx, ownerOf(call), p.Name, p.Force)
		if err == nil && len(res.Unread) > 0 {
			d.logger.Warn("setup removed with unreadable revisions; the values of secrets only they declared may stay in the secret store",
				"setup", p.Name, "revisions", res.Unread)
		}
		if err == nil && len(res.UnreadElsewhere) > 0 {
			d.warnUnreadRevisions(res.UnreadElsewhere)
		}
		return res, err
	}, both)
	d.server.Handle(controlapi.MethodSetupSecretSet, func(ctx context.Context, call *control.Call) (any, error) {
		var p controlapi.SetupSecretParams
		if err := call.Params(&p); err != nil {
			return nil, err
		}
		return d.setups.SetSecret(ctx, ownerOf(call), p.Setup, p.Name, []byte(p.Value))
	}, both, control.Sensitive())
	d.server.Handle(controlapi.MethodSetupSecretList, func(ctx context.Context, call *control.Call) (any, error) {
		var p controlapi.SetupSecretParams
		if err := call.Params(&p); err != nil {
			return nil, err
		}
		return d.setups.Secrets(ctx, p.Setup)
	}, both)
	d.server.Handle(controlapi.MethodSetupSecretRemove, func(ctx context.Context, call *control.Call) (any, error) {
		var p controlapi.SetupSecretParams
		if err := call.Params(&p); err != nil {
			return nil, err
		}
		return map[string]string{"removed": p.Name}, d.setups.RemoveSecret(ctx, ownerOf(call), p.Setup, p.Name)
	}, both)
	d.server.Handle(controlapi.MethodSetupOAuthPut, func(ctx context.Context, call *control.Call) (any, error) {
		var p controlapi.SetupOAuthParams
		if err := call.Params(&p); err != nil {
			return nil, err
		}
		return d.setups.PutGrant(ctx, ownerOf(call), agentsetup.GrantInput{Setup: p.Setup, Server: p.Server, URL: p.URL,
			Resource: p.Resource, Issuer: p.Issuer, TokenEndpoint: p.TokenEndpoint, ClientID: p.ClientID, AuthMethod: p.AuthMethod,
			Scope: p.Scope, ClientSecret: p.ClientSecret,
			Tokens: mcpoauth.Tokens{AccessToken: p.AccessToken, RefreshToken: p.RefreshToken, ExpiresAt: p.ExpiresAt, Scope: p.Scope}})
	}, both, control.Sensitive())
	d.server.Handle(controlapi.MethodSetupOAuthList, func(ctx context.Context, call *control.Call) (any, error) {
		var p controlapi.SetupOAuthParams
		if err := call.Params(&p); err != nil {
			return nil, err
		}
		return d.setups.Grants(ctx, p.Setup)
	}, both)
	d.server.Handle(controlapi.MethodSetupOAuthRemove, func(ctx context.Context, call *control.Call) (any, error) {
		var p controlapi.SetupOAuthParams
		if err := call.Params(&p); err != nil {
			return nil, err
		}
		return map[string]string{"removed": p.Server}, d.setups.RemoveGrant(ctx, ownerOf(call), p.Setup, p.Server)
	}, both)
	d.server.Handle(controlapi.MethodSetupBind, func(ctx context.Context, call *control.Call) (any, error) {
		var p controlapi.SetupBindParams
		if err := call.Params(&p); err != nil {
			return nil, err
		}
		return d.service.BindSetup(ctx, p.Sandbox, p.Setup)
	}, both)
}

// ownerOf is the owner principal of agent setups: the account behind the
// control channel, never a client-supplied name.
// warnUnreadRevisions logs the revisions a sweep could not read; unused
// setup content stays on the host while they exist.
func (d *Daemon) warnUnreadRevisions(unread []agentsetup.UnreadRevision) {
	for _, u := range unread {
		d.logger.Warn("setup revision could not be read; unused setup content is kept until it is gone",
			"setup", u.Setup, "revision", u.Revision)
	}
}

func ownerOf(call *control.Call) string {
	return fmt.Sprintf("uid=%d", call.Principal.UID)
}
