package main

import (
	"context"
	"fmt"
	"net/url"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	core "github.com/darkodemic/smith/internal/client"

	"github.com/spf13/cobra"

	"github.com/darkodemic/smith/internal/auth"
	"github.com/darkodemic/smith/internal/backend"
	"github.com/darkodemic/smith/internal/bindings"
	"github.com/darkodemic/smith/internal/cliout"
	"github.com/darkodemic/smith/internal/cliout/prompt"
	"github.com/darkodemic/smith/internal/cliout/ui"
	"github.com/darkodemic/smith/internal/config"
	"github.com/darkodemic/smith/internal/controlapi"
	"github.com/darkodemic/smith/internal/localrepo"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/project"
	"github.com/darkodemic/smith/internal/repos"
	"github.com/darkodemic/smith/internal/sandbox"
	"github.com/darkodemic/smith/internal/store"
)

// runningWarnThreshold is the number of running sandboxes of one project
// from which `smith up` warns before adding another (ADR-0018 D4).
const runningWarnThreshold = 3

// upFlags are the choices of `smith up`.
type upFlags struct {
	project     string
	agent       string
	model       string
	setup       string
	noSetup     bool
	profile     string
	terminal    string
	egress      string
	memoryMax   string
	authProfile string
	rotation    string
	task        taskFlags
	// hasTask is set once --task or --task-file resolved to a first prompt.
	hasTask  bool
	noAttach bool
	attach   attachFlags
	local    localFlags
}

// upCommand is the everyday entry point (ADR-0018 D4): a new sandbox of the
// context project, started with a fresh conversation, attached at once.
func (a *app) upCommand() *cobra.Command {
	var f upFlags
	cmd := &cobra.Command{
		Use:   "up [NAME]",
		Short: "Create, start and attach a new sandbox of the project this folder is bound to",
		Long: "The project comes from --project, SMITH_PROJECT or the folder's `smith project use` binding; the sandbox is named NAME, or <project>-<n> without one, and gets the project's repositories, grants and create defaults (`smith project set`). " +
			"It always starts a new sandbox with a new conversation; --task (or --task-file) is its first prompt, and without one the agent starts and waits. Go back to an earlier sandbox with `smith attach NAME` or `smith attach N`.\n" +
			"The terminal is attached right away, except with --no-attach, with --json, or when stdin or stdout is not a terminal. " +
			"In a folder without a project, on a terminal, up offers to run `smith init` first.\n" +
			"In a bound folder every git checkout of the folder is transferred from its local state over the sandbox's SSH alias before the agent starts (ADR-0019): " +
			"all branches, tags and remote-tracking branches, the current branch checked out, uncommitted changes of tracked files unless --no-dirty, " +
			"and untracked files unless --no-untracked; ignored files never. A checkout with an origin keeps it, so the agent can push and open a pull request; " +
			"otherwise `smith fetch N` brings the agent's commits back. A folder without any git checkout is uploaded file by file over SFTP (.gitignore applies), " +
			"and `smith fetch N` writes its state in the sandbox next to it as <folder>.smith-<sandbox>/.",
		Args: optionalArg,
		RunE: func(cmd *cobra.Command, args []string) error {
			return a.runUp(cmd.Context(), args, f)
		},
	}
	cmd.Flags().StringVar(&f.project, "project", "", "project to create the sandbox for (default: the project context)")
	cmd.Flags().StringVar(&f.agent, "agent", "", "agent adapter: fake, claude or codex (default: the project's default agent)")
	cmd.Flags().StringVar(&f.model, "model", "", "model a new conversation starts with (default: the project's, else sandbox_defaults.agent_model.<agent>); a resumed conversation keeps the model it last used; with a gateway profile a role name (opus, sonnet, haiku) or one of the profile's models")
	cmd.Flags().StringVar(&f.setup, "setup", "", "agent setup NAME or NAME@REV (default: the project's, then the repository's request, then smith setup default)")
	cmd.Flags().BoolVar(&f.noSetup, "no-setup", false, "give the sandbox no agent setup, whatever the project or the default say")
	cmd.Flags().StringVar(&f.profile, "profile", "", "trust profile: container-interactive, container-headless or vm (default: the project's, else the configuration's)")
	cmd.Flags().StringVar(&f.terminal, "terminal", "", "terminal of an interactive sandbox: herdr-tui or herdr-core (default: the project's, else terminal.provider of the configuration); a sandbox keeps the one it was created with")
	cmd.Flags().StringVar(&f.egress, "egress", "", "egress mode through the proxy: allowlist or public (default: the project's, else the configuration's)")
	cmd.Flags().StringVar(&f.memoryMax, "memory-max", "", "per-sandbox memory limit, e.g. 8GiB (default: the project's; may only tighten the configuration)")
	cmd.Flags().StringVar(&f.authProfile, "auth-profile", "", "explicit auth profile for the agent (must be granted to the project)")
	cmd.Flags().StringVar(&f.rotation, "rotation", "", "account rotation of this sandbox across the project's claude.ai logins, over the project's setting: on or off (default: the project's)")
	f.task.bind(cmd)
	cmd.Flags().BoolVar(&f.noAttach, "no-attach", false, "create and start only; print how to attach")
	f.attach.bind(cmd, false)
	f.local.bind(cmd)
	return cmd
}

func (a *app) runUp(ctx context.Context, args []string, f upFlags) error {
	var name string
	if len(args) == 1 {
		name = args[0]
		if err := sandbox.ValidateName(name); err != nil {
			// Until 2026-10-29 the argument of up was the task; a task
			// typed out of habit lands here, so the refusal says where it
			// goes now.
			e := ops.Coerce(err)
			return e.WithRemediation(e.Remediation + "; the argument of smith up is the sandbox name, a task goes into --task \"...\" or --task-file")
		}
	}
	task, err := f.task.resolve()
	if err != nil {
		return err
	}
	f.hasTask = task != ""
	attach := !f.noAttach && !a.json && interactiveTerminal()
	if err := f.attach.validateFlags(); err != nil {
		return err
	}
	if attach {
		// The key is checked before anything is created: a sandbox that
		// cannot be attached to is not what up promised.
		if err := checkIdentity(f.attach.export.identity); err != nil {
			return err
		}
	}
	req := sandbox.CreateRequest{Name: name, Adapter: f.agent, Model: f.model, Setup: f.setup, NoSetup: f.noSetup, Profile: f.profile, Terminal: f.terminal, Egress: f.egress, Task: task, Rotation: f.rotation}
	if f.memoryMax != "" {
		size, err := config.ParseByteSize(f.memoryMax)
		if err != nil {
			return ops.Wrap(ops.CategoryInvalidInput, err, "--memory-max: "+err.Error())
		}
		req.MemoryMax = size
	}
	pc, err := a.resolveProject(f.project)
	if err != nil {
		return err
	}
	if pc == nil {
		if pc, err = a.offerInit(ctx); err != nil {
			return err
		}
	}
	a.announceProject(pc)
	req.Project = pc.Name

	cl, err := a.connect(ctx)
	if err != nil {
		return err
	}
	defer cl.close()
	a.checkSyncSetups(ctx, cl)
	var rows []sandbox.Summary
	if err := core.ListSandboxesInto(ctx, cl.Session, &rows); err != nil {
		return err
	}
	var running []string
	for _, r := range projectRows(rows, pc.Name) {
		if r.Runtime == string(sandbox.RuntimeRunning) {
			running = append(running, r.Name)
		}
	}
	if len(running) >= runningWarnThreshold {
		a.out().Note(fmt.Sprintf("project %s already has %d running sandboxes (%s); stop the ones you are done with (`smith stop N`)",
			pc.Name, len(running), strings.Join(running, ", ")))
	}
	// The bound folder's checkouts and files travel from their local state
	// (ADR-0019); they are inspected before anything is created, so a
	// folder the transfer cannot handle costs no sandbox.
	src, err := a.localSourcesOf(ctx, cl, pc)
	if err != nil {
		return err
	}
	if !src.empty() {
		if err := checkIdentity(f.attach.export.identity); err != nil {
			return err
		}
	}
	var info sandbox.SandboxInfo
	if err := a.createStep(ctx, cl, req, &info); err != nil {
		if e := ops.Coerce(err); name != "" && e.Category == ops.CategoryConflict && e.Remediation == "" {
			return e.WithRemediation("up always makes a new sandbox: go back to this one with `smith attach " + name + "`, or pick another name")
		}
		return err
	}
	name = info.Sandbox.Name
	ref := shortRef(name, pc)
	if !src.empty() {
		if err := a.upWithLocal(ctx, cl, &info, f, src, pc); err != nil {
			return err
		}
	} else {
		a.nothingToTransfer(src)
		t := a.out().Begin("starting " + name)
		err := cl.call(ctx, controlapi.MethodSandboxStart, controlapi.StartParams{Name: name, AuthProfile: f.authProfile}, &info, a.progressPrinter(), lifecycleTimeout)
		if err != nil {
			return t.End(ops.Coerce(err).WithRemediation(firstNonEmpty(ops.Coerce(err).Remediation, "the sandbox "+name+" was created; fix the cause and run `smith start "+ref+"`")), "")
		}
		t.Done("started " + name + agentStarted(&info, task != ""))
		a.describeCommitSigning(&info)
	}
	a.syncHerdr(ctx, cl, nil)
	cl.close()
	next := []ui.NextItem{{Command: "smith attach " + ref, What: "back to this sandbox later"}}
	if !src.empty() {
		next = append(next, ui.NextItem{Command: "smith fetch " + ref, What: "bring the agent's work home"})
	}
	next = append(next, ui.NextItem{Command: "smith stop " + ref, What: "stop it when you are done"})
	if !attach {
		if a.json {
			return a.renderInfo("sandbox", &info)
		}
		a.next(next...)
		return nil
	}
	a.next(next...)
	return a.attachSandbox(ctx, name, f.attach)
}

// nothingToTransfer says why /workspace gets nothing from the local side
// (ADR-0019 decision C: an empty sandbox is fine, but visible).
func (a *app) nothingToTransfer(src *localSources) {
	switch {
	case src.dir == "":
		return
	case src.folder != nil:
		a.out().Info("nothing to transfer: " + tildePath(src.dir) + " has no files the sandbox would get")
	}
}

// agentStarted completes a step line about the agent: " (claude, new
// conversation, task handed over)".
func agentStarted(info *sandbox.SandboxInfo, task bool) string {
	if info.Agent == nil || info.Agent.Adapter == "" {
		return ""
	}
	parts := []string{info.Agent.Adapter, "new conversation"}
	if task {
		parts = append(parts, "task handed over")
	}
	return " (" + strings.Join(parts, ", ") + ")"
}

// upWithLocal starts the new sandbox without its agent, transfers what the
// bound folder holds and only then starts the agent, so its first prompt
// already sees the code (ADR-0019 D2). A failure after the start leaves the
// runtime up without the agent and says how to go on.
func (a *app) upWithLocal(ctx context.Context, cl *client, info *sandbox.SandboxInfo, f upFlags, src *localSources, pc *projectContext) error {
	name := info.Sandbox.Name
	ref := shortRef(name, pc)
	u := a.out()
	if !backend.Profile(info.Sandbox.Profile).Interactive() {
		return ops.Newf(ops.CategoryPrecondition, "%s runs the %s profile, which has no SSH access to transfer the local folder through", name, info.Sandbox.Profile).
			WithRemediation("local repositories and folders need the " + string(backend.ProfileInteractive) + " profile; remove the sandbox with `smith destroy " + name + " --purge`")
	}
	t := u.Begin("starting the runtime")
	if err := cl.call(ctx, controlapi.MethodSandboxStart, controlapi.StartParams{Name: name, NoAgent: true}, info, a.progressPrinter(), lifecycleTimeout); err != nil {
		return t.End(ops.Coerce(err).WithRemediation(firstNonEmpty(ops.Coerce(err).Remediation, "the sandbox "+name+" was created; fix the cause and run `smith start "+ref+"`")), "")
	}
	t.Done("runtime started, SSH ready")
	a.describeCommitSigning(info)
	done, folders, terr := a.transferLocal(ctx, name, f.attach.export, src, f.local)
	// Whatever arrived is recorded, so `smith fetch` and the purge guard
	// know about it even when a later repository failed.
	if len(done) > 0 || len(folders) > 0 {
		err := localrepo.Update(localrepo.DefaultStatePath(), func(st *localrepo.State) error {
			st.Sandboxes[info.Sandbox.ID] = &localrepo.Record{SandboxID: info.Sandbox.ID, Sandbox: name, Remote: a.remote, Repos: done, Folders: folders, CreatedAt: time.Now().UTC()}
			return nil
		})
		if err != nil {
			u.Note(fmt.Sprintf("the local record was not written (%v); `smith fetch %s` will not find the folder", ops.Coerce(err).Message, ref))
		}
	}
	if terr != nil {
		return ops.Coerce(terr).WithRemediation(firstNonEmpty(ops.Coerce(terr).Remediation, "fix the cause") +
			"; the sandbox " + name + " runs without its agent: start it with what arrived (`smith agent resume " + ref + "`), or remove it (`smith stop " + ref + " && smith destroy " + ref + " --purge --yes --discard-unfetched`; nothing of the agent's is in it yet) and run `smith up` again")
	}
	if src.outside > 0 {
		u.Note(fmt.Sprintf("%d files of %s outside its git checkouts stay local", src.outside, tildePath(src.dir)))
	}
	t = u.Begin("starting the agent")
	if err := cl.call(ctx, controlapi.MethodAgentResume, controlapi.StartParams{Name: name, AuthProfile: f.authProfile}, info, a.progressPrinter(), lifecycleTimeout); err != nil {
		return t.End(ops.Coerce(err).WithRemediation(firstNonEmpty(ops.Coerce(err).Remediation, "the code is in "+name+"; fix the cause and run `smith agent resume "+ref+"`")), "")
	}
	t.Done("agent started" + agentStarted(info, f.hasTask))
	return nil
}

// shortRef is how the operator names the sandbox from here: its number
// when a folder binding or SMITH_PROJECT makes the number resolve, else
// the full name.
func shortRef(name string, pc *projectContext) string {
	if pc == nil || pc.Source == "--project" {
		return name
	}
	if n := numberOf(name, pc.Name); n != "" {
		return n
	}
	return name
}

// offerInit runs `smith init` for a folder without a project, after asking,
// on a terminal only.
func (a *app) offerInit(ctx context.Context) (*projectContext, error) {
	dir, err := a.currentDir()
	if err != nil {
		return nil, err
	}
	noContext := ops.Newf(ops.CategoryPrecondition, "no project is bound to %s", tildePath(dir)).
		WithRemediation("run `smith init` here once, bind the folder with `smith project use NAME`, or pass --project NAME")
	if !a.interactive() {
		return nil, noContext
	}
	ok, err := a.confirm(fmt.Sprintf("No project is bound to %s. Run smith init here now?", tildePath(dir)))
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, noContext
	}
	name, err := a.runInit(ctx, "", initOptions{fromUp: true})
	if err != nil {
		return nil, err
	}
	return &projectContext{Name: name, Source: "binding " + tildePath(dir), Dir: dir}, nil
}

// initOptions are the flags of `smith init`.
type initOptions struct {
	agent string
	yes   bool
	// noRepoLimit lifts repos.MaxRepos for the scanned list.
	noRepoLimit bool
	// fromUp is set when `smith up` runs init first; up then prints its
	// own header and next steps.
	fromUp bool
}

func (a *app) initCommand() *cobra.Command {
	var o initOptions
	cmd := &cobra.Command{
		Use:   "init [NAME]",
		Short: "Set this folder up for smith once: register its project, default agent and grants, and bind the folder",
		Long: "Registers the project (name suggested from the folder; repositories scanned from the git checkouts under it, like `project add --repos-from-path .`) unless it exists, " +
			"records the default agent (`project set --agent`), offers to grant the agent's global default auth profile and every git-forge profile whose host matches a repository, " +
			"and binds the folder (`project use`). Every step is confirmed; --yes accepts every proposal. Nothing is granted without a yes. Afterwards, `smith up` starts working.",
		Args: optionalArg,
		RunE: func(cmd *cobra.Command, args []string) error {
			name := ""
			if len(args) == 1 {
				name = args[0]
			}
			_, err := a.runInit(cmd.Context(), name, o)
			return err
		},
	}
	cmd.Flags().StringVar(&o.agent, "agent", "", "default agent of the project: claude, codex or fake (default: asked, suggesting the agent with a global default profile, else claude)")
	cmd.Flags().BoolVar(&o.yes, "yes", false, "accept every proposal without asking (needed without a terminal and with --json)")
	cmd.Flags().BoolVar(&o.noRepoLimit, "no-repo-limit", false, fmt.Sprintf("accept more than %d scanned repositories", repos.MaxRepos))
	return cmd
}

// initReport is the JSON result of `smith init`.
type initReport struct {
	Project string         `json:"project"`
	Created bool           `json:"created"`
	Repos   []string       `json:"repos"`
	Agent   string         `json:"agent"`
	Granted []string       `json:"granted"`
	Skipped []string       `json:"skipped,omitempty"`
	Binding bindings.Entry `json:"binding"`
	Notes   []string       `json:"notes,omitempty"`
}

var invalidNameChars = regexp.MustCompile(`[^a-z0-9-]+`)

// suggestProjectName derives a project name from a folder name: lowercase,
// every run of other characters becomes '-', trimmed to the allowed length.
func suggestProjectName(folder string) string {
	s := invalidNameChars.ReplaceAllString(strings.ToLower(folder), "-")
	s = strings.Trim(s, "-")
	if len(s) > 48 {
		s = strings.TrimRight(s[:48], "-")
	}
	if !project.ValidName(s) {
		return ""
	}
	return s
}

// runInit is `smith init` (ADR-0018 D5); it returns the project name.
func (a *app) runInit(ctx context.Context, name string, o initOptions) (string, error) {
	if !o.yes && !a.interactive() {
		return "", ops.New(ops.CategoryInvalidInput, "smith init asks before every step and there is no terminal to ask on, or asking is off").
			WithRemediation("run it on a terminal, or pass --yes to accept every proposal")
	}
	u := a.out()
	done := func(format string, args ...any) { u.Step(ui.OK, fmt.Sprintf(format, args...)) }
	confirm := func(q string, def bool) (bool, error) {
		if o.yes {
			return true, nil
		}
		return a.confirmDefault(q, def)
	}
	dir, err := a.currentDir()
	if err != nil {
		return "", err
	}
	if !o.fromUp {
		u.Header("smith init", tildePath(dir))
	}
	rep := initReport{Repos: []string{}, Granted: []string{}}

	// 1. The project. Every question of init is asked before the host
	// changes, so that Esc at any of them leaves nothing behind: no
	// registered project without its agent, no agent without the grants.
	if name == "" {
		suggestion := suggestProjectName(filepath.Base(dir))
		if o.yes {
			name = suggestion
		} else if name, err = a.ask("Project name", suggestion); err != nil {
			return "", err
		}
	}
	if !project.ValidName(name) {
		return "", ops.Newf(ops.CategoryInvalidInput, "project name %q is not valid", name).
			WithRemediation("use lowercase letters, digits and '-', up to 48 characters: smith init NAME")
	}
	rep.Project = name
	cl, err := a.connect(ctx)
	if err != nil {
		return "", err
	}
	defer cl.close()
	var view project.View
	var newRepos []repos.Spec
	create := false
	err = core.ShowProjectInto(ctx, cl.Session, name, &view)
	switch {
	case err == nil:
		u.Info(fmt.Sprintf("project %s is already registered; its repositories stay as they are", name))
	case ops.CategoryOf(err) == ops.CategoryNotFound:
		list, local, serr := a.scanInitRepos(ctx, dir, o.noRepoLimit)
		if serr != nil {
			return "", serr
		}
		// Only checkouts with an origin become project repositories; the
		// others, and a folder without git, travel with `smith up` from
		// this folder, so a project without repositories is the normal case
		// here and the question does not call it out.
		// More than one scanned repository is asked with no as the
		// default: a scan from the wrong folder (the home directory, a
		// folder of many projects) must not pass on Enter.
		question, def := fmt.Sprintf("Register project %s?", name), true
		switch n := len(list); {
		case n == 1:
			question = fmt.Sprintf("Register project %s with 1 repository?", name)
		case n > 1:
			question, def = fmt.Sprintf("Found %d git repositories. Register project %s with all %d?", n, name, n), false
		}
		if len(list) > 0 {
			u.Step(ui.Pointer, fmt.Sprintf("repositories with an origin under %s, recorded in the project:", tildePath(dir)))
			for _, r := range list {
				line := fmt.Sprintf("%-20s %s", r.Name, r.URL)
				if r.Primary {
					line += " (primary)"
				}
				u.Detail(line)
			}
		}
		switch {
		case len(local) > 0:
			u.Step(ui.Pointer, initLocalNote(local))
		case len(list) == 0:
			u.Step(ui.Pointer, fmt.Sprintf("%s holds no git repository: `smith up` in this folder copies its files into each new sandbox over SSH", tildePath(dir)))
		}
		cl.release()
		ok, cerr := confirm(question, def)
		if cerr != nil {
			return "", cerr
		}
		if !ok {
			return "", ops.New(ops.CategoryPrecondition, "init stopped: project not registered")
		}
		create, newRepos = true, list
		// The grants below are offered against the repositories the
		// project will have; the daemon's view replaces this once it is
		// registered.
		for _, r := range list {
			view.Repos = append(view.Repos, store.ProjectRepo{Name: r.Name, URL: r.URL})
		}
	default:
		return "", err
	}
	for _, r := range view.Repos {
		rep.Repos = append(rep.Repos, r.Name)
	}

	// 2. The default agent (the question; the change comes after the last
	// question).
	var defaults map[string]string
	if err := cl.call(ctx, controlapi.MethodAuthDefaultList, nil, &defaults, nil, time.Minute); err != nil {
		return "", err
	}
	agentName := o.agent
	if agentName == "" {
		suggestion := view.Defaults.Agent
		if suggestion == "" {
			suggestion = auth.AgentClaude
			if len(defaults) == 1 {
				for only := range defaults {
					suggestion = only
				}
			}
		}
		if o.yes {
			agentName = suggestion
		} else {
			cl.release()
			i, err := a.choose("Default agent", adapterOptions(), adapterIndex(suggestion))
			if err != nil {
				return "", err
			}
			agentName = adapterOptions()[i].Label
		}
	}
	rep.Agent = agentName

	// 3. Grants: the agent's global default profile, and git-forge
	// profiles for the hosts of the project's repositories.
	var profiles []auth.View
	if err := core.ListProfilesInto(ctx, cl.Session, &profiles); err != nil {
		return "", err
	}
	type offer struct{ alias, label, detail string }
	var offers []offer
	if alias := defaults[agentName]; alias != "" && !granted(view.Grants, agentName, alias) {
		offers = append(offers, offer{alias, fmt.Sprintf("%s (%s, global default)", alias, agentName), agentName + " · global default"})
	}
	hosts := repoHosts(view.Repos)
	sort.Slice(profiles, func(i, j int) bool { return profiles[i].Alias < profiles[j].Alias })
	for _, p := range profiles {
		if p.Type != auth.TypeGitForge || p.GitForge == nil || !p.Enabled || p.RemovedAt != nil || !hosts[strings.ToLower(p.GitForge.Host)] {
			continue
		}
		if granted(view.Grants, auth.AgentAny, p.Alias) {
			continue
		}
		offers = append(offers, offer{p.Alias, fmt.Sprintf("%s (git-forge, %s)", p.Alias, p.GitForge.Host), "git-forge · " + p.GitForge.Host + " · matches the project's repositories"})
	}
	// One list, every offer ticked: the operator unticks what the project
	// must not use (ADR-0030 D3).
	picked := map[int]bool{}
	for i := range offers {
		picked[i] = true
	}
	if len(offers) > 0 && !o.yes {
		opts := make([]prompt.Option, len(offers))
		for i, off := range offers {
			opts[i] = prompt.Option{Label: off.alias, Detail: off.detail, Selected: true}
		}
		cl.release()
		idx, err := a.chooseMany("Profiles to grant to "+name, opts)
		if err != nil {
			return "", err
		}
		picked = map[int]bool{}
		for _, i := range idx {
			picked[i] = true
		}
	}

	// Every answer is in: the host changes now, in the order the questions
	// were asked.
	if create {
		if err := cl.call(ctx, controlapi.MethodProjectAdd, controlapi.ProjectAddParams{Name: name, Repos: wireRepos(newRepos), NoRepoLimit: o.noRepoLimit}, &view, nil, time.Minute); err != nil {
			return "", err
		}
		rep.Created = true
		done("registered project %s", name)
	}
	if view.Defaults.Agent != agentName {
		agentCopy := agentName
		if err := cl.call(ctx, controlapi.MethodProjectSet, controlapi.ProjectSetParams{Name: name, Agent: &agentCopy}, &view, nil, time.Minute); err != nil {
			return "", err
		}
		done("default agent of %s: %s", name, agentName)
	}
	for i, off := range offers {
		if !picked[i] {
			rep.Skipped = append(rep.Skipped, off.alias)
			continue
		}
		var res project.GrantResult
		if err := cl.call(ctx, controlapi.MethodProjectAuthAllow, controlapi.ProjectGrantParams{Name: name, Alias: off.alias}, &res, nil, time.Minute); err != nil {
			return "", err
		}
		view = res.View
		rep.Granted = append(rep.Granted, off.alias)
		done("granted %s", off.label)
	}
	if agentName == auth.AgentClaude && defaults[agentName] == "" && !hasAgentGrant(view.Grants, agentName) {
		note := fmt.Sprintf("no auth profile for %s yet: add one with `smith auth add ALIAS`, then `smith project auth allow %s ALIAS`", agentName, name)
		rep.Notes = append(rep.Notes, note)
		u.Note(note)
	}

	// 4. The binding.
	path := bindings.DefaultPath()
	f, err := bindings.Load(path)
	if err != nil {
		return "", err
	}
	f.Set(dir, name, a.remote)
	if err := f.Save(path); err != nil {
		return "", err
	}
	rep.Binding = bindings.Entry{Dir: dir, Project: name, Remote: a.remote}
	if a.json {
		return name, cliout.WriteJSON(a.stdout, "init", rep)
	}
	done("bound %s to project %s", tildePath(dir), name)
	if !o.fromUp {
		a.next(ui.NextItem{Command: "smith up", What: "a new sandbox with a fresh conversation"})
	}
	return name, nil
}

// scanInitRepos scans dir for git checkouts the way `project add
// --repos-from-path` does: the checkouts with an origin, as project
// repositories, and the directories of those without one. A folder without
// any is not an error for init.
func (a *app) scanInitRepos(ctx context.Context, dir string, noRepoLimit bool) ([]repos.Spec, []string, error) {
	res, err := repos.Scan(ctx, dir, gitScanOrigin)
	if err != nil {
		if ops.CategoryOf(err) == ops.CategoryInvalidInput && strings.Contains(err.Error(), "no git checkouts found") {
			return nil, nil, nil
		}
		return nil, nil, err
	}
	noOrigin := map[string]bool{}
	for _, d := range res.NoOrigin {
		noOrigin[d] = true
	}
	for _, skipped := range res.Skipped {
		if dir, _, _ := strings.Cut(skipped, ": "); noOrigin[dir] {
			continue
		}
		a.out().Note("skipped " + skipped)
	}
	if len(res.Repos) == 0 {
		return nil, res.NoOrigin, nil
	}
	if err := repos.CheckCount(len(res.Repos), noRepoLimit); err != nil {
		return nil, nil, err
	}
	list, err := repos.Finalize(res.Specs(), "")
	return list, res.NoOrigin, err
}

// granted reports whether alias is granted to agent in the project.
func granted(grants []project.GrantView, agentName, alias string) bool {
	for _, g := range grants {
		if g.Agent == agentName && g.ProfileAlias == alias {
			return true
		}
	}
	return false
}

func hasAgentGrant(grants []project.GrantView, agentName string) bool {
	for _, g := range grants {
		if g.Agent == agentName {
			return true
		}
	}
	return false
}

// repoHosts is the set of lowercase host names of the repositories.
func repoHosts(list []store.ProjectRepo) map[string]bool {
	out := map[string]bool{}
	for _, r := range list {
		if u, err := url.Parse(r.URL); err == nil && u.Hostname() != "" {
			out[strings.ToLower(u.Hostname())] = true
		}
	}
	return out
}
