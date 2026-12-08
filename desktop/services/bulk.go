package services

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/darkodemic/smith/internal/client"
	"github.com/darkodemic/smith/internal/controlapi"
	"github.com/darkodemic/smith/internal/ops"
)

// Bulk actions: start or stop every sandbox of a project, or of the whole
// fleet, one at a time. They are the --all forms of `smith start` and
// `smith stop`, narrowed to a project when the window names one.
//
// Which sandboxes a bulk action takes is decided here, from the daemon's
// own list read at that moment, never from rows the window holds. A stop
// interrupts every agent it reaches, so it is confirmed in a native dialog
// that names the sandboxes; a start asks nothing, as in the CLI. Removing
// or deleting several sandboxes at once stays with `smith prune`, where the
// project's name is typed.

// BulkRequest is one bulk action.
type BulkRequest struct {
	// ID is chosen by the window; the Progress events of the action carry it.
	ID string `json:"id"`
	// Kind is ActionStart or ActionStop.
	Kind string `json:"kind"`
	// Project narrows the action to the sandboxes of one project. With
	// Fleet set it is ignored and every sandbox of the daemon is taken.
	Project string `json:"project"`
	Fleet   bool   `json:"fleet"`
}

// bulkKey is the claim of a running bulk action: one at a time.
const bulkKey = "\x00bulk"

// bulkTakes reports whether a bulk action of a kind takes a sandbox in a
// runtime state, as the CLI's --all forms do: a stop takes what is live, a
// start what is stopped or failed.
func bulkTakes(kind, runtime string) bool {
	switch strings.ToUpper(runtime) {
	case "RUNNING", "PAUSED":
		return kind == ActionStop
	case "STOPPED", "FAILED":
		return kind == ActionStart
	}
	return false
}

func sandboxWords(n int) string {
	if n == 1 {
		return "1 sandbox"
	}
	return fmt.Sprintf("%d sandboxes", n)
}

// listed names up to eight sandboxes and says how many more there are.
func listed(names []string) string {
	if len(names) <= 8 {
		return strings.Join(names, ", ")
	}
	return fmt.Sprintf("%s and %d more", strings.Join(names[:8], ", "), len(names)-8)
}

// bulkTarget is one sandbox a bulk action is about: the name the daemon is
// asked with and the id the name had when the action was decided.
type bulkTarget struct{ id, name string }

// bulkTargets reads the daemon's list and returns the sandboxes a bulk
// action takes, with a line for each one it leaves out.
func bulkTargets(ctx context.Context, s *client.Session, req BulkRequest) ([]bulkTarget, []string, error) {
	rows, err := client.ListSandboxes(ctx, s)
	if err != nil {
		return nil, nil, err
	}
	var targets []bulkTarget
	var skipped []string
	for _, r := range rows {
		if !req.Fleet && r.Project != req.Project {
			continue
		}
		if !bulkTakes(req.Kind, r.Runtime) {
			continue
		}
		if req.Kind == ActionStop {
			// A sandbox from a folder of this device is compared with that
			// folder before a stop, which the CLI does: it is left out
			// here, with the way to stop it.
			if err := refuseLocalWork(r.ID, r.Name, false, "stop", "smith stop "+r.Name); err != nil {
				skipped = append(skipped, "skipped "+r.Name+": it was created from a folder on this device; run `smith stop "+r.Name+"`")
				continue
			}
		}
		targets = append(targets, bulkTarget{id: r.ID, name: r.Name})
	}
	return targets, skipped, nil
}

// Bulk starts or stops every sandbox of a project or of the fleet that the
// action applies to, one at a time, and returns when the last one ended.
// The result's message says how many it reached; a sandbox it skipped or
// failed on is a note with its name and the reason, and Incomplete is set
// when it did not reach all of them.
//
// A stop is asked about with the names of the sandboxes. The list is read
// again after the answer, and only a sandbox the question named that is
// still the same sandbox in a state the action takes is stopped: what was
// created, renamed or started while the question was open is left alone
// and said. The daemon takes a sandbox by its name only, so the name is
// what the stop is sent with.
func (a *Actions) Bulk(req BulkRequest) (ActionResult, error) {
	if req.Kind != ActionStart && req.Kind != ActionStop {
		return ActionResult{}, fail(ops.New(ops.CategoryInvalidInput, "a bulk action starts or stops sandboxes"))
	}
	if !req.Fleet && strings.TrimSpace(req.Project) == "" {
		return ActionResult{}, fail(ops.New(ops.CategoryInvalidInput, "a bulk action names a project, or the whole fleet"))
	}
	scope := "of " + req.Project
	if req.Fleet {
		scope = "of the fleet"
	}
	if !a.claim(bulkKey) {
		return ActionResult{}, fail(ops.New(ops.CategoryConflict, "another bulk action is still running").WithRemediation("wait for it to end"))
	}
	defer a.release(bulkKey)

	octx, cancel := context.WithTimeout(context.Background(), callTimeout)
	defer cancel()
	remote, s, err := a.core.openNamed(octx)
	if err != nil {
		return ActionResult{}, fail(err)
	}
	defer s.Close()
	targets, skipped, err := bulkTargets(octx, s, req)
	if err != nil {
		return ActionResult{}, fail(err)
	}
	res := ActionResult{Kind: req.Kind, Sandbox: req.Project, Notes: skipped}
	if res.Notes == nil {
		res.Notes = []string{}
	}
	verb, done := "start", "started"
	if req.Kind == ActionStop {
		verb, done = "stop", "stopped"
	}
	if len(targets) == 0 {
		res.Message = "nothing to " + verb + " " + scope
		clean(&res)
		return res, nil
	}
	asked := len(targets)
	s.Release()
	if req.Kind == ActionStop {
		names := make([]string, len(targets))
		for i, t := range targets {
			names[i] = t.name
		}
		ok, err := ask(a.confirm, Confirmation{
			Title:   "Stop " + sandboxWords(len(targets)) + " " + scope + "?",
			Message: "On " + whereOf(remote) + ": " + listed(names) + ". Their agents are interrupted; data and identities stay.",
			Accept:  "Stop " + sandboxWords(len(targets)),
		})
		if err != nil {
			return ActionResult{}, fail(err)
		}
		if !ok {
			res.Cancelled = true
			clean(&res)
			return res, nil
		}
		// What the answer allows is what the question named and is still
		// there as it was; the list and this device's records are read
		// again for it.
		lctx, cancel := context.WithTimeout(context.Background(), callTimeout)
		now, again, err := bulkTargets(lctx, s, req)
		cancel()
		if err != nil {
			return ActionResult{}, fail(err)
		}
		still := map[string]bool{}
		for _, t := range now {
			still[t.id+"\x00"+t.name] = true
		}
		kept := targets[:0]
		for _, t := range targets {
			if still[t.id+"\x00"+t.name] {
				kept = append(kept, t)
				continue
			}
			res.Notes = append(res.Notes, "skipped "+t.name+": it changed while the question was open")
		}
		targets = kept
		for _, line := range again {
			if !slices.Contains(res.Notes, line) {
				res.Notes = append(res.Notes, line)
			}
		}
	}

	method := lifecycleMethods[req.Kind]
	rep := &eventReporter{emit: a.core.opts.Emit, req: ActionRequest{ID: req.ID, Kind: req.Kind, Sandbox: req.Project}}
	var first error
	reached := 0
	for _, target := range targets {
		ran, err := a.bulkOne(s, rep, method, req.Kind, target)
		for _, note := range rep.takeNotes() {
			res.Notes = append(res.Notes, target.name+": "+note)
		}
		switch {
		case !ran:
			res.Notes = append(res.Notes, target.name+": "+a.core.busyProblem(target.name).Message)
		case err != nil:
			if first == nil {
				first = err
			}
			res.Notes = append(res.Notes, target.name+": "+problemOf(err).Message)
		default:
			reached++
		}
	}
	rep.rename(req.Project)
	if reached == 0 && first != nil {
		return ActionResult{}, fail(first)
	}
	res.Message = fmt.Sprintf("%s %d of %s %s", done, reached, sandboxWords(asked), scope)
	res.Incomplete = reached < asked
	a.core.Wake()
	if a.sync != nil {
		sctx, cancel := context.WithTimeout(context.Background(), syncTimeout)
		res.Notes = append(res.Notes, a.sync(sctx, s, remote)...)
		cancel()
	}
	clean(&res)
	return res, nil
}

// bulkOne starts or stops one sandbox of a bulk action. ran is false when
// another action holds the sandbox.
func (a *Actions) bulkOne(s *client.Session, rep *eventReporter, method, kind string, target bulkTarget) (ran bool, err error) {
	name := target.name
	rep.rename(name)
	if !a.claim(name) {
		return false, nil
	}
	defer a.release(name)
	ctx, cancel := context.WithTimeout(context.Background(), client.LifecycleTimeout)
	defer cancel()
	// The stops of a bulk action run one after another and can take
	// minutes: the name is checked against the sandbox it was decided for
	// right before each one, not only once before the first.
	if err := sameSandbox(ctx, s.Scoped(name+":check"), name, target.id); err != nil {
		return true, err
	}
	var params any = controlapi.NameParams{Name: name}
	if kind == ActionStart {
		params = controlapi.StartParams{Name: name}
	}
	d, err := client.RunLifecycle(ctx, s.Scoped(name), rep, method, name, params, client.LifecycleHooks{})
	if err == nil && kind == ActionStart {
		for _, n := range signingNotes(d, false) {
			rep.Note(n)
		}
	}
	return true, err
}
