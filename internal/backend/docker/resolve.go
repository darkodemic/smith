package docker

import (
	"os/user"
	"strconv"

	"github.com/darkodemic/smith/internal/ops"
)

// ResolveEndpoint returns the rootless Docker endpoint and daemon UID for the
// configured runtime account. An explicit endpoint from configuration wins;
// otherwise the upstream rootless layout unix:///run/user/<uid>/docker.sock
// is used. The UID always comes from the account, never from the socket, so
// that a socket owned by someone else is refused by Probe.
func ResolveEndpoint(account, explicit string) (endpoint string, uid int, err error) {
	u, err := user.Lookup(account)
	if err != nil {
		return "", 0, ops.Wrap(ops.CategoryPrecondition, err, "runtime account "+account+" does not exist on this host").
			WithRemediation("run `smith install` to create the runtime account, or point runtime.account at the development account")
	}
	uid, err = strconv.Atoi(u.Uid)
	if err != nil {
		return "", 0, ops.Wrap(ops.CategoryInternal, err, "cannot parse uid of "+account)
	}
	if explicit != "" {
		return explicit, uid, nil
	}
	return "unix:///run/user/" + u.Uid + "/docker.sock", uid, nil
}
