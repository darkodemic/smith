package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/darkodemic/smith/internal/cliout"
	"github.com/darkodemic/smith/internal/cliout/ui"
	"github.com/darkodemic/smith/internal/config"
	"github.com/darkodemic/smith/internal/hostfacts"
	"github.com/darkodemic/smith/internal/imagelock"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/paths"
	"github.com/darkodemic/smith/internal/setup"
	"github.com/darkodemic/smith/internal/version"
)

// setupFlags holds the flags of `smith install` and `smith uninstall`; both
// drive the same setup engine (internal/setup) in opposite directions.
type setupFlags struct {
	plan, diff, apply, nonInteractive bool
	remoteAccess, herdr               string
	iface, gatewayHost, adapters      string
	statePath, lockPath, distDir      string
	approved, operator                string
	configExplicit                    bool
	// distExplicit tells a --dist the operator typed from one restored from
	// the saved plan; a package build refuses only the former.
	distExplicit bool
	// client runs the operator-side step without root: the client setup for
	// install, the removal of the operator's own client files for uninstall.
	client bool
	// noSSHConfig leaves ~/.ssh/config alone in the client step.
	noSSHConfig bool
	// purgeData is the data decision of uninstall (ADR-0014).
	purgeData string
	// only selects phases of the orchestrated setup (ADR-0018 D9);
	// planExplicit records a --plan the operator typed, which keeps the
	// plan-only behaviour.
	only         []string
	planExplicit bool
	// device and registerKey drive the key registration at the end of the
	// client step (ADR-0018 D8).
	device, registerKey string
	// allowUnpinned passes --allow-unpinned-helpers to smith-imagebuild.
	allowUnpinned bool
	// shellCompletion answers the client step's shell completion question.
	shellCompletion string
	// reapply repeats the reviewed plan with this build, without the
	// questions and without printing the plan, when the plan has not
	// changed since its review (ADR-0018 §11).
	reapply bool
	// root is the command tree; it renders the shell completion scripts.
	root *cobra.Command
}

func (a *app) installCommand() *cobra.Command {
	var f setupFlags
	cmd := &cobra.Command{
		Use:   "install",
		Short: "Inspect the host, plan the Smith installation and apply an approved plan",
		Long: `install is the command that puts Smith on the host; smith uninstall takes it
off again. Without --apply it prints a plan (and with --diff every file change).
Review it, then run
  sudo smith install --apply --approved <hash>
The hash pins the exact plan; anything else is refused.

Run as the operator at a terminal, install does the whole installation in one
go (ADR-0018): it shows the plan and, once you approve it, runs the root step
through sudo; then the client step (SSH key, the Include in ~/.ssh/config, the
key's registration for all sandboxes and shell completion), then the runtime
image when the runtime daemon does not have it yet or has a full build made
from other inputs (built in your own rootless Docker, imported, then refreshed
when the daily image refresh is on), and finally doctor. --only
host|client|image runs a part of that chain. --json, --diff, --non-interactive,
an explicit --plan and --apply keep the single-step behaviour described above,
for scripts.

After a new build with nothing else to change, --reapply repeats the reviewed
plan without the questions and without printing it: the answers come from the
saved plan, the plan is built again with this binary and must come out
unchanged, sudo asks for the password, and the client step, the image step and
doctor follow as usual. A plan that changed since its review is refused with
the part that changed; run install without --reapply to review it.

The install mode is baked into this binary. A tarball build installs the smith
binaries and the bash, zsh and fish completion scripts under /usr/local and
writes the unit files itself; a package build (installed by dpkg, rpm or pacman)
leaves the binaries, the completion scripts and the static unit files to the
package, writes only the host drop-ins <unit>.d/50-smith-host.conf, refuses
--dist and refuses to apply while a tarball install is still present.`,
		Args: noArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			f.configExplicit = cmd.Flags().Changed("config")
			f.distExplicit = cmd.Flags().Changed("dist")
			f.planExplicit = cmd.Flags().Changed("plan")
			f.nonInteractive = a.nonInteractive
			f.root = cmd.Root()
			return a.runSetup(cmd.Context(), f, cmd.InOrStdin())
		},
	}
	cmd.Flags().BoolVar(&f.client, "client", false, "operator-side step, never root: generate ~/.ssh/id_ed25519_smith (or keep an agent-held key), add a fenced Include to ~/.ssh/config, offer to register the key for all sandboxes and offer shell completion for the login shell when no system-wide script is installed (same as --only client)")
	cmd.Flags().BoolVar(&f.noSSHConfig, "no-ssh-config", false, "with --client: do not touch ~/.ssh/config, only print the Include line")
	cmd.Flags().StringVar(&f.shellCompletion, "shell-completion", "", "yes|no: client step, set up shell completion for the login shell without asking: a fenced line at the end of ~/.zshrc, or the bash or fish script in your completion directory (--non-interactive alone means no, and only prints what to add)")
	cmd.Flags().StringSliceVar(&f.only, "only", nil, "run only these phases of the orchestrated install: host, client, image (repeatable or comma separated); doctor closes the run, except for --only client alone, which is the --client step")
	cmd.Flags().StringVar(&f.device, "device", "", "client step: device name the key is registered under (default: this host's name)")
	cmd.Flags().StringVar(&f.registerKey, "register-key", "", "yes|no: client step, register the key for all sandboxes without asking (--non-interactive alone means no)")
	cmd.Flags().BoolVar(&f.allowUnpinned, "allow-unpinned-helpers", false, "image step: pass --allow-unpinned-helpers to smith-imagebuild for a development image (the image records the gap)")
	cmd.Flags().BoolVar(&f.reapply, "reapply", false, "apply the reviewed plan again with this build, without the questions and the plan: the answers come from the saved plan, which must come out unchanged; sudo asks for the password, then client, image and doctor follow")
	cmd.Flags().BoolVar(&f.plan, "plan", true, "print the plan (default action)")
	cmd.Flags().BoolVar(&f.diff, "diff", false, "print a unified diff for every file the plan writes")
	cmd.Flags().BoolVar(&f.apply, "apply", false, "apply the plan; requires root and --approved")
	cmd.Flags().StringVar(&f.approved, "approved", "", "hash of the reviewed plan")
	cmd.Flags().StringVar(&f.remoteAccess, "remote-access", "", "yes|no: configure SSH remote access (gateway, operator relay)")
	cmd.Flags().StringVar(&f.iface, "interface", "", "private network interface that carries the gateway")
	cmd.Flags().StringVar(&f.gatewayHost, "gateway-host", "", "name or address clients use to reach this host (default: the hostname)")
	cmd.Flags().StringVar(&f.herdr, "herdr", "", "yes|no: install the Herdr client for the operator")
	cmd.Flags().StringVar(&f.adapters, "adapters", "", "comma-separated adapters for the image (claude, codex)")
	cmd.Flags().StringVar(&f.statePath, "state", setup.DefaultStatePath, "setup-state path")
	cmd.Flags().StringVar(&f.lockPath, "lock", "", "image lock path (default: images/versions.lock.yaml of the source tree when this smith runs from one, else runtime.image_lock from the configuration; --apply keeps the reviewed plan's; in a package build the lock the package installs under its data directory)")
	cmd.Flags().StringVar(&f.distDir, "dist", "", "directory holding the smith binaries to install (default: directory of this executable); refused by a package build, which installs no binaries")
	cmd.Flags().StringVar(&f.operator, "operator", "", "the human operator's account (default: SUDO_USER under sudo, else the current user); required when running as root without sudo")
	return cmd
}

func (a *app) uninstallCommand() *cobra.Command {
	var f setupFlags
	cmd := &cobra.Command{
		Use:   "uninstall",
		Short: "Plan the removal of everything install put on the host and apply an approved removal plan",
		Long: `uninstall builds the plan that removes what smith install put on the host, using
the install manifest recorded in the setup-state: only files whose checksum still
matches, only accounts install created, and only the fenced block it added to
sshd_config. Review the plan, then run
  sudo smith uninstall --apply --approved <hash>
Sandbox data is kept unless --purge-data yes is given, in which case it is
deleted as the very last step. uninstall --client removes the operator's own
client files, including the completion scripts install --client wrote, and the
fenced blocks it added to ~/.ssh/config and .zshrc; it runs without root.`,
		Args: noArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			f.configExplicit = cmd.Flags().Changed("config")
			f.nonInteractive = a.nonInteractive
			return a.runUninstall(cmd.Context(), f, cmd.InOrStdin())
		},
	}
	cmd.Flags().BoolVar(&f.client, "client", false, "as the operator, never root: remove this operator's client files instead of planning the host removal")
	cmd.Flags().StringVar(&f.purgeData, "purge-data", "", "yes|no: also delete sandbox data as the last step (asked interactively when omitted)")
	cmd.Flags().BoolVar(&f.diff, "diff", false, "print a unified diff for every file the plan changes")
	cmd.Flags().BoolVar(&f.apply, "apply", false, "apply the removal plan; requires root and --approved")
	cmd.Flags().StringVar(&f.approved, "approved", "", "hash of the reviewed removal plan")
	cmd.Flags().StringVar(&f.statePath, "state", setup.DefaultStatePath, "setup-state path")
	return cmd
}

// parseYesNo reads a yes/no answer flag; an empty value means no.
func parseYesNo(flag, value string) (bool, error) {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "":
		return false, nil
	case "yes", "y", "true", "1":
		return true, nil
	case "no", "n", "false", "0":
		return false, nil
	}
	return false, ops.Newf(ops.CategoryInvalidInput, "--%s must be yes or no, got %q", flag, value)
}

// loadConfigOrDefault tolerates a missing configuration file: on a fresh host
// setup is what writes it.
func (a *app) loadConfigOrDefault() (*config.Config, bool, error) {
	cfg, err := config.Load(a.configPath)
	if err == nil {
		return cfg, true, nil
	}
	if ops.CategoryOf(err) == ops.CategoryNotFound {
		return config.Default(), false, nil
	}
	return nil, false, err
}

func (a *app) loadLock(cfg *config.Config, explicit string) (*imagelock.Lock, error) {
	path := explicit
	if path == "" {
		path = cfg.Runtime.ImageLock
	}
	if path == "" {
		return nil, nil
	}
	lock, err := imagelock.Load(path)
	if err != nil {
		return nil, err
	}
	return lock, nil
}

func (a *app) runSetup(ctx context.Context, f setupFlags, stdin io.Reader) error {
	if ctx == nil {
		ctx = context.Background()
	}
	phases, err := parsePhases(f.only, f.client)
	if err != nil {
		return err
	}
	// Checked before anything runs: the client step reads it only after
	// the host phase may already have applied the plan.
	if _, err := parseYesNo("shell-completion", f.shellCompletion); err != nil {
		return err
	}
	orch := orchestrated(f, a.json, a.env().euid(), a.env().terminal())
	if f.reapply {
		if err := reapplyAllowed(f, orch, phases); err != nil {
			return err
		}
	}
	switch {
	case phases.only(phaseClient):
		// Today's --client, which scripts use non-interactively too.
		return a.setupClient(ctx, f, stdin)
	case phases != nil && f.apply:
		return ops.New(ops.CategoryInvalidInput, "--only selects phases of the orchestrated setup; --apply is the root step alone").
			WithRemediation("drop --only, or run `smith install --only ...` as the operator at a terminal")
	case phases != nil && !orch:
		return ops.New(ops.CategoryInvalidInput, "--only host and --only image run the orchestrated setup, which needs the operator (not root) at a terminal and no --json, --diff, --non-interactive or --plan").
			WithRemediation("for automation use `sudo smith install --apply --approved HASH`, `smith-imagebuild` and `smith image import` directly")
	}
	u := a.out()
	if orch {
		u.Header("smith install", chainText(phases))
	}
	if phases != nil && !phases.has(phaseHost) {
		return a.runChain(ctx, f, phases, stdin)
	}
	if orch {
		u.Section("Host", "plan, review and the root step through sudo")
	}
	// Everything below installs into or checks the build's install paths; a
	// build whose -ldflags line was wrong must fail here, loudly.
	if err := paths.Validate(); err != nil {
		return ops.Wrap(ops.CategoryInternal, err, "this build's install paths are unusable")
	}
	if paths.Package() && f.distExplicit {
		return ops.New(ops.CategoryInvalidInput, "--dist is not accepted: this build was installed by a package; setup installs no binaries").
			WithRemediation("upgrade Smith through the package manager; `smith install` then only writes the host state")
	}
	// A reviewed plan is remembered (ADR-0013): `--apply --approved <hash>`
	// takes the answers, lock and dist paths from it instead of asking for
	// them again. The hash stays the authority: a tampered file yields a
	// different plan and is refused.
	saved, _ := loadReviewedPlan(reviewedPlanPath(setupPlanFile))
	if f.reapply && saved == nil {
		return ops.New(ops.CategoryPrecondition, "--reapply repeats the reviewed plan, and no saved plan was found").
			WithRemediation("run `smith install` as the operator, review the plan and approve it; --reapply then repeats it with a newer build")
	}
	// The version lock (ADR-0018): an explicit --lock wins. A plan is made
	// with the lock of the source tree this smith was built in, when it
	// runs from one, because the binaries setup installs come from that
	// same tree and the two belong together; --apply keeps the lock the
	// reviewed plan was made with, so the hash still matches.
	lockSource := ""
	if f.lockPath != "" {
		lockSource = "--lock"
	}
	if f.lockPath == "" && !f.apply && !paths.Package() {
		if f.lockPath = a.treeLockPath(); f.lockPath != "" {
			lockSource = "the tree of this smith"
		}
	}
	if saved != nil && f.lockPath == "" && saved.LockPath != "" {
		f.lockPath, lockSource = saved.LockPath, "the reviewed plan"
	}
	if !paths.Package() {
		f.distDir = a.installDistDir(f.distDir, f.apply, saved)
	}
	if f.lockPath == "" && !paths.Package() {
		if f.lockPath = a.treeLockPath(); f.lockPath != "" {
			lockSource = "the tree of this smith"
		}
	}
	// A package ships the version lock inside the images tree it installs
	// under the data directory (ADR-0017 D5); that is the copy setup installs
	// next to the configuration (ADR-0013) unless --lock says otherwise. A
	// tarball build keeps today's default, runtime.image_lock.
	if paths.Package() && f.lockPath == "" {
		f.lockPath, lockSource = packageLockPath(), "the package data directory"
		if _, err := os.Stat(f.lockPath); err != nil {
			return ops.New(ops.CategoryPrecondition, "the version lock "+f.lockPath+" is missing; the smith-host package installs it together with the image recipes").
				WithRemediation("reinstall the smith-host package, or pass --lock with the path of a lock file")
		}
	}
	cfg, cfgExists, err := a.loadConfigOrDefault()
	if err != nil {
		return err
	}
	lock, err := a.loadLock(cfg, f.lockPath)
	if err != nil && f.lockPath != "" {
		return err
	}
	if lockSource == "" && cfg.Runtime.ImageLock != "" {
		lockSource = "runtime.image_lock in " + a.configPath
	}
	// The lock file itself is installed next to the configuration so that
	// doctor and lock verify work on a host without the repository.
	lockContent := ""
	if lockPath := firstNonEmpty(f.lockPath, cfg.Runtime.ImageLock); lockPath != "" {
		if data, err := os.ReadFile(filepath.Clean(lockPath)); err == nil {
			lockContent = string(data)
		}
	}
	t := u.Begin("inspecting the host")
	facts, err := hostfacts.Default().Collect(ctx, hostfacts.Options{})
	if err != nil {
		t.Fail("")
		return ops.Wrap(ops.CategoryInternal, err, "host inspection failed")
	}
	t.Discard()
	answers, err := a.answers(f, facts, lock, saved, stdin)
	if err != nil {
		return err
	}
	// In tarball mode the binaries come from --dist or from the directory of
	// this executable (a build tree). In package mode there is nothing to
	// enumerate: the package installed the binaries, and listing the
	// directory of this executable would mean listing all of /usr/bin. The
	// plan needs two host facts instead: whether the package's static units
	// are in place and whether a tarball install was left behind.
	distDir := f.distDir
	var distFiles, unitFiles []string
	tarballDaemon := false
	if paths.Package() {
		distDir = ""
		for _, name := range setup.SystemUnits {
			if _, err := os.Stat(setup.StaticUnitPath(name)); err == nil {
				unitFiles = append(unitFiles, name)
			}
		}
		if _, err := os.Stat(setup.TarballDaemonPath); err == nil {
			tarballDaemon = true
		}
	} else {
		if distDir == "" {
			if exe, err := os.Executable(); err == nil {
				distDir = filepath.Dir(exe)
			}
		}
		if entries, err := os.ReadDir(distDir); err == nil {
			for _, e := range entries {
				if !e.IsDir() {
					distFiles = append(distFiles, e.Name())
				}
			}
		}
	}
	operator := facts.CurrentUser.Name
	if f.operator != "" {
		operator = f.operator
	} else if facts.CurrentUser.UID == 0 {
		su := os.Getenv("SUDO_USER")
		if su == "" {
			// A plan built as plain root would make root the operator: added
			// to smith-control, named in the manifest. That is never right.
			return ops.New(ops.CategoryInvalidInput, "running as root without SUDO_USER: setup cannot tell which account is the operator").
				WithRemediation("run `sudo smith install ...` from the operator's account, or pass --operator NAME")
		}
		operator = su
	}
	// A fresh host has no configuration yet; setup writes the system-wide
	// one unless the operator pointed --config elsewhere on purpose.
	configPath := a.configPath
	if !cfgExists && !f.configExplicit {
		configPath = "/etc/smith/config.yaml"
	}
	// An earlier apply leaves a setup-state; its manifest keeps the record
	// of what setup created, so a re-run does not turn those into "reused".
	var previous *setup.State
	if prev, err := setup.LoadState(f.statePath); err == nil {
		previous = prev
	}
	completions, err := completionScripts(f.root)
	if err != nil {
		return err
	}
	plan, err := setup.Build(setup.Inputs{
		Config: cfg, Lock: lock, Facts: facts, Answers: answers, Operator: operator,
		StatePath: f.statePath, ConfigPath: configPath, DistDir: distDir, DistFiles: distFiles, ConfigExists: cfgExists,
		UnitFiles: unitFiles, TarballDaemonPresent: tarballDaemon,
		Previous: previous, LockContent: lockContent, Completions: completions,
	})
	if err != nil {
		return err
	}
	// Notes are outside the hash; this one says which lock the plan was made
	// with, since the default is no longer a single fixed path.
	if lp := firstNonEmpty(f.lockPath, cfg.Runtime.ImageLock); lp != "" {
		plan.Notes = append(plan.Notes, "image lock: "+absOrSame(lp)+" (from "+lockSource+")")
	}
	if f.apply {
		// The refusal itself belongs to Apply, which is the authority on the
		// hash; this only replaces its generic message with the actual
		// reason, which is usually a different smith build. Apply's own
		// checks keep their order: not being root, and blockers, are more
		// fundamental than the hash and are reported first.
		if os.Geteuid() == 0 && len(plan.Blockers) == 0 && f.approved != plan.Hash() {
			return explainRefusedApply(saved, plan, f.approved, reviewedPlanPath(setupPlanFile))
		}
		if err := a.applyPlan(ctx, plan, f, "setup-apply"); err != nil {
			return err
		}
		if !a.json {
			u.Step(ui.OK, "setup applied; state written to "+f.statePath)
		}
		return nil
	}
	// --reapply reviews nothing and asks nothing, so it leaves the Herdr
	// installer alone too: the answer stays in the plan (it is part of the
	// hash), the installer ran when the plan was reviewed.
	if f.reapply {
		if err := reapplyUnchanged(saved, plan); err != nil {
			return err
		}
	} else if answers.InstallHerdr && !f.nonInteractive {
		if err := a.herdrFlow(ctx, lock, answers.HerdrPinned, stdin); err != nil {
			return err
		}
	}
	savedTo, saveErr := saveReviewedPlan(reviewedPlanPath(setupPlanFile), reviewedPlan{Hash: plan.Hash(), Answers: answers,
		Sections: plan.Sections(), Version: version.Version, Commit: version.Commit, Binary: selfPath(),
		LockPath: absOrSame(f.lockPath), DistDir: absOrSame(distDir), StatePath: f.statePath, SavedAt: time.Now().UTC()})
	switch {
	case a.json:
		return setup.WriteJSON(a.stdout, plan)
	case f.diff:
		setup.WriteDiff(a.stdout, plan, func(p string) ([]byte, error) { return os.ReadFile(filepath.Clean(p)) })
		return nil
	default:
		// A repeated plan is not printed again: it is the one the operator
		// reviewed, and its blockers are the only thing new to read.
		if f.reapply && len(plan.Blockers) == 0 {
			u.Info("the plan is unchanged since it was reviewed on " + saved.SavedAt.Local().Format("2006-01-02 15:04") + "; applying it again with this build")
		} else {
			setup.WriteText(a.stdout, plan)
			u.Gap()
		}
		if saveErr != nil {
			u.Note("the reviewed plan could not be saved (" + saveErr.Error() + "); pass the answer flags to --apply")
		} else if !f.reapply {
			u.Step(ui.OK, "reviewed answers saved in "+tildePath(savedTo))
			u.Detail("--apply reads them from there, so no answer flags are needed")
		}
		if !orch {
			if saveErr == nil {
				a.applyNext(plan, "install --apply --approved "+plan.Hash())
			}
			return nil
		}
		if err := a.hostPhase(ctx, f, phases, plan, previous, saveErr, stdin); err != nil {
			if errors.Is(err, errSetupStopped) {
				return nil
			}
			return err
		}
		if len(phases.remainingAfter(phaseHost)) == 0 && phases != nil {
			return a.closeChain(ctx, f, nil)
		}
		return a.runChain(ctx, f, phases, stdin)
	}
}

// applyNext closes a reviewed plan that was not applied: the root command
// that applies it, or, while blockers remain, why there is none yet.
func (a *app) applyNext(plan *setup.Plan, args string) {
	switch n := len(plan.Blockers); n {
	case 0:
		a.out().Instruction("review the plan above, then apply it as root", "sudo "+setup.SelfCommand()+" "+args)
	case 1:
		a.out().Note("1 blocker listed above: apply is refused until it is resolved")
	default:
		a.out().Note(fmt.Sprintf("%d blockers listed above: apply is refused until they are resolved", n))
	}
}

// applyPlan runs an approved plan as root: one step line per plan step,
// the report under --json, and what a failing step printed.
func (a *app) applyPlan(ctx context.Context, plan *setup.Plan, f setupFlags, kind string) error {
	// The applier refuses before its first step without root, with another
	// hash or with blockers; only an apply that is going to run shows the
	// first step as running.
	runs := os.Geteuid() == 0 && len(plan.Blockers) == 0 && f.approved == plan.Hash()
	progress := newApplyProgress(a.out(), plan.Steps, runs)
	applier := setup.DefaultApplier(progress)
	applier.StatePath = f.statePath
	report, err := applier.Apply(ctx, plan, f.approved)
	progress.close()
	if a.json {
		_ = cliout.WriteJSON(a.stdout, kind, report)
	} else if report != nil && err != nil {
		a.printFailedStep(report)
	}
	return err
}
