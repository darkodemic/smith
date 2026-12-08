package main

import (
	"context"
	"io"
	"strings"
	"testing"

	"github.com/darkodemic/smith/internal/backend"
	"github.com/darkodemic/smith/internal/backend/fake"
	"github.com/darkodemic/smith/internal/gitident"
	"github.com/darkodemic/smith/internal/gitsign/keydoc"
	"github.com/darkodemic/smith/internal/sandbox"
)

// signingRuntime makes the fake runtime answer the supervisor's staging
// subcommands and the readable test of a staged key. supported says
// whether the supervisor knows `git-signing`; staged holds the hosts whose
// key the runtime has.
type signingRuntime struct {
	supported bool
	staged    map[string]bool
}

func newSigningRuntime(h *cliHarness) *signingRuntime {
	s := &signingRuntime{supported: true, staged: map[string]bool{}}
	h.be.Handle(sandbox.SessionInitPath, func(_ context.Context, _ *fake.Runtime, cmd backend.Command) (backend.ExecResult, error) {
		if len(cmd.Argv) < 3 {
			return backend.ExecResult{ExitCode: 2, Stderr: []byte("usage")}, nil
		}
		switch {
		case cmd.Argv[1] == "git-credential":
			return backend.ExecResult{}, nil
		case cmd.Argv[1] == "git-signing" && s.supported:
			s.staged = map[string]bool{}
			if cmd.Argv[2] == "stage" {
				doc, _ := io.ReadAll(cmd.Stdin)
				keys, err := keydoc.Parse(doc)
				if err != nil {
					return backend.ExecResult{ExitCode: 1, Stderr: []byte(err.Error())}, nil
				}
				for _, k := range keys {
					s.staged[k.Host] = true
				}
			}
			return backend.ExecResult{}, nil
		}
		return backend.ExecResult{ExitCode: 2, Stderr: []byte("unknown subcommand")}, nil
	})
	h.be.Handle("/bin/sh", func(_ context.Context, _ *fake.Runtime, cmd backend.Command) (backend.ExecResult, error) {
		if len(cmd.Argv) == 5 && strings.HasPrefix(cmd.Argv[2], "test -f") {
			return backend.ExecResult{ExitCode: 1}, nil
		}
		if len(cmd.Argv) == 6 && strings.HasPrefix(cmd.Argv[2], "[ -r ") {
			for host := range s.staged {
				if cmd.Argv[4] == keydoc.Path(host) && cmd.Argv[5] == keydoc.ConfigPath(host) {
					return backend.ExecResult{}, nil
				}
			}
			return backend.ExecResult{ExitCode: 1}, nil
		}
		return backend.ExecResult{}, nil
	})
	return s
}

// TestCreateAndInspectShowCommitSigning covers ADR-0035 D6 through the CLI:
// the line after create, the lines of inspect and the JSON field, for a
// sandbox that signs, one that does not run, one whose image cannot take
// the key, a profile without an identity and a profile without a key.
func TestCreateAndInspectShowCommitSigning(t *testing.T) {
	h := newCLIHarness(t)
	_, _ = gitForgeSeams(t, nil)
	rt := newSigningRuntime(h)
	operatorGitConfig(t, "Alice Jones", "alice@personal.example")
	contextSeams(t, h.home, false)

	h.mustRunStdin("github_pat_FAKE\n", "auth", "add", "gh-acme", "--type", "git-forge", "--secret-stdin",
		"--git-name", "Alice Jones", "--git-email", "alice.jones@acme.example")
	fp := h.inspectGitForge("gh-acme").GitForge.Signing.Fingerprint
	if !strings.HasPrefix(fp, "SHA256:") {
		t.Fatalf("fingerprint = %q", fp)
	}
	h.mustRun("project", "add", "acme")
	h.mustRun("project", "auth", "allow", "acme", "gh-acme")
	key := "ssh key " + fp + " (profile gh-acme)"

	// Created, not started: the key waits for the start.
	errOut := h.mustRunAll("create", "idle", "--agent", "fake", "--project", "acme")
	if !strings.Contains(errOut, "· commit signing on github.com: "+key+", staged when the sandbox starts") {
		t.Fatalf("create without a start:\n%s", errOut)
	}

	// Started: the sandbox signs, and create says it once the start showed
	// that the key arrived.
	errOut = h.mustRunAll("create", "work", "--agent", "fake", "--project", "acme", "--start")
	started := strings.Index(errOut, "✓ started work")
	signing := strings.Index(errOut, "· commit signing on github.com: "+key+"\n")
	if started < 0 || signing < started || strings.Contains(errOut, "staged when the sandbox starts") {
		t.Fatalf("create with a start:\n%s", errOut)
	}
	if text := h.mustRun("inspect", "work"); !strings.Contains(text, "commit signing on github.com") || !strings.Contains(text, "signed, "+key) {
		t.Fatalf("inspect of a signing sandbox:\n%s", text)
	}
	var view sandbox.SandboxInfo
	h.runJSON(&view, "inspect", "work")
	if view.GitIdentity == nil || len(view.GitIdentity.Signing) != 1 {
		t.Fatalf("inspect --json git identity = %+v", view.GitIdentity)
	}
	if sg := view.GitIdentity.Signing[0]; sg.Host != "github.com" || sg.Profile != "gh-acme" || sg.Fingerprint != fp || sg.State != gitident.SigningSigned || !strings.HasPrefix(sg.PublicKey, "ssh-ed25519 ") {
		t.Fatalf("inspect --json signing = %+v", sg)
	}

	// The key is gone from the runtime, as in a sandbox whose image cannot
	// take it: inspect must not say "signed".
	rt.staged = map[string]bool{}
	if text := h.mustRun("inspect", "work"); !strings.Contains(text, "not staged, commits are not signed: "+key+" did not reach the sandbox (the smithd log says why)") ||
		!strings.Contains(text, "`smith upgrade work`") || strings.Contains(text, "signed, ssh key") {
		t.Fatalf("inspect without the key in the runtime:\n%s", text)
	}

	// An image from before `git-signing`: the start goes on and create
	// warns, with a note that shows under -q too.
	rt.supported = false
	errOut = h.mustRunAll("create", "old", "--agent", "fake", "--project", "acme", "--start")
	if !strings.Contains(errOut, "! commit signing on github.com: not staged, commits are not signed: "+key) || !strings.Contains(errOut, "`smith upgrade old`") {
		t.Fatalf("create on an image without signing support:\n%s", errOut)
	}
	// A plain start of that sandbox repeats the warning, and a start that
	// stages the key says nothing.
	h.mustRunAll("stop", "old")
	if errOut = h.mustRunAll("start", "old"); !strings.Contains(errOut, "! commit signing on github.com: not staged") {
		t.Fatalf("start on an image without signing support:\n%s", errOut)
	}
	rt.supported = true
	h.mustRunAll("stop", "old")
	if errOut = h.mustRunAll("start", "old"); strings.Contains(errOut, "commit signing") {
		t.Fatalf("start that stages the key:\n%s", errOut)
	}

	// A paused sandbox cannot be asked; inspect says so instead of
	// promising the key for a start.
	h.mustRunAll("pause", "work")
	if text := h.mustRun("inspect", "work"); !strings.Contains(text, key+", not checked while the sandbox is paused") {
		t.Fatalf("inspect of a paused sandbox:\n%s", text)
	}
	h.mustRunAll("unpause", "work")

	// A revoked grant takes the token and the key out of the running
	// sandboxes of the project at once, and the command says so.
	if !rt.staged["github.com"] {
		t.Fatal("the key must be staged before the revoke")
	}
	out := h.mustRunAll("project", "auth", "revoke", "acme", "gh-acme")
	if !strings.Contains(out, "the git credential was re-staged in") || len(rt.staged) != 0 {
		t.Fatalf("revoke: staged = %v\n%s", rt.staged, out)
	}
	if text := h.mustRun("inspect", "work"); strings.Contains(text, "commit signing") {
		t.Fatalf("inspect after the revoke:\n%s", text)
	}
	h.mustRun("project", "auth", "allow", "acme", "gh-acme")

	// A key without an identity on the profile signs, and says what the
	// forge will make of it.
	h.mustRunAll("auth", "set", "gh-acme", "--no-git-identity")
	errOut = h.mustRunAll("create", "bare", "--agent", "fake", "--project", "acme", "--start")
	if !strings.Contains(errOut, "· commit signing on github.com: "+key+"; the profile has no git identity, so the forge may show the commits as unverified") {
		t.Fatalf("create with a key and no identity:\n%s", errOut)
	}

	// Without a key create says nothing about signing; inspect says none.
	h.mustRunAll("auth", "set", "gh-acme", "--no-signing")
	if text := h.mustRun("inspect", "bare"); !strings.Contains(text, "none (profile gh-acme has no signing key; make one with `smith auth set gh-acme --signing`)") {
		t.Fatalf("inspect without a key:\n%s", text)
	}
	if errOut = h.mustRunAll("create", "plain", "--agent", "fake", "--project", "acme", "--start"); strings.Contains(errOut, "commit signing") {
		t.Fatalf("create without a key:\n%s", errOut)
	}
	// A sandbox outside any project has no line at all.
	if text := h.mustRun("inspect", "plain"); !strings.Contains(text, "commit signing on github.com") {
		t.Fatalf("inspect of a project sandbox without a key:\n%s", text)
	}
	h.mustRunAll("create", "loose", "--agent", "fake")
	if text := h.mustRun("inspect", "loose"); strings.Contains(text, "commit signing") {
		t.Fatalf("inspect outside a project:\n%s", text)
	}
}
