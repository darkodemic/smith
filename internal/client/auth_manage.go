package client

import (
	"context"
	"encoding/json"
	"time"

	"github.com/darkodemic/smith/internal/controlapi"
	"github.com/darkodemic/smith/internal/gitident"
)

// The upkeep of an auth profile after it exists: a look at one, its
// checks, a new name, a new credential, its settings and the routes of a
// gateway. Every function is one call to the daemon; none keeps the
// credential it passes on.

// changeTimeout bounds a change of a profile: the daemon may write the new
// credential into running sandboxes before it answers.
const changeTimeout = time.Minute

// Routes a gateway profile can have, one per protocol (auth.Protocol...;
// the client does not link internal/auth, and a test holds these equal).
const (
	ProtocolAnthropicMessages = "anthropic-messages"
	ProtocolOpenAIResponses   = "openai-responses"
)

// RouteRoles lists the roles the model map of a route must fill, by its
// protocol; nil for a protocol the client does not know.
func RouteRoles(protocol string) []string {
	switch protocol {
	case ProtocolAnthropicMessages:
		return GatewayRoles(KindAnthropicGateway)
	case ProtocolOpenAIResponses:
		return GatewayRoles(KindOpenAIGateway)
	}
	return nil
}

// ProfileChange is what the daemon says after a change of a profile
// (controlapi.AuthMutationResult): the profile as it is now and what still
// runs as it was.
type ProfileChange struct {
	Profile AuthProfile `json:"profile"`
	// ActiveExecutions are the agents still running with the previous
	// credential or setting; only their number matters to a front end.
	ActiveExecutions []json.RawMessage `json:"active_executions,omitempty"`
	// RestagedSandboxes are the running sandboxes whose staged git
	// credential was rewritten after a change of a git-forge profile;
	// RestageErrors the ones where that failed, as "name: reason".
	RestagedSandboxes []string `json:"restaged_sandboxes,omitempty"`
	RestageErrors     []string `json:"restage_errors,omitempty"`
}

// ProfileCheck is one finding of a profile's checks (auth.CheckResult).
// Status is PASS, WARN or FAIL.
type ProfileCheck struct {
	Check  string `json:"check"`
	Status string `json:"status"`
	Detail string `json:"detail"`
}

// InspectProfile returns one profile.
func InspectProfile(ctx context.Context, s *Session, alias string) (*AuthProfile, error) {
	var out AuthProfile
	if err := s.Call(ctx, controlapi.MethodAuthInspect, controlapi.AuthAliasParams{Alias: alias}, &out, nil, readTimeout); err != nil {
		return nil, err
	}
	return &out, nil
}

// CheckProfile runs the checks of a profile on the workstation: metadata,
// the credential in the store, the shape of a route, the egress allowlist.
// With probe the daemon also asks a gateway route once for its model list
// with the profile's key, which is the only call that leaves the
// workstation.
func CheckProfile(ctx context.Context, s *Session, alias string, probe bool) ([]ProfileCheck, error) {
	var out []ProfileCheck
	err := s.Call(ctx, controlapi.MethodAuthCheck, controlapi.AuthCheckParams{Alias: alias, Probe: probe}, &out, nil, changeTimeout)
	return out, err
}

// RenameProfile gives a profile a new alias. Grants and bindings follow
// its stable id.
func RenameProfile(ctx context.Context, s *Session, alias, newAlias string) (*AuthProfile, error) {
	return profileAfter(ctx, s, controlapi.MethodAuthRename, controlapi.AuthRenameParams{Alias: alias, NewAlias: newAlias})
}

// ImportProfileSecret replaces the credential of a profile. Running agents
// keep the previous one until they are restarted. expires is the expiry of
// the new token of a git-forge profile, nil for every other kind. The
// secret is sent to the daemon and not kept.
func ImportProfileSecret(ctx context.Context, s *Session, alias, secret string, expires *time.Time) (*ProfileChange, error) {
	return changeProfile(ctx, s, controlapi.MethodAuthImport, controlapi.AuthImportParams{Alias: alias, Secret: secret, ExpiresAt: expires})
}

// SetProfileGitIdentity sets the commit identity of a git-forge profile, or
// removes it when id is nil.
func SetProfileGitIdentity(ctx context.Context, s *Session, alias string, id *gitident.Identity) (*ProfileChange, error) {
	params := controlapi.AuthSetParams{Alias: alias, ClearGitIdentity: id == nil}
	if id != nil {
		params.GitName, params.GitEmail = id.Name, id.Email
	}
	return changeProfile(ctx, s, controlapi.MethodAuthSet, params)
}

// SetProfileSigning makes or removes the commit signing key of a git-forge
// profile. The daemon makes the key and calls no forge: a new key is
// registered with a token in hand (RegisterForgeKey) or by hand.
func SetProfileSigning(ctx context.Context, s *Session, alias string, on bool) (*ProfileChange, error) {
	return changeProfile(ctx, s, controlapi.MethodAuthSet, controlapi.AuthSetParams{Alias: alias, Signing: &on})
}

// SetProfileRotation takes a login profile into or out of account
// rotation.
func SetProfileRotation(ctx context.Context, s *Session, alias string, on bool) (*ProfileChange, error) {
	return changeProfile(ctx, s, controlapi.MethodAuthSet, controlapi.AuthSetParams{Alias: alias, Rotation: &on})
}

// SetProfileBetas turns the experimental betas of Claude Code off (true)
// or on (false) for the Anthropic route of a gateway profile.
func SetProfileBetas(ctx context.Context, s *Session, alias string, disable bool) (*ProfileChange, error) {
	return changeProfile(ctx, s, controlapi.MethodAuthSet, controlapi.AuthSetParams{Alias: alias, DisableExperimentalBetas: &disable})
}

// ProfileRoute describes a route to add to a gateway profile, or the
// fields of one to change: a nil field of a change leaves the route's
// value, and an empty model map leaves the map.
type ProfileRoute struct {
	Protocol string
	BaseURL  *string
	// Upstream is what the gateway's administrator says is behind it; an
	// empty string clears the declaration.
	Upstream                 *string
	Models                   map[string]string
	DisableExperimentalBetas *bool
}

func (r ProfileRoute) params(alias string) controlapi.AuthRouteParams {
	return controlapi.AuthRouteParams{Alias: alias, Protocol: r.Protocol, BaseURL: r.BaseURL, Upstream: r.Upstream, Models: r.Models,
		DisableExperimentalBetas: r.DisableExperimentalBetas}
}

// AddProfileRoute gives a gateway profile a route for one more protocol,
// so that the same key serves another agent.
func AddProfileRoute(ctx context.Context, s *Session, alias string, r ProfileRoute) (*AuthProfile, error) {
	return profileAfter(ctx, s, controlapi.MethodAuthRouteAdd, r.params(alias))
}

// SetProfileRoute changes a route of a gateway profile: where its key is
// sent, which models the roles name, whether the experimental betas of
// Claude Code are sent.
func SetProfileRoute(ctx context.Context, s *Session, alias string, r ProfileRoute) (*AuthProfile, error) {
	return profileAfter(ctx, s, controlapi.MethodAuthRouteSet, r.params(alias))
}

// RemoveProfileRoute takes a route away from a gateway profile.
func RemoveProfileRoute(ctx context.Context, s *Session, alias, protocol string) (*AuthProfile, error) {
	return profileAfter(ctx, s, controlapi.MethodAuthRouteRemove, controlapi.AuthRouteParams{Alias: alias, Protocol: protocol})
}

// profileAfter is a change whose answer is the profile itself.
func profileAfter(ctx context.Context, s *Session, method string, params any) (*AuthProfile, error) {
	var out AuthProfile
	if err := s.Call(ctx, method, params, &out, nil, changeTimeout); err != nil {
		return nil, err
	}
	return &out, nil
}

// changeProfile is a change whose answer also says what still runs as
// before (controlapi.AuthMutationResult).
func changeProfile(ctx context.Context, s *Session, method string, params any) (*ProfileChange, error) {
	var out ProfileChange
	if err := s.Call(ctx, method, params, &out, nil, changeTimeout); err != nil {
		return nil, err
	}
	return &out, nil
}
