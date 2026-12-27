//go:build linux

package services

import (
	"context"
	"io"
	"strings"
	"testing"

	"github.com/darkodemic/smith/internal/backend"
	"github.com/darkodemic/smith/internal/backend/fake"
	"github.com/darkodemic/smith/internal/client"
	"github.com/darkodemic/smith/internal/sandbox"
)

// TestASandboxSaysWhetherItSignsItsCommits covers DSK22 on the Go side:
// the sandbox screen shows, per forge host, the identity and whether the
// commits are signed, and a create or a start says it in its notes, the
// key that did not reach the sandbox above all.
func TestASandboxSaysWhetherItSignsItsCommits(t *testing.T) {
	c := newConfigHarness(t)
	// The helper in the image that stages the token and the key; the fake
	// runtime has none of its own.
	c.h.Backend.Handle(sandbox.SessionInitPath, func(context.Context, *fake.Runtime, backend.Command) (backend.ExecResult, error) {
		return backend.ExecResult{}, nil
	})
	c.profiles.forge = &forgeFake{}
	c.profiles.browse = func(string) error { return nil }
	if _, err := c.projects.Add("storefront"); err != nil {
		t.Fatal(err)
	}
	token := strings.Repeat("Hq3vT8nZ", 4)
	added, err := c.profiles.AddForge(ForgeAddInput{Request: ForgeInput{Alias: "gh-work", Host: "github", Days: 30, Signing: true}, Secret: token, GitName: "Alice Example", GitEmail: "alice@example.com"})
	if err != nil {
		t.Fatal(err)
	}
	fingerprint := added.Profile.Forge.SigningFingerprint
	if fingerprint == "" {
		t.Fatalf("the profile has no key: %+v", added.Profile.Forge)
	}
	if _, err := c.projects.Allow("storefront", "*", "gh-work", false); err != nil {
		t.Fatal(err)
	}
	actions, fleet := NewActions(c.core, nil), NewFleet(c.core)
	host := func(name string) CommitHost {
		t.Helper()
		d, err := fleet.Inspect(name)
		if err != nil {
			t.Fatal(err)
		}
		if d.Commits == nil || len(d.Commits.Hosts) != 1 {
			t.Fatalf("commits of %s = %+v", name, d.Commits)
		}
		return d.Commits.Hosts[0]
	}

	// Created, not started: the key waits for the start, and the note says
	// so.
	res, err := actions.Create(CreateInput{ID: "c1", Name: "app", Project: "storefront", Agent: "fake"})
	if err != nil {
		t.Fatal(err)
	}
	if notes := strings.Join(res.Notes, " | "); !has(notes, "commits on github.com are signed with the SSH key "+fingerprint+" of gh-work once the sandbox starts") {
		t.Fatalf("notes of a create = %q", notes)
	}
	want := CommitHost{Host: "github.com", Profile: "gh-work", Name: "Alice Example", Email: "alice@example.com", Fingerprint: fingerprint, Signing: SigningAtStart}
	if got := host("app"); got != want {
		t.Fatalf("a sandbox that does not run = %+v, want %+v", got, want)
	}

	// Started: the key is in the runtime (the fake finds every file), and a
	// plain start has nothing to say about it.
	res, err = actions.Run(ActionRequest{ID: "s1", Kind: ActionStart, Sandbox: "app"})
	if err != nil {
		t.Fatal(err)
	}
	if notes := strings.Join(res.Notes, " | "); strings.Contains(notes, "commits on") {
		t.Fatalf("a start where the key arrived = %q", notes)
	}
	want.Signing = SigningSigned
	if got := host("app"); got != want {
		t.Fatalf("a running sandbox with its key = %+v, want %+v", got, want)
	}

	// A runtime without the key: the start says it, with what to do, and
	// the screen shows it.
	if _, err := actions.Run(ActionRequest{ID: "t1", Kind: ActionStop, Sandbox: "app"}); err != nil {
		t.Fatal(err)
	}
	missingKeys(c.h.Backend)
	res, err = actions.Run(ActionRequest{ID: "s2", Kind: ActionStart, Sandbox: "app"})
	if err != nil {
		t.Fatal(err)
	}
	if notes := strings.Join(res.Notes, " | "); !has(notes, "commits on github.com are not signed", fingerprint, "the smithd log says why", "refresh the image and upgrade app") {
		t.Fatalf("a start where the key did not arrive = %q", notes)
	}
	want.Signing = SigningNotStaged
	if got := host("app"); got != want {
		t.Fatalf("a running sandbox without its key = %+v, want %+v", got, want)
	}

	// A resume of a stopped sandbox is a start, and says it too.
	if _, err := actions.Run(ActionRequest{ID: "t0", Kind: ActionStop, Sandbox: "app"}); err != nil {
		t.Fatal(err)
	}
	res, err = actions.Run(ActionRequest{ID: "r1", Kind: ActionResume, Sandbox: "app"})
	if err != nil {
		t.Fatal(err)
	}
	if notes := strings.Join(res.Notes, " | "); !has(notes, "commits on github.com are not signed") {
		t.Fatalf("a resume where the key did not arrive = %q", notes)
	}

	// Created and started at once: the note comes after the start, with
	// what the start found.
	res, err = actions.Create(CreateInput{ID: "c2", Name: "web", Project: "storefront", Agent: "fake", Start: true})
	if err != nil {
		t.Fatal(err)
	}
	if notes := strings.Join(res.Notes, " | "); !has(notes, "commits on github.com are not signed") || strings.Contains(notes, "once the sandbox starts") {
		t.Fatalf("notes of a create with a start = %q", notes)
	}

	// A bulk start says it per sandbox.
	for _, name := range []string{"app", "web"} {
		if _, err := actions.Run(ActionRequest{ID: "t-" + name, Kind: ActionStop, Sandbox: name}); err != nil {
			t.Fatal(err)
		}
	}
	res, err = actions.Bulk(BulkRequest{ID: "b1", Kind: ActionStart, Project: "storefront"})
	if err != nil {
		t.Fatal(err)
	}
	if notes := strings.Join(res.Notes, " | "); strings.Count(notes, "commits on github.com are not signed") != 2 || !has(notes, "upgrade app", "upgrade web") {
		t.Fatalf("notes of a bulk start = %q", notes)
	}
}

// missingKeys makes the fake runtime answer that no file is readable, as a
// runtime the signing key did not reach does. Everything else the sh
// helper does in the test daemon stays as it was.
func missingKeys(be *fake.Backend) {
	be.Handle("/bin/sh", func(_ context.Context, rt *fake.Runtime, cmd backend.Command) (backend.ExecResult, error) {
		if len(cmd.Argv) > 2 && strings.HasPrefix(cmd.Argv[2], "[ -r ") {
			return backend.ExecResult{ExitCode: 1}, nil
		}
		if len(cmd.Argv) == 5 && cmd.Stdin == nil && strings.HasPrefix(cmd.Argv[2], "test -f") {
			return backend.ExecResult{ExitCode: 1}, nil
		}
		if len(cmd.Argv) >= 5 && cmd.Stdin != nil {
			data, _ := io.ReadAll(cmd.Stdin)
			rt.State.Set("fs:"+cmd.Argv[4], string(data))
		}
		return backend.ExecResult{}, nil
	})
}

// TestTheSigningStateOfAHost covers the states the daemon cannot observe
// as well: a profile without a key, a forge that signs nothing, a paused
// sandbox and a running one that was not asked.
func TestTheSigningStateOfAHost(t *testing.T) {
	key := client.SandboxSigning{Host: "github.com", Profile: "gh", Fingerprint: "SHA256:x"}
	for _, tc := range []struct {
		name, runtime, state string
		signing              client.SandboxSigning
	}{
		{"no key", "RUNNING", SigningNoKey, client.SandboxSigning{Host: "github.com", Profile: "gh", State: client.SigningNone}},
		{"no key, not observed", "STOPPED", SigningNoKey, client.SandboxSigning{Host: "github.com", Profile: "gh"}},
		{"signed", "RUNNING", SigningSigned, withState(key, client.SigningSigned)},
		{"not staged", "RUNNING", SigningNotStaged, withState(key, client.SigningNotStaged)},
		{"paused", "PAUSED", SigningPaused, key},
		{"running, not asked", "RUNNING", SigningUnchecked, key},
		{"stopped", "STOPPED", SigningAtStart, key},
		{"created", "CREATED", SigningAtStart, key},
	} {
		d := &client.SandboxDetails{Sandbox: client.SandboxRecord{Name: "app", ObservedRuntimeState: tc.runtime}, GitIdentity: &client.SandboxGit{Signing: []client.SandboxSigning{tc.signing}}}
		if got := commitsOf(d).Hosts[0].Signing; got != tc.state {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.state)
		}
	}

	// A host with an identity and no signing entry is on a forge that
	// signs nothing; the default identity and its source are kept; hosts
	// are sorted.
	d := &client.SandboxDetails{Sandbox: client.SandboxRecord{Name: "app", ObservedRuntimeState: "RUNNING"}, GitIdentity: &client.SandboxGit{
		Default: &client.GitPerson{Name: "Alice", Email: "a@example.com"}, DefaultSource: "sandbox",
		Hosts:   []client.SandboxHostIdentity{{Host: "self.example.com", Profile: "own", Name: "A", Email: "a@example.com"}},
		Signing: []client.SandboxSigning{withState(key, client.SigningSigned)},
	}}
	got := commitsOf(d)
	if got.Name != "Alice" || got.Email != "a@example.com" || got.Source != "sandbox" || len(got.Hosts) != 2 ||
		got.Hosts[0].Host != "github.com" || got.Hosts[0].Signing != SigningSigned || got.Hosts[1].Host != "self.example.com" || got.Hosts[1].Signing != SigningNotReported || got.Hosts[1].Name != "A" {
		t.Fatalf("commits = %+v", got)
	}
	// Two grants for one host stay two rows, each with its own identity
	// and key, in the order of their profiles.
	two := commitsOf(&client.SandboxDetails{Sandbox: client.SandboxRecord{ObservedRuntimeState: "STOPPED"}, GitIdentity: &client.SandboxGit{
		Hosts:   []client.SandboxHostIdentity{{Host: "github.com", Profile: "gh-b", Name: "B", Email: "b@example.com"}, {Host: "github.com", Profile: "gh-a", Name: "A", Email: "a@example.com"}},
		Signing: []client.SandboxSigning{{Host: "github.com", Profile: "gh-b", Fingerprint: "SHA256:b"}},
	}})
	if len(two.Hosts) != 2 || two.Hosts[0] != (CommitHost{Host: "github.com", Profile: "gh-a", Name: "A", Email: "a@example.com", Signing: SigningNotReported}) ||
		two.Hosts[1] != (CommitHost{Host: "github.com", Profile: "gh-b", Name: "B", Email: "b@example.com", Fingerprint: "SHA256:b", Signing: SigningAtStart}) {
		t.Fatalf("two grants for one host = %+v", two.Hosts)
	}
	if commitsOf(&client.SandboxDetails{}) != nil {
		t.Fatal("a sandbox without a git identity has commits")
	}

	// A signed host without an identity is told after a create: the forge
	// may show the commits as unverified. A plain start says nothing of it.
	if notes := strings.Join(signingNotes(d, true), " | "); !has(notes, "commits on github.com are signed with the SSH key SHA256:x of gh; the profile has no git identity") {
		t.Fatalf("notes = %q", notes)
	}
	if notes := signingNotes(d, false); len(notes) != 0 {
		t.Fatalf("a start where every key arrived = %q", notes)
	}
}

func withState(s client.SandboxSigning, state string) client.SandboxSigning {
	s.State = state
	return s
}
