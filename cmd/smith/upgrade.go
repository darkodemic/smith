package main

import (
	"strings"

	core "github.com/darkodemic/smith/internal/client"

	"github.com/spf13/cobra"

	"github.com/darkodemic/smith/internal/cliout"
	"github.com/darkodemic/smith/internal/cliout/ui"
	"github.com/darkodemic/smith/internal/controlapi"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/sandbox"
)

func (a *app) gcCommand() *cobra.Command {
	var apply bool
	cmd := &cobra.Command{
		Use:   "gc",
		Short: "List Smith-owned resources that no live sandbox references",
		Long: "Runtimes whose sandbox is gone or superseded, volumes of removed sandboxes, port leases without an owner, and images an image refresh built\n" +
			"that no tag names and no sandbox runs any more. Nothing is removed unless --apply is given.\n" +
			"Volumes of a live sandbox are never listed: use `smith destroy NAME --purge` for those.",
		Args: noArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			cl, err := a.connect(ctx)
			if err != nil {
				return err
			}
			defer cl.close()
			var report sandbox.GCReport
			running, done := "looking for unreferenced resources", "looked for unreferenced resources"
			if apply {
				running, done = "collecting unreferenced resources", "collected unreferenced resources"
			}
			t := a.out().Begin(running)
			err = cl.call(ctx, controlapi.MethodSystemGC, controlapi.GCParams{Apply: apply}, &report, nil, lifecycleTimeout)
			if err := t.End(err, done); err != nil {
				return err
			}
			if a.json {
				return cliout.WriteJSON(a.stdout, "gc", report)
			}
			u := a.out()
			if len(report.Items) == 0 && len(report.Kept) == 0 {
				u.Info("nothing to collect")
			} else {
				rows := make([][]string, 0, len(report.Items)+len(report.Kept))
				for _, it := range report.Items {
					state := "listed"
					if it.Removed {
						state = "removed"
					} else if it.Error != "" {
						state = "error: " + it.Error
					}
					rows = append(rows, []string{it.Kind, it.Name, it.SandboxID, it.Reason, state})
				}
				for _, it := range report.Kept {
					rows = append(rows, []string{it.Kind, it.Name, it.SandboxID, it.Reason, "kept"})
				}
				st := u.OutStyle()
				a.out().Table([]string{"KIND", "NAME", "SANDBOX", "REASON", "STATE"}, rows, func(_, col int, cell string) string {
					switch {
					case col != 4:
						return cell
					case cell == "removed":
						return st.Green(cell)
					case strings.HasPrefix(cell, "error"):
						return st.Red(cell)
					}
					return st.Dim(cell)
				})
				if len(report.Items) == 0 {
					u.Info("nothing to collect; the kept rows say what stays and why")
				}
			}
			for _, w := range report.Warnings {
				u.Note(w)
			}
			if !report.Applied && len(report.Items) > 0 {
				u.Info("dry run: nothing was removed")
				a.next(ui.NextItem{Command: "smith gc --apply", What: "remove the resources listed above"})
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&apply, "apply", false, "remove the listed resources")
	return cmd
}

func (a *app) upgradeCommand() *cobra.Command {
	var opts controlapi.UpgradeParams
	var all, yes bool
	cmd := &cobra.Command{
		Use:   "upgrade NAME",
		Short: "Move one sandbox to a new image and prove that it comes back",
		Long: "Without --apply this is a preflight only: the target image is resolved, compared with the digest the sandbox is pinned to, and the backup and smoke checks are reported.\n" +
			"With --apply the sandbox is stopped, exported as a backup, re-pointed at the new image and started again; the smoke check then verifies that the agent continues the same conversation.\n" +
			"A start that fails restores the previous pin and starts the sandbox on it again. Upgrade one sandbox first and only continue after its smoke check passes.\n" +
			"With --all every running or stopped sandbox on the host is checked, whatever the project context, and the preflights are shown in one table; " +
			"a sandbox that already runs the target image is skipped. With --all --apply the sandboxes are upgraded one at a time, each with its own backup and rollback, " +
			"and a failure does not stop the others; it asks first on a terminal and refuses without one, and in --json mode, unless --yes is given.",
		Args: refOrAll(&all, exactArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			err := refuseWithAll(cmd, all)
			if err != nil {
				return err
			}
			ctx := cmd.Context()
			if all {
				return a.upgradeAll(ctx, opts, yes)
			}
			if opts.Name, err = a.sandboxArg(args[0]); err != nil {
				return err
			}
			cl, err := a.connect(ctx)
			if err != nil {
				return err
			}
			defer cl.close()
			var report sandbox.UpgradeReport
			running := "checking the upgrade of " + opts.Name
			if opts.Apply {
				running = "upgrading " + opts.Name
			}
			t := a.out().Begin(running)
			err = core.UpgradeInto(ctx, cl.Session, opts, &report, a.progressPrinter())
			if err != nil {
				return t.End(err, "")
			}
			t.Discard()
			if a.json {
				return cliout.WriteJSON(a.stdout, "upgrade", report)
			}
			a.printUpgrade(&report)
			if report.Applied && (report.RolledBack || report.Failure != "") {
				return errUpgradeFailed
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&all, "all", false, "check, or with --apply upgrade, every running or stopped sandbox on the host, one at a time")
	cmd.Flags().BoolVar(&yes, "yes", false, "skip the confirmation of --all --apply")
	cmd.Flags().StringVar(&opts.Image, "image", "", "new image reference; without it the sandbox's current reference is resolved again")
	cmd.Flags().BoolVar(&opts.Apply, "apply", false, "run the upgrade instead of only reporting the preflight")
	cmd.Flags().BoolVar(&opts.NoBackup, "no-backup", false, "skip the pre-upgrade export")
	cmd.Flags().BoolVar(&opts.NoAgent, "no-agent", false, "bring the sandbox back without the agent; the smoke check then covers the runtime only")
	return cmd
}

// errUpgradeFailed gives `smith upgrade --apply` a non-zero exit when the
// report itself says the upgrade did not hold, without hiding the report.
var errUpgradeFailed = ops.New(ops.CategoryBackend, "the upgrade did not hold; see the steps above").
	WithRemediation("the sandbox was left on a working image; fix the new image and try again, or restore the backup with `smith import`")

func (a *app) printUpgrade(r *sandbox.UpgradeReport) {
	u := a.out()
	u.Step(ui.Pointer, r.Sandbox+": "+pinText(r.FromRef, r.FromDigest)+" -> "+pinText(r.ToRef, r.ToDigest))
	if !r.Changed {
		u.Detail("the target resolves to the digest the sandbox already runs; the upgrade is only a restart")
	}
	for _, c := range r.Checks {
		u.Step(upgradeStatus(c.Status), c.Name+": "+c.Detail)
		if c.Status != sandbox.UpgradeOK && c.Remediation != "" {
			u.Detail(c.Remediation)
		}
	}
	if !r.Applied {
		for _, n := range r.Notes {
			u.Note(n)
		}
		if r.Ready {
			u.Info("preflight only: nothing was changed")
			a.next(ui.NextItem{Command: "smith upgrade " + r.Sandbox + " --apply", What: "run the upgrade"})
		} else {
			u.Info("preflight only: the upgrade cannot run until the failing checks are cleared")
		}
		return
	}
	u.Gap()
	for _, st := range r.Steps {
		u.Step(upgradeStatus(st.Status), st.Name+": "+st.Detail)
	}
	switch {
	case r.RolledBack:
		u.Step(ui.Failed, "the upgrade was rolled back; the sandbox is on its previous image")
	case r.Failure != "":
		u.Step(ui.Failed, "the sandbox runs on the new image but the smoke check failed: "+r.Failure)
	case r.Resumed:
		u.Step(ui.OK, "smoke check passed: the sandbox came back on the new image with the same conversation")
	default:
		u.Step(ui.Warning, "the sandbox came back on the new image; the smoke check did not cover the agent")
	}
	if r.BackupPath != "" {
		u.Detail("backup: " + r.BackupPath)
	}
}

// upgradeStatus maps an upgrade check or step status to a step symbol.
func upgradeStatus(status string) ui.Status {
	switch status {
	case sandbox.UpgradeOK:
		return ui.OK
	case sandbox.UpgradeWarn:
		return ui.Warning
	case sandbox.UpgradeFail:
		return ui.Failed
	}
	return ui.Skipped
}

// pinText renders a reference with its digest for the upgrade header.
func pinText(ref, digest string) string {
	if digest == "" {
		return ref
	}
	short := digest
	if i := strings.Index(short, ":"); i >= 0 && len(short) > i+13 {
		short = short[:i+13]
	}
	return ref + " (" + short + ")"
}
