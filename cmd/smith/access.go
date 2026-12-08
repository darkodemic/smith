package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/darkodemic/smith/internal/cliout"
	"github.com/darkodemic/smith/internal/cliout/ui"
	"github.com/darkodemic/smith/internal/controlapi"
	"github.com/darkodemic/smith/internal/ops"
)

// maxKeyFileBytes bounds the public key file read by `access key add`.
const maxKeyFileBytes = 16 << 10

func (a *app) accessCommand() *cobra.Command {
	cmd := &cobra.Command{Use: "access", Short: "Manage device keys and live access to sandboxes"}
	key := &cobra.Command{Use: "key", Short: "Register, list and revoke device public keys"}
	key.AddCommand(a.accessKeyAddCommand(), a.accessKeyListCommand(), a.accessKeyRevokeCommand())
	cmd.AddCommand(key, a.accessDisconnectCommand())
	return cmd
}

// readPublicKeyFile loads one public key line. The daemon validates the key
// strictly; here we only bound the size and reject multi-line files so that
// a private key or an authorized_keys file cannot be uploaded by mistake.
func readPublicKeyFile(path string) (string, error) {
	info, err := os.Stat(path)
	if err != nil {
		return "", ops.Wrap(ops.CategoryNotFound, err, "public key file not readable: "+path).
			WithRemediation("generate a device key with `ssh-keygen -t ed25519 -f ~/.ssh/id_ed25519_smith` and pass the .pub file")
	}
	if info.Size() > maxKeyFileBytes {
		return "", ops.Newf(ops.CategoryInvalidInput, "public key file is %d bytes; a public key is a single short line", info.Size())
	}
	data, err := os.ReadFile(filepath.Clean(path))
	if err != nil {
		return "", ops.Wrap(ops.CategoryBackend, err, "cannot read "+path)
	}
	if bytes.Contains(data, []byte("PRIVATE KEY")) {
		return "", ops.New(ops.CategoryInvalidInput, "this looks like a private key; only the .pub file is registered").
			WithRemediation("never copy private keys to the workstation")
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) != 1 {
		return "", ops.New(ops.CategoryInvalidInput, "public key file must contain exactly one key line")
	}
	return strings.TrimSpace(lines[0]), nil
}

func (a *app) accessKeyAddCommand() *cobra.Command {
	var sandboxes []string
	var all, remoteControl bool
	cmd := &cobra.Command{
		Use:   "add DEVICE KEYFILE",
		Short: "Register a device public key and grant it sandboxes, or register an operator key",
		Long: "Registers the public key in KEYFILE under the device name and grants it either the named --sandbox targets or, with --all-sandboxes, every current and future sandbox.\n" +
			"With --remote-control the key is an operator key for `smith --remote`: it authenticates to the smith-operator relay only and never reaches a sandbox (A37).\n" +
			"Only the public key leaves the device; the private key stays in its local agent. This is a local operator command; it is not available over --remote.",
		Args: exactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			if a.remote != "" {
				// The daemon refuses the method for the remote operator role;
				// saying so here spares reading the key and dialing the host.
				return ops.New(ops.CategoryUnauthorized, "access key add is a local operator command and is not available over --remote"+remoteSourceSuffix(a.remoteSource)).
					WithRemediation("run it on the workstation itself: smith access key add " + args[0] + " KEYFILE ... (with --remote local when a remote applies there too)")
			}
			pub, err := readPublicKeyFile(args[1])
			if err != nil {
				return err
			}
			switch {
			case remoteControl && (all || len(sandboxes) > 0):
				return ops.New(ops.CategoryInvalidInput, "--remote-control cannot be combined with --sandbox or --all-sandboxes")
			case !remoteControl && all == (len(sandboxes) > 0):
				return ops.New(ops.CategoryInvalidInput, "choose either --all-sandboxes, one or more --sandbox NAME, or --remote-control")
			}
			ctx := cmd.Context()
			cl, err := a.connect(ctx)
			if err != nil {
				return err
			}
			defer cl.close()
			var key controlapi.AccessKey
			params := controlapi.AccessKeyAddParams{Device: args[0], PublicKey: pub, Sandboxes: sandboxes, AllSandboxes: all, RemoteControl: remoteControl}
			kind := "device key"
			if remoteControl {
				kind = "operator key"
			}
			t := a.out().Begin("registering the " + kind + " of " + args[0])
			err = cl.call(ctx, controlapi.MethodAccessKeyAdd, params, &key, nil, time.Minute)
			if err := t.End(err, "registered the "+kind+" of "+args[0]+" ("+key.Fingerprint+")"); err != nil {
				return err
			}
			if a.json {
				return cliout.WriteJSON(a.stdout, "access_key", key)
			}
			a.out().KeyValues([][2]string{
				{"device", key.Device}, {"fingerprint", key.Fingerprint}, {"type", key.KeyType},
				{"scope", scopeText(key)},
			})
			if remoteControl {
				a.out().Detail("the key may now open the control channel")
				a.next(ui.NextItem{Command: "smith remote add NAME --gateway HOST --identity KEY", What: "on the device, with this key as --identity"})
			} else {
				a.out().Detail("the key can log in as soon as a granted sandbox is running")
				a.next(ui.NextItem{Command: "smith ssh-config", What: "on the device: refresh its SSH aliases"})
			}
			return nil
		},
	}
	cmd.Flags().StringArrayVar(&sandboxes, "sandbox", nil, "grant access to this sandbox (repeatable)")
	cmd.Flags().BoolVar(&all, "all-sandboxes", false, "grant access to every current and future sandbox")
	cmd.Flags().BoolVar(&remoteControl, "remote-control", false, "register an operator key for the remote control channel instead of sandbox access")
	return cmd
}

func scopeText(k controlapi.AccessKey) string {
	if k.Scope == controlapi.KeyScopeRemoteControl {
		return "remote-control (operator channel, no sandbox access)"
	}
	if k.Scope == "all-sandboxes" {
		return "all sandboxes, including future ones"
	}
	if len(k.Sandboxes) == 0 {
		return "no sandboxes"
	}
	return strings.Join(k.Sandboxes, ", ")
}

func (a *app) accessKeyListCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "List registered device keys and their grants",
		Args:  noArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			cl, err := a.connect(ctx)
			if err != nil {
				return err
			}
			defer cl.close()
			var keys []controlapi.AccessKey
			if err := cl.call(ctx, controlapi.MethodAccessKeyList, nil, &keys, nil, time.Minute); err != nil {
				return err
			}
			if a.json {
				return cliout.WriteJSON(a.stdout, "access_keys", keys)
			}
			if len(keys) == 0 {
				a.out().Info("no device keys registered")
				a.next(ui.NextItem{Command: "smith access key add DEVICE KEYFILE --all-sandboxes", What: "register one"})
				return nil
			}
			rows := make([][]string, 0, len(keys))
			for _, k := range keys {
				state := "active"
				if k.Revoked {
					state = "revoked"
				}
				rows = append(rows, []string{k.Device, k.KeyType, k.Fingerprint, scopeText(k), state, a.dateCell(k.CreatedAt, time.Now())})
			}
			st := a.out().OutStyle()
			a.out().Table([]string{"DEVICE", "TYPE", "FINGERPRINT", "SCOPE", "STATE", "ADDED"}, rows, func(_, col int, cell string) string {
				switch {
				case col == 0:
					return st.Cyan(cell)
				case col == 4 && cell == "active":
					return st.Green(cell)
				case col == 4:
					return st.Dim(cell)
				}
				return cell
			})
			return nil
		},
	}
}

func (a *app) accessKeyRevokeCommand() *cobra.Command {
	var disconnect bool
	cmd := &cobra.Command{
		Use:   "revoke DEVICE",
		Short: "Revoke a device key; with --disconnect also drop live connections of its sandboxes",
		Args:  exactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			cl, err := a.connect(ctx)
			if err != nil {
				return err
			}
			defer cl.close()
			var res controlapi.AccessKeyRevokeResult
			t := a.out().Begin("revoking the key of " + args[0])
			err = cl.call(ctx, controlapi.MethodAccessKeyRevoke, controlapi.AccessKeyRevokeParams{Device: args[0], Disconnect: disconnect}, &res, nil, time.Minute)
			if err := t.End(err, "revoked the key of "+args[0]); err != nil {
				return err
			}
			if a.json {
				return cliout.WriteJSON(a.stdout, "access_revoke", res)
			}
			a.out().KeyValues([][2]string{
				{"device", res.Device}, {"generation", fmt.Sprint(res.Generation)},
				{"relays signaled", fmt.Sprint(res.DisconnectedCount)}, {"sandboxes", strings.Join(res.Disconnected, ", ")},
			})
			a.out().Note(res.Note)
			return nil
		},
	}
	cmd.Flags().BoolVar(&disconnect, "disconnect", false, "also terminate every live connection of the sandboxes this key could reach (affects other devices too)")
	return cmd
}

func (a *app) accessDisconnectCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "disconnect NAME|N",
		Short: "Drop every live SSH, VS Code and Herdr connection of a sandbox (lockdown)",
		Args:  exactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			name, err := a.sandboxArg(args[0])
			if err != nil {
				return err
			}
			cl, err := a.connect(ctx)
			if err != nil {
				return err
			}
			defer cl.close()
			var res controlapi.AccessDisconnectResult
			t := a.out().Begin("dropping the live connections of " + name)
			err = cl.call(ctx, controlapi.MethodAccessDisconnect, controlapi.AccessDisconnectParams{Name: name}, &res, nil, time.Minute)
			if err := t.End(err, fmt.Sprintf("dropped the live connections of %s (%d %s signaled)", name, res.Count, plural(res.Count, "relay", "relays"))); err != nil {
				return err
			}
			if a.json {
				return cliout.WriteJSON(a.stdout, "access_disconnect", res)
			}
			a.out().Note(res.Note)
			return nil
		},
	}
}
