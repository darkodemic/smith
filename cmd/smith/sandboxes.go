package main

import (
	"context"
	"fmt"
	"strings"
	"time"

	core "github.com/darkodemic/smith/internal/client"

	"github.com/spf13/cobra"

	"github.com/darkodemic/smith/internal/cliout"
	"github.com/darkodemic/smith/internal/cliout/ui"
	"github.com/darkodemic/smith/internal/config"
	"github.com/darkodemic/smith/internal/control"
	"github.com/darkodemic/smith/internal/controlapi"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/sandbox"
	"github.com/darkodemic/smith/internal/store"
)

// lifecycleTimeout bounds a call that changes a sandbox (see
// core.LifecycleTimeout).
const lifecycleTimeout = core.LifecycleTimeout

// progressPrinter hands the daemon's progress messages to the running step
// of the UI, which shows the latest one on its animated line and every one
// with -v (ADR-0020 D4). JSON output gets none.
func (a *app) progressPrinter() func(control.Progress) {
	if a.json {
		return nil
	}
	return func(p control.Progress) {
		msg := p.Stage
		if p.Message != "" {
			msg += ": " + p.Message
		}
		a.out().Status(msg)
	}
}

func (a *app) sandboxCommands() []*cobra.Command {
	return []*cobra.Command{
		a.createCommand(), a.startCommand(), a.stopCommand(), a.resumeCommand(), a.destroyCommand(),
		a.pauseCommand(), a.unpauseCommand(), a.pruneCommand(), a.gcCommand(), a.logsCommand(), a.exportCommand(), a.importCommand(), a.statsCommand(), a.upgradeCommand(),
		a.listCommand(), a.inspectCommand(), a.agentCommand(), a.operationCommand(), a.reconcileCommand(), a.infoCommand(),
	}
}

func (a *app) createCommand() *cobra.Command {
	var req sandbox.CreateRequest
	var envFlags []string
	var memoryMax string
	var start bool
	var rf repoFlags
	var tf taskFlags
	cmd := &cobra.Command{
		Use:   "create [NAME]",
		Short: "Create a sandbox: identity, persistent data and policy, without starting it",
		Long: "Repositories (--repo, or the project's list when --project names a registered project) are cloned into /workspace/<name> at the first start; " +
			"a task (--task or --task-file) is handed to the agent as the first prompt of its conversation.\n" +
			"Without --project the project context applies (SMITH_PROJECT, or the folder's `smith project use` binding). Without NAME the sandbox is named <project>-<n>, the lowest free number. " +
			"--agent may be left out when the project has a default agent (`smith project set NAME --agent claude`).",
		Args: optionalArg,
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) == 1 {
				req.Name = args[0]
			}
			if isNumber(req.Name) {
				// `smith stop 2` means <project>-2 everywhere (ADR-0018 D3), so
				// a sandbox literally named 2 could never be addressed.
				return ops.Newf(ops.CategoryInvalidInput, "sandbox name %q is a bare number, which the command line reads as a sandbox number", req.Name).
					WithRemediation("include a letter in the name, or leave the name out in a project context to get <project>-N")
			}
			if req.Project == "" {
				pc, err := a.resolveProject("")
				if err != nil {
					return err
				}
				if pc != nil {
					a.announceProject(pc)
					req.Project = pc.Name
				}
			}
			if req.Name == "" && req.Project == "" {
				return ops.New(ops.CategoryInvalidInput, "a sandbox needs a NAME, or a project to name it after").
					WithRemediation("pass a NAME, or --project NAME, or bind this folder with `smith project use NAME`")
			}
			// The agent is the one choice with no safe default: it decides
			// which coding agent runs and which credential it may use. Only a
			// project can supply one (`smith project set`), so without a
			// project the answer is known here, before anything connects.
			// The remediation says that this create has no project: an
			// operator who just set the project's default agent otherwise
			// reads the refusal as that setting not working.
			if req.Adapter == "" && req.Project == "" {
				return ops.New(ops.CategoryInvalidInput, "--agent is required: it decides which coding agent the sandbox runs").
					WithRemediation("pass --agent claude, --agent codex, or --agent fake for a deterministic agent that needs no credential and no network. " +
						"A project's default agent (`smith project set NAME --agent claude`) applies only when the create has a project, and this one has none: " +
						"pass --project NAME or bind this folder with `smith project use NAME`")
			}
			env, err := parseEnvFlags(envFlags)
			if err != nil {
				return err
			}
			req.Env = env
			if req.Repos, err = rf.resolveWith(cmd.Context(), a); err != nil {
				return err
			}
			req.NoRepoLimit = rf.noLimit
			if req.Task, err = tf.resolve(); err != nil {
				return err
			}
			if memoryMax != "" {
				size, err := config.ParseByteSize(memoryMax)
				if err != nil {
					return ops.Wrap(ops.CategoryInvalidInput, err, "--memory-max: "+err.Error())
				}
				req.MemoryMax = size
			}
			ctx := cmd.Context()
			cl, err := a.connect(ctx)
			if err != nil {
				return err
			}
			defer cl.close()
			var info sandbox.SandboxInfo
			a.checkSyncSetups(ctx, cl)
			if err := a.createStep(ctx, cl, req, &info); err != nil {
				return err
			}
			name := info.Sandbox.Name
			if start {
				t := a.out().Begin("starting " + name)
				err := cl.call(ctx, controlapi.MethodSandboxStart, controlapi.StartParams{Name: name}, &info, a.progressPrinter(), lifecycleTimeout)
				if err := t.End(err, "started "+name+agentSuffix(&info)); err != nil {
					return err
				}
				a.describeCommitSigning(&info)
				a.syncHerdr(ctx, cl, nil)
				return a.sandboxResult(&info, ui.NextItem{Command: "smith attach " + a.ref(name), What: "open the agent's terminal"})
			}
			a.describeCommitSigning(&info)
			return a.sandboxResult(&info, ui.NextItem{Command: "smith start " + a.ref(name), What: "start the runtime and the agent"})
		},
	}
	cmd.Flags().StringVar(&req.Adapter, "agent", "", "agent adapter: fake, claude or codex (default: the project's default agent; required without one)")
	rf.bind(cmd, false)
	tf.bind(cmd)
	cmd.Flags().StringVar(&req.Project, "project", "", "project name; a registered project also supplies its repositories, auth grants and create defaults (default: the project context)")
	cmd.Flags().StringVar(&req.Profile, "profile", "", "trust profile: container-interactive, container-headless or vm (vm-isolated, needs backends.qemu.enabled; default: the project's, else the configuration's)")
	cmd.Flags().StringVar(&req.Terminal, "terminal", "", "terminal of an interactive sandbox: herdr-tui or herdr-core (default: the project's, else terminal.provider of the configuration); a sandbox keeps the one it was created with")
	cmd.Flags().StringVar(&req.Network, "network", "", "network policy: restricted-egress or no-egress")
	cmd.Flags().StringVar(&req.Egress, "egress", "", "egress mode through the proxy: allowlist (default) or public; public needs egress.mode: public in the configuration and still denies private and host addresses")
	cmd.Flags().StringVar(&req.Image, "image", "", "image reference (default from configuration)")
	cmd.Flags().StringVar(&req.Model, "model", "", "model a new conversation starts with, passed to the agent verbatim (default: sandbox_defaults.agent_model.<agent> from the configuration, else the agent's own default); a resumed conversation keeps the model it last used; with a gateway profile a role name (opus, sonnet, haiku) or one of the profile's models")
	cmd.Flags().StringArrayVar(&envFlags, "env", nil, "environment for the agent, KEY=VALUE (repeatable)")
	cmd.Flags().StringVar(&memoryMax, "memory-max", "", "per-sandbox memory limit, e.g. 8GiB (may only tighten the default)")
	cmd.Flags().IntVar(&req.PidsMax, "pids-max", 0, "per-sandbox PID limit (may only tighten the default)")
	cmd.Flags().BoolVar(&start, "start", false, "start the sandbox right after creating it")
	cmd.Flags().StringVar(&req.Setup, "setup", "", "agent setup NAME or NAME@REV (default: the project's, then the repository's request, then smith setup default)")
	cmd.Flags().BoolVar(&req.NoSetup, "no-setup", false, "give the sandbox no agent setup, whatever the project or the default say")
	cmd.Flags().StringVar(&req.Rotation, "rotation", "", "account rotation of this sandbox across the project's claude.ai logins, over the project's setting: on or off (default: the project's)")
	return cmd
}

// sandboxRefUse is the argument of commands that accept a name, a number
// within the project context, or nothing (ADR-0018 D6).
const sandboxRefUse = " [NAME|N]"

// simpleSandboxCommand builds a lifecycle command on one sandbox, NAME|N
// or the context's only one, and its --all form for every sandbox on the
// host (ADR-0024).
func (a *app) simpleSandboxCommand(use, short, method string, buildParams func(name string) any, bulk lifecycleBulk) *cobra.Command {
	var all, yes bool
	cmd := &cobra.Command{
		Use:   use + sandboxRefUse,
		Short: short,
		Long:  bulk.long,
		Args:  refOrAll(&all, optionalArg),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := refuseWithAll(cmd, all, bulk.refuse...); err != nil {
				return err
			}
			ctx := cmd.Context()
			if all {
				return a.runBulk(ctx, bulkOp{action: bulk.action, skip: bulk.skip, confirm: bulk.confirm, yes: yes,
					act: a.lifecycleAct(method, buildParams), done: bulk.done, doneOne: bulk.doneOne, next: bulk.next, herdr: herdrSyncs(method)})
			}
			name, err := a.sandboxRef(ctx, args)
			if err != nil {
				return err
			}
			cl, err := a.connect(ctx)
			if err != nil {
				return err
			}
			defer cl.close()
			info, err := a.runLifecycle(ctx, cl, method, name, buildParams(name), endStep)
			if err != nil {
				return err
			}
			if herdrSyncs(method) {
				a.syncHerdr(ctx, cl, nil)
			}
			return a.sandboxResult(info, lifecycleVerbs(method).next(a.ref(name), info)...)
		},
	}
	cmd.Flags().BoolVar(&all, "all", false, bulk.all)
	if bulk.confirm != nil {
		cmd.Flags().BoolVar(&yes, "yes", false, "skip the confirmation of --all")
	}
	return cmd
}

// runLifecycle runs one lifecycle method on one sandbox as a UI step. It is
// the path a single-sandbox command and its --all form share: a stop first
// compares a sandbox `smith up` created from a bound folder with its local
// checkouts (ADR-0019). end closes the step.
func (a *app) runLifecycle(ctx context.Context, cl *client, method, name string, params any, end stepEnd) (*sandbox.SandboxInfo, error) {
	if method == controlapi.MethodSandboxStop {
		a.checkBeforeStop(ctx, cl, name)
	}
	if method == controlapi.MethodSandboxStart || method == controlapi.MethodSandboxResume {
		a.checkSyncSetups(ctx, cl)
	}
	verbs := lifecycleVerbs(method)
	var info sandbox.SandboxInfo
	t := a.out().Begin(verbs.running + " " + name)
	err := cl.call(ctx, method, params, &info, a.progressPrinter(), lifecycleTimeout)
	done := verbs.done + " " + name
	if method == controlapi.MethodSandboxStart {
		done += agentSuffix(&info)
	}
	err = end(t, err, done, "could not "+verbs.verb+" "+name)
	if err == nil && method == controlapi.MethodSandboxStop {
		a.noteUncleanStop(name, info.Run)
	}
	if err == nil && method == controlapi.MethodSandboxStart {
		a.warnCommitSigning(&info)
	}
	return &info, err
}

// noteUncleanStop says after a stop why it was not clean. The backend
// reports success after it escalated to SIGKILL, so a killed runtime shows
// only in the run's exit code, as does a kill the supervisor had to do
// inside the runtime (T-0029); a forced stop is explicit and never passes
// as a clean checkpoint (handover 8, T-0012). In --json mode the run's
// unclean_stop, exit_code and oom_killed carry the same.
func (a *app) noteUncleanStop(name string, run *store.Run) {
	if a.json || run == nil {
		return
	}
	if reason := core.UncleanStopReason(run.UncleanStop, run.OOMKilled, run.ExitCode); reason != "" {
		a.out().Note(reason + "; see `smith logs " + a.ref(name) + "`")
	}
}

func (a *app) startCommand() *cobra.Command {
	var noAgent, all bool
	var authProfile string
	var tf taskFlags
	cmd := &cobra.Command{
		Use:   "start" + sandboxRefUse,
		Short: "Start the runtime and the configured primary agent",
		Long: "The sandbox's repositories are cloned into /workspace at the first start. A task given here replaces the recorded one and reaches the agent " +
			"as the first prompt of a new conversation; a resumed conversation keeps it for the next fresh one.\n" +
			"With --all every stopped or failed sandbox on the host is started, one at a time, whatever the project context; the others are listed as skipped. " +
			"It asks nothing; --task, --task-file and --auth-profile do not apply with --all.",
		Args: refOrAll(&all, optionalArg),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := refuseWithAll(cmd, all, startRefusals...); err != nil {
				return err
			}
			if all {
				return a.startAll(cmd.Context(), noAgent)
			}
			task, err := tf.resolve()
			if err != nil {
				return err
			}
			ctx := cmd.Context()
			name, err := a.sandboxRef(ctx, args)
			if err != nil {
				return err
			}
			cl, err := a.connect(ctx)
			if err != nil {
				return err
			}
			defer cl.close()
			info, err := a.runLifecycle(ctx, cl, controlapi.MethodSandboxStart, name,
				controlapi.StartParams{Name: name, NoAgent: noAgent, AuthProfile: authProfile, Task: task}, endStep)
			if err != nil {
				return err
			}
			a.syncHerdr(ctx, cl, nil)
			if noAgent {
				return a.sandboxResult(info, ui.NextItem{Command: "smith ssh " + a.ref(name), What: "a shell in the sandbox"},
					ui.NextItem{Command: "smith agent resume " + a.ref(name), What: "start the agent later"})
			}
			return a.sandboxResult(info, ui.NextItem{Command: "smith attach " + a.ref(name), What: "open the agent's terminal"})
		},
	}
	cmd.Flags().BoolVar(&all, "all", false, "start every stopped or failed sandbox on the host; the others are listed as skipped")
	cmd.Flags().BoolVar(&noAgent, "no-agent", false, "bring up SSH, Herdr and the editor-ready environment without the agent")
	cmd.Flags().StringVar(&authProfile, "auth-profile", "", "explicit auth profile for the agent (must be granted to the sandbox's project)")
	tf.bind(cmd)
	return cmd
}

func (a *app) stopCommand() *cobra.Command {
	cmd := a.simpleSandboxCommand("stop", "Stop the runtime; data and identities stay", controlapi.MethodSandboxStop, func(name string) any {
		return controlapi.NameParams{Name: name}
	}, stopBulk())
	cmd.Long = "A sandbox that `smith up` created from a bound folder is first compared with its local checkouts, so `smith destroy --purge` later knows whether its commits came back (ADR-0019); the stop never waits on that.\n" + cmd.Long
	return cmd
}

func (a *app) resumeCommand() *cobra.Command {
	return a.simpleSandboxCommand("resume", "Resume a sandbox: start a stopped runtime and continue the same conversation", controlapi.MethodSandboxResume, func(name string) any {
		return controlapi.StartParams{Name: name}
	}, resumeBulk())
}

func (a *app) pauseCommand() *cobra.Command {
	return a.simpleSandboxCommand("pause", "Freeze the runtime; SSH, the agent and every pane stop until unpause", controlapi.MethodSandboxPause, func(name string) any {
		return controlapi.NameParams{Name: name}
	}, pauseBulk())
}

func (a *app) unpauseCommand() *cobra.Command {
	return a.simpleSandboxCommand("unpause", "Thaw a paused runtime; clients reconnect on their own", controlapi.MethodSandboxUnpause, func(name string) any {
		return controlapi.NameParams{Name: name}
	}, unpauseBulk())
}

func (a *app) destroyCommand() *cobra.Command {
	var purge, yes, discardUnfetched, all bool
	cmd := &cobra.Command{
		Use:   "destroy [NAME|N]",
		Short: "Remove the runtime; with --purge also delete data, grants and the SSH identity",
		Long: "The sandbox is named by its full name, or by its number within the project context; on a terminal, in a project context, it is chosen from a list instead. It is never inferred, because destroy deletes.\n" +
			"--all instead names every sandbox on the host, whatever the project context, and is the same operation as `smith prune --all --apply`: " +
			"a live runtime is stopped first, the purge guard of a sandbox from a local folder applies to each sandbox, a failure does not stop the others, " +
			"and it asks first on a terminal (yes/no, or \"all\" typed out with --purge) and refuses without one, and in --json mode, unless --yes is given. " +
			"`smith prune --all` lists the same sandboxes without changing anything.",
		Args: refOrAll(&all, optionalArg),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			if discardUnfetched && !purge {
				return ops.New(ops.CategoryInvalidInput, "--discard-unfetched only applies with --purge")
			}
			if all {
				return a.runPrune(ctx, pruneFlags{all: true, apply: true, purge: purge, yes: yes, discardUnfetched: discardUnfetched, destroyAll: true})
			}
			name, err := a.destroyTarget(ctx, args, purge)
			if err != nil {
				return err
			}
			cl, err := a.connect(ctx)
			if err != nil {
				return err
			}
			defer cl.close()
			// confirm is the id of the sandbox the purge was planned for.
			confirm := ""
			if purge {
				plan, err := core.PurgePlan(ctx, cl.Session, name)
				if err != nil {
					return err
				}
				if err := a.guardPurge(ctx, cl, name, plan.SandboxID, discardUnfetched); err != nil {
					return err
				}
				if !yes {
					if a.json {
						return ops.New(ops.CategoryPrecondition, "purge needs --yes in JSON mode").
							WithRemediation("review `smith destroy NAME --purge` interactively first")
					}
					cl.release()
					if err := a.confirmPurge(plan); err != nil {
						return err
					}
				}
				confirm = plan.SandboxID
			}
			var result *core.DestroyResult
			running, done := "removing the runtime of "+name, "removed the runtime of "+name
			if purge {
				running, done = "deleting "+name, "deleted "+name
			}
			if err := a.step(running, done, func(p func(control.Progress)) error {
				var err error
				result, err = core.Destroy(ctx, cl.Session, name, purge, confirm, p)
				return err
			}); err != nil {
				return err
			}
			if purge && result.SandboxDeleted {
				forgetLocal(result.SandboxID)
			}
			if a.json {
				a.syncHerdr(ctx, cl, nil)
				return cliout.WriteJSON(a.stdout, "destroy", result)
			}
			u := a.out()
			if !result.RuntimeRemoved {
				u.Detail("there was no runtime to remove")
			}
			if len(result.VolumesRemoved) > 0 {
				u.Detail("volumes: " + strings.Join(result.VolumesRemoved, ", "))
			}
			if result.SandboxDeleted {
				u.Detail("registry entry, grants and SSH host identity deleted")
			}
			a.syncHerdr(ctx, cl, nil)
			if !result.SandboxDeleted {
				a.next(ui.NextItem{Command: "smith start " + a.ref(name), What: "bring it back; its data is kept"},
					ui.NextItem{Command: "smith destroy " + a.ref(name) + " --purge", What: "delete it for good"})
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&all, "all", false, "remove every sandbox on the host, the same as smith prune --all --apply")
	cmd.Flags().BoolVar(&purge, "purge", false, "delete persistent data, grants and identity")
	cmd.Flags().BoolVar(&yes, "yes", false, "skip the interactive confirmation of --purge and of --all")
	cmd.Flags().BoolVar(&discardUnfetched, "discard-unfetched", false, "purge a sandbox created from a local folder even when its commits or uncommitted changes never came back with smith fetch")
	return cmd
}

func (a *app) operationCommand() *cobra.Command {
	cmd := &cobra.Command{Use: "operation", Short: "Inspect recorded operations"}
	cmd.AddCommand(&cobra.Command{
		Use:   "get ID",
		Short: "Show one operation from the journal",
		Args:  exactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			cl, err := a.connect(ctx)
			if err != nil {
				return err
			}
			defer cl.close()
			var op store.Operation
			if err := cl.call(ctx, controlapi.MethodOperationGet, controlapi.OperationParams{ID: args[0]}, &op, nil, time.Minute); err != nil {
				return err
			}
			if a.json {
				return cliout.WriteJSON(a.stdout, "operation", op)
			}
			a.out().KeyValues([][2]string{
				{"id", op.ID}, {"kind", op.Kind}, {"sandbox", op.SandboxID}, {"principal", op.Principal},
				{"state", op.State}, {"created", op.CreatedAt.Format(time.RFC3339)}, {"updated", op.UpdatedAt.Format(time.RFC3339)},
				{"error", string(op.Error)},
			})
			return nil
		},
	})
	return cmd
}

func (a *app) reconcileCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "reconcile",
		Short: "Compare the registry with the backend and record what is observed",
		Args:  noArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			cl, err := a.connect(ctx)
			if err != nil {
				return err
			}
			defer cl.close()
			var report sandbox.ReconcileReport
			t := a.out().Begin("comparing the registry with the backend")
			err = cl.call(ctx, controlapi.MethodSystemReconcile, nil, &report, nil, lifecycleTimeout)
			if err := t.End(err, fmt.Sprintf("compared %d sandboxes with the backend", len(report.Sandboxes))); err != nil {
				return err
			}
			if a.json {
				return cliout.WriteJSON(a.stdout, "reconcile", report)
			}
			rows := make([][]string, 0, len(report.Sandboxes))
			for _, s := range report.Sandboxes {
				rows = append(rows, []string{s.Name, string(s.Previous), string(s.Observed), fmt.Sprint(s.RuntimeMissing), string(s.AgentObserved)})
			}
			st := a.out().OutStyle()
			a.out().Table([]string{"NAME", "PREVIOUS", "OBSERVED", "MISSING", "AGENT"}, rows, func(_, col int, cell string) string {
				switch col {
				case 1, 2, 4:
					return paintState(st, cell)
				case 3:
					if cell == "true" {
						return st.Red(cell)
					}
				}
				return cell
			})
			fmt.Fprintf(a.stdout, "orphans: %d, operations failed: %d, locks expired: %d\n", len(report.Orphans), report.OperationsFailed, report.LocksExpired)
			return nil
		},
	}
}

// createStep creates a sandbox as one UI step; the daemon picks the name
// when the request has none.
func (a *app) createStep(ctx context.Context, cl *client, req sandbox.CreateRequest, info *sandbox.SandboxInfo) error {
	running := core.CreateStepText(req.Name, req.Project)
	// The operator's own git identity goes along as the sandbox's fallback
	// (ADR-0021 D6) unless the request already names one.
	origin := ""
	if req.GitIdentity == nil {
		req.GitIdentity, origin = a.hostGitIdentity(ctx, a.identityDir())
	}
	t := a.out().Begin(running)
	err := core.CreateSandboxInto(ctx, cl.Session, req, info, a.progressPrinter())
	if err := t.End(err, "created "+info.Sandbox.Name); err != nil {
		return err
	}
	a.describeGitIdentity(info.GitIdentity, origin)
	if req.Rotation == "on" {
		a.warnRotationRisk()
	}
	return nil
}

// agentSuffix names the agent of a sandbox for a step line: " (claude)".
func agentSuffix(info *sandbox.SandboxInfo) string {
	if info.Agent == nil || info.Agent.Adapter == "" {
		return ""
	}
	return " (" + info.Agent.Adapter + ")"
}

// sandboxResult ends a lifecycle command: the JSON view of the sandbox, or
// in text the step lines already printed and what to do next. The full
// view stays in `smith inspect` (ADR-0020 D5).
func (a *app) sandboxResult(info *sandbox.SandboxInfo, next ...ui.NextItem) error {
	if a.json {
		return a.renderInfo("sandbox", info)
	}
	a.next(next...)
	return nil
}

// lifecycle describes a lifecycle method for its step line and Next block.
type lifecycle struct {
	// running and done are the step line before and after the call; verb
	// completes "could not ..." when it fails.
	running, done, verb string
	next                func(ref string, info *sandbox.SandboxInfo) []ui.NextItem
}

func lifecycleVerbs(method string) lifecycle {
	attach := func(ref string, _ *sandbox.SandboxInfo) []ui.NextItem {
		return []ui.NextItem{{Command: "smith attach " + ref, What: "open the agent's terminal"}}
	}
	// again names what the next start continues. An agent stopped before
	// its first turn left no conversation, so its next start begins one.
	again := func(info *sandbox.SandboxInfo) string {
		if info != nil && info.Agent != nil && info.Agent.NativeSessionID == "" {
			return "start it again; a new conversation, the agent had no turn before the stop"
		}
		return "start it again, same conversation"
	}
	// The words are the client core's; what to do next is this front
	// end's.
	w := core.LifecycleWordsOf(method)
	next := func(string, *sandbox.SandboxInfo) []ui.NextItem { return nil }
	switch method {
	case controlapi.MethodSandboxStart, controlapi.MethodSandboxResume, controlapi.MethodSandboxUnpause, controlapi.MethodAgentResume:
		next = attach
	case controlapi.MethodSandboxStop:
		next = func(ref string, info *sandbox.SandboxInfo) []ui.NextItem {
			return []ui.NextItem{{Command: "smith resume " + ref, What: again(info)}}
		}
	case controlapi.MethodSandboxPause:
		next = func(ref string, _ *sandbox.SandboxInfo) []ui.NextItem {
			return []ui.NextItem{{Command: "smith unpause " + ref, What: "let it run again"}}
		}
	case controlapi.MethodAgentStop:
		next = func(ref string, info *sandbox.SandboxInfo) []ui.NextItem {
			return []ui.NextItem{{Command: "smith agent resume " + ref, What: again(info)}}
		}
	}
	return lifecycle{w.Running, w.Done, w.Verb, next}
}

// confirmPurge shows what a purge deletes and asks for the sandbox name.
func (a *app) confirmPurge(plan *core.DestroyResult) error {
	if !a.interactive() {
		return ops.New(ops.CategoryPrecondition, "purge asks for the sandbox name to be typed and there is no terminal to ask on, or asking is off").
			WithRemediation("run it on a terminal, or pass --yes after reviewing `smith inspect " + plan.Name + "`")
	}
	u := a.out()
	u.Note("this permanently deletes " + plan.Name + " (" + plan.SandboxID + ")")
	for _, v := range plan.VolumesRemoved {
		u.Detail("volume " + v)
	}
	u.Detail("registry entry, grants and SSH host identity")
	u.Question("Type the sandbox name to confirm", "")
	line, err := a.readLine()
	u.Answered()
	if err != nil || line != plan.Name {
		return ops.New(ops.CategoryPrecondition, "purge not confirmed").
			WithRemediation("type the exact name " + plan.Name + ", or pass --yes")
	}
	return nil
}

// destroyTarget is the sandbox destroy acts on: the argument, or on a
// terminal a choice among the context project's sandboxes (ADR-0030 D3).
// It is never inferred.
func (a *app) destroyTarget(ctx context.Context, args []string, purge bool) (string, error) {
	if len(args) == 1 {
		return a.sandboxArg(args[0])
	}
	if !a.interactive() {
		return "", a.needInput("the sandbox", "its name or number: smith destroy NAME|N (see `smith list`)")
	}
	pc, err := a.resolveProject("")
	if err != nil {
		return "", err
	}
	if pc == nil {
		return "", ops.New(ops.CategoryInvalidInput, "no sandbox named and no project context here").
			WithRemediation("name the sandbox: smith destroy NAME (see `smith list --all`)")
	}
	a.announceProject(pc)
	rows, err := a.listSandboxes(ctx)
	if err != nil {
		return "", err
	}
	mine := projectRows(rows, pc.Name)
	if len(mine) == 0 {
		return "", ops.Newf(ops.CategoryNotFound, "project %s has no sandbox", pc.Name)
	}
	// Nothing is preselected for a command that deletes, and the choice is
	// confirmed: Enter alone must not remove a runtime. A purge asks for
	// the name to be typed right after, which is confirmation enough.
	name, err := a.chooseSandboxWith(mine, pc, -1)
	if err != nil {
		return "", err
	}
	if !purge {
		// The question names the host (ADR-0033 D4).
		ok, err := a.prompter(a.stdin).Confirm("Remove the runtime of "+name+" on "+a.hostLabel()+"? Its data stays", false)
		if err != nil {
			return "", err
		}
		if !ok {
			return "", ops.New(ops.CategoryPrecondition, "destroy not confirmed").WithRemediation("nothing was changed")
		}
	}
	return name, nil
}
