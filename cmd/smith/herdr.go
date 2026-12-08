package main

import (
	"context"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/darkodemic/smith/internal/client/machines"
	"github.com/darkodemic/smith/internal/cliout"
	"github.com/darkodemic/smith/internal/cliout/ui"
	"github.com/darkodemic/smith/internal/doctor"
	"github.com/darkodemic/smith/internal/hcmachines"
	"github.com/darkodemic/smith/internal/herdrmachines"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/remote"
	"github.com/darkodemic/smith/internal/sandbox"
	"github.com/darkodemic/smith/internal/setup"
)

// Herdr saved machines (ADR-0028). The client keeps the operator's Herdr
// catalog in step with the daemon's sandboxes: after every command that
// changes sandboxes on this device, and on `smith herdr sync`. smithd never
// does, because the catalog belongs to the operator's account on the device
// where their Herdr runs.
//
// The same sync keeps the herdr-core sandboxes as machines of the
// operator's hc (ADR-0038 D8, herdrcore_machines.go); one switch covers
// both clients.

// herdrRecordPath is the path of the record of the machines Smith added on
// this device.
func herdrRecordPath() string { return machines.RecordPath() }

func loadHerdrRecord(profiles []herdrmachines.Profile) (rec *herdrmachines.Record, path string, adopted []herdrmachines.Profile, err error) {
	return machines.LoadRecord(profiles)
}

func saveHerdrRecord(rec *herdrmachines.Record, path string) error {
	return machines.SaveRecord(rec, path)
}

// autoAddTimeout bounds all adds of the sync that follows another command
// together (see machines.AutoAddTimeout). A variable only so that tests can
// shorten it.
var autoAddTimeout = machines.AutoAddTimeout

// herdrAddTimedOut marks the failure of an add that ran out of time, the
// one an SSH agent waiting for an approval causes.
const herdrAddTimedOut = machines.AddTimedOut

// herdrMachinesCLI finds the local herdr that the sync drives, and its
// version; ok is false without one. Tests replace it, so that no test
// reaches the operator's own Herdr.
var herdrMachinesCLI = machines.LocalHerdr

// machinesEnv is what the machine sync of the client core needs from this
// invocation: the remote in effect and the finders of the local clients,
// which are package variables here so that tests replace them.
func (a *app) machinesEnv() machines.Env {
	return machines.Env{Remote: a.remote, Herdr: func() (herdrmachines.CLI, string, bool) { return herdrMachinesCLI() },
		HC: func() (hcmachines.CLI, string, bool) { return herdrCoreCLI() }}
}

// localMachinesEnv is machinesEnv for the code that only touches the local
// clients and their records, without a daemon.
func localMachinesEnv() machines.Env {
	return machines.Env{Herdr: func() (herdrmachines.CLI, string, bool) { return herdrMachinesCLI() },
		HC: func() (hcmachines.CLI, string, bool) { return herdrCoreCLI() }}
}

func herdrSwitchPath() (string, error) { return machines.SwitchPath() }

// herdrSyncOn reports this device's choice. A missing or unreadable switch
// file means on.
func herdrSyncOn() bool { return machines.On() }

func setHerdrSync(on bool) error { return machines.SetOn(on) }

// herdrLocal finds the operator's herdr and its saved machines. It refuses
// root, whose Herdr is not the operator's.
func herdrLocal(ctx context.Context) (herdrmachines.CLI, string, []herdrmachines.Profile, error) {
	return localMachinesEnv().HerdrLocal(ctx)
}

// requireHerdrInclude checks that Herdr can resolve the sandbox aliases:
// it reads ~/.ssh/config itself, which must include the managed file.
func requireHerdrInclude() error { return machines.RequireInclude() }

// The report of a sync is the client core's; the name the rendering below
// and the tests use stays.
type herdrSyncReport = machines.Report

// syncHerdrMachines brings the machines of the operator's clients in step
// with the daemon's sandboxes and reports what it did (machines.Env.Sync,
// which has the rules). A nil cl connects.
func (a *app) syncHerdrMachines(ctx context.Context, cl *client, written *exportFlags, addTimeout time.Duration) (*herdrSyncReport, error) {
	var w *machines.ExportFlags
	if written != nil {
		f := written.core()
		w = &f
	}
	// The local half first: its refusals (no client, root, no Include) come
	// before the daemon is asked anything.
	pending, err := a.machinesEnv().Prepare(ctx, w, addTimeout)
	if err != nil {
		return nil, err
	}
	if cl == nil {
		if cl, err = a.connect(ctx); err != nil {
			return nil, err
		}
		defer cl.close()
	}
	return pending.Run(ctx, cl.Session)
}

// herdrComponentLabel is the image label with the Herdr version the image
// was built with (images/interactive/Dockerfile); a container carries the
// labels of its image.
const herdrComponentLabel = machines.HerdrComponentLabel

// herdrVersionOf is the Herdr version of a sandbox's server from an
// inspect, "" when it is not known (see machines.HerdrVersion).
func herdrVersionOf(info *sandbox.SandboxInfo) string {
	var labels map[string]string
	if info.Runtime != nil {
		labels = info.Runtime.Labels
	}
	terminal := ""
	if info.Terminal != nil {
		terminal = info.Terminal.Version
	}
	return machines.HerdrVersion(labels, info.Runtime != nil, info.Terminal != nil, terminal)
}

// herdrSyncs reports whether a lifecycle method changes whether a sandbox
// runs, which is what its Herdr machine follows; the agent's own stop and
// resume do not.
func herdrSyncs(method string) bool { return machines.Syncs(method) }

// syncHerdr runs the sync after a command changed sandboxes (ADR-0028 D4).
// It never fails the command: a sync that cannot run says why only with
// -v, and a change that fails is a note. A nil cl connects; written is the
// export choice of a command that has just written the managed ssh_config.
func (a *app) syncHerdr(ctx context.Context, cl *client, written *exportFlags) {
	if !herdrSyncOn() {
		return
	}
	rep, err := a.syncHerdrMachines(ctx, cl, written, autoAddTimeout)
	if err != nil {
		a.out().Verbosef("Herdr machines not synced: %s", ops.Coerce(err).Message)
		return
	}
	a.reportHerdrSync(rep, false)
}

// reportHerdrSync prints one step per change and a note per failure, for
// both clients. A skipped sandbox and a half that did not run are notes
// when the operator asked for the sync, and shown only with -v after
// another command, which would repeat them.
func (a *app) reportHerdrSync(rep *herdrSyncReport, asked bool) {
	u := a.out()
	quiet := func(msg string) {
		if asked {
			u.Note(msg)
		} else {
			u.Verbosef("%s", msg)
		}
	}
	// The add is the one change that connects to the sandbox, and an SSH
	// agent waiting for an approval is what makes it run out of time.
	agentHint := func(isAdd bool, msg string) string {
		if isAdd && strings.Contains(msg, herdrAddTimedOut) {
			return "; if your SSH agent asks before it signs, approve the key in " + remote.DefaultConfigFile
		}
		return ""
	}
	for _, act := range rep.Applied {
		u.Step(ui.OK, herdrActionText(act))
	}
	for _, f := range rep.Failed {
		u.Note("Herdr: could not " + string(f.Kind) + " " + f.Label + ": " + f.Error + agentHint(f.Kind == herdrmachines.Add, f.Error) + "; `" + rep.Retry + "` tries again")
	}
	for _, s := range rep.Skipped {
		quiet("Herdr: " + s.Sandbox + " not added: " + s.Reason)
	}
	if len(rep.Adopted) > 0 {
		u.Note(fmt.Sprintf("Herdr: this device now keeps a record of the machines Smith adds; %d saved before it %s taken over: %s",
			len(rep.Adopted), plural(len(rep.Adopted), "is", "are"), strings.Join(rep.Adopted, ", ")))
	}
	for _, m := range rep.Foreign {
		quiet("Herdr: " + m.Label + " (" + m.Target + ") looks like a sandbox machine but Smith did not add it; left alone")
	}
	if c := rep.Core; c != nil {
		for _, act := range c.Applied {
			u.Step(ui.OK, herdrCoreActionText(act))
		}
		for _, f := range c.Failed {
			u.Note("hc: could not " + string(f.Kind) + " " + f.Name + ": " + f.Error + agentHint(f.Kind == hcmachines.Add, f.Error) + "; `" + rep.Retry + "` tries again")
		}
		for _, s := range c.Skipped {
			quiet("hc: " + s.Sandbox + " not added: " + s.Reason)
		}
		for _, m := range c.Foreign {
			quiet("hc: " + m.Label + " (" + m.Target + ") is a sandbox's machine that Smith did not add; left alone")
		}
	}
	for _, p := range rep.Problems {
		msg := p.Client + ": " + p.Message
		if p.Remediation != "" {
			msg += "; " + p.Remediation
		}
		quiet(msg)
	}
	if !asked {
		return
	}
	if rep.TUI && len(rep.Applied)+len(rep.Failed)+len(rep.Skipped) == 0 {
		u.Info(fmt.Sprintf("Herdr is in step: %d %s", rep.Machines, plural(rep.Machines, "sandbox machine", "sandbox machines")))
	}
	if c := rep.Core; c != nil && len(c.Applied)+len(c.Failed)+len(c.Skipped) == 0 {
		u.Info(fmt.Sprintf("hc is in step: %d %s", c.Machines, plural(c.Machines, "sandbox machine", "sandbox machines")))
	}
}

func herdrActionText(act herdrmachines.Action) string { return machines.ActionText(act) }

// herdrFailed turns the failures of an asked-for sync into its exit status:
// a change that failed for either client, or a half that could not run. A
// client that is merely not installed is a note, not a failure.
func herdrFailed(rep *herdrSyncReport) error {
	failed := len(rep.Failed)
	if rep.Core != nil {
		failed += len(rep.Core.Failed)
	}
	var broken []string
	for _, p := range rep.Problems {
		if !p.Missing {
			broken = append(broken, p.Client)
		}
	}
	switch {
	case failed == 0 && len(broken) == 0:
		return nil
	case failed == 0:
		return ops.Newf(ops.CategoryBackend, "the machine sync did not run for %s", strings.Join(broken, " and ")).
			WithRemediation("see the notes above; `" + rep.Retry + "` tries again")
	}
	return ops.Newf(ops.CategoryBackend, "%d Herdr machine %s failed", failed, plural(failed, "change", "changes")).
		WithRemediation("see the notes above; `" + rep.Retry + "` tries again")
}

// removeHerdrMachines deletes every Smith machine from the local Herdr, for
// `smith herdr off` and the client uninstall (ADR-0028 D7, D8); retry is
// the command that tries a failed removal again.
func removeHerdrMachines(ctx context.Context, cli herdrmachines.CLI, profiles []herdrmachines.Profile, rec *herdrmachines.Record, retry string) *herdrSyncReport {
	return machines.RemoveHerdr(ctx, cli, profiles, rec, retry)
}

func (a *app) herdrCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "herdr",
		Short: "Show the sandboxes as machines in the local Herdr clients (herdr and hc)",
		Long: "Every interactive sandbox is a machine in the operator's own client on this device, named after the sandbox and reached through its " +
			remote.DefaultAliasPrefix + "NAME alias.\n" +
			"A Herdr TUI sandbox is a saved machine of the local herdr (ADR-0028): enabled while it runs, disabled while it does not, and removed when the sandbox is deleted.\n" +
			"A herdr-core sandbox is a machine of the local hc, which the Herdr app shows as well (ADR-0038 D8): added when the sandbox first runs and removed when it is deleted; " +
			"a stopped one shows as unreachable and comes back by itself.\n" +
			"The commands that change sandboxes on this device keep the machines in step on their own, for the clients that are installed here. Smith changes only the machines it added itself, " +
			"which this device records; every other machine is left alone, also one the operator added under a " + remote.DefaultAliasPrefix + " alias name.",
	}
	sync := &cobra.Command{
		Use:   "sync",
		Short: "Bring the machines of herdr and hc in step with the sandboxes now, and say why a sandbox is left out",
		Long: "Needs a local herdr with saved machines (Herdr 0.9 or newer) or a local hc (herdr-core), and the Include of " + remote.DefaultConfigFile + " in ~/.ssh/config. " +
			"A running Herdr TUI sandbox is added when the local herdr can work with the sandbox's: the same version, or Herdr " + setup.HerdrRemoteFloor + " or newer on both sides (ADR-0027 D1). " +
			"A running herdr-core sandbox is added by `hc machine add`, which decides itself whether the two versions can talk; Smith never lets it copy a build into the sandbox. " +
			"An add that hc refused is tried again by this command, and not by the sync that follows other commands.",
		Args: noArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if !herdrSyncOn() {
				return ops.New(ops.CategoryPrecondition, "the machine sync is off on this device").
					WithRemediation("`smith herdr on` turns it on and syncs")
			}
			return a.runHerdrSync(cmd.Context())
		},
	}
	on := &cobra.Command{
		Use:   "on",
		Short: "Turn the machine sync on for this device and sync now",
		Args:  noArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := setHerdrSync(true); err != nil {
				return err
			}
			a.out().Step(ui.OK, "the machine sync is on for this device")
			return a.runHerdrSync(cmd.Context())
		},
	}
	off := &cobra.Command{
		Use:   "off",
		Short: "Remove the sandboxes from the local herdr and hc and stop syncing them on this device",
		Args:  noArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := setHerdrSync(false); err != nil {
				return err
			}
			a.out().Step(ui.OK, "the machine sync is off for this device")
			ctx := cmd.Context()
			rep := &herdrSyncReport{Applied: []herdrmachines.Action{}, Retry: "smith herdr off"}
			if cli, _, profiles, err := herdrLocal(ctx); err != nil {
				// Without a usable herdr there is nothing to remove there.
				a.out().Verbosef("no Herdr machines removed: %s", ops.Coerce(err).Message)
			} else {
				rec, recPath, _, err := loadHerdrRecord(profiles)
				if err != nil {
					return err
				}
				rep = removeHerdrMachines(ctx, cli, profiles, rec, "smith herdr off")
				if err := saveHerdrRecord(rec, recPath); err != nil {
					return err
				}
			}
			if cli, machines, rec, recPath := herdrCoreOwned(ctx); rec != nil {
				rep.Core = removeHerdrCoreMachines(ctx, cli, machines, rec)
				if err := saveHerdrCoreRecord(rec, recPath); err != nil {
					return err
				}
			}
			if a.json {
				if err := cliout.WriteJSON(a.stdout, "herdr_sync", rep); err != nil {
					return err
				}
				return herdrFailed(rep)
			}
			a.reportHerdrSync(rep, false)
			a.next(ui.NextItem{Command: "smith herdr on", What: "bring them back"})
			return herdrFailed(rep)
		},
	}
	cmd.AddCommand(sync, on, off)
	return cmd
}

func (a *app) runHerdrSync(ctx context.Context) error {
	rep, err := a.syncHerdrMachines(ctx, nil, nil, 0)
	if err != nil {
		return err
	}
	if a.json {
		if err := cliout.WriteJSON(a.stdout, "herdr_sync", rep); err != nil {
			return err
		}
		return herdrFailed(rep)
	}
	a.reportHerdrSync(rep, true)
	return herdrFailed(rep)
}

// herdrDoctor is the state of the sync for `smith doctor`, nil when the
// doctor runs as root or there is no local herdr (the Herdr client check
// covers that).
func herdrDoctor(ctx context.Context) *doctor.HerdrMachines {
	if os.Geteuid() == 0 {
		return nil
	}
	if _, _, ok := herdrMachinesCLI(); !ok {
		return nil
	}
	if !herdrSyncOn() {
		return &doctor.HerdrMachines{}
	}
	h := &doctor.HerdrMachines{On: true}
	_, _, profiles, err := herdrLocal(ctx)
	if err == nil {
		err = requireHerdrInclude()
	}
	if err != nil {
		e := ops.Coerce(err)
		h.Problem, h.Remediation = e.Message, e.Remediation
		return h
	}
	// Doctor reads the record and never writes it: a device without one
	// still counts by the alias rule the first sync will adopt by.
	rec, exists, rerr := herdrmachines.LoadRecord(herdrRecordPath())
	for _, p := range profiles {
		owned := herdrmachines.AliasOwned(p, remote.DefaultAliasPrefix)
		if rerr == nil && exists {
			owned = herdrmachines.Owned(p, rec)
		}
		if owned {
			h.Machines++
		}
	}
	return h
}
