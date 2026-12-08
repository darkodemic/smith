package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	core "github.com/darkodemic/smith/internal/client"

	"github.com/spf13/cobra"

	"github.com/darkodemic/smith/internal/agentsetup"
	"github.com/darkodemic/smith/internal/auth"
	"github.com/darkodemic/smith/internal/backend"
	"github.com/darkodemic/smith/internal/bindings"
	"github.com/darkodemic/smith/internal/cliout"
	"github.com/darkodemic/smith/internal/cliout/prompt"
	"github.com/darkodemic/smith/internal/cliout/ui"
	"github.com/darkodemic/smith/internal/config"
	"github.com/darkodemic/smith/internal/controlapi"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/project"
	"github.com/darkodemic/smith/internal/repos"
	"github.com/darkodemic/smith/internal/store"
)

// jsonRoundTrip converts a loosely typed control result into T.
func jsonRoundTrip[T any](v any) (T, error) {
	var out T
	b, err := json.Marshal(v)
	if err != nil {
		return out, err
	}
	return out, json.Unmarshal(b, &out)
}

func (a *app) projectCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "project",
		Short: "Trusted projects and the auth profiles they may use",
		Long:  "A project is registered on the workstation by the operator. The repo's .smith.yaml may ask for a profile and narrow the choice; only a host grant authorizes one.",
	}
	authCmd := &cobra.Command{Use: "auth", Short: "Grants, approved repo config and resolution explain"}
	authCmd.AddCommand(a.projectAllowCommand(), a.projectRevokeCommand(), a.projectApplyCommand(), a.projectExplainCommand())
	repoCmd := &cobra.Command{Use: "repo", Short: "The repositories a project's sandboxes clone into /workspace"}
	repoCmd.AddCommand(a.projectRepoAddCommand(), a.projectRepoRemoveCommand())
	cmd.AddCommand(a.projectAddCommand(), a.projectListCommand(), a.projectShowCommand(), a.projectUseCommand(), a.projectSetCommand(), authCmd, repoCmd)
	return cmd
}

// projectUseCommand binds a folder to a project (ADR-0018 D1). The binding
// lives in the operator's own bindings file, never in the repository.
func (a *app) projectUseCommand() *cobra.Command {
	var dir string
	var clear bool
	cmd := &cobra.Command{
		Use:   "use [NAME] [--dir PATH] [--clear]",
		Short: "Bind a folder to a project, so commands run there act on it; without NAME show which project applies here",
		Long: "The binding is written to ~/.config/smith/bindings.yaml (SMITH_BINDINGS overrides the path), never into the repository, and applies to the folder and every folder below it; " +
			"the closest bound ancestor wins. It records the --remote in effect and applies only under the same one.\n" +
			"Where it applies, `smith up`, `smith create` and `smith list` use the project, and sandbox commands accept a number (`smith attach 2`) or no name at all when the project has one sandbox. " +
			"--project and SMITH_PROJECT take precedence over a binding.",
		Args: optionalArg,
		RunE: func(cmd *cobra.Command, args []string) error {
			target := dir
			if target == "" {
				wd, err := workingDir()
				if err != nil {
					return ops.Wrap(ops.CategoryPrecondition, err, "cannot determine the working directory")
				}
				target = wd
			}
			canon, err := bindings.CanonicalDir(target)
			if err != nil {
				return err
			}
			switch {
			case clear && len(args) > 0:
				return ops.New(ops.CategoryInvalidInput, "--clear takes no project name")
			case clear:
				return a.clearBinding(canon)
			case len(args) == 0:
				if dir != "" {
					return ops.New(ops.CategoryInvalidInput, "--dir needs a project NAME to bind, or --clear")
				}
				return a.showProjectContext(canon)
			}
			return a.bindProject(cmd.Context(), canon, args[0])
		},
	}
	cmd.Flags().StringVar(&dir, "dir", "", "folder to bind or clear (default: the working directory)")
	cmd.Flags().BoolVar(&clear, "clear", false, "remove the binding of the folder")
	return cmd
}

// bindProject verifies that the project exists on the daemon in effect and
// records the binding.
func (a *app) bindProject(ctx context.Context, dir, name string) error {
	if !project.ValidName(name) {
		return ops.Newf(ops.CategoryInvalidInput, "project name %q is not valid", name)
	}
	cl, err := a.connect(ctx)
	if err != nil {
		return err
	}
	var view project.View
	t := a.out().Begin("looking up project " + name)
	err = core.ShowProjectInto(ctx, cl.Session, name, &view)
	cl.close()
	if err != nil {
		return t.End(err, "")
	}
	t.Discard()
	path := bindings.DefaultPath()
	f, err := bindings.Load(path)
	if err != nil {
		return err
	}
	previous := f.Set(dir, name, a.remote)
	if err := f.Save(path); err != nil {
		return err
	}
	entry := bindings.Entry{Dir: dir, Project: name, Remote: a.remote}
	if a.json {
		return cliout.WriteJSON(a.stdout, "project_binding", map[string]any{"binding": entry, "previous": previous, "file": path})
	}
	line := "bound " + tildePath(dir) + " to project " + name
	if a.remote != "" {
		line += " on remote " + a.remote
	}
	if previous != "" && previous != name {
		line += " (was " + previous + ")"
	}
	u := a.out()
	u.Step(ui.OK, line)
	u.Detail("recorded in " + tildePath(path))
	a.next(ui.NextItem{Command: "smith up", What: "a new sandbox of " + name + ", run in " + tildePath(dir) + " or below"})
	return nil
}

func (a *app) clearBinding(dir string) error {
	path := bindings.DefaultPath()
	f, err := bindings.Load(path)
	if err != nil {
		return err
	}
	e, ok := f.Clear(dir, a.remote)
	if !ok {
		err := ops.Newf(ops.CategoryNotFound, "%s has no binding of its own", tildePath(dir))
		if parent, found := f.Lookup(dir, a.remote); found {
			return err.WithRemediation("the binding that applies here belongs to " + tildePath(parent.Dir) + "; clear it there with `smith project use --clear --dir " + parent.Dir + "`")
		}
		return err
	}
	if err := f.Save(path); err != nil {
		return err
	}
	if a.json {
		return cliout.WriteJSON(a.stdout, "project_binding", map[string]any{"cleared": e, "file": path})
	}
	a.out().Step(ui.OK, "removed the binding of "+tildePath(dir)+" to project "+e.Project)
	return nil
}

// showProjectContext reports the project that applies in dir and why.
func (a *app) showProjectContext(dir string) error {
	pc, err := a.resolveProject("")
	if err != nil {
		return err
	}
	if a.json {
		return cliout.WriteJSON(a.stdout, "project_context", map[string]any{"dir": dir, "context": pc, "file": bindings.DefaultPath()})
	}
	if pc == nil {
		a.out().Info("no project applies in " + tildePath(dir))
		a.next(ui.NextItem{Command: "smith project use NAME", What: "bind this folder to a project"})
		return nil
	}
	a.out().KeyValues([][2]string{{"project", pc.Name}, {"source", pc.Source}})
	return nil
}

// projectSetCommand edits a project's create defaults (ADR-0018 D2).
func (a *app) projectSetCommand() *cobra.Command {
	var agentName, model, setupName, profile, terminalName, egress, memoryMax, rotation, autoContinue, strategy string
	var unset []string
	cmd := &cobra.Command{
		Use:   "set NAME [--agent A] [--model M] [--setup S] [--profile P] [--terminal T] [--egress MODE] [--memory-max SIZE] [--rotation on|off] [--unset FIELD]...",
		Short: "Set the defaults new sandboxes of a project get, and the project's account rotation",
		Long: "A flag given to `smith create` or `smith up` always wins over these; the configuration's sandbox_defaults apply to what neither sets. " +
			"The model follows the project's default agent: a sandbox created with another --agent does not inherit it. " +
			"The agent setup applies whatever agent the sandbox runs. " +
			"The terminal (ADR-0038) applies to new interactive sandboxes; an existing sandbox keeps the terminal it was created with.\n" +
			"Account rotation (ADR-0026 D8) is off unless the project turns it on with --rotation on: an agent whose claude.ai login runs full then moves, at the end of a turn, to another login the project is granted, " +
			"and a turn a usage limit interrupted is continued there. It applies to running sandboxes too; `smith agent rotation` sets one sandbox apart.\n" +
			"--unset FIELD (agent, model, setup, profile, terminal, egress, memory-max, rotation, auto-continue, rotation-strategy; repeatable) removes a setting. " +
			"Without any flag a terminal asks which setting to change and for its value (ADR-0030).",
		Args: exactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(unset) == 0 && !anyFlagChanged(cmd, projectSettingFlags...) {
				if err := a.askProjectSetting(cmd, args[0]); err != nil {
					return err
				}
			}
			params := controlapi.ProjectSetParams{Name: args[0], Unset: unset}
			strFlag := func(name string, v string) *string {
				if cmd.Flags().Changed(name) {
					return &v
				}
				return nil
			}
			params.Agent = strFlag("agent", agentName)
			params.Model = strFlag("model", model)
			params.Setup = strFlag("setup", setupName)
			params.Profile = strFlag("profile", profile)
			params.Terminal = strFlag("terminal", terminalName)
			params.Egress = strFlag("egress", egress)
			if cmd.Flags().Changed("memory-max") {
				size, err := config.ParseByteSize(memoryMax)
				if err != nil {
					return ops.Wrap(ops.CategoryInvalidInput, err, "--memory-max: "+err.Error())
				}
				b := int64(size)
				params.MemoryMax = &b
			}
			var err error
			if params.Rotation, err = onOffFlag(cmd, "rotation", rotation); err != nil {
				return err
			}
			if params.AutoContinue, err = onOffFlag(cmd, "auto-continue", autoContinue); err != nil {
				return err
			}
			params.RotationStrategy = strFlag("rotation-strategy", strategy)
			if err := a.projectCall(cmd, controlapi.MethodProjectSet, params, "updating the settings of "+args[0], "updated the settings of "+args[0]); err != nil {
				return err
			}
			if params.Rotation != nil && *params.Rotation {
				a.warnRotationRisk()
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&agentName, "agent", "", "default agent adapter: claude, codex or fake")
	cmd.Flags().StringVar(&model, "model", "", "default model of the project's agent, passed to it verbatim; with a gateway profile a role name (opus, sonnet, haiku) or one of the profile's models")
	cmd.Flags().StringVar(&setupName, "setup", "", "default agent setup of new sandboxes (published with smith setup push)")
	cmd.Flags().StringVar(&profile, "profile", "", "default trust profile: container-interactive, container-headless or vm (vm-isolated; needs backends.qemu.enabled in the configuration)")
	cmd.Flags().StringVar(&terminalName, "terminal", "", "default terminal of new interactive sandboxes: herdr-tui or herdr-core (without one, terminal.provider of the configuration)")
	cmd.Flags().StringVar(&egress, "egress", "", "default egress mode: allowlist or public (public still needs egress.mode: public in the configuration)")
	cmd.Flags().StringVar(&memoryMax, "memory-max", "", "default per-sandbox memory limit, e.g. 8GiB (may only tighten the configuration)")
	cmd.Flags().StringVar(&rotation, "rotation", "", "account rotation of the project's sandboxes across its claude.ai logins: on or off (default); in a gray zone of Anthropic's terms of use, at your own risk")
	cmd.Flags().StringVar(&autoContinue, "auto-continue", "", "continue a turn a usage limit interrupted after rotation, when rotation is on: on (default) or off")
	cmd.Flags().StringVar(&strategy, "rotation-strategy", "", "best (default: the login with the most room) or consume-first (the login whose week resets soonest first)")
	cmd.Flags().StringArrayVar(&unset, "unset", nil, "remove a setting: agent, model, setup, profile, terminal, egress, memory-max, rotation, auto-continue or rotation-strategy (repeatable)")
	return cmd
}

func onOff(b bool) string {
	if b {
		return "on"
	}
	return "off"
}

// onOffFlag reads an on|off flag; nil when it was not given.
func onOffFlag(cmd *cobra.Command, name, v string) (*bool, error) {
	if !cmd.Flags().Changed(name) {
		return nil, nil
	}
	switch v {
	case "on":
		on := true
		return &on, nil
	case "off":
		off := false
		return &off, nil
	}
	return nil, usageError(cmd, fmt.Errorf("--%s %q: must be on or off", name, v))
}

// defaultsLine renders a project's create defaults for show.
func defaultsLine(d store.ProjectDefaults) string {
	if d.IsZero() {
		return ""
	}
	var parts []string
	add := func(k, v string) {
		if v != "" {
			parts = append(parts, k+" "+v)
		}
	}
	add("agent", d.Agent)
	add("model", d.Model)
	add("setup", d.Setup)
	add("profile", d.Profile)
	add("terminal", d.Terminal)
	add("egress", d.Egress)
	if d.MemoryMax > 0 {
		add("memory-max", config.ByteSize(d.MemoryMax).String())
	}
	return strings.Join(parts, ", ")
}

func (a *app) projectAddCommand() *cobra.Command {
	var rf repoFlags
	var requiresWorkflows bool
	cmd := &cobra.Command{
		Use:   "add NAME",
		Short: "Register a trusted project with its repositories",
		Long: "Repositories are given as --repo URL[#REF] (repeatable; NAME=URL resolves two repositories with the same last path segment) or scanned with --repos-from-path DIR, " +
			"whose ssh origins are rewritten to https. Every sandbox created for the project clones them into /workspace/<name>; --primary names the one whose .smith.yaml the project reads.",
		Args: exactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			list, err := rf.resolveWith(cmd.Context(), a)
			if err != nil {
				return err
			}
			done := "registered project " + args[0]
			if n := len(list); n > 0 {
				done += fmt.Sprintf(" with %d %s", n, plural(n, "repository", "repositories"))
			}
			return a.projectCall(cmd, controlapi.MethodProjectAdd, controlapi.ProjectAddParams{Name: args[0], Repos: wireRepos(list), NoRepoLimit: rf.noLimit, RequiresWorkflows: requiresWorkflows},
				"registering project "+args[0], done,
				ui.NextItem{Command: "smith project use " + args[0], What: "bind the current folder to it, so smith up there creates its sandboxes"},
				ui.NextItem{Command: "smith project auth allow " + args[0] + " PROFILE", What: "let its agents use an auth profile"})
		},
	}
	rf.bind(cmd, true)
	cmd.Flags().BoolVar(&requiresWorkflows, "requires-workflows", false, "the project's git token must carry the GitHub Workflows permission; project auth allow then refuses a git-forge profile created without --allow-workflows")
	return cmd
}

func (a *app) projectRepoAddCommand() *cobra.Command {
	var primary bool
	cmd := &cobra.Command{
		Use:   "add PROJECT REPO",
		Short: "Append a repository (URL[#REF] or NAME=URL[#REF]) to a project; existing sandboxes are not changed",
		Args:  exactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			spec, err := repos.ParseFlag(args[1])
			if err != nil {
				return err
			}
			return a.projectCall(cmd, controlapi.MethodProjectRepoAdd, controlapi.ProjectRepoAddParams{Name: args[0], Repo: controlapi.ProjectRepo{Name: spec.Name, URL: spec.URL, Ref: spec.Ref, Primary: primary}},
				"adding "+spec.URL+" to project "+args[0], "added "+spec.URL+" to project "+args[0])
		},
	}
	cmd.Flags().BoolVar(&primary, "primary", false, "make it the primary repository")
	return cmd
}

func (a *app) projectRepoRemoveCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "remove PROJECT NAME",
		Short: "Remove a repository by its /workspace name; removing the primary promotes the first remaining one",
		Args:  exactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			return a.projectCall(cmd, controlapi.MethodProjectRepoRemove, controlapi.ProjectRepoRemoveParams{Name: args[0], RepoName: args[1]},
				"removing repository "+args[1]+" from project "+args[0], "removed repository "+args[1]+" from project "+args[0])
		},
	}
}

func (a *app) projectListCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "List trusted projects",
		Args:  noArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			cl, err := a.connect(ctx)
			if err != nil {
				return err
			}
			defer cl.close()
			var views []project.View
			if err := core.ListProjectsInto(ctx, cl.Session, &views); err != nil {
				return err
			}
			if a.json {
				return cliout.WriteJSON(a.stdout, "projects", views)
			}
			rows := make([][]string, 0, len(views))
			for _, v := range views {
				var grants []string
				for _, g := range v.Grants {
					s := g.Agent + ":" + g.ProfileAlias
					if g.Default {
						s += "*"
					}
					if g.Stale {
						s += "!"
					}
					grants = append(grants, s)
				}
				approved := "-"
				if v.ApprovedConfigDigest != "" {
					approved = strings.TrimPrefix(v.ApprovedConfigDigest, "sha256:")[:12]
				}
				rows = append(rows, []string{v.Name, fmt.Sprint(v.PolicyRevision), fmt.Sprint(len(v.Repos)), strings.Join(grants, " "), approved})
			}
			if len(rows) == 0 {
				a.out().Info("no projects")
				a.next(ui.NextItem{Command: "smith project add NAME", What: "register one"})
				return nil
			}
			st := a.out().OutStyle()
			a.out().Table([]string{"PROJECT", "REV", "REPOS", "GRANTS (*default !stale)", "REPO CONFIG"}, rows, func(_, col int, cell string) string {
				if col == 0 {
					return st.Cyan(cell)
				}
				return cell
			}, ui.TableOptions{DropFirst: []int{4}})
			return nil
		},
	}
}

func (a *app) projectShowCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "show NAME",
		Short: "Show a project's repositories, grants, create defaults and approved repo config",
		Args:  exactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return a.projectCall(cmd, controlapi.MethodProjectShow, controlapi.ProjectNameParams{Name: args[0]}, "", "")
		},
	}
}

// projectCall runs one project method and prints the project view every
// one of them answers with. A mutation is a step of its own (running,
// done) followed by what it decided on its own, such as a default that
// moved; show has none. next closes the output.
func (a *app) projectCall(cmd *cobra.Command, method string, params any, running, done string, next ...ui.NextItem) error {
	ctx := cmd.Context()
	cl, err := a.connect(ctx)
	if err != nil {
		return err
	}
	defer cl.close()
	var view project.GrantResult
	var t *ui.Task
	if running != "" {
		t = a.out().Begin(running)
	}
	err = core.ChangeProjectInto(ctx, cl.Session, method, params, &view)
	if t != nil {
		err = t.End(err, done)
	}
	if err != nil {
		return err
	}
	if a.json {
		return cliout.WriteJSON(a.stdout, "project", view)
	}
	a.stepNotes(view.Notes)
	// After a change the step line is the result (ADR-0030 D7); the whole
	// project is for `show`, and for -v.
	if running == "" || a.out().Verbose() {
		a.renderProject(&view.View)
	} else {
		next = append(next, ui.NextItem{Command: "smith project show " + view.Name, What: "the whole project"})
	}
	a.next(next...)
	return nil
}

// renderProject prints a project view on stdout: its fields, then its
// repositories and its grants as tables. An empty list is a remark on
// stderr instead.
func (a *app) renderProject(view *project.View) {
	u := a.out()
	st := u.OutStyle()
	pairs := [][2]string{{"project", view.Name}, {"id", view.ID}, {"policy revision", fmt.Sprint(view.PolicyRevision)}}
	if view.TrustDomain != "" {
		// Recorded by releases that still had --trust-domain; nothing reads it.
		pairs = append(pairs, [2]string{"trust domain", view.TrustDomain})
	}
	if view.RequiresWorkflows {
		pairs = append(pairs, [2]string{"requires workflows", "yes: git-forge grants need workflows=write"})
	}
	if view.ApprovedConfigDigest != "" {
		pairs = append(pairs, [2]string{"approved repo config", view.ApprovedConfigDigest})
	}
	if line := defaultsLine(view.Defaults); line != "" {
		pairs = append(pairs, [2]string{"create defaults", line})
	}
	if r := view.Rotation; r != nil {
		line := "off"
		if r.Enabled {
			line = "on (strategy " + r.Strategy + ", automatic continue " + onOff(r.AutoContinue) + ")"
		}
		pairs = append(pairs, [2]string{"rotation", line})
		if r.Enabled {
			pool := "none: grant two or more claude.ai logins with `smith project auth allow`"
			switch len(view.RotationPool) {
			case 0:
			case 1:
				pool = view.RotationPool[0] + " (one login: nowhere to rotate to)"
			default:
				pool = strings.Join(view.RotationPool, ", ")
			}
			pairs = append(pairs, [2]string{"rotation pool", pool})
		}
	}
	a.out().KeyValues(pairs)
	if len(view.Repos) == 0 {
		u.Info("no repositories: sandboxes of this project start with an empty /workspace (add some with `smith project repo add`)")
	} else {
		repoRows := make([][]string, 0, len(view.Repos))
		for _, r := range view.Repos {
			primary := ""
			if r.Primary {
				primary = "*"
			}
			repoRows = append(repoRows, []string{primary, r.Name, r.URL, r.Ref})
		}
		fmt.Fprintf(a.stdout, "\n%s\n", st.Bold(fmt.Sprintf("repositories (%d)", len(view.Repos))))
		a.out().Table([]string{"PRIMARY", "NAME", "URL", "REF"}, repoRows, func(_, col int, cell string) string {
			if col == 1 {
				return st.Cyan(cell)
			}
			return cell
		})
	}
	if len(view.Grants) == 0 {
		u.Info("no grants: agents of this project cannot select any profile yet")
		return
	}
	rows := make([][]string, 0, len(view.Grants))
	for _, g := range view.Grants {
		flags := []string{}
		if g.Default {
			flags = append(flags, "default")
		}
		if g.Stale {
			flags = append(flags, "stale: re-approve")
		}
		if !g.Enabled {
			flags = append(flags, "disabled")
		}
		agent := g.Agent
		if agent == auth.AgentAny {
			agent = "* (sandbox-wide git)"
		}
		rows = append(rows, []string{agent, g.ProfileAlias, fmt.Sprintf("%d/%d", g.ProfileRevision, g.CurrentRevision), strings.Join(flags, ", ")})
	}
	fmt.Fprintf(a.stdout, "\n%s\n", st.Bold(fmt.Sprintf("grants (%d)", len(view.Grants))))
	a.out().Table([]string{"AGENT", "PROFILE", "APPROVED/CURRENT REV", "FLAGS"}, rows, func(_, col int, cell string) string {
		switch {
		case col == 1:
			return st.Cyan(cell)
		case col != 3:
			return cell
		case strings.Contains(cell, "stale"):
			return st.Yellow(cell)
		case strings.Contains(cell, "disabled"):
			return st.Dim(cell)
		}
		return st.Green(cell)
	})
}

// projectSettingFlags are the settings `project set` changes.
var projectSettingFlags = []string{"agent", "model", "setup", "profile", "terminal", "egress", "memory-max", "rotation", "auto-continue", "rotation-strategy"}

func anyFlagChanged(cmd *cobra.Command, names ...string) bool {
	for _, n := range names {
		if cmd.Flags().Changed(n) {
			return true
		}
	}
	return false
}

// askProjectSetting asks which setting of a project to change and for its
// value, and sets the flag as if it had been typed (ADR-0030 D3).
func (a *app) askProjectSetting(cmd *cobra.Command, name string) error {
	if !a.interactive() {
		return a.needInput("a setting", "one of --agent, --model, --setup, --profile, --terminal, --egress, --memory-max, --rotation, --auto-continue, --rotation-strategy or --unset")
	}
	fields := []prompt.Option{
		{Label: "agent", Detail: "default agent adapter of new sandboxes"},
		{Label: "model", Detail: "default model of the project's agent"},
		{Label: "setup", Detail: "default agent setup of new sandboxes"},
		{Label: "profile", Detail: "default trust profile: container-interactive, container-headless or vm"},
		{Label: "terminal", Detail: "default terminal of interactive sandboxes: herdr-tui or herdr-core"},
		{Label: "egress", Detail: "default egress mode: allowlist or public"},
		{Label: "memory-max", Detail: "default per-sandbox memory limit, e.g. 8GiB"},
		{Label: "rotation", Detail: "account rotation across the project's claude.ai logins"},
		{Label: "auto-continue", Detail: "continue a turn a usage limit interrupted, after rotation"},
		{Label: "rotation-strategy", Detail: "best (most room) or consume-first (soonest reset first)"},
	}
	i, err := a.choose("Setting of "+name, fields, 0)
	if err != nil {
		return err
	}
	field := fields[i].Label
	var value string
	pick := func(question string, opts ...prompt.Option) error {
		j, err := a.choose(question, opts, 0)
		if err == nil {
			value = opts[j].Label
		}
		return err
	}
	switch field {
	case "agent":
		err = pick("Default agent", adapterOptions()...)
	case "profile":
		err = pick("Default trust profile", profileOptions()...)
	case "terminal":
		err = pick("Default terminal", terminalOptions()...)
	case "egress":
		err = pick("Default egress mode", prompt.Option{Label: "allowlist", Detail: "only the allowlisted hosts, through the proxy"}, prompt.Option{Label: "public", Detail: "everything, through the proxy (needs egress.mode: public in the configuration)"})
	case "rotation", "auto-continue":
		err = pick(fields[i].Detail, prompt.Option{Label: "on"}, prompt.Option{Label: "off"})
	case "rotation-strategy":
		err = pick("Rotation strategy", prompt.Option{Label: "best", Detail: "the login with the most room"}, prompt.Option{Label: "consume-first", Detail: "the login whose week resets soonest first"})
	case "setup":
		var views []agentsetup.View
		if err = a.callOnce(cmd.Context(), controlapi.MethodSetupList, nil, &views); err == nil {
			if len(views) == 0 {
				return ops.New(ops.CategoryPrecondition, "no agent setup is published yet").WithRemediation("publish one with `smith setup push NAME`")
			}
			err = pick("Default agent setup", setupOptions(views, false)...)
		}
	case "model":
		value, err = a.input("Default model of the project's agent", "")
	case "memory-max":
		value, err = a.input("Memory limit of a sandbox, e.g. 8GiB", "")
	}
	if err != nil {
		return err
	}
	if err := cmd.Flags().Set(field, value); err != nil {
		return ops.Wrap(ops.CategoryInvalidInput, err, "--"+field+": "+err.Error())
	}
	a.sameAs("smith", "project", "set", name, "--"+field, value)
	return nil
}

// terminalOptions lists the terminal providers for the setting picker.
func terminalOptions() []prompt.Option {
	return []prompt.Option{
		{Label: config.TerminalHerdrTUI, Detail: "Herdr TUI server; attach with the herdr client or over SSH"},
		{Label: config.TerminalHerdrCore, Detail: "herdr-core server; attach with hc or the Herdr app, or over SSH"},
	}
}

// profileOptions lists the trust profiles for the setting picker and the
// completion, the VM one under its short alias.
func profileOptions() []prompt.Option {
	return []prompt.Option{
		{Label: string(backend.ProfileInteractive), Detail: "container with SSH access and a Herdr terminal"},
		{Label: string(backend.ProfileHeadless), Detail: "container without SSH access, the agent runs alone"},
		{Label: "vm", Detail: "virtual machine with its own kernel and Docker (vm-isolated; needs backends.qemu.enabled)"},
	}
}
