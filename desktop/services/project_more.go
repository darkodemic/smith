package services

import (
	"bytes"
	"context"
	"encoding/json"
	"regexp"
	"slices"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/darkodemic/smith/internal/client"
	"github.com/darkodemic/smith/internal/controlapi"
	"github.com/darkodemic/smith/internal/ops"
)

// What the Projects screen does beyond defaults, repositories and grants:
// the account rotation of a project, the repository configuration the
// operator approved for it, and how the auth profile of an agent would be
// chosen.

// SetRotation sets the account rotation of a project: on, with how it
// rotates; off; or "unset", which removes what the project said, so that
// it is off as for a project that never set it. It applies to the
// project's running sandboxes too.
//
// Turning rotation on is confirmed in a native dialog with the warning
// the CLI prints: from then on the daemon moves the agents of every
// sandbox of the project between the logins of different accounts on its
// own. The question is about the project the daemon has under the name,
// and the change goes out only when the name still means that project.
// Off and unset ask nothing: they take that away. Neither does a change
// of how a project rotates whose rotation is on already; that call does
// not carry "on", so it cannot turn on what was turned off meanwhile.
func (p *Projects) SetRotation(in ProjectRotationInput) (ProjectRotationSet, error) {
	in.Project = strings.TrimSpace(in.Project)
	params := controlapi.ProjectSetParams{Name: in.Project}
	switch in.Setting {
	case client.RotationOn:
		on := true
		params.Rotation = &on
		auto := in.AutoContinue
		params.AutoContinue = &auto
		strategy := strings.TrimSpace(in.Strategy)
		if strategy == "" {
			strategy = client.RotationBest
		}
		if strategy != client.RotationBest && strategy != client.RotationConsumeFirst {
			return ProjectRotationSet{}, fail(ops.New(ops.CategoryInvalidInput, "the rotation strategy is best or consume-first"))
		}
		params.RotationStrategy = &strategy
	case client.RotationOff:
		off := false
		params.Rotation = &off
	case "unset":
		params.Unset = []string{"rotation", "auto-continue", "rotation-strategy"}
	default:
		return ProjectRotationSet{}, fail(ops.New(ops.CategoryInvalidInput, "the rotation of a project is on, off or unset"))
	}
	if in.Setting != client.RotationOn {
		out, err := p.change(func(ctx context.Context, s *client.Session) (*client.Project, error) {
			return client.SetProject(ctx, s, params)
		})
		if err != nil {
			return ProjectRotationSet{}, err
		}
		return ProjectRotationSet{Changed: true, Project: out}, nil
	}
	// A project whose rotation is on already is not turned on by this
	// call: only how it rotates changes, and only that is sent. Should it
	// have been turned off since it was read, the call leaves it off.
	cur, err := with(p.core, func(ctx context.Context, s *client.Session) (*client.Project, error) {
		return client.ShowProject(ctx, s, in.Project)
	})
	if err != nil {
		return ProjectRotationSet{}, err
	}
	if r := cur.Rotation; r != nil && r.Enabled {
		how := controlapi.ProjectSetParams{Name: in.Project}
		if r.AutoContinue != in.AutoContinue {
			how.AutoContinue = params.AutoContinue
		}
		if r.Strategy != *params.RotationStrategy {
			how.RotationStrategy = params.RotationStrategy
		}
		if how.AutoContinue == nil && how.RotationStrategy == nil {
			return ProjectRotationSet{}, fail(ops.New(ops.CategoryInvalidInput, "nothing was changed"))
		}
		if p.beforeRotationWrite != nil {
			p.beforeRotationWrite()
		}
		out, err := p.change(func(ctx context.Context, s *client.Session) (*client.Project, error) {
			return client.SetProject(ctx, s, how)
		})
		if err != nil {
			return ProjectRotationSet{}, err
		}
		return ProjectRotationSet{Changed: true, Project: out}, nil
	}
	var after *client.Project
	var asked string
	var read *client.Project
	ok, err := confirmedAfter(p.core, p.confirm, func(ctx context.Context, s *client.Session, where string) (Confirmation, error) {
		proj, err := client.ShowProject(ctx, s, in.Project)
		if err != nil {
			return Confirmation{}, err
		}
		asked, read = proj.ID, proj
		how := "the login with the most room is taken first"
		if *params.RotationStrategy == client.RotationConsumeFirst {
			how = "the login whose week resets soonest is used up first"
		}
		then := "a turn that a usage limit interrupted is continued there"
		if !in.AutoContinue {
			then = "a turn that a usage limit interrupted is not continued by itself"
		}
		pool := "It has no claude.ai login to move between yet"
		if len(proj.RotationPool) > 0 {
			pool = "Its logins now: " + listed(proj.RotationPool)
		}
		return Confirmation{
			Title: "Turn account rotation on for " + proj.Name + "?",
			Message: "On " + where + ": an agent of any sandbox of " + proj.Name + ", the running ones too, whose claude.ai login runs full is moved to another login the project is granted, at the end of a turn; " +
				how + ", and " + then + ". " + pool + ". " +
				"Account rotation across claude.ai logins is in a gray zone of Anthropic's terms of use and can get an account limited or closed; you turn it on at your own risk.",
			Accept: "Turn rotation on",
		}, nil
	}, func(ctx context.Context, s *client.Session) error {
		now, err := client.ShowProject(ctx, s, in.Project)
		if err != nil {
			return err
		}
		// The logins it moves between are part of what was asked: one put
		// back into rotation, or taken out of it, moves no revision.
		if now.ID != asked || !slices.Equal(now.RotationPool, read.RotationPool) {
			return ops.New(ops.CategoryConflict, in.Project+" is no longer the project this question was asked about").
				WithRemediation("look at the project again and repeat the change")
		}
		if p.beforeAskedWrite != nil {
			p.beforeAskedWrite()
		}
		// The daemon checks again that the project is as the question
		// read it: its grants and its rotation.
		after, err = client.SetProjectAt(ctx, s, read, params)
		return err
	})
	if err != nil || !ok {
		return ProjectRotationSet{}, err
	}
	out := ProjectRotationSet{Changed: true, Project: projectView(after)}
	clean(&out)
	return out, nil
}

// ApplyConfig approves the text of a repository's `.smith.yaml` for a
// project. The daemon parses it strictly: known fields only, no anchors,
// profiles by alias.
//
// A repository configuration grants no auth profile: it asks for one and
// narrows the choice among what the host granted. It is read at every
// launch of an agent, of existing sandboxes too: one whose profile the
// file leaves out is refused its next start, which is why the screen
// points at the explanation after an approval. It can also name the agent
// setup new sandboxes of the project get, among the operator's own
// published ones.
//
// The default a configuration names is what a project's sandboxes run
// under where the project has no default of its own, before the global
// default: an approval decides where conversations go, and is asked about
// natively, per agent, against what the approved configuration says now.
// The project is read again under the hold of the grants after the answer.
//
// The text is what the person pasted into the form. The file is not read
// from a path the window names.
func (p *Projects) ApplyConfig(project, config string) (ProjectView, error) {
	project = strings.TrimSpace(project)
	if strings.TrimSpace(config) == "" {
		return ProjectView{}, fail(ops.New(ops.CategoryInvalidInput, "the configuration is empty"))
	}
	if len(config) > client.MaxRepoConfigBytes {
		return ProjectView{}, fail(ops.Newf(ops.CategoryInvalidInput, "a .smith.yaml is at most %d bytes", client.MaxRepoConfigBytes))
	}
	asked, err := readRepoConfig(config)
	if err != nil {
		return ProjectView{}, fail(err)
	}
	octx, cancel := context.WithTimeout(context.Background(), callTimeout)
	defer cancel()
	remote, s, err := p.core.openNamed(octx)
	if err != nil {
		return ProjectView{}, fail(err)
	}
	defer s.Close()
	current, err := client.ShowProject(octx, s, project)
	if err != nil {
		return ProjectView{}, fail(err)
	}
	question := func(ctx context.Context, project *client.Project) (Confirmation, error) {
		list, err := client.ListProfiles(ctx, s)
		if err != nil {
			return Confirmation{}, err
		}
		profiles := map[string]*client.AuthProfile{}
		globals := map[string]string{}
		for i := range list {
			profiles[list[i].ID] = &list[i]
			for _, a := range list[i].Default {
				globals[a] = list[i].Alias
			}
		}
		q := repoConfigQuestion(whereOf(remote), project, asked, globals, profiles)
		oldSetup := ""
		if project.RepoConfig != nil {
			oldSetup = project.RepoConfig.Setup
		}
		if asked.Setup != "" && asked.Setup != oldSetup {
			// What the setup gives is part of the question, and so of the
			// comparison after the answer: a publish or a new OAuth grant
			// under the question changes it.
			words, err := repoSetupWords(ctx, s, asked.Setup)
			if err != nil {
				return Confirmation{}, err
			}
			q.Message += " " + words
		}
		return q, nil
	}
	q, err := question(octx, current)
	if err != nil {
		return ProjectView{}, fail(err)
	}
	before := repoDigest(current)
	s.Release()
	ok, err := ask(p.confirm, q)
	if err != nil {
		return ProjectView{}, fail(err)
	}
	if !ok {
		v := projectView(current)
		v.Notes = []string{"the configuration was not approved: the confirmation was declined"}
		clean(&v)
		return v, nil
	}
	// What decides where a conversation goes is changed under the hold of
	// the grants, and only from what the question was asked against.
	p.grants.Lock()
	defer p.grants.Unlock()
	// And under the hold of defaults: the outcome depends on them.
	p.core.defaults.Lock()
	defer p.core.defaults.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), callTimeout)
	defer cancel()
	now, err := client.ShowProject(ctx, s, project)
	if err != nil {
		return ProjectView{}, fail(err)
	}
	// The question is worked out again from what the daemon has now: a
	// default, a grant, a profile's route or its being stale that changed
	// meanwhile changes the outcome it named, and is refused.
	again, err := question(ctx, now)
	if err != nil {
		return ProjectView{}, fail(err)
	}
	if now.ID != current.ID || repoDigest(now) != before || again.Message != q.Message {
		return ProjectView{}, fail(ops.Newf(ops.CategoryConflict, "the project %s changed while the question was open; nothing was approved", current.Name).
			WithRemediation("look at the project again and repeat the approval"))
	}
	if p.afterApplyRead != nil {
		p.afterApplyRead()
	}
	// The daemon refuses the approval when the project changed since the
	// read the question was asked on.
	out, err := client.ApplyProjectConfigAt(ctx, s, current.PolicyRevision, project, config)
	if err != nil {
		return ProjectView{}, fail(err)
	}
	v := projectView(out)
	clean(&v)
	return v, nil
}

// repoAgentAsked is what a pasted configuration asks for one agent.
type repoAgentAsked struct {
	AuthProfile string `yaml:"auth_profile"`
	// AllowedAuthProfiles is nil when the file does not narrow the choice,
	// and empty when it allows nothing.
	AllowedAuthProfiles []string `yaml:"allowed_auth_profiles"`
	SwitchCandidates    []string `yaml:"switch_candidates"`
}

// repoConfigAsked is a pasted configuration as the daemon reads it
// (project.ParseRepoConfig): the same library, the same fields, the same
// refusals. A text the daemon would refuse is refused here before anybody
// is asked; one it takes is read as it reads it. A test holds the two
// readings equal over a table of texts.
type repoConfigAsked struct {
	SchemaVersion int                       `yaml:"schema_version"`
	Agents        map[string]repoAgentAsked `yaml:"agents"`
	AgentConfig   yaml.Node                 `yaml:"agent_config"`
	Setup         string                    `yaml:"setup"`
}

// repoAgentName is the daemon's rule for an agent in a configuration.
var repoAgentName = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)

func readRepoConfig(config string) (*repoConfigAsked, error) {
	invalid := func(format string, args ...any) error {
		return ops.Newf(ops.CategoryInvalidInput, ".smith.yaml "+format, args...)
	}
	data := []byte(config)
	if len(data) > client.MaxRepoConfigBytes {
		return nil, invalid("exceeds %d bytes", client.MaxRepoConfigBytes)
	}
	var root yaml.Node
	if err := yaml.Unmarshal(data, &root); err != nil {
		return nil, ops.Wrap(ops.CategoryInvalidInput, err, ".smith.yaml does not parse")
	}
	if err := plainYAML(&root); err != nil {
		return nil, err
	}
	var cfg repoConfigAsked
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&cfg); err != nil {
		return nil, ops.Wrap(ops.CategoryInvalidInput, err, ".smith.yaml has unknown or malformed fields")
	}
	if cfg.SchemaVersion != 1 {
		return nil, ops.Newf(ops.CategoryUnsupported, ".smith.yaml schema_version %d is not supported (expected 1)", cfg.SchemaVersion)
	}
	if cfg.Setup != "" && !setupName.MatchString(cfg.Setup) {
		return nil, invalid("setup %q is not a setup name", cfg.Setup)
	}
	present := allowedListed(&root)
	for name, a := range cfg.Agents {
		if !repoAgentName.MatchString(name) {
			return nil, invalid("agent name %q is not valid", name)
		}
		if a.AuthProfile != "" && !client.ValidProfileAlias(a.AuthProfile) {
			return nil, invalid("agents.%s.auth_profile %q is not a valid alias", name, a.AuthProfile)
		}
		for _, alias := range append(append([]string{}, a.AllowedAuthProfiles...), a.SwitchCandidates...) {
			if !client.ValidProfileAlias(alias) {
				return nil, invalid("agents.%s lists an invalid alias %q", name, alias)
			}
		}
		if a.AllowedAuthProfiles == nil && present[name] {
			a.AllowedAuthProfiles = []string{}
		}
		cfg.Agents[name] = a
	}
	return &cfg, nil
}

// plainYAML refuses what the daemon refuses: anchors, aliases and tags
// beyond the plain ones.
func plainYAML(n *yaml.Node) error {
	if n == nil {
		return nil
	}
	if n.Kind == yaml.AliasNode || n.Anchor != "" {
		return ops.New(ops.CategoryInvalidInput, ".smith.yaml must not use YAML anchors or aliases")
	}
	switch n.Tag {
	case "", "!!str", "!!int", "!!bool", "!!map", "!!seq", "!!null", "!!float":
	default:
		return ops.Newf(ops.CategoryInvalidInput, ".smith.yaml must not use YAML tag %s", n.Tag)
	}
	for _, c := range n.Content {
		if err := plainYAML(c); err != nil {
			return err
		}
	}
	return nil
}

// allowedListed reports, per agent, whether allowed_auth_profiles appears
// at all: present and empty allows nothing.
func allowedListed(root *yaml.Node) map[string]bool {
	out := map[string]bool{}
	if root.Kind != yaml.DocumentNode || len(root.Content) == 0 {
		return out
	}
	doc := root.Content[0]
	for i := 0; i+1 < len(doc.Content); i += 2 {
		if doc.Content[i].Value != "agents" || doc.Content[i+1].Kind != yaml.MappingNode {
			continue
		}
		agents := doc.Content[i+1]
		for j := 0; j+1 < len(agents.Content); j += 2 {
			body := agents.Content[j+1]
			for k := 0; k+1 < len(body.Content); k += 2 {
				if body.Content[k].Value == "allowed_auth_profiles" {
					out[agents.Content[j].Value] = true
				}
			}
		}
	}
	return out
}

// repoDigest is what an approved configuration says, for a comparison of
// before and after a question.
func repoDigest(p *client.Project) string {
	if p.RepoConfig == nil {
		return ""
	}
	data, _ := json.Marshal(p.RepoConfig)
	return string(data)
}

// repoOutcome is what a sandbox of a project without a profile of its own
// (a new one, or one reset to the default) runs an agent under, by the resolver's order
// (auth.Resolver): the project's own default, else the default the
// configuration names (both hard: one that cannot serve stops the agent),
// else the global default (soft). Each serves only when the project grants
// it, the profile is enabled, the grant is not stale (the profile changed
// since it was granted), the configuration's list takes it, and the
// profile can serve the agent at all (canServe). Grants are matched by the
// profile's id. Empty means the agent does not start. profiles are the
// daemon's profiles; global is the alias of the agent's global default.
func repoOutcome(project *client.Project, agent string, conf client.ProjectRepoAgent, global string, profiles map[string]*client.AuthProfile) string {
	byAlias := map[string]*client.AuthProfile{}
	for _, prof := range profiles {
		byAlias[prof.Alias] = prof
	}
	usable := map[string]bool{}
	defaultID := ""
	for _, g := range project.Grants {
		if g.Agent != agent {
			continue
		}
		if g.Default {
			// The project's default is the daemon's first candidate by its
			// id: a profile that was removed (and is missing from the list)
			// stops the agent, whatever took its alias since.
			defaultID = g.ProfileID
		}
		if prof := profiles[g.ProfileID]; prof != nil {
			usable[prof.ID] = g.Enabled && !g.Stale && canServe(prof, agent)
		}
	}
	allowed := func(prof *client.AuthProfile) bool {
		return conf.AllowedAuthProfiles == nil || slices.Contains(conf.AllowedAuthProfiles, prof.Alias)
	}
	serves := func(prof *client.AuthProfile) bool { return prof != nil && usable[prof.ID] && allowed(prof) }
	switch {
	case defaultID != "":
		if prof := profiles[defaultID]; serves(prof) {
			return prof.Alias
		}
		return ""
	case conf.AuthProfile != "":
		if prof := byAlias[conf.AuthProfile]; serves(prof) {
			return prof.Alias
		}
		return ""
	case global != "" && serves(byAlias[global]):
		return global
	}
	return ""
}

// canServe reports whether a profile can serve an agent at all: a login of
// the agent's own kind, or a gateway with a route for the agent's protocol
// (for an agent of no known protocol, a gateway with one route), as the
// daemon's launch requires (auth.routeForAgent, sandbox.authLaunch), and
// its credential can be read.
func canServe(prof *client.AuthProfile, agent string) bool {
	if !prof.SecretAvailable {
		// Its credential cannot be read: the launch fails.
		return false
	}
	if slices.Contains(prof.Agents, agent) {
		return true
	}
	_, known := agentProtocols[agent]
	return !known && len(prof.Routes) == 1
}

// repoConfigQuestion words the question of an approval: per agent, the
// default the configuration names and the profiles it allows, each against
// what the approved one says now, and what a sandbox of the project
// without a profile of its own then runs the agent under, against what it
// runs under now; and what becomes of a sandbox that has a profile of its
// own (hard: it stops when the list leaves it out) or one that rotation
// gave it (soft: it falls through to the outcome above). The text does not
// count the project's sandboxes: it is compared after the answer, and a
// sandbox made meanwhile changes nothing it says. globals maps an agent to its global default;
// profiles are the daemon's, by id.
func repoConfigQuestion(where string, project *client.Project, asked *repoConfigAsked, globals map[string]string, profiles map[string]*client.AuthProfile) Confirmation {
	var old map[string]client.ProjectRepoAgent
	oldSetup := ""
	if project.RepoConfig != nil {
		old, oldSetup = project.RepoConfig.Agents, project.RepoConfig.Setup
	}
	// Every agent the old or the new configuration speaks of, and every
	// agent the project grants: a configuration that names nothing for an
	// agent still decides, by what it leaves out.
	agents := map[string]bool{}
	for a := range asked.Agents {
		agents[a] = true
	}
	for a := range old {
		agents[a] = true
	}
	for _, g := range project.Grants {
		if g.Agent != client.GrantAny {
			agents[g.Agent] = true
		}
	}
	names := make([]string, 0, len(agents))
	for a := range agents {
		names = append(names, a)
	}
	sort.Strings(names)
	none := func(s string) string {
		if s == "" {
			return "none"
		}
		return s
	}
	list := func(l []string) string {
		switch {
		case l == nil:
			return "every granted profile"
		case len(l) == 0:
			return "no profile"
		}
		return "only " + strings.Join(l, ", ")
	}
	state := map[string]string{}
	for _, prof := range profiles {
		state[prof.Alias] = prof.LoginState
	}
	runs := func(alias string) string {
		if alias == "" {
			return "does not start its agent"
		}
		// A login that ended or was quarantined serves until it needs a
		// refresh, which the launch then refuses.
		if st := state[alias]; st == client.LoginEnded || st == client.LoginQuarantined {
			return "runs it under " + alias + ", whose login is " + st + " and stops the agent at its next refresh"
		}
		return "runs it under " + alias
	}
	var parts []string
	for _, a := range names {
		n := asked.Agents[a]
		now := client.ProjectRepoAgent{AuthProfile: n.AuthProfile, AllowedAuthProfiles: n.AllowedAuthProfiles}
		was := old[a]
		line := "for " + a + ": default profile " + none(now.AuthProfile)
		if now.AuthProfile != was.AuthProfile {
			line += " (now " + none(was.AuthProfile) + ")"
		}
		line += ", " + list(now.AllowedAuthProfiles) + " allowed"
		if list(now.AllowedAuthProfiles) != list(was.AllowedAuthProfiles) {
			line += " (now " + list(was.AllowedAuthProfiles) + ")"
		}
		after, before := repoOutcome(project, a, now, globals[a], profiles), repoOutcome(project, a, was, globals[a], profiles)
		line += "; a sandbox without a profile of its own " + runs(after)
		if after != before {
			line += " (now: " + runs(before) + ")"
		}
		parts = append(parts, line)
	}
	msg := "On " + where + ": the approved configuration of " + project.Name + " becomes the one pasted. "
	if len(parts) > 0 {
		msg += strings.Join(parts, ". ") + ". Where a profile is named, the conversation goes to its account or address from the next start of the agent. " +
			"A sandbox without a profile of its own is a new one, or one reset with `smith agent switch --default`. " +
			"A sandbox with one (it started before, was switched, or was created with one) keeps it: at its next start it does not start its agent when the new list leaves that profile out, and it starts again when the new list takes a profile the old one left out. " +
			"One that account rotation moved to a login keeps that login only while the list allows it; otherwise it starts under what is named above for a sandbox without a profile of its own."
	} else {
		msg += "It names no default and narrows no profile, and the project grants no agent profile."
	}
	if asked.Setup != oldSetup {
		msg += " New sandboxes of the project get the agent setup " + none(asked.Setup) + " when neither their request nor the project's defaults name one, before the workstation's default setup (the approved configuration's setup now: " + none(oldSetup) + ")."
		if own := project.Defaults.Setup; own != "" {
			msg += " The project's own default setup " + own + " comes first while it is set."
		}
	}
	return Confirmation{Title: "Approve the configuration of " + project.Name + "?", Message: msg, Accept: "Approve"}
}

// repoSetupWords says what the setup a configuration names gives an agent.
// A setup that is not published is said to be so: the daemon binds none
// then, and the sandbox starts without one.
func repoSetupWords(ctx context.Context, s *client.Session, name string) (string, error) {
	r, err := readSetupReach(ctx, s, name)
	if err != nil {
		if c := ops.Coerce(err).Category; c == ops.CategoryNotFound || c == ops.CategoryPrecondition {
			return "Nothing is published as the setup " + name + " on the workstation now: those sandboxes get no setup content until it is, and whatever a publish of " + name + " brings from then on.", nil
		}
		return "", err
	}
	return r.words() + laterPublish(name), nil
}

// Explain says how the auth profile of an agent of a project would be
// chosen and authorized for a new sandbox. It changes nothing and reads
// no credential.
func (p *Projects) Explain(project, agent string) (ExplainView, error) {
	agent = strings.TrimSpace(agent)
	if agent == "" {
		return ExplainView{}, fail(ops.New(ops.CategoryInvalidInput, "the explanation is for one agent"))
	}
	return with(p.core, func(ctx context.Context, s *client.Session) (ExplainView, error) {
		e, err := client.ExplainProjectAuth(ctx, s, strings.TrimSpace(project), agent)
		if err != nil {
			return ExplainView{}, err
		}
		return explainView(e), nil
	})
}

func explainView(e *client.AuthExplanation) ExplainView {
	out := ExplainView{Agent: e.Agent, Project: e.Project, HostGrants: list(e.HostGrants), GitForge: list(e.GitForge), RepoAllowed: list(e.RepoAllowed),
		Effective: list(e.Effective), Selected: e.Selected, Source: e.Source, Switch: list(e.SwitchOptions), Warnings: list(e.Warnings),
		Steps: make([]ExplainStep, 0, len(e.Steps))}
	for _, st := range e.Steps {
		out.Steps = append(out.Steps, ExplainStep{Rule: st.Rule, Candidate: st.Candidate, Outcome: st.Outcome})
	}
	if e.Selected == "" {
		out.Problem = "no auth profile is selected"
		if e.Code != "" {
			out.Problem += " (" + e.Code + ")"
		}
	}
	return out
}
