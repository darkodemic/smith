package services

import (
	"context"
	"sync"
	"time"

	"github.com/darkodemic/smith/internal/client"
	"github.com/darkodemic/smith/internal/controlapi"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/redact"
)

// Action kinds the window may ask for.
const (
	ActionStart      = "start"
	ActionResume     = "resume"
	ActionStop       = "stop"
	ActionPause      = "pause"
	ActionUnpause    = "unpause"
	ActionAgentStop  = "agent-stop"
	ActionAgentStart = "agent-start"
	// ActionRemove removes the runtime; the data, the grants and the
	// identity stay, and a start brings the sandbox back.
	ActionRemove = "remove"
	// ActionPurge deletes the sandbox for good.
	ActionPurge = "purge"
)

// lifecycleMethods maps the kinds that are one lifecycle call to the
// control method. The window never names a control method itself.
var lifecycleMethods = map[string]string{
	ActionStart:      controlapi.MethodSandboxStart,
	ActionResume:     controlapi.MethodSandboxResume,
	ActionStop:       controlapi.MethodSandboxStop,
	ActionPause:      controlapi.MethodSandboxPause,
	ActionUnpause:    controlapi.MethodSandboxUnpause,
	ActionAgentStop:  controlapi.MethodAgentStop,
	ActionAgentStart: controlapi.MethodAgentResume,
}

// ActionRequest is one action on one sandbox.
type ActionRequest struct {
	// ID is chosen by the window; the Progress events of this action carry
	// it.
	ID      string `json:"id"`
	Kind    string `json:"kind"`
	Sandbox string `json:"sandbox"`
	// Confirm is, for a purge, the SandboxID of the PurgePlan the person
	// was shown: the daemon deletes only the sandbox that plan was made
	// for. For an upgrade it is the Confirm of the UpgradePlanView the
	// person was shown: only an upgrade between those images is applied.
	Confirm string `json:"confirm"`
	// Profile is, for a switch, the auth profile the agent gets; empty
	// takes the project's default again.
	Profile string `json:"profile"`
	// Dest is, for a put, the path inside the sandbox the files go to;
	// Paths are, for a get, the paths inside the sandbox that come out,
	// with Recursive also folders and what is in them. The files and the
	// folder of this device are not in the request: the person chooses
	// them in a native dialog.
	Dest      string   `json:"dest"`
	Paths     []string `json:"paths"`
	Recursive bool     `json:"recursive"`
	// IncludeCache is, for an export, whether the cache volume goes into
	// the archive too. The file is chosen in a native dialog.
	IncludeCache bool `json:"includeCache"`
}

// ActionResult is how an action ended. A refusal or a failure is not a
// result but the error of the call.
type ActionResult struct {
	Kind    string `json:"kind"`
	Sandbox string `json:"sandbox"`
	// Cancelled is true when the person said no in the confirmation.
	Cancelled bool `json:"cancelled"`
	// Message is the line of the finished step: "stopped app". The client
	// core composes it from fixed words and the sandbox's name, so it is
	// not searched for secret shapes, which a name may happen to have.
	Message string `json:"message"`
	// Notes are what else the person should read: an unclean stop, what
	// the machine sync did or could not do.
	Notes []string `json:"notes" redact:"secrets"`
	// Incomplete is true when an action on several sandboxes ended without
	// reaching all of them; the notes say which and why.
	Incomplete bool `json:"incomplete"`
}

// Progress is one line of a running action, sent as an EventProgress.
type Progress struct {
	ID      string `json:"id"`
	Kind    string `json:"kind"`
	Sandbox string `json:"sandbox"`
	// Phase is "begin", "status", "end", "note" or "detail".
	Phase string `json:"phase"`
	// Status is the outcome of an "end": ok, failed, warning or skipped.
	Status string `json:"status"`
	// Text of a "begin" or an "end" is composed from fixed words and the
	// sandbox's name; the text of the other phases can quote the daemon or
	// a tool and has secret shapes replaced before it is sent.
	Text string `json:"text"`
}

// PurgePlan is what a purge of a sandbox would delete, for the question
// the window asks before it.
type PurgePlan struct {
	SandboxID string   `json:"sandboxId"`
	Name      string   `json:"name"`
	Volumes   []string `json:"volumes"`
}

// Confirmation is a question the application asks outside the page, in a
// native dialog (ADR-0041 D6): a script in the page can ask for a
// destructive action, but it cannot answer this.
type Confirmation struct {
	Title   string
	Message string `redact:"secrets"`
	// Accept is the label of the button that goes ahead.
	Accept string
}

// confirmTimeout is how long a confirmation may stay open before the
// action behind it is given up as not confirmed.
const confirmTimeout = 5 * time.Minute

// syncTimeout bounds the machine sync that follows an action.
const syncTimeout = 45 * time.Second

// Confirmer asks the person and reports whether they agreed.
type Confirmer func(ctx context.Context, c Confirmation) (bool, error)

// Actions is what the window calls to change a sandbox.
type Actions struct {
	core    *Core
	confirm Confirmer
	// sync runs the machine sync after an action and returns what the
	// person should read about it; nil where the platform has none.
	sync func(ctx context.Context, s *client.Session, remote string) []string
	// git runs the git of this device, for the person's own identity that
	// goes along with a create.
	git client.GitRunner
	// openers starts the programs of the device that go into a sandbox.
	openers *openers
	// files asks the person for files and folders of this device; nil
	// where the application has no dialogs.
	files FileChooser
	// forwards are the forwarded ports this run of the application holds.
	forwards forwards
}

// NewActions returns the Actions service. confirm asks the person in a
// native dialog; without one every destructive action is refused.
func NewActions(core *Core, confirm Confirmer) *Actions {
	return &Actions{core: core, confirm: confirm, sync: syncMachines, git: client.ExecGit, openers: newOpeners(core.opts.ConfigPath)}
}

// PurgePlan asks the daemon what a purge of the sandbox would delete. It
// changes nothing.
func (a *Actions) PurgePlan(sandbox string) (PurgePlan, error) {
	ctx, cancel := context.WithTimeout(context.Background(), callTimeout)
	defer cancel()
	s, err := a.core.open(ctx)
	if err != nil {
		return PurgePlan{}, fail(err)
	}
	defer s.Close()
	plan, err := client.PurgePlan(ctx, s, sandbox)
	if err != nil {
		return PurgePlan{}, fail(err)
	}
	if err := refuseLocalWork(plan.SandboxID, sandbox, true, "delete", "smith destroy "+sandbox+" --purge"); err != nil {
		return PurgePlan{}, fail(err)
	}
	out := PurgePlan{SandboxID: plan.SandboxID, Name: plan.Name, Volumes: append([]string{}, plan.VolumesRemoved...)}
	clean(&out)
	return out, nil
}

// Run carries one action out and returns when it ended. While it runs, its
// steps arrive as EventProgress events with the request's ID.
func (a *Actions) Run(req ActionRequest) (ActionResult, error) {
	if req.Sandbox == "" {
		return ActionResult{}, fail(ops.New(ops.CategoryInvalidInput, "the action names no sandbox"))
	}
	if !a.claim(req.Sandbox) {
		return ActionResult{}, fail(a.core.busyProblem(req.Sandbox))
	}
	defer a.release(req.Sandbox)

	// The action itself is bounded here. The question before a destructive
	// one has its own time (confirmTimeout), and the machine sync after it
	// too, so neither eats into the time the daemon gets.
	limit := confirmTimeout + client.LifecycleTimeout + callTimeout
	if req.Kind == ActionPut || req.Kind == ActionGet || req.Kind == ActionFetch {
		// A copy has a dialog to choose in before its question, and takes
		// as long as the files are large.
		limit = 2*confirmTimeout + transferTimeout + callTimeout
	}
	if req.Kind == ActionExport {
		limit = 2*confirmTimeout + archiveTimeout + callTimeout
	}
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()
	rep := &eventReporter{emit: a.core.opts.Emit, req: req}
	res := ActionResult{Kind: req.Kind, Sandbox: req.Sandbox, Notes: []string{}}

	// Every action has a session of its own: its idempotency key is fresh,
	// and the poller keeps reading while a long action runs.
	remote, s, err := a.core.openNamed(ctx)
	if err != nil {
		return ActionResult{}, fail(err)
	}
	defer s.Close()

	var method string
	switch req.Kind {
	case ActionRemove, ActionPurge:
		if err := a.destroy(ctx, s, rep, remote, req, &res); err != nil {
			return ActionResult{}, fail(err)
		}
	case ActionUpgrade:
		if err := a.upgrade(ctx, s, rep, req, &res); err != nil {
			return ActionResult{}, fail(err)
		}
	case ActionSwitch:
		if err := a.switchProfile(ctx, s, rep, remote, req, &res); err != nil {
			return ActionResult{}, fail(err)
		}
	case ActionDisconnect:
		if err := a.disconnect(ctx, s, rep, remote, req, &res); err != nil {
			return ActionResult{}, fail(err)
		}
	case ActionTerminal, ActionEditor:
		if err := a.open(ctx, s, rep, remote, req, &res); err != nil {
			return ActionResult{}, fail(err)
		}
	case ActionPut, ActionGet:
		if err := a.transfer(ctx, s, rep, remote, req, &res); err != nil {
			return ActionResult{}, fail(err)
		}
	case ActionFetch:
		if err := a.fetch(ctx, s, rep, remote, req, &res); err != nil {
			return ActionResult{}, fail(err)
		}
	case ActionExport:
		if err := a.export(ctx, s, rep, remote, req, &res); err != nil {
			return ActionResult{}, fail(err)
		}
	default:
		var ok bool
		if method, ok = lifecycleMethods[req.Kind]; !ok {
			return ActionResult{}, fail(ops.New(ops.CategoryInvalidInput, "unknown action "+req.Kind))
		}
		if err := a.lifecycle(ctx, s, rep, method, req, &res); err != nil {
			return ActionResult{}, fail(err)
		}
	}
	res.Notes = append(res.Notes, rep.takeNotes()...)
	if !res.Cancelled {
		// The fleet changed: read it now rather than at the next interval,
		// and bring the operator's terminal clients in step, as the CLI
		// does after the same command. The sync never fails the action.
		a.core.Wake()
		if a.sync != nil && (req.Kind == ActionRemove || req.Kind == ActionPurge || req.Kind == ActionUpgrade || syncsMachines(method)) {
			sctx, cancel := context.WithTimeout(context.Background(), syncTimeout)
			res.Notes = append(res.Notes, a.sync(sctx, s, remote)...)
			cancel()
		}
	}
	clean(&res)
	return res, nil
}

func (a *Actions) claim(sandbox string) bool { return a.core.claim(sandbox) }

func (a *Actions) release(sandbox string) { a.core.release(sandbox) }

func (a *Actions) lifecycle(ctx context.Context, s *client.Session, rep *eventReporter, method string, req ActionRequest, res *ActionResult) error {
	if method == controlapi.MethodSandboxStop {
		// The CLI compares a sandbox from a local folder with that folder
		// before it stops it; this application does not carry that flow, so
		// it leaves such a sandbox to the CLI instead of skipping the check.
		// The record is looked up by the sandbox's name, as the CLI does
		// before a stop: a snapshot's id can be older than the sandbox.
		if err := refuseLocalWork("", req.Sandbox, false, "stop", "smith stop "+req.Sandbox); err != nil {
			return err
		}
	}
	var params any = controlapi.NameParams{Name: req.Sandbox}
	if method == controlapi.MethodSandboxStart || method == controlapi.MethodSandboxResume || method == controlapi.MethodAgentResume {
		params = controlapi.StartParams{Name: req.Sandbox}
	}
	d, err := client.RunLifecycle(ctx, s, rep, method, req.Sandbox, params, client.LifecycleHooks{})
	if err != nil {
		return err
	}
	res.Message = rep.lastEnd()
	if method == controlapi.MethodSandboxStart || method == controlapi.MethodSandboxResume {
		// Only a start says whether the signing keys arrived, a resume of
		// a stopped sandbox being one, and only a key that did not is news.
		// A result that observed nothing (a resume of a running sandbox)
		// has no state and makes no note.
		for _, n := range signingNotes(d, false) {
			rep.Note(n)
		}
	}
	return nil
}

func (a *Actions) destroy(ctx context.Context, s *client.Session, rep *eventReporter, remote string, req ActionRequest, res *ActionResult) error {
	if a.confirm == nil {
		return ops.New(ops.CategoryPrecondition, "this action needs a confirmation and the application cannot ask for one")
	}
	purge := req.Kind == ActionPurge
	// What the dialog names is what the daemon says exists, not the string
	// the page sent: a sandbox that is not there is refused before any
	// question, and the question carries the daemon's name and id.
	d, err := client.InspectSandbox(ctx, s, req.Sandbox, false)
	if err != nil {
		return err
	}
	name := d.Sandbox.Name
	question := Confirmation{
		Title:   "Remove the runtime of " + name + "?",
		Message: "On " + whereOf(remote) + ": the runtime of " + name + " (" + d.Sandbox.ID + ") is removed. Its data, grants and SSH identity stay, and a start brings it back.",
		Accept:  "Remove the runtime",
	}
	confirm := ""
	if purge {
		// The plan is read again here, on the Go side: what the dialog
		// names and what the daemon is asked to delete is this plan, not
		// one the page handed in.
		plan, err := client.PurgePlan(ctx, s, req.Sandbox)
		if err != nil {
			return err
		}
		if err := refuseLocalWork(plan.SandboxID, req.Sandbox, true, "delete", "smith destroy "+req.Sandbox+" --purge"); err != nil {
			return err
		}
		if req.Confirm != plan.SandboxID {
			return ops.New(ops.CategoryConflict, req.Sandbox+" is no longer the sandbox this question was asked about").
				WithRemediation("look at the sandbox again and repeat the action")
		}
		confirm = plan.SandboxID
		question = Confirmation{
			Title: "Delete " + plan.Name + " for good?",
			Message: "On " + whereOf(remote) + ": this permanently deletes " + plan.Name + " (" + plan.SandboxID + "): " + volumeWords(len(plan.VolumesRemoved)) +
				", its registry entry, its grants and its SSH host identity. It cannot be undone.",
			Accept: "Delete",
		}
	}
	ok, err := ask(a.confirm, question)
	if err != nil {
		return err
	}
	if !ok {
		res.Cancelled = true
		return nil
	}
	running, done := "removing the runtime of "+req.Sandbox, "removed the runtime of "+req.Sandbox
	if purge {
		running, done = "deleting "+req.Sandbox, "deleted "+req.Sandbox
	}
	t := rep.Begin(running)
	result, err := client.Destroy(ctx, s, req.Sandbox, purge, confirm, client.ProgressTo(t))
	if err := client.EndTask(t, err, done); err != nil {
		return err
	}
	res.Message = done
	if !result.RuntimeRemoved {
		res.Notes = append(res.Notes, "there was no runtime to remove")
	}
	return nil
}

func volumeWords(n int) string {
	switch n {
	case 0:
		return "its data"
	case 1:
		return "its volume with everything in it"
	}
	return "its volumes with everything in them"
}

// eventReporter is the Reporter of an action: every line goes to the
// window as a Progress event, cleaned like all text.
type eventReporter struct {
	emit Emitter
	req  ActionRequest

	mu    sync.Mutex
	notes []string
	end   string
}

func (r *eventReporter) send(phase, status, text string) {
	if phase != "begin" && phase != "end" {
		text = redact.Secrets(text)
	}
	r.mu.Lock()
	p := Progress{ID: r.req.ID, Kind: r.req.Kind, Sandbox: r.req.Sandbox, Phase: phase, Status: status, Text: text}
	r.mu.Unlock()
	clean(&p)
	r.emit(EventProgress, p)
}

func (r *eventReporter) Begin(text string) client.Task {
	r.send("begin", "", text)
	return &eventTask{r: r, text: text}
}

func (r *eventReporter) Step(status client.Status, text string) { r.send("end", string(status), text) }

func (r *eventReporter) Note(text string) {
	r.mu.Lock()
	r.notes = append(r.notes, text)
	r.mu.Unlock()
	r.send("note", "", text)
}

func (r *eventReporter) Detail(text string) { r.send("detail", "", text) }

// rename gives the later events of this reporter the name the daemon gave
// the sandbox a create was about.
func (r *eventReporter) rename(sandbox string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.req.Sandbox = sandbox
}

func (r *eventReporter) takeNotes() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	notes := r.notes
	r.notes = nil
	return notes
}

func (r *eventReporter) lastEnd() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.end
}

type eventTask struct {
	r    *eventReporter
	text string
}

func (t *eventTask) Status(text string) { t.r.send("status", "", text) }

func (t *eventTask) End(status client.Status, text string) {
	if text == "" {
		text = t.text
	}
	if status == client.StatusOK {
		t.r.mu.Lock()
		t.r.end = text
		t.r.mu.Unlock()
	}
	t.r.send("end", string(status), text)
}
