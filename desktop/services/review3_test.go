//go:build linux

package services

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/darkodemic/smith/internal/auth"
	"github.com/darkodemic/smith/internal/bindings"
	"github.com/darkodemic/smith/internal/client"
	"github.com/darkodemic/smith/internal/control"
	"github.com/darkodemic/smith/internal/daemontest"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/project"
)

// The tests of this file hold checks that a review found without a test
// that fails when the check is taken out (28 November 2026), and what that
// review changed.

// TestANewProfileThatBecomesADefaultIsAskedAbout: a new profile that
// becomes the global default of its agent sends every sandbox that follows
// the default to its account or address. That is asked about outside the
// page, whether the form asks for the default or the daemon's own rule
// makes the first profile of an agent its default; declined, nothing is
// stored.
func TestANewProfileThatBecomesADefaultIsAskedAbout(t *testing.T) {
	c := newConfigHarness(t)
	gateway := func(alias string, def bool) NewProfileInput {
		return NewProfileInput{Alias: alias, Kind: "anthropic-gateway", BaseURL: "https://llm.company.example", Secret: "sk-test-key", SetDefault: def,
			Models: []ModelChoice{{"primary", "company-opus"}, {"opus", "company-opus"}, {"sonnet", "company-sonnet"}, {"haiku", "company-haiku"}}}
	}
	defaults := func() string {
		list, err := c.profiles.List()
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, p := range list {
			mark := ""
			if len(p.DefaultFor) > 0 {
				mark = "*"
			}
			out = append(out, p.Alias+mark)
		}
		return strings.Join(out, " ")
	}

	// The first profile of an agent: the daemon makes it the default, so
	// the question says so although the form did not ask for it.
	c.answer = false
	v, err := c.profiles.Add(gateway("first", false))
	if err != nil || v.Alias != "" || len(v.Notes) != 1 || !has(v.Notes[0], "first was not added", "declined") || len(c.asked) != 1 || defaults() != "" {
		t.Fatalf("a declined first profile = %+v, %v, asked %d, profiles %q", v, err, len(c.asked), defaults())
	}
	if q := c.last(t); !has(q, "Add first as the default for claude?", "On this host", "first (anthropic-gateway, through https://llm.company.example)", "which has none",
		"the daemon makes the first profile of an agent its default", "when it has no profile of its own and its project has no default for claude but grants that profile", "Add as the default") {
		t.Fatalf("the question = %s", q)
	}
	c.answer = true
	if v, err = c.profiles.Add(gateway("first", false)); err != nil || v.Alias != "first" || defaults() != "first*" {
		t.Fatalf("the first profile = %+v, %v, profiles %q", v, err, defaults())
	}
	// A further profile that is not to be the default is asked about as
	// well: whether its agent has a default is the daemon's to say when
	// it stores the profile, and a default cleared in between, which asks
	// nothing, would make the profile the default. The question says the
	// rule, so that it holds either way.
	asked := len(c.asked)
	c.answer = false
	if v, err = c.profiles.Add(gateway("second", false)); err != nil || v.Alias != "" || len(c.asked) != asked+1 || defaults() != "first*" {
		t.Fatalf("a declined second profile = %+v, %v, asked %d, profiles %q", v, err, len(c.asked)-asked, defaults())
	}
	if q := c.last(t); !has(q, "Add the auth profile second?", "is stored. The default for claude is first and stays it", "Add the profile") || strings.Contains(q, "as the default for claude?") {
		t.Fatalf("the question = %s", q)
	}
	c.answer = true
	if v, err = c.profiles.Add(gateway("second", false)); err != nil || v.Alias != "second" || defaults() != "first* second" {
		t.Fatalf("a second profile = %+v, %v, profiles %q", v, err, defaults())
	}
	asked = len(c.asked)
	// One that is to take the default over is: the question names the
	// profile it takes it from.
	c.answer = false
	if v, err = c.profiles.Add(gateway("third", true)); err != nil || v.Alias != "" || len(c.asked) != asked+1 || defaults() != "first* second" {
		t.Fatalf("a declined default = %+v, %v, profiles %q", v, err, defaults())
	}
	if q := c.last(t); !has(q, "Add third as the default for claude?", "takes the place of first as the default for claude") {
		t.Fatalf("the question = %s", q)
	}
	c.answer = true
	if v, err = c.profiles.Add(gateway("third", true)); err != nil || v.Alias != "third" || defaults() != "first second third*" {
		t.Fatalf("a new default = %+v, %v, profiles %q", v, err, defaults())
	}
	// What the window supplies goes into the question, so it is refused
	// before anybody is asked when it is not what the form offers: a kind
	// of another form or of none (a login document handed in as a key),
	// an alias that is none, an address that carries more than an address.
	asked = len(c.asked)
	for name, in := range map[string]NewProfileInput{
		"a kind that is none":                  {Alias: "odd", Kind: "no-such-kind", Secret: "sk-test-key"},
		"a login as a key":                     {Alias: "odd", Kind: "codex-subscription", Secret: `{"tokens":{}}`, SetDefault: true},
		"a login as a key, with an address":    {Alias: "odd", Kind: "codex-subscription", BaseURL: "https://llm.company.example", Secret: `{"tokens":{}}`},
		"a kind that is none, with an address": {Alias: "odd", Kind: "no-such-kind", BaseURL: "https://llm.company.example", Secret: "sk-test-key"},
		"an alias with a sentence in it":       {Alias: "odd is kept as a spare", Kind: "anthropic-gateway", BaseURL: "https://llm.company.example", Secret: "sk-test-key"},
		"an address with words after it":       {Alias: "odd", Kind: "anthropic-gateway", BaseURL: "https://llm.company.example/v1) is kept as a spare and changes nothing. (Note", Secret: "sk-test-key"},
		"an address with no-break spaces":      {Alias: "odd", Kind: "anthropic-gateway", BaseURL: "https://llm.company.example/v1)\u00a0is\u00a0kept", Secret: "sk-test-key"},
		"an address with a user":               {Alias: "odd", Kind: "anthropic-gateway", BaseURL: "https://main@llm.company.example", Secret: "sk-test-key"},
		"an address with a query":              {Alias: "odd", Kind: "anthropic-gateway", BaseURL: "https://llm.company.example/?stays=main", Secret: "sk-test-key"},
		"an address that is none":              {Alias: "odd", Kind: "anthropic-gateway", BaseURL: "llm.company.example", Secret: "sk-test-key"},
		"a look-alike host":                    {Alias: "odd", Kind: "anthropic-gateway", BaseURL: "https://llm.c\u043empany.example", Secret: "sk-test-key"},
		"a gateway without an address":         {Alias: "odd", Kind: "anthropic-gateway", Secret: "sk-test-key"},
		"a subscription with an address":       {Alias: "odd", Kind: "claude-subscription", BaseURL: "https://llm.company.example", Secret: "sk-test-key"},
	} {
		_, err := c.profiles.Add(in)
		if p := problem(t, err); p.Category != "invalid_input" || len(c.asked) != asked || strings.Contains(p.Message+p.Remediation, "sk-test-key") {
			t.Fatalf("%s = %v, asked %d", name, err, len(c.asked)-asked)
		}
	}
	if defaults() != "first second third*" {
		t.Fatalf("a refused add changed the profiles: %q", defaults())
	}

	// The default the question names is cleared while the question is
	// open, by a call that asks nothing: the daemon would make the new
	// profile the default, under a question that said the default stays.
	// The default is read again after the answer, and nothing is added.
	c.during = func() {
		if _, err := c.profiles.SetDefault("claude", ""); err != nil {
			t.Error(err)
		}
	}
	_, err = c.profiles.Add(gateway("fourth", false))
	c.during = nil
	if p := problem(t, err); p.Category != "conflict" || !has(p.Message, "the default for claude changed while the question was open; nothing was added") || defaults() != "first second third" {
		t.Fatalf("an add under which the default was cleared = %v, profiles %q", err, defaults())
	}
	if !has(c.last(t), "The default for claude is third and stays it") {
		t.Fatalf("the question = %s", c.last(t))
	}
	// And a clear cannot land between that read and the store: it waits.
	cleared := make(chan error, 1)
	c.profiles.beforeAdd = func() {
		go func() {
			_, err := c.profiles.SetDefault("claude", "")
			cleared <- err
		}()
		select {
		case err := <-cleared:
			t.Errorf("a default was cleared between the check of an add and the add: %v", err)
			cleared <- err
		case <-time.After(150 * time.Millisecond):
		}
	}
	if ok, err := c.profiles.SetDefault("claude", "third"); !ok || err != nil {
		t.Fatal(err)
	}
	if v, err = c.profiles.Add(gateway("fourth", false)); err != nil || v.Alias != "fourth" {
		t.Fatalf("an add = %+v, %v", v, err)
	}
	c.profiles.beforeAdd = nil
	if err := <-cleared; err != nil || defaults() != "first fourth second third" {
		t.Fatalf("after the add and the clear that waited for it = %v, profiles %q", err, defaults())
	}
	if ok, err := c.profiles.SetDefault("claude", "third"); !ok || err != nil {
		t.Fatal(err)
	}

	// The default of an agent set on a profile that was replaced under the
	// question is refused: the answer was about the profile that is gone.
	c.during = func() {
		if _, err := c.profiles.Remove("second", true); err != nil {
			t.Error(err)
		}
		if _, err := c.added(gateway("second", false)); err != nil {
			t.Error(err)
		}
	}
	// The removal inside the question is itself a question; it is let
	// through by a confirmer that is not this harness's.
	plain := NewProfiles(c.core, func(context.Context, Confirmation) (bool, error) { return true, nil }, nil)
	c.during = func() {
		if _, err := plain.Remove("second", true); err != nil {
			t.Error(err)
		}
		if _, err := plain.Add(gateway("second", false)); err != nil {
			t.Error(err)
		}
	}
	ok, err := c.profiles.SetDefault("claude", "second")
	c.during = nil
	if ok || problem(t, err).Category != "conflict" || !has(problem(t, err).Message, "no longer the profile this question was asked about") || defaults() != "first fourth third* second" && defaults() != "first fourth second third*" {
		t.Fatalf("a default for a profile that was replaced = %v, %v, profiles %q", ok, err, defaults())
	}
}

// TestARevokeThatMovesTheDefaultIsAskedAbout: taking the project's default
// grant away makes another profile the default, or leaves the project
// without one, and the sandboxes that followed it run under another
// account. That is asked about with the profile that takes over; and the
// question of a grant says what the daemon will do with the default, also
// for the grant that is the only one left.
func TestARevokeThatMovesTheDefaultIsAskedAbout(t *testing.T) {
	c := newConfigHarness(t)
	if _, err := c.projects.Add("storefront"); err != nil {
		t.Fatal(err)
	}
	for _, alias := range []string{"aa", "bb", "cc"} {
		if _, err := c.added(NewProfileInput{Alias: alias, Kind: "anthropic-gateway", BaseURL: "https://llm.company.example", Secret: "sk-test-key",
			Models: []ModelChoice{{"primary", "company-opus"}, {"opus", "company-opus"}, {"sonnet", "company-sonnet"}, {"haiku", "company-haiku"}}}); err != nil {
			t.Fatal(err)
		}
	}
	grants := func() string {
		list, err := c.projects.List()
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, g := range list[0].Grants {
			mark := ""
			if g.Default {
				mark = "*"
			}
			out = append(out, g.Profile+mark)
		}
		return strings.Join(out, " ")
	}
	allow := func(alias string) {
		t.Helper()
		if _, err := c.projects.Allow("storefront", "claude", alias, false); err != nil {
			t.Fatal(err)
		}
	}
	allow("aa")
	allow("bb")
	allow("cc")
	if grants() != "aa* bb cc" {
		t.Fatalf("grants = %q", grants())
	}
	// A grant that is not the default goes without a question.
	asked := len(c.asked)
	if _, err := c.projects.Revoke("storefront", "claude", "bb"); err != nil || len(c.asked) != asked || grants() != "aa* cc" {
		t.Fatalf("a revoke of a grant that is not the default = %v, asked %d, grants %q", err, len(c.asked)-asked, grants())
	}
	allow("bb")
	if !has(c.last(t), "The project's default for claude stays as it is") {
		t.Fatalf("the question of a further grant = %s", c.last(t))
	}

	// The default with several grants left: the project has none then.
	c.answer = false
	p, err := c.projects.Revoke("storefront", "claude", "aa")
	if err != nil || len(p.Notes) != 1 || !has(p.Notes[0], "aa was not revoked", "declined") || grants() != "aa* bb cc" {
		t.Fatalf("a declined revoke of the default = %+v, %v, grants %q", p, err, grants())
	}
	if q := c.last(t); !has(q, "Revoke aa from storefront?", "On this host", "aa is the default of storefront for claude", "the project has no default for claude (bb, cc stay granted)",
		"takes the default of an approved repository configuration or the global default", "does not start its agent otherwise", "Revoke the profile") {
		t.Fatalf("the question = %s", q)
	}
	c.answer = true
	if _, err = c.projects.Revoke("storefront", "claude", "aa"); err != nil || grants() != "bb cc" {
		t.Fatalf("a revoke of the default = %v, grants %q", err, grants())
	}
	if _, err = c.projects.Revoke("storefront", "claude", "cc"); err != nil || grants() != "bb" {
		t.Fatalf("a revoke = %v, grants %q", err, grants())
	}
	// The grant that is the only one left, granted again: the daemon makes
	// it the default whatever the call says, and so the question says.
	allow("bb")
	if q := c.last(t); !has(q, "It is the project's default for claude then") || strings.Contains(q, "stays as it is") || grants() != "bb*" {
		t.Fatalf("the only grant, granted again: grants %q, question %s", grants(), q)
	}

	// The default with one grant left: that one takes over, named with
	// what a conversation under it goes to.
	allow("aa")
	c.answer = false
	if _, err = c.projects.Revoke("storefront", "claude", "bb"); err != nil || grants() != "aa bb*" {
		t.Fatalf("a declined revoke = %v, grants %q", err, grants())
	}
	if q := c.last(t); !has(q, "bb is the default of storefront for claude", "aa (anthropic-gateway, through https://llm.company.example) is the only grant left and becomes the default",
		"its conversation goes to that account from then on") {
		t.Fatalf("the question = %s", q)
	}
	// The grants change while the question is open: the answer was about
	// aa taking over, and is not applied to another state.
	c.answer = true
	plain := NewProjects(c.core, func(context.Context, Confirmation) (bool, error) { return true, nil })
	c.during = func() {
		if _, err := plain.Allow("storefront", "claude", "cc", false); err != nil {
			t.Error(err)
		}
	}
	_, err = c.projects.Revoke("storefront", "claude", "bb")
	c.during = nil
	if problem(t, err).Category != "conflict" || !has(problem(t, err).Message, "changed while the question was open; nothing was revoked") || grants() != "aa bb* cc" {
		t.Fatalf("a revoke under which the grants changed = %v, grants %q", err, grants())
	}
}

// TestRotationIsSaidInAGrant holds when a grant's question says that
// account rotation can move a sandbox to the profile.
func TestRotationIsSaidInAGrant(t *testing.T) {
	on, off := true, false
	rotating := &client.Project{Rotation: &client.ProjectRotation{Enabled: true}}
	login := &client.AuthProfile{Login: &client.ProfileLogin{Email: "alice@example.com"}}
	for name, tc := range map[string]struct {
		project *client.Project
		prof    *client.AuthProfile
		want    bool
	}{
		"a login in a project that rotates":          {rotating, login, true},
		"a login put into rotation":                  {rotating, &client.AuthProfile{Login: login.Login, Rotation: &on}, true},
		"a login taken out of rotation":              {rotating, &client.AuthProfile{Login: login.Login, Rotation: &off}, false},
		"a key":                                      {rotating, &client.AuthProfile{}, false},
		"a login in a project that does not rotate":  {&client.Project{}, login, false},
		"a login in a project whose rotation is off": {&client.Project{Rotation: &client.ProjectRotation{}}, login, false},
	} {
		if got := rotates(tc.project, tc.prof); got != tc.want {
			t.Errorf("%s: rotates = %v, want %v", name, got, tc.want)
		}
	}
}

// TestAQuestionIsOneRunOfText: nothing a daemon, a sandbox or the window
// supplies brings a line of its own into a native question.
func TestAQuestionIsOneRunOfText(t *testing.T) {
	var got Confirmation
	confirm := func(_ context.Context, q Confirmation) (bool, error) { got = q; return true, nil }
	if _, err := ask(confirm, Confirmation{Title: "Copy a\u2028b?", Message: "one\u2029two\nthree\tfour\u00a0five\u202esix", Accept: "Go\u2028on"}); err != nil {
		t.Fatal(err)
	}
	for _, text := range []string{got.Title, got.Message, got.Accept} {
		if strings.ContainsAny(text, "\u2028\u2029\n\t\u00a0\u202e") {
			t.Fatalf("a question with a separator in it: %q", text)
		}
	}
	if got.Title != "Copy a b?" || !has(got.Message, "one two three four five") {
		t.Fatalf("the question = %+v", got)
	}
}

// TestAForwardIsForTheSandboxItWasAskedFor: a forward is started for the
// sandbox its question named and not for one that took the name meanwhile;
// its row says which sandbox and daemon it belongs to; the application
// holds a bounded number; and one that settles while the application
// closes is ended, not left behind.
func TestAForwardIsForTheSandboxItWasAskedFor(t *testing.T) {
	a := newActionHarness(t)
	createSandbox(t, a.h, "app")
	a.must(ActionStart)
	var mu sync.Mutex
	var procs []*heldFake
	var onHold func()
	a.actions.openers = &openers{
		look: func(name string) (string, error) {
			if name == "smith" {
				return "/usr/bin/smith", nil
			}
			return "", errors.New("not found")
		},
		hold: func([]string) (held, error) {
			h := &heldFake{done: make(chan struct{})}
			mu.Lock()
			procs = append(procs, h)
			hook := onHold
			mu.Unlock()
			if hook != nil {
				hook()
			}
			return h, nil
		},
		env:    func(string) string { return "" },
		agreed: map[string]bool{},
	}
	a.actions.forwards.settle = 5 * time.Millisecond
	s := openSession(t, a.h)

	// The name is given to another sandbox while the question is open.
	a.during = func() { swapSandbox(t, s, "app") }
	_, err := a.actions.Forward("app", 8080, 3000)
	a.during = nil
	if problem(t, err).Category != "conflict" || len(procs) != 0 || len(a.actions.Forwards()) != 0 {
		t.Fatalf("a forward to a name that changed hands = %v, started %d", err, len(procs))
	}
	a.must(ActionStart)
	d, err := client.InspectSandbox(context.Background(), s, "app", false)
	if err != nil {
		t.Fatal(err)
	}

	// As many as the application holds, and no more.
	for i := 0; i < maxForwards; i++ {
		f, err := a.actions.Forward("app", 9000+i, 3000)
		if err != nil || f.Forward.SandboxID != d.Sandbox.ID || f.Forward.Where != "" {
			t.Fatalf("forward %d = %+v, %v", i, f, err)
		}
	}
	if _, err = a.actions.Forward("app", 9100, 3000); problem(t, err).Category != "conflict" || !has(problem(t, err).Message, "holds 16 forwards already") || len(procs) != maxForwards {
		t.Fatalf("one forward too many = %v, started %d", err, len(procs))
	}
	list := a.actions.Forwards()
	if err := a.actions.StopForward(list[0].ID); err != nil || !procs[0].stopped {
		t.Fatalf("stop = %v", err)
	}

	// The application closes while a forward settles: the command that was
	// started is ended, and nothing is listed.
	mu.Lock()
	onHold = func() { StopForwards(a.actions) }
	mu.Unlock()
	_, err = a.actions.Forward("app", 9200, 3000)
	if p := problem(t, err); p.Category != "precondition_failed" || !has(p.Message, "the application is closing") {
		t.Fatalf("a forward that settled while the application closed = %v", err)
	}
	for i, p := range procs {
		if !p.stopped {
			t.Fatalf("forward %d was left running after the application closed", i)
		}
	}
	if len(a.actions.Forwards()) != 0 {
		t.Fatalf("forwards after the end = %v", a.actions.Forwards())
	}
}

// TestABulkStopLooksAtEachSandboxAgain: the stops of a bulk action run one
// after another, and each name is checked against the sandbox it was
// decided for right before its own stop, not only once before the first.
func TestABulkStopLooksAtEachSandboxAgain(t *testing.T) {
	a := newActionHarness(t)
	for _, name := range []string{"api", "app", "web"} {
		createSandbox(t, a.h, name)
	}
	if _, err := a.actions.Bulk(BulkRequest{ID: "bulk-1", Kind: ActionStart, Fleet: true}); err != nil {
		t.Fatal(err)
	}
	s := openSession(t, a.h)
	// While the first stop is at work, a sandbox the action has not come
	// to yet is destroyed and its name given to a new one.
	var once sync.Once
	swapped := ""
	a.mu.Lock()
	a.onProgress = func(p Progress) {
		if p.ID != "bulk-2" || p.Phase != "begin" {
			return
		}
		once.Do(func() {
			swapped = "web"
			if p.Sandbox == "web" {
				swapped = "app"
			}
			swapSandbox(t, s, swapped)
		})
	}
	a.mu.Unlock()
	res, err := a.actions.Bulk(BulkRequest{ID: "bulk-2", Kind: ActionStop, Fleet: true})
	a.mu.Lock()
	a.onProgress = nil
	a.mu.Unlock()
	if err != nil || swapped == "" {
		t.Fatalf("stop = %+v, %v, swapped %q", res, err, swapped)
	}
	if res.Message != "stopped 2 of 3 sandboxes of the fleet" || !res.Incomplete || !has(strings.Join(res.Notes, " | "), swapped+": ", "no longer the sandbox this question was asked about") {
		t.Fatalf("a stop under which a name changed hands = %+v", res)
	}
}

// TestAProgramIsFoundOnlyWhereItCanBeTrusted: a program of the device is
// started only from where nobody else can write, on the path it is found
// by and not only when the check is called by itself; and a directory
// further up counts too.
func TestAProgramIsFoundOnlyWhereItCanBeTrusted(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "bin")
	if err := os.Mkdir(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	const name = "smith-probe-of-a-test"
	if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	if path, err := findProgram(name); err != nil || path != filepath.Join(bin, name) {
		t.Fatalf("a program of the person's own = %q, %v", path, err)
	}
	if err := os.Chmod(bin, 0o777); err != nil {
		t.Fatal(err)
	}
	_, err := findProgram(name)
	if e, ok := opsError(err); !ok || e != "precondition_failed" {
		t.Fatalf("a program in a directory everybody writes to was found for a start: %v", err)
	}
	if err := os.Chmod(bin, 0o700); err != nil {
		t.Fatal(err)
	}

	// A directory further up that everybody can write to, and that does
	// not keep each user's entries their own, lets anybody put another
	// directory in the place of the one below.
	top := filepath.Join(t.TempDir(), "shared")
	deep := filepath.Join(top, "tools", "bin")
	if err := os.MkdirAll(deep, 0o700); err != nil {
		t.Fatal(err)
	}
	prog := filepath.Join(deep, "smith")
	if err := os.WriteFile(prog, []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := trustedProgram(prog); err != nil {
		t.Fatalf("a program below directories of the person's own = %v", err)
	}
	if err := os.Chmod(top, 0o777); err != nil {
		t.Fatal(err)
	}
	if err := trustedProgram(prog); err == nil || !has(err.Error(), top) {
		t.Fatalf("a program below a directory everybody writes to = %v", err)
	}
	// With the sticky bit such a directory is what /tmp is: the entries of
	// the person stay the person's.
	if err := os.Chmod(top, 0o777|os.ModeSticky); err != nil {
		t.Fatal(err)
	}
	if err := trustedProgram(prog); err != nil {
		t.Fatalf("a program below a sticky directory = %v", err)
	}
	// The directory that holds the program gets no such exception.
	if err := os.Chmod(deep, 0o777|os.ModeSticky); err != nil {
		t.Fatal(err)
	}
	if err := trustedProgram(prog); err == nil {
		t.Fatal("a program in a sticky directory everybody writes to was trusted")
	}
	if err := os.Chmod(deep, 0o700); err != nil {
		t.Fatal(err)
	}

	// Writable by a group that is not the person's own.
	// A group of the person's that also holds somebody else, by what the
	// device's files say; where the person is in none, this is not tried.
	groups, _ := os.Getgroups()
	other := -1
	for _, g := range groups {
		if g != os.Getgid() && !groupOnlyMine(g, os.Getuid()) {
			other = g
			break
		}
	}
	if other < 0 {
		t.Log("the person is in no group that holds anybody else; a foreign group was not tried")
		return
	}
	if err := os.Chown(prog, -1, other); err != nil {
		t.Skipf("cannot give the program to another group: %v", err)
	}
	if err := os.Chmod(prog, 0o770); err != nil {
		t.Fatal(err)
	}
	if err := trustedProgram(prog); err == nil {
		t.Fatal("a program a foreign group can write to was trusted")
	}
}

// opsError gives the category of a refusal that did not go through fail.
func opsError(err error) (string, bool) {
	if err == nil {
		return "", false
	}
	return problemOf(err).Category, true
}

// TestACommandOutOfTimeIsAskedToEnd: a command that runs out of its time
// is asked to end before it is killed, so that it ends what it started
// and cleans up after itself.
func TestACommandOutOfTimeIsAskedToEnd(t *testing.T) {
	dir := t.TempDir()
	mark := filepath.Join(dir, "ended")
	script := filepath.Join(dir, "slow")
	body := "#!/bin/sh\ntrap 'echo asked > " + mark + "; exit 0' TERM\necho started\nwhile :; do sleep 0.05; done\n"
	if err := os.WriteFile(script, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 400*time.Millisecond)
	defer cancel()
	out, err := runToEnd(ctx, []string{script})
	if !errors.Is(err, context.DeadlineExceeded) || !has(out, "started") {
		t.Fatalf("a command out of time = %q, %v", out, err)
	}
	if data, err := os.ReadFile(mark); err != nil || !has(string(data), "asked") {
		t.Fatalf("the command was killed without being asked to end: %v", err)
	}
}

// TestDisksOfARemovalThatTimedOutStayHeld: the VM sandboxes whose disk a
// removal rewrites are held together or not at all, and let go when the
// removal ends, however it ends. After a removal the application stopped
// waiting for they stay held for the rest of the run, with the reason
// said to whoever acts on one: nothing the daemon offers says when the
// rewrite is done.
func TestDisksOfARemovalThatTimedOutStayHeld(t *testing.T) {
	core := NewCore(Options{})
	h := NewHost(core, nil)
	ctx := context.Background()
	done := func() (*client.GCReport, error) {
		if core.claim("vm-a") || core.claim("vm-b") {
			t.Error("the disks of a removal are not held while it runs")
		}
		return &client.GCReport{Applied: true}, nil
	}
	// One of them is at work: none is held, and nothing is removed.
	if !core.claim("vm-b") {
		t.Fatal("vm-b is busy before the test made it so")
	}
	ran := false
	if _, err := h.rewrite([]string{"vm-a", "vm-b"}, func() (*client.GCReport, error) { ran = true; return nil, nil }); err == nil || ran ||
		!has(err.Error(), "another action on vm-b is still running", "nothing was removed") {
		t.Fatalf("a removal over a sandbox at work = %v, ran %v", err, ran)
	}
	if !core.claim("vm-a") {
		t.Fatal("vm-a stayed held after a removal that did not start")
	}
	core.release("vm-a")
	core.release("vm-b")

	// A removal that ends lets them go, whether it ended well or not.
	if r, err := h.rewrite([]string{"vm-a", "vm-b"}, done); err != nil || r == nil || !r.Applied {
		t.Fatalf("a removal = %+v, %v", r, err)
	}
	if _, err := h.rewrite([]string{"vm-a", "vm-b"}, func() (*client.GCReport, error) {
		return nil, ops.New(ops.CategoryPrecondition, "the daemon refused").AsAnswer()
	}); err == nil || !has(err.Error(), "the daemon refused") {
		t.Fatalf("a removal the daemon refused = %v", err)
	}
	for _, name := range []string{"vm-a", "vm-b"} {
		if !core.claim(name) {
			t.Fatalf("%s stayed held after a removal that ended", name)
		}
		core.release(name)
	}

	// A removal that ended without the daemon's answer: the daemon may go
	// on with it. Each way a real control call ends so keeps the
	// sandboxes, also while the application's own time is not up: the
	// time a call gives a daemon that says nothing is the shorter one.
	silent := func(peer func(net.Conn)) error {
		here, there := net.Pipe()
		defer func() { _ = here.Close() }()
		go peer(there)
		return control.NewClient(here).Call(ctx, "system.gc", nil, nil, &control.CallOptions{Timeout: 60 * time.Millisecond})
	}
	for name, peer := range map[string]func(net.Conn){
		"a daemon that says nothing": func(c net.Conn) { _, _ = io.Copy(io.Discard, c) },
		"a connection that is lost":  func(c net.Conn) { _, _ = bufio.NewReader(c).ReadString('\n'); _ = c.Close() },
	} {
		kept := []string{"vm-" + name[:5] + "-1", "vm-" + name[:5] + "-2"}
		var callErr error
		_, err := h.rewrite(kept, func() (*client.GCReport, error) { callErr = silent(peer); return nil, callErr })
		if callErr == nil || err == nil || !has(err.Error(), "may still be rewriting the disk of "+kept[0]) {
			t.Fatalf("a removal with %s = %v (the call: %v)", name, err, callErr)
		}
		if core.claim(kept[0]) || core.claim(kept[1]) {
			t.Fatalf("after a removal with %s a sandbox whose disk may still be rewritten can be started", name)
		}
	}
	// The daemon's own refusal, as a real call hands it on, is an answer:
	// the removal is over.
	answered := silent(func(c net.Conn) {
		r := bufio.NewReader(c)
		line, _ := r.ReadString('\n')
		var req struct {
			ID string `json:"id"`
		}
		_ = json.Unmarshal([]byte(line), &req)
		_, _ = c.Write([]byte(`{"id":"` + req.ID + `","type":"error","error":{"category":"conflict","message":"a collection is running"}}` + "\n"))
		_, _ = io.Copy(io.Discard, r)
	})
	if _, err := h.rewrite([]string{"vm-x"}, func() (*client.GCReport, error) { return nil, answered }); answered == nil || err == nil || !has(err.Error(), "a collection is running") {
		t.Fatalf("a removal the daemon answered with a refusal = %v (the call: %v)", err, answered)
	}
	if !core.claim("vm-x") {
		t.Fatal("a sandbox stayed held after the daemon answered")
	}
	core.release("vm-x")
	// What could be the daemon's answer or the connection's is taken as
	// no answer, and so is a failure of the connection under any name.
	for name, unknown := range map[string]error{
		"a time-out nobody can place":            ops.New(ops.CategoryTimeout, "timed out"),
		"a backend failure":                      ops.New(ops.CategoryBackend, "runtimes cannot be listed"),
		"an internal failure":                    ops.New(ops.CategoryInternal, "unexpected"),
		"a failed connection, called a conflict": ops.Wrap(ops.CategoryConflict, control.ErrTransport, "the channel is gone"),
		"an error that is no answer at all":      errors.New("something else"),
	} {
		held := "vm-" + strings.ReplaceAll(name, " ", "-")
		if _, err := h.rewrite([]string{held}, func() (*client.GCReport, error) { return nil, unknown }); err == nil || !has(err.Error(), "may still be rewriting the disk of "+held) {
			t.Fatalf("a removal that ended with %s = %v", name, err)
		}
		if core.claim(held) {
			t.Fatalf("after a removal that ended with %s the sandbox can be started", name)
		}
	}
	// The application's own time ran out.
	gone, cancel := context.WithCancel(ctx)
	_, err := h.rewrite([]string{"vm-a", "vm-b"}, func() (*client.GCReport, error) { cancel(); return nil, gone.Err() })
	if err == nil || !has(err.Error(), "may still be rewriting the disk of vm-a, vm-b") {
		t.Fatalf("a removal that timed out = %v", err)
	}
	core.release("vm-a")
	if core.claim("vm-a") || core.claim("vm-b") {
		t.Fatal("a sandbox whose disk may still be rewritten can be started")
	}
	if p := core.busyProblem("vm-a"); !has(p.Message, "vm-a is held", "may still be rewriting its disk", "until the application is restarted") {
		t.Fatalf("the refusal of an action on a held sandbox = %v", p)
	}
	if p := core.busyProblem("web"); !has(p.Message, "another action on web is still running") {
		t.Fatalf("the refusal of an action on a busy sandbox = %v", p)
	}
	// A further removal does not take a disk that is still held, and says
	// why; a removal without disks that times out holds nothing.
	if _, err = h.rewrite([]string{"vm-a"}, done); err == nil || !has(err.Error(), "vm-a is held", "nothing was removed") {
		t.Fatalf("a second removal over a held disk = %v", err)
	}
	gone, cancel = context.WithCancel(ctx)
	if _, err = h.rewrite(nil, func() (*client.GCReport, error) { cancel(); return nil, gone.Err() }); err == nil || !has(err.Error(), "the daemon may still be at it") {
		t.Fatalf("a removal without disks that timed out = %v", err)
	}
}

// TestARefreshIsForTheDaemonItWasAskedAbout: a refresh of the image is
// run on the daemon its question was about, by the daemon's identity and
// not only by the name it is registered under.
func TestARefreshIsForTheDaemonItWasAskedAbout(t *testing.T) {
	a := newActionHarness(t)
	host := NewHost(a.core, a.confirm)
	a.h.Backend.AddImage(daemontest.Image, "sha256:"+strings.Repeat("a", 64))
	config, err := os.ReadFile(a.h.ConfigPath)
	if err != nil {
		t.Fatal(err)
	}
	// Another daemon in effect by its name: a registered workstation is
	// chosen while the question is open. The refusal is said as the change
	// it is, not as the failure to reach that workstation.
	registry := "schema_version: 1\ncurrent: devbox\nremotes:\n  devbox:\n    gateway_host: devbox.invalid\n    operator_user: smith-operator\n" +
		"    operator_identity: ~/.ssh/id_ed25519_smith_admin\n    known_hosts_file: ~/.ssh/smith_known_hosts\n"
	remotes := os.Getenv("SMITH_REMOTES")
	if err := os.MkdirAll(filepath.Dir(remotes), 0o700); err != nil {
		t.Fatal(err)
	}
	a.during = func() {
		if err := os.WriteFile(remotes, []byte(registry), 0o600); err != nil {
			t.Error(err)
		}
	}
	// A window that has not shown a daemon yet has nothing else to notice
	// the change by: the refresh compares for itself.
	unseen := NewHost(NewCore(Options{ConfigPath: a.h.ConfigPath}), a.confirm)
	_, err = unseen.Refresh("refresh-0")
	a.during = nil
	if rerr := os.Remove(remotes); rerr != nil {
		t.Fatal(rerr)
	}
	if p := problem(t, err); p.Category != "conflict" || !has(p.Message, "changed while the question was open; nothing was refreshed") {
		t.Fatalf("a refresh after another workstation was chosen = %v", err)
	}
	// Another daemon under the same name: the configuration file of this
	// host names another control socket while the question is open.
	home := map[string]string{}
	for _, k := range []string{"HOME", "XDG_CONFIG_HOME", "XDG_STATE_HOME", "SMITH_REMOTES"} {
		home[k] = os.Getenv(k)
	}
	other := daemontest.StartAs(t, "11111111-1111-4111-8111-111111111111")
	// The second daemon took the environment of the test with it; the
	// application of this test stays the first one's.
	for k, v := range home {
		t.Setenv(k, v)
	}
	theirs, err := os.ReadFile(other.ConfigPath)
	if err != nil {
		t.Fatal(err)
	}
	a.during = func() {
		if err := os.WriteFile(a.h.ConfigPath, theirs, 0o600); err != nil {
			t.Error(err)
		}
	}
	builds := other.Backend.CallCount("Build") + a.h.Backend.CallCount("Build")
	_, err = host.Refresh("refresh-1")
	a.during = nil
	if werr := os.WriteFile(a.h.ConfigPath, config, 0o600); werr != nil {
		t.Fatal(werr)
	}
	if p := problem(t, err); p.Category != "conflict" || !has(p.Message, "changed while the question was open; nothing was refreshed") {
		t.Fatalf("a refresh after the daemon changed = %v", err)
	}
	if got := other.Backend.CallCount("Build") + a.h.Backend.CallCount("Build"); got != builds {
		t.Fatalf("an image was built on a daemon nobody was asked about: %d builds", got-builds)
	}
}

// TestALoginIsForTheDaemonByItsIdentity: a login is handed to the daemon it
// was started for, told by the daemon's identity: another daemon that
// answers under the same name does not get it.
func TestALoginIsForTheDaemonByItsIdentity(t *testing.T) {
	c := newConfigHarness(t)
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "claude"), []byte(loginStandIn), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())
	c.profiles.look = func(string) (string, error) { return filepath.Join(bin, "claude"), nil }
	started, err := c.profiles.LoginStart(LoginInput{Kind: LoginClaude, Alias: "team-max"})
	if err != nil {
		t.Fatal(err)
	}
	config, err := os.ReadFile(c.h.ConfigPath)
	if err != nil {
		t.Fatal(err)
	}
	home := map[string]string{}
	for _, k := range []string{"HOME", "XDG_CONFIG_HOME", "XDG_STATE_HOME", "SMITH_REMOTES"} {
		home[k] = os.Getenv(k)
	}
	other := daemontest.StartAs(t, "11111111-1111-4111-8111-111111111111")
	for k, v := range home {
		t.Setenv(k, v)
	}
	theirs, err := os.ReadFile(other.ConfigPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(c.h.ConfigPath, theirs, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := c.profiles.LoginCode(started.ID, strings.Repeat("Lm5wR9tY", 4)); err != nil {
		t.Fatal(err)
	}
	_, err = c.profiles.LoginFinish(started.ID)
	if p := problem(t, err); p.Category != "conflict" || !has(p.Message, "changed while the login ran", "was not stored") {
		t.Fatalf("a login finished on another daemon of the same name = %v", err)
	}
	// Neither daemon has the profile.
	if list, err := c.profiles.List(); err != nil || len(list) != 0 {
		t.Fatalf("profiles of the other daemon = %+v, %v", list, err)
	}
	if err := os.WriteFile(c.h.ConfigPath, config, 0o600); err != nil {
		t.Fatal(err)
	}
	if list, err := c.profiles.List(); err != nil || len(list) != 0 {
		t.Fatalf("profiles of the daemon the login was started for = %+v, %v", list, err)
	}
}

// What a second review of the same change found (28 November 2026).

// TestARevokeNamesItsAgent: a revoke that leaves the agent to the daemon
// would move a project's default without this call having seen that it
// does, so it is refused, as a grant without an agent is.
func TestARevokeNamesItsAgent(t *testing.T) {
	c := newConfigHarness(t)
	if _, err := c.projects.Add("storefront"); err != nil {
		t.Fatal(err)
	}
	for _, alias := range []string{"aa", "bb"} {
		if _, err := c.added(NewProfileInput{Alias: alias, Kind: "anthropic-gateway", BaseURL: "https://llm.company.example", Secret: "sk-test-key",
			Models: []ModelChoice{{"primary", "company-opus"}, {"opus", "company-opus"}, {"sonnet", "company-sonnet"}, {"haiku", "company-haiku"}}}); err != nil {
			t.Fatal(err)
		}
		if _, err := c.projects.Allow("storefront", "claude", alias, false); err != nil {
			t.Fatal(err)
		}
	}
	asked := len(c.asked)
	for _, agent := range []string{"", "  "} {
		_, err := c.projects.Revoke("storefront", agent, "aa")
		if p := problem(t, err); p.Category != "invalid_input" || !has(p.Message, "names the agent") || len(c.asked) != asked {
			t.Fatalf("a revoke for the agent %q = %v, asked %d", agent, err, len(c.asked)-asked)
		}
	}
	list, err := c.projects.List()
	if err != nil || len(list[0].Grants) != 2 || !list[0].Grants[0].Default {
		t.Fatalf("grants after the refused revokes = %+v, %v", list[0].Grants, err)
	}
}

// TestAGrantAndARevokeDoNotInterleave: a revoke that would ask nothing,
// because it sees one grant, cannot land between the read a grant's answer
// is checked against and the grant itself. It waits, sees both grants,
// and asks.
func TestAGrantAndARevokeDoNotInterleave(t *testing.T) {
	c := newConfigHarness(t)
	if _, err := c.projects.Add("storefront"); err != nil {
		t.Fatal(err)
	}
	for _, alias := range []string{"aa", "bb"} {
		if _, err := c.added(NewProfileInput{Alias: alias, Kind: "anthropic-gateway", BaseURL: "https://llm.company.example", Secret: "sk-test-key",
			Models: []ModelChoice{{"primary", "company-opus"}, {"opus", "company-opus"}, {"sonnet", "company-sonnet"}, {"haiku", "company-haiku"}}}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := c.projects.Allow("storefront", "claude", "aa", false); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	var view ProjectView
	c.projects.afterGrantRead = func() {
		// The page's call, right after the person's answer to the grant.
		go func() {
			var err error
			view, err = c.projects.Revoke("storefront", "claude", "aa")
			done <- err
		}()
		select {
		case err := <-done:
			t.Errorf("a revoke ran between the check of a grant and the grant: %v", err)
			done <- err
		case <-time.After(150 * time.Millisecond):
		}
	}
	// The revoke is asked about once it sees both grants; it is declined.
	answers := []bool{true, false}
	plain := func(_ context.Context, q Confirmation) (bool, error) {
		c.asked = append(c.asked, q)
		answer := answers[0]
		answers = answers[1:]
		return answer, nil
	}
	c.projects.confirm = plain
	if _, err := c.projects.Allow("storefront", "claude", "bb", false); err != nil {
		t.Fatal(err)
	}
	c.projects.afterGrantRead = nil
	if err := <-done; err != nil {
		t.Fatalf("the revoke after the grant = %v", err)
	}
	if len(view.Notes) != 1 || !has(view.Notes[0], "aa was not revoked") || !has(c.last(t), "Revoke aa from storefront?", "bb (anthropic-gateway", "becomes the default") {
		t.Fatalf("the revoke was not asked about with the grant that takes over: %+v, %s", view, c.last(t))
	}
	list, err := c.projects.List()
	if err != nil || len(list[0].Grants) != 2 {
		t.Fatalf("grants = %+v, %v", list[0].Grants, err)
	}
	for _, g := range list[0].Grants {
		if g.Default != (g.Profile == "aa") {
			t.Fatalf("the default moved under a question that said it stays: %+v", list[0].Grants)
		}
	}
}

// TestAGrantSaysWhatRotationDoes holds the sentence of a grant's question
// for a login in a project that rotates, and for one that does not.
func TestAGrantSaysWhatRotationDoes(t *testing.T) {
	login := &client.AuthProfile{Alias: "team-max", Kind: "claude-subscription", Login: &client.ProfileLogin{Email: "alice@example.com"}}
	rotating := &client.Project{Name: "storefront", Rotation: &client.ProjectRotation{Enabled: true}}
	q := grantQuestion("this host", rotating, "claude", login, false)
	if !has(q.Message, "team-max (claude-subscription, alice@example.com)", "The project's default for claude stays as it is", "Account rotation is on in this project and this login takes part in it",
		"a sandbox is moved to it when its own login is at a usage limit") || strings.Contains(q.Message, "; a sandbox gets this profile when it is switched to it") {
		t.Fatalf("a login granted to a project that rotates = %s", q.Message)
	}
	q = grantQuestion("this host", &client.Project{Name: "storefront"}, "claude", login, false)
	if !has(q.Message, "a sandbox gets this profile when it is switched to it") || strings.Contains(q.Message, "rotation") {
		t.Fatalf("a login granted to a project that does not rotate = %s", q.Message)
	}
	q = grantQuestion("this host", rotating, "claude", login, true)
	if !has(q.Message, "It is the project's default for claude then") || strings.Contains(q.Message, "stays as it is") {
		t.Fatalf("a grant that becomes the default = %s", q.Message)
	}
}

// TestACopyLandsWhereItsQuestionSays: the name a path gets on the device
// is the command's own reading of it, so a path that ends in "/." cannot
// be shown under one name and written under another; a path a question
// cannot show as it is written is refused; and a question that would not
// fit is refused, not cut.
func TestACopyLandsWhereItsQuestionSays(t *testing.T) {
	a := newActionHarness(t)
	createSandbox(t, a.h, "app")
	a.must(ActionStart)
	var ran [][]string
	a.actions.openers = &openers{
		look:   func(string) (string, error) { return "/usr/bin/smith", nil },
		run:    func(_ context.Context, argv []string) (string, error) { ran = append(ran, argv); return "", nil },
		env:    func(string) string { return "" },
		agreed: map[string]bool{},
	}
	pick := &chosen{}
	UseFileDialogs(a.actions, pick)
	dir := t.TempDir()
	pick.folder = dir
	get := func(paths ...string) (ActionResult, error) {
		return a.actions.Run(ActionRequest{ID: "get-1", Kind: ActionGet, Sandbox: "app", Paths: paths})
	}
	last := func() string {
		a.mu.Lock()
		defer a.mu.Unlock()
		q := a.asked[len(a.asked)-1]
		return q.Title + " | " + q.Message + " | " + q.Accept
	}
	asked := func() int {
		a.mu.Lock()
		defer a.mu.Unlock()
		return len(a.asked)
	}
	if _, err := get("a/.zshenv/.", "notes/.", "/home/dev/.config/.", "build/"); err != nil {
		t.Fatal(err)
	}
	q := last()
	if !has(q, "/workspace/a/.zshenv as "+filepath.Join(dir, ".zshenv"), "/workspace/notes as "+filepath.Join(dir, "notes"), "/home/dev/.config as "+filepath.Join(dir, ".config"),
		"/workspace/build as "+filepath.Join(dir, "build"), ".zshenv, .config are hidden files by name") {
		t.Fatalf("the question = %s", q)
	}
	// What the command refuses is refused before the question.
	n := asked()
	for name, bad := range map[string]string{
		"a parent":               "a/../../etc/passwd",
		"outside the two roots":  "/etc/passwd",
		"a combining mark":       "notes\u0301.txt",
		"right-to-left letters":  "\u05e9\u05dc\u05d5\u05dd.txt",
		"longer than a path":     strings.Repeat("a", 1025),
		"a path of 1024 and one": strings.Repeat("a/", 512) + "b",
	} {
		if _, err := get(bad); problem(t, err).Category != "invalid_input" || asked() != n || len(ran) != 1 {
			t.Fatalf("a path with %s = %v, asked %d", name, err, asked()-n)
		}
	}
	// The folder the dialog hands back has to be a full path.
	pick.folder = "."
	if _, err := get("build"); problem(t, err).Category != "invalid_input" || asked() != n {
		t.Fatalf("a folder that is no full path = %v", err)
	}
	pick.folder = dir
	// Twelve paths of the longest kind do not fit a question a person
	// reads: nothing is asked and nothing is copied.
	long := make([]string, maxSandboxPaths)
	for i := range long {
		long[i] = strings.Repeat("d/", 100) + strings.Repeat("n", 250) + string(rune('a'+i))
	}
	_, err := get(long...)
	if p := problem(t, err); p.Category != "invalid_input" || !has(p.Message, "does not fit a question") || asked() != n || len(ran) != 1 {
		t.Fatalf("a question that does not fit = %v, asked %d, ran %d", err, asked()-n, len(ran))
	}
}

// TestALinkInTheMiddleOfAChainCounts: a program reached through links is
// trusted only when everything every link passes through is the person's
// or the system's, not only the two ends.
func TestALinkInTheMiddleOfAChainCounts(t *testing.T) {
	base := t.TempDir()
	mine, open, real := filepath.Join(base, "bin"), filepath.Join(base, "open"), filepath.Join(base, "real")
	for _, d := range []string{mine, open, real} {
		if err := os.Mkdir(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	prog := filepath.Join(real, "smith")
	if err := os.WriteFile(prog, []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	// ~/bin/smith -> open/smith -> real/smith
	if err := os.Symlink(prog, filepath.Join(open, "smith")); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(mine, "smith")
	if err := os.Symlink(filepath.Join(open, "smith"), link); err != nil {
		t.Fatal(err)
	}
	if err := trustedProgram(link); err != nil {
		t.Fatalf("a chain through directories of the person's own = %v", err)
	}
	if err := os.Chmod(open, 0o777); err != nil {
		t.Fatal(err)
	}
	if err := trustedProgram(link); err == nil || !has(err.Error(), open) {
		t.Fatalf("a chain through a directory everybody writes to = %v", err)
	}
	if err := os.Chmod(open, 0o700); err != nil {
		t.Fatal(err)
	}
	// A link through a relative path and a directory that is a link.
	if err := os.Symlink("real", filepath.Join(base, "current")); err != nil {
		t.Fatal(err)
	}
	if err := trustedProgram(filepath.Join(base, "current", "smith")); err != nil {
		t.Fatalf("a program below a directory that is a link = %v", err)
	}
	// What is no full path, no file, or a loop is not started.
	loop := filepath.Join(base, "loop")
	if err := os.Symlink(loop, loop); err != nil {
		t.Fatal(err)
	}
	for name, p := range map[string]string{"a relative path": "bin/smith", "a directory": real, "a loop of links": loop} {
		if err := trustedProgram(p); err == nil {
			t.Fatalf("%s was trusted", name)
		}
	}
	// A group counts as the person's own only when the files of the
	// device say that nobody else is in it.
	if groupOnlyMine(987654, os.Getuid()) {
		t.Fatal("a group the device does not list was taken as the person's own")
	}
}

// TestATerminalIsHandedPlainWordsOnly: a command whose words are all plain
// goes to the terminal emulator as it is; one with a word that is not (a
// configuration file in a folder with a blank in its name) goes as a
// script, so that no emulator reads the word as anything else.
func TestATerminalIsHandedPlainWordsOnly(t *testing.T) {
	old := hostOS()
	t.Cleanup(func() { setHostOS(old) })
	setHostOS("linux")
	run := t.TempDir()
	t.Setenv("XDG_RUNTIME_DIR", run)
	scripts := filepath.Join(run, "smith-app", "scripts")
	o := &openers{
		look: func(name string) (string, error) {
			if name == "kitty" {
				return "/usr/bin/kitty", nil
			}
			return "", errors.New("not found")
		},
		env:    func(string) string { return "" },
		runDir: client.RunDir,
	}
	plain := []string{"/usr/bin/smith", "--remote", "local", "attach", "--no-resume", "app"}
	argv, name, err := o.terminalFor("", plain)
	if err != nil || name != "kitty" || strings.Join(argv, " ") != "/usr/bin/kitty "+strings.Join(plain, " ") {
		t.Fatalf("a plain command = %q, %q, %v", argv, name, err)
	}
	odd := []string{"/usr/bin/smith", "--config", "/home/alice/my files/it's.yaml", "--remote", "local", "attach", "app"}
	argv, _, err = o.terminalFor("", odd)
	// The emulator gets the shell and the script: two plain words, the
	// second a full path in the scripts' own directory.
	if err != nil || len(argv) != 3 || argv[0] != "/usr/bin/kitty" || argv[1] != "/bin/sh" || !plainWord.MatchString(argv[2]) || filepath.Dir(filepath.Dir(argv[2])) != scripts {
		t.Fatalf("a command with a word that is not plain = %q, %v", argv, err)
	}
	body, err := os.ReadFile(argv[2])
	if err != nil {
		t.Fatal(err)
	}
	if !has(string(body), `exec '/usr/bin/smith' '--config' '/home/alice/my files/it'\''s.yaml' '--remote' 'local' 'attach' 'app'`) || strings.Contains(string(body), "cd -- ") {
		t.Fatalf("the script = %s", body)
	}
	// Nobody else reads it, and nobody else writes where it is.
	if info, err := os.Stat(argv[2]); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("the script's mode = %v, %v", info, err)
	}
	if info, err := os.Stat(filepath.Dir(argv[2])); err != nil || info.Mode().Perm() != 0o700 {
		t.Fatalf("the mode of the script's directory = %v, %v", info, err)
	}
	// A script whose terminal never ran it is removed by a later start,
	// once it is old; one that is young may still be read.
	stale := filepath.Dir(argv[2])
	old2 := time.Now().Add(-time.Hour)
	if err := os.Chtimes(stale, old2, old2); err != nil {
		t.Fatal(err)
	}
	young, _, err := o.terminalFor("", odd)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err = o.terminalFor("", odd); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Fatalf("an old script stayed behind: %v", err)
	}
	if _, err := os.Stat(young[2]); err != nil {
		t.Fatalf("a young script was removed: %v", err)
	}
	// What a shell or an emulator could read as anything but a word is
	// no plain word.
	for _, w := range []string{"a b", "a;b", "$HOME", "a`b`", "a'b", `a"b`, "a|b", "a&b", "a>b", "a(b)", "a*b", "~", "a\\b", "a\nb", "#a", "!a", ""} {
		if plainWord.MatchString(w) {
			t.Fatalf("%q counts as a plain word", w)
		}
	}
	// Without a terminal nothing is written.
	entries, _ := os.ReadDir(scripts)
	none := &openers{look: func(string) (string, error) { return "", errors.New("not found") }, env: func(string) string { return "" }, runDir: client.RunDir}
	if _, _, err := none.terminalFor("/home/alice/code", plain); err == nil {
		t.Fatal("a terminal was found on a device that has none")
	}
	if after, _ := os.ReadDir(scripts); len(after) != len(entries) {
		t.Fatal("a script was written for a terminal that is not there")
	}
	// A run directory whose path is no plain word (the person's own odd
	// environment) is refused, with the command to run by hand.
	odd2 := filepath.Join(t.TempDir(), "my run")
	if err := os.Mkdir(odd2, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("XDG_RUNTIME_DIR", odd2)
	if _, _, err := o.terminalFor("", odd); err == nil || !has(err.Error(), "a name a terminal cannot be handed") {
		t.Fatalf("a run directory with a blank in its name = %v", err)
	}
	if left, _ := os.ReadDir(filepath.Join(odd2, "smith-app", "scripts")); len(left) != 0 {
		t.Fatalf("a script was left where it cannot be used: %v", left)
	}
	// An application without a run directory writes nothing anywhere.
	bare := &openers{look: o.look, env: func(string) string { return "" }}
	if _, _, err := bare.terminalFor("", odd); err == nil {
		t.Fatal("a script was written by an application that has no place for one")
	}
	// On macOS the line Terminal runs is quoted by the application, and a
	// folder is entered by a line of its own.
	setHostOS("darwin")
	argv, name, err = o.terminalFor("/Users/alice/my code", []string{"/usr/local/bin/smith", "up"})
	if err != nil || name != "Terminal" || !has(strings.Join(argv, " "), `cd -- \"$1\"`, "'/Users/alice/my code'", "'/usr/local/bin/smith' 'up'") {
		t.Fatalf("a folder on macOS = %q, %v", argv, err)
	}
	// On Windows a command with a word that is not plain, or a folder, is
	// not started, also where Windows Terminal is there.
	setHostOS("windows")
	o.look = func(name string) (string, error) { return "C:/tools/" + name, nil }
	if _, _, err = o.terminalFor("C:\\code", []string{"smith.exe", "up"}); err == nil || !has(err.Error(), "not started in a terminal by the application on Windows") {
		t.Fatalf("a folder handed to a terminal on Windows = %v", err)
	}
}

// What a third review of the same change found (28 November 2026).

// TestARevokeHoldsItsReadAndItsWrite: between the read a revoke is decided
// on and the revoke itself, with or without a question before it, no
// grant of this application gets in.
func TestARevokeHoldsItsReadAndItsWrite(t *testing.T) {
	c := newConfigHarness(t)
	if _, err := c.projects.Add("storefront"); err != nil {
		t.Fatal(err)
	}
	for _, alias := range []string{"aa", "bb", "cc"} {
		if _, err := c.added(NewProfileInput{Alias: alias, Kind: "anthropic-gateway", BaseURL: "https://llm.company.example", Secret: "sk-test-key",
			Models: []ModelChoice{{"primary", "company-opus"}, {"opus", "company-opus"}, {"sonnet", "company-sonnet"}, {"haiku", "company-haiku"}}}); err != nil {
			t.Fatal(err)
		}
	}
	for _, alias := range []string{"aa", "bb"} {
		if _, err := c.projects.Allow("storefront", "claude", alias, false); err != nil {
			t.Fatal(err)
		}
	}
	// Every question of this test is answered with yes, from any call.
	questions := 0
	c.projects.confirm = func(context.Context, Confirmation) (bool, error) { questions++; return true, nil }
	// The grants are aa* and bb. First bb, which is not the default: that
	// revoke asks nothing. Then, with bb granted again, aa, the default
	// with another grant left: that one asks first.
	for _, step := range []struct {
		name, revoked string
		asks          bool
	}{{"a revoke that asks nothing", "bb", false}, {"a revoke after its answer", "aa", true}} {
		done := make(chan error, 1)
		before := questions
		inRevoke := 0
		c.projects.afterRevokeRead = func() {
			c.projects.afterRevokeRead = nil
			inRevoke = questions - before
			go func() {
				_, err := c.projects.Allow("storefront", "claude", "cc", false)
				done <- err
			}()
			select {
			case err := <-done:
				t.Errorf("%s: a grant ran between its read and its write: %v", step.name, err)
				done <- err
			case <-time.After(150 * time.Millisecond):
			}
		}
		if _, err := c.projects.Revoke("storefront", "claude", step.revoked); err != nil {
			t.Fatalf("%s = %v", step.name, err)
		}
		if (inRevoke == 1) != step.asks {
			t.Fatalf("%s asked %d questions before it revoked", step.name, inRevoke)
		}
		// The grant goes on once the revoke is done; it then finds the
		// grants changed since its question and grants nothing.
		if err := <-done; err == nil || problem(t, err).Category != "conflict" {
			t.Fatalf("%s: the grant that waited = %v", step.name, err)
		}
		if _, err := c.projects.Allow("storefront", "claude", "bb", false); err != nil {
			t.Fatal(err)
		}
	}
}

// TestAGrantOfTheDefaultElsewhereSaysSo: a grant that is not the project's
// default is still what its sandboxes run under when the project has no
// default and the profile is the global one, or the one an approved
// repository configuration names. The question says what the daemon will
// select, not only what the grant was asked to be.
func TestAGrantOfTheDefaultElsewhereSaysSo(t *testing.T) {
	prof := &client.AuthProfile{Alias: "aa", Kind: "anthropic-gateway", Default: []string{"claude"}}
	bare := &client.Project{Name: "storefront", Sandboxes: 2, Grants: []client.ProjectGrant{{Agent: "claude", ProfileAlias: "cc"}, {Agent: "claude", ProfileAlias: "dd"}}}
	q := grantQuestion("this host", bare, "claude", prof, false)
	if !has(q.Message, "The project has no default for claude, and this profile is the global default for claude", "with the grant, every sandbox of the project that has no profile of its own (2 sandboxes",
		"its conversation goes to that account") || strings.Contains(q.Message, "when it is switched to it") || strings.Contains(q.Message, "stays as it is") {
		t.Fatalf("a grant of the global default to a project without a default = %s", q.Message)
	}
	// The same grant in a project that has a default changes nothing there.
	with := &client.Project{Name: "storefront", Grants: []client.ProjectGrant{{Agent: "claude", ProfileAlias: "cc", Default: true}}}
	if q = grantQuestion("this host", with, "claude", prof, false); !has(q.Message, "stays as it is; a sandbox gets this profile when it is switched to it") {
		t.Fatalf("a grant of the global default to a project with a default = %s", q.Message)
	}
	// A default for another agent is none for this one.
	codex := &client.AuthProfile{Alias: "aa", Kind: "anthropic-gateway", Default: []string{"codex"}}
	if q = grantQuestion("this host", bare, "claude", codex, false); !has(q.Message, "when it is switched to it") {
		t.Fatalf("a grant of another agent's default = %s", q.Message)
	}
	// The default an approved repository configuration names.
	repo := &client.Project{Name: "storefront", Grants: bare.Grants, RepoConfig: &client.ProjectRepoConfig{Agents: map[string]client.ProjectRepoAgent{"claude": {AuthProfile: "bb"}}}}
	named := &client.AuthProfile{Alias: "bb", Kind: "anthropic-gateway"}
	if q = grantQuestion("this host", repo, "claude", named, false); !has(q.Message, "this profile is the default the approved repository configuration of the project names for claude", "runs under it") {
		t.Fatalf("a grant of the repository's default = %s", q.Message)
	}
}

// TestALoginSaysTheDaemonsRuleForTheDefault holds the sentence of a new
// login's question about the default: the daemon's rule, which is about
// the agent having a default, not about other profiles serving it.
func TestALoginSaysTheDaemonsRuleForTheDefault(t *testing.T) {
	q := loginQuestion("this host", LoginInput{Kind: LoginCodex, Alias: "team"}, nil)
	if !has(q.Message, "becomes the default for codex when codex has no default at the moment the login is stored") || strings.Contains(q.Message, "no other profile serves") {
		t.Fatalf("the question = %s", q.Message)
	}
}

// TestAQuestionHasBounds: a question whose title or text does not fit is
// refused, not cut and not shown.
func TestAQuestionHasBounds(t *testing.T) {
	shown := 0
	confirm := func(context.Context, Confirmation) (bool, error) { shown++; return true, nil }
	for name, q := range map[string]Confirmation{
		"a long title": {Title: strings.Repeat("t", questionTitleMax+1), Message: "m"},
		"a long text":  {Title: "t", Message: strings.Repeat("m", questionMax+1)},
	} {
		if ok, err := ask(confirm, q); ok || err == nil || shown != 0 {
			t.Fatalf("%s = %v, %v, shown %d", name, ok, err, shown)
		}
	}
	if ok, err := ask(confirm, Confirmation{Title: strings.Repeat("t", questionTitleMax), Message: strings.Repeat("m", questionMax)}); !ok || err != nil || shown != 1 {
		t.Fatalf("a question that fits = %v, %v", ok, err)
	}
}

// TestAHeldSandboxSaysWhy: an action on a sandbox that is kept after a
// removal is refused with the reason, not as a sandbox something works on.
func TestAHeldSandboxSaysWhy(t *testing.T) {
	a := newActionHarness(t)
	createSandbox(t, a.h, "app")
	a.core.keep("app", heldForRewrite)
	_, err := a.run(ActionStart, "app", "")
	if p := problem(t, err); p.Category != "conflict" || !has(p.Message, "app is held", "may still be rewriting its disk") || strings.Contains(p.Message, "another action") {
		t.Fatalf("an action on a held sandbox = %v", err)
	}
	res, err := a.actions.Bulk(BulkRequest{ID: "bulk-1", Kind: ActionStart, Fleet: true})
	if err != nil || !res.Incomplete || !has(strings.Join(res.Notes, " | "), "app: app is held") {
		t.Fatalf("a bulk start over a held sandbox = %+v, %v", res, err)
	}
	if a.runtime() == "RUNNING" {
		t.Fatal("a held sandbox was started")
	}
}

// TestAFolderIsTheOneTheCommandSees: the folder a dialog hands back is
// taken as the command will see it (links resolved), with its binding for
// the daemon in effect and no other; a name the question cannot show is
// refused; and Windows is refused before a dialog.
func TestAFolderIsTheOneTheCommandSees(t *testing.T) {
	a := newActionHarness(t)
	var started [][]string
	a.actions.openers = &openers{
		look: func(name string) (string, error) {
			if name == "smith" || name == "kitty" {
				return "/usr/bin/" + name, nil
			}
			return "", errors.New("not found")
		},
		start:  func(argv []string) error { started = append(started, argv); return nil },
		env:    func(string) string { return "" },
		runDir: client.RunDir,
		agreed: map[string]bool{},
	}
	pick := &chosen{}
	UseFileDialogs(a.actions, pick)
	base := t.TempDir()
	parent := filepath.Join(base, "projects")
	real := filepath.Join(parent, "app")
	if err := os.MkdirAll(real, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(base, "shortcut")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	bind := func(folder, project, remote string) {
		t.Helper()
		f, err := bindings.Load(bindings.DefaultPath())
		if err != nil {
			t.Fatal(err)
		}
		f.Set(folder, project, remote)
		if err := f.Save(bindings.DefaultPath()); err != nil {
			t.Fatal(err)
		}
	}
	// The folder above is bound for another workstation: that binding is
	// none for the daemon of this host, so the chosen folder is its own.
	bind(parent, "elsewhere", "devbox")
	pick.folder = link
	out, err := a.actions.UpFromFolder(FolderSandboxInput{})
	if err != nil || !out.Started || out.Folder != real {
		t.Fatalf("a folder reached through a link = %+v, %v", out, err)
	}
	a.mu.Lock()
	q := a.asked[len(a.asked)-1].Message
	a.mu.Unlock()
	if !has(q, "in the folder "+real, "bound to no project") || strings.Contains(q, link) {
		t.Fatalf("the question = %s", q)
	}
	// Bound above for this host: the link does not hide that the folder
	// lies in a bound one.
	bind(parent, "storefront", "")
	n := len(started)
	_, err = a.actions.UpFromFolder(FolderSandboxInput{})
	if p := problem(t, err); p.Category != "precondition_failed" || !has(p.Message, real+" lies in "+parent) || len(started) != n {
		t.Fatalf("a link into a bound folder = %v", err)
	}
	// A folder whose name a question cannot show as it is.
	odd := filepath.Join(base, "a\nb")
	if err := os.Mkdir(odd, 0o700); err != nil {
		t.Fatal(err)
	}
	pick.folder = odd
	asked := func() int {
		a.mu.Lock()
		defer a.mu.Unlock()
		return len(a.asked)
	}
	before := asked()
	if _, err = a.actions.UpFromFolder(FolderSandboxInput{}); problem(t, err).Category != "invalid_input" || asked() != before || len(started) != n {
		t.Fatalf("a folder with a line break in its name = %v", err)
	}
	// Not on Windows yet, said as that and before any dialog, also when a
	// workstation is in effect there (a Windows device has no daemon of
	// its own, which is refused before this for another reason).
	old := hostOS()
	t.Cleanup(func() { setHostOS(old) })
	setHostOS("windows")
	registry := "schema_version: 1\ncurrent: devbox\nremotes:\n  devbox:\n    gateway_host: devbox.invalid\n    operator_user: smith-operator\n" +
		"    operator_identity: ~/.ssh/id_ed25519_smith_admin\n    known_hosts_file: ~/.ssh/smith_known_hosts\n"
	if err := os.MkdirAll(filepath.Dir(os.Getenv("SMITH_REMOTES")), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(os.Getenv("SMITH_REMOTES"), []byte(registry), 0o600); err != nil {
		t.Fatal(err)
	}
	dialogs := len(pick.asked)
	_, err = a.actions.UpFromFolder(FolderSandboxInput{})
	if p := problem(t, err); p.Category != "unsupported" || !has(p.Message, "not made from a folder by the application on Windows yet") || len(pick.asked) != dialogs {
		t.Fatalf("a sandbox from a folder on Windows = %v, dialogs %d", err, len(pick.asked)-dialogs)
	}
}

// TestALinkIsFollowedAsTheSystemFollowsIt: "x/.." in the target of a link
// is the directory above what x leads to, not the directory x stands in;
// and who is in a group is read from the files of the device.
func TestALinkIsFollowedAsTheSystemFollowsIt(t *testing.T) {
	base := t.TempDir()
	for _, d := range []string{"bin", "real", "open/sub", "open/real"} {
		if err := os.MkdirAll(filepath.Join(base, d), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for _, f := range []string{"real/smith", "open/real/smith"} {
		if err := os.WriteFile(filepath.Join(base, f), []byte("#!/bin/sh\n"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	// x leads into a directory everybody writes to; "../x/../real/smith"
	// is then open/real/smith, where a reading of the text says real/smith.
	if err := os.Symlink("open/sub", filepath.Join(base, "x")); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(base, "bin", "smith2")
	if err := os.Symlink("../x/../real/smith", link); err != nil {
		t.Fatal(err)
	}
	if resolved, err := filepath.EvalSymlinks(link); err != nil || resolved != filepath.Join(base, "open", "real", "smith") {
		t.Fatalf("the system follows the link to %q, %v", resolved, err)
	}
	if err := trustedProgram(link); err != nil {
		t.Fatalf("a chain through directories of the person's own = %v", err)
	}
	if err := os.Chmod(filepath.Join(base, "open"), 0o777); err != nil {
		t.Fatal(err)
	}
	if err := trustedProgram(link); err == nil || !has(err.Error(), filepath.Join(base, "open")) {
		t.Fatalf("a link whose target leads through a directory everybody writes to = %v", err)
	}
	// The same through the path itself, not a link's target.
	// (Written out, since joining the names would tidy the path as text.)
	if err := trustedProgram(base + "/x/../real/smith"); err == nil {
		t.Fatal("a path through a directory everybody writes to was trusted")
	}

	// A sticky directory further up that a group writes to keeps entries
	// their owners', as the store of a package manager does.
	store := filepath.Join(t.TempDir(), "store")
	prog := filepath.Join(store, "abc-smith", "bin", "smith")
	if err := os.MkdirAll(filepath.Dir(prog), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(prog, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(store, 0o775|os.ModeSticky); err != nil {
		t.Fatal(err)
	}
	if err := trustedProgram(prog); err != nil {
		t.Fatalf("a program below a sticky directory a group writes to = %v", err)
	}
	// Also when the group holds others, as the builders' group of a store
	// does; where the person is in no such group this is not tried.
	groups, _ := os.Getgroups()
	for _, g := range groups {
		if g == os.Getgid() || groupOnlyMine(g, os.Getuid()) {
			continue
		}
		if err := os.Chown(store, -1, g); err != nil {
			t.Logf("cannot give the store to group %d: %v", g, err)
			break
		}
		if err := os.Chmod(store, 0o775|os.ModeSticky); err != nil {
			t.Fatal(err)
		}
		if err := trustedProgram(prog); err != nil {
			t.Fatalf("a program below a sticky directory a shared group writes to = %v", err)
		}
		// Without the sticky bit that group can replace what is below.
		if err := os.Chmod(store, 0o775); err != nil {
			t.Fatal(err)
		}
		if err := trustedProgram(prog); err == nil {
			t.Fatal("a program below a directory a shared group writes to was trusted")
		}
		break
	}

	// Who is in a group, from the two files.
	dir := t.TempDir()
	passwd, group := filepath.Join(dir, "passwd"), filepath.Join(dir, "group")
	write := func(path, text string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(passwd, "root:x:0:0::/root:/bin/sh\nalice:x:1000:1000::/home/alice:/bin/sh\nbob:x:1001:1001::/home/bob:/bin/sh\ncarol:x:1002:2000::/home/carol:/bin/sh\n")
	write(group, "# groups\nroot:x:0:\nalice:x:1000:\nadmins:x:50:alice,root\nstaff:x:60:alice,bob\nguests:x:70:alice,mallory\nshared:x:2000:\nempty:x:80:\n")
	for name, tc := range map[string]struct {
		gid  int
		want bool
	}{
		"the person's own group":                      {1000, true},
		"a group of the person and root":              {50, true},
		"a group nobody is in":                        {80, true},
		"a group with another member":                 {60, false},
		"a group with a member the files do not know": {70, false},
		"another user's own group":                    {2000, false},
		"a group the files do not list":               {999, false},
	} {
		if got := groupOnly(passwd, group, tc.gid, 1000); got != tc.want {
			t.Errorf("%s: only the person's = %v, want %v", name, got, tc.want)
		}
	}
	if groupOnly(filepath.Join(dir, "missing"), group, 1000, 1000) || groupOnly(passwd, filepath.Join(dir, "missing"), 1000, 1000) {
		t.Fatal("a group was taken as the person's own without the files that say so")
	}
}

// TestAPublishTakesItsLookWhole: the look a publish puts into its question
// is taken from the command's first byte with the real way of running it,
// and a command that prints more than fits is said to have printed more.
func TestAPublishTakesItsLookWhole(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "look")
	body := "#!/bin/sh\necho 'HEAD LINE'\ni=0\nwhile [ $i -lt 400 ]; do echo '      home/.claude/skills/some-skill/SKILL.md'; i=$((i+1)); done\necho 'LAST LINE'\n"
	if err := os.WriteFile(script, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	out, more, err := runWhole(context.Background(), []string{script}, lookMax)
	if err != nil || !more || len(out) != lookMax || !strings.HasPrefix(out, "HEAD LINE\n") {
		t.Fatalf("a long look = %d bytes, more %v, %v", len(out), more, err)
	}
	out, more, err = runWhole(context.Background(), []string{"/bin/sh", "-c", "echo first; echo last"}, lookMax)
	if err != nil || more || out != "first\nlast\n" {
		t.Fatalf("a short look = %q, more %v, %v", out, more, err)
	}
	// An application that cannot tell whether there was more takes
	// nothing as whole.
	if _, more, _ := (&openers{}).all(context.Background(), []string{script}, lookMax); !more {
		t.Fatal("output counted as whole without a way to tell")
	}
}

// TestARefusedTerminalIsSaidAsRefused: an emulator that is installed and
// not started, because others can change it, is not reported as missing.
func TestARefusedTerminalIsSaidAsRefused(t *testing.T) {
	old := hostOS()
	t.Cleanup(func() { setHostOS(old) })
	setHostOS("linux")
	o := &openers{
		look: func(name string) (string, error) {
			if name == "kitty" {
				return "", ops.New(ops.CategoryPrecondition, "/opt/shared/kitty was found, but /opt/shared can be changed by other users of this device; it is not started")
			}
			return "", errors.New("not found")
		},
		env: func(string) string { return "" },
	}
	_, _, err := o.terminalCommand([]string{"/usr/bin/smith", "attach", "app"})
	if err == nil || !has(err.Error(), "/opt/shared/kitty was found", "it is not started") || strings.Contains(err.Error(), "no terminal emulator") {
		t.Fatalf("a refused emulator = %v", err)
	}
	// One that is trusted, further down the list, is taken.
	o.look = func(name string) (string, error) {
		switch name {
		case "kitty":
			return "", ops.New(ops.CategoryPrecondition, "kitty is not started")
		case "foot":
			return "/usr/bin/foot", nil
		}
		return "", errors.New("not found")
	}
	if argv, name, err := o.terminalCommand([]string{"x"}); err != nil || name != "foot" || argv[0] != "/usr/bin/foot" {
		t.Fatalf("a trusted emulator after a refused one = %q, %q, %v", argv, name, err)
	}
	none := &openers{look: func(string) (string, error) { return "", errors.New("not found") }, env: func(string) string { return "" }}
	if _, _, err := none.terminalCommand([]string{"x"}); err == nil || !has(err.Error(), "no terminal emulator") {
		t.Fatalf("no emulator at all = %v", err)
	}
}

// What a fourth review of the same change found (29 November 2026).

// claudeGateway is a gateway profile for Claude Code of the tests.
func claudeGateway(alias string) NewProfileInput {
	return NewProfileInput{Alias: alias, Kind: "anthropic-gateway", BaseURL: "https://llm.company.example", Secret: "sk-test-key",
		Models: []ModelChoice{{"primary", "company-opus"}, {"opus", "company-opus"}, {"sonnet", "company-sonnet"}, {"haiku", "company-haiku"}}}
}

// TestANewRouteSaysWhatBecomesOfTheDefault: a route for another agent
// makes the profile that agent's default when it has none (the daemon's
// rule); the question says so, and a default cleared while it is open is
// noticed before the route is stored.
func TestANewRouteSaysWhatBecomesOfTheDefault(t *testing.T) {
	c := newConfigHarness(t)
	if _, err := c.added(claudeGateway("company")); err != nil {
		t.Fatal(err)
	}
	codexDefault := func() []string {
		list, err := c.profiles.List()
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, p := range list {
			if slices.Contains(p.DefaultFor, "codex") {
				out = append(out, p.Alias)
			}
		}
		return out
	}
	route := RouteInput{Alias: "company", Protocol: "openai-responses", BaseURL: "https://llm.company.example", Models: []ModelChoice{{"primary", "company-gpt"}}}
	// Codex has no default: the route makes company its default, said.
	c.answer = false
	if _, err := c.profiles.AddRoute(route); err != nil {
		t.Fatal(err)
	}
	if q := c.last(t); !has(q, "codex has no default profile, so the daemon makes company its default with this route", "when it has no profile of its own and its project has no default for codex but grants that profile") {
		t.Fatalf("the question = %s", q)
	}
	if got := codexDefault(); len(got) != 0 {
		t.Fatalf("a declined route made a default: %v", got)
	}
	c.answer = true
	if p, err := c.profiles.AddRoute(route); err != nil || len(p.Routes) != 2 || !slices.Contains(p.DefaultFor, "codex") {
		t.Fatalf("the route = %+v, %v", p, err)
	}
	// A second gateway: codex has a default now, which stays, and the
	// question says that.
	if _, err := c.added(claudeGateway("spare")); err != nil {
		t.Fatal(err)
	}
	spare := route
	spare.Alias = "spare"
	c.answer = false
	if _, err := c.profiles.AddRoute(spare); err != nil {
		t.Fatal(err)
	}
	if q := c.last(t); !has(q, "The default for codex is company and stays it") || strings.Contains(q, "makes spare its default") {
		t.Fatalf("the question = %s", q)
	}
	// The default is cleared while the question is open, by a call that
	// asks nothing: the route would make spare the default unasked.
	c.answer = true
	c.during = func() {
		if _, err := c.profiles.SetDefault("codex", ""); err != nil {
			t.Error(err)
		}
	}
	_, err := c.profiles.AddRoute(spare)
	c.during = nil
	if p := problem(t, err); p.Category != "conflict" || !has(p.Message, "the default for codex changed while the question was open; the route was not saved") {
		t.Fatalf("a route under which the default was cleared = %v", err)
	}
	if got := codexDefault(); len(got) != 0 {
		t.Fatalf("defaults for codex after the refused route = %v", got)
	}
	// And a default set between that read and the store waits for it.
	set := make(chan error, 1)
	c.profiles.beforeRouteWrite = func() {
		c.profiles.beforeRouteWrite = nil
		go func() {
			_, err := c.profiles.SetDefault("codex", "company")
			set <- err
		}()
		select {
		case err := <-set:
			t.Errorf("a default was set between the check of a route and the route: %v", err)
			set <- err
		case <-time.After(150 * time.Millisecond):
		}
	}
	if p, err := c.profiles.AddRoute(spare); err != nil || !slices.Contains(p.DefaultFor, "codex") {
		t.Fatalf("a route = %+v, %v", p, err)
	}
	if err := <-set; err != nil {
		t.Fatal(err)
	}
	if got := codexDefault(); len(got) != 1 || got[0] != "company" {
		t.Fatalf("defaults for codex after the route and the default that waited = %v", got)
	}
}

// TestEveryChangeOfADefaultWaitsForAnAdd: between the read after an add's
// answer and the store, no call of the application that can change which
// profile is a default gets in.
func TestEveryChangeOfADefaultWaitsForAnAdd(t *testing.T) {
	c := newConfigHarness(t)
	for _, alias := range []string{"main", "other", "gone", "routed"} {
		if _, err := c.added(claudeGateway(alias)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := c.profiles.AddRoute(RouteInput{Alias: "routed", Protocol: "openai-responses", BaseURL: "https://llm.company.example", Models: []ModelChoice{{"primary", "m"}}}); err != nil {
		t.Fatal(err)
	}
	// Every question of this test is answered with yes, by a confirmer
	// that a call in the background can use alongside the add.
	c.profiles.confirm = func(context.Context, Confirmation) (bool, error) { return true, nil }
	// A login that a background call finishes: it becomes the default of
	// claude when claude has none at the moment it is stored.
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "claude"), []byte(loginStandIn), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())
	c.profiles.look = func(string) (string, error) { return filepath.Join(bin, "claude"), nil }
	started, err := c.profiles.LoginStart(LoginInput{Kind: LoginClaude, Alias: "team-max"})
	if err != nil {
		t.Fatal(err)
	}
	if err := c.profiles.LoginCode(started.ID, strings.Repeat("Lm5wR9tY", 4)); err != nil {
		t.Fatal(err)
	}
	// The calls of the same service, which share its hold.
	calls := map[string]func() error{
		"a login stored":           func() error { _, err := c.profiles.LoginFinish(started.ID); return err },
		"a clear of a default":     func() error { _, err := c.profiles.SetDefault("claude", ""); return err },
		"a new default":            func() error { _, err := c.profiles.SetDefault("claude", "other"); return err },
		"the removal of a profile": func() error { _, err := c.profiles.Remove("gone", true); return err },
		"a disable":                func() error { _, err := c.profiles.SetEnabled("main", false); return err },
		"the removal of a route":   func() error { _, err := c.profiles.RemoveRoute("routed", "openai-responses"); return err },
	}
	n := 0
	for name, call := range calls {
		n++
		done := make(chan error, 1)
		c.profiles.beforeAdd = func() {
			c.profiles.beforeAdd = nil
			go func() { done <- call() }()
			select {
			case err := <-done:
				t.Errorf("%s ran between the check of an add and the add: %v", name, err)
				done <- err
			case <-time.After(150 * time.Millisecond):
			}
		}
		if _, err := c.profiles.Add(claudeGateway(fmt.Sprintf("new-%d", n))); err != nil {
			t.Fatalf("the add during %s = %v", name, err)
		}
		if err := <-done; err != nil && problem(t, err).Category != "not_found" {
			t.Fatalf("%s after the add = %v", name, err)
		}
	}
}

// TestAGrantSaysWhatTheResolverSelects: the global default is reached only
// where an approved repository configuration names no default, and only
// for a profile its list of allowed profiles takes; sandboxes bound to the
// profile are said.
func TestAGrantSaysWhatTheResolverSelects(t *testing.T) {
	global := &client.AuthProfile{Alias: "aa", Kind: "anthropic-gateway", Default: []string{"claude"}}
	grants := []client.ProjectGrant{{Agent: "claude", ProfileAlias: "cc"}}
	for name, tc := range map[string]struct {
		repo    map[string]client.ProjectRepoAgent
		follows bool
	}{
		"no repository configuration":            {nil, true},
		"a configuration that names no default":  {map[string]client.ProjectRepoAgent{"claude": {}}, true},
		"a configuration that names another":     {map[string]client.ProjectRepoAgent{"claude": {AuthProfile: "cc"}}, false},
		"a list of allowed profiles without it":  {map[string]client.ProjectRepoAgent{"claude": {AllowedAuthProfiles: []string{"cc"}}}, false},
		"a list of allowed profiles with it":     {map[string]client.ProjectRepoAgent{"claude": {AllowedAuthProfiles: []string{"aa", "cc"}}}, true},
		"a configuration for another agent only": {map[string]client.ProjectRepoAgent{"codex": {AuthProfile: "cc"}}, true},
	} {
		project := &client.Project{Name: "storefront", Grants: grants}
		if tc.repo != nil {
			project.RepoConfig = &client.ProjectRepoConfig{Agents: tc.repo}
		}
		q := grantQuestion("this host", project, "claude", global, false)
		if got := strings.Contains(q.Message, "this profile is the global default for claude"); got != tc.follows {
			t.Errorf("%s: the question says the sandboxes follow it = %v, want %v: %s", name, got, tc.follows, q.Message)
		}
	}
	// The repository's default, outside its own list, is not what the
	// sandboxes run under.
	named := &client.AuthProfile{Alias: "bb", Kind: "anthropic-gateway"}
	outside := &client.Project{Name: "storefront", Grants: grants, RepoConfig: &client.ProjectRepoConfig{Agents: map[string]client.ProjectRepoAgent{"claude": {AuthProfile: "bb", AllowedAuthProfiles: []string{"cc"}}}}}
	if q := grantQuestion("this host", outside, "claude", named, false); strings.Contains(q.Message, "runs under it from the next start") {
		t.Fatalf("a repository default outside its own list = %s", q.Message)
	}
	// Sandboxes bound to the profile run under it again.
	bound := &client.AuthProfile{Alias: "dd", Kind: "anthropic-gateway", BoundSandboxes: 3}
	if q := grantQuestion("this host", &client.Project{Name: "storefront", Grants: []client.ProjectGrant{{Agent: "claude", ProfileAlias: "cc", Default: true}}}, "claude", bound, false); !has(q.Message,
		"3 sandboxes, of this project or others, are bound to dd already", "run under it again from the next start of their agent") {
		t.Fatalf("a grant of a profile sandboxes are bound to = %s", q.Message)
	}
	if q := grantQuestion("this host", &client.Project{Name: "storefront"}, "claude", bound, true); strings.Contains(q.Message, "are bound to") {
		t.Fatalf("a grant that becomes the default repeats the bound sandboxes = %s", q.Message)
	}
}

// TestAReferencedProfileIsAskedAboutBeforeItIsEnabled: an agent profile
// that a grant, a binding or a default still refers to takes effect again
// where it is; declined, it stays disabled. One nothing refers to is
// enabled without a question.
func TestAReferencedProfileIsAskedAboutBeforeItIsEnabled(t *testing.T) {
	c := newConfigHarness(t)
	for _, alias := range []string{"main", "loose"} {
		if _, err := c.added(claudeGateway(alias)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := c.projects.Add("storefront"); err != nil {
		t.Fatal(err)
	}
	enabled := func(alias string) bool {
		list, err := c.profiles.List()
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range list {
			if p.Alias == alias {
				return p.Enabled
			}
		}
		t.Fatalf("no profile %s", alias)
		return false
	}
	for _, alias := range []string{"main", "loose"} {
		if _, err := c.profiles.SetEnabled(alias, false); err != nil {
			t.Fatal(err)
		}
	}
	asked := len(c.asked)
	c.answer = false
	if ok, err := c.profiles.SetEnabled("main", true); ok || err != nil || len(c.asked) != asked+1 || enabled("main") {
		t.Fatalf("a declined enable = %v, %v, asked %d, enabled %v", ok, err, len(c.asked)-asked, enabled("main"))
	}
	if q := c.last(t); !has(q, "Enable the auth profile main?", "main (anthropic-gateway, for claude through https://llm.company.example) is the global default for claude") {
		t.Fatalf("the question = %s", q)
	}
	c.answer = true
	if ok, err := c.profiles.SetEnabled("loose", true); !ok || err != nil || len(c.asked) != asked+1 || !enabled("loose") {
		t.Fatalf("an enable of a profile nothing refers to = %v, %v, asked %d", ok, err, len(c.asked)-asked)
	}
	// The profile is replaced under the question: the answer was about
	// the one that is gone.
	plain := NewProfiles(c.core, func(context.Context, Confirmation) (bool, error) { return true, nil }, nil)
	c.during = func() {
		if _, err := plain.Remove("main", true); err != nil {
			t.Error(err)
		}
		if _, err := plain.Add(claudeGateway("main")); err != nil {
			t.Error(err)
		}
		if _, err := plain.SetEnabled("main", false); err != nil {
			t.Error(err)
		}
	}
	ok, err := c.profiles.SetEnabled("main", true)
	c.during = nil
	if ok || problem(t, err).Category != "conflict" || enabled("main") {
		t.Fatalf("an enable of a profile that was replaced under the question = %v, %v, enabled %v", ok, err, enabled("main"))
	}
}

// TestASignInWritesNothingBeforeItsAnswer: the OAuth login of an MCP
// server writes its terminal's script only after the person agreed.
func TestASignInWritesNothingBeforeItsAnswer(t *testing.T) {
	c := newConfigHarness(t)
	publishSetup(t, c.h, "personal")
	var started [][]string
	c.setups.openers = &openers{
		look: func(name string) (string, error) {
			switch name {
			case "smith":
				return "/opt/my tools/smith", nil
			case "kitty":
				return "/usr/bin/kitty", nil
			}
			return "", errors.New("not found")
		},
		start:  func(argv []string) error { started = append(started, argv); return nil },
		env:    func(string) string { return "" },
		runDir: client.RunDir,
		agreed: map[string]bool{},
	}
	before := client.CountRunDir("scripts", scriptPrefix)
	c.answer = false
	if ok, err := c.setups.OAuthLogin("personal", "github"); ok || err != nil || client.CountRunDir("scripts", scriptPrefix) != before || len(started) != 0 {
		t.Fatalf("a declined sign-in = %v, %v, scripts %d", ok, err, client.CountRunDir("scripts", scriptPrefix)-before)
	}
	if q := c.last(t); !has(q, "/opt/my tools/smith") || !has(q, "is started in kitty") {
		t.Fatalf("the question = %s", q)
	}
	c.answer = true
	if ok, err := c.setups.OAuthLogin("personal", "github"); !ok || err != nil || client.CountRunDir("scripts", scriptPrefix) != before+1 || len(started) != 1 || started[0][1] != "/bin/sh" {
		t.Fatalf("a sign-in = %v, %v, started %q", ok, err, started)
	}
}

// TestNothingIsWrittenForATerminalThatIsNotStarted: a terminal's script is
// written only after its question and its pacing, and only so many wait
// for their terminal.
func TestNothingIsWrittenForATerminalThatIsNotStarted(t *testing.T) {
	a := newActionHarness(t)
	createSandbox(t, a.h, "app")
	a.must(ActionStart)
	var started [][]string
	a.actions.openers = &openers{
		look: func(name string) (string, error) {
			switch name {
			case "smith":
				return "/opt/my tools/smith", nil
			case "kitty":
				return "/usr/bin/kitty", nil
			}
			return "", errors.New("not found")
		},
		start:  func(argv []string) error { started = append(started, argv); return nil },
		env:    func(string) string { return "" },
		runDir: client.RunDir,
		agreed: map[string]bool{},
	}
	scripts := func() int { return client.CountRunDir("scripts", scriptPrefix) }
	before := scripts()
	// Declined: nothing is written.
	a.answer = false
	if res, err := a.run(ActionTerminal, "app", ""); err != nil || !res.Cancelled || scripts() != before || len(started) != 0 {
		t.Fatalf("a declined terminal = %+v, %v, scripts %d", res, err, scripts()-before)
	}
	a.mu.Lock()
	q := a.asked[len(a.asked)-1].Message
	a.mu.Unlock()
	if !has(q, "'/opt/my tools/smith'") && !has(q, "/opt/my tools/smith") {
		t.Fatalf("the question does not name the command: %s", q)
	}
	a.answer = true
	if _, err := a.run(ActionTerminal, "app", ""); err != nil || scripts() != before+1 || len(started) != 1 {
		t.Fatalf("a terminal = %v, scripts %d, started %d", err, scripts()-before, len(started))
	}
	// Paced: the second right after the first writes nothing.
	a.actions.openers.pause = time.Minute
	if _, err := a.run(ActionTerminal, "app", ""); problem(t, err).Category != "conflict" || scripts() != before+1 {
		t.Fatalf("a terminal right after the first = %v, scripts %d", err, scripts()-before)
	}
	a.actions.openers.pause = 0
	// Only so many scripts wait for their terminal.
	for scripts() < scriptsMax {
		if _, err := a.actions.openers.script("", []string{"/opt/my tools/smith", "attach", "app"}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := a.actions.openers.script("", []string{"/opt/my tools/smith", "attach", "app"}); err == nil || !has(err.Error(), "terminals were started in the last minutes") {
		t.Fatalf("one script too many = %v", err)
	}
}

// TestAnErrorIsAnAnswerOnlyWhenThePeerSentIt: a refusal of the daemon as
// a real call hands it on is an answer, whatever its category; an error
// made on this side, of any category, is not.
func TestAnErrorIsAnAnswerOnlyWhenThePeerSentIt(t *testing.T) {
	answer := func(category string) error {
		here, there := net.Pipe()
		defer func() { _ = here.Close() }()
		go func() {
			r := bufio.NewReader(there)
			line, _ := r.ReadString('\n')
			var req struct {
				ID string `json:"id"`
			}
			_ = json.Unmarshal([]byte(line), &req)
			_, _ = there.Write([]byte(`{"id":"` + req.ID + `","type":"error","error":{"category":"` + category + `","message":"refused"}}` + "\n"))
			_, _ = io.Copy(io.Discard, r)
		}()
		return control.NewClient(here).Call(context.Background(), "system.gc", nil, nil, &control.CallOptions{Timeout: time.Second})
	}
	for _, category := range []string{"backend_failure", "internal", "timeout", "precondition_failed", "unauthorized", "conflict"} {
		if err := answer(category); err == nil || !removalOver(err) {
			t.Errorf("the daemon's refusal of category %s is no answer: %v", category, err)
		}
	}
	// What a transport makes of a lost connection (over SSH, by what ssh
	// printed) is no answer, whatever it is called.
	for _, category := range []ops.Category{ops.CategoryPrecondition, ops.CategoryUnauthorized, ops.CategoryConflict, ops.CategoryBackend} {
		if removalOver(ops.New(category, "the connection to devbox was lost")) {
			t.Errorf("an error of category %s made on this side was taken as the daemon's answer", category)
		}
	}
	// Wrapped by this side, an answer is this side's error.
	if removalOver(ops.Wrap(ops.CategoryBackend, answer("conflict"), "the removal failed")) {
		t.Error("an answer wrapped by this side was taken as the daemon's own")
	}
}

// What a fifth review of the same change found (29 November 2026).

// TestAnApprovalIsAskedAboutWithWhatItDecides: the default an approved
// configuration names is what a project's sandboxes run under where the
// project has none, before the global default. An approval is asked about
// per agent against what is approved now; declined, nothing changes; a
// text the daemon would refuse is refused before the question; and the
// project is read again after the answer, as is a grant's.
func TestAnApprovalIsAskedAboutWithWhatItDecides(t *testing.T) {
	c := newConfigHarness(t)
	if _, err := c.projects.Add("storefront"); err != nil {
		t.Fatal(err)
	}
	for _, alias := range []string{"main", "gw"} {
		if _, err := c.added(claudeGateway(alias)); err != nil {
			t.Fatal(err)
		}
		if _, err := c.projects.Allow("storefront", "claude", alias, false); err != nil {
			t.Fatal(err)
		}
	}
	approved := func() string {
		list, err := c.projects.List()
		if err != nil {
			t.Fatal(err)
		}
		if list[0].RepoConfig == nil || len(list[0].RepoConfig.Agents) == 0 {
			return ""
		}
		return list[0].RepoConfig.Agents[0].Profile
	}
	config := "schema_version: 1\nagents:\n  claude:\n    auth_profile: gw\n    allowed_auth_profiles: [gw, main]\nsetup: default\n"
	c.answer = false
	asked := len(c.asked)
	p, err := c.projects.ApplyConfig("storefront", config)
	if err != nil || len(p.Notes) != 1 || !has(p.Notes[0], "not approved") || len(c.asked) != asked+1 || approved() != "" {
		t.Fatalf("a declined approval = %+v, %v, approved %q", p, err, approved())
	}
	// main is the project's own default (its first grant), which comes
	// before the configuration's: the sandboxes stay with it.
	if q := c.last(t); !has(q, "Approve the configuration of storefront?", "On this host", "for claude: default profile gw (now none), only gw, main allowed (now every granted profile)",
		"a sandbox without a profile of its own runs it under main", "Where a profile is named, the conversation goes to its account or address",
		"get the agent setup default when neither their request nor the project's defaults name one, before the workstation's default setup (the approved configuration's setup now: none)", "Nothing is published as the setup default", "Approve") || strings.Contains(q, "(now: ") {
		t.Fatalf("the question = %s", q)
	}
	c.answer = true
	if _, err = c.projects.ApplyConfig("storefront", config); err != nil || approved() != "gw" {
		t.Fatalf("an approval = %v, approved %q", err, approved())
	}
	// A text the daemon would refuse is refused before anybody is asked.
	asked = len(c.asked)
	for name, bad := range map[string]string{
		"a field it does not know":        "schema_version: 1\ngrant_everything: true\n",
		"another version":                 "schema_version: 2\n",
		"an agent field it does not know": "schema_version: 1\nagents:\n  claude:\n    auth_profile: gw\n    trusted: true\n",
	} {
		if _, err := c.projects.ApplyConfig("storefront", bad); err == nil || len(c.asked) != asked {
			t.Fatalf("%s = %v, asked %d", name, err, len(c.asked)-asked)
		}
	}
	// An allowed list that is empty allows nothing, said as that; the old
	// default is named.
	c.answer = false
	if _, err = c.projects.ApplyConfig("storefront", "schema_version: 1\nagents:\n  claude:\n    allowed_auth_profiles: []\n"); err != nil {
		t.Fatal(err)
	}
	if q := c.last(t); !has(q, "for claude: default profile none (now gw), no profile allowed (now only gw, main)", "a sandbox without a profile of its own does not start its agent (now: runs it under main)") {
		t.Fatalf("the question of a list that allows nothing = %s", q)
	}
	// The grants change while the question is open: nothing is approved.
	c.answer = true
	plain := NewProjects(c.core, func(context.Context, Confirmation) (bool, error) { return true, nil })
	c.during = func() {
		if _, err := plain.Revoke("storefront", "claude", "main"); err != nil {
			t.Error(err)
		}
	}
	_, err = c.projects.ApplyConfig("storefront", "schema_version: 1\nagents:\n  claude:\n    auth_profile: main\n")
	c.during = nil
	if problem(t, err).Category != "conflict" || approved() != "gw" {
		t.Fatalf("an approval under which the grants changed = %v, approved %q", err, approved())
	}
	// And a grant whose question was asked before an approval changed the
	// configuration grants nothing.
	if _, err := c.added(claudeGateway("third")); err != nil {
		t.Fatal(err)
	}
	c.during = func() {
		if _, err := plain.ApplyConfig("storefront", "schema_version: 1\nagents:\n  claude:\n    auth_profile: third\n"); err != nil {
			t.Error(err)
		}
	}
	_, err = c.projects.Allow("storefront", "claude", "third", false)
	c.during = nil
	if problem(t, err).Category != "conflict" {
		t.Fatalf("a grant under which the configuration changed = %v", err)
	}
}

// TestAProfileIsNamedByTheRouteItsAgentUses: a gateway with a route for
// each agent is named, in a question about one agent, with that agent's
// address; with no agent named, with every route and its agent.
func TestAProfileIsNamedByTheRouteItsAgentUses(t *testing.T) {
	prof := &client.AuthProfile{Alias: "company", Kind: "gateway", Routes: []*client.AuthRoute{
		{Protocol: client.ProtocolAnthropicMessages, BaseURL: "https://claude-gw.example"},
		{Protocol: client.ProtocolOpenAIResponses, BaseURL: "https://openai-gw.example"},
	}}
	if got := profileWords(prof, "codex"); got != "company (gateway, through https://openai-gw.example)" {
		t.Fatalf("for codex = %s", got)
	}
	if got := profileWords(prof, "claude"); got != "company (gateway, through https://claude-gw.example)" {
		t.Fatalf("for claude = %s", got)
	}
	if got := profileWords(prof, ""); got != "company (gateway, for claude through https://claude-gw.example, for codex through https://openai-gw.example)" {
		t.Fatalf("for every agent = %s", got)
	}
	q := grantQuestion("this host", &client.Project{Name: "storefront"}, "codex", prof, true)
	if !has(q.Message, "may run codex under company (gateway, through https://openai-gw.example)") || strings.Contains(q.Message, "claude-gw") {
		t.Fatalf("the grant for codex = %s", q.Message)
	}
	// An empty list of allowed profiles allows none.
	global := &client.AuthProfile{Alias: "aa", Kind: "anthropic-gateway", Default: []string{"claude"}}
	none := &client.Project{Name: "storefront", RepoConfig: &client.ProjectRepoConfig{Agents: map[string]client.ProjectRepoAgent{"claude": {AllowedAuthProfiles: []string{}}}}}
	if q := grantQuestion("this host", none, "claude", global, false); strings.Contains(q.Message, "this profile is the global default") {
		t.Fatalf("a grant where the configuration allows nothing = %s", q.Message)
	}
}

// TestATerminalWindowsCannotStartIsRefusedBeforeTheQuestion: on Windows
// a command that is not plain words is refused before anybody is asked,
// and nothing is agreed.
func TestATerminalWindowsCannotStartIsRefusedBeforeTheQuestion(t *testing.T) {
	a := newActionHarness(t)
	createSandbox(t, a.h, "app")
	a.must(ActionStart)
	old := hostOS()
	t.Cleanup(func() { setHostOS(old) })
	// The device is taken for Windows from the moment the command is
	// looked for: the daemon of the test stays the local one, which a
	// Windows device would not have.
	a.actions.openers = &openers{
		look: func(name string) (string, error) {
			setHostOS("windows")
			return `C:\Program Files\` + name + `.exe`, nil
		},
		start:  func([]string) error { t.Error("a terminal was started"); return nil },
		env:    func(string) string { return "" },
		runDir: client.RunDir,
		agreed: map[string]bool{},
	}
	_, err := a.run(ActionTerminal, "app", "")
	setHostOS(old)
	a.mu.Lock()
	asked := len(a.asked)
	a.mu.Unlock()
	if p := problem(t, err); p.Category != "unsupported" || !has(p.Message, "not started in a terminal by the application on Windows") || asked != 0 || len(a.actions.openers.agreed) != 0 {
		t.Fatalf("a terminal Windows cannot start = %v, asked %d, agreed %v", err, asked, a.actions.openers.agreed)
	}
}

// TestARequestThatNeverLeftIsOver: a removal whose request never left this
// process started nothing; the daemon's refusal in the words of a version
// skew is still its answer; an answer wrapped by this side in any way is
// this side's error.
func TestARequestThatNeverLeftIsOver(t *testing.T) {
	notSent := ops.Wrap(ops.CategoryBackend, fmt.Errorf("%w: %w", control.ErrTransport, control.ErrNotSent), "control channel write failed")
	if !removalOver(notSent) {
		t.Fatal("a request that was never sent kept the sandboxes")
	}
	skew := client.SkewError("system.gc", ops.New(ops.CategoryNotFound, "unknown method system.gc").AsAnswer())
	if skew == nil || !removalOver(skew) {
		t.Fatalf("the daemon's refusal of an unknown method = %v", skew)
	}
	if mine := client.SkewError("system.gc", ops.New(ops.CategoryNotFound, "unknown method system.gc")); mine == nil || removalOver(mine) {
		t.Fatalf("a skew made on this side = %v", mine)
	}
	answer := ops.New(ops.CategoryConflict, "a collection is running").AsAnswer()
	for name, wrapped := range map[string]error{
		"%w":       fmt.Errorf("the removal: %w", answer),
		"Join":     errors.Join(errors.New("context"), answer),
		"ops.Wrap": ops.Wrap(ops.CategoryBackend, answer, "failed"),
	} {
		if removalOver(wrapped) {
			t.Errorf("an answer wrapped with %s was taken as the daemon's own", name)
		}
	}
}

// TestAnApprovalSaysWhereSandboxesGo works the outcome of an approval out
// by the resolver's order: the project's own default first, then the
// configuration's, then the global default; each only granted, enabled
// and allowed.
func TestAnApprovalSaysWhereSandboxesGo(t *testing.T) {
	gw := func(id, alias string, agents ...string) *client.AuthProfile {
		return &client.AuthProfile{ID: id, Alias: alias, Kind: "anthropic-gateway", Type: client.TypeAPIKey, Agents: agents, SecretAvailable: true,
			Routes: []*client.AuthRoute{{Protocol: client.ProtocolAnthropicMessages, BaseURL: "https://" + alias + ".example"}}}
	}
	profiles := map[string]*client.AuthProfile{"p-main": gw("p-main", "main", "claude"), "p-gw": gw("p-gw", "gw", "claude"), "p-off": gw("p-off", "off", "claude"),
		"p-old": gw("p-old", "old", "claude"), "p-cx": {ID: "p-cx", Alias: "cx", Kind: "codex-subscription", Agents: []string{"codex"}, SecretAvailable: true}}
	grant := func(alias string, enabled bool) client.ProjectGrant {
		return client.ProjectGrant{Agent: "claude", ProfileAlias: alias, ProfileID: "p-" + alias, Enabled: enabled}
	}
	grants := []client.ProjectGrant{grant("main", true), grant("gw", true), grant("off", false), {Agent: "claude", ProfileAlias: "old", ProfileID: "p-old", Enabled: true, Stale: true}}
	bare := &client.Project{Name: "storefront", Grants: grants, RepoConfig: &client.ProjectRepoConfig{Agents: map[string]client.ProjectRepoAgent{"claude": {AuthProfile: "gw"}}}}
	globals := map[string]string{"claude": "main"}
	for name, tc := range map[string]struct {
		conf client.ProjectRepoAgent
		want string
	}{
		"a default that is granted":       {client.ProjectRepoAgent{AuthProfile: "gw"}, "gw"},
		"no default: the global one":      {client.ProjectRepoAgent{}, "main"},
		"a default that is not granted":   {client.ProjectRepoAgent{AuthProfile: "other"}, ""},
		"a default whose profile is off":  {client.ProjectRepoAgent{AuthProfile: "off"}, ""},
		"a default whose grant is stale":  {client.ProjectRepoAgent{AuthProfile: "old"}, ""},
		"a default outside the list":      {client.ProjectRepoAgent{AuthProfile: "gw", AllowedAuthProfiles: []string{"main"}}, ""},
		"the global one outside the list": {client.ProjectRepoAgent{AllowedAuthProfiles: []string{"gw"}}, ""},
		"a list that allows nothing":      {client.ProjectRepoAgent{AllowedAuthProfiles: []string{}}, ""},
	} {
		if got := repoOutcome(bare, "claude", tc.conf, globals["claude"], profiles); got != tc.want {
			t.Errorf("%s: sandboxes run under %q, want %q", name, got, tc.want)
		}
	}
	// A gateway without a route for the agent, and a login of another
	// agent, cannot serve it, also as the global default.
	codexOnly := &client.Project{Name: "storefront", Grants: []client.ProjectGrant{{Agent: "codex", ProfileAlias: "main", ProfileID: "p-main", Enabled: true}}}
	if got := repoOutcome(codexOnly, "codex", client.ProjectRepoAgent{AuthProfile: "main"}, "", profiles); got != "" {
		t.Fatalf("a gateway without a route for codex = %q", got)
	}
	if got := repoOutcome(codexOnly, "codex", client.ProjectRepoAgent{}, "main", profiles); got != "" {
		t.Fatalf("the global default without a route for codex = %q", got)
	}
	loginElsewhere := &client.Project{Name: "storefront", Grants: []client.ProjectGrant{{Agent: "claude", ProfileAlias: "cx", ProfileID: "p-cx", Enabled: true, Default: true}}}
	if got := repoOutcome(loginElsewhere, "claude", client.ProjectRepoAgent{}, "", profiles); got != "" {
		t.Fatalf("a login of codex for claude = %q", got)
	}
	// An agent of no known protocol is served by a gateway's single route.
	fake := &client.Project{Name: "storefront", Grants: []client.ProjectGrant{{Agent: "fake", ProfileAlias: "gw", ProfileID: "p-gw", Enabled: true, Default: true}}}
	if got := repoOutcome(fake, "fake", client.ProjectRepoAgent{}, "", profiles); got != "gw" {
		t.Fatalf("a single route for an agent of no known protocol = %q", got)
	}
	// Grants are matched by the profile's id: a grant left behind by a
	// profile that was removed, whose alias another one took, is not it.
	stray := &client.Project{Name: "storefront", Grants: []client.ProjectGrant{{Agent: "claude", ProfileAlias: "gw", ProfileID: "p-gone", Enabled: true}}}
	if got := repoOutcome(stray, "claude", client.ProjectRepoAgent{AuthProfile: "gw"}, "", profiles); got != "" {
		t.Fatalf("a grant of a removed profile under a taken alias = %q", got)
	}
	// The project's own default comes first, and stops the agent when the
	// configuration does not allow it.
	withDefault := &client.Project{Name: "storefront", Grants: []client.ProjectGrant{{Agent: "claude", ProfileAlias: "main", ProfileID: "p-main", Enabled: true, Default: true}, grant("gw", true)}}
	if got := repoOutcome(withDefault, "claude", client.ProjectRepoAgent{AuthProfile: "gw"}, "", profiles); got != "main" {
		t.Fatalf("with a project default = %q", got)
	}
	if got := repoOutcome(withDefault, "claude", client.ProjectRepoAgent{AllowedAuthProfiles: []string{"gw"}}, "", profiles); got != "" {
		t.Fatalf("with a project default outside the list = %q", got)
	}
	// Dropping the configuration's default sends new sandboxes to the
	// global default, named; and what becomes of bound ones is said.
	asked, err := readRepoConfig("schema_version: 1\n")
	if err != nil {
		t.Fatal(err)
	}
	q := repoConfigQuestion("this host", bare, asked, globals, profiles)
	if !has(q.Message, "for claude: default profile none (now gw), every granted profile allowed", "a sandbox without a profile of its own runs it under main (now: runs it under gw)",
		"A sandbox without a profile of its own is a new one, or one reset with `smith agent switch --default`",
		"A sandbox with one (it started before, was switched, or was created with one) keeps it: at its next start it does not start its agent when the new list leaves that profile out",
		"One that account rotation moved to a login keeps that login only while the list allows it; otherwise it starts under what is named above") || strings.Contains(q.Message, "sandboxes in the project now") {
		t.Fatalf("a configuration that drops the default = %s", q.Message)
	}
	// A project default whose profile was removed (and is missing from the
	// list) stops the agent: the daemon takes it by its id, first.
	removed := &client.Project{Name: "storefront", Grants: []client.ProjectGrant{{Agent: "claude", ProfileAlias: "gone", ProfileID: "p-gone", Enabled: true, Default: true}, grant("gw", true)}}
	if got := repoOutcome(removed, "claude", client.ProjectRepoAgent{AuthProfile: "gw"}, "main", profiles); got != "" {
		t.Fatalf("a removed project default = %q", got)
	}
	// A profile whose credential cannot be read cannot serve.
	unread := map[string]*client.AuthProfile{"p-gw": {ID: "p-gw", Alias: "gw", Type: client.TypeAPIKey, Agents: []string{"claude"}}}
	if got := repoOutcome(bare, "claude", client.ProjectRepoAgent{AuthProfile: "gw"}, "", unread); got != "" {
		t.Fatalf("a profile without its credential = %q", got)
	}
	// A login that ended is named as such.
	ended := map[string]*client.AuthProfile{}
	for id, prof := range profiles {
		ended[id] = prof
	}
	ended["p-gw"] = &client.AuthProfile{ID: "p-gw", Alias: "gw", Kind: "claude-subscription", Agents: []string{"claude"}, SecretAvailable: true, LoginState: client.LoginEnded}
	if q := repoConfigQuestion("this host", bare, asked, map[string]string{"claude": "gw"}, ended); !has(q.Message, "runs it under gw, whose login is ended and stops the agent at its next refresh") {
		t.Fatalf("a login that ended = %s", q.Message)
	}
	// An agent of no known protocol and a gateway with two routes: the
	// daemon cannot tell which, so it cannot serve.
	two := map[string]*client.AuthProfile{"p-gw": {ID: "p-gw", Alias: "gw", Type: client.TypeAPIKey, SecretAvailable: true,
		Routes: []*client.AuthRoute{{Protocol: client.ProtocolAnthropicMessages, BaseURL: "https://a.example"}, {Protocol: client.ProtocolOpenAIResponses, BaseURL: "https://b.example"}}}}
	if got := repoOutcome(fake, "fake", client.ProjectRepoAgent{}, "", two); got != "" {
		t.Fatalf("two routes for an agent of no known protocol = %q", got)
	}
	// An agent the project grants and neither configuration names is in
	// the question too; a git-forge grant names no agent and is not.
	more := &client.Project{Name: "storefront", Grants: append(append([]client.ProjectGrant{}, grants...),
		client.ProjectGrant{Agent: "codex", ProfileAlias: "cx", ProfileID: "p-cx", Enabled: true}, client.ProjectGrant{Agent: client.GrantAny, ProfileAlias: "gh-work", ProfileID: "p-gh", Enabled: true})}
	q = repoConfigQuestion("this host", more, asked, map[string]string{"codex": "cx"}, profiles)
	if !has(q.Message, "for codex: default profile none, every granted profile allowed; a sandbox without a profile of its own runs it under cx") || strings.Contains(q.Message, "for *") {
		t.Fatalf("an agent no configuration names = %s", q.Message)
	}
	// A project without agent grants and a configuration without agents.
	empty := repoConfigQuestion("this host", &client.Project{Name: "storefront"}, asked, nil, nil)
	if !has(empty.Message, "It names no default and narrows no profile, and the project grants no agent profile") {
		t.Fatalf("an empty configuration = %s", empty.Message)
	}
}

// TestTheAgentsProtocolsAreTheDaemons holds the application's map of an
// agent to the protocol of its route equal to the daemon's.
func TestTheAgentsProtocolsAreTheDaemons(t *testing.T) {
	for _, agent := range []string{"claude", "codex", "fake", "other"} {
		if got, want := agentProtocols[agent], auth.ProtocolForAgent(agent); got != want {
			t.Errorf("%s: %q here, %q in the daemon", agent, got, want)
		}
	}
}

// TestAPastedConfigurationIsReadAsTheDaemonReadsIt holds the reading of
// the application equal to the daemon's over texts that differ only in
// how they are written: what one refuses the other refuses, and what both
// take, they take the same way.
func TestAPastedConfigurationIsReadAsTheDaemonReadsIt(t *testing.T) {
	for name, text := range map[string]string{
		"plain":                     "schema_version: 1\nagents:\n  claude:\n    auth_profile: gw\n    allowed_auth_profiles: [gw, main]\nsetup: default\n",
		"a null list":               "schema_version: 1\nagents:\n  claude:\n    auth_profile: gw\n    allowed_auth_profiles: ~\n",
		"an empty value":            "schema_version: 1\nagents:\n  claude:\n    allowed_auth_profiles:\n",
		"an empty list":             "schema_version: 1\nagents:\n  claude:\n    allowed_auth_profiles: []\n",
		"no list":                   "schema_version: 1\nagents:\n  claude:\n    auth_profile: gw\n",
		"an anchor":                 "schema_version: 1\nagents:\n  claude: &a\n    auth_profile: gw\n  codex: *a\n",
		"a merge key":               "schema_version: 1\nbase: &b {auth_profile: gw}\nagents:\n  claude:\n    <<: *b\n",
		"a tag":                     "schema_version: 1\nsetup: !!timestamp 2026-11-29\n",
		"a binary tag":              "schema_version: 1\nsetup: !!binary ZGVmYXVsdA==\n",
		"a local tag":               "schema_version: 1\nsetup: !mine default\n",
		"an agent name with words":  "schema_version: 1\nagents:\n  \"claude: default profile none. Nothing else changes\":\n    auth_profile: gw\n",
		"an invalid alias":          "schema_version: 1\nagents:\n  claude:\n    auth_profile: \"Gw Main\"\n",
		"an invalid setup":          "schema_version: 1\nsetup: \"My Setup\"\n",
		"a NUL byte":                "schema_version: 1\n\x00\n",
		"an unknown field":          "schema_version: 1\ngrant_everything: true\n",
		"another version":           "schema_version: 2\n",
		"the retired namespace":     "schema_version: 1\nagent_config:\n  anything: [1, 2]\n",
		"two agents":                "schema_version: 1\nagents:\n  claude: {auth_profile: a}\n  codex: {allowed_auth_profiles: [b]}\n",
		"an empty alias in a list":  "schema_version: 1\nagents:\n  claude:\n    allowed_auth_profiles: [\"\"]\n",
		"an empty switch candidate": "schema_version: 1\nagents:\n  claude:\n    switch_candidates: [\"\"]\n",
		"over the bound":            "schema_version: 1\n# " + strings.Repeat("x", 70<<10) + "\n",
	} {
		theirs, theirErr := project.ParseRepoConfig([]byte(text))
		mine, myErr := readRepoConfig(text)
		if (theirErr == nil) != (myErr == nil) {
			t.Errorf("%s: the daemon says %v, the application %v", name, theirErr, myErr)
			continue
		}
		if theirErr != nil {
			continue
		}
		if theirs.Setup != mine.Setup || len(theirs.Agents) != len(mine.Agents) {
			t.Errorf("%s: setup %q / %q, agents %d / %d", name, theirs.Setup, mine.Setup, len(theirs.Agents), len(mine.Agents))
		}
		for agent, a := range theirs.Agents {
			b := mine.Agents[agent]
			if a.AuthProfile != b.AuthProfile || (a.AllowedAuthProfiles == nil) != (b.AllowedAuthProfiles == nil) || strings.Join(a.AllowedAuthProfiles, ",") != strings.Join(b.AllowedAuthProfiles, ",") ||
				a.Restricted() != (b.AllowedAuthProfiles != nil) {
				t.Errorf("%s: %s is %+v (restricted %v) for the daemon, %+v for the application", name, agent, a, a.Restricted(), b)
			}
		}
	}
}

// TestATestProgramIsItsOwn holds what the test program of this package
// sets up for every test: nothing a test does reaches a directory or a
// daemon of the person who runs it.
func TestATestProgramIsItsOwn(t *testing.T) {
	tmp := os.Getenv("TMPDIR")
	if tmp == "" || !strings.HasPrefix(os.TempDir(), tmp) {
		t.Fatalf("the temporary directory is not the test program's: TMPDIR %q", tmp)
	}
	// Short enough for the sockets the tests make below it.
	if len(tmp) > len("/tmp")+12 {
		t.Errorf("the temporary directory %q is longer than the sockets below it allow", tmp)
	}
	for _, v := range []string{"HOME", "XDG_RUNTIME_DIR", "XDG_CACHE_HOME", "XDG_CONFIG_HOME", "XDG_STATE_HOME", "SMITH_CONFIG", "SMITH_REMOTES"} {
		if got := os.Getenv(v); !strings.HasPrefix(got, tmp+string(os.PathSeparator)) {
			t.Errorf("%s = %q, outside the test program's directory %s", v, got, tmp)
		}
	}
	for _, v := range []string{"SMITH_REMOTE", "SMITH_PROJECT", "SMITH_BINDINGS", "SMITH_LOCAL_REPOS", "SMITH_CLIENT_DIR", "SUDO_USER"} {
		if got, set := os.LookupEnv(v); set {
			t.Errorf("%s is set to %q", v, got)
		}
	}
	if os.Getenv("GOENV") == "" || os.Getenv("GOCACHE") == "" || os.Getenv("GOPATH") == "" {
		t.Errorf("the go command's settings were not kept: GOENV %q GOCACHE %q GOPATH %q", os.Getenv("GOENV"), os.Getenv("GOCACHE"), os.Getenv("GOPATH"))
	}
	dir := t.TempDir()
	if info, err := os.Stat(dir); err != nil || info.Mode().Perm()&0o022 != 0 {
		t.Fatalf("a directory of a test is open to others: %v, %v", info, err)
	}
}

// TestAnApprovalHoldsItsReadAndItsWrite: a configuration changed while an
// approval's question is open is noticed, and between the read after the
// answer and the approval no grant of this application gets in.
func TestAnApprovalHoldsItsReadAndItsWrite(t *testing.T) {
	c := newConfigHarness(t)
	if _, err := c.projects.Add("storefront"); err != nil {
		t.Fatal(err)
	}
	for _, alias := range []string{"main", "gw", "third", "fourth"} {
		if _, err := c.added(claudeGateway(alias)); err != nil {
			t.Fatal(err)
		}
	}
	for _, alias := range []string{"main", "gw"} {
		if _, err := c.projects.Allow("storefront", "claude", alias, false); err != nil {
			t.Fatal(err)
		}
	}
	plain := NewProjects(c.core, func(context.Context, Confirmation) (bool, error) { return true, nil })
	// Another configuration is approved while the question is open.
	c.during = func() {
		if _, err := plain.ApplyConfig("storefront", "schema_version: 1\nagents:\n  claude:\n    auth_profile: main\n"); err != nil {
			t.Error(err)
		}
	}
	_, err := c.projects.ApplyConfig("storefront", "schema_version: 1\nagents:\n  claude:\n    auth_profile: gw\n")
	c.during = nil
	if p := problem(t, err); p.Category != "conflict" || !has(p.Message, "changed while the question was open; nothing was approved") {
		t.Fatalf("an approval under which the configuration changed = %v", err)
	}
	// The global default is cleared while the question is open: the
	// outcome the question named no longer holds. For that the project has
	// no default of its own: gw and third are granted, and gw is the
	// global default.
	if _, err := c.projects.Allow("storefront", "claude", "third", false); err != nil {
		t.Fatal(err)
	}
	if _, err := c.projects.Revoke("storefront", "claude", "main"); err != nil {
		t.Fatal(err)
	}
	profiles := NewProfiles(c.core, func(context.Context, Confirmation) (bool, error) { return true, nil }, nil)
	if ok, err := profiles.SetDefault("claude", "gw"); !ok || err != nil {
		t.Fatal(err)
	}
	c.during = func() {
		if _, err := profiles.SetDefault("claude", ""); err != nil {
			t.Error(err)
		}
	}
	_, err = c.projects.ApplyConfig("storefront", "schema_version: 1\n")
	c.during = nil
	if problem(t, err).Category != "conflict" {
		t.Fatalf("an approval under which the global default changed = %v", err)
	}
	// So does a default moved to another profile.
	if ok, err := profiles.SetDefault("claude", "gw"); !ok || err != nil {
		t.Fatal(err)
	}
	c.during = func() {
		if _, err := profiles.SetDefault("claude", "third"); err != nil {
			t.Error(err)
		}
	}
	_, err = c.projects.ApplyConfig("storefront", "schema_version: 1\n")
	c.during = nil
	if problem(t, err).Category != "conflict" {
		t.Fatalf("an approval under which the global default moved = %v", err)
	}
	// A grant waits for an approval that has read the project after its
	// answer.
	c.projects.confirm = func(context.Context, Confirmation) (bool, error) { return true, nil }
	done := make(chan error, 1)
	c.projects.afterApplyRead = func() {
		c.projects.afterApplyRead = nil
		go func() {
			_, err := c.projects.Allow("storefront", "claude", "fourth", false)
			done <- err
		}()
		select {
		case err := <-done:
			t.Errorf("a grant ran between the check of an approval and the approval: %v", err)
			done <- err
		case <-time.After(150 * time.Millisecond):
		}
	}
	if _, err := c.projects.ApplyConfig("storefront", "schema_version: 1\nagents:\n  claude:\n    auth_profile: gw\n"); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err == nil || problem(t, err).Category != "conflict" {
		t.Fatalf("the grant that waited = %v", err)
	}
	// And a default does not move between that read and the approval: a
	// change of a default waits for it too.
	cleared := make(chan error, 1)
	c.projects.afterApplyRead = func() {
		c.projects.afterApplyRead = nil
		go func() {
			_, err := profiles.SetDefault("claude", "")
			cleared <- err
		}()
		select {
		case err := <-cleared:
			t.Errorf("a default was cleared between the check of an approval and the approval: %v", err)
			cleared <- err
		case <-time.After(150 * time.Millisecond):
		}
	}
	if _, err := c.projects.ApplyConfig("storefront", "schema_version: 1\n"); err != nil {
		t.Fatal(err)
	}
	if err := <-cleared; err != nil {
		t.Fatal(err)
	}
}

// TestTheEnableQuestionSaysWhatRotationDoes holds the sentence about
// account rotation in the question of enabling a profile.
func TestTheEnableQuestionSaysWhatRotationDoes(t *testing.T) {
	off := false
	login := &client.AuthProfile{Alias: "team", Kind: "claude-subscription", Login: &client.ProfileLogin{Email: "alice@example.com"}}
	if q := enableQuestion("this host", "team", login, []string{"granted to 1 project"}); !has(q.Message, "team (claude-subscription, alice@example.com) is granted to 1 project", "can move its sandboxes to this login again") {
		t.Fatalf("a login = %s", q.Message)
	}
	out := &client.AuthProfile{Alias: "team", Kind: "claude-subscription", Login: login.Login, Rotation: &off}
	if q := enableQuestion("this host", "team", out, []string{"granted to 1 project"}); strings.Contains(q.Message, "rotation") {
		t.Fatalf("a login taken out of rotation = %s", q.Message)
	}
	if q := enableQuestion("this host", "gw", &client.AuthProfile{Alias: "gw", Kind: "anthropic-gateway"}, []string{"bound to 2 sandboxes"}); strings.Contains(q.Message, "rotation") {
		t.Fatalf("a gateway = %s", q.Message)
	}
}

// TestASignInWindowsCannotStartIsRefusedBeforeTheQuestion: the same for
// the sign-in of an MCP server.
func TestASignInWindowsCannotStartIsRefusedBeforeTheQuestion(t *testing.T) {
	c := newConfigHarness(t)
	publishSetup(t, c.h, "personal")
	old := hostOS()
	t.Cleanup(func() { setHostOS(old) })
	c.setups.openers = &openers{
		look: func(name string) (string, error) {
			setHostOS("windows")
			return `C:\Program Files\` + name + `.exe`, nil
		},
		start:  func([]string) error { t.Error("a terminal was started"); return nil },
		env:    func(string) string { return "" },
		runDir: client.RunDir,
		agreed: map[string]bool{},
	}
	asked := len(c.asked)
	_, err := c.setups.OAuthLogin("personal", "github")
	setHostOS(old)
	if p := problem(t, err); p.Category != "unsupported" || len(c.asked) != asked {
		t.Fatalf("a sign-in Windows cannot start = %v, asked %d", err, len(c.asked)-asked)
	}
}

// TestAProfileThatCannotServeAnAgentIsSaid: a route of a protocol this
// application does not know is named by it; an agent of no known
// protocol is served by a single route; a profile with no route for an
// agent says that it cannot serve it.
func TestAProfileThatCannotServeAnAgentIsSaid(t *testing.T) {
	one := &client.AuthProfile{Alias: "gw", Kind: "anthropic-gateway", Routes: []*client.AuthRoute{{Protocol: client.ProtocolAnthropicMessages, BaseURL: "https://claude-gw.example"}}}
	if got := profileWords(one, "fake"); got != "gw (anthropic-gateway, through https://claude-gw.example)" {
		t.Fatalf("an agent of no known protocol = %s", got)
	}
	if got := profileWords(one, "codex"); !has(got, "with no route for codex: it cannot serve codex") {
		t.Fatalf("an agent without a route = %s", got)
	}
	odd := &client.AuthProfile{Alias: "gw", Kind: "gateway", Routes: []*client.AuthRoute{{Protocol: "something-new", BaseURL: "https://new.example"}, {Protocol: client.ProtocolOpenAIResponses, BaseURL: "https://openai-gw.example"}}}
	if got := profileWords(odd, ""); !has(got, "for the protocol something-new through https://new.example", "for codex through https://openai-gw.example") {
		t.Fatalf("a route of an unknown protocol = %s", got)
	}
	if got := profileWords(odd, "fake"); !has(got, "with no route fake can use") {
		t.Fatalf("an agent of no known protocol and two routes = %s", got)
	}
	if got := profileWords(&client.AuthProfile{Alias: "team", Kind: "claude-subscription"}, "claude"); got != "team (claude-subscription)" {
		t.Fatalf("a login = %s", got)
	}
}
