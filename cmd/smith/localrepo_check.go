package main

import (
	"context"
	"fmt"
	"strings"
	"time"

	core "github.com/darkodemic/smith/internal/client"

	"github.com/darkodemic/smith/internal/localrepo"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/sandbox"
)

// checkLocal compares what the sandbox holds with the local side and
// updates rec: which branch tips the checkouts lack, which sandbox
// repositories carry uncommitted changes, and which folders differ from
// what the operator has seen.
func (a *app) checkLocal(ctx context.Context, t *localTarget, rec *localrepo.Record) (map[string]localrepo.SandboxStatus, map[string]map[string]string, error) {
	statuses := map[string]localrepo.SandboxStatus{}
	var unfetched, uncommitted []string
	for _, r := range rec.Repos {
		out, err := a.script(ctx, t, localrepo.StatusScript(t.repo(r.Name)))
		if err != nil {
			return nil, nil, err
		}
		st, err := localrepo.ParseStatus(out)
		if err != nil {
			return nil, nil, ops.Wrap(ops.CategoryBackend, err, "reading the state of "+r.Name+" in the sandbox")
		}
		statuses[r.Name] = st
		for _, b := range localrepo.Missing(ctx, a.git(), r.Dir, st) {
			unfetched = append(unfetched, r.Name+": "+b)
		}
		if st.Uncommitted > 0 {
			uncommitted = append(uncommitted, r.Name)
		}
	}
	folders := map[string]map[string]string{}
	for _, f := range rec.Folders {
		now, err := a.folderStatus(ctx, t, f.Name)
		if err != nil {
			return nil, nil, err
		}
		folders[f.Name] = now
		if c := localrepo.CompareFolder(f.Base, now); !c.Empty() {
			unfetched = append(unfetched, f.Name+": "+c.String())
		}
	}
	rec.Unfetched, rec.Uncommitted = unfetched, uncommitted
	return statuses, folders, nil
}

// folderStatus lists the files of a sandbox folder with their IDs.
func (a *app) folderStatus(ctx context.Context, t *localTarget, name string) (map[string]string, error) {
	out, err := a.script(ctx, t, localrepo.FolderStatusScript(t.repo(name)))
	if err != nil {
		return nil, err
	}
	now, err := localrepo.ParseFolderStatus(out)
	if err != nil {
		return nil, ops.Wrap(ops.CategoryBackend, err, "reading the state of "+name+" in the sandbox")
	}
	return now, nil
}

// localRecord finds the record of a sandbox by id; nil when the sandbox was
// not created from a local folder on this machine.
func localRecord(id string) (*localrepo.Record, error) {
	st, err := localrepo.LoadState(localrepo.DefaultStatePath())
	if err != nil {
		return nil, err
	}
	return st.Sandboxes[id], nil
}

// hasLocalRecordNamed is the cheap first test before an inspect call.
func hasLocalRecordNamed(name string) bool {
	st, err := localrepo.LoadState(localrepo.DefaultStatePath())
	if err != nil {
		return false
	}
	for _, r := range st.Sandboxes {
		if r.Sandbox == name {
			return true
		}
	}
	return false
}

// checkBeforeStop runs right before `smith stop` stops a runtime that holds
// repositories or a folder from a local folder: it records what never came
// back, which is what `destroy --purge` later relies on (ADR-0019 D4). The
// check never blocks the stop; a failed check leaves the sandbox
// unverified.
func (a *app) checkBeforeStop(ctx context.Context, cl *client, name string) {
	if !hasLocalRecordNamed(name) {
		return
	}
	var info sandbox.SandboxInfo
	if err := core.InspectSandboxInto(ctx, cl.Session, name, false, &info); err != nil {
		return
	}
	rec, err := localRecord(info.Sandbox.ID)
	if err != nil || rec == nil || info.Sandbox.ObservedRuntimeState != string(sandbox.RuntimeRunning) {
		return
	}
	task := a.out().Begin("comparing " + name + " with " + localDirs(rec))
	t, err := a.localTarget(ctx, name, defaultExport())
	if err == nil {
		_, _, err = a.checkLocal(ctx, t, rec)
	}
	if err != nil {
		task.Warn("could not compare " + name + " with " + localDirs(rec) + " (" + ops.Coerce(err).Message + "); `smith destroy --purge` will ask for `smith fetch` first")
		return
	}
	now := time.Now().UTC()
	rec.CheckedAt = &now
	// Only this sandbox's record is written back: another smith may have
	// recorded a different sandbox while the comparison ran.
	if err := localrepo.Update(localrepo.DefaultStatePath(), func(cur *localrepo.State) error {
		cur.Sandboxes[info.Sandbox.ID] = rec
		return nil
	}); err != nil {
		task.Warn(ops.Coerce(err).Message)
		return
	}
	if len(rec.Unfetched) == 0 && len(rec.Uncommitted) == 0 {
		task.Done("everything in " + name + " is also local")
		return
	}
	task.Discard()
	a.warnUnfetched(rec)
}

// warnUnfetched says what a sandbox holds that the local side does not.
func (a *app) warnUnfetched(rec *localrepo.Record) {
	u := a.out()
	if len(rec.Unfetched) > 0 {
		u.Note(fmt.Sprintf("%s holds work that is not local yet: %s; `smith fetch %s` brings it back", rec.Sandbox, strings.Join(rec.Unfetched, "; "), a.ref(rec.Sandbox)))
	}
	if len(rec.Uncommitted) > 0 {
		u.Note(fmt.Sprintf("%s has uncommitted changes in %s; a fetch carries commits only, so commit them in the sandbox first (`smith ssh %s`)", rec.Sandbox, strings.Join(rec.Uncommitted, ", "), a.ref(rec.Sandbox)))
	}
}

// guardPurge refuses to purge a sandbox whose local-folder repositories or
// folder may hold work that never came back (ADR-0019 D4), unless discard
// is set.
func (a *app) guardPurge(ctx context.Context, cl *client, name, sandboxID string, discard bool) error {
	rec, err := localRecord(sandboxID)
	if err != nil || rec == nil || discard {
		return err
	}
	var info sandbox.SandboxInfo
	if err := core.InspectSandboxInto(ctx, cl.Session, name, false, &info); err != nil {
		return err
	}
	var started time.Time
	if info.Run != nil {
		started = info.Run.StartedAt
	}
	ref := a.ref(name)
	remedy := "run `smith fetch " + ref + "` (it starts the sandbox without its agent when it is stopped), then purge again, after `smith stop " + ref + "` if it runs; or pass --discard-unfetched to delete the work"
	switch {
	case !rec.Verified(started):
		return ops.Newf(ops.CategoryPrecondition, "%s holds work from %s that was not compared with it since the sandbox last ran", name, localDirs(rec)).
			WithRemediation(remedy)
	case len(rec.Unfetched) > 0:
		return ops.Newf(ops.CategoryPrecondition, "%s holds work that is not local yet: %s", name, strings.Join(rec.Unfetched, "; ")).
			WithRemediation(remedy)
	case len(rec.Uncommitted) > 0:
		return ops.Newf(ops.CategoryPrecondition, "%s has uncommitted changes in %s, which no fetch can bring back", name, strings.Join(rec.Uncommitted, ", ")).
			WithRemediation("start it (`smith start " + ref + " --no-agent`), commit them with `smith ssh " + ref + "`, run `smith fetch " + ref + "`; or pass --discard-unfetched")
	}
	return nil
}

// localDirs names the local folders a record came from.
func localDirs(rec *localrepo.Record) string {
	dirs := make([]string, 0, len(rec.Repos)+len(rec.Folders))
	for _, r := range rec.Repos {
		dirs = append(dirs, tildePath(r.Dir))
	}
	for _, f := range rec.Folders {
		dirs = append(dirs, tildePath(f.Dir))
	}
	return strings.Join(dirs, ", ")
}

// forgetLocal drops the record of a purged sandbox.
func forgetLocal(sandboxID string) {
	_ = localrepo.Update(localrepo.DefaultStatePath(), func(st *localrepo.State) error {
		delete(st.Sandboxes, sandboxID)
		return nil
	})
}
