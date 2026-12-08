package main

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/darkodemic/smith/internal/cliout/ui"
	"github.com/darkodemic/smith/internal/herdrmachines"
	"github.com/darkodemic/smith/internal/hostfacts"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/paths"
	"github.com/darkodemic/smith/internal/setup"
	"github.com/darkodemic/smith/internal/version"
)

// runUninstall builds, shows or applies the removal plan (ADR-0014).
func (a *app) runUninstall(ctx context.Context, f setupFlags, stdin io.Reader) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if f.client {
		return a.uninstallClient(f, stdin)
	}
	if err := paths.Validate(); err != nil {
		return ops.Wrap(ops.CategoryInternal, err, "this build's install paths are unusable")
	}
	st, err := setup.LoadState(f.statePath)
	if err != nil {
		if ops.CategoryOf(err) == ops.CategoryNotFound {
			return ops.New(ops.CategoryNotFound, "nothing to uninstall: no setup-state at "+f.statePath).
				WithRemediation("setup was never applied on this host, or the state was removed already; for leftovers follow docs/runbooks/recovery-and-lifecycle.md section 5")
		}
		return err
	}
	cfg, _, err := a.loadConfigOrDefault()
	if err != nil {
		return err
	}
	u := a.out()
	t := u.Begin("inspecting the host")
	facts, err := hostfacts.Default().Collect(ctx, hostfacts.Options{})
	if err != nil {
		t.Fail("")
		return ops.Wrap(ops.CategoryInternal, err, "host inspection failed")
	}
	t.Discard()
	var answers setup.UninstallAnswers
	savedUn, _ := loadReviewedPlan(reviewedPlanPath(uninstallPlanFile))
	switch {
	case f.purgeData != "":
		purge, err := parseYesNo("purge-data", f.purgeData)
		if err != nil {
			return err
		}
		answers.PurgeData = purge
	case (f.apply || f.nonInteractive) && savedUn != nil && savedUn.Uninstall != nil:
		answers = *savedUn.Uninstall
	case f.apply || f.nonInteractive:
		return ops.New(ops.CategoryInvalidInput, "uninstall needs the data decision: pass --purge-data yes or --purge-data no, or review the plan first so it is saved").
			WithRemediation("run `smith uninstall` as the operator; the reviewed plan is saved and --apply reads the decision from it")
	default:
		purge, err := a.prompter(stdin).Confirm("Delete sandbox data too (every volume and image, the registry, identities, secret store, configuration)? This cannot be undone.", false)
		if err != nil {
			return err
		}
		answers.PurgeData = purge
	}
	operator := facts.CurrentUser.Name
	if facts.CurrentUser.UID == 0 {
		if su := os.Getenv("SUDO_USER"); su != "" {
			operator = su
		}
	}
	plan, err := setup.BuildUninstall(setup.UninstallInputs{Config: cfg, Facts: facts, State: st, StatePath: f.statePath, Answers: answers, Operator: operator})
	if err != nil {
		return err
	}
	if f.apply {
		if os.Geteuid() == 0 && len(plan.Blockers) == 0 && f.approved != plan.Hash() {
			return explainRefusedApply(savedUn, plan, f.approved, reviewedPlanPath(uninstallPlanFile))
		}
		if err := a.applyPlan(ctx, plan, f, "setup-uninstall"); err != nil {
			return err
		}
		if !a.json {
			u.Step(ui.OK, "uninstall applied; the retired setup-state is at /var/lib/smith-uninstall-state.json")
			a.next(ui.NextItem{Command: "smith uninstall --client", What: "as the operator: remove your own client files"},
				ui.NextItem{Command: "smith doctor", What: "must report no Smith accounts, units, tables or drop-ins"})
		}
		return nil
	}
	savedTo, saveErr := saveReviewedPlan(reviewedPlanPath(uninstallPlanFile), reviewedPlan{Hash: plan.Hash(), Uninstall: &answers,
		StatePath: f.statePath, Sections: plan.Sections(), Version: version.Version, Commit: version.Commit, Binary: selfPath(),
		SavedAt: time.Now().UTC()})
	switch {
	case a.json:
		return setup.WriteJSON(a.stdout, plan)
	case f.diff:
		setup.WriteDiff(a.stdout, plan, func(p string) ([]byte, error) { return os.ReadFile(filepath.Clean(p)) })
		return nil
	default:
		setup.WriteText(a.stdout, plan)
		u.Gap()
		args := "uninstall --apply --approved " + plan.Hash()
		if saveErr == nil {
			u.Step(ui.OK, "data decision saved in "+tildePath(savedTo))
			u.Detail("--apply reads it from there")
		} else {
			// Without the saved plan the apply needs the decision again.
			purge := "no"
			if answers.PurgeData {
				purge = "yes"
			}
			args += " --purge-data " + purge
		}
		a.applyNext(plan, args)
		return nil
	}
}

// uninstallClient removes the operator's own client files. It runs as the
// operator; in the shared files ~/.ssh/config and .zshrc it strips only the
// fenced block install --client added, and a line the operator wrote stays.
func (a *app) uninstallClient(f setupFlags, stdin io.Reader) error {
	if os.Geteuid() == 0 {
		return ops.New(ops.CategoryUnauthorized, "uninstall --client runs as the operator, not as root")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ops.Wrap(ops.CategoryPrecondition, err, "cannot determine the home directory")
	}
	u := a.out()
	purge := false
	if f.purgeData != "" {
		if purge, err = parseYesNo("purge-data", f.purgeData); err != nil {
			return err
		}
	}
	targets := []string{
		filepath.Join(home, ".ssh", "smith.conf"),
		filepath.Join(home, ".ssh", "smith_known_hosts"),
		filepath.Join(home, ".config", paths.DirName, "remotes.yaml"),
	}
	if r := os.Getenv("SMITH_REMOTES"); r != "" {
		targets[2] = r
	}
	if p, err := herdrSwitchPath(); err == nil {
		targets = append(targets, p)
	}
	targets = append(targets, clientCompletionFiles(home)...)
	// The sandboxes saved as machines in the operator's Herdr go with the
	// client files (ADR-0028 D8); the operator's other machines stay.
	herdrCLI, _, profiles, herdrErr := herdrLocal(context.Background())
	var machines []herdrmachines.Profile
	var herdrRec *herdrmachines.Record
	herdrRecPath := ""
	if herdrErr == nil {
		if rec, path, _, err := loadHerdrRecord(profiles); err == nil {
			herdrRec, herdrRecPath = rec, path
			for _, p := range profiles {
				if herdrmachines.Owned(p, rec) {
					machines = append(machines, p)
				}
			}
		}
	}
	// The same for the sandboxes that are machines of the operator's hc
	// (ADR-0038 D8).
	coreCLI, coreMachines, coreRec, coreRecPath := herdrCoreOwned(context.Background())
	keyPath := filepath.Join(home, ".ssh", "id_ed25519_smith")
	if purge {
		// The .pub goes only together with a private key setup could have
		// generated; a .pub on its own belongs to a key in the operator's
		// agent, which setup never made.
		if _, err := os.Stat(keyPath); err == nil {
			targets = append(targets, keyPath, keyPath+".pub")
		} else if _, err := os.Stat(keyPath + ".pub"); err == nil {
			u.Info(tildePath(keyPath) + ".pub belongs to an agent-held key setup did not create; kept")
		}
	}
	var present []string
	for _, t := range targets {
		if _, err := os.Lstat(t); err == nil {
			present = append(present, t)
		}
	}
	zshBlock := zshCompletionFenced(home)
	if len(present) == 0 && len(machines) == 0 && len(coreMachines) == 0 && zshBlock == "" {
		u.Info("no client files to remove")
	} else if !f.nonInteractive {
		u.Note("client files to remove")
		for _, p := range present {
			u.Detail(p)
		}
		for _, m := range machines {
			u.Detail("Herdr machine " + m.Label + " (" + m.Target + ")")
		}
		for _, m := range coreMachines {
			u.Detail("hc machine " + m.Name + " (" + m.Target + ")")
		}
		if zshBlock != "" {
			u.Detail("the fenced zsh completion line in " + zshBlock)
		}
		ok, err := a.prompter(stdin).Confirm("Remove these files?", false)
		if err != nil {
			return err
		}
		if !ok {
			u.Info("nothing removed")
			return nil
		}
	}
	for _, t := range present {
		if err := os.Remove(t); err != nil {
			return ops.Wrap(ops.CategoryBackend, err, "cannot remove "+t)
		}
		u.Step(ui.OK, "removed "+t)
	}
	if len(machines) > 0 {
		a.reportHerdrSync(removeHerdrMachines(context.Background(), herdrCLI, machines, herdrRec, "smith uninstall --client"), false)
	}
	// The record goes with the client files once it holds nothing; one
	// that still names a machine whose removal failed stays for the retry.
	if herdrRec != nil {
		if len(herdrRec.Profiles) == 0 {
			_ = os.Remove(herdrRecPath)
		} else if err := saveHerdrRecord(herdrRec, herdrRecPath); err != nil {
			u.Note(ops.Coerce(err).Message)
		}
	}
	if coreRec != nil {
		if len(coreMachines) > 0 {
			a.reportHerdrSync(&herdrSyncReport{Retry: "smith uninstall --client",
				Core: removeHerdrCoreMachines(context.Background(), coreCLI, coreMachines, coreRec)}, false)
		} else {
			coreRec.Declined = nil
		}
		// Like the Herdr record: it stays only while it names a machine
		// whose removal failed.
		if err := saveHerdrCoreRecord(coreRec, coreRecPath); err != nil {
			u.Note(ops.Coerce(err).Message)
		}
	}
	if err := a.removeSSHConfigInclude(home, "~/.ssh/smith.conf", filepath.Join(home, ".ssh", "smith.conf")); err != nil {
		return err
	}
	if err := a.removeZshCompletion(home); err != nil {
		u.Note("the zsh completion block is not removed: " + ops.Coerce(err).Message)
	}
	u.Instruction("devices registered with `smith remote add` on other machines keep their entries in their own remotes registry; delete this host's entry there by hand", "")
	return nil
}
