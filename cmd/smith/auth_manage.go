package main

import (
	"context"
	"fmt"
	"slices"
	"time"

	core "github.com/darkodemic/smith/internal/client"

	"github.com/spf13/cobra"

	"github.com/darkodemic/smith/internal/auth"
	"github.com/darkodemic/smith/internal/cliout"
	"github.com/darkodemic/smith/internal/cliout/prompt"
	"github.com/darkodemic/smith/internal/cliout/ui"
	"github.com/darkodemic/smith/internal/controlapi"
	"github.com/darkodemic/smith/internal/ops"
)

func (a *app) authRenameCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "rename ALIAS NEW_ALIAS",
		Short: "Rename a profile; grants and bindings follow its stable id",
		Args:  exactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			cl, err := a.connect(ctx)
			if err != nil {
				return err
			}
			defer cl.close()
			var view auth.View
			t := a.out().Begin("renaming profile " + args[0] + " to " + args[1])
			err = cl.call(ctx, controlapi.MethodAuthRename, controlapi.AuthRenameParams{Alias: args[0], NewAlias: args[1]}, &view, nil, time.Minute)
			if err := t.End(err, "renamed profile "+args[0]+" to "+args[1]); err != nil {
				return err
			}
			return a.renderProfile(&view)
		},
	}
}

func (a *app) authEnableCommand(enable bool) *cobra.Command {
	use, short, method, note := "enable ALIAS", "Allow new launches with the profile", controlapi.MethodAuthEnable, ""
	running, done := "enabling profile ", "enabled profile "
	if !enable {
		use, short, method = "disable ALIAS", "Refuse new launches with the profile (does not revoke the credential upstream)", controlapi.MethodAuthDisable
		note = "keep running with this profile; disabling is local, revoke upstream if the credential is compromised"
		running, done = "disabling profile ", "disabled profile "
	}
	return &cobra.Command{
		Use:   use,
		Short: short,
		Args:  exactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			cl, err := a.connect(ctx)
			if err != nil {
				return err
			}
			defer cl.close()
			var res controlapi.AuthMutationResult
			t := a.out().Begin(running + args[0])
			err = cl.call(ctx, method, controlapi.AuthAliasParams{Alias: args[0]}, &res, nil, time.Minute)
			if err := t.End(err, done+args[0]); err != nil {
				return err
			}
			return a.renderMutation("auth_profile", res, note)
		},
	}
}

func (a *app) authRemoveCommand() *cobra.Command {
	var force bool
	cmd := &cobra.Command{
		Use:   "remove ALIAS",
		Short: "Remove a profile and its stored credential; a claude.ai login is also revoked at Anthropic, other credentials only locally",
		Args:  exactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			cl, err := a.connect(ctx)
			if err != nil {
				return err
			}
			defer cl.close()
			var res map[string]any
			t := a.out().Begin("removing profile " + args[0])
			err = cl.call(ctx, controlapi.MethodAuthRemove, controlapi.AuthAliasParams{Alias: args[0], Force: force}, &res, nil, time.Minute)
			if err := t.End(err, "removed profile "+args[0]+" and its stored credential"); err != nil {
				return err
			}
			if a.json {
				return cliout.WriteJSON(a.stdout, "auth_remove", res)
			}
			switch {
			case res["revoked"] == true:
				a.out().Step(ui.OK, "revoked the claude.ai login at Anthropic")
			case res["revoke_error"] != nil:
				a.out().Note(fmt.Sprint(res["revoke_error"]) + "; it ends on its own about four weeks after sign-in")
			default:
				a.out().Note("the credential is deleted locally only; revoke or rotate it upstream if it may have leaked")
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&force, "force", false, "remove even when projects or sandboxes still reference the profile")
	return cmd
}

func (a *app) authDefaultCommand() *cobra.Command {
	cmd := &cobra.Command{Use: "default", Short: "Global default profile per agent (applies only where the project allows it)"}
	set := &cobra.Command{
		Use:   "set AGENT [--profile ALIAS]",
		Short: "Set the global default profile of an agent; asked on a terminal when --profile is not given",
		Args:  exactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			alias, _ := cmd.Flags().GetString("profile")
			if alias == "" {
				var err error
				if alias, err = a.chooseDefaultProfile(cmd.Context(), args[0]); err != nil {
					return err
				}
			}
			return a.authDefaultCall(cmd.Context(), controlapi.MethodAuthDefaultSet, controlapi.AuthDefaultParams{Agent: args[0], Alias: alias},
				"setting the global default of "+args[0], "set the global default of "+args[0]+" to "+alias)
		},
	}
	set.Flags().String("profile", "", "profile alias")
	clear := &cobra.Command{
		Use:   "clear AGENT",
		Short: "Remove the global default of an agent",
		Args:  exactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return a.authDefaultCall(cmd.Context(), controlapi.MethodAuthDefaultClear, controlapi.AuthDefaultParams{Agent: args[0]},
				"clearing the global default of "+args[0], "cleared the global default of "+args[0])
		},
	}
	list := &cobra.Command{
		Use:   "list",
		Short: "Show global defaults",
		Args:  noArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			return a.authDefaultCall(cmd.Context(), controlapi.MethodAuthDefaultList, nil, "", "")
		},
	}
	cmd.AddCommand(set, clear, list)
	return cmd
}

// authDefaultCall runs one default method and prints the defaults it
// returns. A change is a step of its own (running, done); a plain list has
// none.
func (a *app) authDefaultCall(ctx context.Context, method string, params any, running, done string) error {
	cl, err := a.connect(ctx)
	if err != nil {
		return err
	}
	defer cl.close()
	var defaults map[string]string
	var t *ui.Task
	if running != "" {
		t = a.out().Begin(running)
	}
	err = cl.call(ctx, method, params, &defaults, nil, time.Minute)
	if t != nil {
		err = t.End(err, done)
	}
	if err != nil {
		return err
	}
	if a.json {
		return cliout.WriteJSON(a.stdout, "auth_defaults", defaults)
	}
	return a.renderDefaults(defaults, "no global defaults")
}

// renderDefaults prints an agent-to-profile map as a table, or the remark
// for an empty one.
func (a *app) renderDefaults(defaults map[string]string, none string) error {
	if len(defaults) == 0 {
		a.out().Info(none)
		return nil
	}
	rows := [][]string{}
	for _, agent := range sortedKeys(defaults) {
		rows = append(rows, []string{agent, defaults[agent]})
	}
	st := a.out().OutStyle()
	a.out().Table([]string{"AGENT", "DEFAULT PROFILE"}, rows, func(_, col int, cell string) string {
		if col == 1 {
			return st.Cyan(cell)
		}
		return cell
	})
	return nil
}

// chooseDefaultProfile asks which profile becomes the global default of an
// agent, among the enabled profiles that can serve it.
func (a *app) chooseDefaultProfile(ctx context.Context, agent string) (string, error) {
	if !a.interactive() {
		return "", a.needInput("the profile", "--profile ALIAS")
	}
	cl, err := a.connect(ctx)
	if err != nil {
		return "", err
	}
	defer cl.close()
	var views []auth.View
	if err := core.ListProfilesInto(ctx, cl.Session, &views); err != nil {
		return "", err
	}
	var defaults map[string]string
	if err := cl.call(ctx, controlapi.MethodAuthDefaultList, nil, &defaults, nil, time.Minute); err != nil {
		return "", err
	}
	var opts []prompt.Option
	def := -1
	for i := range views {
		v := &views[i]
		if v.RemovedAt != nil || !slices.Contains(v.Agents, agent) {
			continue
		}
		o := profileOption(v)
		if defaults[agent] == v.Alias {
			o.Detail += " · current default"
			def = len(opts)
		}
		opts = append(opts, o)
	}
	if len(opts) == 0 {
		return "", ops.Newf(ops.CategoryPrecondition, "no profile can serve %s yet", agent).WithRemediation("add one with `smith auth add ALIAS`")
	}
	i, err := a.choose("Default profile for "+agent, opts, def)
	if err != nil {
		return "", err
	}
	a.sameAs("smith", "auth", "default", "set", agent, "--profile", opts[i].Label)
	return opts[i].Label, nil
}
