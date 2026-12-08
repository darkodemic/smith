//go:build unix

package services

import (
	"context"
	"sync"

	"github.com/darkodemic/smith/internal/client"
	"github.com/darkodemic/smith/internal/client/machines"
	"github.com/darkodemic/smith/internal/localrepo"
	"github.com/darkodemic/smith/internal/ops"
)

// syncsMachines reports whether a lifecycle method changes whether a
// sandbox runs, which is what its machine in the operator's terminal
// clients follows.
func syncsMachines(method string) bool { return machines.Syncs(method) }

var syncMu sync.Mutex

// machineClients finds the local herdr and hc; tests replace it, so that
// no test reaches the clients of the person running it.
var machineClients = func(remote string) machines.Env { return machines.Env{Remote: remote} }

// syncMachines brings the saved machines of the operator's herdr and hc in
// step with the sandboxes after an action (ADR-0028 D4, ADR-0038 D8), as
// the CLI does after the same command, and returns what the person should
// read about it. Like there it never fails the action, and a sync that
// cannot run at all (no client on this device, no Include in ~/.ssh/config,
// the device's switch off) says nothing: that is a state of the device, not
// news about this action.
func syncMachines(ctx context.Context, s *client.Session, remote string) []string {
	if !machines.On() {
		return nil
	}
	// One sync at a time: the record of the machines Smith added is read
	// and written without a lock of its own, and two actions that end
	// together would each write what they saw.
	syncMu.Lock()
	defer syncMu.Unlock()
	rep, err := machineClients(remote).Sync(ctx, s.Scoped("machines"), nil, machines.AutoAddTimeout)
	if err != nil {
		return nil
	}
	var notes []string
	for _, act := range rep.Applied {
		notes = append(notes, machines.ActionText(act))
	}
	for _, f := range rep.Failed {
		notes = append(notes, "Herdr: could not "+string(f.Kind)+" "+f.Label+": "+f.Error+"; `smith herdr sync` tries again")
	}
	if c := rep.Core; c != nil {
		for _, act := range c.Applied {
			notes = append(notes, machines.CoreActionText(act))
		}
		for _, f := range c.Failed {
			notes = append(notes, "hc: could not "+string(f.Kind)+" "+f.Name+": "+f.Error+"; `smith herdr sync` tries again")
		}
	}
	return notes
}

// refuseLocalWork refuses an action on a sandbox that `smith up` created
// from a folder of this device. Before a stop the CLI compares such a
// sandbox with the folder and records what never came back, and a purge is
// held back while work is unfetched (ADR-0019 D4). This application does
// not carry that flow, so it sends the person to the command that does,
// rather than stop or delete without the check.
//
// The record is found by the sandbox's id or by its name. When the record
// file cannot be read, strict decides: a purge is refused, because nothing
// can say that no work would be lost, as the CLI refuses it; a stop goes
// ahead, as it does there.
func refuseLocalWork(sandboxID, name string, strict bool, verb, command string) error {
	st, err := localrepo.LoadState(localrepo.DefaultStatePath())
	if err != nil {
		if !strict {
			return nil
		}
		return ops.Wrap(ops.CategoryPrecondition, err, "the record of sandboxes made from local folders cannot be read, so nothing says whether "+name+" holds work that never came back").
			WithRemediation("fix or remove " + localrepo.DefaultStatePath() + ", or run `" + command + "`, which explains what it finds")
	}
	found := sandboxID != "" && st.Sandboxes[sandboxID] != nil
	for _, r := range st.Sandboxes {
		found = found || (r != nil && r.Sandbox == name)
	}
	if !found {
		return nil
	}
	return ops.New(ops.CategoryPrecondition, name+" was created from a folder on this device, and the check for work that never came back runs in the command line").
		WithRemediation("run `" + command + "` to " + verb + " it; `smith fetch " + name + "` brings its work back first")
}

// localRecord returns where this device made a sandbox from: the
// checkouts and the folders without git of its record. The record is the
// one of the sandbox's id, as the `smith fetch` command finds it; a
// sandbox that only has the name of a recorded one is another sandbox.
func localRecord(sandboxID string) (checkouts, folders []string, ok bool) {
	st, err := localrepo.LoadState(localrepo.DefaultStatePath())
	if err != nil || sandboxID == "" {
		return nil, nil, false
	}
	r := st.Sandboxes[sandboxID]
	if r == nil {
		return nil, nil, false
	}
	for _, repo := range r.Repos {
		checkouts = append(checkouts, repo.Dir)
	}
	for _, f := range r.Folders {
		folders = append(folders, f.Dir)
	}
	return checkouts, folders, true
}

// syncRemote refreshes this device's view of one workstation and brings
// the operator's terminal clients in step with it.
func syncRemote(ctx context.Context, s *client.Session, name string) (RemoteSyncResult, error) {
	res, pinned, err := machines.SyncRemote(ctx, s, name)
	if err != nil {
		return RemoteSyncResult{}, err
	}
	out := RemoteSyncResult{Name: name, ConfigFile: res.ConfigFile, KnownHosts: res.KnownHosts, Aliases: append([]string{}, res.Aliases...), Pinned: pinned, Notes: []string{}}
	if !machines.IncludesManagedConfig(res.ConfigFile) {
		out.Notes = append(out.Notes, "to use the aliases with plain ssh and an editor, add this line to ~/.ssh/config once: Include "+res.ConfigFile)
	}
	out.Notes = append(out.Notes, syncMachines(ctx, s, name)...)
	return out, nil
}
