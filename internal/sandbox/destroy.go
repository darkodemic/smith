package sandbox

import (
	"context"

	"github.com/darkodemic/smith/internal/backend"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/store"
)

// ---- Destroy ----------------------------------------------------------------

// PurgePlan lists what Destroy with Purge would remove, for confirmation.
func (s *Service) PurgePlan(ctx context.Context, name string) (*DestroyResult, error) {
	sess, err := s.sandboxByName(ctx, name)
	if err != nil {
		return nil, err
	}
	run, err := s.latestRun(ctx, sess.ID)
	if err != nil {
		return nil, err
	}
	_, hasRuntime := runtimeRef(sess, run)
	return &DestroyResult{SandboxID: sess.ID, Name: sess.Name, RuntimeRemoved: hasRuntime, VolumesRemoved: s.volumes(sess), SandboxDeleted: true, IdentityRemoved: true}, nil
}

func (s *Service) volumes(sess *store.Sandbox) []string {
	out := []string{sess.WorkspaceVolume, sess.HomeVolume}
	if sess.CacheVolume != "" {
		out = append(out, sess.CacheVolume)
	}
	return out
}

// Destroy removes the runtime. Persistent data, grants and identities are
// deleted only with Purge.
func (s *Service) Destroy(ctx context.Context, oc OpContext, name string, opts DestroyOptions) (*DestroyResult, error) {
	sess, err := s.destroyTarget(ctx, name, opts.Purge)
	if err != nil {
		return nil, err
	}
	var result DestroyResult
	err = s.run(ctx, oc, "destroy", sess.ID, map[string]any{"name": name, "purge": opts.Purge}, &result, func(ctx context.Context, op *store.Operation) (any, error) {
		sess, err := s.store.GetSandbox(ctx, sess.ID)
		if err != nil {
			return nil, err
		}
		state := RuntimeState(sess.ObservedRuntimeState)
		switch state {
		case RuntimeStopped, RuntimeFailed, RuntimeArchived, RuntimeNew:
		case RuntimeDeleted:
			// An interrupted purge: the volumes are gone, the row stayed.
			// Finish it, nothing else is possible for this sandbox.
			if !opts.Purge {
				return nil, ops.Newf(ops.CategoryNotFound, "sandbox %s has been deleted", sess.Name).
					WithRemediation("`smith destroy " + sess.Name + " --purge` completes the interrupted purge")
			}
			return s.finishPurge(ctx, sess)
		default:
			return nil, ops.Newf(ops.CategoryConflict, "sandbox %s is %s; stop it before destroying", sess.Name, state)
		}
		res := DestroyResult{SandboxID: sess.ID, Name: sess.Name}
		run, err := s.latestRun(ctx, sess.ID)
		if err != nil {
			return nil, err
		}
		if ref, ok := runtimeRef(sess, run); ok {
			// The registry may lag behind the backend; a runtime that is
			// still alive is never force-removed on the strength of a
			// stale state.
			if status, err := s.backend.Inspect(ctx, ref); err == nil && (status.State == backend.RuntimeRunning || status.State == backend.RuntimePaused) {
				return nil, ops.Newf(ops.CategoryConflict, "runtime %s of sandbox %s is %s while the registry says %s", ref.ID, sess.Name, status.State, state).
					WithRemediation("run smith reconcile, then stop the sandbox before destroying it")
			}
			if err := s.backend.DestroyRuntime(ctx, ref); err != nil && ops.CategoryOf(err) != ops.CategoryNotFound {
				return nil, ops.Wrap(ops.CategoryBackend, err, "runtime could not be removed: "+err.Error())
			}
			run.RuntimeID = ""
			if err := s.store.UpdateRun(ctx, run); err != nil {
				return nil, err
			}
			res.RuntimeRemoved = true
		}
		if !opts.Purge {
			return res, nil
		}
		names := s.volumes(sess)
		if err := s.backend.DestroyVolumes(ctx, sess.ID, names); err != nil {
			return nil, ops.Wrap(ops.CategoryBackend, err, "persistent volumes could not be removed: "+err.Error())
		}
		res.VolumesRemoved = names
		if err := s.transitionRuntime(ctx, sess, EvDelete, ptr(RuntimeDeleted)); err != nil {
			return nil, err
		}
		fin, err := s.finishPurge(ctx, sess)
		if err != nil {
			return nil, err
		}
		res.SandboxDeleted, res.IdentityRemoved = fin.SandboxDeleted, fin.IdentityRemoved
		return res, nil
	})
	if err != nil {
		return nil, err
	}
	return &result, nil
}

// destroyTarget resolves the sandbox a destroy names; a purge also accepts
// a row an interrupted purge left behind.
func (s *Service) destroyTarget(ctx context.Context, name string, purge bool) (*store.Sandbox, error) {
	if purge {
		return s.sandboxForPurge(ctx, name)
	}
	return s.sandboxByName(ctx, name)
}

// finishPurge does what follows the DELETED mark: the SSH identity, access
// files and port lease go, then the row. The volumes went before the mark;
// a repeated call finds nothing more to remove and succeeds, so a purge
// that stopped half way is finished by running it again.
func (s *Service) finishPurge(ctx context.Context, sess *store.Sandbox) (DestroyResult, error) {
	res := DestroyResult{SandboxID: sess.ID, Name: sess.Name}
	// A runtime the interrupted purge had not yet removed holds the
	// volumes; a live one is never removed on the strength of a stale row.
	if run, err := s.latestRun(ctx, sess.ID); err == nil {
		if ref, ok := runtimeRef(sess, run); ok {
			if status, err := s.backend.Inspect(ctx, ref); err == nil && (status.State == backend.RuntimeRunning || status.State == backend.RuntimePaused) {
				return res, ops.Newf(ops.CategoryConflict, "runtime %s of sandbox %s is %s; it must stop before the purge can finish", ref.ID, sess.Name, status.State)
			}
			if err := s.backend.DestroyRuntime(ctx, ref); err != nil && ops.CategoryOf(err) != ops.CategoryNotFound {
				return res, ops.Wrap(ops.CategoryBackend, err, "runtime could not be removed: "+err.Error())
			}
			run.RuntimeID = ""
			_ = s.store.UpdateRun(ctx, run)
			res.RuntimeRemoved = true
		}
	}
	if names := s.volumes(sess); len(names) > 0 {
		// Idempotent: volumes that are already gone are skipped.
		if err := s.backend.DestroyVolumes(ctx, sess.ID, names); err != nil && ops.CategoryOf(err) != ops.CategoryNotFound {
			return res, ops.Wrap(ops.CategoryBackend, err, "persistent volumes could not be removed: "+err.Error())
		}
	}
	if s.access != nil {
		// Marked DELETED first so the republished manifest and
		// authorized_keys no longer mention the sandbox.
		if err := s.access.Purge(ctx, sess.ID); err != nil {
			return res, ops.Coerce(err).WithRemediation("volumes are gone but the SSH identity could not be removed; fix the state directory and run `smith destroy " + sess.Name + " --purge` again to finish")
		}
	}
	if err := s.store.DeleteSandbox(ctx, sess.ID); err != nil {
		return res, err
	}
	res.SandboxDeleted = true
	res.IdentityRemoved = true
	return res, nil
}

// finishInterruptedPurges completes, at daemon start, every row an earlier
// purge marked DELETED and did not remove. Each one is tried on its own and
// a failure is logged, not raised: the daemon must come up regardless.
func (s *Service) finishInterruptedPurges(ctx context.Context) int {
	sandboxes, err := s.store.ListSandboxes(ctx)
	if err != nil {
		return 0
	}
	finished := 0
	for _, sess := range sandboxes {
		if sess.DesiredRuntimeState != string(RuntimeDeleted) {
			continue
		}
		if _, err := s.finishPurge(ctx, sess); err != nil {
			s.log.Warn("an interrupted purge could not be finished", "sandbox", sess.Name, "error", err.Error())
			continue
		}
		s.log.Info("finished an interrupted purge", "sandbox", sess.Name)
		finished++
	}
	return finished
}
