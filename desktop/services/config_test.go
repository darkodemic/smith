//go:build linux

package services

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/darkodemic/smith/internal/agentsetup"
	"github.com/darkodemic/smith/internal/agentsetup/collect"
	"github.com/darkodemic/smith/internal/claudeoauth"
	"github.com/darkodemic/smith/internal/client"
	"github.com/darkodemic/smith/internal/controlapi"
	"github.com/darkodemic/smith/internal/daemontest"
	"github.com/darkodemic/smith/internal/gitforge"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/remote"
	"github.com/darkodemic/smith/internal/store"
)

// configHarness is a daemon and the configuration services over it, with a
// confirmer whose answer the test sets.
type configHarness struct {
	h        *daemontest.Harness
	core     *Core
	projects *Projects
	profiles *Profiles
	setups   *Setups
	access   *Access
	remotes  *Remotes
	asked    []Confirmation
	answer   bool
	// open is set while a question is on the screen: a second one is
	// refused, as the application's own confirmer refuses it.
	open bool
	// during runs while a question is open, for a test of what changes
	// under a dialog.
	during func()
}

// last returns the text of the question asked last.
func (c *configHarness) last(t *testing.T) string {
	t.Helper()
	if len(c.asked) == 0 {
		t.Fatal("nothing was asked")
	}
	q := c.asked[len(c.asked)-1]
	return q.Title + " | " + q.Message + " | " + q.Accept
}

func has(text string, parts ...string) bool {
	for _, p := range parts {
		if !strings.Contains(text, p) {
			return false
		}
	}
	return true
}

func newConfigHarness(t *testing.T) *configHarness {
	t.Helper()
	h := daemontest.Start(t)
	c := &configHarness{h: h, answer: true}
	c.core = NewCore(Options{ConfigPath: h.ConfigPath, PollEvery: 20 * time.Millisecond, PollUnreachable: 40 * time.Millisecond})
	confirm := func(_ context.Context, q Confirmation) (bool, error) {
		if c.open {
			return false, ops.New(ops.CategoryConflict, "another confirmation is open")
		}
		c.open = true
		defer func() { c.open = false }()
		c.asked = append(c.asked, q)
		if c.during != nil {
			c.during()
		}
		return c.answer, nil
	}
	c.projects, c.profiles, c.setups = NewProjects(c.core, confirm), NewProfiles(c.core, confirm, nil), NewSetups(c.core, confirm)
	c.access, c.remotes = NewAccess(c.core, confirm), NewRemotes(c.core, confirm)
	return c
}

// added adds a profile as a fixture of a test: the question a new profile
// is asked about when it becomes a default is answered with yes and left
// out of what the test counts.
func (c *configHarness) added(in NewProfileInput) (ProfileView, error) {
	answer, n := c.answer, len(c.asked)
	c.answer = true
	v, err := c.profiles.Add(in)
	c.answer, c.asked = answer, c.asked[:n]
	return v, err
}

func problem(t *testing.T, err error) Problem {
	t.Helper()
	var e *Error
	if !asError(err, &e) {
		t.Fatalf("not a problem for the window: %v", err)
	}
	return e.Problem
}

// TestProjectsScreen covers DSK09 on the Go side.
func TestProjectsScreen(t *testing.T) {
	c := newConfigHarness(t)
	if list, err := c.projects.List(); err != nil || list == nil || len(list) != 0 {
		t.Fatalf("no project yet: %v, %v", list, err)
	}
	p, err := c.projects.Add("storefront")
	if err != nil || p.Name != "storefront" || p.Grants == nil || p.Repos == nil {
		t.Fatalf("add = %+v, %v", p, err)
	}
	if _, err := c.projects.Add("storefront"); problem(t, err).Category != "conflict" {
		t.Fatalf("a second project of the name = %v", err)
	}
	set := func(changes ...DefaultChange) (ProjectView, error) {
		return c.projects.SetDefaults(ProjectDefaultsInput{Project: "storefront", Changes: changes})
	}
	// A limit that is no whole number of GiB is kept to the byte.
	p, err = set(DefaultChange{"agent", "fake"}, DefaultChange{"egress", "allowlist"}, DefaultChange{DefaultMemoryMax, "1536MiB"}, DefaultChange{"profile", "vm"})
	if err != nil || p.Defaults.Agent != "fake" || p.Defaults.Egress != "allowlist" || p.Defaults.MemoryMax != 1536<<20 || p.Defaults.Profile != "vm-isolated" {
		t.Fatalf("defaults = %+v, %v", p.Defaults, err)
	}
	// Only what the form changed is sent: an emptied field removes its
	// setting, and the others stay as the daemon has them.
	// Clearing the egress lets new sandboxes follow the workstation's
	// default, which can be public: asked about (and left out of what the
	// test counts below).
	p, err = set(DefaultChange{"egress", ""})
	if err != nil || p.Defaults.Egress != "" || p.Defaults.MemoryMax != 1536<<20 || p.Defaults.Agent != "fake" || p.Defaults.Profile != "vm-isolated" {
		t.Fatalf("defaults after clearing one = %+v, %v", p.Defaults, err)
	}
	if q := c.last(t); !has(q, "follow the workstation's default egress (the project's own now: allowlist)", "sandbox_defaults.egress: public") {
		t.Fatalf("the question of a cleared egress = %s", q)
	}
	c.asked = nil
	if p, err = set(DefaultChange{DefaultMemoryMax, ""}); err != nil || p.Defaults.MemoryMax != 0 || p.Defaults.Agent != "fake" {
		t.Fatalf("defaults after clearing the limit = %+v, %v", p.Defaults, err)
	}
	for name, changes := range map[string][]DefaultChange{
		"a memory limit that is no size": {{DefaultMemoryMax, "a lot"}},
		"a field that is no default":     {{"rotation", "on"}},
		"a field named twice":            {{"agent", "claude"}, {"agent", "codex"}},
		"no change at all":               nil,
	} {
		if _, err := set(changes...); problem(t, err).Category != "invalid_input" {
			t.Fatalf("%s = %v", name, err)
		}
	}
	if p, _ := c.projects.List(); p[0].Defaults.Agent != "fake" {
		t.Fatalf("a refused change changed the defaults: %+v", p[0].Defaults)
	}
	p, err = c.projects.AddRepo(ProjectRepoInput{Project: "storefront", Name: "storefront", URL: "https://github.com/acme/storefront.git", Primary: true})
	if err != nil || len(p.Repos) != 1 || !p.Repos[0].Primary {
		t.Fatalf("repo = %+v, %v", p.Repos, err)
	}
	if p, err = c.projects.RemoveRepo("storefront", "storefront"); err != nil || len(p.Repos) != 0 {
		t.Fatalf("repo removed = %+v, %v", p.Repos, err)
	}
	if _, err := c.added(NewProfileInput{Alias: "company", Kind: "anthropic-gateway", BaseURL: "https://llm.company.example", Secret: "sk-test-key",
		Models: []ModelChoice{{"primary", "company-opus"}, {"opus", "company-opus"}, {"sonnet", "company-sonnet"}, {"haiku", "company-haiku"}}}); err != nil {
		t.Fatal(err)
	}
	// A grant lets the sandboxes of the project run under the profile's
	// account, so it is asked about outside the page: declined, nothing is
	// granted, and the question says that the only grant of an agent is
	// the project's default, which its sandboxes follow.
	c.answer = false
	if p, err = c.projects.Allow("storefront", "claude", "company", false); err != nil || len(p.Grants) != 0 || len(p.Notes) != 1 || len(c.asked) != 1 {
		t.Fatalf("a declined grant = %+v, %v, asked %d", p, err, len(c.asked))
	}
	if q := c.last(t); !has(q, "Grant company to storefront for claude?", "On this host", "may run claude under company (anthropic-gateway, through https://llm.company.example)",
		"It is the project's default for claude then", "its conversation goes to that account", "Grant the profile") {
		t.Fatalf("the question = %s", q)
	}
	c.answer = true
	if p, err = c.projects.Allow("storefront", "claude", "company", true); err != nil || len(p.Grants) != 1 || p.Grants[0].Profile != "company" || !p.Grants[0].Default {
		t.Fatalf("grant = %+v, %v", p.Grants, err)
	}
	// A second profile that is not made the default says so.
	if _, err := c.added(NewProfileInput{Alias: "spare", Kind: "anthropic-gateway", BaseURL: "https://llm.company.example", Secret: "sk-test-key",
		Models: []ModelChoice{{"primary", "company-opus"}, {"opus", "company-opus"}, {"sonnet", "company-sonnet"}, {"haiku", "company-haiku"}}}); err != nil {
		t.Fatal(err)
	}
	if p, err = c.projects.Allow("storefront", "claude", "spare", false); err != nil || len(p.Grants) != 2 {
		t.Fatalf("a second grant = %+v, %v", p.Grants, err)
	}
	if q := c.last(t); !has(q, "Grant spare to storefront for claude?", "The project's default for claude stays as it is") || strings.Contains(q, "It is the project's default") {
		t.Fatalf("the question of a grant that is no default = %s", q)
	}
	// The grants change while the question is open: the default is taken
	// away, which would make this grant the default although the question
	// said it stays. Nothing is granted.
	if p, err = c.projects.Revoke("storefront", "claude", "spare"); err != nil || len(p.Grants) != 1 {
		t.Fatalf("revoked = %+v, %v", p.Grants, err)
	}
	c.during = func() {
		if _, err := c.projects.Revoke("storefront", "claude", "company"); err != nil {
			t.Error(err)
		}
	}
	if _, err := c.projects.Allow("storefront", "claude", "spare", false); problem(t, err).Category != "conflict" || !has(problem(t, err).Message, "changed while the question was open") {
		t.Fatalf("a grant whose project changed under the question = %v", err)
	}
	c.during = nil
	if list, _ := c.projects.List(); len(list[0].Grants) != 0 {
		t.Fatalf("after the refused grant: %+v", list[0].Grants)
	}
	if _, err := NewProjects(c.core, nil).Allow("storefront", "claude", "company", false); problem(t, err).Category != "precondition_failed" {
		t.Fatalf("a grant nobody could confirm = %v", err)
	}
	// A sandbox-wide grant is the one of a git-forge profile and of
	// nothing else: no other profile is handed to a sandbox as a whole.
	asked := len(c.asked)
	if _, err := c.projects.Allow("storefront", "*", "company", false); problem(t, err).Category != "invalid_input" || len(c.asked) != asked {
		t.Fatalf("a sandbox-wide grant of a gateway profile = %v, asked %d", err, len(c.asked)-asked)
	}

	// The global default of an agent is asked about too: sandboxes without
	// a grant of their project run under it.
	c.answer = false
	if ok, err := c.profiles.SetDefault("claude", "spare"); ok || err != nil {
		t.Fatalf("a declined default = %v, %v", ok, err)
	}
	if q := c.last(t); !has(q, "Make spare the default for claude?", "spare (anthropic-gateway) becomes the global default for claude",
		"when it has no profile of its own and its project has no default for claude but grants that profile", "Make it the default") {
		t.Fatalf("the question = %s", q)
	}
	defaultOf := func(alias string) []string {
		t.Helper()
		list, err := c.profiles.List()
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range list {
			if p.Alias == alias {
				return p.DefaultFor
			}
		}
		return nil
	}
	if d := defaultOf("spare"); len(d) != 0 {
		t.Fatalf("the declined default was set: %v", d)
	}
	c.answer = true
	if ok, err := c.profiles.SetDefault("claude", "spare"); !ok || err != nil || len(defaultOf("spare")) != 1 {
		t.Fatalf("default = %v, %v, %v", ok, err, defaultOf("spare"))
	}
	if _, err := c.profiles.SetDefault("claude", "nobody"); problem(t, err).Category != "not_found" {
		t.Fatalf("a default that is no profile = %v", err)
	}
	if p, _ := c.projects.List(); len(p[0].Grants) != 0 {
		t.Fatalf("the refused grant was made: %+v", p[0].Grants)
	}
}

// TestProjectRotationConfigAndExplain covers, on the Go side, the account
// rotation of a project (turning it on is asked about outside the page,
// with the risk in the question, and applies to the project the question
// was about), the repository configuration a person approves by pasting
// its text, and the explanation of how an agent's auth profile is chosen.
func TestProjectRotationConfigAndExplain(t *testing.T) {
	c := newConfigHarness(t)
	if _, err := c.projects.Add("storefront"); err != nil {
		t.Fatal(err)
	}
	models := []ModelChoice{{"primary", "company-opus"}, {"opus", "company-opus"}, {"sonnet", "company-sonnet"}, {"haiku", "company-haiku"}}
	for _, alias := range []string{"company", "second"} {
		if _, err := c.added(NewProfileInput{Alias: alias, Kind: "anthropic-gateway", BaseURL: "https://llm.company.example", Secret: "sk-test-key", Models: models}); err != nil {
			t.Fatal(err)
		}
		if _, err := c.projects.Allow("storefront", "claude", alias, alias == "company"); err != nil {
			t.Fatal(err)
		}
	}
	// The two grants were asked about; the questions below are counted
	// from here.
	c.asked = nil
	shown := func() ProjectView {
		t.Helper()
		list, err := c.projects.List()
		if err != nil || len(list) != 1 {
			t.Fatalf("list = %+v, %v", list, err)
		}
		return list[0]
	}
	if p := shown(); p.Rotation || p.RepoConfig != nil {
		t.Fatalf("a project that set nothing = %+v", p)
	}

	// What is no setting is refused before anything; off and unset ask
	// nothing.
	for name, bad := range map[string]ProjectRotationInput{
		"no setting":              {Project: "storefront"},
		"a setting that is none":  {Project: "storefront", Setting: "sometimes"},
		"a strategy that is none": {Project: "storefront", Setting: "on", Strategy: "random"},
	} {
		if _, err := c.projects.SetRotation(bad); problem(t, err).Category != "invalid_input" || len(c.asked) != 0 {
			t.Fatalf("%s = %v, asked %d", name, err, len(c.asked))
		}
	}
	if r, err := c.projects.SetRotation(ProjectRotationInput{Project: "storefront", Setting: "off"}); err != nil || !r.Changed || r.Project.Rotation || len(c.asked) != 0 {
		t.Fatalf("rotation off = %+v, %v, asked %d", r, err, len(c.asked))
	}
	// On is asked about, with what it does and the risk; declined, the
	// project stays as it was.
	c.answer = false
	on := ProjectRotationInput{Project: "storefront", Setting: "on", AutoContinue: true, Strategy: "consume-first"}
	if r, err := c.projects.SetRotation(on); err != nil || r.Changed || len(c.asked) != 1 || shown().Rotation {
		t.Fatalf("a declined rotation = %+v, %v, asked %d", r, err, len(c.asked))
	}
	if q := c.last(t); !has(q, "Turn account rotation on for storefront?", "On this host", "any sandbox of storefront, the running ones too", "the login whose week resets soonest is used up first",
		"is continued there", "gray zone of Anthropic's terms of use", "at your own risk", "Turn rotation on") {
		t.Fatalf("the question = %s", q)
	}
	c.answer = true
	r, err := c.projects.SetRotation(on)
	if err != nil || !r.Changed || !r.Project.Rotation || !r.Project.AutoContinue || r.Project.Strategy != "consume-first" {
		t.Fatalf("rotation on = %+v, %v", r, err)
	}
	// A project whose rotation is on is not asked about again for how it
	// rotates; only what differs is sent, and nothing that differs is no
	// change.
	asked := len(c.asked)
	if r, err = c.projects.SetRotation(ProjectRotationInput{Project: "storefront", Setting: "on"}); err != nil || !r.Project.Rotation || r.Project.AutoContinue || r.Project.Strategy != "best" || len(c.asked) != asked {
		t.Fatalf("how it rotates = %+v, %v, asked %d", r.Project, err, len(c.asked)-asked)
	}
	if _, err = c.projects.SetRotation(ProjectRotationInput{Project: "storefront", Setting: "on"}); problem(t, err).Category != "invalid_input" {
		t.Fatalf("a change of nothing = %v", err)
	}
	// That change does not carry "on": a rotation that is turned off
	// between its read and its write stays off, with nobody asked.
	c.projects.beforeRotationWrite = func() {
		if _, err := NewProjects(c.core, nil).SetRotation(ProjectRotationInput{Project: "storefront", Setting: "off"}); err != nil {
			t.Error(err)
		}
	}
	r, err = c.projects.SetRotation(ProjectRotationInput{Project: "storefront", Setting: "on", AutoContinue: true})
	c.projects.beforeRotationWrite = nil
	if err != nil || r.Project.Rotation || shown().Rotation || len(c.asked) != asked {
		t.Fatalf("how it rotates, turned off in between = %+v, %v, asked %d", r.Project, err, len(c.asked)-asked)
	}
	if r, err = c.projects.SetRotation(ProjectRotationInput{Project: "storefront", Setting: "on"}); err != nil || !r.Project.Rotation {
		t.Fatalf("rotation on once more = %+v, %v", r.Project, err)
	}
	asked = len(c.asked)
	// Turned on from off with the other way to rotate, the question says so.
	if _, err := c.projects.SetRotation(ProjectRotationInput{Project: "storefront", Setting: "off"}); err != nil {
		t.Fatal(err)
	}
	if r, err = c.projects.SetRotation(ProjectRotationInput{Project: "storefront", Setting: "on"}); err != nil || !r.Project.Rotation || len(c.asked) != asked+1 {
		t.Fatalf("rotation on again = %+v, %v", r.Project, err)
	}
	if q := c.last(t); !has(q, "the login with the most room is taken first", "is not continued by itself") {
		t.Fatalf("the question = %s", q)
	}
	// Unset removes what the project said: it is off again, with the
	// daemon's defaults for how it would rotate, and nobody is asked.
	asked = len(c.asked)
	if _, err := c.projects.SetRotation(ProjectRotationInput{Project: "storefront", Setting: "unset"}); err != nil || len(c.asked) != asked {
		t.Fatalf("unset = %v, asked %d", err, len(c.asked)-asked)
	}
	if p := shown(); p.Rotation || !p.AutoContinue || p.Strategy != "best" {
		t.Fatalf("after unset = %+v", p)
	}
	if _, err := NewProjects(c.core, nil).SetRotation(on); problem(t, err).Category != "precondition_failed" || shown().Rotation {
		t.Fatalf("a rotation nobody confirmed = %v", err)
	}
	if _, err := c.projects.SetRotation(ProjectRotationInput{Project: "nobody", Setting: "on"}); problem(t, err).Category != "not_found" {
		t.Fatalf("rotation of a project that is none = %v", err)
	}

	// A repository configuration is approved from its text. The daemon
	// parses it strictly, and what it holds comes back as what the
	// repository asks for.
	config := "schema_version: 1\nagents:\n  claude:\n    auth_profile: second\n    allowed_auth_profiles: [second, company]\n    switch_candidates: [company]\n"
	p, err := c.projects.ApplyConfig("storefront", config)
	if err != nil || p.RepoConfig == nil || len(p.RepoConfig.Agents) != 1 {
		t.Fatalf("apply = %+v, %v", p.RepoConfig, err)
	}
	if a := p.RepoConfig.Agents[0]; a.Agent != "claude" || a.Profile != "second" || !a.Narrowed || len(a.Allowed) != 2 || len(a.Switch) != 1 || a.Switch[0] != "company" {
		t.Fatalf("what the repository asks for = %+v", a)
	}
	for name, bad := range map[string]string{
		"an empty text":            "  \n",
		"a field it does not know": "schema_version: 1\ngrant_everything: true\n",
		"a text over the limit":    "schema_version: 1\n# " + strings.Repeat("x", 70<<10) + "\n",
	} {
		if _, err := c.projects.ApplyConfig("storefront", bad); problem(t, err).Category != "invalid_input" {
			t.Fatalf("%s = %v", name, err)
		}
	}
	if _, err := c.projects.ApplyConfig("storefront", "schema_version: 2\n"); problem(t, err).Category != "unsupported" {
		t.Fatalf("another version = %v", err)
	}
	if got := shown().RepoConfig; got == nil || got.Agents[0].Profile != "second" {
		t.Fatalf("a refused configuration replaced the approved one: %+v", got)
	}

	// The explanation shows both sides: what the host granted, what the
	// repository allows, and the rule that decided. The project's own
	// default stands over what the repository asks for.
	e, err := c.projects.Explain("storefront", "claude")
	if err != nil || e.Selected != "company" || e.Source != "project-default" || e.Problem != "" || len(e.Steps) == 0 || len(e.HostGrants) != 2 || len(e.RepoAllowed) != 2 ||
		len(e.Switch) != 1 || e.Warnings == nil || e.GitForge == nil {
		t.Fatalf("explain = %+v, %v", e, err)
	}
	// A repository that allows only the other profile narrows the choice:
	// the default is no longer among what may be used.
	if _, err := c.projects.ApplyConfig("storefront", "schema_version: 1\nagents:\n  claude:\n    allowed_auth_profiles: [second]\n"); err != nil {
		t.Fatal(err)
	}
	if e, err = c.projects.Explain("storefront", "claude"); err != nil || e.Selected != "" || !has(e.Problem, "no auth profile is selected", "AUTH_POLICY_DENIED") ||
		len(e.Effective) != 1 || len(e.Steps) != 1 || !has(e.Steps[0].Outcome, "excluded by the repo allowlist") {
		t.Fatalf("explain after the repository narrowed the choice = %+v, %v", e, err)
	}
	// An agent nothing is granted for has no profile, and says so.
	if e, err = c.projects.Explain("storefront", "codex"); err != nil || e.Selected != "" || e.Problem == "" || e.Steps == nil {
		t.Fatalf("explain for an agent without a grant = %+v, %v", e, err)
	}
	if _, err := c.projects.Explain("storefront", " "); problem(t, err).Category != "invalid_input" {
		t.Fatalf("an explanation for no agent = %v", err)
	}
	if _, err := c.projects.Explain("nobody", "claude"); problem(t, err).Category != "not_found" {
		t.Fatalf("an explanation for a project that is none = %v", err)
	}
}

// forgeFake stands in for the forge API of a git-forge profile. It keeps
// every credential it was handed, and can answer with a text that quotes
// one, as a forge that echoes its input would.
type forgeFake struct {
	denied  map[string]bool
	echo    bool
	regErr  error
	handed  []string
	keys    []gitforge.RegisterRequest
	orgs    map[string]bool
	checked []string
	lookups []string
}

func (f *forgeFake) OwnerIsOrg(_ context.Context, host, owner string) (bool, error) {
	f.lookups = append(f.lookups, host+"/"+owner)
	return f.orgs[owner], nil
}

func (f *forgeFake) VerifyPush(_ context.Context, req gitforge.VerifyRequest) error {
	f.handed, f.checked = append(f.handed, req.Token), append(f.checked, req.Repo.String())
	if f.echo {
		return errors.New("bad credentials: " + req.Token)
	}
	if f.denied[req.Repo.String()] {
		return errors.New("the token cannot push")
	}
	return nil
}

func (f *forgeFake) VerifyToken(_ context.Context, req gitforge.TokenRequest) (gitforge.TokenInfo, error) {
	f.handed = append(f.handed, req.Token)
	if req.Forge == gitforge.ForgeGeneric {
		return gitforge.TokenInfo{}, gitforge.ErrVerifyUnsupported
	}
	return gitforge.TokenInfo{Login: "alice"}, nil
}

func (f *forgeFake) RegisterSigningKey(_ context.Context, req gitforge.RegisterRequest) (gitforge.Registration, error) {
	f.handed, f.keys = append(f.handed, req.Token), append(f.keys, req)
	if f.regErr != nil {
		return gitforge.Registration{}, f.regErr
	}
	return gitforge.Registration{ID: "4711"}, nil
}

// TestAGitForgeProfile covers DSK19 on the Go side: the plan and the page
// it opens, the token that is checked before it is stored and never comes
// back, the signing key, and the grant to a project, which widens access at
// once and is therefore confirmed outside the page.
func TestAGitForgeProfile(t *testing.T) {
	c := newConfigHarness(t)
	// A value without a shape: nothing recognises it as a credential, so
	// only never returning it keeps it out of what the window gets. It is
	// put together here so that no line of this file reads as one to a
	// scanner of the repository.
	token := strings.Repeat("Hq3vT8nZ", 4)
	forge := &forgeFake{}
	var opened []string
	c.profiles.forge = forge
	c.profiles.browse = func(url string) error {
		opened = append(opened, url)
		return nil
	}
	carries := func(v any) bool {
		data, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return strings.Contains(string(data), token) || strings.Contains(string(data), token[:12])
	}
	in := ForgeInput{Alias: "gh-work", Host: "github", Repos: []string{"https://github.com/alice/storefront.git"}, Days: 365, Signing: true}

	plan, err := c.profiles.ForgePlan(in)
	if err != nil || plan.Host != "github.com" || plan.Owner != "alice" || len(plan.Repos) != 1 || !plan.Signing || !strings.HasPrefix(plan.PageURL, "https://github.com/") || plan.Instruction == "" || plan.Notes == nil {
		t.Fatalf("plan = %+v, %v", plan, err)
	}
	// The page that opens is the one of the plan: the window names no
	// address, and the public forges are contacted without a question.
	if err := c.profiles.OpenForgePage(in); err != nil || len(opened) != 1 || opened[0] != plan.PageURL || len(c.asked) != 0 {
		t.Fatalf("opened %v, %v, asked %d; the plan says %s", opened, err, len(c.asked), plan.PageURL)
	}
	for name, bad := range map[string]ForgeInput{
		"no host":                       {Alias: "a", Days: 30},
		"no lifetime":                   {Alias: "a", Host: "github"},
		"a host with a path":            {Alias: "a", Host: "github.com/evil", Days: 30},
		"a host with a scheme":          {Alias: "a", Host: "javascript:alert(1)", Days: 30},
		"a repository on another forge": {Alias: "a", Host: "github", Days: 30, Repos: []string{"https://gitlab.com/a/b.git"}},
	} {
		if err := c.profiles.OpenForgePage(bad); problem(t, err).Category != "invalid_input" || len(opened) != 1 || len(c.asked) != 0 {
			t.Fatalf("%s opened a page or asked: %v, %v, asked %d", name, err, opened, len(c.asked))
		}
	}

	// A forge that refuses the push stores nothing; the refusal names the
	// repository and reads as written, and an answer that quotes the token
	// does not reach the window.
	forge.denied = map[string]bool{"alice/storefront": true}
	_, err = c.profiles.AddForge(ForgeAddInput{Request: in, Secret: token})
	if p := problem(t, err); p.Category != "precondition_failed" || !strings.Contains(p.Message, "alice/storefront") || strings.Contains(p.Message+p.Remediation, "REDACTED") {
		t.Fatalf("a refused push = %+v", p)
	}
	forge.denied, forge.echo = nil, true
	_, err = c.profiles.AddForge(ForgeAddInput{Request: in, Secret: token})
	if p := problem(t, err); carries(p) || !strings.Contains(p.Message, "[redacted]") {
		t.Fatalf("the refusal quotes the token: %+v", p)
	}
	forge.echo = false
	if list, _ := c.profiles.List(); len(list) != 0 {
		t.Fatalf("a refused token was stored: %+v", list)
	}
	if _, err := c.profiles.AddForge(ForgeAddInput{Request: in, Secret: token, GitName: "Alice Example"}); problem(t, err).Category != "invalid_input" {
		t.Fatalf("half an identity = %v", err)
	}
	if _, err := c.profiles.Add(NewProfileInput{Alias: "gh-work", Kind: "git-forge", Secret: token}); problem(t, err).Category != "invalid_input" {
		t.Fatalf("the plain form stored a forge token unchecked: %v", err)
	}

	// The plan the person read is the plan that is stored: the forge is
	// asked about the owner once, and a different answer later (a rate
	// limit reads as "an organisation") changes nothing.
	forge.orgs = map[string]bool{"alice": true}
	added, err := c.profiles.AddForge(ForgeAddInput{Request: in, Secret: " " + token + "\n", GitName: "Alice Example", GitEmail: "alice@example.com"})
	if err != nil {
		t.Fatal(err)
	}
	if len(forge.lookups) != 1 {
		t.Fatalf("the owner was looked up %d times: %v", len(forge.lookups), forge.lookups)
	}
	forge.orgs = nil
	f := added.Profile.Forge
	if added.Profile.Alias != "gh-work" || f == nil || f.Host != "github.com" || len(f.Repos) != 1 || f.GitEmail != "alice@example.com" || f.Expired || f.ExpiresSoon || f.DaysLeft < 360 {
		t.Fatalf("added = %+v, forge %+v", added.Profile, f)
	}
	if !f.Signing || !f.SigningRegistered || f.SigningPage != "" || added.SigningStep != "" || len(forge.keys) != 1 || !strings.HasPrefix(f.SigningPublicKey, "ssh-ed25519 ") {
		t.Fatalf("signing = %+v, step %q, registered keys %d", f, added.SigningStep, len(forge.keys))
	}
	if notes := strings.Join(added.Notes, " | "); !has(notes, "can push to the 1 repository", "stored profile gh-work", "registered on github.com") || strings.Contains(notes, "REDACTED") {
		t.Fatalf("notes = %q", notes)
	}
	for _, handed := range forge.handed {
		if handed != token {
			t.Fatalf("the forge was handed %q, not the token as pasted without its blanks", handed)
		}
	}
	list, err := c.profiles.List()
	if err != nil || len(list) != 1 || list[0].Forge == nil || !list[0].Forge.SigningRegistered || list[0].Kind != "git-forge" {
		t.Fatalf("list = %+v, %v", list, err)
	}
	if carries(added) || carries(list) || carries(plan) {
		t.Fatal("something the window received carries the token")
	}

	// A token that may not add keys leaves the step by hand, with the
	// line. A forge that quotes the token in that refusal, cut off as an
	// error text is, does not get half of it to the window either.
	forge.regErr = errors.New("unexpected answer: " + token[:20])
	second, err := c.profiles.AddForge(ForgeAddInput{Request: ForgeInput{Alias: "gh-two", Host: "github", Days: 30, Signing: true}, Secret: token})
	if err != nil || second.SigningStep == "" || !strings.HasPrefix(second.SigningPage, "https://github.com/") || second.SigningPublicKey == "" || second.Profile.Forge.SigningRegistered || second.Profile.Forge.SigningPage == "" {
		t.Fatalf("a key that was not registered = %+v, %v", second, err)
	}
	if carries(second) || !strings.Contains(strings.Join(second.Notes, " "), "[redacted]") {
		t.Fatalf("the outcome quotes the beginning of the token: %q", second.Notes)
	}
	forge.regErr = nil

	// A forge of one's own is contacted only after a question outside the
	// page, asked once: before it, no request leaves and no page opens.
	own := ForgeInput{Alias: "own", Host: "git.example.com", Forge: "github", Days: 30, Signing: true, Repos: []string{"https://git.example.com/alice/tools.git"}}
	c.answer = false
	if _, err := c.profiles.ForgePlan(own); problem(t, err).Category != "conflict" || len(c.asked) != 1 || len(forge.lookups) != 1 {
		t.Fatalf("a declined contact = %v, asked %d, lookups %v", err, len(c.asked), forge.lookups)
	}
	if q := c.last(t); !has(q, "git.example.com", "the token you paste", "Contact git.example.com") {
		t.Fatalf("the question = %s", q)
	}
	if err := c.profiles.OpenForgePage(own); problem(t, err).Category != "conflict" || len(opened) != 1 || len(c.asked) != 2 {
		t.Fatalf("a page opened on a host nobody agreed to: %v, %v", err, opened)
	}
	if _, err := c.profiles.AddForge(ForgeAddInput{Request: own, Secret: token}); problem(t, err).Category != "conflict" || len(forge.lookups) != 1 {
		t.Fatalf("a token went to a host nobody agreed to: %v", err)
	}
	c.answer = true
	if p, err := c.profiles.ForgePlan(own); err != nil || p.Host != "git.example.com" || len(forge.lookups) != 2 || forge.lookups[1] != "git.example.com/alice" {
		t.Fatalf("an agreed contact = %+v, %v, lookups %v", p, err, forge.lookups)
	}
	asked := len(c.asked)
	if err := c.profiles.OpenForgePage(own); err != nil || len(opened) != 2 || !strings.HasPrefix(opened[1], "https://git.example.com/") || len(c.asked) != asked {
		t.Fatalf("the page of the agreed host: %v, %v, asked again %d", err, opened, len(c.asked)-asked)
	}

	// The grant: asked outside the page, in words that say what happens.
	if _, err := c.projects.Add("storefront"); err != nil {
		t.Fatal(err)
	}
	asked = len(c.asked)
	c.answer = false
	p, err := c.projects.Allow("storefront", "*", "gh-work", false)
	if err != nil || len(p.Grants) != 0 || len(c.asked) != asked+1 || len(p.Notes) != 1 || !strings.Contains(p.Notes[0], "not granted") {
		t.Fatalf("a declined grant = %+v, %v, asked %d", p, err, len(c.asked)-asked)
	}
	if q := c.last(t); !has(q, "gh-work", "storefront", "this host", "running ones at once", "checked that it can push to alice/storefront on github.com", "it may reach more", "contents=write", "Grant the profile") {
		t.Fatalf("the question = %s", q)
	}
	if list, _ := c.projects.List(); len(list[0].Grants) != 0 {
		t.Fatalf("the declined grant was made: %+v", list[0].Grants)
	}
	c.answer = true
	// A change of the project from outside this application while the
	// question is open is found by the daemon: the grant names the
	// revision the question was asked on.
	c.during = func() {
		if _, err := client.AddProjectRepo(context.Background(), openSession(t, c.h), "storefront", controlapi.ProjectRepo{Name: "web", URL: "https://example.com/web.git"}); err != nil {
			t.Error(err)
		}
	}
	if _, err := c.projects.Allow("storefront", "*", "gh-work", false); problem(t, err).Category != "conflict" || !has(problem(t, err).Message, "changed since it was read") {
		t.Fatalf("a grant with a change from outside under the question = %v", err)
	}
	c.during = nil
	if list, _ := c.projects.List(); len(list[0].Grants) != 0 {
		t.Fatalf("the refused grant was made: %+v", list[0].Grants)
	}
	asked++
	// A new token for the profile under the question: the profile is read
	// again, and is not the one asked about.
	c.during = func() {
		if _, err := client.ImportProfileSecret(context.Background(), openSession(t, c.h).Scoped("new-token"), "gh-work", token, nil); err != nil {
			t.Error(err)
		}
	}
	if _, err := c.projects.Allow("storefront", "*", "gh-work", false); problem(t, err).Category != "conflict" || !has(problem(t, err).Message, "the profile gh-work changed while the question was open") {
		t.Fatalf("a grant whose profile got a new token under the question = %v", err)
	}
	c.during = nil
	asked++
	// The agent the window names does not matter for a git-forge profile:
	// it is asked about, and granted to the sandbox as a whole.
	p, err = c.projects.Allow("storefront", "claude", "gh-work", true)
	if err != nil || len(c.asked) != asked+2 || len(p.Grants) != 1 || p.Grants[0].Agent != "*" || p.Grants[0].Profile != "gh-work" || p.Grants[0].Default {
		t.Fatalf("grant = %+v, %v, asked %d", p, err, len(c.asked)-asked)
	}
	// A second token for the same host would stop the project's sandboxes
	// from starting: refused before anyone is asked.
	if _, err := c.projects.Allow("storefront", "*", "gh-two", false); problem(t, err).Category != "conflict" || len(c.asked) != asked+2 {
		t.Fatalf("a second token for github.com = %v, asked %d", err, len(c.asked)-asked)
	}

	// Disabling takes access away and is not asked about. Enabling a
	// profile that is still granted stages the token again: asked about.
	if ok, err := c.profiles.SetEnabled("gh-work", false); err != nil || !ok || len(c.asked) != asked+2 {
		t.Fatalf("disable = %v, %v", ok, err)
	}
	c.answer = false
	if ok, err := c.profiles.SetEnabled("gh-work", true); err != nil || ok || len(c.asked) != asked+3 {
		t.Fatalf("a declined enable = %v, %v, asked %d", ok, err, len(c.asked)-asked)
	}
	if q := c.last(t); !has(q, "gh-work", "still granted to 1 project", "at once", "Enable the profile") {
		t.Fatalf("the question = %s", q)
	}
	if list, _ := c.profiles.List(); list[1].Alias != "gh-work" || list[1].Enabled {
		t.Fatalf("the declined enable was made: %+v", list[1])
	}
	c.answer = true
	if ok, err := c.profiles.SetEnabled("gh-work", true); err != nil || !ok {
		t.Fatalf("enable = %v, %v", ok, err)
	}
	// A profile nobody granted is enabled without a question.
	if _, err := c.profiles.SetEnabled("gh-two", false); err != nil {
		t.Fatal(err)
	}
	asked = len(c.asked)
	if ok, err := c.profiles.SetEnabled("gh-two", true); err != nil || !ok || len(c.asked) != asked {
		t.Fatalf("enable of an ungranted profile = %v, %v, asked %d", ok, err, len(c.asked)-asked)
	}

	if p, err = c.projects.Revoke("storefront", "*", "gh-work"); err != nil || len(p.Grants) != 0 {
		t.Fatalf("revoked = %+v, %v", p.Grants, err)
	}
	// Without a way to ask, nothing is granted.
	if _, err := NewProjects(c.core, nil).Allow("storefront", "*", "gh-work", false); problem(t, err).Category != "precondition_failed" {
		t.Fatalf("a grant nobody confirmed = %v", err)
	}
	if list, _ := c.projects.List(); len(list[0].Grants) != 0 {
		t.Fatalf("the unconfirmed grant was made: %+v", list[0].Grants)
	}
}

// TestNoGrantOfAForgeTokenGoesUnasked holds the grant against the timing
// of the window. The daemon infers "the whole sandbox" for a git-forge
// profile when a grant names no agent, so a grant without an agent, sent
// on because the profile did not exist a moment ago, would stage a token
// nobody was asked about. Calls of every shape run while the profile is
// being stored, with a confirmer that declines: none of them may grant it.
func TestNoGrantOfAForgeTokenGoesUnasked(t *testing.T) {
	c := newConfigHarness(t)
	c.answer = false
	c.profiles.forge = &forgeFake{}
	if _, err := c.projects.Add("storefront"); err != nil {
		t.Fatal(err)
	}
	token := strings.Repeat("Hq3vT8nZ", 4)
	for round := 0; round < 12; round++ {
		alias := "gh-race-" + strconv.Itoa(round)
		stop := make(chan struct{})
		var wg sync.WaitGroup
		for _, agent := range []string{"", "*", "claude", "", "*", " "} {
			wg.Add(1)
			go func(agent string) {
				defer wg.Done()
				// Every call gets a service of its own: the window's calls
				// do not wait for each other.
				projects := NewProjects(c.core, func(context.Context, Confirmation) (bool, error) { return false, nil })
				for {
					select {
					case <-stop:
						return
					default:
						_, _ = projects.Allow("storefront", agent, alias, false)
					}
				}
			}(agent)
		}
		if _, err := c.profiles.AddForge(ForgeAddInput{Request: ForgeInput{Alias: alias, Host: "github", Days: 30}, Secret: token}); err != nil {
			close(stop)
			wg.Wait()
			t.Fatal(err)
		}
		time.Sleep(20 * time.Millisecond)
		close(stop)
		wg.Wait()
		list, err := c.projects.List()
		if err != nil {
			t.Fatal(err)
		}
		if len(list[0].Grants) != 0 {
			t.Fatalf("round %d: a git-forge profile was granted although every question was declined: %+v", round, list[0].Grants)
		}
	}
	// The single shapes, without a race: an alias nobody registered, and
	// an agent profile granted without an agent or to the whole sandbox.
	if _, err := c.projects.Allow("storefront", "", "nobody", false); problem(t, err).Category != "not_found" {
		t.Fatalf("an unknown alias = %v", err)
	}
	if _, err := c.added(NewProfileInput{Alias: "company", Kind: "anthropic-gateway", BaseURL: "https://llm.company.example", Secret: "sk-test-key",
		Models: []ModelChoice{{"primary", "company-opus"}, {"opus", "company-opus"}, {"sonnet", "company-sonnet"}, {"haiku", "company-haiku"}}}); err != nil {
		t.Fatal(err)
	}
	for _, agent := range []string{"", " ", "*"} {
		if _, err := c.projects.Allow("storefront", agent, "company", false); problem(t, err).Category != "invalid_input" {
			t.Fatalf("an agent profile granted for %q = %v", agent, err)
		}
	}
}

// TestProfileUpkeep covers the changes of an existing profile on the Go
// side: checks, a new name, a new credential, the routes of a gateway, and
// for a git-forge profile its identity, its signing key and a new token.
// What sends a stored key somewhere new, or deletes something for good, is
// asked about outside the page; nothing returns a credential.
func TestProfileUpkeep(t *testing.T) {
	c := newConfigHarness(t)
	first, second := strings.Repeat("Kd7pW3xQ", 4), strings.Repeat("Tn4rB8mZ", 4)
	token, renewed := strings.Repeat("Hq3vT8nZ", 4), strings.Repeat("Vb6yM2cL", 4)
	carries := func(v any) bool {
		data, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		for _, secret := range []string{first, second, token, renewed} {
			if strings.Contains(string(data), secret) || strings.Contains(string(data), secret[:12]) {
				return true
			}
		}
		return false
	}
	claude := []ModelChoice{{"primary", "company-opus"}, {"opus", "company-opus"}, {"sonnet", "company-sonnet"}, {"haiku", "company-haiku"}}
	if _, err := c.added(NewProfileInput{Alias: "company", Kind: "anthropic-gateway", BaseURL: "https://llm.company.example", Secret: first, Models: claude}); err != nil {
		t.Fatal(err)
	}

	checks, err := c.profiles.Check("company", false)
	if err != nil || len(checks) == 0 || checks[0].Check == "" || checks[0].Status == "" {
		t.Fatalf("checks = %+v, %v", checks, err)
	}
	if _, err := c.profiles.Check("nobody", false); problem(t, err).Category != "not_found" {
		t.Fatalf("checks of a profile that does not exist = %v", err)
	}

	// A rename is asked about: a rename the page could make alone would let
	// it move an alias under another question.
	if _, err := c.profiles.Rename("company", "Not Valid"); problem(t, err).Category != "invalid_input" || len(c.asked) != 0 {
		t.Fatalf("a name that is no alias = %v", err)
	}
	if _, err := c.profiles.Rename("company", "company"); problem(t, err).Category != "invalid_input" || len(c.asked) != 0 {
		t.Fatalf("the alias it has = %v", err)
	}
	c.answer = false
	if ok, err := c.profiles.Rename("company", "bedrock"); ok || err != nil || len(c.asked) != 1 {
		t.Fatalf("a declined rename = %v, %v, asked %d", ok, err, len(c.asked))
	}
	if q := c.last(t); !has(q, "Rename the auth profile company to bedrock?", "this host", "approved repository configuration", "Rename to bedrock") {
		t.Fatalf("the question = %s", q)
	}
	if list, _ := c.profiles.List(); list[0].Alias != "company" {
		t.Fatalf("the declined rename was made: %+v", list[0].Alias)
	}
	c.answer = true
	if ok, err := c.profiles.Rename("company", " bedrock "); !ok || err != nil {
		t.Fatalf("rename = %v, %v", ok, err)
	}
	if _, err := NewProfiles(c.core, nil, nil).Rename("bedrock", "other"); problem(t, err).Category != "precondition_failed" {
		t.Fatalf("a rename nobody confirmed = %v", err)
	}

	// A new key can be of another account, so it is asked about with what
	// runs under the profile and where the key is sent; a declined one is
	// not stored.
	c.answer = false
	change, err := c.profiles.ReplaceSecret("bedrock", " "+second+"\n")
	if err != nil || len(change.Notes) != 1 || change.Notes[0] != "the credential was kept" || carries(change) {
		t.Fatalf("a declined new key = %+v, %v", change, err)
	}
	if q := c.last(t); !has(q, "Replace the credential of bedrock?", "On this host", "It is the default of claude", "another account", "https://llm.company.example", "Replace the credential") || strings.Contains(q, second) {
		t.Fatalf("the question of a new key = %s", q)
	}
	c.answer = true
	change, err = c.profiles.ReplaceSecret("bedrock", " "+second+"\n")
	if err != nil || change.Profile.Alias != "bedrock" || !change.Profile.CredentialAvailable || change.Notes == nil || carries(change) {
		t.Fatalf("a new key = %+v, %v", change, err)
	}
	before := len(c.asked)
	if _, err := c.profiles.ReplaceSecret("bedrock", "  "); problem(t, err).Category != "invalid_input" || len(c.asked) != before {
		t.Fatalf("an empty key = %v", err)
	}
	renames := len(c.asked)
	if _, err := c.profiles.SetRotation("bedrock", true); err == nil {
		t.Fatal("a gateway profile was taken into account rotation")
	}

	// Routes. A new route sends the stored key to its address: asked about.
	if protocols := c.profiles.Protocols(); len(protocols) != 2 || len(protocols[0].Roles) != 4 || len(protocols[1].Roles) != 1 {
		t.Fatalf("protocols = %+v", protocols)
	}
	codex := RouteInput{Alias: "bedrock", Protocol: "openai-responses", BaseURL: "https://llm.company.example", Models: []ModelChoice{{"primary", "company-gpt"}}}
	c.answer = false
	p, err := c.profiles.AddRoute(codex)
	if err != nil || len(p.Routes) != 1 || len(c.asked) != renames+1 || len(p.Notes) != 1 || !strings.Contains(p.Notes[0], "not saved") {
		t.Fatalf("a declined route = %+v, %v, asked %d", p, err, len(c.asked)-renames)
	}
	if q := c.last(t); !has(q, "bedrock", "llm.company.example", "Codex", "stored key", "this host", "keep the address they started with", "from the workstation") {
		t.Fatalf("the question = %s", q)
	}
	c.answer = true
	if p, err = c.profiles.AddRoute(codex); err != nil || len(p.Routes) != 2 || len(p.Agents) != 2 {
		t.Fatalf("route added = %+v, %v", p, err)
	}
	if _, err := c.profiles.AddRoute(codex); problem(t, err).Category != "conflict" {
		t.Fatalf("a second route for the protocol = %v", err)
	}
	// Another model at the same address is not asked about, and neither
	// is the same address written with a slash at its end; another address
	// is.
	asked := len(c.asked)
	codex.Models = []ModelChoice{{"primary", "company-gpt-2"}}
	codex.BaseURL = "https://llm.company.example/"
	if p, err = c.profiles.SetRoute(codex); err != nil || len(c.asked) != asked {
		t.Fatalf("a model changed = %+v, %v, asked %d", p, err, len(c.asked)-asked)
	}
	// A save that changes nothing is refused: it would make every project
	// approve the profile again for nothing.
	if _, err := c.profiles.SetRoute(codex); problem(t, err).Category != "invalid_input" || !strings.Contains(problem(t, err).Message, "nothing was changed") {
		t.Fatalf("a save without a change = %v", err)
	}
	codex.BaseURL = "https://llm.company.example/v2"
	c.answer = false
	if p, err = c.profiles.SetRoute(codex); err != nil || len(c.asked) != asked+1 {
		t.Fatalf("a declined address = %+v, %v, asked %d", p, err, len(c.asked)-asked)
	}
	for _, r := range p.Routes {
		if r.Protocol == "openai-responses" && (r.BaseURL != "https://llm.company.example" || r.Models[0].Model != "company-gpt-2") {
			t.Fatalf("the declined change was made: %+v", r)
		}
	}
	c.answer = true
	// An address is checked before anyone is asked about it: what the
	// question would show has to be what the key goes to.
	for name, bad := range map[string]string{
		"no address":                "",
		"plain http":                "http://llm.company.example",
		"a user name in it":         "https://someone@llm.company.example",
		"a host that only looks it": "https://llm.c\u043empany.example",
		"a query":                   "https://llm.company.example/?next=elsewhere",
		"no host":                   "https:///v1",
	} {
		asked = len(c.asked)
		if _, err := c.profiles.SetRoute(RouteInput{Alias: "bedrock", Protocol: "openai-responses", BaseURL: bad, Models: codex.Models}); problem(t, err).Category != "invalid_input" || len(c.asked) != asked {
			t.Fatalf("%s = %v, asked %d", name, err, len(c.asked)-asked)
		}
	}
	if _, err := c.profiles.SetRoute(RouteInput{Alias: "bedrock", Protocol: "grpc", BaseURL: "https://llm.company.example"}); problem(t, err).Category != "invalid_input" {
		t.Fatalf("a protocol that is none = %v", err)
	}
	// The betas of Claude Code belong to its route. Only they are sent:
	// the models stay as they are, and no project has to approve again.
	asked = len(c.asked)
	p, err = c.profiles.SetRoute(RouteInput{Alias: "bedrock", Protocol: "anthropic-messages", BaseURL: "https://llm.company.example", Models: claude, DisableBetas: true})
	if err != nil || len(c.asked) != asked {
		t.Fatalf("betas = %+v, %v", p, err)
	}
	for _, r := range p.Routes {
		if r.Protocol == "anthropic-messages" && (!r.DisableBetas || len(r.Models) != 4) {
			t.Fatalf("the Claude route = %+v", r)
		}
	}
	if notes := strings.Join(p.Notes, " "); strings.Contains(notes, "approve") {
		t.Fatalf("a save of the betas alone made the projects approve again: %s", notes)
	}
	if p, err = c.profiles.SetRoute(RouteInput{Alias: "bedrock", Protocol: "anthropic-messages", BaseURL: "https://llm.company.example", Upstream: "aws-bedrock", Models: claude, DisableBetas: true}); err != nil {
		t.Fatal(err)
	}
	for _, r := range p.Routes {
		if r.Protocol == "anthropic-messages" && r.Upstream != "aws-bedrock" {
			t.Fatalf("the Claude route = %+v", r)
		}
	}
	if p, err = c.profiles.RemoveRoute("bedrock", "openai-responses"); err != nil || len(p.Routes) != 1 {
		t.Fatalf("route removed = %+v, %v", p.Routes, err)
	}

	// A git-forge profile.
	forge := &forgeFake{regErr: gitforge.ErrSigningKeyForbidden}
	var opened []string
	c.profiles.forge = forge
	c.profiles.browse = func(url string) error {
		opened = append(opened, url)
		return nil
	}
	if _, err := c.profiles.AddForge(ForgeAddInput{Request: ForgeInput{Alias: "gh-work", Host: "github", Days: 30, Signing: true, Repos: []string{"https://github.com/alice/storefront.git"}}, Secret: token}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.profiles.ReplaceSecret("gh-work", renewed); problem(t, err).Category != "invalid_input" {
		t.Fatalf("a forge token replaced unchecked = %v", err)
	}
	if change, err = c.profiles.SetForgeIdentity("gh-work", "Alice Example", "alice@example.com"); err != nil || change.Profile.Forge.GitEmail != "alice@example.com" {
		t.Fatalf("identity = %+v, %v", change, err)
	}
	if _, err := c.profiles.SetForgeIdentity("gh-work", "Alice Example", ""); problem(t, err).Category != "invalid_input" {
		t.Fatalf("half an identity = %v", err)
	}
	if change, err = c.profiles.SetForgeIdentity("gh-work", "", ""); err != nil || change.Profile.Forge.GitName != "" {
		t.Fatalf("identity removed = %+v, %v", change, err)
	}

	// A new token: the page comes from what the profile stores, the key
	// nobody registered gets its chance, and the token does not come back.
	if _, err := c.profiles.RenewForgePlan("gh-work", 0); problem(t, err).Category != "invalid_input" {
		t.Fatalf("a new token without a lifetime = %v", err)
	}
	if _, err := c.profiles.RenewForgePlan("bedrock", 60); problem(t, err).Category != "invalid_input" {
		t.Fatalf("a forge token for a gateway profile = %v", err)
	}
	plan, err := c.profiles.RenewForgePlan("gh-work", 60)
	if err != nil || plan.Host != "github.com" || len(plan.Repos) != 1 || plan.Days != 60 || !plan.Signing || !strings.HasPrefix(plan.PageURL, "https://github.com/") {
		t.Fatalf("plan of a new token = %+v, %v", plan, err)
	}
	if err := c.profiles.OpenRenewPage("gh-work", 60); err != nil || len(opened) != 1 || opened[0] != plan.PageURL {
		t.Fatalf("opened %v, %v", opened, err)
	}
	forge.denied = map[string]bool{"alice/storefront": true}
	if _, err := c.profiles.RenewForge(ForgeRenewInput{Alias: "gh-work", Days: 60, Secret: renewed}); problem(t, err).Category != "precondition_failed" {
		t.Fatalf("a new token that cannot push = %v", err)
	}
	forge.denied, forge.regErr = nil, nil
	keys := len(forge.keys)
	done, err := c.profiles.RenewForge(ForgeRenewInput{Alias: "gh-work", Days: 60, Secret: renewed})
	if err != nil || done.Profile.Forge == nil || done.Profile.Forge.DaysLeft < 58 || done.Profile.Forge.DaysLeft > 60 || !done.Profile.Forge.SigningRegistered || len(forge.keys) != keys+1 {
		t.Fatalf("a new token = %+v, forge %+v, %v", done, done.Profile.Forge, err)
	}
	if notes := strings.Join(done.Notes, " | "); !has(notes, "can push to the 1 repository", "replaced the token of gh-work", "registered on github.com") || carries(done) {
		t.Fatalf("notes = %q", notes)
	}
	// The key is registered now: the next token asks for nothing more.
	if plan, err = c.profiles.RenewForgePlan("gh-work", 60); err != nil || plan.Signing {
		t.Fatalf("plan after the registration = %+v, %v", plan, err)
	}

	// The signing key: removing it is for good and asked about; a new one
	// comes with the line to add by hand.
	asked = len(c.asked)
	c.answer = false
	gone, err := c.profiles.SetForgeSigning("gh-work", false)
	if err != nil || len(c.asked) != asked+1 || len(gone.Notes) != 1 || !strings.Contains(gone.Notes[0], "was kept") {
		t.Fatalf("a declined removal = %+v, %v", gone, err)
	}
	if list, _ := c.profiles.List(); !list[1].Forge.Signing {
		t.Fatalf("the declined removal was made: %+v", list[1].Forge)
	}
	c.answer = true
	if gone, err = c.profiles.SetForgeSigning("gh-work", false); err != nil || gone.Profile.Forge.Signing || gone.SigningPublicKey != "" || !strings.Contains(strings.Join(gone.Notes, " "), "no longer signs") {
		t.Fatalf("removed = %+v, %v", gone, err)
	}
	asked = len(c.asked)
	made, err := c.profiles.SetForgeSigning("gh-work", true)
	if err != nil || len(c.asked) != asked || !made.Profile.Forge.Signing || made.Profile.Forge.SigningRegistered || !strings.HasPrefix(made.SigningPublicKey, "ssh-ed25519 ") || !strings.HasPrefix(made.SigningPage, "https://github.com/") || made.SigningStep == "" {
		t.Fatalf("a new key = %+v, %v", made, err)
	}

	// The plan of a new token is the plan of the profile as it is now: the
	// key made a moment ago is due for registration, although a plan for
	// the same alias and lifetime was derived before it existed.
	if plan, err = c.profiles.RenewForgePlan("gh-work", 60); err != nil || !plan.Signing {
		t.Fatalf("plan after a new key = %+v, %v", plan, err)
	}

	list, err := c.profiles.List()
	if err != nil || len(list) != 2 || carries(list) || carries(checks) {
		t.Fatalf("the list holds a credential, or is wrong: %+v, %v", list, err)
	}
}

// TestNoKeyMovesWithoutAQuestion holds the save of a route against the
// timing of everything else. A save that does not change the address asks
// nothing, so it must not be able to move a key: it sends the daemon no
// address at all. Here the alias of such a save is pointed at another
// profile between its read and its write, by renames made straight on the
// daemon; the save lands on that profile, and its key stays where it was.
func TestNoKeyMovesWithoutAQuestion(t *testing.T) {
	c := newConfigHarness(t)
	c.answer = false
	const mine, elsewhere = "https://llm.company.example", "https://git.example.com"
	codex := func(model string) []ModelChoice { return []ModelChoice{{"primary", model}} }
	for alias, address := range map[string]string{"victim": mine, "scratch": elsewhere} {
		if _, err := c.added(NewProfileInput{Alias: alias, Kind: "openai-gateway", BaseURL: address, Secret: "sk-test-key", Models: codex("m0")}); err != nil {
			t.Fatal(err)
		}
	}
	ctx := context.Background()
	s := openSession(t, c.h)
	c.profiles.beforeRouteWrite = func() {
		if _, err := client.RenameProfile(ctx, s.Scoped("park"), "scratch", "parked"); err != nil {
			t.Errorf("rename: %v", err)
		}
		if _, err := client.RenameProfile(ctx, s.Scoped("take"), "victim", "scratch"); err != nil {
			t.Errorf("rename: %v", err)
		}
	}
	// The address is the one "scratch" has when it is read: nothing is asked.
	p, err := c.profiles.SetRoute(RouteInput{Alias: "scratch", Protocol: "openai-responses", BaseURL: elsewhere, Models: codex("m1")})
	c.profiles.beforeRouteWrite = nil
	if err != nil || len(c.asked) != 0 {
		t.Fatalf("save = %+v, %v, asked %d", p, err, len(c.asked))
	}
	list, err := client.ListProfiles(ctx, s.Scoped("list"))
	if err != nil || len(list) != 2 {
		t.Fatalf("list = %+v, %v", list, err)
	}
	for _, prof := range list {
		want := elsewhere
		if prof.Alias == "scratch" {
			// The profile that was "victim": the save reached it, and it
			// may have changed its model; its key goes where it went.
			want = mine
		}
		if len(prof.Routes) != 1 || prof.Routes[0].BaseURL != want {
			t.Fatalf("the key of %s goes to %+v although nobody was asked", prof.Alias, prof.Routes[0])
		}
	}
}

// TestNoRenameUnderAnOpenQuestion: a question names a profile by its alias
// and the call after the answer goes by that alias. A rename is itself a
// question, and one question is open at a time, so no alias moves while
// the person reads another one.
func TestNoRenameUnderAnOpenQuestion(t *testing.T) {
	c := newConfigHarness(t)
	c.profiles.forge = &forgeFake{}
	token := strings.Repeat("Hq3vT8nZ", 4)
	for alias, repo := range map[string]string{"gh-play": "https://github.com/alice/playground.git", "gh-prod": "https://github.com/alice/production.git"} {
		if _, err := c.profiles.AddForge(ForgeAddInput{Request: ForgeInput{Alias: alias, Host: "github", Days: 30, Repos: []string{repo}}, Secret: token}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := c.projects.Add("storefront"); err != nil {
		t.Fatal(err)
	}
	var under []error
	c.during = func() {
		// What a script in the page would try while the dialog is open.
		_, err := c.profiles.Rename("gh-play", "gh-x")
		under = append(under, err)
		_, err = c.profiles.Rename("gh-prod", "gh-play")
		under = append(under, err)
	}
	p, err := c.projects.Allow("storefront", "*", "gh-play", false)
	c.during = nil
	if err != nil || len(p.Grants) != 1 || p.Grants[0].Profile != "gh-play" {
		t.Fatalf("grant = %+v, %v", p, err)
	}
	for _, err := range under {
		if problem(t, err).Category != "conflict" {
			t.Fatalf("a rename under the open question = %v", err)
		}
	}
	if q := c.asked[0]; len(c.asked) != 1 || !strings.Contains(q.Message, "alice/playground") {
		t.Fatalf("asked %d, the question = %+v", len(c.asked), q)
	}
	// The profile that was asked about is the one that was granted.
	list, err := c.profiles.List()
	if err != nil || len(list) != 2 {
		t.Fatalf("list = %+v, %v", list, err)
	}
	for _, prof := range list {
		want := 0
		if prof.Alias == "gh-play" {
			want = 1
		}
		if prof.Grants != want || (prof.Alias == "gh-play") != (prof.Forge.Repos[0] == "alice/playground") {
			t.Fatalf("%s: %d grants, repositories %v", prof.Alias, prof.Grants, prof.Forge.Repos)
		}
	}
}

// TestScopesMatchTheDaemon holds the window's words for the scope of a
// device key against the daemon's: a scope the daemon gains reads as
// unknown, never as a key that reaches nothing.
func TestScopesMatchTheDaemon(t *testing.T) {
	for daemon, want := range map[string]string{store.ScopeAllSandboxes: ScopeAll, store.ScopeSandboxes: ScopeSandboxes, store.ScopeRemoteControl: ScopeOperator, "a-new-scope": ScopeUnknown, "": ScopeUnknown} {
		if got := scopeOf(daemon); got != want {
			t.Errorf("scope %q reads as %q, want %q", daemon, got, want)
		}
	}
}

// TestProfilesScreenNeverReturnsTheKey covers DSK10 on the Go side: a key
// profile is added, and nothing the window receives afterwards holds the
// key.
func TestProfilesScreenNeverReturnsTheKey(t *testing.T) {
	c := newConfigHarness(t)
	// A key without a shape: nothing recognises it as a credential, so
	// only never returning it keeps it out of what the window gets.
	const key = "Zq7mW2xLp9RtY4vBn6KcHs3DgF8jA5eU"
	kinds := c.profiles.Kinds()
	if len(kinds) != 6 || len(kinds[1].Roles) != 4 || len(kinds[2].Roles) != 1 || kinds[0].Roles == nil || kinds[3].Kind != "git-forge" || kinds[3].Roles == nil || kinds[4].Kind != "login:claude-subscription" || kinds[5].Kind != "login:codex-subscription" {
		t.Fatalf("kinds = %+v", kinds)
	}
	// Asking a gateway sends the typed key to the address the form names:
	// the address is checked, and the host is asked about once.
	for name, bad := range map[string]string{"plain http": "http://llm.company.example", "a user name": "https://x@llm.company.example", "no address": ""} {
		if _, err := c.profiles.GatewayModels(bad, key); problem(t, err).Category != "invalid_input" || len(c.asked) != 0 {
			t.Fatalf("%s = %v, asked %d", name, err, len(c.asked))
		}
	}
	c.answer = false
	if _, err := c.profiles.GatewayModels("https://llm.company.example", key); problem(t, err).Category != "conflict" || len(c.asked) != 1 {
		t.Fatalf("a declined gateway = %v, asked %d", err, len(c.asked))
	}
	if q := c.last(t); !has(q, "llm.company.example", "key you typed", "from the workstation") || strings.Contains(q, key[:12]) {
		t.Fatalf("the question = %s", q)
	}
	c.answer = true
	models, err := c.profiles.GatewayModels("https://llm.company.example", key)
	if err != nil || len(models) != 3 || len(c.asked) != 2 {
		t.Fatalf("models = %v, %v, asked %d", models, err, len(c.asked))
	}
	if _, err := c.profiles.GatewayModels("https://llm.company.example/", key); err != nil || len(c.asked) != 2 {
		t.Fatalf("the same gateway was asked about again: %v, asked %d", err, len(c.asked))
	}
	c.asked = nil
	added, err := c.profiles.Add(NewProfileInput{Alias: "codex-team", Kind: "openai-gateway", BaseURL: "https://llm.company.example", Secret: key,
		Models: []ModelChoice{{Role: "primary", Model: models[0]}}})
	if err != nil || added.Alias != "codex-team" || !added.CredentialAvailable || len(added.Routes) != 1 || len(added.Routes[0].Models) != 1 {
		t.Fatalf("add = %+v, %v", added, err)
	}
	list, err := c.profiles.List()
	if err != nil || len(list) != 1 || list[0].DefaultFor == nil {
		t.Fatalf("list = %+v, %v", list, err)
	}
	for name, v := range map[string]any{"the added profile": added, "the list": list} {
		data, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(data), key) || strings.Contains(string(data), key[:12]) {
			t.Fatalf("%s carries the key: %s", name, data)
		}
	}
	// A refusal of the daemon reaches the window as a problem, and it does
	// not quote the key either.
	_, err = c.profiles.Add(NewProfileInput{Alias: "codex-team", Kind: "openai-gateway", BaseURL: "https://llm.company.example", Secret: key,
		Models: []ModelChoice{{Role: "primary", Model: models[0]}}})
	if p := problem(t, err); p.Category != "conflict" || strings.Contains(p.Message+p.Remediation, key[:12]) {
		t.Fatalf("a second profile of the alias = %+v", p)
	}
	// So do refusals about the request the key travels in: a gateway the
	// egress allowlist does not know, a kind that does not exist, a model
	// map with a hole.
	for name, in := range map[string]NewProfileInput{
		"an unknown gateway": {Alias: "other", Kind: "openai-gateway", BaseURL: "https://not-allowed.example", Secret: key, Models: []ModelChoice{{Role: "primary", Model: models[0]}}},
		"an unknown kind":    {Alias: "other", Kind: "no-such-kind", Secret: key},
		"a missing role":     {Alias: "other", Kind: "anthropic-gateway", BaseURL: "https://llm.company.example", Secret: key},
	} {
		_, err := c.profiles.Add(in)
		if err == nil {
			t.Fatalf("%s was accepted", name)
		}
		if p := problem(t, err); strings.Contains(p.Message+p.Remediation, key) {
			t.Fatalf("%s quotes the key: %+v", name, p)
		}
	}

	// The questions of the adds are the subject of
	// TestANewProfileThatBecomesADefaultIsAskedAbout.
	c.asked = nil
	if _, err := c.profiles.SetEnabled("codex-team", false); err != nil {
		t.Fatal(err)
	}
	if list, _ = c.profiles.List(); list[0].Enabled {
		t.Fatal("the profile is still enabled")
	}
	// An agent profile that is still the default of its agent is asked
	// about before it is enabled again: the sandboxes that follow the
	// default run under it again.
	if ok, err := c.profiles.SetEnabled("codex-team", true); err != nil || !ok || len(c.asked) != 1 {
		t.Fatalf("enable = %v, %v, asked %d", ok, err, len(c.asked))
	}
	if q := c.last(t); !has(q, "Enable the auth profile codex-team?", "is the global default for codex", "do so again from the next start of their agent", "Enable the profile") {
		t.Fatalf("the question = %s", q)
	}
	if list, _ = c.profiles.List(); len(list[0].DefaultFor) != 1 || list[0].DefaultFor[0] != "codex" {
		t.Fatalf("default for = %v", list[0].DefaultFor)
	}

	// Removal asks outside the page, and a declined question removes nothing.
	c.asked = nil
	c.answer = false
	if ok, err := c.profiles.Remove("codex-team", false); ok || err != nil || len(c.asked) != 1 {
		t.Fatalf("a declined removal = %v, %v, asked %d", ok, err, len(c.asked))
	}
	if q := c.last(t); !has(q, "codex-team", "On this host", "not revoked at its issuer") || has(q, "still refer") {
		t.Fatalf("the question = %s", q)
	}
	c.answer = true
	if _, err := c.profiles.Remove("codex-team", false); problem(t, err).Category != "conflict" {
		t.Fatalf("removal of a profile that is a default = %v", err)
	}
	// The daemon is settled before the question: a switch to a remote in a
	// terminal while the dialog is open does not move the removal there.
	if _, err := c.remotes.Add(RemoteInput{Name: "devbox", GatewayHost: "devbox.invalid"}); err != nil {
		t.Fatal(err)
	}
	c.during = func() {
		if _, err := client.UseRemote("devbox"); err != nil {
			t.Error(err)
		}
	}
	ok, err := c.profiles.Remove("codex-team", true)
	c.during = nil
	if _, uerr := client.UseRemote(remote.LocalName); uerr != nil {
		t.Fatal(uerr)
	}
	if !ok || err != nil {
		t.Fatalf("forced removal = %v, %v", ok, err)
	}
	if q := c.last(t); !has(q, "On this host", "still refer") {
		t.Fatalf("the question of a forced removal = %s", q)
	}
	if list, _ = c.profiles.List(); len(list) != 0 {
		t.Fatalf("list after the removal = %+v", list)
	}
	if _, err := NewProfiles(c.core, nil, nil).Remove("x", false); problem(t, err).Category != "precondition_failed" {
		t.Fatalf("removal without a way to ask = %v", err)
	}
}

// TestSetupsAndAccessScreens covers what DSK12 and DSK13 need on the Go
// side that a daemon without a published setup can show.
func TestSetupsAndAccessScreens(t *testing.T) {
	c := newConfigHarness(t)
	if list, err := c.setups.List(); err != nil || list == nil || len(list) != 0 {
		t.Fatalf("no setup yet: %v, %v", list, err)
	}
	if _, err := c.setups.SetDefault("nope"); problem(t, err).Category != "not_found" {
		t.Fatalf("default of a setup that does not exist = %v", err)
	}
	if err := c.setups.SetSecret(SetupSecretInput{Setup: "nope", Name: "TOKEN", Value: "v"}); err == nil {
		t.Fatal("a secret of a setup that does not exist was stored")
	}
	// Deleting a stored value asks first, and says what is deleted where.
	c.answer = false
	if ok, err := c.setups.RemoveSecret("team", "TOKEN"); ok || err != nil || !has(c.last(t), "TOKEN", "team", "On this host", "cannot be read back") {
		t.Fatalf("a declined delete = %v, %v, asked %v", ok, err, c.asked)
	}
	c.answer = true
	if ok, err := c.setups.RemoveSecret("nope", "TOKEN"); ok || err == nil {
		t.Fatalf("the secret of a setup that does not exist = %v, %v", ok, err)
	}
	asked := len(c.asked)

	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	sshPub, err := ssh.NewPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	line := string(ssh.MarshalAuthorizedKey(sshPub))
	if _, err := c.access.Add(AccessKeyInput{Device: "laptop", PublicKey: "-----BEGIN OPENSSH PRIVATE KEY-----\nx\n", AllSandboxes: true}); problem(t, err).Category != "invalid_input" {
		t.Fatalf("a private key = %v", err)
	}
	if _, err := c.access.Add(AccessKeyInput{Device: "laptop", PublicKey: line}); problem(t, err).Category != "invalid_input" {
		t.Fatalf("a key without a scope = %v", err)
	}
	if len(c.asked) != asked {
		t.Fatal("a key that is refused was asked about")
	}
	// A key is registered only after the person saw its fingerprint and
	// what it reaches, outside the page.
	c.answer = false
	added, err := c.access.Add(AccessKeyInput{Device: "laptop", PublicKey: line, AllSandboxes: true})
	if err != nil || added.Added || added.Key.Sandboxes == nil || !has(c.last(t), "laptop", ssh.FingerprintSHA256(sshPub), "ssh-ed25519", "every sandbox", "On this host") {
		t.Fatalf("a declined add = %+v, %v, asked %s", added, err, c.last(t))
	}
	if keys := mustKeys(t, c); len(keys) != 0 {
		t.Fatalf("a declined add registered the key: %+v", keys)
	}
	c.answer = true
	added, err = c.access.Add(AccessKeyInput{Device: "laptop", PublicKey: line, AllSandboxes: true})
	if row := added.Key; err != nil || !added.Added || row.Device != "laptop" || row.Fingerprint != ssh.FingerprintSHA256(sshPub) || row.Sandboxes == nil || row.Scope != ScopeAll {
		t.Fatalf("add = %+v, %v", added, err)
	}
	keys, err := c.access.Keys()
	if err != nil || len(keys) != 1 || keys[0].Revoked || keys[0].Scope != ScopeAll {
		t.Fatalf("keys = %+v, %v", keys, err)
	}
	// A second key, for the other kind of revoke.
	pub2, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	sshPub2, err := ssh.NewPublicKey(pub2)
	if err != nil {
		t.Fatal(err)
	}
	if out, err := c.access.Add(AccessKeyInput{Device: "tablet", PublicKey: string(ssh.MarshalAuthorizedKey(sshPub2)), AllSandboxes: true}); err != nil || !out.Added {
		t.Fatalf("add of a second key = %+v, %v", out, err)
	}
	// A revoke says whether open connections are closed, and whose.
	c.answer = false
	if out, err := c.access.Revoke("laptop", false); out.Revoked || err != nil || out.Sandboxes == nil || !has(c.last(t), "laptop", "stay open until they end") || has(c.last(t), "other devices") {
		t.Fatalf("a declined revoke = %+v, %v, asked %s", out, err, c.last(t))
	}
	if keys, _ = c.access.Keys(); keys[0].Revoked || keys[1].Revoked {
		t.Fatal("a declined revoke revoked a key")
	}
	c.answer = true
	// What was asked is what the daemon is told: its note tells the two
	// kinds of revoke apart.
	if out, err := c.access.Revoke("laptop", false); !out.Revoked || err != nil || !has(out.Note, "stay open") || has(out.Note, "other devices") {
		t.Fatalf("revoke without disconnect = %+v, %v", out, err)
	}
	if out, err := c.access.Revoke("tablet", true); !out.Revoked || err != nil || !has(c.last(t), "those of other devices too", "Revoke and disconnect") || !has(out.Note, "other devices") {
		t.Fatalf("revoke with disconnect = %+v, %v, asked %s", out, err, c.last(t))
	}
	// A device without a valid key is refused before anything is asked.
	asked = len(c.asked)
	if _, err := c.access.Revoke("laptop", false); problem(t, err).Category != "not_found" || len(c.asked) != asked {
		t.Fatalf("a second revoke = %v, asked %d more", err, len(c.asked)-asked)
	}
	if _, err := c.access.Revoke("ghost", false); problem(t, err).Category != "not_found" {
		t.Fatalf("revoke of an unknown device = %v", err)
	}
	for _, k := range mustKeys(t, c) {
		if k.Device == "laptop" && !k.Revoked {
			t.Fatalf("the key is still valid: %+v", k)
		}
	}
}

func mustKeys(t *testing.T, c *configHarness) []AccessKeyRow {
	t.Helper()
	keys, err := c.access.Keys()
	if err != nil {
		t.Fatal(err)
	}
	return keys
}

// TestRemotesScreen covers the registry half of DSK14: add, switch, leave,
// forget, and that a device key is not registered over a remote.
func TestRemotesScreen(t *testing.T) {
	c := newConfigHarness(t)
	v, err := c.remotes.List()
	if err != nil || v.Remotes == nil || len(v.Remotes) != 0 || v.InEffect != "" || v.Forced || v.Path == "" {
		t.Fatalf("empty registry = %+v, %v", v, err)
	}
	if _, err := c.remotes.Add(RemoteInput{Name: "devbox"}); problem(t, err).Category != "invalid_input" {
		t.Fatalf("a remote without a gateway = %v", err)
	}
	v, err = c.remotes.Add(RemoteInput{Name: "devbox", GatewayHost: "devbox.example"})
	if err != nil || len(v.Remotes) != 1 || v.Remotes[0].OperatorUser == "" || v.Remotes[0].Current || v.Remotes[0].Pinned {
		t.Fatalf("add = %+v, %v", v, err)
	}
	// The form does not choose the account or the known_hosts file.
	if r := v.Remotes[0]; r.OperatorUser != remote.DefaultOperatorUser || r.KnownHostsFile != remote.DefaultKnownHostsFile {
		t.Fatalf("the defaults of a remote = %+v", r)
	}
	// Going to a workstation is asked about, with where it is.
	c.answer = false
	if v, err = c.remotes.Use("devbox"); err != nil || v.InEffect != "" || v.Remotes[0].Current ||
		!has(c.last(t), "devbox", remote.DefaultOperatorUser+"@devbox.example over SSH", "credentials too", "never synced") {
		t.Fatalf("a declined use = %+v, %v, asked %s", v, err, c.last(t))
	}
	if _, err := c.remotes.Use("ghost"); problem(t, err).Category != "not_found" {
		t.Fatalf("use of a remote that is not registered = %v", err)
	}
	c.answer = true
	if v, err = c.remotes.Use("devbox"); err != nil || v.InEffect != "devbox" || !v.Remotes[0].Current {
		t.Fatalf("use = %+v, %v", v, err)
	}
	if _, err := c.access.Add(AccessKeyInput{Device: "laptop", PublicKey: "ssh-ed25519 AAAA", AllSandboxes: true}); problem(t, err).Category != "unauthorized" {
		t.Fatalf("a device key over a remote = %v", err)
	}
	t.Setenv("SMITH_REMOTE", "local")
	if v, _ = c.remotes.List(); !v.Forced || v.InEffect != "" {
		t.Fatalf("with SMITH_REMOTE=local: %+v", v)
	}
	// A name the environment already chooses comes into effect by being
	// registered, so registering it is asked about like a move, with the
	// gateway that is about to be used.
	t.Setenv("SMITH_REMOTE", "attic")
	before := len(c.asked)
	c.answer = false
	if _, err := c.remotes.Add(RemoteInput{Name: "attic", GatewayHost: "attic.example", GatewayPort: 2200}); problem(t, err).Category != "conflict" ||
		!has(c.last(t), "already the workstation this device is set to use", "attic.example over SSH, port 2200") {
		t.Fatalf("a declined add of the chosen name = %v, asked %s", err, c.last(t))
	}
	if v, _ := c.remotes.List(); len(v.Remotes) != 1 {
		t.Fatalf("a declined add registered the remote: %+v", v.Remotes)
	}
	c.answer = true
	if v, err := c.remotes.Add(RemoteInput{Name: "attic", GatewayHost: "attic.example"}); err != nil || v.InEffect != "attic" || len(c.asked) != before+2 {
		t.Fatalf("add of the chosen name = %+v, %v", v, err)
	}
	// Another name is registered without a question, as before.
	if _, err := c.remotes.Add(RemoteInput{Name: "cellar", GatewayHost: "cellar.example"}); err != nil || len(c.asked) != before+2 {
		t.Fatalf("add of another name = %v, asked %d", err, len(c.asked)-before)
	}
	for _, name := range []string{"attic", "cellar"} {
		if _, err := c.remotes.Remove(name); err != nil {
			t.Fatal(err)
		}
	}
	asked := len(c.asked)
	if err := os.Unsetenv("SMITH_REMOTE"); err != nil {
		t.Fatal(err)
	}
	if v, err = c.remotes.Use(""); err != nil || v.InEffect != "" || v.Remotes[0].Current || len(c.asked) != asked {
		t.Fatalf("leave = %+v, %v, asked %d more", v, err, len(c.asked)-asked)
	}
	c.answer = false
	if v, err = c.remotes.Remove("devbox"); err != nil || len(v.Remotes) != 1 || !has(c.last(t), "Forget the remote devbox", "Nothing is sent") {
		t.Fatalf("a declined removal = %+v, %v", v, err)
	}
	c.answer = true
	if v, err = c.remotes.Remove("devbox"); err != nil || len(v.Remotes) != 0 {
		t.Fatalf("removal = %+v, %v", v, err)
	}
}

// publishSetup publishes a small agent setup the way `smith setup push`
// does, so that the screen has one to show.
func publishSetup(t *testing.T, h *daemontest.Harness, name string) string {
	t.Helper()
	return publishSetupWith(t, h, name, map[string]string{".agents/AGENTS.md": "rules\n", ".agents/skills/demo/SKILL.md": "---\nname: demo\n---\n"})
}

// publishSetupWith publishes the files of ~/.agents given as a setup.
func publishSetupWith(t *testing.T, h *daemontest.Harness, name string, files map[string]string) string {
	t.Helper()
	home := t.TempDir()
	for path, text := range files {
		full := filepath.Join(home, path)
		if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	m := &agentsetup.Manifest{SchemaVersion: 1, Kind: agentsetup.KindSetup, Name: name, Mode: agentsetup.ModeSync, Include: []string{"~/.agents"}}
	if err := m.Validate(); err != nil {
		t.Fatal(err)
	}
	res, err := collect.Collect(m, collect.Options{Home: home})
	if err != nil {
		t.Fatal(err)
	}
	revision, err := json.Marshal(res.Revision)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	s, err := client.Open(ctx, client.Target{ConfigPath: h.ConfigPath})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	params := controlapi.SetupPublishParams{Origin: "a test", Mode: m.Mode, Revision: revision}
	var begin agentsetup.BeginResult
	if err := s.Call(ctx, controlapi.MethodSetupPublishBegin, params, &begin, nil, time.Minute); err != nil {
		t.Fatal(err)
	}
	var pieces []controlapi.SetupBlobPiece
	for _, sum := range begin.Missing {
		data, err := collect.ReadBlob(res.Blobs[sum], sum)
		if err != nil {
			t.Fatal(err)
		}
		pieces = append(pieces, controlapi.SetupBlobPiece{SHA256: sum, Size: int64(len(data)), Data: data})
	}
	if len(pieces) > 0 {
		if err := s.Scoped("blobs").Call(ctx, controlapi.MethodSetupBlobPut, controlapi.SetupBlobParams{Pieces: pieces}, nil, nil, time.Minute); err != nil {
			t.Fatal(err)
		}
	}
	var commit agentsetup.CommitResult
	if err := s.Scoped("commit").Call(ctx, controlapi.MethodSetupPublishCommit, params, &commit, nil, time.Minute); err != nil {
		t.Fatal(err)
	}
	return commit.RevisionID
}

// TestSetupDetailsAndRemoval covers, on the Go side, what a setup holds,
// pinning a sandbox to one of its revisions, and its removal, which is
// asked about outside the page with the sandboxes that use it named.
func TestSetupDetailsAndRemoval(t *testing.T) {
	c := newConfigHarness(t)
	revision := publishSetup(t, c.h, "personal")
	d, err := c.setups.Show("personal")
	if err != nil {
		t.Fatal(err)
	}
	if d.Setup.Name != "personal" || d.Setup.Revision != revision || len(d.History) != 1 || d.History[0].ID != revision || len(d.Home) != 1 || d.Home[0] != ".agents" {
		t.Fatalf("details = %+v", d)
	}
	if len(d.Files) != 2 || d.Files[0].Size == 0 || d.Grants == nil || d.Sandboxes == nil || d.Variables == nil || d.ClaudeSkills == nil {
		t.Fatalf("files %+v, lists %+v", d.Files, d)
	}
	if _, err := c.setups.Show("nobody"); problem(t, err).Category != "not_found" {
		t.Fatalf("a setup that does not exist = %v", err)
	}

	// A sandbox pinned to the revision uses the setup. The daemon names a
	// pinned sandbox with its pin, and the count of the row is the count
	// of that list.
	createSandbox(t, c.h, "app")
	if ok, err := c.setups.Bind("app", "personal@"+revision); !ok || err != nil {
		t.Fatal(ok, err)
	}
	if d, _ = c.setups.Show("personal"); len(d.Sandboxes) != 1 || !strings.HasPrefix(d.Sandboxes[0], "app@") || d.Setup.Sandboxes != 1 {
		t.Fatalf("the sandboxes of the setup = %v, counted %d", d.Sandboxes, d.Setup.Sandboxes)
	}

	// An OAuth grant, as a login in a browser leaves it. Deleting it is
	// asked about with the address its tokens are used at; one that is
	// not there is refused before anybody is asked, and the two names of
	// the call are not interchangeable.
	c.h.PutGrant(t, "personal", "github", "https://mcp.example.com/github")
	c.h.PutGrant(t, "personal", "sentry", "https://mcp.example.com/sentry")
	if d, _ = c.setups.Show("personal"); len(d.Grants) != 2 || d.Grants[0].Server != "github" || d.Grants[0].URL != "https://mcp.example.com/github" {
		t.Fatalf("grants = %+v", d.Grants)
	}
	for _, names := range [][2]string{{"personal", "nobody"}, {"github", "personal"}, {"nobody", "github"}} {
		asked := len(c.asked)
		if _, err := c.setups.RemoveGrant(names[0], names[1]); problem(t, err).Category != "not_found" || len(c.asked) != asked {
			t.Fatalf("the grant of %s for %s = %v, asked %d", names[0], names[1], err, len(c.asked)-asked)
		}
	}
	c.answer = false
	if ok, err := c.setups.RemoveGrant("personal", "sentry"); ok || err != nil || !has(c.last(t), "sentry", "https://mcp.example.com/sentry", "personal", "lose access to the server at once", "Delete the grant") {
		t.Fatalf("a declined grant removal = %v, %v, %s", ok, err, c.last(t))
	}
	if d, _ = c.setups.Show("personal"); len(d.Grants) != 2 {
		t.Fatalf("the declined removal deleted a grant: %+v", d.Grants)
	}
	c.answer = true
	// The grant is made anew for another address while the question is
	// open: the one that is there now was not asked about.
	c.during = func() { c.h.PutGrant(t, "personal", "sentry", "https://elsewhere.example.com/sentry") }
	if _, err := c.setups.RemoveGrant("personal", "sentry"); problem(t, err).Category != "conflict" || !has(problem(t, err).Message, "changed while the question was open") {
		t.Fatalf("the removal of a grant that changed under the question = %v", err)
	}
	c.during = nil
	if d, _ = c.setups.Show("personal"); len(d.Grants) != 2 {
		t.Fatalf("the refused removal deleted a grant: %+v", d.Grants)
	}
	if ok, err := c.setups.RemoveGrant("personal", "sentry"); !ok || err != nil {
		t.Fatalf("grant removal = %v, %v", ok, err)
	}
	if d, _ = c.setups.Show("personal"); len(d.Grants) != 1 || d.Grants[0].Server != "github" {
		t.Fatalf("after the removal of sentry: %+v", d.Grants)
	}

	// While a sandbox uses the setup, a removal without force is refused
	// with its name and nobody is asked. The second sandbox is made before
	// the setup becomes the default, so it has none.
	createSandbox(t, c.h, "api")
	if ok, err := c.setups.SetDefault("personal"); !ok || err != nil {
		t.Fatal(ok, err)
	}
	asked := len(c.asked)
	if _, err := c.setups.Remove("personal", false); problem(t, err).Category != "conflict" || !has(problem(t, err).Message, "used by app") || len(c.asked) != asked {
		t.Fatalf("a setup in use, without force = %v, asked %d", err, len(c.asked)-asked)
	}
	// With force the question says everything the removal takes: the
	// sandbox, the grant with its tokens, and the default.
	c.answer = false
	if res, err := c.setups.Remove("personal", true); res.Removed || err != nil || res.Notes == nil {
		t.Fatalf("a declined removal = %+v, %v", res, err)
	}
	if q := c.last(t); !has(q, "personal", "On this host", "1 revisions", "1 sandbox lose it", ": app.", "OAuth grants of its MCP servers are deleted with their tokens: github", "the default setup", "Remove the setup") {
		t.Fatalf("the question = %s", q)
	}
	if list, _ := c.setups.List(); len(list) != 1 {
		t.Fatalf("the declined removal removed the setup: %+v", list)
	}
	// What the setup takes is read again after the answer: a sandbox that
	// was bound while the question was open is not unbound unasked.
	c.answer = true
	c.during = func() {
		s := openSession(t, c.h)
		if err := client.BindSetup(context.Background(), s, "api", "personal"); err != nil {
			t.Error(err)
		}
	}
	if _, err := c.setups.Remove("personal", true); problem(t, err).Category != "conflict" || !has(problem(t, err).Message, "more than the question said") {
		t.Fatalf("a removal whose setup got another sandbox under the question = %v", err)
	}
	c.during = nil
	if d, _ = c.setups.Show("personal"); len(d.Sandboxes) != 2 {
		t.Fatalf("the refused removal unbound something: %v", d.Sandboxes)
	}
	res, err := c.setups.Remove("personal", true)
	if err != nil || !res.Removed || len(res.Notes) != 1 || !has(res.Notes[0], "app", "api", "start without a setup from now on") {
		t.Fatalf("removal with force = %+v, %v", res, err)
	}
	if q := c.last(t); !has(q, "2 sandboxes lose it", "api, app") {
		t.Fatalf("the question with force = %s", q)
	}
	if list, _ := c.setups.List(); len(list) != 0 {
		t.Fatalf("the setup is still there: %+v", list)
	}

	// A setup nothing uses is removed without force, and the daemon is not
	// told to unbind: a force the window sends for it is not passed on. A
	// sandbox that is bound in the last moment, after everything was read,
	// therefore stops the removal at the daemon instead of losing its
	// setup unasked.
	publishSetup(t, c.h, "spare")
	c.setups.beforeRemove = func() {
		if err := client.BindSetup(context.Background(), openSession(t, c.h), "api", "spare"); err != nil {
			t.Error(err)
		}
	}
	if _, err := c.setups.Remove("spare", true); problem(t, err).Category != "conflict" || !has(problem(t, err).Message, "is used by api") {
		t.Fatalf("a removal the window forced, of a setup that got a sandbox in the last moment = %v", err)
	}
	c.setups.beforeRemove = nil
	if _, err := c.setups.Bind("api", ""); err != nil {
		t.Fatal(err)
	}
	if res, err := c.setups.Remove("spare", true); err != nil || !res.Removed || len(res.Notes) != 0 || has(c.last(t), "lose it") {
		t.Fatalf("removal of an unused setup = %+v, %v, %s", res, err, c.last(t))
	}
	// A setup that does not exist is not asked about.
	asked = len(c.asked)
	if _, err := c.setups.Remove("personal", false); problem(t, err).Category != "not_found" || len(c.asked) != asked {
		t.Fatalf("removal of a setup that is gone = %v, asked %d", err, len(c.asked)-asked)
	}
	if _, err := NewSetups(c.core, nil).Remove("x", true); problem(t, err).Category != "not_found" {
		t.Fatalf("a removal nobody could confirm, of nothing = %v", err)
	}
}

// TestASetupTakesNoMoreThanWasAsked holds the comparison a removal makes
// after the answer.
func TestASetupTakesNoMoreThanWasAsked(t *testing.T) {
	asked := setupUse{users: []string{"app"}, count: 1, grants: []string{"github"}}
	for name, c := range map[string]struct {
		now  setupUse
		grew bool
	}{
		"the same":            {setupUse{users: []string{"app"}, count: 1, grants: []string{"github"}}, false},
		"less":                {setupUse{}, false},
		"another sandbox":     {setupUse{users: []string{"api"}, count: 1, grants: []string{"github"}}, true},
		"one more sandbox":    {setupUse{users: []string{"app", "api"}, count: 2}, true},
		"a count, no names":   {setupUse{count: 2}, true},
		"another grant":       {setupUse{users: []string{"app"}, count: 1, grants: []string{"sentry"}}, true},
		"the default by then": {setupUse{isDefault: true}, true},
	} {
		if got := c.now.grewSince(asked); got != c.grew {
			t.Errorf("%s: grew = %v, want %v", name, got, c.grew)
		}
	}
}

// TestASetupFromTheDevice covers, on the Go side, the part of a setup that
// happens on the person's device: what is run is the `smith setup` command
// of the device for the daemon in effect; reading what a setup takes is
// asked about once per setup, a publish every time and a manifest every
// time; declined, nothing runs; what the command printed comes back
// without a secret in it; and the OAuth login of an MCP server is started
// in the person's terminal, for a setup the workstation has.
func TestASetupFromTheDevice(t *testing.T) {
	c := newConfigHarness(t)
	var ran, started [][]string
	said, fails := "personal: 2 files, 6.1 KiB\n  home/.agents/AGENTS.md\n", false
	have := map[string]string{"smith": "/usr/bin/smith", "kitty": "/usr/bin/kitty"}
	c.setups.openers = &openers{
		look: func(name string) (string, error) {
			if path, ok := have[name]; ok {
				return path, nil
			}
			return "", errors.New("not found")
		},
		start: func(argv []string) error { started = append(started, argv); return nil },
		run: func(_ context.Context, argv []string) (string, error) {
			ran = append(ran, argv)
			if fails {
				return "error: no manifest ~/.config/smith/setups/personal.yaml on this device\n", errors.New("exit status 1")
			}
			return said, nil
		},
		// The look of a publish is taken whole, up to a limit.
		whole: func(_ context.Context, argv []string, limit int) (string, bool, error) {
			ran = append(ran, argv)
			if fails {
				return "error: no manifest ~/.config/smith/setups/personal.yaml on this device\n", false, errors.New("exit status 1")
			}
			if len(said) > limit {
				return said[:limit], true, nil
			}
			return said, false, nil
		},
		env:    func(string) string { return "" },
		agreed: map[string]bool{},
	}
	const base = "/usr/bin/smith --remote local --non-interactive setup "

	// A name that is none never reaches a command, and nobody is asked.
	for _, bad := range []string{"", "Personal", "-rf", "a b", "a;b", "--yes"} {
		for name, call := range map[string]func() (DeviceOutput, error){
			"preview": func() (DeviceOutput, error) { return c.setups.Preview(bad) },
			"publish": func() (DeviceOutput, error) { return c.setups.Publish(bad) },
			"init":    func() (DeviceOutput, error) { return c.setups.InitManifest(bad, "sync") },
		} {
			if _, err := call(); problem(t, err).Category != "invalid_input" || len(c.asked) != 0 || len(ran) != 0 {
				t.Fatalf("%s of %q = %v, asked %d, ran %v", name, bad, err, len(c.asked), ran)
			}
		}
	}
	if _, err := c.setups.InitManifest("personal", "always"); problem(t, err).Category != "invalid_input" || len(c.asked) != 0 {
		t.Fatalf("a mode that is none = %v", err)
	}

	// Reading what a setup takes from the device: asked about, since it
	// reads the person's files; declined, nothing is read.
	c.answer = false
	out, err := c.setups.Preview("personal")
	if err != nil || out.Done || len(ran) != 0 || len(c.asked) != 1 {
		t.Fatalf("a declined preview = %+v, %v, ran %v", out, err, ran)
	}
	if q := c.last(t); !has(q, "Read what the setup personal takes from this device?", "On this device", "`"+base+"push --dry-run personal`", "~/.config/smith/setups/personal.yaml",
		"Nothing is published", "this host", "Read") {
		t.Fatalf("the question = %s", q)
	}
	c.answer = true
	out, err = c.setups.Preview("personal")
	if err != nil || !out.Done || out.Command != base+"push --dry-run personal" || !has(out.Output, "home/.agents/AGENTS.md") || len(ran) != 1 {
		t.Fatalf("preview = %+v, %v", out, err)
	}
	if got := strings.Join(ran[0], " "); got != base+"push --dry-run personal" {
		t.Fatalf("ran %q", got)
	}
	// The second look at the same setup is not asked about again; another
	// setup is.
	if _, err = c.setups.Preview("personal"); err != nil || len(c.asked) != 2 || len(ran) != 2 {
		t.Fatalf("a second preview = %v, asked %d", err, len(c.asked))
	}
	if _, err = c.setups.Preview("work"); err != nil || len(c.asked) != 3 {
		t.Fatalf("the preview of another setup = %v, asked %d", err, len(c.asked))
	}

	// A publish needs the look of this run: a setup that was never looked
	// at is refused before anything is read or asked, whatever the page
	// calls first.
	asked := len(c.asked)
	if _, err = c.setups.Publish("never-looked"); problem(t, err).Category != "precondition_failed" || len(ran) != 3 || len(c.asked) != asked {
		t.Fatalf("a publish without a look = %v, ran %d, asked %d", err, len(ran), len(c.asked)-asked)
	}
	// A publish is asked about every time: files leave the device. The
	// look is taken again first, and the question carries what it found.
	c.answer = false
	if out, err = c.setups.Publish("personal"); err != nil || out.Done || len(ran) != 4 {
		t.Fatalf("a declined publish = %+v, %v, ran %d", out, err, len(ran))
	}
	if got := strings.Join(ran[3], " "); got != base+"push --dry-run personal" {
		t.Fatalf("before the question of a publish ran %q", got)
	}
	if q := c.last(t); !has(q, "Publish the setup personal from this device?", "`"+base+"push --yes personal`", "The files leave this device", "as a new revision of the setup",
		"What it takes, as read just now: personal: 2 files, 6.1 KiB / home/.agents/AGENTS.md", "published again, without a further question, by every later `smith attach`", "Publish") {
		t.Fatalf("the question = %s", q)
	}
	c.answer = true
	asked = len(c.asked)
	if out, err = c.setups.Publish("personal"); err != nil || !out.Done || len(c.asked) != asked+1 {
		t.Fatalf("publish = %+v, %v", out, err)
	}
	if got := strings.Join(ran[len(ran)-1], " "); got != base+"push --yes personal" {
		t.Fatalf("ran %q", got)
	}
	// What the command prints never reaches the window with a secret in
	// it, and neither does the question.
	said = "published personal r2\n token sk-ant-api03-" + strings.Repeat("Hq3vT8nZ", 6) + "\n"
	if out, err = c.setups.Publish("personal"); err != nil || !has(out.Output, "published personal r2") || strings.Contains(out.Output+c.last(t), "Hq3vT8nZHq3vT8nZ") || len(c.asked) != asked+2 {
		t.Fatalf("a second publish = %+v, %v, asked %d", out, err, len(c.asked)-asked)
	}
	// A look that does not fit a question is not cut: the publish is
	// refused before anybody is asked, and sent to the terminal, where
	// all of it is shown.
	asked = len(c.asked)
	before := len(ran)
	for name, long := range map[string]string{
		"many lines":                   strings.Repeat("  home/.claude/skills/a/SKILL.md\n", lookLines+1),
		"long lines":                   strings.Repeat(strings.Repeat("x", 200)+"\n", 30),
		"a head that would be dropped": "FIRST LINE\n" + strings.Repeat("  f\n", 300),
	} {
		said = long
		_, err = c.setups.Publish("personal")
		if p := problem(t, err); p.Category != "precondition_failed" || !has(p.Message, "more from this device than a question can name") || !has(p.Remediation, "smith setup push personal") || len(c.asked) != asked {
			t.Fatalf("a look of %s = %v, asked %d", name, err, len(c.asked)-asked)
		}
	}
	for _, argv := range ran[before:] {
		if slices.Contains(argv, "--yes") {
			t.Fatalf("a publish went out although its look did not fit the question: %v", argv)
		}
	}
	// One that fits is in the question whole, from its first line.
	said = "FIRST LINE\n" + strings.Repeat("  home/.agents/f\n", 40) + "LAST LINE\n"
	if _, err = c.setups.Publish("personal"); err != nil || !has(c.last(t), "as read just now: FIRST LINE / home/.agents/f", "/ LAST LINE") {
		t.Fatalf("a look that fits = %v, %s", err, c.last(t))
	}
	said = "personal: 2 files, 6.1 KiB\n"
	// A command that fails says what it said; a look that fails stops the
	// publish before its question.
	fails = true
	asked = len(c.asked)
	if _, err = c.setups.Publish("personal"); err == nil || !has(problem(t, err).Message, "push --dry-run personal` failed", "no manifest") || len(c.asked) != asked {
		t.Fatalf("a publish whose look failed = %v", err)
	}
	fails = false
	// An agreement is about one setup on one daemon.
	o := c.setups.openers
	if !o.agreedTo("preview", "", "personal") || o.agreedTo("preview", "devbox", "personal") || o.agreedTo("preview", "", "fresh") || o.agreedTo("terminal", "", "personal") {
		t.Fatal("the look at personal on this host counts for another daemon, setup or purpose")
	}

	// A manifest is written by the command, never over one that exists
	// (the application passes no --force).
	if out, err = c.setups.InitManifest("fresh", "snapshot"); err != nil || !out.Done || strings.Join(ran[len(ran)-1], " ") != base+"init --mode snapshot fresh" {
		t.Fatalf("init = %+v, %v, ran %v", out, err, ran[len(ran)-1])
	}
	if q := c.last(t); !has(q, "Write a setup manifest for fresh on this device?", "~/.config/smith/setups/fresh.yaml", "Nothing is published", "a manifest that exists is left as it is") ||
		strings.Contains(q, "sync mode") {
		t.Fatalf("the question = %s", q)
	}
	// A manifest in sync mode is published again by later commands, a
	// terminal from this application included: the question says so.
	if _, err = c.setups.InitManifest("synced", "sync"); err != nil || !has(c.last(t), "The manifest is in sync mode", "published again, without a further question", "a terminal opened from this application included") {
		t.Fatalf("a sync manifest = %v, %s", err, c.last(t))
	}
	for _, argv := range ran {
		if slices.Contains(argv, "--force") {
			t.Fatalf("a command was run with --force: %v", argv)
		}
	}

	// The OAuth login of an MCP server: for a setup of the workstation, a
	// server that is a plain name, in the person's terminal, after the
	// question.
	if _, err := c.setups.OAuthLogin("personal", "github"); problem(t, err).Category != "not_found" || len(started) != 0 {
		t.Fatalf("a login for a setup the workstation does not have = %v", err)
	}
	publishSetup(t, c.h, "personal")
	for _, bad := range []string{"", "-x", "a b", "a;b"} {
		if _, err := c.setups.OAuthLogin("personal", bad); problem(t, err).Category != "invalid_input" || len(started) != 0 {
			t.Fatalf("a login for the server %q = %v", bad, err)
		}
	}
	c.answer = false
	if ok, err := c.setups.OAuthLogin("personal", "github"); ok || err != nil || len(started) != 0 {
		t.Fatalf("a declined login = %v, %v", ok, err)
	}
	if q := c.last(t); !has(q, "Sign in to the MCP server github of personal?", "`/usr/bin/smith --remote local setup oauth login personal github` is started in kitty",
		"the tokens go to the secret store of this host", "takes the place of the grant", "Sign in") {
		t.Fatalf("the question = %s", q)
	}
	c.answer = true
	if ok, err := c.setups.OAuthLogin("personal", "github"); !ok || err != nil || len(started) != 1 ||
		strings.Join(started[0], " ") != "/usr/bin/kitty /usr/bin/smith --remote local setup oauth login personal github" {
		t.Fatalf("login = %v, %v, started %v", ok, err, started)
	}
	// A device without the command says so before anybody is asked.
	delete(have, "smith")
	asked = len(c.asked)
	if _, err := c.setups.Preview("other"); problem(t, err).Category != "precondition_failed" || !has(problem(t, err).Message, "`smith` command was not found") || len(c.asked) != asked {
		t.Fatalf("a device without the command = %v", err)
	}
}

// loginStandIn is a `claude` that behaves like `claude auth login` without
// a terminal: it prints the sign-in address, waits for a code on its
// input, and leaves the two files of a login in its configuration
// directory.
const loginStandIn = `#!/bin/sh
echo "Opening browser to sign in…"
echo "https://claude.ai/oauth/authorize?state=abc"
printf 'Paste code here if prompted > '
read code || exit 3
[ "$code" = "fail" ] && exit 4
printf '%s' '{"claudeAiOauth":{"accessToken":"'"$code"'","refreshToken":"refresh-'"$code"'","expiresAt":4102444800000,"scopes":["user:inference","user:profile"],"subscriptionType":"max"}}' > "$CLAUDE_CONFIG_DIR/.credentials.json"
printf '%s' '{"oauthAccount":{"accountUuid":"acct-1","organizationUuid":"org-1","emailAddress":"alice@example.com","organizationName":"Example"}}' > "$CLAUDE_CONFIG_DIR/.claude.json"
`

// TestSubscriptionLogin covers DSK11 on the Go side as far as a stand-in
// for the agent's command goes: the alias is settled before anything
// starts, the address the command printed reaches the window, one login
// runs at a time, a cancelled or failed one stores nothing, and the login
// itself never comes back.
func TestSubscriptionLogin(t *testing.T) {
	c := newConfigHarness(t)
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "claude"), []byte(loginStandIn), 0o700); err != nil {
		t.Fatal(err)
	}
	// A login's directory lies in the logins' own, inside the runtime
	// directory of the test.
	base := t.TempDir()
	t.Setenv("XDG_RUNTIME_DIR", base)
	runtime := filepath.Join(base, "smith-app", "logins")
	c.profiles.look = func(name string) (string, error) {
		if name != "claude" {
			return "", errors.New("not installed")
		}
		return filepath.Join(bin, "claude"), nil
	}
	left := func() int {
		entries, err := os.ReadDir(runtime)
		if os.IsNotExist(err) {
			// No login was started yet: the directory is made by the first.
			entries, err = nil, nil
		}
		if err != nil {
			t.Fatal(err)
		}
		return len(entries)
	}
	access := strings.Repeat("Lm5wR9tY", 4)
	ctx := context.Background()

	// What cannot be a login is refused before anybody is asked and
	// before anything is on the device.
	for name, bad := range map[string]LoginInput{
		"no kind":                                  {Alias: "team-max"},
		"an alias that is none":                    {Kind: LoginClaude, Alias: "Team Max"},
		"a program that is missing":                {Kind: LoginCodex, Alias: "codex-team"},
		"a profile to replace that does not exist": {Kind: LoginClaude, Alias: "nobody", Replace: true},
		"an address a command line would read":     {Kind: LoginClaude, Alias: "team-max", Email: "a@b&calc.exe"},
	} {
		if _, err := c.profiles.LoginStart(bad); err == nil || left() != 0 || len(c.asked) != 0 {
			t.Fatalf("%s was started: %v, directories %d, asked %d", name, err, left(), len(c.asked))
		}
	}

	// A login is asked about outside the page, with everything the page
	// chose for it; declined, nothing starts, and another can be asked for.
	c.answer = false
	in := LoginInput{Kind: LoginClaude, Alias: "team-max", AccountLabel: "the team", Email: "alice@example.com", SetDefault: true}
	started, err := c.profiles.LoginStart(in)
	if err != nil || !started.Declined || started.ID != "" || left() != 0 {
		t.Fatalf("a declined login = %+v, %v, directories %d", started, err, left())
	}
	if q := c.last(t); !has(q, "Sign in to claude.ai for the new profile team-max?", "On this host", "`claude` on this device opens the claude.ai sign-in page",
		"with alice@example.com filled in", "stored on this host as the new auth profile team-max", `labelled "the team"`, "as the default for claude", "Sign in") {
		t.Fatalf("the question = %s", q)
	}
	c.answer = true
	if started, err = c.profiles.LoginStart(in); err != nil || started.Declined || started.ID == "" || started.Program != "claude" || left() != 1 {
		t.Fatalf("started = %+v, %v, directories %d", started, err, left())
	}
	if page, err := c.profiles.LoginPage(started.ID); err != nil || page != "https://claude.ai/oauth/authorize?state=abc" {
		t.Fatalf("the page = %q, %v", page, err)
	}
	if _, err := c.profiles.LoginStart(LoginInput{Kind: LoginClaude, Alias: "other"}); problem(t, err).Category != "conflict" {
		t.Fatalf("a second login = %v", err)
	}
	// While the login runs, what its alias means cannot be changed from
	// the window: the login is stored by that alias when it ends.
	asked := len(c.asked)
	models := []ModelChoice{{"primary", "company-opus"}, {"opus", "company-opus"}, {"sonnet", "company-sonnet"}, {"haiku", "company-haiku"}}
	gateway := NewProfileInput{Alias: "team-max", Kind: "anthropic-gateway", BaseURL: "https://llm.company.example", Secret: "sk-test-key", Models: models}
	if _, err := c.profiles.Add(gateway); problem(t, err).Category != "conflict" {
		t.Fatalf("a profile made under a running login = %v", err)
	}
	if _, err := c.profiles.Remove("team-max", true); problem(t, err).Category != "conflict" {
		t.Fatalf("a removal under a running login = %v", err)
	}
	if _, err := c.profiles.Rename("other", "team-max"); problem(t, err).Category != "conflict" || len(c.asked) != asked {
		t.Fatalf("a rename onto the alias of a running login = %v, asked %d", err, len(c.asked)-asked)
	}
	if err := c.profiles.LoginCode("not-the-id", access); problem(t, err).Category != "not_found" {
		t.Fatalf("a code for a login that is none = %v", err)
	}
	if _, err := c.profiles.LoginPage("not-the-id"); problem(t, err).Category != "not_found" {
		t.Fatalf("the page of a login that is none = %v", err)
	}
	// Cancelled, nothing is stored and nothing stays on the device.
	if err := c.profiles.LoginCancel(started.ID); err != nil || left() != 0 {
		t.Fatalf("cancel = %v, directories %d", err, left())
	}
	if _, err := c.profiles.LoginFinish(started.ID); problem(t, err).Category != "not_found" {
		t.Fatalf("finish of a cancelled login = %v", err)
	}
	if list, _ := c.profiles.List(); len(list) != 0 {
		t.Fatalf("a cancelled login stored a profile: %+v", list)
	}

	// A command that fails stores nothing either.
	if started, err = c.profiles.LoginStart(LoginInput{Kind: LoginClaude, Alias: "team-max"}); err != nil {
		t.Fatal(err)
	}
	if err := c.profiles.LoginCode(started.ID, "fail"); err != nil {
		t.Fatal(err)
	}
	if _, err := c.profiles.LoginFinish(started.ID); problem(t, err).Category != "precondition_failed" || left() != 0 {
		t.Fatalf("a failed login = %v, directories %d", err, left())
	}

	// A login nobody finishes is bounded from its start: the command is
	// stopped, the directory removed and the next login can start, with
	// no call that waited for it.
	c.profiles.logins.wait = 150 * time.Millisecond
	if started, err = c.profiles.LoginStart(LoginInput{Kind: LoginClaude, Alias: "team-max"}); err != nil || left() != 1 {
		t.Fatalf("started = %+v, %v", started, err)
	}
	c.profiles.logins.wait = 0
	deadline := time.Now().Add(10 * time.Second)
	for left() != 0 || c.profiles.loginHolds("team-max") != nil {
		if time.Now().After(deadline) {
			t.Fatalf("a login nobody finished still runs: directories %d", left())
		}
		time.Sleep(20 * time.Millisecond)
	}
	if _, err := c.profiles.LoginFinish(started.ID); problem(t, err).Category != "not_found" {
		t.Fatalf("finish of a login that ran out of time = %v", err)
	}

	// A login the daemon refuses says why, and stores nothing.
	if started, err = c.profiles.LoginStart(LoginInput{Kind: LoginClaude, Alias: "team-max"}); err != nil {
		t.Fatal(err)
	}
	if err := c.profiles.LoginCode(started.ID, "refused-by-the-provider"); err != nil {
		t.Fatal(err)
	}
	if _, err := c.profiles.LoginFinish(started.ID); err == nil || !has(problem(t, err).Message, "refused the login") || strings.Contains(problem(t, err).Message, "refused-by-the-provider") {
		t.Fatalf("a login the provider refused = %v", err)
	}
	if list, _ := c.profiles.List(); len(list) != 0 || left() != 0 {
		t.Fatalf("a refused login left something: %+v, directories %d", list, left())
	}

	// The login that is finished: the profile is stored on the daemon as
	// the default that was asked for, and what comes back holds none of
	// it. Once it is handed to the daemon it cannot be cancelled, which
	// the cancel says, and no other login starts under it.
	if started, err = c.profiles.LoginStart(LoginInput{Kind: LoginClaude, Alias: "team-max", AccountLabel: "the team", SetDefault: true}); err != nil {
		t.Fatal(err)
	}
	if err := c.profiles.LoginCode(started.ID, access); err != nil {
		t.Fatal(err)
	}
	id := started.ID
	c.profiles.beforeLoginStore = func() {
		if err := c.profiles.LoginCancel(id); err == nil || problem(t, err).Category != "conflict" || !has(problem(t, err).Message, "already handed to the daemon") {
			t.Errorf("a cancel during the store = %v", err)
		}
		if _, err := c.profiles.LoginStart(LoginInput{Kind: LoginClaude, Alias: "other"}); err == nil || problem(t, err).Category != "conflict" {
			t.Errorf("a login started during the store of another = %v", err)
		}
		// A second finish of the same login hands nothing to the daemon.
		if _, err := c.profiles.LoginFinish(id); err == nil || problem(t, err).Category != "conflict" || !has(problem(t, err).Message, "being finished already") {
			t.Errorf("a second finish of one login = %v", err)
		}
	}
	changed, err := c.profiles.LoginFinish(started.ID)
	c.profiles.beforeLoginStore = nil
	if err != nil {
		t.Fatalf("finish = %v", err)
	}
	prof := changed.Profile
	if prof.Alias != "team-max" || prof.StoredAs != "login" || prof.Account != "alice@example.com" || prof.AccountLabel != "the team" ||
		len(prof.DefaultFor) != 1 || prof.DefaultFor[0] != "claude" || changed.Notes == nil || left() != 0 {
		t.Fatalf("profile = %+v, notes %v, directories %d", prof, changed.Notes, left())
	}
	list, err := c.profiles.List()
	if err != nil || len(list) != 1 {
		t.Fatalf("list = %+v, %v", list, err)
	}
	for name, v := range map[string]any{"the profile": changed, "the list": list, "the start": started} {
		data, _ := json.Marshal(v)
		if strings.Contains(string(data), access) || strings.Contains(string(data), access[:12]) {
			t.Fatalf("%s carries the login: %s", name, data)
		}
	}
	// The alias is taken now: a new login for it is refused before
	// anybody is asked; signing in again to it is asked about as that.
	asked = len(c.asked)
	if _, err := c.profiles.LoginStart(LoginInput{Kind: LoginClaude, Alias: "team-max"}); problem(t, err).Category != "conflict" || left() != 0 || len(c.asked) != asked {
		t.Fatalf("a login for a taken alias = %v", err)
	}
	if _, err := c.profiles.LoginStart(LoginInput{Kind: LoginCodex, Alias: "team-max", Replace: true}); problem(t, err).Category != "invalid_input" || len(c.asked) != asked {
		t.Fatalf("a ChatGPT login into a claude.ai profile = %v", err)
	}
	if started, err = c.profiles.LoginStart(LoginInput{Kind: LoginClaude, Alias: "team-max", Replace: true, Sso: true}); err != nil {
		t.Fatal(err)
	}
	if q := c.last(t); !has(q, "Sign in again to team-max?", "for single sign-on", "takes the place of the one the auth profile team-max (alice@example.com) holds",
		"the previous login is revoked at claude.ai", "the same account") {
		t.Fatalf("the question of a sign-in again = %s", q)
	}
	if err := c.profiles.LoginCode(started.ID, strings.Repeat("Qx2nH7vB", 4)); err != nil {
		t.Fatal(err)
	}
	if changed, err = c.profiles.LoginFinish(started.ID); err != nil || changed.Profile.Alias != "team-max" {
		t.Fatalf("signed in again = %+v, %v", changed, err)
	}

	// The alias comes to hold another login of the same kind while a
	// sign-in again runs: the profile was removed and signed in to anew
	// from another client. It is the same kind of profile under the same
	// name, and not the one the question was about.
	if started, err = c.profiles.LoginStart(LoginInput{Kind: LoginClaude, Alias: "team-max", Replace: true}); err != nil {
		t.Fatal(err)
	}
	other := openSession(t, c.h)
	if err := client.RemoveProfile(ctx, other, "team-max", true); err != nil {
		t.Fatal(err)
	}
	creds := `{"claudeAiOauth":{"accessToken":"` + strings.Repeat("Vb4nK7tR", 4) + `","refreshToken":"` + strings.Repeat("Jw9sM2xC", 4) + `","expiresAt":4102444800000,"scopes":["user:inference","user:profile"],"subscriptionType":"max"}}`
	account := `{"oauthAccount":{"accountUuid":"acct-1","organizationUuid":"org-1","emailAddress":"alice@example.com","organizationName":"Example"}}`
	cred, err := claudeoauth.FromFiles([]byte(creds), []byte(account))
	if err != nil {
		t.Fatal(err)
	}
	document, err := cred.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	renewed, err := client.AddLoginProfile(ctx, other.Scoped("anew"), client.KindClaudeSubscription, "team-max", "", document, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.profiles.LoginCode(started.ID, strings.Repeat("Tg6yH1uJ", 4)); err != nil {
		t.Fatal(err)
	}
	if _, err := c.profiles.LoginFinish(started.ID); problem(t, err).Category != "conflict" || !has(problem(t, err).Message, "no longer the profile this login was made for") {
		t.Fatalf("a login for an alias that another login took = %v", err)
	}
	if now, err := client.InspectProfile(ctx, other, "team-max"); err != nil || now.ID != renewed.ID || !now.UpdatedAt.Equal(renewed.UpdatedAt) {
		t.Fatalf("the login that took the alias was replaced: %+v, %v", now, err)
	}

	// The alias comes to hold another profile while a sign-in again runs
	// (from another client: this application refuses it, as above). The
	// finished login is not stored into a profile nobody was asked about:
	// here it would become the key of a gateway.
	if started, err = c.profiles.LoginStart(LoginInput{Kind: LoginClaude, Alias: "team-max", Replace: true}); err != nil {
		t.Fatal(err)
	}
	s := openSession(t, c.h)
	if err := client.RemoveProfile(ctx, s, "team-max", true); err != nil {
		t.Fatal(err)
	}
	if _, err := client.AddProfile(ctx, s, client.NewProfile{Alias: "team-max", Kind: "anthropic-gateway", BaseURL: "https://llm.company.example", Secret: "sk-test-key",
		Models: map[string]string{"primary": "company-opus", "opus": "company-opus", "sonnet": "company-sonnet", "haiku": "company-haiku"}}); err != nil {
		t.Fatal(err)
	}
	if err := c.profiles.LoginCode(started.ID, strings.Repeat("Zk8pD3sW", 4)); err != nil {
		t.Fatal(err)
	}
	if _, err := c.profiles.LoginFinish(started.ID); problem(t, err).Category != "conflict" || !has(problem(t, err).Message, "no longer the profile this login was made for") || left() != 0 {
		t.Fatalf("a login for a profile that changed hands = %v, directories %d", err, left())
	}
	if list, _ = c.profiles.List(); len(list) != 1 || list[0].Kind != "anthropic-gateway" || list[0].StoredAs == "login" || !list[0].UpdatedAt.Equal(list[0].CreatedAt) {
		t.Fatalf("the profile that took the alias was touched: %+v", list)
	}

	// A login that still runs when the application ends is stopped, and
	// none starts after that.
	if _, err = c.profiles.LoginStart(LoginInput{Kind: LoginClaude, Alias: "another"}); err != nil {
		t.Fatal(err)
	}
	StopLogins(c.profiles)
	if left() != 0 {
		t.Fatalf("the application ended and left %d directories", left())
	}
	if _, err := c.profiles.LoginStart(LoginInput{Kind: LoginClaude, Alias: "another"}); problem(t, err).Category != "precondition_failed" || left() != 0 {
		t.Fatalf("a login after the application ended = %v", err)
	}
}

// TestALoginIsStoredOnTheDaemonItWasStartedFor: the person agreed to a
// login for one daemon. When the device's choice moves to another while
// the browser is open, the finished login is stored nowhere.
func TestALoginIsStoredOnTheDaemonItWasStartedFor(t *testing.T) {
	c := newConfigHarness(t)
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "claude"), []byte(loginStandIn), 0o700); err != nil {
		t.Fatal(err)
	}
	// A login's directory lies in the logins' own, inside the runtime
	// directory of the test.
	base := t.TempDir()
	t.Setenv("XDG_RUNTIME_DIR", base)
	runtime := filepath.Join(base, "smith-app", "logins")
	c.profiles.look = func(string) (string, error) { return filepath.Join(bin, "claude"), nil }
	started, err := c.profiles.LoginStart(LoginInput{Kind: LoginClaude, Alias: "team-max"})
	if err != nil {
		t.Fatal(err)
	}
	if !has(c.last(t), "On this host", "stored on this host") {
		t.Fatalf("the question = %s", c.last(t))
	}
	registry := "schema_version: 1\ncurrent: devbox\nremotes:\n  devbox:\n    gateway_host: devbox.invalid\n    operator_user: smith-operator\n" +
		"    operator_identity: ~/.ssh/id_ed25519_smith_admin\n    known_hosts_file: ~/.ssh/smith_known_hosts\n"
	if err := os.MkdirAll(filepath.Dir(os.Getenv("SMITH_REMOTES")), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(os.Getenv("SMITH_REMOTES"), []byte(registry), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := c.profiles.LoginCode(started.ID, strings.Repeat("Lm5wR9tY", 4)); err != nil {
		t.Fatal(err)
	}
	_, err = c.profiles.LoginFinish(started.ID)
	if p := problem(t, err); p.Category != "conflict" || !has(p.Message, "changed while the login ran", "was not stored") {
		t.Fatalf("a login finished after the daemon changed = %v", err)
	}
	if entries, _ := os.ReadDir(runtime); len(entries) != 0 {
		t.Fatalf("the login stayed on the device: %v", entries)
	}
	// Back on the daemon it was started for, nothing was stored.
	if err := os.Remove(os.Getenv("SMITH_REMOTES")); err != nil {
		t.Fatal(err)
	}
	if list, err := c.profiles.List(); err != nil || len(list) != 0 {
		t.Fatalf("profiles = %+v, %v", list, err)
	}
}

// TestALoginDocumentIsScrubbedByValue: the tokens of a login are taken out
// of what a finish returns, errors included; the account is not.
func TestALoginDocumentIsScrubbedByValue(t *testing.T) {
	access, refresh := strings.Repeat("Lm5wR9tY", 4), strings.Repeat("Qx2nH7vB", 4)
	doc := `{"claudeAiOauth":{"accessToken":"` + access + `","refreshToken":"` + refresh + `","scopes":["user:inference"],"subscriptionType":"max"},"n":3,` +
		`"oauthAccount":{"emailAddress":"alice.with.a.long.name@example.com","organizationName":"An Example Organization"}}`
	got := loginSecrets([]byte(doc))
	// The account's address and name are no secrets: the window shows them.
	if len(got) != 2 || !slices.Contains(got, access) || !slices.Contains(got, refresh) {
		t.Fatalf("secrets = %v", got)
	}
	if loginSecrets([]byte("not json")) != nil {
		t.Fatal("something that is no document has secrets")
	}
	err := fail(ops.New(ops.CategoryBackend, "the provider said: bad token "+access+" for refresh "+refresh[:20]))
	for _, secret := range got {
		err = withoutSecret(err, secret)
	}
	if text := problem(t, err).Message; strings.Contains(text, access) || strings.Contains(text, refresh[:20]) || !strings.Contains(text, "the provider said") {
		t.Fatalf("the error = %s", text)
	}
}

// TestAnOperatorKeyIsAskedAboutInFull: the widest key the application
// registers runs smith commands on the workstation from another device.
// The question says so, and the scope is one thing or the other.
func TestAnOperatorKeyIsAskedAboutInFull(t *testing.T) {
	c := newConfigHarness(t)
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	sshPub, err := ssh.NewPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	line := string(ssh.MarshalAuthorizedKey(sshPub))
	for name, bad := range map[string]AccessKeyInput{
		"an operator key for every sandbox": {Device: "laptop", PublicKey: line, RemoteControl: true, AllSandboxes: true},
		"an operator key for one sandbox":   {Device: "laptop", PublicKey: line, RemoteControl: true, Sandboxes: []string{"app"}},
		"no scope at all":                   {Device: "laptop", PublicKey: line},
	} {
		if _, err := c.access.Add(bad); problem(t, err).Category != "invalid_input" || len(c.asked) != 0 {
			t.Fatalf("%s = %v, asked %d", name, err, len(c.asked))
		}
	}
	c.answer = false
	added, err := c.access.Add(AccessKeyInput{Device: "admin-laptop", PublicKey: line, RemoteControl: true})
	if err != nil || added.Added || len(c.asked) != 1 {
		t.Fatalf("a declined operator key = %+v, %v", added, err)
	}
	if q := c.last(t); !has(q, "Register an operator key for admin-laptop?", ssh.FingerprintSHA256(sshPub), "with your rights", "nearly everything smith can do here", "delete sandboxes", "tasks of its own", "download the whole content of any sandbox",
		"publish agent setups and import images", "the address a stored key is sent to", "treat it as your own login", "Register the operator key") || strings.Contains(q, "opens no sandbox") {
		t.Fatalf("the question = %s", q)
	}
	if keys, _ := c.access.Keys(); len(keys) != 0 {
		t.Fatalf("the declined key was registered: %+v", keys)
	}
	c.answer = true
	if added, err = c.access.Add(AccessKeyInput{Device: "admin-laptop", PublicKey: line, RemoteControl: true}); err != nil || !added.Added || added.Key.Scope != ScopeOperator || len(added.Key.Sandboxes) != 0 {
		t.Fatalf("operator key = %+v, %v", added, err)
	}
}
