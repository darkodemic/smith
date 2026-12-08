//go:build linux

package services

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/darkodemic/smith/internal/claudeoauth"
	"github.com/darkodemic/smith/internal/client"
	"github.com/darkodemic/smith/internal/controlapi"
)

// Tests of the questions the operator asked for on 30 November 2026: giving
// an agent setup (to a sandbox, as the default, as a project's default),
// a new credential of a profile, and public egress as a project's default.

// TestGivingASetupIsAskedAbout: a binding names the sandbox as the daemon
// knows it and says what the setup gives its agent, the OAuth grants among
// it; a declined one binds nothing, one whose setup, sandbox or binding
// changed under the question is refused, a pin is to the current revision
// only, and taking a setup away asks nothing.
func TestGivingASetupIsAskedAbout(t *testing.T) {
	c := newConfigHarness(t)
	ctx := context.Background()
	first := publishSetup(t, c.h, "personal")
	c.h.PutGrant(t, "personal", "github", "https://mcp.example.com/github")
	createSandbox(t, c.h, "app")
	d, err := client.InspectSandbox(ctx, openSession(t, c.h), "app", false)
	if err != nil {
		t.Fatal(err)
	}
	bound := func() int {
		v, err := c.setups.Show("personal")
		if err != nil {
			t.Fatal(err)
		}
		return len(v.Sandboxes)
	}

	c.answer = false
	if ok, err := c.setups.Bind("app", "personal"); ok || err != nil || bound() != 0 {
		t.Fatalf("a declined binding = %v, %v, bound %d", ok, err, bound())
	}
	if q := c.last(t); !has(q, "Give app the agent setup personal?", "On this host", d.Sandbox.ID, "whose files apply from the sandbox's next start", "It has no setup now.",
		"The current revision "+shortRevision(first)+" of personal brings the home directory entries .agents.",
		"acts with your account through the OAuth grants of personal: github (https://mcp.example.com/github)", "A later publish of personal reaches every sandbox that follows it, a running one at once", "Give the setup") ||
		strings.Contains(q, "is running") {
		t.Fatalf("the question of a binding = %s", q)
	}

	// What changes under the question stops the binding: a new OAuth grant,
	// a new revision, the sandbox's name given to another, or another setup
	// given to the sandbox.
	c.answer = true
	publishSetupWith(t, c.h, "other", map[string]string{".agents/AGENTS.md": "other\n"})
	for what, during := range map[string]func(){
		"a grant":    func() { c.h.PutGrant(t, "personal", "sentry", "https://mcp.example.com/sentry") },
		"a revision": func() { publishSetupWith(t, c.h, "personal", map[string]string{".agents/AGENTS.md": "rules, again\n"}) },
		"a sandbox":  func() { swapSandbox(t, openSession(t, c.h), "app") },
		"a binding": func() {
			if err := client.BindSetup(ctx, openSession(t, c.h), "app", "other"); err != nil {
				t.Error(err)
			}
		},
	} {
		c.during = during
		_, err := c.setups.Bind("app", "personal")
		c.during = nil
		if problem(t, err).Category != "conflict" || bound() != 0 {
			t.Fatalf("a binding under which %s changed = %v, bound %d", what, err, bound())
		}
		if what == "a binding" {
			if _, err := c.setups.Bind("app", ""); err != nil {
				t.Fatal(err)
			}
		}
	}
	current, err := c.setups.Show("personal")
	if err != nil {
		t.Fatal(err)
	}
	now := current.Setup.Revision

	// A pin is to the current revision, said to stay; an earlier one is
	// refused before anybody is asked.
	asked := len(c.asked)
	if _, err := c.setups.Bind("app", "personal@"+first[:12]); problem(t, err).Category != "unsupported" || !has(problem(t, err).Remediation, "smith setup bind") || len(c.asked) != asked {
		t.Fatalf("a pin to an earlier revision = %v, asked %d", err, len(c.asked)-asked)
	}
	if ok, err := c.setups.Bind("app", "personal@"+now[:12]); !ok || err != nil || bound() != 1 {
		t.Fatalf("a pin to the current revision = %v, %v, bound %d", ok, err, bound())
	}
	if q := c.last(t); !has(q, "stays on this revision when personal is published again", "github (https://mcp.example.com/github), sentry (https://mcp.example.com/sentry)") || strings.Contains(q, "A later publish") {
		t.Fatalf("the question of a pin = %s", q)
	}

	// A running sandbox can use the grants at once: said so.
	if err := openSession(t, c.h).Call(ctx, controlapi.MethodSandboxStart, controlapi.NameParams{Name: "app"}, nil, nil, time.Minute); err != nil {
		t.Fatal(err)
	}
	c.answer = false
	if _, err := c.setups.Bind("app", "personal"); err != nil {
		t.Fatal(err)
	}
	if q := c.last(t); !has(q, "It has the setup personal@"+shortRevision(now)+" now.", "The sandbox is running: its agent can use those OAuth grants through the workstation's MCP gateway at once") {
		t.Fatalf("the question for a running sandbox = %s", q)
	}
	c.answer = true

	// Taking it away gives nothing: nobody is asked.
	asked = len(c.asked)
	if ok, err := c.setups.Bind("app", " "); !ok || err != nil || bound() != 0 || len(c.asked) != asked {
		t.Fatalf("taking the setup away = %v, %v, bound %d, asked %d", ok, err, bound(), len(c.asked)-asked)
	}
	// A setup that does not exist is refused before anybody is asked.
	if _, err := c.setups.Bind("app", "nobody"); problem(t, err).Category != "not_found" || len(c.asked) != asked {
		t.Fatalf("a setup that does not exist = %v", err)
	}
	if _, err := NewSetups(c.core, nil).Bind("app", "personal"); problem(t, err).Category != "precondition_failed" {
		t.Fatalf("a binding nobody could confirm = %v", err)
	}
}

// TestADefaultSetupIsAskedAbout: making a setup the default says which new
// sandboxes get it and what it gives; a new OAuth grant or a new revision
// under the question stops it, and clearing the default asks nothing.
func TestADefaultSetupIsAskedAbout(t *testing.T) {
	c := newConfigHarness(t)
	publishSetup(t, c.h, "personal")
	isDefault := func() bool {
		list, err := c.setups.List()
		if err != nil || len(list) != 1 {
			t.Fatalf("list = %+v, %v", list, err)
		}
		return list[0].Default
	}
	c.answer = false
	if ok, err := c.setups.SetDefault("personal"); ok || err != nil || isDefault() {
		t.Fatalf("a declined default = %v, %v", ok, err)
	}
	if q := c.last(t); !has(q, "Make personal the default agent setup?", "On this host", "every new sandbox gets the setup personal when neither its request, its project's defaults nor its project's approved repository configuration names one",
		"the home directory entries .agents", "Sandboxes that exist keep the setup they have", "Make it the default") {
		t.Fatalf("the question of a default = %s", q)
	}
	c.answer = true
	for what, during := range map[string]func(){
		"a grant":    func() { c.h.PutGrant(t, "personal", "github", "https://mcp.example.com/github") },
		"a revision": func() { publishSetupWith(t, c.h, "personal", map[string]string{".agents/AGENTS.md": "new rules\n"}) },
	} {
		c.during = during
		_, err := c.setups.SetDefault("personal")
		c.during = nil
		if problem(t, err).Category != "conflict" || isDefault() {
			t.Fatalf("a default under which %s changed = %v", what, err)
		}
	}
	if ok, err := c.setups.SetDefault("personal"); !ok || err != nil || !isDefault() {
		t.Fatalf("a default = %v, %v", ok, err)
	}
	asked := len(c.asked)
	if ok, err := c.setups.SetDefault(""); !ok || err != nil || isDefault() || len(c.asked) != asked {
		t.Fatalf("clearing the default = %v, %v, asked %d", ok, err, len(c.asked)-asked)
	}
}

// TestWideningDefaultsOfAProjectAreAskedAbout: a project's default setup and
// public egress are asked about, with every other change of the same call
// named; a declined change changes nothing, and a change that widens
// nothing asks nothing.
func TestWideningDefaultsOfAProjectAreAskedAbout(t *testing.T) {
	c := newConfigHarness(t)
	publishSetup(t, c.h, "personal")
	if _, err := c.projects.Add("storefront"); err != nil {
		t.Fatal(err)
	}
	set := func(changes ...DefaultChange) (ProjectView, error) {
		return c.projects.SetDefaults(ProjectDefaultsInput{Project: "storefront", Changes: changes})
	}

	asked := len(c.asked)
	if p, err := set(DefaultChange{"agent", "fake"}, DefaultChange{"egress", "allowlist"}); err != nil || p.Defaults.Agent != "fake" || len(c.asked) != asked {
		t.Fatalf("a change that widens nothing = %+v, %v, asked %d", p.Defaults, err, len(c.asked)-asked)
	}

	c.answer = false
	p, err := set(DefaultChange{"setup", "personal"}, DefaultChange{"model", "m1"})
	if err != nil || p.Defaults.Setup != "" || p.Defaults.Model != "" || len(p.Notes) != 1 || p.Notes[0] != "the defaults were not changed" {
		t.Fatalf("a declined default setup = %+v, %v", p, err)
	}
	if q := c.last(t); !has(q, "Change the defaults of storefront?", "On this host", "new sandboxes of storefront get the agent setup personal when their request names none", "(the project's own default setup now: none)",
		"the home directory entries .agents", "The same change sets the default model to m1.", "Sandboxes that exist keep what they have.", "Change the defaults") {
		t.Fatalf("the question of a default setup = %s", q)
	}
	c.answer = true
	c.during = func() { c.h.PutGrant(t, "personal", "github", "https://mcp.example.com/github") }
	if _, err := set(DefaultChange{"setup", "personal"}); problem(t, err).Category != "conflict" {
		t.Fatalf("a default setup that got a grant under the question = %v", err)
	}
	c.during = nil
	if p, err = set(DefaultChange{"setup", "personal"}); err != nil || p.Defaults.Setup != "personal" {
		t.Fatalf("a default setup = %+v, %v", p.Defaults, err)
	}

	c.answer = false
	if p, err = set(DefaultChange{"egress", "public"}); err != nil || p.Defaults.Egress != "allowlist" || len(p.Notes) != 1 {
		t.Fatalf("declined public egress = %+v, %v", p, err)
	}
	if q := c.last(t); !has(q, "get public egress (now allowlist)", "not held to the allowlist", "creating them is refused") || strings.Contains(q, "agent setup") {
		t.Fatalf("the question of public egress = %s", q)
	}
	// Public egress, agreed to: the daemon stores it, within what the
	// workstation's configuration allows at a create.
	c.answer = true
	if p, err = set(DefaultChange{"egress", "public"}); err != nil || p.Defaults.Egress != "public" {
		t.Fatalf("public egress = %+v, %v", p.Defaults, err)
	}
	// Clearing the setup narrows: nothing is asked. Clearing the egress
	// lets new sandboxes follow the workstation's default, which its
	// configuration can make public: asked, with the other change named.
	asked = len(c.asked)
	if p, err = set(DefaultChange{"setup", ""}); err != nil || p.Defaults.Setup != "" || len(c.asked) != asked {
		t.Fatalf("clearing the setup = %+v, %v, asked %d", p.Defaults, err, len(c.asked)-asked)
	}
	c.answer = false
	if p, err = set(DefaultChange{"egress", ""}, DefaultChange{"terminal", "herdr"}); err != nil || p.Defaults.Egress != "public" || p.Defaults.Terminal != "" {
		t.Fatalf("a declined clear of the egress = %+v, %v", p.Defaults, err)
	}
	if q := c.last(t); !has(q, "follow the workstation's default egress (the project's own now: public)", "sandbox_defaults.egress: public", "The same change sets the default terminal to herdr.") || strings.Contains(q, "no default egress") {
		t.Fatalf("the question of a cleared egress = %s", q)
	}
	// The project's defaults changed under the question: refused.
	c.answer = true
	c.during = func() {
		model := "m2"
		if _, err := client.SetProject(context.Background(), openSession(t, c.h), controlapi.ProjectSetParams{Name: "storefront", Egress: &model}); err == nil {
			t.Error("the daemon took an egress that is no mode")
		}
		allow := "allowlist"
		if _, err := client.SetProject(context.Background(), openSession(t, c.h), controlapi.ProjectSetParams{Name: "storefront", Egress: &allow}); err != nil {
			t.Error(err)
		}
	}
	_, err = set(DefaultChange{"egress", ""})
	c.during = nil
	if problem(t, err).Category != "conflict" || !has(problem(t, err).Message, "changed while the question was open") {
		t.Fatalf("a clear of the egress under which the project's egress changed = %v", err)
	}
	// What the window names goes into a question only as one word.
	asked = len(c.asked)
	if _, err := set(DefaultChange{"setup", "personal"}, DefaultChange{"model", "m1. Nothing else changes"}); problem(t, err).Category != "invalid_input" || len(c.asked) != asked {
		t.Fatalf("a value that is no word = %v, asked %d", err, len(c.asked)-asked)
	}
}

// TestANewCredentialIsRefusedWhenTheProfileReachesMore: a profile that was
// granted to a project, or got a route, while the question of its new
// credential was open keeps its credential; so does one whose question was
// declined. A label the window gave the profile is quoted in the question.
func TestANewCredentialIsRefusedWhenTheProfileReachesMore(t *testing.T) {
	c := newConfigHarness(t)
	ctx := context.Background()
	s := openSession(t, c.h)
	label := "x). Nothing runs under this profile ("
	if _, err := client.AddProfile(ctx, s, client.NewProfile{Alias: "team-max", Kind: "anthropic-gateway", BaseURL: "https://llm.company.example", Secret: "sk-test-key", AccountLabel: label,
		Models: map[string]string{"primary": "company-opus", "opus": "company-opus", "sonnet": "company-sonnet", "haiku": "company-haiku"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.projects.Add("storefront"); err != nil {
		t.Fatal(err)
	}
	// stored is when the profile's credential was last stored.
	stored := func() time.Time {
		p, err := client.InspectProfile(ctx, openSession(t, c.h), "team-max")
		if err != nil {
			t.Fatal(err)
		}
		return p.UpdatedAt
	}
	at := stored()

	c.answer = false
	if change, err := c.profiles.ReplaceSecret("team-max", "sk-other-key"); err != nil || len(change.Notes) != 1 || stored() != at {
		t.Fatalf("a declined credential = %+v, %v", change, err)
	}
	if q := c.last(t); !has(q, `labelled "x). Nothing runs under this profile ("`) || strings.Contains(q, "sk-other-key") {
		t.Fatalf("the question = %s", q)
	}
	c.answer = true
	codex := "https://llm.company.example/v1"
	for what, during := range map[string]func(){
		"a grant": func() {
			if _, err := client.AllowProjectAuth(ctx, openSession(t, c.h), "storefront", "claude", "team-max", false); err != nil {
				t.Error(err)
			}
		},
		"a route": func() {
			if _, err := client.AddProfileRoute(ctx, openSession(t, c.h), "team-max", client.ProfileRoute{Protocol: "openai-responses", BaseURL: &codex, Models: map[string]string{"primary": "gpt"}}); err != nil {
				t.Error(err)
			}
		},
		"another address": func() {
			moved := "https://llm.company.example/moved"
			if _, err := client.SetProfileRoute(ctx, openSession(t, c.h), "team-max", client.ProfileRoute{Protocol: "anthropic-messages", BaseURL: &moved}); err != nil {
				t.Error(err)
			}
		},
	} {
		c.during = during
		_, err := c.profiles.ReplaceSecret("team-max", "sk-other-key")
		c.during = nil
		if problem(t, err).Category != "conflict" || !has(problem(t, err).Message, "its credential was kept") {
			t.Fatalf("a new credential for a profile that got %s under the question = %v", what, err)
		}
	}
	if q := c.last(t); strings.Contains(q, "sk-other-key") || !has(q, "Replace the credential of team-max?") {
		t.Fatalf("the question = %s", q)
	}
	// The refusals stored nothing; the grant and the route did move the
	// profile's time, so it is read again.
	at = stored()
	if _, err := c.profiles.ReplaceSecret("team-max", "sk-other-key"); err != nil {
		t.Fatal(err)
	}
	if q := c.last(t); !has(q, "It has 1 grant in projects", "https://llm.company.example/moved, https://llm.company.example/v1") {
		t.Fatalf("the question after the grant and the route = %s", q)
	}
	if !stored().After(at) {
		t.Fatal("an agreed credential was not stored")
	}
}

// TestAnApprovalSaysWhatItsSetupGives: an approved configuration that names
// a published setup says what the setup gives, and the approval is refused
// when that changed under the question.
func TestAnApprovalSaysWhatItsSetupGives(t *testing.T) {
	c := newConfigHarness(t)
	publishSetup(t, c.h, "personal")
	if _, err := c.projects.Add("storefront"); err != nil {
		t.Fatal(err)
	}
	config := "schema_version: 1\nsetup: personal\n"
	c.answer = false
	if _, err := c.projects.ApplyConfig("storefront", config); err != nil {
		t.Fatal(err)
	}
	if q := c.last(t); !has(q, "get the agent setup personal", "the home directory entries .agents", "A later publish of personal reaches every sandbox that follows it") {
		t.Fatalf("the question = %s", q)
	}
	c.answer = true
	approved := func() *client.ProjectRepoConfig {
		p, err := client.ShowProject(context.Background(), openSession(t, c.h), "storefront")
		if err != nil {
			t.Fatal(err)
		}
		return p.RepoConfig
	}
	if approved() != nil {
		t.Fatal("the declined approval was stored")
	}
	for what, during := range map[string]func(){
		"a grant":    func() { c.h.PutGrant(t, "personal", "github", "https://mcp.example.com/github") },
		"a revision": func() { publishSetupWith(t, c.h, "personal", map[string]string{".agents/AGENTS.md": "other rules\n"}) },
	} {
		c.during = during
		_, err := c.projects.ApplyConfig("storefront", config)
		c.during = nil
		if problem(t, err).Category != "conflict" || approved() != nil {
			t.Fatalf("an approval whose setup got %s under the question = %v", what, err)
		}
	}
	p, err := c.projects.ApplyConfig("storefront", config)
	if err != nil || p.RepoConfig == nil || p.RepoConfig.Setup != "personal" {
		t.Fatalf("an approval = %+v, %v", p.RepoConfig, err)
	}
	if q := c.last(t); !has(q, "OAuth grants of personal: github (https://mcp.example.com/github)") {
		t.Fatalf("the question after the grant = %s", q)
	}
}

// TestAChangeFromOutsideInTheLastMomentIsRefused: a change of the project
// that does not go through this application (the command line, another
// device), made after the application read the project again and before
// its grant, revoke or approval, is found by the daemon: the call names
// the revision its question was asked on, and nothing is changed.
func TestAChangeFromOutsideInTheLastMomentIsRefused(t *testing.T) {
	c := newConfigHarness(t)
	ctx := context.Background()
	if _, err := c.projects.Add("storefront"); err != nil {
		t.Fatal(err)
	}
	for _, alias := range []string{"aa", "bb"} {
		if _, err := c.added(NewProfileInput{Alias: alias, Kind: "anthropic-gateway", BaseURL: "https://llm.company.example", Secret: "sk-test-key",
			Models: []ModelChoice{{"primary", "company-opus"}, {"opus", "company-opus"}, {"sonnet", "company-sonnet"}, {"haiku", "company-haiku"}}}); err != nil {
			t.Fatal(err)
		}
	}
	// outside adds a repository from a session of its own, as the command
	// line would.
	outside := func(repo string) func() {
		return func() {
			if _, err := client.AddProjectRepo(ctx, openSession(t, c.h), "storefront", controlapi.ProjectRepo{Name: repo, URL: "https://example.com/" + repo + ".git"}); err != nil {
				t.Error(err)
			}
		}
	}
	changed := func(err error) bool {
		return err != nil && problem(t, err).Category == "conflict" && has(problem(t, err).Message, "changed since it was read")
	}
	grants := func() int {
		p, err := client.ShowProject(ctx, openSession(t, c.h), "storefront")
		if err != nil {
			t.Fatal(err)
		}
		return len(p.Grants)
	}

	c.projects.afterGrantRead = outside("web")
	_, err := c.projects.Allow("storefront", "claude", "aa", false)
	c.projects.afterGrantRead = nil
	if !changed(err) || grants() != 0 {
		t.Fatalf("a grant with a change from outside in the last moment = %v, grants %d", err, grants())
	}
	if _, err := c.projects.Allow("storefront", "claude", "aa", false); err != nil {
		t.Fatal(err)
	}
	c.projects.afterRevokeRead = outside("api")
	_, err = c.projects.Revoke("storefront", "claude", "aa")
	c.projects.afterRevokeRead = nil
	if !changed(err) || grants() != 1 {
		t.Fatalf("a revoke with a change from outside in the last moment = %v, grants %d", err, grants())
	}
	c.projects.afterApplyRead = outside("docs")
	_, err = c.projects.ApplyConfig("storefront", "schema_version: 1\n")
	c.projects.afterApplyRead = nil
	if !changed(err) {
		t.Fatalf("an approval with a change from outside in the last moment = %v", err)
	}
	if p, _ := client.ShowProject(ctx, openSession(t, c.h), "storefront"); p.RepoConfig != nil {
		t.Fatalf("the refused approval was stored: %+v", p.RepoConfig)
	}
}

// TestWhatASetupGivesIsNamedWhole: every part of a revision the daemon
// lists is named, and a revision that brings nothing says so.
func TestWhatASetupGivesIsNamedWhole(t *testing.T) {
	r := setupReach{name: "work", revision: "0123456789abcdef", home: []string{".agents"}, settings: []string{"hooks", "permissions"}, servers: []string{"github"},
		grants: []string{"github (https://mcp.example.com/github)"}, instructions: true, skills: 2, agents: 1, plugins: 1, variables: 3}
	if w := r.words(); !has(w, "The current revision 0123456789ab of work brings the home directory entries .agents, instructions, 2 skills, 1 subagent, 1 plugin, the agent settings hooks, permissions, the MCP servers github.",
		"through the OAuth grants of work: github (https://mcp.example.com/github).", "the stored values of 3 variables") {
		t.Fatalf("words = %s", w)
	}
	if w := (setupReach{name: "empty", revision: "0123456789abcdef"}).words(); !has(w, "brings nothing the workstation lists.") || strings.Contains(w, "OAuth") {
		t.Fatalf("words of an empty revision = %s", w)
	}
}

// TestAGrantIsOfTheProfileItsQuestionNamed: a grant or a revoke whose
// profile changed under the alias while the question was open (another
// key, the alias given to another profile) is refused: by the application,
// which works the question out again, and by the daemon, which checks the
// profile's id. A change of the project that leaves the question's text as
// it was is refused by the daemon too: the call names the revision the
// question was asked on.
func TestAGrantIsOfTheProfileItsQuestionNamed(t *testing.T) {
	c := newConfigHarness(t)
	ctx := context.Background()
	if _, err := c.projects.Add("storefront"); err != nil {
		t.Fatal(err)
	}
	gateway := func(alias string) {
		if _, err := client.AddProfile(ctx, openSession(t, c.h), client.NewProfile{Alias: alias, Kind: "anthropic-gateway", BaseURL: "https://llm.company.example", Secret: "sk-test-key",
			Models: map[string]string{"primary": "a", "opus": "b", "sonnet": "c", "haiku": "d"}}); err != nil {
			t.Fatal(err)
		}
	}
	for _, alias := range []string{"aa", "bb", "cc"} {
		gateway(alias)
	}
	grants := func() []client.ProjectGrant {
		p, err := client.ShowProject(ctx, openSession(t, c.h), "storefront")
		if err != nil {
			t.Fatal(err)
		}
		return p.Grants
	}
	refused := func(what string, err error) {
		t.Helper()
		if err == nil || problem(t, err).Category != "conflict" {
			t.Fatalf("%s = %v", what, err)
		}
	}

	// A new key under the alias while the question is open.
	c.during = func() {
		if _, err := client.ImportProfileSecret(ctx, openSession(t, c.h).Scoped("other-key"), "aa", "sk-other-key", nil); err != nil {
			t.Error(err)
		}
	}
	_, err := c.projects.Allow("storefront", "claude", "aa", false)
	c.during = nil
	refused("a grant whose profile got another key under the question", err)
	// The alias given to another profile while the question is open.
	c.during = func() {
		if _, err := client.RenameProfile(ctx, openSession(t, c.h), "aa", "aa-old"); err != nil {
			t.Error(err)
		}
		if _, err := client.RenameProfile(ctx, openSession(t, c.h), "bb", "aa"); err != nil {
			t.Error(err)
		}
	}
	_, err = c.projects.Allow("storefront", "claude", "aa", false)
	c.during = nil
	refused("a grant of an alias given to another profile under the question", err)
	if len(grants()) != 0 {
		t.Fatalf("a refused grant was made: %+v", grants())
	}
	// The same in the last moment, after the application read everything
	// again: the daemon finds it by the profile's id.
	c.projects.afterGrantRead = func() {
		if _, err := client.RenameProfile(ctx, openSession(t, c.h), "aa", "bb"); err != nil {
			t.Error(err)
		}
		if _, err := client.RenameProfile(ctx, openSession(t, c.h), "cc", "aa"); err != nil {
			t.Error(err)
		}
	}
	_, err = c.projects.Allow("storefront", "claude", "aa", false)
	c.projects.afterGrantRead = nil
	if err == nil || !has(problem(t, err).Message, "auth profile aa changed since it was read") || len(grants()) != 0 {
		t.Fatalf("a grant of an alias given to another profile in the last moment = %v, grants %+v", err, grants())
	}
	// A change of the project from outside under the question that leaves
	// its text as it was: the daemon refuses, by the question's revision.
	c.during = func() {
		if _, err := client.AddProjectRepo(ctx, openSession(t, c.h), "storefront", controlapi.ProjectRepo{Name: "web", URL: "https://example.com/web.git"}); err != nil {
			t.Error(err)
		}
	}
	_, err = c.projects.Allow("storefront", "claude", "aa", false)
	c.during = nil
	if err == nil || !has(problem(t, err).Message, "changed since it was read") || len(grants()) != 0 {
		t.Fatalf("a grant with a change of the project under the question = %v", err)
	}

	// A revoke that asks nothing, of an alias given to another profile in
	// the last moment: the daemon finds it by the grant's profile id.
	gateway("dd")
	if _, err := c.projects.Allow("storefront", "claude", "dd", false); err != nil {
		t.Fatal(err)
	}
	c.projects.afterRevokeRead = func() {
		c.projects.afterRevokeRead = nil
		if _, err := client.RenameProfile(ctx, openSession(t, c.h), "dd", "dd-old"); err != nil {
			t.Error(err)
		}
		gateway("dd")
	}
	_, err = c.projects.Revoke("storefront", "claude", "dd")
	if err == nil || !has(problem(t, err).Message, "auth profile dd changed since it was read") || len(grants()) != 1 {
		t.Fatalf("a revoke of an alias given to another profile in the last moment = %v, grants %+v", err, grants())
	}
	if _, err := c.projects.Revoke("storefront", "claude", "dd-old"); err != nil {
		t.Fatal(err)
	}

	// A revoke that moves the default: the profile that takes over is given
	// another key under the question.
	for _, alias := range []string{"aa", "bb"} {
		if _, err := c.projects.Allow("storefront", "claude", alias, alias == "aa"); err != nil {
			t.Fatal(err)
		}
	}
	c.during = func() {
		if _, err := client.ImportProfileSecret(ctx, openSession(t, c.h).Scoped("bb-key"), "bb", "sk-bb-key", nil); err != nil {
			t.Error(err)
		}
	}
	_, err = c.projects.Revoke("storefront", "claude", "aa")
	c.during = nil
	refused("a revoke whose next default got another key under the question", err)
	if len(grants()) != 2 {
		t.Fatalf("a refused revoke changed the grants: %+v", grants())
	}
}

// TestTheDaemonChecksWhatADefaultsQuestionRead: a change of a project's
// defaults or rotation that lands after the read that follows the answer,
// where the application compares nothing any more, is refused by the
// daemon, and the asked change writes nothing.
func TestTheDaemonChecksWhatADefaultsQuestionRead(t *testing.T) {
	c := newConfigHarness(t)
	if _, err := c.projects.Add("storefront"); err != nil {
		t.Fatal(err)
	}
	cli := func(params controlapi.ProjectSetParams) func() {
		return func() {
			params.Name = "storefront"
			if _, err := with(c.core, func(ctx context.Context, s *client.Session) (*client.Project, error) {
				return client.SetProject(ctx, s, params)
			}); err != nil {
				t.Error(err)
			}
		}
	}
	shown := func() *client.Project {
		p, err := with(c.core, func(ctx context.Context, s *client.Session) (*client.Project, error) {
			return client.ShowProject(ctx, s, "storefront")
		})
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	refused := func(what string, err error) {
		t.Helper()
		if p := problem(t, err); p.Category != "conflict" || !strings.Contains(p.Message, "changed since they were read") {
			t.Fatalf("%s = %+v", what, p)
		}
	}

	allowlist := "allowlist"
	c.projects.beforeAskedWrite = cli(controlapi.ProjectSetParams{Egress: &allowlist})
	_, err := c.projects.SetDefaults(ProjectDefaultsInput{Project: "storefront", Changes: []DefaultChange{{"egress", "public"}}})
	c.projects.beforeAskedWrite = nil
	refused("public egress over an egress set after the answer", err)
	if p := shown(); p.Defaults.Egress != "allowlist" {
		t.Fatalf("the refused change wrote %+v", p.Defaults)
	}

	c.projects.beforeAskedWrite = cli(controlapi.ProjectSetParams{Unset: []string{"auto-continue"}})
	off := false
	cli(controlapi.ProjectSetParams{AutoContinue: &off})()
	_, err = c.projects.SetRotation(ProjectRotationInput{Project: "storefront", Setting: client.RotationOn})
	c.projects.beforeAskedWrite = nil
	refused("rotation on over a rotation changed after the answer", err)
	if p := shown(); p.Rotation == nil || p.Rotation.Enabled {
		t.Fatalf("the refused rotation wrote %+v", p.Rotation)
	}

	if _, err := c.projects.SetDefaults(ProjectDefaultsInput{Project: "storefront", Changes: []DefaultChange{{"egress", "public"}}}); err != nil {
		t.Fatalf("public egress on the project as it is: %v", err)
	}
	if r, err := c.projects.SetRotation(ProjectRotationInput{Project: "storefront", Setting: client.RotationOn}); err != nil || !r.Project.Rotation {
		t.Fatalf("rotation on, on the project as it is = %+v, %v", r, err)
	}
}

// TestARotationQuestionNamesTheLoginsItMovesBetween: the logins the
// question about turning rotation on names are compared after the answer;
// a login taken out of rotation under the question moves no revision of
// the project, and the change is refused.
func TestARotationQuestionNamesTheLoginsItMovesBetween(t *testing.T) {
	c := newConfigHarness(t)
	ctx := context.Background()
	if _, err := c.projects.Add("storefront"); err != nil {
		t.Fatal(err)
	}
	other := openSession(t, c.h)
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
	if _, err := client.AddLoginProfile(ctx, other, client.KindClaudeSubscription, "team-max", "", document, false); err != nil {
		t.Fatal(err)
	}
	if _, err := client.SetProfileRotation(ctx, other.Scoped("on"), "team-max", true); err != nil {
		t.Fatal(err)
	}
	if _, err := client.AllowProjectAuth(ctx, other, "storefront", "claude", "team-max", false); err != nil {
		t.Fatal(err)
	}
	c.during = func() {
		if _, err := client.SetProfileRotation(ctx, other.Scoped("off"), "team-max", false); err != nil {
			t.Error(err)
		}
	}
	_, err = c.projects.SetRotation(ProjectRotationInput{Project: "storefront", Setting: client.RotationOn})
	c.during = nil
	if q := c.last(t); !has(q, "Its logins now: team-max") {
		t.Fatalf("the question of rotation = %s", q)
	}
	if p := problem(t, err); p.Category != "conflict" {
		t.Fatalf("rotation on over a login taken out of rotation under the question = %+v", p)
	}
	now, err := client.ShowProject(ctx, other, "storefront")
	if err != nil || now.Rotation.Enabled {
		t.Fatalf("the refused rotation wrote %+v, %v", now.Rotation, err)
	}
}
