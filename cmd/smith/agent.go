package main

import (
	"context"
	"fmt"
	"time"

	core "github.com/darkodemic/smith/internal/client"

	"github.com/spf13/cobra"

	"github.com/darkodemic/smith/internal/auth"
	"github.com/darkodemic/smith/internal/cliout"
	"github.com/darkodemic/smith/internal/cliout/prompt"
	"github.com/darkodemic/smith/internal/cliout/ui"
	"github.com/darkodemic/smith/internal/controlapi"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/project"
	"github.com/darkodemic/smith/internal/sandbox"
)

func (a *app) agentCommand() *cobra.Command {
	cmd := &cobra.Command{Use: "agent", Short: "Control only the primary agent of a running sandbox"}
	cmd.AddCommand(
		a.simpleSandboxCommand("stop", "Stop the primary agent; SSH, Herdr and other processes keep running", controlapi.MethodAgentStop, func(name string) any {
			return controlapi.NameParams{Name: name}
		}, agentStopBulk()),
		a.agentResumeCommand(),
		a.agentSwitchCommand(),
		a.agentRotationCommand(),
	)
	return cmd
}

func (a *app) agentRotationCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "rotation [NAME|N] on|off|project",
		Short: "Set whether account rotation moves this sandbox's agent: on or off over the project's setting, or project to follow it",
		Long: "Account rotation (ADR-0026 D8) moves an agent whose claude.ai login runs full to another login its project is granted, at the end of a turn, " +
			"and continues a turn a usage limit interrupted. Rotation is off unless the project turns it on with `smith project set NAME --rotation on`; " +
			"this command sets one sandbox apart, in either direction, and `project` drops its own setting. Nothing restarts now: the next round of rotation reads it.",
		Args: rangeArgs(1, 2),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			setting := args[len(args)-1]
			switch setting {
			case "on", "off", sandbox.RotationProject:
			default:
				return usageError(cmd, fmt.Errorf("%q: the setting is on, off or project", setting))
			}
			name, err := a.sandboxRef(ctx, args[:len(args)-1])
			if err != nil {
				return err
			}
			cl, err := a.connect(ctx)
			if err != nil {
				return err
			}
			defer cl.close()
			var info sandbox.SandboxInfo
			t := a.out().Begin("setting the rotation of " + name)
			err = cl.call(ctx, controlapi.MethodAgentRotation, controlapi.AgentRotationParams{Name: name, Setting: setting}, &info, nil, time.Minute)
			if err := t.End(err, name+": rotation "+rotationLine(info.Rotation)); err != nil {
				return err
			}
			if setting == "on" {
				a.warnRotationRisk()
			}
			if a.json {
				return cliout.WriteJSON(a.stdout, "sandbox", &info)
			}
			return nil
		},
	}
}

// rotationPairs are the inspect lines of a sandbox's account rotation.
func rotationPairs(r *sandbox.RotationInfo, now time.Time) [][2]string {
	if r == nil {
		return nil
	}
	out := [][2]string{{"rotation", rotationLine(r)}}
	s := r.State
	if s == nil {
		return out
	}
	if s.MovedAt != nil && r.To != "" {
		why := map[string]string{
			"proactive":     "the login crossed the threshold",
			"at-limit":      "the login had no room left",
			"consume-first": "a login whose week resets sooner had room",
		}[s.Trigger]
		if why == "" {
			why = s.Trigger
		}
		out = append(out, [2]string{"last move", r.From + " → " + r.To + ", " + s.MovedAt.Local().Format("Mon 15:04") + ", " + why})
	}
	if s.WaitingUntil != nil {
		out = append(out, [2]string{"waiting", "every login of the project is at its limit; " + r.WaitingFor + " is back " +
			s.WaitingUntil.Local().Format("Mon 15:04") + " (" + untilText(s.WaitingUntil.Sub(now)) + ")"})
	}
	switch {
	case s.HaltedAt != nil:
		out = append(out, [2]string{"rotation stopped", fmt.Sprintf("%s: %d automatic continues in a row hit the limit again; a turn that ends normally starts rotation again",
			s.HaltedAt.Local().Format("Mon 15:04"), s.Continues)})
	case s.Continues > 0:
		out = append(out, [2]string{"automatic continue", fmt.Sprintf("%d in a row since the last turn that ended normally", s.Continues)})
	}
	if s.FailedAt != nil && s.LastError != "" {
		out = append(out, [2]string{"last move failed", s.FailedAt.Local().Format("Mon 15:04") + ": " + s.LastError})
	}
	return out
}

// rotationRiskWarning is printed whenever the operator turns account
// rotation on (ADR-0026 D8, amendment of 13 November 2026): rotation is off
// unless asked for, because moving an agent between claude.ai logins is in a
// gray zone of Anthropic's terms of use.
const rotationRiskWarning = "account rotation across claude.ai logins is in a gray zone of Anthropic's terms of use and can get an account limited or closed; you turn it on at your own risk"

// warnRotationRisk prints rotationRiskWarning as a warning step.
func (a *app) warnRotationRisk() { a.out().Step(ui.Warning, rotationRiskWarning) }

// rotationLine says whether a sandbox rotates and where that comes from.
func rotationLine(r *sandbox.RotationInfo) string {
	if r == nil {
		return "not applicable (no project or no Claude agent)"
	}
	line := onOff(r.On)
	if r.Source == "sandbox" {
		return line + " (this sandbox's setting)"
	}
	return line + " (the project's setting)"
}

func (a *app) agentSwitchCommand() *cobra.Command {
	var profile string
	var useDefault, dryRun, force, resume bool
	cmd := &cobra.Command{
		Use:   "switch NAME|N [--auth-profile ALIAS | --default]",
		Short: "Change the auth profile of the primary agent and continue the same conversation; a terminal offers the project's grants when neither flag is given",
		Long: "Preflight and authorization happen first; then only the managed agent is stopped and resumed with the target credential under the same native conversation id.\n" +
			"A failed preflight leaves the running agent alone. A failed target launch leaves the runtime and the conversation state intact for `smith agent resume`.\n" +
			"With a stopped agent or runtime the new binding applies to the next launch (add --resume to start on a running sandbox). Paused sandboxes must be unpaused first.",
		Args: exactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			name, err := a.sandboxArg(args[0])
			if err != nil {
				return err
			}
			if profile == "" && !useDefault {
				if profile, useDefault, err = a.chooseSwitchTarget(ctx, name); err != nil {
					return err
				}
			} else if profile != "" && useDefault {
				return ops.New(ops.CategoryInvalidInput, "choose either --auth-profile ALIAS or --default")
			}
			cl, err := a.connect(ctx)
			if err != nil {
				return err
			}
			defer cl.close()
			var res sandbox.SwitchResult
			params := controlapi.AgentSwitchParams{Name: name, Profile: profile, Default: useDefault, DryRun: dryRun, Force: force, Resume: resume}
			t := a.out().Begin("switching the auth profile of " + name)
			err = core.AgentSwitchInto(ctx, cl.Session, params, &res, a.progressPrinter())
			if err != nil {
				return t.End(err, "")
			}
			t.Discard()
			if a.json {
				return cliout.WriteJSON(a.stdout, "agent_switch", res)
			}
			p := res.Plan
			from := p.From.Alias
			if from == "" {
				from = "(none)"
			}
			pairs := [][2]string{{"sandbox", p.Sandbox}, {"agent", p.Agent}, {"state", p.RuntimeState + " / agent " + p.AgentState},
				{"from", from + describeTarget(p.From)}, {"to", p.To.Alias + describeTarget(p.To)}, {"action", p.Action}}
			u := a.out()
			u.KeyValues(pairs)
			for _, w := range p.Warnings {
				u.Note(w)
			}
			switch {
			case dryRun:
				u.Info("dry run: nothing was stopped, no credential was read")
			case res.Applied && p.Action == sandbox.SwitchActionRebind:
				u.Step(ui.OK, "binding recorded for the next launch; no agent was started")
			case res.Applied:
				u.Step(ui.OK, "switched; the same conversation continues under "+p.To.Alias)
			}
			if res.UncleanStop {
				u.Note("the previous agent was interrupted with --force; check the workspace for half-finished changes")
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&profile, "auth-profile", "", "target profile alias (must be granted to the sandbox's project)")
	cmd.Flags().BoolVar(&useDefault, "default", false, "drop the sandbox override and resolve the project default again")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "show the plan without stopping anything or reading a credential")
	cmd.Flags().BoolVar(&force, "force", false, "interrupt a busy agent after the grace period")
	cmd.Flags().BoolVar(&resume, "resume", false, "start the agent after rebinding when it is stopped in a running sandbox")
	return cmd
}

func describeTarget(t sandbox.SwitchTarget) string {
	if t.Alias == "" {
		return ""
	}
	out := " [" + t.Kind
	if t.Gateway != "" {
		out += " via " + t.Gateway
	}
	if t.Source != "" {
		out += ", " + t.Source
	}
	return out + "]"
}

func (a *app) agentResumeCommand() *cobra.Command {
	var authProfile string
	var newConversation bool
	cmd := a.simpleSandboxCommand("resume", "Resume the same conversation in the running environment", controlapi.MethodAgentResume, func(name string) any {
		return controlapi.StartParams{Name: name, AuthProfile: authProfile, NewConversation: newConversation}
	}, agentResumeBulk())
	cmd.Flags().BoolVar(&newConversation, "new-conversation", false, "abandon the recorded conversation and start a fresh one; the old agent state is left in place, not deleted")
	cmd.Flags().StringVar(&authProfile, "auth-profile", "", "explicit auth profile for the agent (must be granted to the sandbox's project)")
	return cmd
}

// chooseSwitchTarget asks which of the project's grants the agent of a
// sandbox switches to, when neither --auth-profile nor --default was given.
func (a *app) chooseSwitchTarget(ctx context.Context, name string) (profile string, useDefault bool, err error) {
	if !a.interactive() {
		return "", false, a.needInput("the target", "--auth-profile ALIAS or --default")
	}
	rows, err := a.listSandboxes(ctx)
	if err != nil {
		return "", false, err
	}
	var row *sandbox.Summary
	for i := range rows {
		if rows[i].Name == name {
			row = &rows[i]
		}
	}
	if row == nil {
		return "", false, ops.Newf(ops.CategoryNotFound, "no sandbox named %s", name).WithRemediation("see `smith list --all`")
	}
	var pv project.View
	if err := a.callOnce(ctx, controlapi.MethodProjectShow, controlapi.ProjectNameParams{Name: row.Project}, &pv); err != nil {
		return "", false, err
	}
	// Summary.Agent is the agent's state (running, stopped); the grants are
	// per adapter (claude, codex), which the row carries separately.
	adapter := row.Adapter
	if adapter == "" {
		adapter = auth.AgentClaude
	}
	opts := []prompt.Option{{Label: "project default", Detail: "the project's default profile for " + adapter}}
	for _, g := range pv.Grants {
		if g.Agent != adapter {
			continue
		}
		detail := "granted to " + row.Project
		if g.Default {
			detail += " · project default"
		}
		if g.ProfileAlias == row.Auth {
			detail += " · in use now"
		}
		o := prompt.Option{Label: g.ProfileAlias, Detail: detail}
		if !g.Enabled {
			o.Disabled = "disabled"
		}
		opts = append(opts, o)
	}
	i, err := a.choose("Switch the agent of "+name+" to", opts, 0)
	if err != nil {
		return "", false, err
	}
	if i == 0 {
		a.sameAs("smith", "agent", "switch", name, "--default")
		return "", true, nil
	}
	a.sameAs("smith", "agent", "switch", name, "--auth-profile", opts[i].Label)
	return opts[i].Label, false, nil
}
