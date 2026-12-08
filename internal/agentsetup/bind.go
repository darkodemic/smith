package agentsetup

import (
	"context"
	"errors"
	"os"
	"strings"

	"github.com/darkodemic/smith/internal/auth/secrets"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/store"
)

// KeepRevisions is how many of a setup's newest revisions survive pruning,
// besides the current one and any a sandbox is pinned to.
const KeepRevisions = 10

// minRevisionPrefix is the shortest revision prefix NAME@REV accepts.
const minRevisionPrefix = 7

// Ref is a parsed NAME or NAME@REV.
type Ref struct {
	Setup    string
	Revision string
}

// ResolveRef checks a setup reference against the registry. A revision may
// be given by a unique prefix of at least seven characters.
func (s *Service) ResolveRef(ctx context.Context, ref string) (Ref, error) {
	name, rev, pinned := strings.Cut(ref, "@")
	if !ValidName(name) {
		return Ref{}, ops.Newf(ops.CategoryInvalidInput, "setup %q is not a setup name", name)
	}
	if _, err := s.store.GetAgentSetup(ctx, name); err != nil {
		if ops.CategoryOf(err) == ops.CategoryNotFound {
			return Ref{}, ops.Newf(ops.CategoryNotFound, "setup %s is not published on this workstation", name).
				WithRemediation("publish it with `smith setup push " + name + "` on the device that has its manifest")
		}
		return Ref{}, err
	}
	if !pinned {
		return Ref{Setup: name}, nil
	}
	if len(rev) < minRevisionPrefix {
		return Ref{}, ops.Newf(ops.CategoryInvalidInput, "revision %q is too short; give at least %d characters", rev, minRevisionPrefix)
	}
	history, err := s.store.ListAgentSetupRevisions(ctx, name)
	if err != nil {
		return Ref{}, err
	}
	var match []string
	for _, h := range history {
		if strings.HasPrefix(h.ID, rev) {
			match = append(match, h.ID)
		}
	}
	switch len(match) {
	case 0:
		return Ref{}, ops.Newf(ops.CategoryNotFound, "setup %s has no revision %s", name, rev).
			WithRemediation("`smith setup show " + name + "` lists its revisions")
	case 1:
		return Ref{Setup: name, Revision: match[0]}, nil
	}
	return Ref{}, ops.Newf(ops.CategoryInvalidInput, "revision prefix %s matches %d revisions of %s; give more characters", rev, len(match), name)
}

// MountSource returns the host directory a bound sandbox mounts: the
// pinned revision's tree, or the setup's live tree.
func (s *Service) MountSource(ctx context.Context, b *store.SandboxSetup) (dir, revision string, err error) {
	if b.PinnedRevision != "" {
		dir, err := s.MaterializeRevision(ctx, b.Setup, b.PinnedRevision)
		return dir, b.PinnedRevision, err
	}
	a, err := s.store.GetAgentSetup(ctx, b.Setup)
	if err != nil {
		return "", "", err
	}
	if _, err := os.Stat(s.LiveDir(b.Setup)); err != nil {
		if err := s.MaterializeLive(ctx, b.Setup); err != nil {
			return "", "", err
		}
	}
	return s.LiveDir(b.Setup), a.CurrentRevision, nil
}

// RevisionOf decodes the revision a binding mounts.
func (s *Service) RevisionOf(ctx context.Context, b *store.SandboxSetup) (*Revision, error) {
	id := b.PinnedRevision
	if id == "" {
		a, err := s.store.GetAgentSetup(ctx, b.Setup)
		if err != nil {
			return nil, err
		}
		id = a.CurrentRevision
	}
	if id == "" {
		return nil, ops.Newf(ops.CategoryPrecondition, "setup %s has no revision yet", b.Setup)
	}
	return s.Revision(ctx, id)
}

// Reconcile brings every live tree to its setup's current revision; the
// daemon runs it at start, so a publish interrupted between the registry and
// the files heals.
func (s *Service) Reconcile(ctx context.Context) error {
	setups, err := s.store.ListAgentSetups(ctx)
	if err != nil {
		return err
	}
	var failed []string
	for _, a := range setups {
		if err := s.MaterializeLive(ctx, a.Name); err != nil {
			failed = append(failed, a.Name+": "+err.Error())
		}
	}
	if len(failed) > 0 {
		return ops.Newf(ops.CategoryBackend, "setup trees could not be brought up to date: %s", strings.Join(failed, "; "))
	}
	return nil
}

// pruneRevisions drops revisions of a setup that are neither current,
// pinned by a sandbox, nor among the newest KeepRevisions, together with
// their pinned trees. The caller holds s.mu and sweeps blobs afterwards.
func (s *Service) pruneRevisions(ctx context.Context, name string) (int, error) {
	a, err := s.store.GetAgentSetup(ctx, name)
	if err != nil {
		return 0, err
	}
	history, err := s.store.ListAgentSetupRevisions(ctx, name)
	if err != nil {
		return 0, err
	}
	bindings, err := s.store.SandboxSetupsOf(ctx, name)
	if err != nil {
		return 0, err
	}
	keep := map[string]bool{a.CurrentRevision: true}
	for _, b := range bindings {
		if b.PinnedRevision != "" {
			keep[b.PinnedRevision] = true
		}
	}
	for i, h := range history {
		if i < KeepRevisions {
			keep[h.ID] = true
		}
	}
	prunes := false
	for _, h := range history {
		prunes = prunes || !keep[h.ID]
	}
	if !prunes {
		return 0, nil
	}
	// Secrets go first: while the revisions exist, a failure here is
	// retried by the next prune with the names still known.
	if err := s.dropOrphanSecrets(ctx, name, history, keep); err != nil {
		return 0, err
	}
	dropped := 0
	for _, h := range history {
		if keep[h.ID] {
			continue
		}
		if err := s.store.DeleteAgentSetupRevision(ctx, h.ID); err != nil {
			return dropped, err
		}
		_ = os.RemoveAll(s.RevisionDir(name, h.ID))
		dropped++
	}
	return dropped, nil
}

// dropOrphanSecrets removes the values of variables that only revisions
// about to be pruned declare: no revision left could use them, and a later
// revision that declares one again starts without the old value. When a
// kept revision cannot be read, what it declares is unknown and nothing is
// removed.
func (s *Service) dropOrphanSecrets(ctx context.Context, name string, history []*store.AgentSetupRevision, keep map[string]bool) error {
	if s.secrets == nil {
		return nil
	}
	used, orphans := map[string]bool{}, map[string]bool{}
	for _, h := range history {
		vars, ok, err := s.revisionSecrets(ctx, h.ID)
		if err != nil {
			return err
		}
		if !ok && keep[h.ID] {
			return nil
		}
		for _, v := range vars {
			if keep[h.ID] {
				used[v] = true
			} else {
				orphans[v] = true
			}
		}
	}
	for v := range orphans {
		if used[v] {
			continue
		}
		if err := s.secrets.Remove(ctx, SecretRef(name, v)); err != nil && !errors.Is(err, secrets.ErrNotFound) {
			return ops.Wrap(ops.CategoryBackend, err, "the value of "+v+", which no kept revision of setup "+name+" declares, could not be removed")
		}
	}
	return nil
}
