package sandbox

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/darkodemic/smith/internal/agent"
	"github.com/darkodemic/smith/internal/backend"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/store"
)

// Check statuses of an upgrade preflight. A single fail makes the plan
// unusable; a warn is something the operator should read but that does not
// block the upgrade.
const (
	UpgradeOK   = "ok"
	UpgradeWarn = "warn"
	UpgradeFail = "fail"
)

// Step statuses of an applied upgrade.
const (
	StepDone    = "done"
	StepSkipped = "skipped"
	StepFailed  = "failed"
)

// UpgradeCheck is one preflight answer. Remediation is filled in only when
// the operator has to do something before the upgrade can run.
type UpgradeCheck struct {
	Name        string `json:"name"`
	Status      string `json:"status"`
	Detail      string `json:"detail"`
	Remediation string `json:"remediation,omitempty"`
}

// UpgradeStep is one step of an applied upgrade, in the order it ran.
type UpgradeStep struct {
	Name   string `json:"name"`
	Status string `json:"status"`
	Detail string `json:"detail,omitempty"`
}

// UpgradeOptions tune what the upgrade does.
type UpgradeOptions struct {
	// Image is the new image reference. Empty keeps the sandbox's current
	// reference and only re-resolves it, which is how a rebuilt tag with the
	// same name is picked up.
	Image string
	// NoBackup skips the pre-upgrade export. The default is to take one,
	// because the export is the only rollback that does not depend on the
	// old image still existing.
	NoBackup bool
	// NoAgent brings the sandbox back without the agent. The smoke check
	// then covers the runtime only.
	NoAgent bool
}

// UpgradeReport is the preflight and, after an apply, what happened.
type UpgradeReport struct {
	Sandbox    string `json:"sandbox"`
	FromRef    string `json:"from_ref"`
	FromDigest string `json:"from_digest,omitempty"`
	ToRef      string `json:"to_ref"`
	ToDigest   string `json:"to_digest,omitempty"`
	// Changed is false when the target resolves to the digest the sandbox
	// already runs; the upgrade is then only a restart.
	Changed bool `json:"changed"`
	// WasRunning records the state the upgrade started from; a sandbox that
	// was stopped is stopped again after the smoke check.
	WasRunning bool `json:"was_running"`
	// ConversationBefore is the native agent conversation the sandbox owned
	// before the upgrade, and Conversation the one it owns after it.
	ConversationBefore string `json:"conversation_before,omitempty"`
	Conversation       string `json:"conversation,omitempty"`

	Checks []UpgradeCheck `json:"checks"`
	// Ready is true when no check failed.
	Ready bool `json:"ready"`

	Applied bool          `json:"applied"`
	Steps   []UpgradeStep `json:"steps,omitempty"`
	// BackupPath is the export written before the image was changed.
	BackupPath string `json:"backup_path,omitempty"`
	// Resumed is true when the smoke check saw the agent continue the
	// conversation it had before the upgrade.
	Resumed bool `json:"resumed,omitempty"`
	// RolledBack is true when the new image did not come up and the previous
	// pin was restored.
	RolledBack bool         `json:"rolled_back,omitempty"`
	Failure    string       `json:"failure,omitempty"`
	Info       *SandboxInfo `json:"sandbox_info,omitempty"`
	Notes      []string     `json:"notes,omitempty"`
}

func (r *UpgradeReport) check(name, status, detail, remediation string) {
	r.Checks = append(r.Checks, UpgradeCheck{Name: name, Status: status, Detail: detail, Remediation: remediation})
}

func (r *UpgradeReport) step(name, status, detail string) {
	r.Steps = append(r.Steps, UpgradeStep{Name: name, Status: status, Detail: detail})
}

// failedChecks lists the names of the checks that block the upgrade.
func (r *UpgradeReport) failedChecks() []string {
	var out []string
	for _, c := range r.Checks {
		if c.Status == UpgradeFail {
			out = append(out, c.Name)
		}
	}
	return out
}

// UpgradePlan runs the preflight for an image or provider upgrade without
// touching the sandbox: it resolves the target image, compares it with the
// pinned digest, and reports whether a backup and a smoke resume are
// possible. Nothing here starts or stops anything.
func (s *Service) UpgradePlan(ctx context.Context, name string, opts UpgradeOptions) (*UpgradeReport, error) {
	sess, err := s.sandboxByName(ctx, name)
	if err != nil {
		return nil, err
	}
	return s.upgradePlan(ctx, sess, opts)
}

func (s *Service) upgradePlan(ctx context.Context, sess *store.Sandbox, opts UpgradeOptions) (*UpgradeReport, error) {
	report := &UpgradeReport{Sandbox: sess.Name, FromRef: sess.ImageRef, FromDigest: sess.ImageDigest,
		ToRef: sess.ImageRef, WasRunning: RuntimeState(sess.ObservedRuntimeState) == RuntimeRunning}
	if opts.Image != "" {
		report.ToRef = opts.Image
	}

	// The runtime state decides whether an upgrade can run at all. Only a
	// settled sandbox can be stopped, re-pointed and started again.
	switch state := RuntimeState(sess.ObservedRuntimeState); state {
	case RuntimeRunning, RuntimeStopped:
		report.check("state", UpgradeOK, "the runtime is "+string(state), "")
	case RuntimePaused:
		report.check("state", UpgradeFail, "the runtime is paused", "run `smith unpause "+sess.Name+"` first; a paused runtime cannot be stopped cleanly")
	case RuntimeDeleted, RuntimeArchived:
		report.check("state", UpgradeFail, "the sandbox is "+string(state), "there is nothing left to upgrade")
	default:
		report.check("state", UpgradeFail, "the runtime is "+string(state),
			"wait for the operation in flight to finish, or run `smith reconcile` if the state is stale")
	}

	// The target image has to exist before anything is stopped.
	digest, err := s.backend.ResolveImage(ctx, report.ToRef)
	switch {
	case err != nil:
		report.check("image", UpgradeFail, "image "+report.ToRef+" cannot be resolved: "+ops.Coerce(err).Error(),
			"build or pull the image first, and verify the pin with `smith lock verify`")
	default:
		report.ToDigest = digest
		report.Changed = digest != sess.ImageDigest
		if report.Changed {
			report.check("image", UpgradeOK, "image "+report.ToRef+" resolves to "+shortDigest(digest), "")
		} else {
			report.check("image", UpgradeWarn, "the sandbox already runs "+shortDigest(digest),
				"the upgrade would only restart the sandbox; pass a new --image or rebuild the tag first")
		}
	}

	// The backup exports the volumes through a helper on the sandbox's
	// current image, and a rollback starts it again; both need that image
	// to still be present. Checking here fails the preflight instead of the
	// apply, and the message says what actually went missing.
	if sess.ImageDigest != "" {
		if _, err := s.backend.ResolveImage(ctx, sess.ImageDigest); err != nil {
			report.check("current-image", UpgradeFail, "the image the sandbox is pinned to, "+shortDigest(sess.ImageDigest)+", is not present: "+ops.Coerce(err).Error(),
				"the backup and a rollback both need it; re-import that build, or upgrade with --no-backup and accept that a failed start cannot roll back")
		} else {
			report.check("current-image", UpgradeOK, "the current image "+shortDigest(sess.ImageDigest)+" is present for the backup and a rollback", "")
		}
	}

	// A backup is the rollback that survives the old image being deleted.
	switch {
	case opts.NoBackup:
		report.check("backup", UpgradeWarn, "no backup is taken (--no-backup)",
			"without it a rollback depends on the previous image still being present")
	default:
		if _, ok := s.backend.(backend.VolumeArchiver); !ok {
			report.check("backup", UpgradeWarn, "this backend cannot archive sandbox volumes", "upgrade without a backup or export by hand")
		} else if dir, err := s.backupDir(); err != nil {
			report.check("backup", UpgradeFail, "the backup directory is not usable: "+ops.Coerce(err).Error(),
				"fix the permissions of the state directory, or pass --no-backup")
		} else {
			report.check("backup", UpgradeOK, "the backup is written under "+dir, "")
		}
	}

	// The smoke check compares the conversation before and after.
	binding, err := s.store.GetAgentBinding(ctx, sess.ID)
	switch {
	case err != nil:
		report.check("agent", UpgradeWarn, "the sandbox has no agent binding", "the smoke check covers the runtime only")
	default:
		report.ConversationBefore = binding.NativeSessionID
		if _, aerr := s.adapter(binding.Adapter); aerr != nil {
			report.check("agent", UpgradeFail, "adapter "+binding.Adapter+" is not registered in this daemon",
				"install the adapter, or upgrade with --no-agent and resume by hand")
		} else if opts.NoAgent {
			report.check("agent", UpgradeWarn, "the sandbox comes back without the agent (--no-agent)", "the smoke check covers the runtime only")
		} else if binding.NativeSessionID == "" {
			report.check("agent", UpgradeWarn, "no conversation is recorded yet", "the smoke check verifies that the agent starts, not that it continues")
		} else {
			report.check("agent", UpgradeOK, "the smoke check verifies that conversation "+binding.NativeSessionID+" continues", "")
		}
	}

	report.Ready = len(report.failedChecks()) == 0
	report.Notes = []string{
		"Upgrade one sandbox first and only continue after its smoke check passes.",
		"The backup is an export of the stopped sandbox; it excludes credentials, like every export.",
	}
	return report, nil
}

// Upgrade re-points a sandbox at a new image and proves that it comes back:
// it stops the sandbox, writes a backup export, updates the pinned digest,
// starts the sandbox again and compares the conversation with the one from
// before. A start that fails restores the previous digest and starts the
// sandbox again, so a failed upgrade leaves a working sandbox behind.
func (s *Service) Upgrade(ctx context.Context, oc OpContext, name string, opts UpgradeOptions) (*UpgradeReport, error) {
	sess, err := s.sandboxByName(ctx, name)
	if err != nil {
		return nil, err
	}
	plan, err := s.upgradePlan(ctx, sess, opts)
	if err != nil {
		return nil, err
	}
	if !plan.Ready {
		failed := plan.failedChecks()
		e := ops.Newf(ops.CategoryPrecondition, "the upgrade preflight failed: %s", strings.Join(failed, ", "))
		for _, c := range plan.Checks {
			if c.Status == UpgradeFail && c.Remediation != "" {
				return nil, e.WithRemediation(c.Remediation)
			}
		}
		return nil, e.WithRemediation("run `smith upgrade " + name + "` without --apply to see the preflight")
	}
	var report UpgradeReport
	err = s.run(ctx, oc, "upgrade", sess.ID,
		map[string]any{"name": name, "image": opts.Image, "no_backup": opts.NoBackup, "no_agent": opts.NoAgent},
		&report, func(ctx context.Context, _ *store.Operation) (any, error) {
			sess, err := s.store.GetSandbox(ctx, sess.ID)
			if err != nil {
				return nil, err
			}
			return s.upgradeLocked(ctx, sess, opts)
		})
	if err != nil {
		return nil, err
	}
	return &report, nil
}

func (s *Service) upgradeLocked(ctx context.Context, sess *store.Sandbox, opts UpgradeOptions) (*UpgradeReport, error) {
	// The plan is recomputed under the lock: between the preflight and here
	// the sandbox may have moved, and the digest may have changed.
	report, err := s.upgradePlan(ctx, sess, opts)
	if err != nil {
		return nil, err
	}
	if !report.Ready {
		return nil, ops.Newf(ops.CategoryPrecondition, "the upgrade preflight failed under the sandbox lock: %s",
			strings.Join(report.failedChecks(), ", "))
	}
	report.Applied = true

	// 1. Stop, so that nothing writes while the volumes are read and so that
	//    the new image is used by a fresh runtime.
	if RuntimeState(sess.ObservedRuntimeState) == RuntimeStopped {
		report.step("stop", StepSkipped, "the runtime was already stopped")
	} else {
		if _, err := s.stopLocked(ctx, sess); err != nil {
			report.step("stop", StepFailed, ops.Coerce(err).Error())
			return nil, err
		}
		report.step("stop", StepDone, "the runtime is stopped")
		// The stop may have recorded a conversation the agent had moved to
		// or named late; that is the one to continue.
		if binding, err := s.store.GetAgentBinding(ctx, sess.ID); err == nil {
			report.ConversationBefore = binding.NativeSessionID
		}
	}

	// 2. Backup. A failed backup stops the upgrade: the sandbox is still on
	//    the old image and only needs a start to come back.
	if opts.NoBackup {
		report.step("backup", StepSkipped, "--no-backup")
	} else {
		path, err := s.writeBackup(ctx, sess)
		if err != nil {
			report.step("backup", StepFailed, ops.Coerce(err).Error())
			// The sandbox is stopped and still on its old image, so a plain
			// start brings it back exactly as it was.
			return nil, ops.Coerce(err).WithRemediation("the sandbox is stopped and unchanged; run `smith start " + sess.Name +
				"` to bring it back, then fix the backup directory or upgrade with --no-backup")
		}
		report.BackupPath = path
		report.step("backup", StepDone, path)
	}

	// 3. Re-point the sandbox at the new image.
	prevRef, prevDigest := sess.ImageRef, sess.ImageDigest
	sess.ImageRef, sess.ImageDigest = report.ToRef, report.ToDigest
	sess.UpdatedAt = s.now()
	if err := s.store.UpdateSandbox(ctx, sess); err != nil {
		report.step("repoint", StepFailed, ops.Coerce(err).Error())
		return nil, err
	}
	report.step("repoint", StepDone, prevPin(prevRef, prevDigest)+" -> "+prevPin(report.ToRef, report.ToDigest))

	// 4. Start on the new image. A failure here restores the old pin and
	//    starts the sandbox again, so the operator is never left without a
	//    running sandbox because of an upgrade.
	startErr := func() error {
		fresh, err := s.store.GetSandbox(ctx, sess.ID)
		if err != nil {
			return err
		}
		_, err = s.startLocked(ctx, fresh, StartOptions{NoAgent: opts.NoAgent})
		return err
	}()
	if startErr != nil {
		report.step("start", StepFailed, ops.Coerce(startErr).Error())
		report.Failure = ops.Coerce(startErr).Error()
		s.rollbackUpgrade(ctx, sess.ID, prevRef, prevDigest, opts, report)
		if info, err := s.Inspect(ctx, sess.Name); err == nil {
			report.Info = info
		}
		return report, nil
	}
	report.step("start", StepDone, "the sandbox runs on "+shortDigest(report.ToDigest))

	// 5. Smoke check: the conversation has to be the one from before.
	s.smokeCheck(ctx, sess.ID, opts, report)

	// 6. Leave the sandbox in the state the upgrade found it in.
	if !report.WasRunning {
		fresh, err := s.store.GetSandbox(ctx, sess.ID)
		if err == nil {
			if _, err := s.stopLocked(ctx, fresh); err != nil {
				report.step("restore-state", StepFailed, "the sandbox was stopped before the upgrade and could not be stopped again: "+ops.Coerce(err).Error())
			} else {
				report.step("restore-state", StepDone, "the sandbox was stopped before the upgrade and is stopped again")
			}
		}
	}
	if info, err := s.Inspect(ctx, sess.Name); err == nil {
		report.Info = info
	}
	return report, nil
}

// rollbackUpgrade restores the previous pin and starts the sandbox again. It
// records what happened in the report and never returns an error: the caller
// already has the failure that triggered it.
func (s *Service) rollbackUpgrade(ctx context.Context, sandboxID, ref, digest string, opts UpgradeOptions, report *UpgradeReport) {
	fresh, err := s.store.GetSandbox(ctx, sandboxID)
	if err != nil {
		report.step("rollback", StepFailed, ops.Coerce(err).Error())
		return
	}
	fresh.ImageRef, fresh.ImageDigest = ref, digest
	fresh.UpdatedAt = s.now()
	if err := s.store.UpdateSandbox(ctx, fresh); err != nil {
		report.step("rollback", StepFailed, "the previous pin could not be restored: "+ops.Coerce(err).Error())
		return
	}
	report.RolledBack = true
	report.ToRef, report.ToDigest = ref, digest
	if !report.WasRunning {
		// A start that failed leaves FAILED behind, but no runtime ever came
		// up: the sandbox is exactly as stopped as it was before, and saying
		// so is what `smith list` should show.
		if RuntimeState(fresh.ObservedRuntimeState) == RuntimeFailed {
			if err := s.transitionRuntime(ctx, fresh, EvRecover, ptr(RuntimeStopped)); err != nil {
				report.step("rollback", StepFailed, "the previous pin is restored but the state could not be reset: "+ops.Coerce(err).Error())
				return
			}
		}
		report.step("rollback", StepDone, "the previous pin is restored; the sandbox was stopped before the upgrade and is stopped again")
		return
	}
	// A start that failed leaves the sandbox FAILED, which start accepts. Only
	// a runtime that actually came up has to be taken down first.
	if st := RuntimeState(fresh.ObservedRuntimeState); st == RuntimeRunning || st == RuntimePaused {
		if _, err := s.stopLocked(ctx, fresh); err != nil {
			report.step("rollback", StepFailed, "the half-started runtime could not be stopped: "+ops.Coerce(err).Error())
			return
		}
		fresh, err = s.store.GetSandbox(ctx, sandboxID)
		if err != nil {
			report.step("rollback", StepFailed, ops.Coerce(err).Error())
			return
		}
	}
	if _, err := s.startLocked(ctx, fresh, StartOptions{NoAgent: opts.NoAgent}); err != nil {
		report.step("rollback", StepFailed, "the previous pin is restored but the sandbox did not start: "+ops.Coerce(err).Error())
		return
	}
	report.step("rollback", StepDone, "the previous pin is restored and the sandbox runs on it again")
}

// smokeCheck verifies that the sandbox came back the way it went down. The
// store says RUNNING because start just wrote it, so nothing is trusted from
// there: after a short grace the agent process is observed, the recorded
// conversation is validated through the adapter, and the conversation the
// adapter sees now is compared with the one recorded before the upgrade.
func (s *Service) smokeCheck(ctx context.Context, sandboxID string, opts UpgradeOptions, report *UpgradeReport) {
	binding, err := s.store.GetAgentBinding(ctx, sandboxID)
	if err != nil {
		report.step("smoke-resume", StepSkipped, "the sandbox has no agent binding")
		return
	}
	report.Conversation = binding.NativeSessionID
	if opts.NoAgent {
		report.step("smoke-resume", StepSkipped, "--no-agent; the runtime came up but no agent was started")
		return
	}
	fail := func(detail, failure string) {
		report.step("smoke-resume", StepFailed, detail)
		report.Failure = failure
	}
	grace := s.pollInterval
	if grace <= 0 || grace > 3*time.Second {
		grace = 3 * time.Second
	}
	select {
	case <-time.After(grace):
	case <-ctx.Done():
		fail("the smoke check was interrupted: "+ctx.Err().Error(), "the smoke check did not complete")
		return
	}
	sess, err := s.store.GetSandbox(ctx, sandboxID)
	if err != nil {
		fail(ops.Coerce(err).Error(), "the smoke check could not read the sandbox")
		return
	}
	run, err := s.latestRun(ctx, sandboxID)
	if err != nil {
		fail(ops.Coerce(err).Error(), "the smoke check could not read the run")
		return
	}
	// Observe the process, not the store.
	if observed := s.reconcileAgent(ctx, sess, run, binding, RuntimeRunning); observed != AgentRunning {
		fail("the agent is "+string(observed)+" shortly after the start on the new image", "the agent did not stay up after the upgrade")
		return
	}
	if report.ConversationBefore == "" {
		report.Resumed = true
		report.step("smoke-resume", StepDone, "the agent runs; there was no earlier conversation to continue")
		return
	}
	if !binding.ConversationSeen && binding.NativeSessionID == report.ConversationBefore {
		// The stop before the upgrade found no saved state: the agent never
		// got a message, and its conversation started fresh under the same
		// ID (finding #93). There is nothing to continue yet.
		report.Resumed = true
		report.step("smoke-resume", StepDone, "the agent runs; conversation "+report.ConversationBefore+" had no saved state yet, so it started fresh under the same ID")
		return
	}
	ad, err := s.adapter(binding.Adapter)
	if err != nil {
		fail(ops.Coerce(err).Error(), "the smoke check could not load the adapter")
		return
	}
	policy, err := s.loadPolicy(sess)
	if err != nil {
		fail(ops.Coerce(err).Error(), "the smoke check could not load the policy")
		return
	}
	ref, ok := runtimeRef(sess, run)
	if !ok {
		fail("the sandbox has no runtime after the start", "the runtime did not come up")
		return
	}
	exec := s.backend.Executor(ref)
	// The conversation ID depends on its generation (T2 finding #75), so the
	// check asks with the binding's, as the launch did (finding #94).
	spec := agent.Spec{SandboxID: sess.ID, Workspace: policy.Workspace, Home: policy.Home, Env: policy.Env,
		Options: map[string]string{"conversation_generation": strconv.Itoa(generationOf(binding))}}
	// A conversation the agent had moved to may be known only since the
	// launch, when the runtime had died before it was recorded.
	if binding.NativeSource == conversationReported {
		report.ConversationBefore = binding.NativeSessionID
	}
	before := agent.NativeSessionRef{ID: report.ConversationBefore, Source: binding.NativeSource}
	if err := ad.ValidateState(ctx, exec, spec, before); err != nil {
		fail("the recorded conversation "+before.ID+" is no longer valid on the new image: "+ops.Coerce(err).Error(),
			"the upgrade lost the previous conversation")
		return
	}
	// An adapter that chooses its IDs answers with the one it chose, which
	// is not the conversation of an agent that moved to another by itself;
	// for that one the binding says what the launch resumed.
	now := agent.NativeSessionRef{ID: binding.NativeSessionID}
	if binding.NativeSource != conversationReported {
		if collected, err := ad.CollectSandboxRef(ctx, exec, spec); err == nil && collected.ID != "" {
			now = collected
		}
	}
	if now.ID != before.ID {
		fail("the agent works in conversation "+now.ID+" instead of continuing "+before.ID, "the upgrade did not continue the previous conversation")
		return
	}
	report.Resumed = true
	report.step("smoke-resume", StepDone, "conversation "+before.ID+" continues on the new image: the agent runs and its state validates")
}

// backupDir returns the directory upgrade backups are written to, creating it
// if it does not exist. It lives in Smith's own state directory so that the
// backup never lands somewhere the operator did not expect.
func (s *Service) backupDir() (string, error) {
	if s.cfg == nil || s.cfg.Runtime.StateDir == "" {
		return "", ops.New(ops.CategoryPrecondition, "no state directory is configured for backups")
	}
	dir := filepath.Join(s.cfg.Runtime.StateDir, "backups")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", ops.Wrap(ops.CategoryInternal, err, "backup directory "+dir+" cannot be created")
	}
	return dir, nil
}

// writeBackup exports the stopped sandbox into the backup directory. The file
// is written with a temporary name and renamed only after the export
// finished, so an interrupted backup never looks like a usable archive.
func (s *Service) writeBackup(ctx context.Context, sess *store.Sandbox) (string, error) {
	dir, err := s.backupDir()
	if err != nil {
		return "", err
	}
	// The stamp has one second of resolution, so the final name is reserved
	// with O_EXCL and a suffix is added when a backup of the same sandbox
	// already claimed it. Reserving the final name, not the temporary one,
	// is what stops a second backup from renaming over the first.
	stamp := s.now().UTC().Format("20060102T150405Z")
	var final string
	for attempt := 0; ; attempt++ {
		final = filepath.Join(dir, fmt.Sprintf("%s-%s.smith", sess.Name, stamp))
		if attempt > 0 {
			final = filepath.Join(dir, fmt.Sprintf("%s-%s-%d.smith", sess.Name, stamp, attempt))
		}

		// The path is the configured state directory joined with a validated
		// sandbox name and a timestamp; no caller-supplied path reaches it.
		reserve, err := os.OpenFile(final, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err == nil {
			_ = reserve.Close()
			break
		}
		if !errors.Is(err, os.ErrExist) || attempt >= 16 {
			return "", ops.Wrap(ops.CategoryInternal, err, "backup file cannot be created")
		}
	}
	tmp := final + ".partial"
	drop := func() {
		_ = os.Remove(tmp)
		_ = os.Remove(final)
	}

	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		drop()
		return "", ops.Wrap(ops.CategoryInternal, err, "backup file cannot be created")
	}
	if _, err := s.exportLocked(ctx, sess, f, ExportOptions{}); err != nil {
		_ = f.Close()
		drop()
		return "", err
	}
	if err := f.Close(); err != nil {
		drop()
		return "", ops.Wrap(ops.CategoryInternal, err, "backup file cannot be closed")
	}
	// The rename replaces the reserved empty file, so the final name only
	// ever holds a complete archive.
	if err := os.Rename(tmp, final); err != nil {
		drop()
		return "", ops.Wrap(ops.CategoryInternal, err, "backup file cannot be named")
	}
	return final, nil
}

// shortDigest keeps reports readable without losing which image is meant.
func shortDigest(digest string) string {
	if digest == "" {
		return "an unpinned image"
	}
	d := digest
	if i := strings.Index(d, ":"); i >= 0 && len(d) > i+13 {
		return d[:i+13]
	}
	return d
}

// prevPin renders a reference and its digest as one token for the report.
func prevPin(ref, digest string) string {
	if digest == "" {
		return ref
	}
	return ref + " (" + shortDigest(digest) + ")"
}
