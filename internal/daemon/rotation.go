package daemon

import (
	"context"
	"encoding/json"
	"time"

	"github.com/darkodemic/smith/internal/auth"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/rotation"
	"github.com/darkodemic/smith/internal/sandbox"
	"github.com/darkodemic/smith/internal/store"
)

// smithd rotates the agents of a project across the project's claude.ai
// logins (ADR-0026 D8). Each round it reads the pool and the usage windows
// it already knows, asks the policy in internal/rotation, and moves an agent
// that is between turns with `agent switch` and --resume: phase 1 of D8,
// a restart of the agent on the new login. A turn a usage limit interrupted
// is continued with a fixed prompt, three times in a row at most.
//
// A move restarts the agent, which stops a turn in flight, so rotation acts
// only on what proves the agent is between turns: the last hook event of
// the running agent, newer than its launch, is the end of a turn. A usage
// limit counts only for the execution that reported it, and only while
// nothing newer came from the agent.
const (
	rotationTick = time.Minute
	// continueLimit is how many automatic continues in a row may hit the
	// limit again before any turn succeeds; then rotation stops for the
	// sandbox until a turn ends normally (D8, a starting constant of D9).
	continueLimit = 3
	// limitMoveGap is the least time between two moves of a sandbox forced
	// by a limit: the hooks are the sandbox's, and a sandbox reporting
	// limits again and again must not drive restarts across the pool.
	limitMoveGap = 2 * time.Minute
	// moveFailBackoff is how long rotation leaves a sandbox alone after a
	// move failed.
	moveFailBackoff = 10 * time.Minute
	// moveTimeout bounds one move, so a hung container exec cannot stall
	// rotation for every project.
	moveTimeout = 5 * time.Minute
	// modelLookback is how far back the telemetry names the agent's model.
	modelLookback = time.Hour
	// rotationPrincipal names rotation in the operation journal.
	rotationPrincipal = "smithd:rotation"
	// rotationAgent is the agent whose logins rotate.
	rotationAgent = "claude"
)

// continuePrompt is the first prompt after a turn a usage limit
// interrupted.
const continuePrompt = "The previous turn stopped at a usage limit before it finished. Continue the task where you left off."

// agentSwitcher is what rotation needs of the sandbox service.
type agentSwitcher interface {
	AgentSwitch(ctx context.Context, oc sandbox.OpContext, name string, opts sandbox.SwitchOptions) (*sandbox.SwitchResult, error)
	AgentResume(ctx context.Context, oc sandbox.OpContext, name string, opts sandbox.StartOptions) (*sandbox.SandboxInfo, error)
}

// switcher is the sandbox service, or what a test put in its place.
func (d *Daemon) switcher() agentSwitcher {
	if d.switchAgents != nil {
		return d.switchAgents
	}
	return d.service
}

// rotationLoop runs rounds for the daemon's lifetime: once a minute, and at
// once when a hook says an agent finished or stopped at a limit.
func (d *Daemon) rotationLoop(ctx context.Context) {
	tick := time.NewTicker(rotationTick)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		case <-d.rotationWake:
		}
		d.rotate(ctx, time.Now())
	}
}

// wakeRotation asks for a round without waiting for it.
func (d *Daemon) wakeRotation() {
	select {
	case d.rotationWake <- struct{}{}:
	default:
	}
}

// rotate runs one round over every project. The targets of the round are
// shared, so projects that share a login do not both land a move on it.
func (d *Daemon) rotate(ctx context.Context, now time.Time) {
	projects, err := d.store.ProjectRotations(ctx)
	if err != nil {
		d.logger.Warn("cannot list the project rotation", "error", err.Error())
		return
	}
	execs, err := d.store.ActiveLoginExecutions(ctx, "")
	if err != nil {
		d.logger.Warn("cannot list the agents on logins", "error", err.Error())
		return
	}
	byProject := map[string][]*store.AgentExecution{}
	for _, e := range execs {
		if sb, err := d.store.GetSandbox(ctx, e.SandboxID); err == nil && sb.ProjectID != "" {
			byProject[sb.ProjectID] = append(byProject[sb.ProjectID], e)
		}
	}
	taken := map[string]bool{}
	for _, pr := range projects {
		if len(byProject[pr.ProjectID]) > 0 {
			d.rotateProject(ctx, pr, byProject[pr.ProjectID], taken, now)
		}
	}
}

// rotationCandidate is a sandbox of the round with what acting on its
// decision needs.
type rotationCandidate struct {
	sb    rotation.Sandbox
	name  string
	state *store.SandboxRotation
	limit *store.SandboxLimit
	// interrupted: the agent's last turn stopped at this limit, and
	// nothing came from it since.
	interrupted bool
	// continues: a restart brings back the conversation, named here when
	// it is known, in which the limit interrupted a turn of the agent. It
	// does not after a /clear, or when the limit stopped only a background
	// session.
	continues    bool
	conversation string
	// recovered: smithd saw the current login's usage after the limit, and
	// the login has room again.
	recovered bool
}

func (d *Daemon) rotateProject(ctx context.Context, pr *store.ProjectRotation, execs []*store.AgentExecution, taken map[string]bool, now time.Time) {
	profiles, err := d.store.RotationPool(ctx, pr.ProjectID, rotationAgent)
	if err != nil {
		d.logger.Warn("cannot read the rotation pool", "project", pr.ProjectID, "error", err.Error())
		return
	}
	alias := map[string]string{}
	var pool []rotation.Account
	for _, p := range profiles {
		// A login that cannot refresh now is no place to move an agent to.
		if l, err := d.store.GetClaudeLogin(ctx, p.ID); err != nil || auth.LoginStateOf(l, now) != auth.LoginActive {
			continue
		}
		pool = append(pool, d.rotationAccount(ctx, p.ID))
		alias[p.ID] = p.Alias
	}
	var cands []rotationCandidate
	for _, e := range execs {
		c, ok := d.rotationCandidate(ctx, pr, e, now)
		if !ok {
			continue
		}
		if _, inPool := alias[e.ProfileID]; !inPool {
			// An agent on a login out of the pool still moves off it.
			p, err := d.store.GetAuthProfile(ctx, e.ProfileID)
			if err != nil {
				continue
			}
			a := d.rotationAccount(ctx, e.ProfileID)
			a.OutOfPool = true
			pool = append(pool, a)
			alias[e.ProfileID] = p.Alias
		}
		cands = append(cands, c)
	}
	if len(cands) == 0 {
		return
	}
	sbs := make([]rotation.Sandbox, len(cands))
	for i := range cands {
		c := &cands[i]
		if c.interrupted {
			// The login has room again: the limit is over, and the policy
			// decides as at the end of any turn.
			if h := rotation.Headroom(d.rotationAccount(ctx, c.sb.Current), c.sb.Model); h != nil && *h > 0 && seenSince(d.usageOf(ctx, c.sb.Current), c.limit.LimitedAt) {
				c.recovered = true
			}
			c.sb.Limited = !c.recovered
		}
		sbs[i] = c.sb
	}
	policy := rotation.DefaultPolicy(pr.Strategy)
	for i, dec := range rotation.Decide(now, policy, pool, sbs, taken) {
		d.actOnRotation(ctx, pr, cands[i], dec, alias, now)
	}
}

// rotationAccount is a login as the policy reads it. A window the
// sandboxes' statuslines reported is passive: it never makes the login an
// agent runs on full on its own, since the statusline is the sandbox's word
// and a sandbox must not be able to force other sandboxes off a login. A
// forced move needs smithd's own reading or the agent's own stop at a
// limit. As a target the window counts as reported.
func (d *Daemon) rotationAccount(ctx context.Context, profileID string) rotation.Account {
	a := rotation.Account{ID: profileID}
	u := d.usageOf(ctx, profileID)
	if u == nil {
		return a
	}
	for _, w := range u.Windows {
		a.Windows = append(a.Windows, rotation.Window{Kind: w.Kind, Label: w.Label, Percent: min(max(w.Percent, 0), 100), ResetsAt: w.ResetsAt,
			Passive: w.Source == store.UsageFromStatusline, SandboxID: w.SandboxID, At: w.At})
	}
	return a
}

func (d *Daemon) usageOf(ctx context.Context, profileID string) *store.ClaudeUsage {
	u, err := d.store.GetClaudeUsage(ctx, profileID)
	if err != nil {
		return nil
	}
	return u
}

// rotationCandidate gathers an agent on a login when rotation may act on
// it now: its sandbox belongs to the project and rotates, its Claude agent
// runs, no recent failure holds it back, and it is between turns.
func (d *Daemon) rotationCandidate(ctx context.Context, pr *store.ProjectRotation, e *store.AgentExecution, now time.Time) (rotationCandidate, bool) {
	if e.Phase != sandbox.ExecActive || e.StartedAt == nil {
		return rotationCandidate{}, false
	}
	sb, err := d.store.GetSandbox(ctx, e.SandboxID)
	if err != nil || sb.ProjectID != pr.ProjectID {
		return rotationCandidate{}, false
	}
	b, err := d.store.GetAgentBinding(ctx, sb.ID)
	if err != nil || b.Adapter != rotationAgent || b.ObservedAgentState != string(sandbox.AgentRunning) {
		return rotationCandidate{}, false
	}
	state, err := d.store.GetSandboxRotation(ctx, sb.ID)
	if err != nil || state != nil && state.HaltedAt != nil || !rotationOn(pr, state) {
		return rotationCandidate{}, false
	}
	if state != nil && state.FailedAt != nil && now.Sub(*state.FailedAt) < moveFailBackoff {
		return rotationCandidate{}, false
	}
	// Between turns: the last event of this agent, newer than its launch,
	// ends a turn. After a daemon restart nothing is known until the agent
	// reports again.
	act, ok := d.activity.get(sb.ID)
	if !ok || act.at.Before(*e.StartedAt) || act.event != hookStop && act.event != hookStopFailure {
		return rotationCandidate{}, false
	}
	c := rotationCandidate{name: sb.Name, state: state, sb: rotation.Sandbox{ID: sb.ID, Current: e.ProfileID}}
	if lim, err := d.store.GetSandboxLimit(ctx, sb.ID); err == nil && lim.ProfileID == e.ProfileID && !lim.LimitedAt.Before(*e.StartedAt) {
		// The hook handler records the event and the limit at one moment:
		// only that StopFailure is this limit's.
		if act.event != hookStopFailure || !act.at.Equal(lim.LimitedAt) {
			return rotationCandidate{}, false
		}
		c.limit, c.interrupted = lim, true
		c.conversation = act.conversation
		c.continues = !act.limitedAt.Before(*e.StartedAt) &&
			(act.conversation == "" || d.service == nil || d.service.NextConversation(b) == act.conversation)
		if state != nil && state.MovedAt != nil && now.Sub(*state.MovedAt) < limitMoveGap {
			return rotationCandidate{}, false
		}
	}
	c.sb.Model = d.agentModel(ctx, sb, now)
	if state != nil && state.ToProfile != "" && state.MovedAt != nil {
		c.sb.Last = &rotation.Departure{From: state.FromProfile, To: state.ToProfile, At: *state.MovedAt, Trigger: state.Trigger,
			LeftHeadroom: state.LeftHeadroom, LeftRecovery: state.LeftRecovery}
	}
	return c, true
}

// rotationOn reports whether a sandbox rotates: its own setting, else the
// project's.
func rotationOn(pr *store.ProjectRotation, state *store.SandboxRotation) bool {
	if state != nil {
		switch state.Setting {
		case store.RotationOn:
			return true
		case store.RotationOff:
			return false
		}
	}
	return pr.Enabled
}

// agentModel is the model the agent works on: what its telemetry last
// reported, else the model it was started with.
func (d *Daemon) agentModel(ctx context.Context, sb *store.Sandbox, now time.Time) string {
	if m, err := d.store.LatestAgentModel(ctx, sb.ID, now.Add(-modelLookback)); err == nil && m != "" {
		return m
	}
	var pol struct {
		Model string `json:"model"`
	}
	if json.Unmarshal(sb.Policy, &pol) == nil {
		return pol.Model
	}
	return ""
}

// actOnRotation carries out one decision.
func (d *Daemon) actOnRotation(ctx context.Context, pr *store.ProjectRotation, c rotationCandidate, dec rotation.Decision, alias map[string]string, now time.Time) {
	prompt := ""
	if c.continues && pr.AutoContinue {
		if c.state != nil && c.state.Continues >= continueLimit {
			d.updateRotation(ctx, c.sb.ID, now, func(s *store.SandboxRotation) { s.HaltedAt = &now })
			d.logger.Warn("rotation stopped for the sandbox: the turns it continued hit the limit again", "sandbox", c.name,
				"continues", c.state.Continues, "code", auth.CodeQuotaOrRateLimit)
			return
		}
		prompt = continuePrompt
	}
	switch {
	case dec.To != "":
		d.moveAgent(ctx, c, dec.To, dec, prompt, alias, now)
	case c.recovered && prompt != "":
		// The login has room again and no other is a better place:
		// continue where the agent is.
		d.moveAgent(ctx, c, c.sb.Current, dec, prompt, alias, now)
	case dec.WaitUntil != nil:
		if c.state == nil || c.state.WaitingUntil == nil || !c.state.WaitingUntil.Equal(*dec.WaitUntil) || c.state.WaitingFor != dec.WaitFor {
			d.updateRotation(ctx, c.sb.ID, now, func(s *store.SandboxRotation) { s.WaitingUntil, s.WaitingFor = dec.WaitUntil, dec.WaitFor })
			d.logger.Info("every account of the project is at its limit; waiting", "sandbox", c.name, "until", dec.WaitUntil.Format(time.RFC3339),
				"account", alias[dec.WaitFor])
		}
	case c.state != nil && c.state.WaitingUntil != nil:
		d.updateRotation(ctx, c.sb.ID, now, func(s *store.SandboxRotation) { s.WaitingUntil, s.WaitingFor = nil, "" })
	}
}

// moveAgent restarts the agent on a login of the pool, or on its own to
// continue there. A move that stopped the agent and could not start it on
// the target starts it again on the login it had; either way the failure
// is recorded and the sandbox left alone for a while.
func (d *Daemon) moveAgent(ctx context.Context, c rotationCandidate, to string, dec rotation.Decision, prompt string, alias map[string]string, now time.Time) {
	err := d.withMoveTimeout(ctx, func(ctx context.Context, oc sandbox.OpContext) error {
		_, err := d.switcher().AgentSwitch(ctx, oc, c.name, sandbox.SwitchOptions{Profile: alias[to], ContinuePrompt: prompt, ContinueConversation: c.conversation, ByRotation: true})
		return err
	})
	if err != nil {
		msg := ops.Coerce(err).Message
		d.logger.Warn("rotation could not move the agent", "sandbox", c.name, "to", alias[to], "error", msg)
		if ops.CodeOf(err) == auth.CodeSwitchFailed {
			rerr := d.withMoveTimeout(ctx, func(ctx context.Context, oc sandbox.OpContext) error {
				_, err := d.switcher().AgentResume(ctx, oc, c.name, sandbox.StartOptions{AuthProfile: alias[c.sb.Current], ByRotation: true})
				return err
			})
			if rerr != nil {
				msg += "; the agent could not be started again on " + alias[c.sb.Current] + ": " + ops.Coerce(rerr).Message
				d.logger.Warn("rotation could not start the agent again", "sandbox", c.name, "profile", alias[c.sb.Current], "error", ops.Coerce(rerr).Message)
			}
		}
		d.updateRotation(ctx, c.sb.ID, now, func(s *store.SandboxRotation) { s.LastError, s.FailedAt = msg, &now })
		return
	}
	if c.limit != nil {
		_ = d.store.DeleteSandboxLimit(ctx, c.sb.ID)
	}
	d.updateRotation(ctx, c.sb.ID, now, func(s *store.SandboxRotation) {
		if to != c.sb.Current {
			s.FromProfile, s.ToProfile, s.MovedAt, s.Trigger = c.sb.Current, to, &now, dec.Trigger
			s.LeftHeadroom, s.LeftRecovery = dec.Left.LeftHeadroom, dec.Left.LeftRecovery
		}
		if prompt != "" {
			s.Continues++
		}
		s.WaitingUntil, s.WaitingFor, s.LastError, s.FailedAt = nil, "", "", nil
	})
	d.logger.Info("rotation moved the agent", "sandbox", c.name, "from", alias[c.sb.Current], "to", alias[to], "trigger", dec.Trigger,
		"continued", prompt != "")
}

// withMoveTimeout runs one sandbox operation of rotation within its own
// time budget.
func (d *Daemon) withMoveTimeout(ctx context.Context, op func(context.Context, sandbox.OpContext) error) error {
	// A move that stopped the old agent must start the new one even while
	// smithd is stopping, or the sandbox is left without an agent; Run
	// waits for the loop (loops) before the store closes.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), moveTimeout)
	defer cancel()
	return op(ctx, sandbox.OpContext{Principal: rotationPrincipal, Deadline: time.Now().Add(moveTimeout)})
}

// updateRotation changes a sandbox's rotation state as it is now: a move
// takes a while, and the operator's setting or a turn that ended may have
// changed it in the meantime.
func (d *Daemon) updateRotation(ctx context.Context, sandboxID string, now time.Time, change func(*store.SandboxRotation)) {
	state, err := d.store.GetSandboxRotation(ctx, sandboxID)
	if err != nil {
		d.logger.Warn("cannot read the rotation of a sandbox", "sandbox", sandboxID, "error", err.Error())
		return
	}
	if state == nil {
		state = &store.SandboxRotation{SandboxID: sandboxID}
	}
	change(state)
	state.UpdatedAt = now
	if err := d.store.PutSandboxRotation(ctx, state); err != nil {
		d.logger.Warn("cannot record the rotation of a sandbox", "sandbox", sandboxID, "error", err.Error())
	}
}

// turnEnded clears what a turn that ended normally settles: the run of
// automatic continues and a halt.
func (d *Daemon) turnEnded(ctx context.Context, sandboxID string, now time.Time) {
	state, err := d.store.GetSandboxRotation(ctx, sandboxID)
	if err != nil || state == nil || state.Continues == 0 && state.HaltedAt == nil {
		return
	}
	d.updateRotation(ctx, sandboxID, now, func(s *store.SandboxRotation) { s.Continues, s.HaltedAt = 0, nil })
}

// seenSince reports whether smithd saw any window of a login's usage after
// a moment.
func seenSince(u *store.ClaudeUsage, t time.Time) bool {
	if u == nil {
		return false
	}
	for _, w := range u.Windows {
		// Only smithd's own reading says the login recovered; a sandbox's
		// statusline is its word about itself.
		if w.Source != store.UsageFromStatusline && w.At.After(t) {
			return true
		}
	}
	return false
}
