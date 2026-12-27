package sandbox

import (
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/darkodemic/smith/internal/auth"
	"github.com/darkodemic/smith/internal/backend"
	"github.com/darkodemic/smith/internal/backend/fake"
	"github.com/darkodemic/smith/internal/gitforge/credfile"
	"github.com/darkodemic/smith/internal/gitsign/keydoc"
	"github.com/darkodemic/smith/internal/ops"
)

// gitCredHarness adds a simulated `git-credential stage|unstage` and a file
// writer for the gh shim to the auth harness. The staged document is kept
// in the runtime state under "git-credential"; files written through
// /bin/sh land under "file:<path>".
type gitCredHarness struct {
	*authHarness
	stageCalls []backend.Command
	// signingCalls are the `git-signing stage|unstage` calls. The staged
	// keys are kept in the runtime state under "git-signing", by host.
	// signingUnsupported makes the supervisor answer like one from an
	// image built before the subcommand existed.
	signingCalls       []backend.Command
	signingUnsupported bool
	// signingStageFails makes `git-signing stage` fail the way a full
	// tmpfs would, while `unstage` still works.
	signingStageFails bool
}

func newGitCredHarness(t *testing.T) *gitCredHarness {
	t.Helper()
	h := &gitCredHarness{authHarness: newAuthHarness(t)}
	orig := h.sandboxInit
	h.be.Handle(SessionInitPath, func(ctx context.Context, rt *fake.Runtime, cmd backend.Command) (backend.ExecResult, error) {
		if len(cmd.Argv) >= 3 && cmd.Argv[1] == "git-credential" {
			h.stageCalls = append(h.stageCalls, cmd)
			if cmd.User != "root" {
				return backend.ExecResult{ExitCode: 1, Stderr: []byte("git-credential stage needs root")}, nil
			}
			switch cmd.Argv[2] {
			case "stage":
				doc, err := io.ReadAll(cmd.Stdin)
				if err != nil {
					return backend.ExecResult{}, err
				}
				if _, err := credfile.Parse(doc); err != nil {
					return backend.ExecResult{ExitCode: 1, Stderr: []byte(err.Error())}, nil
				}
				rt.State.Set("git-credential", string(doc))
			case "unstage":
				rt.State.Delete("git-credential")
			}
			return backend.ExecResult{}, nil
		}
		if len(cmd.Argv) >= 3 && cmd.Argv[1] == "git-signing" && !h.signingUnsupported {
			h.signingCalls = append(h.signingCalls, cmd)
			if cmd.User != "root" {
				return backend.ExecResult{ExitCode: 1, Stderr: []byte("git-signing stage needs root")}, nil
			}
			switch cmd.Argv[2] {
			case "stage":
				if h.signingStageFails {
					return backend.ExecResult{ExitCode: 1, Stderr: []byte("write signing key: no space left on device")}, nil
				}
				doc, err := io.ReadAll(cmd.Stdin)
				if err != nil {
					return backend.ExecResult{}, err
				}
				keys, err := keydoc.Parse(doc)
				if err != nil {
					return backend.ExecResult{ExitCode: 1, Stderr: []byte(err.Error())}, nil
				}
				staged := map[string]string{}
				for _, k := range keys {
					staged[k.Host] = k.PrivateKey
				}
				rt.State.Set("git-signing", staged)
			case "unstage":
				rt.State.Delete("git-signing")
			}
			return backend.ExecResult{}, nil
		}
		return orig(ctx, rt, cmd)
	})
	h.be.Handle("/bin/sh", func(ctx context.Context, rt *fake.Runtime, cmd backend.Command) (backend.ExecResult, error) {
		if fakeModesCall(rt, cmd) {
			return backend.ExecResult{}, nil
		}
		// sandboxFilesReadable: /bin/sh -c '[ -r "$1" ] && [ -r "$2" ]' sh
		// KEY CONFIG, asked for a staged signing key and its configuration.
		if len(cmd.Argv) == 6 && strings.HasPrefix(cmd.Argv[2], "[ -r ") {
			staged, _ := rt.State.Get("git-signing").(map[string]string)
			for host := range staged {
				if cmd.Argv[4] == keydoc.Path(host) && cmd.Argv[5] == keydoc.ConfigPath(host) && cmd.User == "dev" {
					return backend.ExecResult{}, nil
				}
			}
			return backend.ExecResult{ExitCode: 1}, nil
		}
		// writeSandboxFile: /bin/sh -c SCRIPT sh TARGET with the content on
		// stdin; writeSandboxFileIfAbsent first asks `[ -e TARGET ]`.
		if len(cmd.Argv) >= 5 {
			if strings.HasPrefix(cmd.Argv[2], "[ -e ") {
				if rt.State.Get("file:"+cmd.Argv[4]) != nil {
					return backend.ExecResult{}, nil
				}
				return backend.ExecResult{ExitCode: 1}, nil
			}
			// The launcher link (linkScript, T-0028) carries no stdin.
			var content []byte
			if cmd.Stdin != nil {
				content, _ = io.ReadAll(cmd.Stdin)
			}
			rt.State.Set("file:"+cmd.Argv[4], string(content))
			rt.State.Set("file-user:"+cmd.Argv[4], cmd.User)
		}
		return backend.ExecResult{}, nil
	})
	h.be.Handle("/bin/chmod", func(ctx context.Context, rt *fake.Runtime, cmd backend.Command) (backend.ExecResult, error) {
		return backend.ExecResult{}, nil
	})
	return h
}

func (h *gitCredHarness) runtimeState(info *SandboxInfo, key string) (any, bool) {
	h.t.Helper()
	rt := h.be.Runtime(info.Run.RuntimeID)
	if rt == nil {
		h.t.Fatalf("runtime %s missing", info.Run.RuntimeID)
	}
	v := rt.State.Get(key)
	return v, v != nil
}

func gitForgeSpec(expires time.Time, perms ...string) *auth.GitForgeSpec {
	if perms == nil {
		perms = []string{}
	}
	return &auth.GitForgeSpec{Host: "github.com", Forge: "github", Owner: "acme", Repos: []string{"acme/api", "acme/web"}, Permissions: perms, ExpiresAt: expires}
}

func TestStartStagesGitCredentialFromProjectGrantsAndRotatesWithoutRestart(t *testing.T) {
	h := newGitCredHarness(t)
	ctx := context.Background()
	expires := time.Now().Add(300 * 24 * time.Hour).UTC().Truncate(time.Second)
	gh, err := h.auth.Add(ctx, auth.AddRequest{Alias: "gh-work", Kind: auth.TypeGitForge, GitForge: gitForgeSpec(expires, "contents=write"), Secret: []byte("github_pat_FAKE_ONE")})
	if err != nil {
		t.Fatal(err)
	}
	if gh.GitForge == nil || gh.GitForge.Username != "x-access-token" || !gh.ExpiryKnown {
		t.Fatalf("view = %+v", gh)
	}
	if _, err := h.auth.Add(ctx, auth.AddRequest{Alias: "claude-work", Kind: auth.TypeClaudeSubscription, Secret: []byte("FAKE-TOKEN-WORK")}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.projects.Add(ctx, "company-product", "work"); err != nil {
		t.Fatal(err)
	}
	// The git-forge grant carries no agent; the agent credential keeps its own.
	pv, err := h.projects.Allow(ctx, "company-product", "", "gh-work", false)
	if err != nil || len(pv.Grants) != 1 || pv.Grants[0].Agent != auth.AgentAny {
		t.Fatalf("git-forge grant = %+v %v", pv, err)
	}
	if _, err := h.projects.Allow(ctx, "company-product", "fakeauth", "claude-work", true); err != nil {
		t.Fatal(err)
	}
	// An operator who names an agent for a git token is told why not.
	if _, err := h.projects.Allow(ctx, "company-product", "claude", "gh-work", false); ops.CategoryOf(err) != ops.CategoryInvalidInput || !strings.Contains(err.Error(), "sandbox as a whole") {
		t.Fatalf("grant with agent = %v", err)
	}

	created := h.createAuth("demo", "company-product")
	started, err := h.svc.Start(h.ctx, h.oc(), "demo", StartOptions{})
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	// Every agent start repairs the modes of Smith's paths in the home
	// (finding #91).
	if _, ok := h.runtimeState(started, "modes:/home/dev"); !ok {
		t.Fatal("the start did not tighten the modes of the sandbox home")
	}
	doc, ok := h.runtimeState(started, "git-credential")
	if !ok {
		t.Fatal("no git credential staged")
	}
	want := "host=github.com\nusername=x-access-token\npassword=github_pat_FAKE_ONE\npassword_expiry_utc=" + itoa64(expires.Unix()) + "\n"
	if doc != want {
		t.Fatalf("staged document =\n%s\nwant\n%s", doc, want)
	}
	// The stage ran as root through the supervisor, with the document on
	// stdin: no argv anywhere carries the token, and the journal does not.
	if len(h.stageCalls) == 0 || h.stageCalls[0].User != "root" || h.stageCalls[0].Argv[2] != "stage" {
		t.Fatalf("stage calls = %+v", h.stageCalls)
	}
	for _, c := range h.be.Calls() {
		if c.Method != "Exec" || len(c.Args) < 2 {
			continue
		}
		argv, _ := c.Args[1].([]string)
		if strings.Contains(strings.Join(argv, " "), "github_pat") {
			t.Fatalf("token reached an exec argv: %v", argv)
		}
	}
	journal, _ := h.st.ListOperations(h.ctx, created.Sandbox.ID, 20)
	for _, op := range journal {
		if strings.Contains(string(op.Request), "github_pat") || strings.Contains(string(op.Result), "github_pat") {
			t.Fatalf("token in the journal: %s", op.Kind)
		}
	}
	// The agent still got its own credential, not the git token.
	if env := h.stagedEnv(); env["FAKE_AUTH_TOKEN"] != "FAKE-TOKEN-WORK" {
		t.Fatalf("agent env = %v", env)
	}
	// The gh shim was written as the sandbox user and reads the staged file.
	shim, ok := h.runtimeState(started, "file:/home/dev/.local/bin/gh")
	if !ok || !strings.Contains(shim.(string), credfile.DefaultPath) || !strings.Contains(shim.(string), GHBinaryPath) {
		t.Fatalf("gh shim = %v", shim)
	}
	if u, _ := h.runtimeState(started, "file-user:/home/dev/.local/bin/gh"); u != "dev" {
		t.Fatalf("shim written as %v", u)
	}

	// Rotation: the new token reaches the running sandbox through the same
	// channel, without touching the runtime or the agent.
	if _, _, err := h.auth.Import(ctx, "gh-work", []byte("github_pat_FAKE_TWO")); err != nil {
		t.Fatal(err)
	}
	res, err := h.svc.RestageGitCredentials(h.ctx, h.oc(), gh.ID)
	if err != nil || len(res.Sandboxes) != 1 || res.Sandboxes[0] != "demo" || len(res.Errors) != 0 {
		t.Fatalf("restage = %+v %v", res, err)
	}
	doc, _ = h.runtimeState(started, "git-credential")
	if !strings.Contains(doc.(string), "password=github_pat_FAKE_TWO") || strings.Contains(doc.(string), "FAKE_ONE") {
		t.Fatalf("rotated document = %s", doc)
	}
	after, _ := h.svc.Inspect(h.ctx, "demo")
	if after.Run.RuntimeID != started.Run.RuntimeID || after.Agent.ObservedAgentState != string(AgentRunning) {
		t.Fatal("restage must not touch the runtime or the agent")
	}
	// Disabling the profile takes the token out of the sandbox.
	if _, _, err := h.auth.SetEnabled(ctx, "gh-work", false); err != nil {
		t.Fatal(err)
	}
	if _, err := h.svc.RestageGitCredentials(h.ctx, h.oc(), gh.ID); err != nil {
		t.Fatal(err)
	}
	if _, ok := h.runtimeState(started, "git-credential"); ok {
		t.Fatal("a disabled profile must not stay staged")
	}
	// A stopped sandbox is not touched; nothing to restage.
	if _, err := h.svc.Stop(h.ctx, h.oc(), "demo"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := h.auth.SetEnabled(ctx, "gh-work", true); err != nil {
		t.Fatal(err)
	}
	res, err = h.svc.RestageGitCredentials(h.ctx, h.oc(), gh.ID)
	if err != nil || len(res.Sandboxes) != 0 {
		t.Fatalf("restage of stopped sandbox = %+v %v", res, err)
	}
	// The next start stages again from the current grants.
	again, err := h.svc.Start(h.ctx, h.oc(), "demo", StartOptions{NoAgent: true})
	if err != nil {
		t.Fatal(err)
	}
	if doc, ok := h.runtimeState(again, "git-credential"); !ok || !strings.Contains(doc.(string), "FAKE_TWO") {
		t.Fatalf("document after restart = %v", doc)
	}
}

func TestStartWithoutGitForgeGrantStagesNothingAndTwoGrantsForOneHostAreRefused(t *testing.T) {
	h := newGitCredHarness(t)
	ctx := context.Background()
	if _, err := h.auth.Add(ctx, auth.AddRequest{Alias: "claude-work", Kind: auth.TypeClaudeSubscription, Secret: []byte("FAKE-TOKEN-WORK")}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.projects.Add(ctx, "company-product", "work"); err != nil {
		t.Fatal(err)
	}
	if _, err := h.projects.Allow(ctx, "company-product", "fakeauth", "claude-work", true); err != nil {
		t.Fatal(err)
	}
	h.createAuth("plain", "company-product")
	started, err := h.svc.Start(h.ctx, h.oc(), "plain", StartOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := h.runtimeState(started, "git-credential"); ok {
		t.Fatal("nothing must be staged without a git-forge grant")
	}
	for _, c := range h.stageCalls {
		if c.Argv[2] == "stage" {
			t.Fatalf("stage was called: %v", c.Argv)
		}
	}
	// Two profiles for one host cannot both be answered by the helper.
	expires := time.Now().Add(100 * 24 * time.Hour)
	for _, alias := range []string{"gh-a", "gh-b"} {
		if _, err := h.auth.Add(ctx, auth.AddRequest{Alias: alias, Kind: auth.TypeGitForge, GitForge: gitForgeSpec(expires), Secret: []byte("tok-" + alias)}); err != nil {
			t.Fatal(err)
		}
		if _, err := h.projects.Allow(ctx, "company-product", "", alias, false); err != nil {
			t.Fatal(err)
		}
	}
	h.createAuth("dup", "company-product")
	_, err = h.svc.Start(h.ctx, h.oc(), "dup", StartOptions{NoAgent: true})
	if ops.CategoryOf(err) != ops.CategoryConflict || !strings.Contains(err.Error(), "gh-a") || !strings.Contains(err.Error(), "gh-b") {
		t.Fatalf("duplicate host start = %v", err)
	}
	dup, _ := h.svc.Inspect(h.ctx, "dup")
	if dup.Sandbox.ObservedRuntimeState != string(RuntimeRunning) {
		t.Fatalf("runtime after refused staging = %s", dup.Sandbox.ObservedRuntimeState)
	}
	if _, ok := h.runtimeState(dup, "git-credential"); ok {
		t.Fatal("nothing may be staged when the grants conflict")
	}
}

func itoa64(n int64) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	neg := n < 0
	if neg {
		n = -n
	}
	for n > 0 {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
	}
	if neg {
		b = append([]byte{'-'}, b...)
	}
	return string(b)
}

// TestGHShimScriptText pins what the shim is and is not: it names the real
// binary and the staged file, exports the token only for the exec'd
// process, and carries no credential of its own.
func TestGHShimScriptText(t *testing.T) {
	text := string(ghShimScript(GHBinaryPath, credfile.DefaultPath))
	for _, want := range []string{"#!/bin/sh", credfile.DefaultPath, GHBinaryPath, "GH_TOKEN=\"$sel_tok\" exec", "GH_HOST=\"$sel_host\"", "github.com"} {
		if !strings.Contains(text, want) {
			t.Fatalf("shim must contain %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "export GH_TOKEN") || strings.Contains(text, "github_pat") || strings.Contains(text, "ghp_") {
		t.Fatalf("shim must not export the token globally or embed one:\n%s", text)
	}
}

// TestGHShimScriptWithShell runs the shim under the host's sh against a fake
// gh that prints its environment, for each credential file shape.
func TestGHShimScriptWithShell(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh on PATH")
	}
	dir := t.TempDir()
	fakeGH := filepath.Join(dir, "gh")
	if err := os.WriteFile(fakeGH, []byte("#!/bin/sh\necho \"token=${GH_TOKEN-unset} host=${GH_HOST-unset} args=$*\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	cred := filepath.Join(dir, "credential")
	shim := filepath.Join(dir, "shim")
	if err := os.WriteFile(shim, ghShimScript(fakeGH, cred), 0o755); err != nil {
		t.Fatal(err)
	}
	run := func(content string) string {
		t.Helper()
		if content == "" {
			_ = os.Remove(cred)
		} else if err := os.WriteFile(cred, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(sh, shim, "pr", "create", "--fill")
		cmd.Env = []string{"PATH=" + os.Getenv("PATH")}
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("shim: %v\n%s", err, out)
		}
		return strings.TrimSpace(string(out))
	}
	github := "host=github.com\nusername=x-access-token\npassword=github_pat_ONE\npassword_expiry_utc=1820491200\n"
	ghe := "host=ghe.example.com\nusername=x-access-token\npassword=ghe_TWO\n"
	gitlab := "host=gitlab.com\nusername=oauth2\npassword=glpat_THREE\n"
	cases := []struct{ name, content, want string }{
		{"no file", "", "token=unset host=unset args=pr create --fill"},
		{"github only", github, "token=github_pat_ONE host=unset args=pr create --fill"},
		{"self-hosted only", ghe, "token=ghe_TWO host=ghe.example.com args=pr create --fill"},
		{"github among others", gitlab + "\n" + github + "\n" + ghe, "token=github_pat_ONE host=unset args=pr create --fill"},
		{"several without github", gitlab + "\n" + ghe, "token=unset host=unset args=pr create --fill"},
		{"no trailing newline", strings.TrimSuffix(github, "\n"), "token=github_pat_ONE host=unset args=pr create --fill"},
	}
	for _, tc := range cases {
		if got := run(tc.content); got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.name, got, tc.want)
		}
	}
}

// Review finding B3: a sandbox paused across a rotation ran on with the old
// token after unpause, because every restage skips a paused runtime and
// nothing re-staged on unpause.
func TestUnpauseRestagesTheGitCredentialRotatedMeanwhile(t *testing.T) {
	h := newGitCredHarness(t)
	ctx := context.Background()
	expires := time.Now().Add(300 * 24 * time.Hour).UTC().Truncate(time.Second)
	gh, err := h.auth.Add(ctx, auth.AddRequest{Alias: "gh-work", Kind: auth.TypeGitForge, GitForge: gitForgeSpec(expires, "contents=write"), Secret: []byte("github_pat_FAKE_ONE")})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.auth.Add(ctx, auth.AddRequest{Alias: "claude-work", Kind: auth.TypeClaudeSubscription, Secret: []byte("FAKE-TOKEN-WORK")}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.projects.Add(ctx, "company-product", "work"); err != nil {
		t.Fatal(err)
	}
	if _, err := h.projects.Allow(ctx, "company-product", "", "gh-work", false); err != nil {
		t.Fatal(err)
	}
	if _, err := h.projects.Allow(ctx, "company-product", "fakeauth", "claude-work", true); err != nil {
		t.Fatal(err)
	}
	h.createAuth("demo", "company-product")
	started, err := h.svc.Start(h.ctx, h.oc(), "demo", StartOptions{NoAgent: true})
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	if _, err := h.svc.Pause(h.ctx, h.oc(), "demo"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := h.auth.Import(ctx, "gh-work", []byte("github_pat_FAKE_TWO")); err != nil {
		t.Fatal(err)
	}
	res, err := h.svc.RestageGitCredentials(h.ctx, h.oc(), gh.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Sandboxes) != 0 || len(res.Errors) != 1 || !strings.Contains(res.Errors[0], "paused") {
		t.Fatalf("a paused sandbox must be named, not silently skipped: %+v", res)
	}
	doc, _ := h.runtimeState(started, "git-credential")
	if !strings.Contains(doc.(string), "FAKE_ONE") {
		t.Fatalf("the frozen runtime still holds the old token: %s", doc)
	}
	if _, err := h.svc.Unpause(h.ctx, h.oc(), "demo"); err != nil {
		t.Fatal(err)
	}
	doc, _ = h.runtimeState(started, "git-credential")
	if !strings.Contains(doc.(string), "password=github_pat_FAKE_TWO") || strings.Contains(doc.(string), "FAKE_ONE") {
		t.Fatalf("unpause must re-stage the rotated token: %s", doc)
	}
}
