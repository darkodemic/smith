package services

import (
	"context"
	"os"
	"strings"

	"github.com/darkodemic/smith/internal/client"
	"github.com/darkodemic/smith/internal/controlapi"
	"github.com/darkodemic/smith/internal/gitident"
	"github.com/darkodemic/smith/internal/ops"
)

// ActionCreate is the kind of the Progress events of a create.
const ActionCreate = "create"

// CreateInput is a sandbox to create, as the form holds it. What it leaves
// empty comes from the project's defaults, then from the configuration.
type CreateInput struct {
	// ID is chosen by the window; the Progress events of this create carry
	// it.
	ID string `json:"id"`
	// Name may be empty when Project is set: the daemon then names the
	// sandbox <project>-<n>.
	Name    string `json:"name"`
	Project string `json:"project"`
	// Agent is claude, codex or fake; empty takes the project's default.
	Agent string `json:"agent"`
	Model string `json:"model"`
	// Task is handed to the agent as the first prompt of its conversation.
	Task string `json:"task"`
	// GitName and GitEmail are whom the sandbox's commits name when no
	// forge profile sets an identity (ADR-0021 D6). Both empty means none:
	// the agent then asks. The form shows them, prefilled from GitIdentity,
	// so nothing is sent that the person did not see.
	GitName  string `json:"gitName"`
	GitEmail string `json:"gitEmail"`
	// Start starts the sandbox right after it was created.
	Start bool `json:"start"`
}

// GitIdentityView is the person's own git identity as the form proposes it
// for a new sandbox.
type GitIdentityView struct {
	Name  string `json:"name"`
	Email string `json:"email"`
	// Source is the configuration file the email comes from, empty when
	// git named none or there is no identity.
	Source string `json:"source"`
}

// GitIdentity returns the person's git identity as git resolves it in
// their home directory, for the create form to propose. It is the global
// identity: a rule that sets another one for a particular folder
// (includeIf) does not apply outside that folder, where `smith create`
// run in it would pick it up. The form says so and lets the person change
// the proposal.
func (a *Actions) GitIdentity() GitIdentityView {
	home, err := os.UserHomeDir()
	if err != nil {
		return GitIdentityView{}
	}
	ctx, cancel := context.WithTimeout(context.Background(), callTimeout)
	defer cancel()
	id, file := client.HostGitIdentity(ctx, a.git, home)
	if id == nil {
		return GitIdentityView{}
	}
	out := GitIdentityView{Name: id.Name, Email: id.Email, Source: file}
	clean(&out)
	return out
}

// Create creates a sandbox and, when asked, starts it. Its steps arrive as
// Progress events with the input's ID.
//
// It creates from a project's repositories, or an empty workspace. A
// sandbox from a folder of this device is made with `smith up`, which
// carries the transfer and its checks.
func (a *Actions) Create(in CreateInput) (ActionResult, error) {
	req := client.NewSandbox{Name: strings.TrimSpace(in.Name), Project: strings.TrimSpace(in.Project), Adapter: strings.TrimSpace(in.Agent),
		Model: strings.TrimSpace(in.Model), Task: in.Task}
	if err := req.Check(); err != nil {
		return ActionResult{}, fail(err)
	}
	identity, err := gitident.New(in.GitName, in.GitEmail)
	if err != nil {
		return ActionResult{}, fail(err)
	}
	req.GitIdentity = identity
	// The name the progress of this create is shown under until the daemon
	// has named the sandbox.
	label := req.Name
	if label == "" {
		label = "a sandbox of " + req.Project
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*client.LifecycleTimeout+callTimeout)
	defer cancel()
	remote, s, err := a.core.openNamed(ctx)
	if err != nil {
		return ActionResult{}, fail(err)
	}
	defer s.Close()
	rep := &eventReporter{emit: a.core.opts.Emit, req: ActionRequest{ID: in.ID, Kind: ActionCreate, Sandbox: label}}
	res := ActionResult{Kind: ActionCreate, Sandbox: label, Notes: []string{}}

	d, err := client.CreateSandbox(ctx, s, rep, req, false, client.LifecycleHooks{})
	if err != nil {
		return ActionResult{}, fail(err)
	}
	// From here on the sandbox exists under the name the daemon gave it:
	// the fleet shows it, the progress carries its name, and it is claimed,
	// so that no other action reaches it while its start runs.
	name := d.Sandbox.Name
	res.Sandbox, res.Message = name, rep.lastEnd()
	rep.rename(name)
	if identity != nil {
		res.Notes = append(res.Notes, "commits fall back to "+identity.Name+" <"+identity.Email+">")
	} else {
		res.Notes = append(res.Notes, "no fallback git identity: the agent asks before its first commit")
	}
	if in.Start {
		// Claimed before the fleet is read again, so that the row never
		// shows up with its actions on offer while the start is to come.
		if !a.claim(name) {
			a.core.Wake()
			return ActionResult{}, fail(ops.New(ops.CategoryConflict, name+" was created; another action on it is already running, so it was not started here"))
		}
		defer a.release(name)
		a.core.Wake()
		started, err := client.RunLifecycle(ctx, s, rep, controlapi.MethodSandboxStart, name, controlapi.StartParams{Name: name}, client.LifecycleHooks{})
		if err != nil {
			// The sandbox exists and did not start: the refusal says so, or
			// the person looks for a sandbox that "failed to be created".
			a.core.Wake()
			e := ops.Coerce(err)
			return ActionResult{}, fail(ops.New(e.Category, name+" was created and did not start: "+e.Message).WithRemediation(e.Remediation))
		}
		a.core.Wake()
		res.Message = rep.lastEnd()
		d = started
	} else {
		a.core.Wake()
	}
	// Which hosts sign, after the start because only the started runtime
	// shows whether a key arrived; without a start, that the key waits for
	// it.
	res.Notes = append(res.Notes, signingNotes(d, true)...)
	res.Notes = append(res.Notes, rep.takeNotes()...)
	if in.Start && a.sync != nil && syncsMachines(controlapi.MethodSandboxStart) {
		sctx, cancel := context.WithTimeout(context.Background(), syncTimeout)
		res.Notes = append(res.Notes, a.sync(sctx, s, remote)...)
		cancel()
	}
	clean(&res)
	return res, nil
}
