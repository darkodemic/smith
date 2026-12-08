package services

import (
	"context"
	"sort"
	"time"

	"github.com/darkodemic/smith/internal/client"
	"github.com/darkodemic/smith/internal/ops"
)

// What the window does with one sandbox beyond its lifecycle: move it to
// the image its reference names now, and read what it did through the
// egress proxy.

// ActionUpgrade moves a sandbox to a new image. It is an action like the
// others (one at a time per sandbox, steps as Progress events); the window
// shows UpgradePlan first and asks for it from there.
const ActionUpgrade = "upgrade"

// UpgradeCheckRow is one finding of the preflight of an upgrade. Status is
// ok, warn or fail.
type UpgradeCheckRow struct {
	Name        string `json:"name"`
	Status      string `json:"status"`
	Detail      string `json:"detail" redact:"secrets"`
	Remediation string `json:"remediation"`
}

// UpgradePlanView is what an upgrade of a sandbox would do, before
// anything is touched.
type UpgradePlanView struct {
	Sandbox    string `json:"sandbox"`
	FromRef    string `json:"fromRef"`
	FromDigest string `json:"fromDigest"`
	ToRef      string `json:"toRef"`
	ToDigest   string `json:"toDigest"`
	// Changed is false when the sandbox already runs the image its
	// reference names: the upgrade would only restart it.
	Changed    bool              `json:"changed"`
	WasRunning bool              `json:"wasRunning"`
	Checks     []UpgradeCheckRow `json:"checks"`
	// Ready is true when no check failed.
	Ready bool `json:"ready"`
	// Confirm names the two images this plan is about. An upgrade is asked
	// for with it, and is refused when the plan the Go side reads then is
	// about other images than the ones the person saw.
	Confirm string `json:"confirm"`
}

// upgradeWord is what an upgrade is confirmed with: the image the sandbox
// runs and the one it would move to.
func upgradeWord(r *client.UpgradeReport) string { return r.FromDigest + " -> " + r.ToDigest }

// UpgradePlan runs the preflight of an upgrade. Nothing is started or
// stopped.
func (a *Actions) UpgradePlan(sandbox string) (UpgradePlanView, error) {
	return withTimeout(a.core, time.Minute, func(ctx context.Context, s *client.Session) (UpgradePlanView, error) {
		r, err := client.UpgradeSandbox(ctx, s, sandbox, false, nil)
		if err != nil {
			return UpgradePlanView{}, err
		}
		out := UpgradePlanView{Sandbox: r.Sandbox, FromRef: r.FromRef, FromDigest: r.FromDigest, ToRef: r.ToRef, ToDigest: r.ToDigest,
			Changed: r.Changed, WasRunning: r.WasRunning, Ready: r.Ready, Confirm: upgradeWord(r), Checks: []UpgradeCheckRow{}}
		for _, c := range r.Checks {
			out.Checks = append(out.Checks, UpgradeCheckRow{Name: c.Name, Status: c.Status, Detail: c.Detail, Remediation: c.Remediation})
		}
		return out, nil
	})
}

// upgrade applies an upgrade: the daemon stops the sandbox, exports it as
// a backup, points it at the new image and starts it again, and restores
// the previous image when the start fails.
//
// The request carries the Confirm of the plan the person saw. The plan is
// read again here and the upgrade refused when it is about other images:
// a reference that moved between the look and the click is not applied
// unseen. The daemon makes its own plan under the sandbox's lock once
// more; an image that moved in that last moment is said in a note.
//
// An upgrade that did not hold is an error in the CLI's words for the
// three ways it ends, and its steps and the backup reach the window as
// notes of the run, since a failed action returns no result.
func (a *Actions) upgrade(ctx context.Context, s *client.Session, rep *eventReporter, req ActionRequest, res *ActionResult) error {
	// The plan is asked for under a key of its own, so that the upgrade is
	// never answered with the recorded outcome of its preflight.
	plan, err := client.UpgradeSandbox(ctx, s.Scoped("plan"), req.Sandbox, false, nil)
	if err != nil {
		return err
	}
	if req.Confirm == "" || req.Confirm != upgradeWord(plan) {
		return ops.New(ops.CategoryConflict, "the upgrade of "+req.Sandbox+" is no longer the one this question showed: the image it runs or the one its reference names changed").
			WithRemediation("look at the upgrade again and repeat it")
	}
	t := rep.Begin("upgrading " + req.Sandbox)
	r, err := client.UpgradeSandbox(ctx, s, req.Sandbox, true, client.ProgressTo(t))
	if err != nil {
		t.End(client.StatusFailed, "")
		return err
	}
	lines := upgradeLines(r)
	// A rollback puts the previous image back into the report; only an
	// upgrade that was not rolled back can have gone to another image.
	if !r.RolledBack && r.ToDigest != plan.ToDigest {
		lines = append(lines, "the reference moved while the upgrade started: the sandbox was pointed at "+r.ToDigest+", not at the image the question showed")
	}
	if !r.Held() {
		for _, line := range lines {
			rep.Note(line)
		}
		t.End(client.StatusFailed, "")
		return upgradeProblem(req.Sandbox, r)
	}
	done := "upgraded " + req.Sandbox
	if !r.Changed {
		done = "restarted " + req.Sandbox + " on the image it already had"
	}
	t.End(client.StatusOK, done)
	res.Message = done
	res.Notes = append(res.Notes, lines...)
	if r.ConversationBefore != "" && !r.Resumed {
		// Only a sandbox that had a conversation can fail to continue it.
		res.Notes = append(res.Notes, "the smoke check did not see the agent continue the conversation it had before")
	}
	return nil
}

// upgradeLines are the steps of an applied upgrade, its notes and its
// backup, for a person to read.
func upgradeLines(r *client.UpgradeReport) []string {
	lines := make([]string, 0, len(r.Steps)+len(r.Notes)+1)
	for _, step := range r.Steps {
		line := step.Name + ": " + step.Status
		if step.Detail != "" {
			line += " (" + step.Detail + ")"
		}
		lines = append(lines, line)
	}
	lines = append(lines, r.Notes...)
	if r.BackupPath != "" {
		lines = append(lines, "backup: "+r.BackupPath+" on the workstation")
	}
	return lines
}

// upgradeProblem says how an applied upgrade that did not hold ended. The
// daemon marks an upgrade as rolled back once the previous image is pinned
// again, before it starts the sandbox on it; whether that start worked is
// in the rollback step, so a rollback that did not bring the sandbox back
// is not reported as one that did.
func upgradeProblem(name string, r *client.UpgradeReport) error {
	var rollback *client.UpgradeStep
	for i := range r.Steps {
		if r.Steps[i].Name == "rollback" {
			rollback = &r.Steps[i]
		}
	}
	backup := ""
	if r.BackupPath != "" {
		backup = "; the backup made before the upgrade is " + r.BackupPath + " on the workstation"
	}
	failure := r.Failure
	if failure == "" {
		failure = "the new image did not come up"
	}
	switch {
	case r.RolledBack && rollback != nil && rollback.Status == client.UpgradeStepDone:
		return ops.Newf(ops.CategoryBackend, "the upgrade of %s was rolled back; the sandbox is on its previous image: %s", name, failure).
			WithRemediation("fix the new image and upgrade again" + backup)
	case r.RolledBack:
		detail := "the sandbox was not brought back"
		if rollback != nil && rollback.Detail != "" {
			detail = rollback.Detail
		}
		return ops.Newf(ops.CategoryBackend, "the upgrade of %s failed (%s) and the rollback did not finish: %s", name, failure, detail).
			WithRemediation("the previous image is pinned again: start the sandbox, and restore the backup if it does not come up" + backup)
	case rollback != nil:
		return ops.Newf(ops.CategoryBackend, "the upgrade of %s failed (%s) and could not be rolled back: %s", name, failure, rollback.Detail).
			WithRemediation("the sandbox is still pointed at the new image; look at it on the workstation" + backup)
	}
	return ops.Newf(ops.CategoryBackend, "%s runs on the new image but the smoke check failed: %s", name, failure).
		WithRemediation("look at the agent of the sandbox" + backup)
}

// EgressRow is one line the egress proxy wrote about a sandbox. Event says
// what the line is: "request" is the decision about a request (Decision is
// allow or deny), "close" the end of a connection that was let through,
// with what it carried and how long it lasted. A close is not another
// request.
type EgressRow struct {
	At         time.Time `json:"at"`
	Event      string    `json:"event"`
	Host       string    `json:"host"`
	Port       int       `json:"port"`
	Decision   string    `json:"decision"`
	Reason     string    `json:"reason"`
	Detail     string    `json:"detail" redact:"secrets"`
	BytesIn    int64     `json:"bytesIn"`
	BytesOut   int64     `json:"bytesOut"`
	DurationMs int64     `json:"durationMs"`
}

// EgressDestinationRow sums up the requests of a sandbox to one host and
// port.
type EgressDestinationRow struct {
	Host         string    `json:"host"`
	Port         int       `json:"port"`
	Allowed      int       `json:"allowed"`
	Denied       int       `json:"denied"`
	BytesIn      int64     `json:"bytesIn"`
	BytesOut     int64     `json:"bytesOut"`
	LastAt       time.Time `json:"lastAt"`
	LastDecision string    `json:"lastDecision"`
	LastReason   string    `json:"lastReason"`
}

// EgressView is what the egress proxy recorded for one sandbox since its
// latest start: where it went, what was refused, and the newest requests.
type EgressView struct {
	Sandbox string `json:"sandbox"`
	Since   string `json:"since"`
	// Destinations are the hosts of the whole window, the one with the
	// newest request first.
	Destinations []EgressDestinationRow `json:"destinations"`
	// Records are the newest lines, newest first.
	Records []EgressRow `json:"records"`
	// Matched is how many requests the window holds; Truncated says that
	// Records is not all of them.
	Matched   int  `json:"matched"`
	Truncated bool `json:"truncated"`
	// UnreadableFiles are older files of the record the daemon could not
	// open: what they hold is missing from this view.
	UnreadableFiles []string `json:"unreadableFiles"`
	// At is when this was read; the window shows ages relative to it.
	At time.Time `json:"at"`
}

// egressLimit is how many of the newest requests the window is given.
const egressLimit = 200

// stamp reads a time of the egress log; an unreadable one is the zero
// time, which the window shows as unknown.
func stamp(text string) time.Time {
	t, err := time.Parse(time.RFC3339Nano, text)
	if err != nil {
		return time.Time{}
	}
	return t
}

// Egress returns what a sandbox did through the egress proxy since its
// latest start: which hosts it reached, which were refused and why. With
// deniedOnly only the refused requests are returned.
func (f *Fleet) Egress(name string, deniedOnly bool) (EgressView, error) {
	return with(f.core, func(ctx context.Context, s *client.Session) (EgressView, error) {
		log, err := client.ReadEgress(ctx, s, name, client.EgressQuery{DeniedOnly: deniedOnly, Limit: egressLimit})
		if err != nil {
			return EgressView{}, err
		}
		return egressView(log, time.Now()), nil
	})
}

// egressView turns the daemon's record into the window's.
func egressView(log *client.EgressLog, now time.Time) EgressView {
	out := EgressView{Sandbox: log.Sandbox, Since: log.Since, Matched: log.Matched, Truncated: log.Truncated, At: now,
		UnreadableFiles: append([]string{}, log.UnreadableFiles...),
		Destinations:    make([]EgressDestinationRow, 0, len(log.Destinations)), Records: make([]EgressRow, 0, len(log.Records))}
	for _, d := range log.Destinations {
		out.Destinations = append(out.Destinations, EgressDestinationRow{Host: d.Host, Port: d.Port, Allowed: d.Allowed, Denied: d.Denied,
			BytesIn: d.BytesIn, BytesOut: d.BytesOut, LastAt: stamp(d.LastTime), LastDecision: d.LastDecision, LastReason: d.LastReason})
	}
	sort.SliceStable(out.Destinations, func(i, j int) bool { return out.Destinations[i].LastAt.After(out.Destinations[j].LastAt) })
	// The daemon returns the newest records oldest first; a person
	// reads the newest one first.
	for i := len(log.Records) - 1; i >= 0; i-- {
		r := log.Records[i]
		out.Records = append(out.Records, EgressRow{At: stamp(r.Time), Event: r.Event, Host: r.Host, Port: r.Port, Decision: r.Decision,
			Reason: r.Reason, Detail: r.Detail, BytesIn: r.BytesIn, BytesOut: r.BytesOut, DurationMs: r.DurationMS})
	}
	return out
}

// ActionSwitch gives the agent of a sandbox another auth profile of its
// project and continues the same conversation. The request names the
// profile; an empty one takes the project's default again.
const ActionSwitch = "switch"

// SwitchSide is one side of a switch of the agent's auth profile.
type SwitchSide struct {
	Alias   string `json:"alias"`
	Kind    string `json:"kind"`
	Gateway string `json:"gateway"`
	Source  string `json:"source"`
}

// SwitchPlanView is what a switch of the agent's auth profile would do. No
// credential is read to make it.
type SwitchPlanView struct {
	Sandbox string     `json:"sandbox"`
	Agent   string     `json:"agent"`
	From    SwitchSide `json:"from"`
	To      SwitchSide `json:"to"`
	// Restarts is true when the running agent is stopped and resumed under
	// the same conversation; otherwise the profile applies at the agent's
	// next launch.
	Restarts bool     `json:"restarts"`
	Warnings []string `json:"warnings" redact:"secrets"`
}

func switchSide(t client.SwitchTarget) SwitchSide {
	return SwitchSide{Alias: t.Alias, Kind: t.Kind, Gateway: t.Gateway, Source: t.Source}
}

// SwitchPlan says what giving the agent of a sandbox another auth profile
// would do. Nothing is stopped and no credential is read.
func (a *Actions) SwitchPlan(sandbox, profile string) (SwitchPlanView, error) {
	return withTimeout(a.core, time.Minute, func(ctx context.Context, s *client.Session) (SwitchPlanView, error) {
		r, err := client.SwitchAgentProfile(ctx, s, sandbox, profile, true, nil)
		if err != nil {
			return SwitchPlanView{}, err
		}
		return switchPlanView(r.Plan), nil
	})
}

func switchPlanView(p client.SwitchPlan) SwitchPlanView {
	return SwitchPlanView{Sandbox: p.Sandbox, Agent: p.Agent, From: switchSide(p.From), To: switchSide(p.To),
		Restarts: p.Action == client.SwitchRunningAgent, Warnings: append([]string{}, p.Warnings...)}
}

// switchDone says what an applied switch did.
func switchDone(sandbox string, p client.SwitchPlan) string {
	if p.Action == client.SwitchRunningAgent {
		return "switched " + sandbox + " to " + p.To.Alias + "; the same conversation continues"
	}
	return sandbox + " uses " + p.To.Alias + " from its next launch"
}

// switchQuestion words the question of a switch from the daemon's plan.
func switchQuestion(where string, p client.SwitchPlan) Confirmation {
	side := func(t client.SwitchTarget) string {
		if t.Alias == "" {
			return "no auth profile"
		}
		out := t.Alias
		if t.Kind != "" {
			out += " (" + t.Kind
			if t.Gateway != "" {
				out += " through " + t.Gateway
			}
			out += ")"
		}
		return out
	}
	alias := func(t client.SwitchTarget) string {
		if t.Alias == "" {
			return "no auth profile"
		}
		return t.Alias
	}
	q := Confirmation{
		Title:  "Run the agent of " + p.Sandbox + " under " + alias(p.To) + "?",
		Accept: "Switch the profile",
	}
	q.Message = "On " + where + ": the agent of " + p.Sandbox + " runs under " + side(p.From) + " now. "
	if p.Action == client.SwitchRunningAgent {
		q.Message += "The running agent is stopped and started again under " + side(p.To) + "; it continues the same conversation, which goes to that account from then on."
	} else {
		q.Message += "No agent runs now: its next launch uses " + side(p.To) + ", and its conversation goes to that account from then on."
	}
	for _, w := range p.Warnings {
		q.Message += " " + w
	}
	return q
}

// switchProfile applies a switch after a confirmation in a native dialog:
// a switch decides which account the conversation of the sandbox goes to,
// and stops a running agent. The question is worded from the daemon's own
// plan, read here and read again after the answer: the switch is refused
// when the plan then names another profile or another way to apply it
// than the question did. The daemon
// authorizes the switch itself: the profile has to be granted to the
// sandbox's project.
func (a *Actions) switchProfile(ctx context.Context, s *client.Session, rep *eventReporter, remote string, req ActionRequest, res *ActionResult) error {
	d, err := client.InspectSandbox(ctx, s, req.Sandbox, false)
	if err != nil {
		return err
	}
	// The plan has an idempotency key of its own: the daemon replays the
	// recorded outcome of a repeated key, and the switch after the answer
	// must not be answered with the outcome of its own dry run.
	plan, err := client.SwitchAgentProfile(ctx, s.Scoped("plan"), req.Sandbox, req.Profile, true, nil)
	if err != nil {
		return err
	}
	// The connection is not held across the question.
	s.Release()
	ok, err := ask(a.confirm, switchQuestion(whereOf(remote), plan.Plan))
	if err != nil {
		return err
	}
	if !ok {
		res.Cancelled = true
		return nil
	}
	if err := sameSandbox(ctx, s, req.Sandbox, d.Sandbox.ID); err != nil {
		return err
	}
	// The plan is made again after the answer: the project's default, a
	// grant or the state of the agent can have changed under the question
	// (a grant and a default are asked about themselves, but one question
	// is open at a time, not one change). What the daemon would do now has
	// to be what the question said.
	again, err := client.SwitchAgentProfile(ctx, s.Scoped("check"), req.Sandbox, req.Profile, true, nil)
	if err != nil {
		return err
	}
	if again.Plan.To != plan.Plan.To || again.Plan.Action != plan.Plan.Action {
		return ops.New(ops.CategoryConflict, "what the switch of "+req.Sandbox+" would do changed while the question was open; nothing was switched").
			WithRemediation("look at the switch again and repeat it")
	}
	t := rep.Begin("switching the auth profile of " + req.Sandbox)
	r, err := client.SwitchAgentProfile(ctx, s, req.Sandbox, req.Profile, false, client.ProgressTo(t))
	if err != nil {
		t.End(client.StatusFailed, "")
		return err
	}
	done := switchDone(req.Sandbox, r.Plan)
	t.End(client.StatusOK, done)
	res.Message = done
	res.Notes = append(res.Notes, r.Plan.Warnings...)
	if r.UncleanStop {
		res.Notes = append(res.Notes, "the agent did not stop cleanly before the switch; look at its conversation")
	}
	if r.Plan.To.Alias != plan.Plan.To.Alias {
		// Only a default that changed during the question can do this: the
		// request names the profile otherwise.
		res.Notes = append(res.Notes, "the project's default changed while the question was open: the agent got "+r.Plan.To.Alias+", not "+plan.Plan.To.Alias)
	}
	return nil
}

// sameSandbox refuses when a name no longer means the sandbox a question
// was asked about. The daemon takes a sandbox by its name only, so this is
// read right before the call the answer allows: a name that was given to
// another sandbox while the question was open is found here.
func sameSandbox(ctx context.Context, s *client.Session, name, id string) error {
	d, err := client.InspectSandbox(ctx, s, name, false)
	if err != nil {
		return err
	}
	if d.Sandbox.ID != id {
		return ops.New(ops.CategoryConflict, name+" is no longer the sandbox this question was asked about").
			WithRemediation("look at the sandbox again and repeat the action")
	}
	return nil
}

// RotationSet says how a change of a sandbox's own rotation ended.
type RotationSet struct {
	// Changed is false when the person declined to turn it on.
	Changed  bool            `json:"changed"`
	Rotation RotationDetails `json:"rotation"`
}

// SetRotation sets whether account rotation moves the agent of one
// sandbox: "on" or "off" over its project's setting, or "project" to
// follow the project again. Nothing restarts.
//
// The sandbox is read first: one that rotation does not apply to (no
// project, or an agent that is not Claude Code) is refused before anything
// is stored. Turning rotation on is confirmed in a native dialog that
// carries the warning the CLI prints, since it moves the agent between the
// logins of different accounts on its own from then on. That is the
// setting "on", and also "project" for a sandbox that was set apart as off
// in a project whose rotation is on. What turns nothing on asks nothing.
func (a *Actions) SetRotation(sandbox, setting string) (RotationSet, error) {
	switch setting {
	case client.RotationOn, client.RotationOff, client.RotationProject:
	default:
		return RotationSet{}, fail(ops.New(ops.CategoryInvalidInput, "the rotation of a sandbox is on, off or project"))
	}
	octx, cancel := context.WithTimeout(context.Background(), callTimeout)
	defer cancel()
	remote, s, err := a.core.openNamed(octx)
	if err != nil {
		return RotationSet{}, fail(err)
	}
	defer s.Close()
	d, err := client.InspectSandbox(octx, s, sandbox, false)
	if err != nil {
		return RotationSet{}, fail(err)
	}
	name := d.Sandbox.Name
	if d.Rotation == nil {
		return RotationSet{}, fail(ops.Newf(ops.CategoryPrecondition, "account rotation does not apply to %s: it needs a project and a Claude Code agent", name))
	}
	// Following the project turns rotation on too, for a sandbox that was
	// set apart as off in a project whose rotation is on.
	turnsOn, how := setting == client.RotationOn, "whatever the project's own setting says"
	if setting == client.RotationProject && !d.Rotation.On {
		proj, err := client.ShowProject(octx, s, d.Sandbox.Project)
		if err != nil {
			return RotationSet{}, fail(err)
		}
		if proj.Rotation != nil && proj.Rotation.Enabled {
			turnsOn, how = true, "because it follows its project "+proj.Name+" again, whose rotation is on"
		}
	}
	if turnsOn {
		s.Release()
		ok, err := ask(a.confirm, Confirmation{
			Title: "Turn account rotation on for " + name + "?",
			Message: "On " + whereOf(remote) + ": when the claude.ai login of the agent of " + name + " (" + d.Sandbox.ID + ") runs full, the agent is moved to another login its project was granted, at the end of a turn, " + how + ". " +
				"Account rotation across claude.ai logins is in a gray zone of Anthropic's terms of use and can get an account limited or closed; you turn it on at your own risk.",
			Accept: "Turn rotation on",
		})
		if err != nil {
			return RotationSet{}, fail(err)
		}
		if !ok {
			return RotationSet{}, nil
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), callTimeout)
	defer cancel()
	if err := sameSandbox(ctx, s, name, d.Sandbox.ID); err != nil {
		return RotationSet{}, fail(err)
	}
	after, err := client.SetSandboxRotation(ctx, s, name, setting)
	if err != nil {
		return RotationSet{}, fail(err)
	}
	out := RotationSet{Changed: true}
	if r := after.Rotation; r != nil {
		out.Rotation = RotationDetails{On: r.On, Source: r.Source, From: r.From, To: r.To, WaitingFor: r.WaitingFor}
	}
	clean(&out)
	return out, nil
}

// ActionDisconnect drops every live connection of a sandbox: SSH, VS Code
// and Herdr, those of every device. It is the lockdown of `smith access
// disconnect`.
const ActionDisconnect = "disconnect"

// disconnect drops the live connections of a sandbox after a confirmation
// in a native dialog. Nothing is destroyed and a valid key connects again,
// but the people and editors that are in the sandbox now are thrown out,
// whoever they are, so the person says yes outside the page. The question
// names the sandbox as the daemon knows it.
func (a *Actions) disconnect(ctx context.Context, s *client.Session, rep *eventReporter, remote string, req ActionRequest, res *ActionResult) error {
	d, err := client.InspectSandbox(ctx, s, req.Sandbox, false)
	if err != nil {
		return err
	}
	name := d.Sandbox.Name
	// The connection is not held across the question.
	s.Release()
	ok, err := ask(a.confirm, Confirmation{
		Title:   "Close every live connection to " + name + "?",
		Message: "On " + whereOf(remote) + ": every SSH, VS Code and Herdr connection that is open to " + name + " (" + d.Sandbox.ID + ") is dropped, those of other devices too. The sandbox and its agent keep running, and a device whose key is still valid can connect again.",
		Accept:  "Close the connections",
	})
	if err != nil {
		return err
	}
	if !ok {
		res.Cancelled = true
		return nil
	}
	if err := sameSandbox(ctx, s, name, d.Sandbox.ID); err != nil {
		return err
	}
	t := rep.Begin("dropping the live connections of " + name)
	out, err := client.DisconnectSandbox(ctx, s, name)
	if err != nil {
		t.End(client.StatusFailed, "")
		return err
	}
	done := "dropped the live connections of " + name
	t.End(client.StatusOK, done)
	res.Message = done
	if out.Note != "" {
		res.Notes = append(res.Notes, out.Note)
	}
	return nil
}
