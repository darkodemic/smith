package control

import (
	"os/user"
	"strconv"

	"github.com/darkodemic/smith/internal/ops"
)

// Cred is the kernel-reported identity of the peer process.
type Cred struct {
	UID uint32
	GID uint32
	PID int32
}

// Authorizer maps peer credentials to a principal or rejects them.
type Authorizer interface {
	Authorize(cred Cred) (Principal, error)
}

// GroupAuthorizer grants RoleOperator to members of the control group and
// RoleRemoteOperator to the remote operator account. Membership is resolved
// from the system user database for the peer UID, never from client input.
type GroupAuthorizer struct {
	// ControlGID is the smith-control group.
	ControlGID uint32
	// RemoteOperatorUID is the smith-operator account behind the SSH relay.
	// Zero disables the role.
	RemoteOperatorUID uint32
	RemoteEnabled     bool
	// ExtraOperatorUIDs are granted RoleOperator directly, for development
	// setups without the control group.
	ExtraOperatorUIDs []uint32
	// LookupGroups returns the group IDs of a UID. It defaults to os/user.
	LookupGroups func(uid uint32) ([]uint32, error)
}

// Authorize implements Authorizer.
func (a *GroupAuthorizer) Authorize(cred Cred) (Principal, error) {
	p := Principal{UID: cred.UID, GID: cred.GID, PID: cred.PID}
	if a.RemoteEnabled && cred.UID == a.RemoteOperatorUID {
		p.Role = RoleRemoteOperator
		return p, nil
	}
	for _, uid := range a.ExtraOperatorUIDs {
		if uid == cred.UID {
			p.Role = RoleOperator
			return p, nil
		}
	}
	if a.ControlGID != 0 && cred.GID == a.ControlGID {
		p.Role = RoleOperator
		return p, nil
	}
	lookup := a.LookupGroups
	if lookup == nil {
		lookup = lookupGroups
	}
	gids, err := lookup(cred.UID)
	if err != nil {
		return Principal{}, ops.Wrap(ops.CategoryUnauthorized, err, "peer identity could not be resolved").
			WithRemediation("the connecting account must exist on this host")
	}
	for _, gid := range gids {
		if a.ControlGID != 0 && gid == a.ControlGID {
			p.Role = RoleOperator
			return p, nil
		}
	}
	return Principal{}, ops.Newf(ops.CategoryUnauthorized, "uid %d is not allowed to use the control socket", cred.UID).
		WithRemediation("add the account to the smith-control group through `smith install`")
}

func lookupGroups(uid uint32) ([]uint32, error) {
	u, err := user.LookupId(strconv.FormatUint(uint64(uid), 10))
	if err != nil {
		return nil, err
	}
	ids, err := u.GroupIds()
	if err != nil {
		return nil, err
	}
	out := make([]uint32, 0, len(ids))
	for _, id := range ids {
		n, err := strconv.ParseUint(id, 10, 32)
		if err != nil {
			continue
		}
		out = append(out, uint32(n))
	}
	return out, nil
}
