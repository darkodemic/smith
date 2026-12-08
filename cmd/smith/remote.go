package main

import (
	"fmt"
	"os"
	"time"

	"github.com/spf13/cobra"

	core "github.com/darkodemic/smith/internal/client"
	"github.com/darkodemic/smith/internal/cliout"
	"github.com/darkodemic/smith/internal/cliout/ui"
	"github.com/darkodemic/smith/internal/controlapi"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/remote"
)

// remotesPath honours SMITH_REMOTES for tests and unusual setups.
func remotesPath() string { return core.RemotesPath() }

func (a *app) remoteCommand() *cobra.Command {
	cmd := &cobra.Command{Use: "remote", Short: "Register workstations and sync their SSH access configuration"}
	cmd.AddCommand(a.remoteAddCommand(), a.remoteListCommand(), a.remoteSyncCommand(), a.remoteRemoveCommand(), a.remoteUseCommand(), a.remoteExitCommand())
	return cmd
}

func (a *app) remoteRemoveCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "remove NAME",
		Short: "Forget a registered workstation (local registration only, no host changes)",
		Long: "Removes the entry from the remotes file. Nothing is sent to the workstation, and the Smith-managed ssh_config and known_hosts files stay as the last sync wrote them; " +
			"`smith ssh-config` from another remote rewrites them.",
		Args: exactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			reg, err := remote.Load(remotesPath())
			if err != nil {
				return err
			}
			wasCurrent, err := reg.Remove(args[0])
			if err != nil {
				return err
			}
			if err := reg.Save(remotesPath()); err != nil {
				return err
			}
			if a.json {
				return cliout.WriteJSON(a.stdout, "remote_remove", map[string]any{"name": args[0], "path": remotesPath(), "was_current": wasCurrent})
			}
			a.out().Step(ui.OK, "removed remote "+args[0])
			a.out().Detail("local registration only; nothing was sent to the host")
			if wasCurrent {
				a.out().Detail("it was this device's current remote; commands here run against this host again")
			}
			return nil
		},
	}
}

func (a *app) remoteAddCommand() *cobra.Command {
	var r remote.Remote
	cmd := &cobra.Command{
		Use:   "add NAME --gateway HOST",
		Short: "Register a workstation for --remote use (local registration only, no host changes)",
		Long: "Records how this device reaches the workstation's smith-operator control channel. Nothing is sent to the host.\n" +
			"Before the first `smith remote sync`, verify the workstation's SSH host key fingerprint out of band and add it to the known_hosts file; never disable host key checking.",
		Args: exactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if r.GatewayHost == "" {
				return ops.New(ops.CategoryInvalidInput, "--gateway is required: it is the host name or address this device uses to reach the workstation").
					WithRemediation("pass --gateway HOST, the same name the workstation's `smith install` was told its clients would use")
			}
			reg, err := remote.Load(remotesPath())
			if err != nil {
				return err
			}
			if err := reg.Add(args[0], r); err != nil {
				return err
			}
			if err := reg.Save(remotesPath()); err != nil {
				return err
			}
			saved := reg.Remotes[args[0]]
			if a.json {
				return cliout.WriteJSON(a.stdout, "remote", map[string]any{"name": args[0], "remote": saved, "path": remotesPath()})
			}
			u := a.out()
			u.Step(ui.OK, "registered remote "+args[0]+" ("+hostPort(saved.GatewayHost, saved.GatewayPort)+")")
			u.Detail("local registration only; nothing was sent to the host")
			u.KeyValues([][2]string{
				{"remote", args[0]}, {"gateway", hostPort(saved.GatewayHost, saved.GatewayPort)}, {"operator user", saved.OperatorUser},
				{"operator identity", saved.OperatorIdentity}, {"known_hosts", saved.KnownHostsFile}, {"saved to", remotesPath()},
			})
			u.Note("before the first sync, verify the workstation host key fingerprint out of band and add its line to " + saved.KnownHostsFile)
			u.Info("the operator key " + saved.OperatorIdentity + " must be authorized for the " + saved.OperatorUser + " account on the workstation (smith install)")
			a.next(ui.NextItem{Command: "smith remote sync " + args[0], What: "fetch the sandbox aliases and pinned host keys"})
			a.next(ui.NextItem{Command: "smith remote use " + args[0], What: "run every command on this device against it without --remote"})
			return nil
		},
	}
	cmd.Flags().StringVar(&r.GatewayHost, "gateway", "", "workstation host name or address reachable over the private network (required)")
	cmd.Flags().IntVar(&r.GatewayPort, "port", 0, "SSH port of the workstation (default 22)")
	cmd.Flags().StringVar(&r.OperatorUser, "operator-user", remote.DefaultOperatorUser, "host account behind the control relay")
	cmd.Flags().StringVar(&r.OperatorIdentity, "identity", core.DefaultOperatorIdentity, "private key for the control channel (kept separate from device access keys)")
	cmd.Flags().StringVar(&r.KnownHostsFile, "known-hosts", remote.DefaultKnownHostsFile, "known_hosts file holding the workstation and sandbox host keys")
	return cmd
}

func hostPort(host string, port int) string {
	if port == 0 || port == 22 {
		return host
	}
	return fmt.Sprintf("%s:%d", host, port)
}

// remoteListEntry is one row of `remote list --json`: the registered
// remote and whether it is the one in effect here (ADR-0033 D3).
type remoteListEntry struct {
	remote.Remote
	Current bool `yaml:"-" json:"current,omitempty"`
}

func (a *app) remoteListCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "List registered workstations and which one commands on this device run against",
		Args:  noArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			reg, err := remote.Load(remotesPath())
			if err != nil {
				return err
			}
			// The remote in effect here, with --remote and SMITH_REMOTE
			// honoured; a stale choice is reported, not hidden.
			current, source, inEffectErr := a.remoteInEffect()
			if a.json {
				entries := make(map[string]remoteListEntry, len(reg.Remotes))
				for name, r := range reg.Remotes {
					entries[name] = remoteListEntry{Remote: r, Current: inEffectErr == nil && name == current}
				}
				return cliout.WriteJSON(a.stdout, "remotes", entries)
			}
			if len(reg.Remotes) == 0 {
				a.out().Info("no remotes registered")
				a.next(ui.NextItem{Command: "smith remote add NAME --gateway HOST", What: "register a workstation"})
				return nil
			}
			rows := make([][]string, 0, len(reg.Remotes))
			for _, name := range reg.Names() {
				r := reg.Remotes[name]
				shown := name
				if inEffectErr == nil && name == current {
					shown += " *"
				}
				rows = append(rows, []string{shown, hostPort(r.GatewayHost, r.GatewayPort), r.OperatorUser, r.OperatorIdentity})
			}
			st := a.out().OutStyle()
			a.out().Table([]string{"NAME", "GATEWAY", "OPERATOR", "IDENTITY"}, rows, func(_, col int, cell string) string {
				if col == 0 {
					return st.Cyan(cell)
				}
				return cell
			})
			switch {
			case inEffectErr != nil:
				a.out().Note(ops.Coerce(inEffectErr).Message)
			case current == "":
				a.out().Info("current: local (commands on this device run against this host)")
			default:
				a.out().Info("current: " + current + " (" + source + ")")
			}
			return nil
		},
	}
}

// remoteUseCommand chooses the device's current remote, or says which
// remote applies here (ADR-0033 D3).
func (a *app) remoteUseCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "use [NAME|local]",
		Short: "Choose the workstation commands on this device run against, or show which one applies here",
		Long: "Records NAME as this device's current remote in the remotes file (ADR-0033): every smith command here then runs against it as if --remote NAME were typed, and the header of each command says so. " +
			"`local` means this host and clears the choice, like `smith remote exit`. A typed --remote and SMITH_REMOTE in the shell take precedence over the file.\n" +
			"Without NAME the command says which remote applies here and why: --remote, SMITH_REMOTE, the remotes file, or local.",
		Args: optionalArg,
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) == 0 {
				return a.showRemoteInEffect()
			}
			return a.useRemote(args[0])
		},
	}
}

// remoteExitCommand leaves the remote mode on this device (ADR-0033 D3,
// the operator's name for `remote use local`).
func (a *app) remoteExitCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "exit",
		Short: "Leave the remote mode on this device: commands run against this host again",
		Long: "Clears the device's current remote in the remotes file, the choice `smith remote use NAME` recorded (ADR-0033); the same as `smith remote use local`. " +
			"It cannot unset SMITH_REMOTE in the calling shell and says so when that is set.",
		Args: noArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			return a.useRemote(remote.LocalName)
		},
	}
}

// useRemote records name as the device's current remote, or clears it for
// remote.LocalName, and reports the change.
func (a *app) useRemote(name string) error {
	reg, err := remote.Load(remotesPath())
	if err != nil {
		return err
	}
	previous, err := reg.Use(name)
	if err != nil {
		return err
	}
	if err := reg.Save(remotesPath()); err != nil {
		return err
	}
	env := os.Getenv(remote.SourceEnv)
	if a.json {
		shown := reg.Current
		if shown == "" {
			shown = remote.LocalName
		}
		return cliout.WriteJSON(a.stdout, "remote_use", map[string]any{"remote": shown, "previous": previous, "path": remotesPath(), "shell_remote": env})
	}
	u := a.out()
	if name == remote.LocalName {
		if previous == "" {
			u.Step(ui.OK, "this device has no current remote; commands run against this host")
		} else {
			u.Step(ui.OK, "left remote "+previous+": commands on this device run against this host again")
		}
		if env != "" {
			u.Note(remote.SourceEnv + "=" + env + " is set in this shell and still selects that remote; `unset " + remote.SourceEnv + "` leaves it")
		}
		return nil
	}
	r := reg.Remotes[name]
	u.Step(ui.OK, "using remote "+name+" ("+hostPort(r.GatewayHost, r.GatewayPort)+") on this device")
	u.Detail("every smith command here runs against it; --remote local for this host, smith remote exit to leave")
	if env != "" {
		u.Note(remote.SourceEnv + "=" + env + " is set in this shell and takes precedence here; `unset " + remote.SourceEnv + "` follows the device's choice")
	}
	if r.HostUUID == "" {
		a.next(ui.NextItem{Command: "smith remote sync " + name, What: "fetch the sandbox aliases and pinned host keys"})
	} else {
		a.next(ui.NextItem{Command: "smith list", What: "the sandboxes of " + name})
	}
	return nil
}

// showRemoteInEffect says which remote applies on this device and why.
func (a *app) showRemoteInEffect() error {
	name, source, err := a.remoteInEffect()
	if err != nil {
		return err
	}
	if a.json {
		shown := name
		if shown == "" {
			shown = remote.LocalName
		}
		return cliout.WriteJSON(a.stdout, "remote_in_effect", map[string]any{"remote": shown, "source": source})
	}
	u := a.out()
	if name == "" {
		why := "no remote is chosen"
		if source != "" {
			why = source + " says local"
		}
		u.Info("local: commands on this device run against this host (" + why + ")")
		a.next(ui.NextItem{Command: "smith remote use NAME", What: "run every command here against a registered workstation"})
		return nil
	}
	reg, err := remote.Load(remotesPath())
	if err != nil {
		return err
	}
	r := reg.Remotes[name]
	u.KeyValues([][2]string{
		{"remote", name}, {"source", source}, {"gateway", hostPort(r.GatewayHost, r.GatewayPort)}, {"operator user", r.OperatorUser},
	})
	if source == remote.SourceFile {
		a.next(ui.NextItem{Command: "smith remote exit", What: "run against this host again"})
	}
	return nil
}

func (a *app) remoteSyncCommand() *cobra.Command {
	var opts exportFlags
	cmd := &cobra.Command{
		Use:   "sync NAME",
		Short: "Refresh the Smith-managed ssh_config and known_hosts from a workstation",
		Args:  exactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			a.remote = args[0]
			ctx := cmd.Context()
			cl, err := a.connect(ctx)
			if err != nil {
				return err
			}
			defer cl.close()
			var desc controlapi.AccessDescribeResult
			t := a.out().Begin("fetching the access configuration from " + args[0])
			err = cl.call(ctx, controlapi.MethodAccessDescribe, nil, &desc, nil, time.Minute)
			n := len(desc.Sandboxes)
			if err := t.End(err, fmt.Sprintf("fetched the access configuration of %d %s from %s", n, plural(n, "sandbox", "sandboxes"), args[0])); err != nil {
				return err
			}
			pinned, err := pinHostUUID(remotesPath(), args[0], desc.HostUUID)
			if err != nil {
				return err
			}
			if pinned {
				a.out().Step(ui.OK, "pinned "+args[0]+" to workstation "+desc.HostUUID)
				a.out().Detail("a later sync that reaches another workstation under this name is refused")
			}
			res, err := a.writeClientConfig(desc, opts)
			if err != nil {
				return err
			}
			a.syncHerdr(ctx, cl, &opts)
			return a.renderSync(res)
		},
	}
	opts.bind(cmd, false)
	return cmd
}

// pinHostUUID records the workstation identity in the registry on the first
// sync and refuses another workstation under the same name later (see
// core.PinHostUUID).
func pinHostUUID(path, name, hostUUID string) (bool, error) {
	return core.PinHostUUID(path, name, hostUUID)
}
