package services

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"golang.org/x/crypto/ssh"

	"github.com/darkodemic/smith/internal/client"
	"github.com/darkodemic/smith/internal/config"
	"github.com/darkodemic/smith/internal/controlapi"
	"github.com/darkodemic/smith/internal/gitforge"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/remote"
)

// with opens a session of its own for one call of a configuration screen
// and closes it afterwards. Every change gets a fresh session, so its
// idempotency key is its own.
func with[T any](c *Core, fn func(ctx context.Context, s *client.Session) (T, error)) (T, error) {
	var zero T
	ctx, cancel := context.WithTimeout(context.Background(), callTimeout)
	defer cancel()
	s, err := c.open(ctx)
	if err != nil {
		return zero, fail(err)
	}
	defer s.Close()
	out, err := fn(ctx, s)
	if err != nil {
		return zero, fail(err)
	}
	clean(&out)
	return out, nil
}

// withTimeout is with for a call that takes longer than a read: one that
// waits on a third party between its calls to the daemon.
func withTimeout[T any](c *Core, limit time.Duration, fn func(ctx context.Context, s *client.Session) (T, error)) (T, error) {
	var zero T
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()
	s, err := c.open(ctx)
	if err != nil {
		return zero, fail(err)
	}
	defer s.Close()
	out, err := fn(ctx, s)
	if err != nil {
		return zero, fail(err)
	}
	clean(&out)
	return out, nil
}

// done is with for a change that returns nothing.
func done(c *Core, fn func(ctx context.Context, s *client.Session) error) error {
	_, err := with(c, func(ctx context.Context, s *client.Session) (struct{}, error) {
		return struct{}{}, fn(ctx, s)
	})
	return err
}

// confirmed is a change that the person confirms in a native dialog first
// (ADR-0041 D6). The daemon is settled before the question: the question
// names it, and the answer applies to that daemon even when the remote in
// effect changes while the dialog is open. It returns false when the
// person declined.
func confirmed(c *Core, confirm Confirmer, question func(where string) Confirmation, fn func(ctx context.Context, s *client.Session) error) (bool, error) {
	return confirmedAfter(c, confirm, func(_ context.Context, _ *client.Session, where string) (Confirmation, error) {
		return question(where), nil
	}, fn)
}

// confirmedAfter is confirmed for a question that has to read from the
// daemon first: what a key reaches decides what its revoke means.
func confirmedAfter(c *Core, confirm Confirmer, question func(ctx context.Context, s *client.Session, where string) (Confirmation, error), fn func(ctx context.Context, s *client.Session) error) (bool, error) {
	return confirmedWithin(c, confirm, callTimeout, question, fn)
}

// confirmedWithin is confirmedAfter for a call that takes longer than a
// read: limit is the time the call after the answer gets.
func confirmedWithin(c *Core, confirm Confirmer, limit time.Duration, question func(ctx context.Context, s *client.Session, where string) (Confirmation, error), fn func(ctx context.Context, s *client.Session) error) (bool, error) {
	octx, cancel := context.WithTimeout(context.Background(), callTimeout)
	defer cancel()
	name, s, err := c.openNamed(octx)
	if err != nil {
		return false, fail(err)
	}
	defer s.Close()
	// A daemon that does not answer is found out before the person is
	// asked, not after they answered: opening a remote only starts ssh.
	if _, err := client.Ping(octx, s); err != nil {
		return false, fail(err)
	}
	q, err := question(octx, s, whereOf(name))
	if err != nil {
		return false, fail(err)
	}
	// The connection is not held across the question, where it would die
	// at the daemon's idle limit. The session keeps its target: the call
	// after the answer dials the same daemon again.
	s.Release()
	ok, err := ask(confirm, q)
	if err != nil || !ok {
		return false, fail(err)
	}
	// The call has its own time; the question does not eat into it.
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()
	if err := fn(ctx, s); err != nil {
		return false, fail(err)
	}
	return true, nil
}

// Projects is what the Projects screen calls.
type Projects struct {
	core    *Core
	confirm Confirmer
	// beforeRotationWrite runs between the read of a project whose
	// rotation is on and the change of how it rotates; a test of what
	// that change carries sets it.
	beforeRotationWrite func()
	// beforeAskedWrite runs between the read after the answer to a
	// question about defaults or rotation and the change; a test of the
	// daemon's own check of what the question was about sets it.
	beforeAskedWrite func()
	// grants is held from the read a change of a project's grants is
	// decided on to the change itself, when nothing is asked in between,
	// and from the read after an answer to the change it allows. Neither
	// call carries an expectation the daemon checks, so two of them from
	// this application must not interleave: a revoke that asked nothing
	// because it saw one grant would otherwise land after a grant whose
	// question said that the default stays.
	grants sync.Mutex
	// afterGrantRead runs between the read after an answer and the grant,
	// afterRevokeRead between the read a revoke is decided on and the
	// revoke; a test of what another call can do then sets them.
	afterGrantRead  func()
	afterRevokeRead func()
	// afterApplyRead runs between the read after an approval's answer and
	// the approval.
	afterApplyRead func()
}

// NewProjects returns the Projects service over core; confirm asks the
// person in a native dialog before a git-forge profile is granted.
func NewProjects(core *Core, confirm Confirmer) *Projects {
	return &Projects{core: core, confirm: confirm}
}

func projectView(p *client.Project) ProjectView {
	v := ProjectView{
		Name: p.Name, TrustDomain: p.TrustDomain, RequiresWorkflows: p.RequiresWorkflows, Sandboxes: p.Sandboxes, UpdatedAt: p.UpdatedAt,
		Defaults: ProjectDefaultsRow{Agent: p.Defaults.Agent, Model: p.Defaults.Model, Setup: p.Defaults.Setup, Profile: p.Defaults.Profile,
			Terminal: p.Defaults.Terminal, Egress: p.Defaults.Egress, MemoryMax: p.Defaults.MemoryMax},
		Grants: []ProjectGrantRow{}, Repos: []ProjectRepoRow{},
		Rotation: p.Rotation != nil && p.Rotation.Enabled, RotationPool: append([]string{}, p.RotationPool...), Notes: append([]string{}, p.Notes...),
	}
	if r := p.Rotation; r != nil {
		v.AutoContinue, v.Strategy = r.AutoContinue, r.Strategy
	}
	if rc := p.RepoConfig; rc != nil {
		v.RepoConfig = &RepoConfigView{Setup: rc.Setup, Agents: make([]RepoAgentRow, 0, len(rc.Agents))}
		for agent, a := range rc.Agents {
			v.RepoConfig.Agents = append(v.RepoConfig.Agents, RepoAgentRow{Agent: agent, Profile: a.AuthProfile, Narrowed: a.AllowedAuthProfiles != nil,
				Allowed: append([]string{}, a.AllowedAuthProfiles...), Switch: append([]string{}, a.SwitchCandidates...)})
		}
		sort.Slice(v.RepoConfig.Agents, func(i, j int) bool { return v.RepoConfig.Agents[i].Agent < v.RepoConfig.Agents[j].Agent })
	}
	for _, g := range p.Grants {
		v.Grants = append(v.Grants, ProjectGrantRow{Agent: g.Agent, Profile: g.ProfileAlias, Default: g.Default, Enabled: g.Enabled, Stale: g.Stale})
	}
	for _, r := range p.Repos {
		v.Repos = append(v.Repos, ProjectRepoRow{Name: r.Name, URL: r.URL, Ref: r.Ref, Primary: r.Primary})
	}
	return v
}

func (p *Projects) change(fn func(ctx context.Context, s *client.Session) (*client.Project, error)) (ProjectView, error) {
	return with(p.core, func(ctx context.Context, s *client.Session) (ProjectView, error) {
		out, err := fn(ctx, s)
		if err != nil {
			return ProjectView{}, err
		}
		return projectView(out), nil
	})
}

// List returns the registered projects, by name.
func (p *Projects) List() ([]ProjectView, error) {
	return with(p.core, func(ctx context.Context, s *client.Session) ([]ProjectView, error) {
		list, err := client.ListProjects(ctx, s)
		if err != nil {
			return nil, err
		}
		out := make([]ProjectView, 0, len(list))
		for i := range list {
			out = append(out, projectView(&list[i]))
		}
		sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
		return out, nil
	})
}

// Add registers a project.
func (p *Projects) Add(name string) (ProjectView, error) {
	return p.change(func(ctx context.Context, s *client.Session) (*client.Project, error) {
		return client.AddProject(ctx, s, controlapi.ProjectAddParams{Name: name})
	})
}

// SetDefaults changes the defaults of a project that the person changed in
// the form, and nothing else: a filled field is set, an emptied one
// removed, and a default the form did not touch stays as the daemon has it,
// also when it changed there since the form was opened.
func (p *Projects) SetDefaults(in ProjectDefaultsInput) (ProjectView, error) {
	params := controlapi.ProjectSetParams{Name: in.Project}
	targets := map[string]**string{"agent": &params.Agent, "model": &params.Model, "setup": &params.Setup, "profile": &params.Profile,
		"terminal": &params.Terminal, "egress": &params.Egress}
	seen := map[string]bool{}
	for _, c := range in.Changes {
		target, text := targets[c.Field]
		if (!text && c.Field != DefaultMemoryMax) || seen[c.Field] {
			return ProjectView{}, fail(ops.New(ops.CategoryInvalidInput, "the change names "+c.Field+", which is not a default of a project or is named twice"))
		}
		seen[c.Field] = true
		value := strings.TrimSpace(c.Value)
		switch {
		case value == "":
			params.Unset = append(params.Unset, c.Field)
		case text:
			*target = &value
		default:
			n, err := config.ParseByteSize(value)
			if err != nil {
				return ProjectView{}, fail(ops.Wrap(ops.CategoryInvalidInput, err, "the memory limit is not a size: "+err.Error()).
					WithRemediation("write it as in the configuration, for example 8GiB or 1536MiB"))
			}
			bytes := int64(n)
			params.MemoryMax = &bytes
		}
	}
	if len(in.Changes) == 0 {
		return ProjectView{}, fail(ops.New(ops.CategoryInvalidInput, "nothing was changed"))
	}
	for _, v := range []*string{params.Agent, params.Model, params.Setup, params.Profile, params.Terminal, params.Egress} {
		// What the window names goes into a question only once it is a
		// word: the daemon refuses anything else, and nothing of the
		// window's own sentences reaches a dialog.
		if v != nil && !defaultWord.MatchString(*v) {
			return ProjectView{}, fail(ops.Newf(ops.CategoryInvalidInput, "%q is not a value of a project's default", *v))
		}
	}
	setup := ""
	if params.Setup != nil {
		setup = *params.Setup
	}
	public := params.Egress != nil && strings.EqualFold(*params.Egress, "public")
	clearsEgress := slices.Contains(params.Unset, "egress")
	if setup == "" && !public && !clearsEgress {
		// Under the hold of defaults: an approval's question names the
		// project's own default setup.
		p.core.defaults.Lock()
		defer p.core.defaults.Unlock()
		return p.change(func(ctx context.Context, s *client.Session) (*client.Project, error) {
			return client.SetProject(ctx, s, params)
		})
	}
	return p.setAskedDefaults(in.Project, params, setup, public, clearsEgress)
}

// defaultWord is what a text default of a project can be: one word of
// printing characters.
var defaultWord = regexp.MustCompile(`^[^\s\p{C}]{1,200}$`)

// setAskedDefaults changes defaults of a project that widen what its new
// sandboxes get, after a confirmation in a native dialog: a default setup
// gives them what the setup brings, its MCP servers and their OAuth grants
// among it; public egress lets them connect beyond the allowlist; and a
// cleared egress lets them follow the workstation's default, which its
// configuration can make public (operator's decision, 30 November 2026).
// The question carries every change of the call. After the answer the
// project and the setup are read again, and the change is refused when
// either is not what the question said. A declined change returns the
// project as it is, with a note.
func (p *Projects) setAskedDefaults(project string, params controlapi.ProjectSetParams, setup string, public, clearsEgress bool) (ProjectView, error) {
	var asked setupReach
	var before *client.Project
	var out *client.Project
	ok, err := confirmedAfter(p.core, p.confirm, func(ctx context.Context, s *client.Session, where string) (Confirmation, error) {
		cur, err := client.ShowProject(ctx, s, project)
		if err != nil {
			return Confirmation{}, err
		}
		before = cur
		q := Confirmation{Title: "Change the defaults of " + cur.Name + "?", Accept: "Change the defaults"}
		q.Message = "On " + where + ":"
		if setup != "" {
			r, err := readSetupReach(ctx, s, setup)
			if err != nil {
				return Confirmation{}, err
			}
			asked = r
			q.Message += " new sandboxes of " + cur.Name + " get the agent setup " + setup + " when their request names none, before any setup its approved repository configuration or the workstation's default setup names (the project's own default setup now: " + orNone(cur.Defaults.Setup) + "). " + r.words() + laterPublish(setup)
		}
		if public {
			q.Message += " New sandboxes of " + cur.Name + " get public egress (now " + egressNow(cur.Defaults.Egress) + "): their connections out are not held to the allowlist, on the ports the workstation's configuration opens for public egress. Where that configuration does not allow public egress, creating them is refused."
		}
		if clearsEgress {
			q.Message += " New sandboxes of " + cur.Name + " follow the workstation's default egress (the project's own now: " + egressNow(cur.Defaults.Egress) + "), which is public where the workstation's configuration makes it so (sandbox_defaults.egress: public): their connections out are then not held to the allowlist."
		}
		if others := otherDefaults(params, setup != "", public || clearsEgress); others != "" {
			q.Message += " The same change sets " + others + "."
		}
		q.Message += " Sandboxes that exist keep what they have."
		return q, nil
	}, func(ctx context.Context, s *client.Session) error {
		p.core.defaults.Lock()
		defer p.core.defaults.Unlock()
		now, err := client.ShowProject(ctx, s, project)
		if err != nil {
			return err
		}
		if now.ID != before.ID || now.Defaults.Setup != before.Defaults.Setup || now.Defaults.Egress != before.Defaults.Egress {
			return ops.Newf(ops.CategoryConflict, "the defaults of %s changed while the question was open; nothing was changed", before.Name).
				WithRemediation("look at the project again and repeat the change")
		}
		if setup != "" {
			if err := sameSetup(ctx, s, asked); err != nil {
				return err
			}
		}
		if p.beforeAskedWrite != nil {
			p.beforeAskedWrite()
		}
		// The daemon checks again that the project is as the question
		// read it, in the change itself.
		out, err = client.SetProjectAt(ctx, s, before, params)
		return err
	})
	if err != nil {
		return ProjectView{}, err
	}
	if !ok {
		v, err := with(p.core, func(ctx context.Context, s *client.Session) (ProjectView, error) {
			cur, err := client.ShowProject(ctx, s, project)
			if err != nil {
				return ProjectView{}, err
			}
			return projectView(cur), nil
		})
		if err != nil {
			return ProjectView{}, err
		}
		v.Notes = append(v.Notes, "the defaults were not changed")
		return v, nil
	}
	v := projectView(out)
	clean(&v)
	return v, nil
}

// orNone is a value of a question, or "none" for an empty one.
func orNone(s string) string {
	if s == "" {
		return "none"
	}
	return s
}

// egressNow names a project's default egress for a question; a project
// without one follows the workstation's configuration.
func egressNow(s string) string {
	if s == "" {
		return "the workstation's default"
	}
	return s
}

// otherDefaults names the changes of a call beside the ones its question
// is about, so that the question says everything the call does.
func otherDefaults(params controlapi.ProjectSetParams, setupAsked, egressAsked bool) string {
	var parts []string
	set := func(field string, v *string, asked bool) {
		if v != nil && !asked {
			parts = append(parts, "the default "+field+" to "+*v)
		}
	}
	set("agent", params.Agent, false)
	set("model", params.Model, false)
	set("setup", params.Setup, setupAsked)
	set("sandbox profile", params.Profile, false)
	set("terminal", params.Terminal, false)
	set("egress", params.Egress, egressAsked)
	if params.MemoryMax != nil {
		parts = append(parts, fmt.Sprintf("the memory limit to %d bytes", *params.MemoryMax))
	}
	for _, f := range params.Unset {
		if f == "egress" && egressAsked {
			continue
		}
		parts = append(parts, "no default "+f)
	}
	return strings.Join(parts, ", ")
}

// AddRepo adds a repository to a project.
func (p *Projects) AddRepo(in ProjectRepoInput) (ProjectView, error) {
	return p.change(func(ctx context.Context, s *client.Session) (*client.Project, error) {
		return client.AddProjectRepo(ctx, s, in.Project, controlapi.ProjectRepo{Name: in.Name, URL: in.URL, Ref: in.Ref, Primary: in.Primary})
	})
}

// RemoveRepo removes a repository from a project. Sandboxes that already
// cloned it keep their clone.
func (p *Projects) RemoveRepo(project, repo string) (ProjectView, error) {
	return p.change(func(ctx context.Context, s *client.Session) (*client.Project, error) {
		return client.RemoveProjectRepo(ctx, s, project, repo)
	})
}

// Allow grants an auth profile to a project.
//
// An agent profile is granted for the agent the window names. A git-forge
// profile is granted to a sandbox as a whole, under client.GrantAny, and
// the daemon stages its token into the project's running sandboxes at
// once. That widens access right away, so the person confirms it in a
// native dialog that says so and names what the token reaches (ADR-0041
// D6). A declined grant returns the project as it is, with a note.
//
// Which of the two a call is must not depend on anything the window can
// time. The daemon infers the agent when none is named, and for a
// git-forge profile it infers "the whole sandbox": a grant without an
// agent, sent on because the profile was not a git-forge profile a moment
// ago, would stage a token nobody was asked about. So the unconfirmed path
// sends a named agent, with which the daemon refuses a git-forge profile,
// and only for a profile this call saw; and the confirmed path sends
// client.GrantAny, with which the daemon refuses everything else.
func (p *Projects) Allow(project, agent, profile string, makeDefault bool) (ProjectView, error) {
	agent = strings.TrimSpace(agent)
	octx, cancel := context.WithTimeout(context.Background(), callTimeout)
	defer cancel()
	name, s, err := p.core.openNamed(octx)
	if err != nil {
		return ProjectView{}, fail(err)
	}
	defer s.Close()
	list, err := client.ListProfiles(octx, s)
	if err != nil {
		return ProjectView{}, fail(err)
	}
	var prof *client.AuthProfile
	for i := range list {
		if list[i].Alias == profile {
			prof = &list[i]
		}
	}
	if prof == nil {
		return ProjectView{}, fail(ops.Newf(ops.CategoryNotFound, "auth profile %s is not registered", profile))
	}
	if prof.Type != client.TypeGitForge {
		switch agent {
		case "":
			return ProjectView{}, fail(ops.New(ops.CategoryInvalidInput, "a grant names the agent it is for"))
		case client.GrantAny:
			return ProjectView{}, fail(ops.Newf(ops.CategoryInvalidInput, "%s is not a git-forge profile; only those are granted to a sandbox as a whole", profile))
		}
		return p.allowAgent(octx, s, name, project, agent, prof, makeDefault)
	}
	current, err := client.ShowProject(octx, s, project)
	if err != nil {
		return ProjectView{}, fail(err)
	}
	if other := forgeGrantOnHost(current, prof, list); other != "" {
		return ProjectView{}, fail(ops.Newf(ops.CategoryConflict, "the project %s already has the git-forge profile %s for %s; a sandbox takes one token per host, and with two its sandboxes would no longer start", project, other, prof.GitForge.Host).
			WithRemediation("revoke " + other + " from the project first"))
	}
	// The connection is not held across the question (see confirmedAfter).
	s.Release()
	q := forgeGrantQuestion(whereOf(name), project, prof)
	ok, err := ask(p.confirm, q)
	if err != nil {
		return ProjectView{}, fail(err)
	}
	if !ok {
		v := projectView(current)
		v.Notes = []string{profile + " was not granted: the confirmation was declined"}
		clean(&v)
		return v, nil
	}
	p.grants.Lock()
	defer p.grants.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), callTimeout)
	defer cancel()
	// The profile is read again: an alias given to another profile, a new
	// token or another forge under the question is not what was asked
	// about. The daemon checks the project and the profile's id once more.
	now, err := client.InspectProfile(ctx, s, profile)
	if err != nil {
		return ProjectView{}, fail(err)
	}
	if now.ID != prof.ID || !now.UpdatedAt.Equal(prof.UpdatedAt) || forgeGrantQuestion(whereOf(name), project, now).Message != q.Message {
		return ProjectView{}, fail(ops.Newf(ops.CategoryConflict, "the profile %s changed while the question was open; nothing was granted", profile).
			WithRemediation("look at the profile again and repeat the grant"))
	}
	out, err := client.AllowProjectAuthAt(ctx, s, client.GrantExpectOf(current, prof), project, client.GrantAny, profile, false)
	if err != nil {
		return ProjectView{}, fail(err)
	}
	v := projectView(out)
	clean(&v)
	return v, nil
}

// agentGrants names the profiles a project is granted for an agent, sorted,
// with the default marked: what a grant's question was asked against.
func agentGrants(project *client.Project, agent string) string {
	var out []string
	for _, g := range project.Grants {
		if g.Agent != agent {
			continue
		}
		name := g.ProfileAlias
		if g.Default {
			name += "*"
		}
		out = append(out, name)
	}
	sort.Strings(out)
	return strings.Join(out, ",")
}

// allowAgent grants an agent profile to a project, after a confirmation in
// a native dialog. A grant lets the sandboxes of the project run their
// agent under the account or key of the profile; and when the profile is,
// or becomes, the project's default for the agent, every sandbox of the
// project that follows the default runs under it from its agent's next
// start, with its conversation going to that account. The daemon makes
// the only grant of an agent its default whatever the call says, so the
// question says which it will be from the grants as they are, and the
// grant is refused when they changed while the question was open.
func (p *Projects) allowAgent(ctx context.Context, s *client.Session, remote, project, agent string, prof *client.AuthProfile, makeDefault bool) (ProjectView, error) {
	current, err := client.ShowProject(ctx, s, project)
	if err != nil {
		return ProjectView{}, fail(err)
	}
	before := agentGrants(current, agent)
	// The daemon's rule (project.Service.Allow): a grant that is the
	// default stays it, one that is asked to be becomes it, and so does
	// the only grant of an agent, whether it is new or was there.
	others, isDefault := 0, false
	for _, g := range current.Grants {
		switch {
		case g.Agent != agent:
		case g.ProfileAlias == prof.Alias:
			isDefault = g.Default
		default:
			others++
		}
	}
	becomes := func(project *client.Project) bool {
		others, isDefault := 0, false
		for _, g := range project.Grants {
			switch {
			case g.Agent != agent:
			case g.ProfileAlias == prof.Alias:
				isDefault = g.Default
			default:
				others++
			}
		}
		return makeDefault || isDefault || others == 0
	}
	becomesDefault := makeDefault || isDefault || others == 0
	q := grantQuestion(whereOf(remote), current, agent, prof, becomesDefault)
	s.Release()
	ok, err := ask(p.confirm, q)
	if err != nil {
		return ProjectView{}, fail(err)
	}
	if !ok {
		v := projectView(current)
		v.Notes = []string{prof.Alias + " was not granted: the confirmation was declined"}
		clean(&v)
		return v, nil
	}
	// The time of the call starts once the hold is had.
	p.grants.Lock()
	defer p.grants.Unlock()
	actx, cancel := context.WithTimeout(context.Background(), callTimeout)
	defer cancel()
	now, err := client.ShowProject(actx, s, project)
	if err != nil {
		return ProjectView{}, fail(err)
	}
	if now.ID != current.ID || agentGrants(now, agent) != before || repoDigest(now) != repoDigest(current) {
		return ProjectView{}, fail(ops.Newf(ops.CategoryConflict, "the grants of %s for %s changed while the question was open; nothing was granted", current.Name, agent).
			WithRemediation("look at the project again and repeat the grant"))
	}
	// The question is worked out again from what the daemon has now: the
	// profile (an alias given to another, a new key, a route) and the
	// project's rotation decide what it said.
	again, err := client.InspectProfile(actx, s, prof.Alias)
	if err != nil {
		return ProjectView{}, fail(err)
	}
	if again.ID != prof.ID || !again.UpdatedAt.Equal(prof.UpdatedAt) || grantQuestion(whereOf(remote), now, agent, again, becomes(now)).Message != q.Message {
		return ProjectView{}, fail(ops.Newf(ops.CategoryConflict, "what the grant of %s to %s would do changed while the question was open; nothing was granted", prof.Alias, current.Name).
			WithRemediation("look at the project again and repeat the grant"))
	}
	if p.afterGrantRead != nil {
		p.afterGrantRead()
	}
	// The daemon checks it as well, against the read the question was
	// asked on: a change from outside this application in the last moment
	// is refused there.
	out, err := client.AllowProjectAuthAt(actx, s, client.GrantExpectOf(current, prof), project, agent, prof.Alias, makeDefault)
	if err != nil {
		return ProjectView{}, fail(err)
	}
	v := projectView(out)
	clean(&v)
	return v, nil
}

// grantQuestion words the question of a grant of an agent profile, from
// what the daemon will do with the project's default.
func grantQuestion(where string, project *client.Project, agent string, prof *client.AuthProfile, becomesDefault bool) Confirmation {
	q := Confirmation{
		Title:   "Grant " + prof.Alias + " to " + project.Name + " for " + agent + "?",
		Message: "On " + where + ": the sandboxes of " + project.Name + " may run " + agent + " under " + profileWords(prof, agent) + ".",
		Accept:  "Grant the profile",
	}
	// Without a default of the project, a sandbox takes the default the
	// approved repository configuration names; only where it names none,
	// the global default (auth.Resolver: the repository's is a hard
	// candidate and the global one is never reached after it). Either only
	// when the project grants it and the configuration's list of allowed
	// profiles, where it has one, takes it: a grant of that profile is then
	// what its sandboxes run under, default or not.
	hasDefault := false
	for _, g := range project.Grants {
		hasDefault = hasDefault || (g.Agent == agent && g.Default)
	}
	var repo client.ProjectRepoAgent
	if project.RepoConfig != nil {
		repo = project.RepoConfig.Agents[agent]
	}
	// No list allows every granted profile; an empty one allows none.
	allowed := repo.AllowedAuthProfiles == nil || slices.Contains(repo.AllowedAuthProfiles, prof.Alias)
	follows := ""
	switch {
	case hasDefault || becomesDefault || !allowed:
	case repo.AuthProfile == prof.Alias:
		follows = "the default the approved repository configuration of the project names for " + agent
	case repo.AuthProfile == "" && slices.Contains(prof.Default, agent):
		follows = "the global default for " + agent
	}
	switch {
	case becomesDefault:
		q.Message += " It is the project's default for " + agent + " then: every sandbox of the project that has no profile of its own (" + sandboxWords(project.Sandboxes) +
			" in the project now) runs under it from the next start of its agent, and its conversation goes to that account from then on."
	case follows != "":
		q.Message += " The project has no default for " + agent + ", and this profile is " + follows + ": with the grant, every sandbox of the project that has no profile of its own (" +
			sandboxWords(project.Sandboxes) + " in the project now) runs under it from the next start of its agent, and its conversation goes to that account from then on."
	case rotates(project, prof):
		q.Message += " The project's default for " + agent + " stays as it is. Account rotation is on in this project and this login takes part in it: a sandbox is moved to it when its own login is at a usage limit, and otherwise when it is switched to it."
	default:
		q.Message += " The project's default for " + agent + " stays as it is; a sandbox gets this profile when it is switched to it."
	}
	// A sandbox stays bound to a profile it was switched or rotated to when
	// the grant goes: with the grant back, it runs under the profile again.
	if n := prof.BoundSandboxes; n > 0 && !becomesDefault {
		q.Message += fmt.Sprintf(" %s, of this project or others, %s bound to %s already (by an earlier start, switch or rotation); those of this project run under it again from the next start of their agent.",
			sandboxWords(n), countOf(n, "is", "are"), prof.Alias)
	}
	return q
}

// agentProtocols is the route protocol each agent of a known kind speaks
// (auth.ProtocolForAgent).
var agentProtocols = map[string]string{"claude": client.ProtocolAnthropicMessages, "codex": client.ProtocolOpenAIResponses}

// profileWords names a profile with what a conversation of an agent under
// it goes to: its kind, the account of a login, and the address of the
// gateway route that agent uses. An agent of no known protocol is served
// by a profile's only route (auth.routeForAgent), and a profile with no
// route for the agent cannot serve it, which is said. With no agent named,
// every route is named with what it serves.
func profileWords(prof *client.AuthProfile, agent string) string {
	what := prof.Alias + " (" + prof.Kind
	if l := prof.Login; l != nil && l.Email != "" {
		what += ", " + l.Email
	}
	var routes []*client.AuthRoute
	for _, r := range prof.Routes {
		if r != nil && r.BaseURL != "" {
			routes = append(routes, r)
		}
	}
	serves := func(r *client.AuthRoute) string {
		for a, protocol := range agentProtocols {
			if protocol == r.Protocol {
				return a
			}
		}
		return "the protocol " + r.Protocol
	}
	switch protocol, known := agentProtocols[agent]; {
	case len(routes) == 0:
	case agent == "":
		for _, r := range routes {
			what += ", for " + serves(r) + " through " + r.BaseURL
		}
	case !known && len(routes) == 1:
		what += ", through " + routes[0].BaseURL
	case !known:
		what += ", with no route " + agent + " can use"
	default:
		found := false
		for _, r := range routes {
			if r.Protocol == protocol {
				what += ", through " + r.BaseURL
				found = true
			}
		}
		if !found {
			what += ", with no route for " + agent + ": it cannot serve " + agent
		}
	}
	return what + ")"
}

// rotates reports whether account rotation of a project can move a
// sandbox to a profile: the project's rotation is on, and the profile is a
// login that was not taken out of rotation.
func rotates(project *client.Project, prof *client.AuthProfile) bool {
	if project.Rotation == nil || !project.Rotation.Enabled || prof.Login == nil {
		return false
	}
	return prof.Rotation == nil || *prof.Rotation
}

// forgeGrantOnHost names another git-forge profile the project already has
// for the host of prof, or nothing. The daemon's credential helper answers
// by host and refuses to stage two tokens for one, which stops every
// sandbox of the project from starting; the grant is refused here instead.
func forgeGrantOnHost(project *client.Project, prof *client.AuthProfile, profiles []client.AuthProfile) string {
	if prof.GitForge == nil {
		return ""
	}
	hosts := map[string]string{}
	for i := range profiles {
		if g := profiles[i].GitForge; g != nil {
			hosts[profiles[i].Alias] = g.Host
		}
	}
	for _, g := range project.Grants {
		if g.Agent == client.GrantAny && g.ProfileAlias != prof.Alias && hosts[g.ProfileAlias] == prof.GitForge.Host {
			return g.ProfileAlias
		}
	}
	return ""
}

// Revoke takes a granted auth profile away from a project.
//
// Taking a grant away asks nothing, with one exception: the grant that is
// the project's default for its agent, while the project has others for
// that agent. The daemon then makes the one that is left the default, or
// with several left the project has none, and either way the sandboxes
// that followed the default run under another account from the next start
// of their agent. That is asked about natively, with the profile that
// takes over, and the grants are read again after the answer. A declined
// revoke returns the project as it is, with a note.
func (p *Projects) Revoke(project, agent, profile string) (ProjectView, error) {
	agent, profile = strings.TrimSpace(agent), strings.TrimSpace(profile)
	// The agent is named, as in a grant: left to the daemon to infer, a
	// revoke would take the default away, or the grants of every agent a
	// profile serves, without this call having seen which.
	if agent == "" {
		return ProjectView{}, fail(ops.New(ops.CategoryInvalidInput, "a revoke names the agent the grant is for"))
	}
	octx, cancel := context.WithTimeout(context.Background(), callTimeout)
	defer cancel()
	remote, s, err := p.core.openNamed(octx)
	if err != nil {
		return ProjectView{}, fail(err)
	}
	defer s.Close()
	// moves reads the grants and says whether the revoke moves the
	// project's default: the grant is the default and others are left.
	moves := func(ctx context.Context) (current *client.Project, rest []string, moved bool, err error) {
		if current, err = client.ShowProject(ctx, s, project); err != nil {
			return nil, nil, false, err
		}
		wasDefault := false
		for _, g := range current.Grants {
			switch {
			case g.Agent != agent:
			case g.ProfileAlias == profile:
				wasDefault = g.Default
			default:
				rest = append(rest, g.ProfileAlias)
			}
		}
		return current, rest, wasDefault && agent != client.GrantAny && len(rest) > 0, nil
	}
	// revoke is refused by the daemon when the project is no longer at the
	// policy revision of current, the read the revoke was decided on, or
	// the alias names another profile than the grant did then.
	revoke := func(ctx context.Context, current *client.Project) (ProjectView, error) {
		if p.afterRevokeRead != nil {
			p.afterRevokeRead()
		}
		expect := client.GrantExpect{Revision: current.PolicyRevision}
		for _, g := range current.Grants {
			if g.Agent == agent && g.ProfileAlias == profile {
				expect.ProfileID = g.ProfileID
			}
		}
		out, err := client.RevokeProjectAuthAt(ctx, s, expect, project, agent, profile)
		if err != nil {
			return ProjectView{}, fail(err)
		}
		v := projectView(out)
		clean(&v)
		return v, nil
	}
	p.grants.Lock()
	current, rest, moved, err := moves(octx)
	if err != nil {
		p.grants.Unlock()
		return ProjectView{}, fail(err)
	}
	if !moved {
		// Decided and done under one hold: no grant of this application
		// gets between the read and the revoke.
		defer p.grants.Unlock()
		return revoke(octx, current)
	}
	p.grants.Unlock()
	before := agentGrants(current, agent)
	// question words the revoke from a read of the grants; next is the id
	// and the time of the profile that takes over, read with it.
	question := func(ctx context.Context, current *client.Project, rest []string) (q Confirmation, next string) {
		q = Confirmation{
			Title:   "Revoke " + profile + " from " + current.Name + "?",
			Message: "On " + whereOf(remote) + ": " + profile + " is the default of " + current.Name + " for " + agent + ". ",
			Accept:  "Revoke the profile",
		}
		follow := "every sandbox of the project that has no profile of its own (" + sandboxWords(current.Sandboxes) + " in the project now)"
		if len(rest) == 1 {
			words := rest[0]
			// The profile that takes over is named with its account; a
			// profile that cannot be read is named alone.
			if prof, err := client.InspectProfile(ctx, s, rest[0]); err == nil {
				words, next = profileWords(prof, agent), prof.ID+" "+prof.UpdatedAt.String()
			}
			q.Message += "With it revoked, " + words + " is the only grant left and becomes the default: " + follow +
				" runs under it from the next start of its agent, and its conversation goes to that account from then on."
		} else {
			sort.Strings(rest)
			q.Message += "With it revoked the project has no default for " + agent + " (" + listed(rest) + " stay granted): " + follow +
				" takes the default of an approved repository configuration or the global default from the next start of its agent, when the project grants that one, and does not start its agent otherwise."
		}
		return q, next
	}
	q, next := question(octx, current, rest)
	s.Release()
	ok, err := ask(p.confirm, q)
	if err != nil {
		return ProjectView{}, fail(err)
	}
	if !ok {
		v := projectView(current)
		v.Notes = []string{profile + " was not revoked: the confirmation was declined"}
		clean(&v)
		return v, nil
	}
	p.grants.Lock()
	defer p.grants.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), callTimeout)
	defer cancel()
	now, restNow, _, err := moves(ctx)
	if err != nil {
		return ProjectView{}, fail(err)
	}
	if now.ID != current.ID || agentGrants(now, agent) != before {
		return ProjectView{}, fail(ops.Newf(ops.CategoryConflict, "the grants of %s for %s changed while the question was open; nothing was revoked", current.Name, agent).
			WithRemediation("look at the project again and repeat the revoke"))
	}
	// The question is worked out again: the profile that takes over may be
	// another one under the same alias now, or have another key.
	if again, nextNow := question(ctx, now, restNow); again.Message != q.Message || nextNow != next {
		return ProjectView{}, fail(ops.Newf(ops.CategoryConflict, "what the revoke of %s from %s would do changed while the question was open; nothing was revoked", profile, current.Name).
			WithRemediation("look at the project again and repeat the revoke"))
	}
	return revoke(ctx, current)
}

// Profiles is what the Auth profiles screen calls. A credential goes in
// through the calls that store one (Add, AddForge, ReplaceSecret,
// RenewForge) or is made on this device by a login command and handed to
// the daemon (LoginFinish); no method returns one.
type Profiles struct {
	core    *Core
	confirm Confirmer
	// forge is the forge API a git-forge profile is checked against, and
	// browse opens the forge's token page; tests replace both.
	forge  client.ForgeAPI
	browse Opener
	plans  forgePlans
	// beforeRouteWrite runs between the read and the write of a route's
	// save; a test puts there what could happen to the profile meanwhile.
	beforeRouteWrite func()
	// beforeLoginStore runs once a finished login was handed over to be
	// stored, before the daemon is called; a test of what a cancel at that
	// moment does sets it.
	beforeLoginStore func()
	// logins holds the subscription login that runs; look finds the
	// agent's own command on this device, and tests replace it.
	logins logins
	look   func(string) (string, error)
	// beforeAdd runs between the read after an add's answer and the
	// store; a test of what another call can do then sets it.
	beforeAdd func()
}

// NewProfiles returns the Profiles service over core; confirm asks the
// person in a native dialog before a profile is removed, and browse opens
// the token page of a forge in the person's browser.
func NewProfiles(core *Core, confirm Confirmer, browse Opener) *Profiles {
	return &Profiles{core: core, confirm: confirm, forge: gitforge.HTTPVerifier{}, browse: browse, look: lookPath}
}

func profileView(p *client.AuthProfile) ProfileView {
	v := ProfileView{
		Alias: p.Alias, Kind: p.Kind, Type: p.Type, AccountLabel: p.AccountLabel, Identity: p.IdentityStatus, Enabled: p.Enabled,
		CredentialAvailable: p.SecretAvailable, Routes: []ProfileRoute{}, Agents: append([]string{}, p.Agents...),
		DefaultFor: append([]string{}, p.Default...), Grants: p.Grants, BoundSandboxes: p.BoundSandboxes, LoginState: p.LoginState,
		CreatedAt: p.CreatedAt, UpdatedAt: p.UpdatedAt, Notes: append([]string{}, p.Notes...),
	}
	for _, r := range p.Routes {
		if r == nil {
			continue
		}
		route := ProfileRoute{Protocol: r.Protocol, BaseURL: r.BaseURL, Upstream: r.UpstreamDeclared, Models: []ModelChoice{}, DisableBetas: r.DisableExperimentalBetas}
		for role, model := range r.Models {
			route.Models = append(route.Models, ModelChoice{Role: role, Model: model})
		}
		sort.Slice(route.Models, func(i, j int) bool { return route.Models[i].Role < route.Models[j].Role })
		v.Routes = append(v.Routes, route)
	}
	if l := p.Login; l != nil {
		v.Account, v.Organization, v.Subscription, v.LoginProblem = l.Email, l.OrganizationName, l.SubscriptionType, l.RefreshError
	}
	v.Forge = forgeView(p.GitForge, time.Now())
	v.StoredAs = p.Credential
	if p.Rotation != nil {
		v.RotationKnown, v.Rotation = true, *p.Rotation
	}
	return v
}

// Kinds lists the kinds of profile this application registers. A git-forge
// profile is registered through ForgePlan and AddForge, not through Add:
// its token does not exist yet when its form is filled in. A login of a
// subscription is made through LoginStart and LoginFinish: its kind here
// carries LoginKindPrefix, because it is no kind Add takes.
func (p *Profiles) Kinds() []ProfileKind {
	return []ProfileKind{
		{Kind: client.KindClaudeSubscription, Label: "Claude subscription (setup token)", Roles: []string{}},
		{Kind: client.KindAnthropicGateway, Label: "Gateway for Claude Code (Anthropic Messages)", Roles: client.GatewayRoles(client.KindAnthropicGateway)},
		{Kind: client.KindOpenAIGateway, Label: "Gateway for Codex (OpenAI Responses)", Roles: client.GatewayRoles(client.KindOpenAIGateway)},
		{Kind: client.TypeGitForge, Label: "Git forge token (GitHub, GitLab, self-hosted)", Roles: []string{}},
		{Kind: LoginKindPrefix + LoginClaude, Label: "Claude subscription (sign in with the browser)", Roles: []string{}},
		{Kind: LoginKindPrefix + LoginCodex, Label: "ChatGPT subscription for Codex (sign in with the browser)", Roles: []string{}},
	}
}

// List returns the auth profiles, by alias.
func (p *Profiles) List() ([]ProfileView, error) {
	return with(p.core, func(ctx context.Context, s *client.Session) ([]ProfileView, error) {
		list, err := client.ListProfiles(ctx, s)
		if err != nil {
			return nil, err
		}
		out := make([]ProfileView, 0, len(list))
		for i := range list {
			out = append(out, profileView(&list[i]))
		}
		sort.Slice(out, func(i, j int) bool { return out[i].Alias < out[j].Alias })
		return out, nil
	})
}

// GatewayModels asks a gateway which models a key may use, so that the
// form can offer them for the roles. The key is passed on and not kept.
//
// The daemon sends the key to the address the window names, as the form
// says. That makes this call a way to send any text to any address, so the
// address is checked first, and the first time a host is named in this run
// of the application the person is asked about it in a native dialog.
func (p *Profiles) GatewayModels(baseURL, secret string) ([]string, error) {
	address, host, err := gatewayAddress(baseURL)
	if err != nil {
		return nil, fail(err)
	}
	if err := p.agreedHost("gateway\x00"+host, Confirmation{
		Title:   "Ask the gateway at " + host + " for its models?",
		Message: "The key you typed is sent to " + address + " from the workstation, once, to ask which models it may use. Agree only if that is the gateway the key belongs to.",
		Accept:  "Ask " + host,
	}, host); err != nil {
		return nil, withoutSecret(fail(err), secret)
	}
	out, err := with(p.core, func(ctx context.Context, s *client.Session) ([]string, error) {
		models, err := client.GatewayModels(ctx, s, address, secret)
		if models == nil {
			models = []string{}
		}
		return models, err
	})
	if err != nil {
		return nil, withoutSecret(err, secret)
	}
	return out, nil
}

// followsDefault says, by the daemon's rule (auth.Resolver), which
// sandboxes run under the global default of an agent: those without a
// profile of their own whose project has no default for the agent and
// grants the profile that is the global default. A project that does not
// grant it never runs under it.
func followsDefault(agent string) string {
	return "A sandbox runs " + agent + " under the global default when it has no profile of its own and its project has no default for " + agent +
		" but grants that profile; its conversation then goes to that account or address, from the next start of its agent."
}

// agentOfKind is the agent a profile of a kind serves, as far as the kind
// alone says it (auth.AgentsForType and the protocol of a gateway's route);
// empty for a kind this application does not know.
func agentOfKind(kind string) string {
	switch kind {
	case client.KindClaudeSubscription, client.KindAnthropicGateway:
		return "claude"
	case client.KindOpenAIGateway:
		return "codex"
	}
	return ""
}

// Add registers a profile with its credential and returns its metadata.
//
// Every new profile is confirmed in a native dialog first. It can become
// the global default of its agent, asked for with SetDefault or by the
// daemon's own rule, which makes the first profile of an agent its
// default; every sandbox that follows the global default then runs under
// the new credential, through the address the form named. Whether the
// agent has a default is the daemon's to say when it stores the profile:
// a default that is cleared between this call's read and the store (which
// asks nothing) would make the profile the default unasked, so the
// question is asked for every add and says the rule. A declined add
// stores nothing and returns a view without an alias, with a note.
func (p *Profiles) Add(in NewProfileInput) (ProfileView, error) {
	if in.Kind == client.TypeGitForge {
		return ProfileView{}, fail(ops.New(ops.CategoryInvalidInput, "a git-forge profile is stored with its own form, which checks the token against the forge first"))
	}
	// What the window supplies goes into the question, so it is checked
	// before anybody is asked, and refused, not tidied: a kind the form
	// offers, an alias by the daemon's rule, and for a gateway an address
	// that is a plain one.
	agent := agentOfKind(in.Kind)
	alias := strings.TrimSpace(in.Alias)
	base := strings.TrimSpace(in.BaseURL)
	switch {
	case agent == "":
		return ProfileView{}, fail(ops.New(ops.CategoryInvalidInput, "this form adds a setup token of a Claude subscription or the key of a gateway").
			WithRemediation("a login is added with the sign-in, a git-forge token with its own form"))
	case !client.ValidProfileAlias(alias):
		return ProfileView{}, fail(ops.New(ops.CategoryInvalidInput, "profile alias must be lowercase letters, digits and '-', up to 48 characters"))
	case in.Kind == client.KindClaudeSubscription && base != "":
		return ProfileView{}, fail(ops.New(ops.CategoryInvalidInput, "a subscription has no gateway address"))
	case in.Kind != client.KindClaudeSubscription && !plainAddress(base):
		return ProfileView{}, fail(ops.New(ops.CategoryInvalidInput, "the address of a gateway is http or https, a host, and a plain path: no blanks, no user, no query").
			WithRemediation("for example https://llm.example.com/v1"))
	}
	if err := p.loginHolds(alias); err != nil {
		return ProfileView{}, fail(err)
	}
	models := map[string]string{}
	for _, m := range in.Models {
		if m.Model != "" {
			models[m.Role] = m.Model
		}
	}
	if len(models) == 0 {
		models = nil
	}
	octx, cancel := context.WithTimeout(context.Background(), callTimeout)
	defer cancel()
	remote, s, err := p.core.openNamed(octx)
	if err != nil {
		return ProfileView{}, withoutSecret(fail(err), in.Secret)
	}
	defer s.Close()
	// defaultOf reads which profile is the default of the agent now.
	defaultOf := func(ctx context.Context) (string, error) {
		list, err := client.ListProfiles(ctx, s)
		if err != nil {
			return "", err
		}
		for i := range list {
			if slices.Contains(list[i].Default, agent) {
				return list[i].Alias, nil
			}
		}
		return "", nil
	}
	current, err := defaultOf(octx)
	if err != nil {
		return ProfileView{}, withoutSecret(fail(err), in.Secret)
	}
	what := in.Kind
	if base != "" {
		what += ", through " + base
	}
	q := Confirmation{Title: "Add " + alias + " as the default for " + agent + "?", Accept: "Add as the default"}
	q.Message = "On " + whereOf(remote) + ": the new auth profile " + alias + " (" + what + ") "
	switch {
	case in.SetDefault && current != "":
		q.Message += "takes the place of " + current + " as the default for " + agent + ". "
	case in.SetDefault:
		q.Message += "becomes the default for " + agent + ". "
	case current == "":
		q.Message += "becomes the default for " + agent + ", which has none: the daemon makes the first profile of an agent its default. "
	default:
		q.Title, q.Accept = "Add the auth profile "+alias+"?", "Add the profile"
		q.Message += "is stored. The default for " + agent + " is " + current + " and stays it. "
	}
	q.Message += followsDefault(agent)
	s.Release()
	ok, err := ask(p.confirm, q)
	if err != nil {
		return ProfileView{}, fail(err)
	}
	if !ok {
		v := ProfileView{Notes: []string{alias + " was not added: the confirmation was declined"}}
		clean(&v)
		return v, nil
	}
	// The default the question named is read again, and the profile is
	// stored under the hold every change of a default takes: whether the
	// daemon makes the new profile the default depends on it. The time of
	// the call starts once the hold is had.
	p.core.defaults.Lock()
	defer p.core.defaults.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), callTimeout)
	defer cancel()
	now, err := defaultOf(ctx)
	if err != nil {
		return ProfileView{}, withoutSecret(fail(err), in.Secret)
	}
	if now != current {
		return ProfileView{}, fail(ops.Newf(ops.CategoryConflict, "the default for %s changed while the question was open; nothing was added", agent).
			WithRemediation("look at the profiles again and repeat the add"))
	}
	if p.beforeAdd != nil {
		p.beforeAdd()
	}
	out, err := client.AddProfile(ctx, s, client.NewProfile{Alias: alias, Kind: in.Kind, AccountLabel: in.AccountLabel,
		BaseURL: base, Models: models, Secret: in.Secret, SetDefault: in.SetDefault,
		Upstream: in.Upstream, DisableExperimentalBetas: in.DisableBetas})
	if err != nil {
		return ProfileView{}, withoutSecret(fail(err), in.Secret)
	}
	v := profileView(out)
	clean(&v)
	return v, nil
}

// plainAddress reports whether the address of a gateway is one a question
// shows as it is: http or https, a host, a path of plain characters, and
// nothing else.
func plainAddress(address string) bool {
	// The text decides: it leaves no room for a user, a query, a fragment
	// or anything that is not a letter of an address. It also has to be
	// an address a program reads as one.
	u, err := url.Parse(address)
	return plainURL.MatchString(address) && err == nil && u.Host != ""
}

// plainURL is the text of a plain address: the host by the letters of a
// host name and a port, the path by letters, digits and . _ ~ - /.
var plainURL = regexp.MustCompile(`^https?://[A-Za-z0-9.-]+(:[0-9]{1,5})?(/[A-Za-z0-9._~/-]*)?$`)

// SetEnabled enables or disables a profile. It returns false when the
// person declined.
//
// Enabling a git-forge profile that projects still have a grant for is the
// grant taking effect again: the daemon stages the token into their
// running sandboxes at once. That is asked about natively, like the grant
// itself. So is enabling an agent profile that a grant, a binding or a
// default still refers to: the sandboxes behind those run under it again.
// Disabling goes without a question: it takes access away.
func (p *Profiles) SetEnabled(alias string, enabled bool) (bool, error) {
	if !enabled {
		return true, done(p.core, func(ctx context.Context, s *client.Session) error {
			p.core.defaults.Lock()
			defer p.core.defaults.Unlock()
			return client.SetProfileEnabled(ctx, s, alias, false)
		})
	}
	octx, cancel := context.WithTimeout(context.Background(), callTimeout)
	defer cancel()
	name, s, err := p.core.openNamed(octx)
	if err != nil {
		return false, fail(err)
	}
	defer s.Close()
	prof, err := client.InspectProfile(octx, s, alias)
	if err != nil {
		return false, fail(err)
	}
	ctx := octx
	if prof.Type != client.TypeGitForge && (prof.Grants > 0 || prof.BoundSandboxes > 0 || len(prof.Default) > 0) {
		// An agent profile that is referenced takes effect again where it
		// is: the sandboxes that run under it through a grant, a binding
		// or a default do so again from the next start of their agent.
		var refs []string
		if prof.Grants > 0 {
			refs = append(refs, fmt.Sprintf("granted to %d %s", prof.Grants, countOf(prof.Grants, "project", "projects")))
		}
		if prof.BoundSandboxes > 0 {
			refs = append(refs, "bound to "+sandboxWords(prof.BoundSandboxes))
		}
		if len(prof.Default) > 0 {
			refs = append(refs, "the global default for "+strings.Join(prof.Default, " and "))
		}
		s.Release()
		ok, err := ask(p.confirm, enableQuestion(whereOf(name), alias, prof, refs))
		if err != nil || !ok {
			return false, fail(err)
		}
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(context.Background(), callTimeout)
		defer cancel()
		now, err := client.InspectProfile(ctx, s, alias)
		if err != nil {
			return false, fail(err)
		}
		if now.ID != prof.ID {
			return false, fail(ops.New(ops.CategoryConflict, alias+" is no longer the profile this question was asked about").
				WithRemediation("look at the profiles again and repeat the change"))
		}
	}
	if prof.Type == client.TypeGitForge && prof.Grants > 0 {
		s.Release()
		ok, err := ask(p.confirm, Confirmation{
			Title: "Enable the git-forge profile " + alias + "?",
			Message: fmt.Sprintf("On %s: %s is still granted to %d %s. Its token is staged into their running sandboxes at once, where everything that runs can use it for git and gh.",
				whereOf(name), alias, prof.Grants, countOf(prof.Grants, "project", "projects")),
			Accept: "Enable the profile",
		})
		if err != nil || !ok {
			return false, fail(err)
		}
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(context.Background(), callTimeout)
		defer cancel()
	}
	if err := client.SetProfileEnabled(ctx, s, alias, true); err != nil {
		return false, fail(err)
	}
	return true, nil
}

// enableQuestion words the question of enabling an agent profile that a
// grant, a binding or a default still refers to.
func enableQuestion(where, alias string, prof *client.AuthProfile, refs []string) Confirmation {
	rotationAgain := ""
	if prof.Login != nil && (prof.Rotation == nil || *prof.Rotation) {
		rotationAgain = " A project whose account rotation is on can move its sandboxes to this login again when theirs is at a usage limit."
	}
	return Confirmation{
		Title: "Enable the auth profile " + alias + "?",
		Message: "On " + where + ": " + profileWords(prof, "") + " is " + strings.Join(refs, ", ") +
			". The sandboxes that run under it through any of these do so again from the next start of their agent, and their conversations go to that account or address." + rotationAgain,
		Accept: "Enable the profile",
	}
}

func countOf(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

// SetDefault makes a profile the global default of an agent; an empty
// alias clears the default.
//
// It is confirmed in a native dialog: every sandbox that has no profile of
// its own and whose project grants none for the agent runs under the
// default from the next start of its agent, and its conversation goes to
// that account. It returns false when the person declined.
func (p *Profiles) SetDefault(agent, alias string) (bool, error) {
	agent, alias = strings.TrimSpace(agent), strings.TrimSpace(alias)
	if alias == "" {
		// Clearing the default takes a profile away and gives none.
		return true, done(p.core, func(ctx context.Context, s *client.Session) error {
			p.core.defaults.Lock()
			defer p.core.defaults.Unlock()
			return client.SetDefaultProfile(ctx, s, agent, "")
		})
	}
	var id string
	return confirmedAfter(p.core, p.confirm, func(ctx context.Context, s *client.Session, where string) (Confirmation, error) {
		prof, err := client.InspectProfile(ctx, s, alias)
		if err != nil {
			return Confirmation{}, err
		}
		id = prof.ID
		what := prof.Kind
		if l := prof.Login; l != nil && l.Email != "" {
			what += ", " + l.Email
		}
		return Confirmation{
			Title:   "Make " + prof.Alias + " the default for " + agent + "?",
			Message: "On " + where + ": " + prof.Alias + " (" + what + ") becomes the global default for " + agent + ". " + followsDefault(agent),
			Accept:  "Make it the default",
		}, nil
	}, func(ctx context.Context, s *client.Session) error {
		now, err := client.InspectProfile(ctx, s, alias)
		if err != nil {
			return err
		}
		if now.ID != id {
			return ops.New(ops.CategoryConflict, alias+" is no longer the profile this question was asked about").
				WithRemediation("look at the profiles again and repeat the change")
		}
		p.core.defaults.Lock()
		defer p.core.defaults.Unlock()
		return client.SetDefaultProfile(ctx, s, agent, alias)
	})
}

// Remove removes a profile and its credential after a confirmation in a
// native dialog (ADR-0041 D6). It returns false when the person declined.
// With force the profile goes although grants, sandboxes or a default
// still refer to it; without, the daemon refuses then and says what does.
func (p *Profiles) Remove(alias string, force bool) (bool, error) {
	if err := p.loginHolds(alias); err != nil {
		return false, fail(err)
	}
	return confirmed(p.core, p.confirm, func(where string) Confirmation {
		q := Confirmation{
			Title:   "Remove the auth profile " + alias + "?",
			Message: "On " + where + ": the profile and its stored credential are removed. The credential is not revoked at its issuer.",
			Accept:  "Remove the profile",
		}
		if force {
			q.Message += " Grants, sandboxes and defaults that still refer to it lose it."
		}
		return q
	}, func(ctx context.Context, s *client.Session) error {
		p.core.defaults.Lock()
		defer p.core.defaults.Unlock()
		return client.RemoveProfile(ctx, s, alias, force)
	})
}

// ask puts a question to the person in a native dialog. Without a way to
// ask, the action behind it is refused.
func ask(confirm Confirmer, q Confirmation) (bool, error) {
	if confirm == nil {
		return false, ops.New(ops.CategoryPrecondition, "this action needs a confirmation and the application cannot ask for one")
	}
	clean(&q)
	q.Title, q.Message, q.Accept = questionText(q.Title), questionText(q.Message), questionText(q.Accept)
	// A question that is cut is not whole, and one nobody reads to its end
	// is no question: what does not fit is refused, not shortened.
	if len(q.Title) > questionTitleMax || len(q.Message) > questionMax {
		return false, ops.New(ops.CategoryInvalidInput, "what this would ask about does not fit a question a person can read").
			WithRemediation("do it in smaller parts, or with the smith command in a terminal")
	}
	ctx, cancel := context.WithTimeout(context.Background(), confirmTimeout)
	defer cancel()
	return confirm(ctx, q)
}

// questionMax and questionTitleMax bound a question, in bytes.
const (
	questionMax      = 6000
	questionTitleMax = 300
)

// questionText makes a text of a question one run of printing characters.
// A question is this package's own sentence around names that come from a
// daemon, a sandbox or the window; none of them may bring a line of its
// own into it, which a line or paragraph separator (U+2028, U+2029) would
// in a dialog that breaks lines there, as a line break does.
func questionText(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsPrint(r) {
			return r
		}
		return ' '
	}, s)
}

// Setups is what the Agent setup screen calls.
type Setups struct {
	core    *Core
	confirm Confirmer
	// openers starts the `smith` command of the device for what a setup
	// needs from the device.
	openers *openers
	// beforeRemove runs between the second read of a removal and the
	// removal itself; a test of what the daemon is told then sets it.
	beforeRemove func()
}

// NewSetups returns the Setups service over core; confirm asks the person
// in a native dialog before the stored value of a secret is deleted.
func NewSetups(core *Core, confirm Confirmer) *Setups {
	return &Setups{core: core, confirm: confirm, openers: newOpeners(core.opts.ConfigPath)}
}

// List returns the published agent setups, by name.
func (st *Setups) List() ([]SetupView, error) {
	return with(st.core, func(ctx context.Context, s *client.Session) ([]SetupView, error) {
		list, err := client.ListSetups(ctx, s)
		if err != nil {
			return nil, err
		}
		out := make([]SetupView, 0, len(list))
		for _, v := range list {
			out = append(out, SetupView{Name: v.Name, Mode: v.Mode, Owner: v.Owner, Origin: v.Origin, Revision: v.Revision, Files: v.Files,
				Bytes: v.Bytes, Revisions: v.Revisions, Sandboxes: v.Sandboxes, Default: v.Default, UpdatedAt: v.UpdatedAt})
		}
		sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
		return out, nil
	})
}

// SetDefault makes a setup the one new sandboxes get when nothing else
// names one; an empty name clears the default. It returns false when the
// person declined.
//
// Making a setup the default gives every such new sandbox what the setup
// brings, its MCP servers and their OAuth grants among it, so it is
// confirmed in a native dialog that says so; what the setup gives is read
// again after the answer, and a setup that changed is not made the
// default. Clearing the default gives nothing and asks nothing.
func (st *Setups) SetDefault(name string) (bool, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		if err := done(st.core, func(ctx context.Context, s *client.Session) error { return client.SetDefaultSetup(ctx, s, "") }); err != nil {
			return false, err
		}
		return true, nil
	}
	var asked setupReach
	return confirmedAfter(st.core, st.confirm, func(ctx context.Context, s *client.Session, where string) (Confirmation, error) {
		r, err := readSetupReach(ctx, s, name)
		if err != nil {
			return Confirmation{}, err
		}
		asked = r
		return Confirmation{
			Title: "Make " + name + " the default agent setup?",
			Message: "On " + where + ": every new sandbox gets the setup " + name + " when neither its request, its project's defaults nor its project's approved repository configuration names one. " +
				r.words() + laterPublish(name) + " Sandboxes that exist keep the setup they have.",
			Accept: "Make it the default",
		}, nil
	}, func(ctx context.Context, s *client.Session) error {
		if err := sameSetup(ctx, s, asked); err != nil {
			return err
		}
		return client.SetDefaultSetup(ctx, s, name)
	})
}

// sameSetup refuses when what a setup gives is no longer what a question
// said: a publish or a new OAuth grant under the question changes it.
func sameSetup(ctx context.Context, s *client.Session, asked setupReach) error {
	now, err := readSetupReach(ctx, s, asked.name)
	if err != nil {
		return err
	}
	if !now.same(asked) {
		return ops.Newf(ops.CategoryConflict, "the setup %s changed while the question was open; nothing was changed", asked.name).
			WithRemediation("look at the setup again and repeat the change")
	}
	return nil
}

// Bind gives a sandbox a setup (NAME, or NAME@REV to pin the current
// revision); an empty setup gives it none. Its files apply at the sandbox's
// next start. It returns false when the person declined.
//
// Giving a setup is confirmed in a native dialog that names the sandbox as
// the daemon knows it and says what the setup gives its agent; after the
// answer the sandbox, its setup now and the setup are read again, and the
// binding is refused when any of them is not what the question was about.
// A pin is to the current revision only, whose content the question can
// show; an earlier one is pinned with the command. Taking a setup away
// gives nothing and asks nothing.
func (st *Setups) Bind(sandbox, setup string) (bool, error) {
	setup = strings.TrimSpace(setup)
	if setup == "" {
		if err := done(st.core, func(ctx context.Context, s *client.Session) error { return client.BindSetup(ctx, s, sandbox, "") }); err != nil {
			return false, err
		}
		return true, nil
	}
	name, pinned := splitSetupRef(setup)
	var asked setupReach
	var id, had string
	// has says which setup a sandbox has now, with its pin.
	has := func(d *client.SandboxDetails) string {
		if b := d.Setup; b != nil && b.Setup != "" {
			if b.Pinned != "" {
				return b.Setup + "@" + shortRevision(b.Pinned)
			}
			return b.Setup
		}
		return ""
	}
	return confirmedAfter(st.core, st.confirm, func(ctx context.Context, s *client.Session, where string) (Confirmation, error) {
		d, err := client.InspectSandbox(ctx, s, sandbox, false)
		if err != nil {
			return Confirmation{}, err
		}
		r, err := readSetupReach(ctx, s, name)
		if err != nil {
			return Confirmation{}, err
		}
		if pinned != "" && !strings.HasPrefix(r.revision, pinned) {
			return Confirmation{}, ops.Newf(ops.CategoryUnsupported, "the application pins a sandbox to the current revision of %s only, whose content it can show", name).
				WithRemediation("pin an earlier revision with `smith setup bind " + d.Sandbox.Name + " " + setup + "`")
		}
		asked, id, had = r, d.Sandbox.ID, has(d)
		msg := "On " + where + ": the agent of " + d.Sandbox.Name + " (" + d.Sandbox.ID + ") gets the setup " + name + ", whose files apply from the sandbox's next start. " +
			"It has " + orNoSetup(had) + " now. " + r.words()
		if pinned != "" {
			msg += " The sandbox stays on this revision when " + name + " is published again."
		} else {
			msg += laterPublish(name)
		}
		if strings.EqualFold(d.Sandbox.ObservedRuntimeState, "RUNNING") && len(r.grants) > 0 {
			msg += " The sandbox is running: its agent can use those OAuth grants through the workstation's MCP gateway at once, before its next start."
		}
		return Confirmation{Title: "Give " + d.Sandbox.Name + " the agent setup " + name + "?", Message: msg, Accept: "Give the setup"}, nil
	}, func(ctx context.Context, s *client.Session) error {
		d, err := client.InspectSandbox(ctx, s, sandbox, false)
		if err != nil {
			return err
		}
		if d.Sandbox.ID != id {
			return ops.New(ops.CategoryConflict, sandbox+" is no longer the sandbox this question was asked about").
				WithRemediation("look at the sandbox again and repeat the action")
		}
		if has(d) != had {
			return ops.Newf(ops.CategoryConflict, "the setup of %s changed while the question was open; nothing was changed", sandbox).
				WithRemediation("look at the sandbox again and repeat the binding")
		}
		if err := sameSetup(ctx, s, asked); err != nil {
			return err
		}
		return client.BindSetup(ctx, s, sandbox, setup)
	})
}

// orNoSetup names the setup a sandbox has for a question.
func orNoSetup(s string) string {
	if s == "" {
		return "no setup"
	}
	return "the setup " + s
}

// Secrets returns the secrets a setup names and whether each has a value.
func (st *Setups) Secrets(setup string) ([]SetupSecretRow, error) {
	return with(st.core, func(ctx context.Context, s *client.Session) ([]SetupSecretRow, error) {
		list, err := client.ListSetupSecrets(ctx, s, setup)
		if err != nil {
			return nil, err
		}
		out := make([]SetupSecretRow, 0, len(list))
		for _, v := range list {
			out = append(out, SetupSecretRow{Name: v.Name, Set: v.Set})
		}
		return out, nil
	})
}

// SetSecret stores the value of a setup's secret. The value is passed on
// and not kept; nothing returns it.
func (st *Setups) SetSecret(in SetupSecretInput) error {
	return done(st.core, func(ctx context.Context, s *client.Session) error {
		return client.SetSetupSecret(ctx, s, in.Setup, in.Name, in.Value)
	})
}

// RemoveSecret deletes the stored value of a setup's secret, after a
// confirmation in a native dialog: the value cannot be read back, so the
// person has to have it somewhere else to set it again. It returns false
// when the person declined.
func (st *Setups) RemoveSecret(setup, name string) (bool, error) {
	return confirmed(st.core, st.confirm, func(where string) Confirmation {
		return Confirmation{
			Title:   "Delete the value of " + name + "?",
			Message: "On " + where + ": the stored value of the secret " + name + " of the setup " + setup + " is deleted. Sandboxes with this setup start without it from their next start, and the value cannot be read back.",
			Accept:  "Delete the value",
		}
	}, func(ctx context.Context, s *client.Session) error {
		return client.RemoveSetupSecret(ctx, s, setup, name)
	})
}

// Access is what the Access screen calls.
type Access struct {
	core    *Core
	confirm Confirmer
}

// NewAccess returns the Access service over core; confirm asks the person
// in a native dialog before a key is revoked.
func NewAccess(core *Core, confirm Confirmer) *Access { return &Access{core: core, confirm: confirm} }

// The scopes of a device key as the window knows them. The daemon's words
// (store.ScopeAllSandboxes and the others; a test holds the mapping
// against them) are not passed through: a scope the window does not know
// must read as unknown, never as "reaches nothing".
const (
	ScopeAll       = "all"
	ScopeSandboxes = "sandboxes"
	ScopeOperator  = "operator"
	ScopeUnknown   = "unknown"
)

func scopeOf(daemon string) string {
	switch daemon {
	case "all-sandboxes":
		return ScopeAll
	case "sandboxes":
		return ScopeSandboxes
	case "remote-control":
		return ScopeOperator
	}
	return ScopeUnknown
}

func accessKeyRow(k controlapi.AccessKey) AccessKeyRow {
	return AccessKeyRow{Device: k.Device, KeyType: k.KeyType, Fingerprint: k.Fingerprint, Scope: scopeOf(k.Scope),
		Sandboxes: append([]string{}, k.Sandboxes...), Revoked: k.Revoked, CreatedAt: k.CreatedAt}
}

// Keys returns the device keys the daemon knows.
func (a *Access) Keys() ([]AccessKeyRow, error) {
	return with(a.core, func(ctx context.Context, s *client.Session) ([]AccessKeyRow, error) {
		keys, err := client.ListAccessKeys(ctx, s)
		if err != nil {
			return nil, err
		}
		out := make([]AccessKeyRow, 0, len(keys))
		for _, k := range keys {
			out = append(out, accessKeyRow(k))
		}
		return out, nil
	})
}

// Add registers a device's public key for SSH access to sandboxes, after
// a confirmation in a native dialog that names the key by its fingerprint
// and says what it will reach: a registered key is a way into sandboxes,
// and the person has to have seen which key that is. Like `smith access key
// add` it is a command of the workstation itself: over a remote the daemon
// refuses it, and this says so before anything is asked or sent.
func (a *Access) Add(in AccessKeyInput) (AccessKeyAdded, error) {
	if remote, _, err := client.ResolveRemote(""); err == nil && remote != "" {
		return AccessKeyAdded{}, fail(ops.New(ops.CategoryUnauthorized, "a device key is registered on the workstation itself, not over a remote").
			WithRemediation("run `smith access key add " + in.Device + " KEYFILE` on " + remote))
	}
	key, err := client.CheckPublicKey(in.PublicKey)
	if err != nil {
		return AccessKeyAdded{}, fail(err)
	}
	switch {
	case in.RemoteControl && (in.AllSandboxes || len(in.Sandboxes) > 0):
		return AccessKeyAdded{}, fail(ops.New(ops.CategoryInvalidInput, "an operator key reaches no sandbox; it goes with neither every sandbox nor a list of them"))
	case !in.RemoteControl && in.AllSandboxes == (len(in.Sandboxes) > 0):
		return AccessKeyAdded{}, fail(ops.New(ops.CategoryInvalidInput, "choose either every sandbox, the sandboxes the key reaches, or an operator key"))
	}
	parsed, _, _, _, err := ssh.ParseAuthorizedKey([]byte(key))
	if err != nil {
		return AccessKeyAdded{}, fail(ops.Wrap(ops.CategoryInvalidInput, err, "the public key cannot be read"))
	}
	reach := "every sandbox, also the ones created later"
	if !in.AllSandboxes {
		reach = "these sandboxes: " + strings.Join(in.Sandboxes, ", ")
	}
	var out AccessKeyAdded
	ok, err := confirmed(a.core, a.confirm, func(where string) Confirmation {
		if in.RemoteControl {
			// The widest thing this application registers: said in full.
			return Confirmation{
				Title: "Register an operator key for " + in.Device + "?",
				Message: "On " + where + ": the " + parsed.Type() + " key " + ssh.FingerprintSHA256(parsed) +
					" may run smith commands on this workstation from another device, with your rights. That is nearly everything smith can do here: create, start, stop and delete sandboxes; start agents in them with tasks of its own; download the whole content of any sandbox; publish agent setups and import images that then run in sandboxes; change projects, device keys and auth profiles, including the address a stored key is sent to. It is no SSH key into a sandbox, but treat it as your own login to this workstation. Compare the fingerprint with the one the device shows.",
				Accept: "Register the operator key",
			}
		}
		return Confirmation{
			Title:   "Register the key of " + in.Device + "?",
			Message: "On " + where + ": the " + parsed.Type() + " key " + ssh.FingerprintSHA256(parsed) + " gets SSH access to " + reach + ". Compare the fingerprint with the one the device shows.",
			Accept:  "Register the key",
		}
	}, func(ctx context.Context, s *client.Session) error {
		row, err := client.AddAccessKey(ctx, s, controlapi.AccessKeyAddParams{Device: in.Device, PublicKey: key, Sandboxes: in.Sandboxes, AllSandboxes: in.AllSandboxes, RemoteControl: in.RemoteControl})
		out.Key = accessKeyRow(row)
		return err
	})
	if err != nil || !ok {
		return AccessKeyAdded{Key: AccessKeyRow{Sandboxes: []string{}}}, err
	}
	out.Added = true
	clean(&out)
	return out, nil
}

// Revoke revokes a device's key after a confirmation in a native dialog
// (ADR-0041 D6). A revoked key opens no new connection. With disconnect the
// daemon also ends every connection that is open now to the sandboxes the
// key reached, those of other devices among them, because it cannot tell
// whose a connection is; without, as `smith access key revoke` does by
// default, open connections last until they end. The key is read from the
// daemon before the question, so that the dialog says what this key's
// revoke means: an operator key reaches no sandbox and loses the control
// channel instead.
func (a *Access) Revoke(device string, disconnect bool) (AccessKeyRevoked, error) {
	out := AccessKeyRevoked{Sandboxes: []string{}}
	ok, err := confirmedAfter(a.core, a.confirm, func(ctx context.Context, s *client.Session, where string) (Confirmation, error) {
		keys, err := client.ListAccessKeys(ctx, s)
		if err != nil {
			return Confirmation{}, err
		}
		for _, k := range keys {
			if k.Device == device && !k.Revoked {
				return revokeQuestion(where, device, scopeOf(k.Scope), disconnect)
			}
		}
		return Confirmation{}, ops.New(ops.CategoryNotFound, "no valid key of the device "+device+" is registered on "+where)
	}, func(ctx context.Context, s *client.Session) error {
		res, err := client.RevokeAccessKey(ctx, s, device, disconnect)
		out.Disconnected, out.Sandboxes, out.Note = res.DisconnectedCount, append(out.Sandboxes, res.Disconnected...), res.Note
		return err
	})
	if err != nil || !ok {
		return AccessKeyRevoked{Sandboxes: []string{}}, err
	}
	out.Revoked = true
	clean(&out)
	return out, nil
}

// revokeQuestion words the question of a revoke by what the key is.
func revokeQuestion(where, device, scope string, disconnect bool) (Confirmation, error) {
	if scope == ScopeOperator {
		if disconnect {
			return Confirmation{}, ops.New(ops.CategoryInvalidInput, "the key of "+device+" is an operator key: it reaches no sandbox, so there is no connection to close").
				WithRemediation("revoke it without disconnecting")
		}
		q := Confirmation{
			Title:   "Revoke the operator key of " + device + "?",
			Message: "On " + where + ": the device can no longer run smith commands against this workstation. The key reaches no sandbox, so no connection to a sandbox changes.",
			Accept:  "Revoke the key",
		}
		if where != whereOf("") {
			q.Message += " If it is the key this device connects with, this application loses the workstation with it."
		}
		return q, nil
	}
	if disconnect {
		return Confirmation{
			Title:   "Revoke the key of " + device + " and disconnect?",
			Message: "On " + where + ": the device opens no new SSH connection to any sandbox, and every connection that is open now to a sandbox its key reached is closed, those of other devices too. They can connect again; the revoked key cannot.",
			Accept:  "Revoke and disconnect",
		}, nil
	}
	return Confirmation{
		Title:   "Revoke the key of " + device + "?",
		Message: "On " + where + ": the device opens no new SSH connection to any sandbox. Connections that are open now stay open until they end.",
		Accept:  "Revoke the key",
	}, nil
}

// Remotes is what the Remotes screen calls. The registry is a file of this
// device; only Sync talks to a workstation.
type Remotes struct {
	core    *Core
	confirm Confirmer
}

// NewRemotes returns the Remotes service over core; confirm asks the
// person in a native dialog before a remote is forgotten.
func NewRemotes(core *Core, confirm Confirmer) *Remotes {
	return &Remotes{core: core, confirm: confirm}
}

// List returns the registry of this device and the remote in effect.
func (r *Remotes) List() (RemotesView, error) {
	list, err := client.ListRemotes()
	if err != nil {
		return RemotesView{}, fail(err)
	}
	out := RemotesView{Remotes: make([]RemoteRow, 0, len(list)), Path: client.RemotesPath(), Forced: os.Getenv(remote.SourceEnv) != ""}
	for _, e := range list {
		out.Remotes = append(out.Remotes, RemoteRow{Name: e.Name, GatewayHost: e.GatewayHost, GatewayPort: e.GatewayPort, OperatorUser: e.OperatorUser,
			OperatorIdentity: e.OperatorIdentity, KnownHostsFile: e.KnownHostsFile, Pinned: e.HostUUID != "", Current: e.Current})
	}
	// A choice that cannot be resolved (a stale name) leaves "in effect"
	// empty; the fleet's target says what is wrong with it.
	if name, source, err := client.ResolveRemote(""); err == nil {
		out.InEffect, out.Source = name, source
	}
	clean(&out)
	return out, nil
}

// Add registers a workstation on this device. Nothing is sent to it.
//
// The account on the workstation and the known_hosts file are the defaults
// of the registry and not a choice of this form: with a known_hosts file of
// the caller's choosing, a host the person once reached over SSH for
// another reason could be registered as a workstation without the host key
// check a remote stands on. `smith remote add` takes both for who needs
// them.
func (r *Remotes) Add(in RemoteInput) (RemotesView, error) {
	// A name that is already the choice of this device, through
	// SMITH_REMOTE or a registry whose current remote was forgotten, comes
	// into effect by being registered. That is a move to a workstation, and
	// it is asked about like one.
	chosen := os.Getenv(remote.SourceEnv) == in.Name
	if reg, err := remote.Load(client.RemotesPath()); err == nil && reg.Current == in.Name {
		chosen = true
	}
	if chosen && in.Name != "" && in.GatewayHost != "" {
		q := useQuestion(in.Name, remote.DefaultOperatorUser, in.GatewayHost, in.GatewayPort, false)
		q.Message = "The name " + in.Name + " is already the workstation this device is set to use, so registering it puts it into effect. " + q.Message
		ok, err := ask(r.confirm, q)
		if err != nil {
			return RemotesView{}, fail(err)
		}
		if !ok {
			return RemotesView{}, fail(ops.New(ops.CategoryConflict, "the remote was not registered: its name is the one this device is set to use, and the move there was declined"))
		}
	}
	if _, err := client.AddRemote(in.Name, remote.Remote{GatewayHost: in.GatewayHost, GatewayPort: in.GatewayPort, OperatorIdentity: in.OperatorIdentity}); err != nil {
		return RemotesView{}, fail(err)
	}
	if chosen {
		r.core.Wake()
	}
	return r.List()
}

// useQuestion is the question before this device moves to a workstation.
func useQuestion(name, user, host string, port int, synced bool) Confirmation {
	// The registry leaves the port out when it is the SSH default.
	where := user + "@" + host + " over SSH"
	if port != 0 && port != 22 {
		where += ", port " + strconv.Itoa(port)
	}
	q := Confirmation{
		Title:   "Run against the workstation " + name + "?",
		Message: "This application, and every smith command on this device without --remote, will talk to " + where + ". What you enter afterwards, credentials too, goes to that workstation.",
		Accept:  "Use " + name,
	}
	if !synced {
		q.Message += " It was never synced, so nothing has recorded yet which workstation answers there."
	}
	return q
}

// Use makes a registered workstation the one this device runs against, or
// with an empty name goes back to the daemon of this host. The fleet
// follows at once.
//
// Going to a workstation is confirmed in a native dialog that names where
// the gateway is: from then on every screen, and every credential typed
// into one, goes there. Going back to this host is not asked about.
func (r *Remotes) Use(name string) (RemotesView, error) {
	if name == "" || name == remote.LocalName {
		name = remote.LocalName
	} else {
		list, err := client.ListRemotes()
		if err != nil {
			return RemotesView{}, fail(err)
		}
		var entry *client.RemoteEntry
		for i := range list {
			if list[i].Name == name {
				entry = &list[i]
			}
		}
		if entry == nil {
			return RemotesView{}, fail(ops.New(ops.CategoryNotFound, "no remote "+name+" is registered on this device"))
		}
		ok, err := ask(r.confirm, useQuestion(name, entry.OperatorUser, entry.GatewayHost, entry.GatewayPort, entry.HostUUID != ""))
		if err != nil {
			return RemotesView{}, fail(err)
		}
		if !ok {
			return r.List()
		}
	}
	if _, err := client.UseRemote(name); err != nil {
		return RemotesView{}, fail(err)
	}
	r.core.Wake()
	return r.List()
}

// Remove forgets a registered workstation after a confirmation in a native
// dialog. Nothing is sent to it.
func (r *Remotes) Remove(name string) (RemotesView, error) {
	ok, err := ask(r.confirm, Confirmation{
		Title:   "Forget the remote " + name + "?",
		Message: "Its registration is removed from this device. Nothing is sent to the workstation, and the managed SSH files stay as the last sync wrote them.",
		Accept:  "Forget the remote",
	})
	if err != nil {
		return RemotesView{}, fail(err)
	}
	if ok {
		if _, err := client.RemoveRemote(name); err != nil {
			return RemotesView{}, fail(err)
		}
		r.core.Wake()
	}
	return r.List()
}

// Sync refreshes this device's SSH aliases and pinned host keys from a
// workstation, as `smith remote sync NAME` does.
func (r *Remotes) Sync(name string) (RemoteSyncResult, error) {
	ctx, cancel := context.WithTimeout(context.Background(), callTimeout)
	defer cancel()
	s, err := client.Open(ctx, r.core.target(name))
	if err != nil {
		return RemoteSyncResult{}, fail(err)
	}
	defer s.Close()
	out, err := syncRemote(ctx, s, name)
	if err != nil {
		return RemoteSyncResult{}, fail(err)
	}
	clean(&out)
	return out, nil
}
