package client

import (
	"sort"

	"github.com/darkodemic/smith/internal/access"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/remote"
)

// DefaultOperatorIdentity is the private key a device uses for the control
// channel of a workstation when the registration names none. It is kept
// apart from the device's access key to sandboxes.
const DefaultOperatorIdentity = "~/.ssh/id_ed25519_smith_admin"

// RemoteEntry is one workstation registered on this device (ADR-0033).
type RemoteEntry struct {
	Name string
	remote.Remote
	// Current is true for the remote this device runs against when nothing
	// in the invocation names another (`smith remote use`).
	Current bool
}

// ListRemotes returns the workstations registered on this device, by name.
// The registry is a file of this device; nothing is asked of a daemon.
func ListRemotes() ([]RemoteEntry, error) {
	reg, err := remote.Load(RemotesPath())
	if err != nil {
		return nil, err
	}
	out := make([]RemoteEntry, 0, len(reg.Remotes))
	for name, r := range reg.Remotes {
		out = append(out, RemoteEntry{Name: name, Remote: r, Current: name == reg.Current})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// AddRemote registers a workstation on this device and returns the entry
// as saved, with the defaults filled in. Nothing is sent to the host.
func AddRemote(name string, r remote.Remote) (remote.Remote, error) {
	if r.GatewayHost == "" {
		return remote.Remote{}, ops.New(ops.CategoryInvalidInput, "a remote needs a gateway: the host name or address this device uses to reach the workstation")
	}
	if r.OperatorIdentity == "" {
		r.OperatorIdentity = DefaultOperatorIdentity
	}
	if r.KnownHostsFile == "" {
		r.KnownHostsFile = remote.DefaultKnownHostsFile
	}
	reg, err := remote.Load(RemotesPath())
	if err != nil {
		return remote.Remote{}, err
	}
	if err := reg.Add(name, r); err != nil {
		return remote.Remote{}, err
	}
	if err := reg.Save(RemotesPath()); err != nil {
		return remote.Remote{}, err
	}
	return reg.Remotes[name], nil
}

// RemoveRemote forgets a registered workstation and reports whether it was
// the device's current remote. Nothing is sent to the host, and the
// managed ssh_config stays as the last sync wrote it.
func RemoveRemote(name string) (wasCurrent bool, err error) {
	reg, err := remote.Load(RemotesPath())
	if err != nil {
		return false, err
	}
	if wasCurrent, err = reg.Remove(name); err != nil {
		return false, err
	}
	return wasCurrent, reg.Save(RemotesPath())
}

// UseRemote makes a registered workstation the device's current remote, or
// with remote.LocalName leaves the remote mode, and returns the previous
// one. SMITH_REMOTE, when set in the environment of a process, still wins
// over this choice for that process (remote.Resolve).
func UseRemote(name string) (previous string, err error) {
	reg, err := remote.Load(RemotesPath())
	if err != nil {
		return "", err
	}
	if previous, err = reg.Use(name); err != nil {
		return "", err
	}
	return previous, reg.Save(RemotesPath())
}

// PinHostUUID records the workstation identity in the registry on the first
// sync and refuses to sync aliases from a different workstation later: a
// host answering under a known name with another identity must be looked at
// before any SSH aliases or host keys are rewritten. It reports whether
// this call recorded the pin.
func PinHostUUID(path, name, hostUUID string) (bool, error) {
	reg, err := remote.Load(path)
	if err != nil {
		return false, err
	}
	r, err := reg.Get(name)
	if err != nil {
		return false, err
	}
	switch {
	case hostUUID == "" && r.HostUUID == "":
		// A daemon that reports no identity: nothing to pin, nothing to
		// compare with.
		return false, nil
	case hostUUID == "":
		// A pinned remote that answers without an identity is not the
		// workstation the pin was taken from, or no longer says so; either
		// way the comparison this pin exists for cannot be made.
		return false, ops.Newf(ops.CategoryPrecondition, "remote %s is pinned to workstation %s but the answer names no workstation", name, r.HostUUID).
			WithRemediation("verify the gateway out of band before anything is synced from it")
	case !access.ValidUUID(hostUUID):
		// Saved as it is, the registry would be refused at its next load,
		// and with it every command of this device.
		return false, ops.Newf(ops.CategoryBackend, "remote %s reports %q as its workstation identity, which is not one", name, hostUUID).
			WithRemediation("verify the gateway out of band; nothing was recorded")
	case r.HostUUID == hostUUID:
		return false, nil
	case r.HostUUID != "":
		return false, ops.Newf(ops.CategoryPrecondition, "remote %s is pinned to workstation %s but %s answered", name, r.HostUUID, hostUUID).
			WithRemediation("verify the gateway out of band; if the workstation was reinstalled, run `smith remote remove " + name + "` and register it with `smith remote add` again")
	}
	r.HostUUID = hostUUID
	reg.Remotes[name] = r
	if err := reg.Save(path); err != nil {
		return false, err
	}
	return true, nil
}
