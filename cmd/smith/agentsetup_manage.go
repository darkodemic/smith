package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/darkodemic/smith/internal/agentsetup"
	"github.com/darkodemic/smith/internal/cliout"
	"github.com/darkodemic/smith/internal/cliout/ui"
	"github.com/darkodemic/smith/internal/controlapi"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/sandbox"
)

func (a *app) agentSetupDefaultCommand() *cobra.Command {
	var none bool
	cmd := &cobra.Command{
		Use:   "default [NAME] [--none]",
		Short: "Choose the setup new sandboxes get when nothing else names one; a terminal offers the list",
		Args:  optionalArg,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			if none && len(args) == 1 {
				return ops.New(ops.CategoryInvalidInput, "name a setup or pass --none, not both")
			}
			name := ""
			if len(args) == 1 {
				name = args[0]
			} else if !none {
				var err error
				if name, err = a.chooseSetup(ctx, "Setup new sandboxes get", "smith setup default"); err != nil {
					return err
				}
			}
			cl, err := a.connect(ctx)
			if err != nil {
				return err
			}
			defer cl.close()
			var res map[string]string
			if err := cl.call(ctx, controlapi.MethodSetupDefaultSet, controlapi.SetupDefaultParams{Name: name}, &res, nil, time.Minute); err != nil {
				return err
			}
			if a.json {
				return cliout.WriteJSON(a.stdout, "agent_setup_default", res)
			}
			if name == "" {
				a.out().Step(ui.OK, "new sandboxes get no setup unless one is named")
				return nil
			}
			a.out().Step(ui.OK, "new sandboxes get setup "+name+" unless another one is named")
			return nil
		},
	}
	cmd.Flags().BoolVar(&none, "none", false, "clear the default")
	return cmd
}

func (a *app) agentSetupRemoveCommand() *cobra.Command {
	var yes, force bool
	cmd := &cobra.Command{
		Use:   "remove NAME [--yes] [--force]",
		Short: "Remove a setup and its revisions from the workstation; the manifest on this device stays",
		Args:  exactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			name := args[0]
			if !yes {
				if !a.interactive() {
					return ops.New(ops.CategoryInvalidInput, "removing a setup needs a confirmation").WithRemediation("pass --yes")
				}
				ok, err := a.prompter(a.stdin).Confirm(fmt.Sprintf("Remove setup %s and every revision of it from this workstation?", name), false)
				if err != nil || !ok {
					return err
				}
			}
			ctx := cmd.Context()
			cl, err := a.connect(ctx)
			if err != nil {
				return err
			}
			defer cl.close()
			var res agentsetup.RemoveResult
			if err := cl.call(ctx, controlapi.MethodSetupRemove, controlapi.SetupRemoveParams{Name: name, Force: force}, &res, nil, time.Minute); err != nil {
				return err
			}
			// The next push of the same name is a first push again, with
			// its preview and question.
			_ = os.Remove(setupCachePath(name))
			if a.json {
				return cliout.WriteJSON(a.stdout, "agent_setup_remove", res)
			}
			a.out().Step(ui.OK, fmt.Sprintf("removed setup %s (%d %s)", name, res.Revisions, plural(res.Revisions, "revision", "revisions")))
			if len(res.Unbound) > 0 {
				a.out().Note(strings.Join(res.Unbound, ", ") + " start without a setup from now on")
			}
			if dir, err := setupManifestDir(); err == nil {
				if p := filepath.Join(dir, name+".yaml"); fileExists(p) {
					a.out().Detail("the manifest " + tildePath(p) + " stays on this device")
				}
			}
			if len(res.Unread) > 0 {
				revs := make([]string, len(res.Unread))
				for i, id := range res.Unread {
					revs[i] = shortRev(id)
				}
				a.out().Note(fmt.Sprintf("%s %s could not be read; the values of secrets only %s declared may stay in the secret store",
					plural(len(revs), "revision", "revisions"), strings.Join(revs, ", "), plural(len(revs), "it", "they")))
				a.out().Detail(fmt.Sprintf("a setup pushed again as %s that declares such a secret starts with the old value; `smith setup secret list %s` shows it and `smith setup secret remove %s NAME` deletes it", name, name, name))
			}
			a.renderUnreadRevisions(res.UnreadElsewhere)
			return nil
		},
	}
	cmd.Flags().BoolVar(&yes, "yes", false, "remove without asking")
	cmd.Flags().BoolVar(&force, "force", false, "remove it although sandboxes use it; they start without a setup then")
	return cmd
}

func (a *app) agentSetupBindCommand() *cobra.Command {
	var none bool
	cmd := &cobra.Command{
		Use:   "bind SANDBOX|N [NAME[@REV]] [--none]",
		Short: "Give an existing sandbox a setup, pin it to a revision, or take its setup away; applies from the next start; a terminal offers the list",
		Long:  "NAME follows the setup's current revision; NAME@REV (at least seven characters of the revision) pins the sandbox to that revision until it is bound again. The mount is part of the runtime, so a running sandbox gets the change at its next start; `smith stop` and `smith start` apply it now.",
		Args:  rangeArgs(1, 2),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			if none && len(args) == 2 {
				return ops.New(ops.CategoryInvalidInput, "name a setup or pass --none, not both")
			}
			sandboxName, err := a.sandboxArg(args[0])
			if err != nil {
				return err
			}
			params := controlapi.SetupBindParams{Sandbox: sandboxName}
			if len(args) == 2 {
				params.Setup = args[1]
			} else if !none {
				if params.Setup, err = a.chooseSetup(ctx, "Setup for "+sandboxName, "smith setup bind "+sandboxName); err != nil {
					return err
				}
			}
			cl, err := a.connect(ctx)
			if err != nil {
				return err
			}
			defer cl.close()
			var info *sandbox.SetupInfo
			if err := cl.call(ctx, controlapi.MethodSetupBind, params, &info, nil, time.Minute); err != nil {
				return err
			}
			if a.json {
				return cliout.WriteJSON(a.stdout, "agent_setup_bind", map[string]any{"sandbox": sandboxName, "setup": info})
			}
			if info == nil {
				a.out().Step(ui.OK, sandboxName+" has no setup from its next start")
			} else {
				a.out().Step(ui.OK, sandboxName+" gets setup "+setupLine(info))
			}
			a.next(ui.NextItem{Command: "smith stop " + a.ref(sandboxName) + " && smith start " + a.ref(sandboxName), What: "apply it now"})
			return nil
		},
	}
	cmd.Flags().BoolVar(&none, "none", false, "take the sandbox's setup away")
	return cmd
}

func (a *app) agentSetupSecretCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "secret",
		Short: "Values of the variables a setup's MCP configuration references as ${VAR}",
		Long:  "A setup declares the variable names under secrets; their values live in Smith's secret store on the workstation, reach an agent only through its launch environment and are never shown again.",
	}
	var fromStdin bool
	set := &cobra.Command{
		Use:   "set SETUP NAME [--from-stdin]",
		Short: "Store the value of a declared secret; asks without echo, or reads stdin",
		Args:  exactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			value, err := a.readSecret(fromStdin, "Value of "+args[1]+":")
			if err != nil {
				return err
			}
			ctx := cmd.Context()
			cl, err := a.connect(ctx)
			if err != nil {
				return err
			}
			defer cl.close()
			var st agentsetup.SecretState
			if err := cl.call(ctx, controlapi.MethodSetupSecretSet, controlapi.SetupSecretParams{Setup: args[0], Name: args[1], Value: value}, &st, nil, time.Minute); err != nil {
				return err
			}
			if a.json {
				return cliout.WriteJSON(a.stdout, "agent_setup_secret", st)
			}
			a.out().Step(ui.OK, fmt.Sprintf("stored %s for setup %s (generation %d)", st.Name, args[0], st.Generation))
			a.out().Detail("agents get it from their next start")
			return nil
		},
	}
	set.Flags().BoolVar(&fromStdin, "from-stdin", false, "read the value from stdin instead of asking")
	list := &cobra.Command{
		Use:   "list SETUP",
		Short: "List the declared secrets of a setup and whether each has a value",
		Args:  exactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			cl, err := a.connect(ctx)
			if err != nil {
				return err
			}
			defer cl.close()
			var states []agentsetup.SecretState
			if err := cl.call(ctx, controlapi.MethodSetupSecretList, controlapi.SetupSecretParams{Setup: args[0]}, &states, nil, time.Minute); err != nil {
				return err
			}
			if a.json {
				return cliout.WriteJSON(a.stdout, "agent_setup_secrets", states)
			}
			if len(states) == 0 {
				a.out().Info("setup " + args[0] + " declares no secrets")
				return nil
			}
			rows := [][]string{}
			for _, s := range states {
				state := "missing"
				if s.Set {
					state = fmt.Sprintf("set (generation %d)", s.Generation)
				}
				rows = append(rows, []string{s.Name, state})
			}
			st := a.out().OutStyle()
			a.out().Table([]string{"SECRET", "VALUE"}, rows, func(_, col int, cell string) string {
				if col == 1 && cell == "missing" {
					return st.Yellow(cell)
				}
				return cell
			})
			return nil
		},
	}
	remove := &cobra.Command{
		Use:   "remove SETUP NAME",
		Short: "Delete the value of a secret",
		Args:  exactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			cl, err := a.connect(ctx)
			if err != nil {
				return err
			}
			defer cl.close()
			var res map[string]string
			if err := cl.call(ctx, controlapi.MethodSetupSecretRemove, controlapi.SetupSecretParams{Setup: args[0], Name: args[1]}, &res, nil, time.Minute); err != nil {
				return err
			}
			if a.json {
				return cliout.WriteJSON(a.stdout, "agent_setup_secret_remove", res)
			}
			a.out().Step(ui.OK, "removed the value of "+args[1]+" from setup "+args[0])
			return nil
		},
	}
	cmd.AddCommand(set, list, remove)
	return cmd
}
