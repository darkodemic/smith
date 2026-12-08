package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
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
	"github.com/darkodemic/smith/internal/redact"
)

func (a *app) projectAllowCommand() *cobra.Command {
	var agent string
	var def bool
	cmd := &cobra.Command{
		Use:   "allow [PROJECT] [PROFILE...] [--agent NAME] [--default]",
		Short: "Grant profiles to the project at their current metadata revision; the first grant for an agent becomes that agent's project default",
		Long: "The agent is inferred from the profile: a claude-subscription serves claude, a gateway serves the agent of each of its routes (a gateway with both an anthropic-messages and an openai-responses route is granted to claude and codex at once, ADR-0032), a git-forge profile is granted to the sandbox as a whole (shown as *, no --agent). " +
			"--agent narrows a grant to one agent of a profile that serves several. The first profile granted for an agent becomes that agent's project default on its own; --default moves the default to another granted profile. " +
			"Running allow again for a granted profile approves its current metadata revision and keeps its default.\n" +
			"Without PROJECT the project this folder is bound to is used; without PROFILE a terminal offers the profiles not granted yet, to tick (ADR-0030).",
		Args: checkedArgs(cobra.ArbitraryArgs),
		RunE: func(cmd *cobra.Command, args []string) error {
			return a.grantCommand(cmd, args, false, agent, def)
		},
	}
	cmd.Flags().StringVar(&agent, "agent", "", "agent adapter the grant applies to; inferred from the profile (claude for a claude-subscription, the agent of each route for a gateway), refused for a git-forge profile")
	cmd.Flags().BoolVar(&def, "default", false, "make the profile the project default for its agent; the first grant for an agent is the default without it")
	return cmd
}

func (a *app) projectRevokeCommand() *cobra.Command {
	var agent string
	cmd := &cobra.Command{
		Use:   "revoke [PROJECT] [PROFILE...] [--agent NAME]",
		Short: "Remove grants; bound sandboxes fail closed at their next launch, and revoking the default promotes the only remaining grant of the agent",
		Long:  "Without PROJECT the project this folder is bound to is used; without PROFILE a terminal offers the project's grants, to tick (ADR-0030).",
		Args:  checkedArgs(cobra.ArbitraryArgs),
		RunE: func(cmd *cobra.Command, args []string) error {
			return a.grantCommand(cmd, args, true, agent, false)
		},
	}
	cmd.Flags().StringVar(&agent, "agent", "", "agent adapter the grant applies to; inferred from the profile (every agent it serves without it), refused for a git-forge profile")
	return cmd
}

// grantCommand runs `project auth allow` or `revoke` for one or more
// profiles: the project from the first argument or the folder's context,
// the profiles from the arguments or a list on a terminal (ADR-0030 D3).
// Every profile is one step; the project is shown once at the end.
func (a *app) grantCommand(cmd *cobra.Command, args []string, revoke bool, agent string, def bool) error {
	ctx := cmd.Context()
	word, running, done, prep, method := "allow", "granting", "granted", "to", controlapi.MethodProjectAuthAllow
	if revoke {
		word, running, done, prep, method = "revoke", "revoking", "revoked", "from", controlapi.MethodProjectAuthRevoke
	}
	var projectName string
	var profiles []string
	if len(args) > 0 {
		projectName, profiles = args[0], args[1:]
	} else {
		pc, err := a.resolveProject("")
		if err != nil {
			return err
		}
		if pc == nil {
			return a.needInput("the project", "its name as the first argument, or run the command in a folder bound to a project")
		}
		a.announceProject(pc)
		projectName = pc.Name
	}
	cl, err := a.connect(ctx)
	if err != nil {
		return err
	}
	defer cl.close()
	if def && len(profiles) > 1 {
		return ops.New(ops.CategoryInvalidInput, "--default names the one profile that becomes the project default; it cannot go with several profiles").
			WithRemediation("grant the profiles without --default, then `smith project auth allow " + projectName + " ALIAS --default` for the one")
	}
	if len(profiles) == 0 {
		if !a.interactive() {
			return a.needInput("the profile", "one or more profile aliases after the project name")
		}
		if profiles, err = a.chooseGrantProfiles(ctx, cl, projectName, revoke, agent); err != nil {
			return err
		}
		if len(profiles) == 0 {
			a.out().Step(ui.Skipped, "nothing selected; the grants of "+projectName+" stay as they are")
			return nil
		}
		a.sameAs(append([]string{"smith", "project", "auth", word, projectName}, profiles...)...)
	}
	var view project.GrantResult
	for i, alias := range profiles {
		t := a.out().Begin(running + " " + alias + " " + prep + " project " + projectName)
		params := controlapi.ProjectGrantParams{Name: projectName, Agent: agent, Alias: alias, Default: def}
		err := core.ChangeProjectInto(ctx, cl.Session, method, params, &view)
		if err := t.End(err, done+" "+alias+" "+prep+" project "+projectName); err != nil {
			if i > 0 {
				// The earlier profiles went through; the error says so, so
				// that the command is not simply run again as a whole.
				return ops.Coerce(err).WithRemediation(fmt.Sprintf("%d of %d profiles were %s before this failure (%s); retry with the remaining ones",
					i, len(profiles), done, strings.Join(profiles[:i], ", ")))
			}
			return err
		}
		if !a.json {
			a.stepNotes(view.Notes)
		}
	}
	if a.json {
		return cliout.WriteJSON(a.stdout, "project", view)
	}
	if a.out().Verbose() {
		a.renderProject(&view.View)
	} else {
		a.next(ui.NextItem{Command: "smith project show " + projectName, What: "the whole project"})
	}
	return nil
}

// chooseGrantProfiles offers the profiles allow or revoke can act on. For
// allow the enabled profiles not granted yet are offered, with the agent's
// global default and the git-forge profiles of the project's repository
// hosts ticked; granted and disabled ones are shown with the reason. For
// revoke the project's grants are offered.
func (a *app) chooseGrantProfiles(ctx context.Context, cl *client, projectName string, revoke bool, agent string) ([]string, error) {
	var pv project.View
	if err := core.ShowProjectInto(ctx, cl.Session, projectName, &pv); err != nil {
		return nil, err
	}
	var opts []prompt.Option
	if revoke {
		for _, g := range pv.Grants {
			detail := g.Agent
			if g.Default {
				detail += " · project default"
			}
			if g.Stale {
				detail += " · stale"
			}
			opts = append(opts, prompt.Option{Label: g.ProfileAlias, Detail: detail})
		}
		if len(opts) == 0 {
			return nil, ops.Newf(ops.CategoryPrecondition, "project %s grants no profile", projectName)
		}
	} else {
		var views []auth.View
		if err := core.ListProfilesInto(ctx, cl.Session, &views); err != nil {
			return nil, err
		}
		var defaults map[string]string
		if err := cl.call(ctx, controlapi.MethodAuthDefaultList, nil, &defaults, nil, time.Minute); err != nil {
			return nil, err
		}
		hosts := repoHosts(pv.Repos)
		available := 0
		for i := range views {
			v := &views[i]
			if v.RemovedAt != nil {
				continue
			}
			grantAgent := agent
			if grantAgent == "" {
				grantAgent = auth.AgentClaude
				if v.Kind == auth.TypeGitForge {
					grantAgent = auth.AgentAny
				}
			}
			o := profileOption(v)
			switch {
			case granted(pv.Grants, grantAgent, v.Alias):
				o.Disabled = "already granted"
			case o.Disabled != "":
			case v.Kind == auth.TypeGitForge:
				available++
				if v.GitForge != nil && hosts[strings.ToLower(v.GitForge.Host)] {
					o.Detail += " · matches the project's repositories"
					o.Selected = true
				}
			default:
				available++
				if !hasAgentGrant(pv.Grants, grantAgent) {
					o.Detail += " · becomes the " + grantAgent + " default"
				}
				o.Selected = defaults[grantAgent] == v.Alias
			}
			opts = append(opts, o)
		}
		if available == 0 {
			return nil, ops.Newf(ops.CategoryPrecondition, "no profile is left to grant to %s", projectName).
				WithRemediation("add one with `smith auth add ALIAS`, or enable a disabled one with `smith auth enable ALIAS`")
		}
	}
	question := "Profiles to grant to " + projectName
	if revoke {
		question = "Profiles to revoke from " + projectName
	}
	// The list may stay open for a while; the grants after it dial again.
	cl.release()
	idx, err := a.chooseMany(question, opts)
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(idx))
	for _, i := range idx {
		out = append(out, opts[i].Label)
	}
	return out, nil
}

func (a *app) projectApplyCommand() *cobra.Command {
	var file string
	cmd := &cobra.Command{
		Use:   "apply PROJECT --file PATH",
		Short: "Approve a repo .smith.yaml snapshot for future bindings (existing sandboxes are not rebound)",
		Long:  "The file is parsed strictly on the workstation: schema_version 1, known fields only, no anchors or tags, aliases only. The repo can request a profile and narrow the allowed set; it cannot grant anything.",
		Args:  exactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if file == "" {
				return ops.New(ops.CategoryInvalidInput, "--file PATH to the repo's .smith.yaml is required")
			}
			f, err := os.Open(filepath.Clean(file))
			if err != nil {
				return ops.Wrap(ops.CategoryInvalidInput, err, "cannot read "+file)
			}
			defer func() { _ = f.Close() }()
			data, err := readAll(f, project.MaxRepoConfigBytes+1)
			if err != nil {
				return ops.Wrap(ops.CategoryInvalidInput, err, "cannot read "+file)
			}
			if _, err := project.ParseRepoConfig(data); err != nil {
				return err
			}
			return a.projectCall(cmd, controlapi.MethodProjectAuthApply, controlapi.ProjectApplyParams{Name: args[0], Config: string(data)},
				"approving "+file+" for project "+args[0], "approved "+file+" as the repo config of project "+args[0])
		},
	}
	cmd.Flags().StringVar(&file, "file", "", "path to the repo's .smith.yaml")
	return cmd
}

func (a *app) projectExplainCommand() *cobra.Command {
	var agent, explicit string
	cmd := &cobra.Command{
		Use:   "explain PROJECT [--agent claude] [--auth-profile ALIAS]",
		Short: "Show how the profile for an agent would be resolved and authorized",
		Args:  exactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			cl, err := a.connect(ctx)
			if err != nil {
				return err
			}
			defer cl.close()
			var ex auth.Explanation
			if err := cl.call(ctx, controlapi.MethodProjectAuthExplain, controlapi.ProjectExplainParams{Name: args[0], Agent: agent, Explicit: explicit}, &ex, nil, time.Minute); err != nil {
				return err
			}
			if a.json {
				return cliout.WriteJSON(a.stdout, "auth_explain", ex)
			}
			_, err = io.WriteString(a.stdout, redact.Terminal(auth.FormatExplanation(&ex)))
			return err
		},
	}
	cmd.Flags().StringVar(&agent, "agent", "claude", "agent adapter")
	cmd.Flags().StringVar(&explicit, "auth-profile", "", "simulate an explicit --auth-profile override")
	return cmd
}
