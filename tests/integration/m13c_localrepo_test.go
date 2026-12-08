//go:build integration

package integration

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/darkodemic/smith/internal/controlapi"
	"github.com/darkodemic/smith/internal/gitenv"
	"github.com/darkodemic/smith/internal/sandbox"
)

// runIn runs one smith command in dir, with the managed SSH files at their
// absolute paths when ssh is set. The operator's SSH agent is left out, so a
// key held there is never asked for during a test run.
func (c *transferCLI) runIn(dir string, ssh bool, args ...string) (string, string, int) {
	c.t.Helper()
	if ssh {
		args = append(args, "--identity", c.identity, "--known-hosts", c.knownHosts, "--config-file", c.sshConfig)
	}
	cmd := exec.Command(c.bin, append([]string{"--config", c.config}, args...)...)
	cmd.Dir = dir
	var env []string
	for _, e := range gitenv.Environ() {
		if !strings.HasPrefix(e, "SSH_AUTH_SOCK=") {
			env = append(env, e)
		}
	}
	cmd.Env = append(env, "HOME="+c.home, "XDG_CONFIG_HOME="+filepath.Join(c.home, ".config"), "XDG_STATE_HOME="+filepath.Join(c.home, ".local", "state"),
		"SMITH_REMOTES="+filepath.Join(c.home, ".config", "smith", "remotes.yaml"),
		"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	err := cmd.Run()
	code := 0
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		code = ee.ExitCode()
	} else if err != nil {
		c.t.Fatalf("smith %v: %v", args, err)
	}
	return out.String(), errOut.String(), code
}

func (c *transferCLI) mustRunIn(dir string, ssh bool, args ...string) (string, string) {
	c.t.Helper()
	out, errOut, code := c.runIn(dir, ssh, args...)
	if code != 0 {
		c.t.Fatalf("smith %s: exit %d\nstdout: %s\nstderr: %s", strings.Join(args, " "), code, out, errOut)
	}
	return out, errOut
}

func hostGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(gitenv.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=op", "GIT_AUTHOR_EMAIL=op@example.invalid", "GIT_COMMITTER_NAME=op", "GIT_COMMITTER_EMAIL=op@example.invalid")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// TestIntegrationM13cLocalRepositoryThroughUp is ADR-0019 on the real
// image: a checkout without an origin, with a second branch and an
// uncommitted change, arrives in /workspace through the sandbox's sshd
// before the agent starts; the agent's commit comes back with `smith fetch`
// without touching the local branch; and `destroy --purge` refuses a sandbox
// whose last commit never came back until a fetch of the stopped sandbox.
func TestIntegrationM13cLocalRepositoryThroughUp(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed on this host")
	}
	h := newHarnessWith(t, harnessOptions{interactive: true})
	cli := newTransferCLI(t, h)

	work := filepath.Join(t.TempDir(), "demo")
	if err := os.MkdirAll(work, 0o755); err != nil {
		t.Fatal(err)
	}
	hostGit(t, work, "init", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(work, "README.md"), []byte("local\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	hostGit(t, work, "add", ".")
	hostGit(t, work, "commit", "-q", "-m", "first")
	hostGit(t, work, "branch", "feature")
	if err := os.WriteFile(filepath.Join(work, "README.md"), []byte("local, changed\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	cli.mustRunIn(work, false, "project", "add", "demo")
	cli.mustRunIn(work, false, "project", "use", "demo")
	cli.mustRunIn(work, false, "project", "set", "demo", "--agent", "fake")
	_, errOut := cli.mustRunIn(work, true, "up", "--no-attach", "--task", "hello from local")
	if !strings.Contains(errOut, "✓ transferred demo") || !strings.Contains(errOut, "✓ agent started (fake, new conversation, task handed over)") {
		t.Fatalf("up stderr:\n%s", errOut)
	}
	var info sandbox.SandboxInfo
	h.mustCall(controlapi.MethodSandboxInspect, controlapi.NameParams{Name: "demo-1"}, &info)
	if info.Agent == nil || info.Agent.ObservedAgentState != string(sandbox.AgentRunning) {
		t.Fatalf("agent after up = %+v", info.Agent)
	}
	if got := shellOut(t, h, info, "cd /workspace/demo && git symbolic-ref --short HEAD && git branch --format='%(refname:short)' | tr '\\n' ' ' && cat README.md && git status --porcelain"); got != "main\nfeature main local, changed\n M README.md" {
		t.Fatalf("sandbox repository = %q", got)
	}
	if got := shellOut(t, h, info, "stat -c '%U' /workspace/demo/.git"); got != "dev" {
		t.Fatalf("repository owner = %q", got)
	}
	if got := shellOut(t, h, info, "cat /home/dev/.smith-fake-agent/"+info.Agent.NativeSessionID+"/task"); got != "hello from local" {
		t.Fatalf("task seen by the agent = %q", got)
	}

	// The agent commits; fetch brings it back beside the local branch.
	shellOut(t, h, info, "cd /workspace/demo && git -c user.name=agent -c user.email=agent@example.invalid commit -qam 'agent change'")
	_, errOut = cli.mustRunIn(work, true, "fetch", "1")
	if !strings.Contains(errOut, "smith-demo-1/feature, smith-demo-1/main") {
		t.Fatalf("fetch output = %s", errOut)
	}
	if got := hostGit(t, work, "log", "-1", "--format=%s", "refs/remotes/smith-demo-1/main"); got != "agent change" {
		t.Fatalf("fetched main = %q", got)
	}
	if hostGit(t, work, "log", "-1", "--format=%s", "main") != "first" || hostGit(t, work, "remote") != "" ||
		!strings.Contains(hostGit(t, work, "status", "--porcelain"), "M README.md") {
		t.Fatal("fetch must not move the local branch, add a remote or touch the working tree")
	}

	// A commit that never came back blocks the purge of the stopped
	// sandbox; a fetch of the stopped sandbox (started without its agent and
	// stopped again) clears it.
	shellOut(t, h, info, "cd /workspace/demo && echo more >> README.md && git -c user.name=agent -c user.email=agent@example.invalid commit -qam 'agent again'")
	cli.mustRunIn(work, false, "stop", "1")
	if _, errOut, code := cli.runIn(work, false, "destroy", "1", "--purge", "--yes"); code == 0 || !strings.Contains(errOut, "smith fetch 1") {
		t.Fatalf("purge with unfetched work: exit %d\n%s", code, errOut)
	}
	_, errOut = cli.mustRunIn(work, true, "fetch", "1")
	if !strings.Contains(errOut, "✓ started demo-1 without its agent") || !strings.Contains(errOut, "✓ stopped demo-1 again") {
		t.Fatalf("fetch of a stopped sandbox:\n%s", errOut)
	}
	if got := hostGit(t, work, "log", "-1", "--format=%s", "refs/remotes/smith-demo-1/main"); got != "agent again" {
		t.Fatalf("fetched main after stop = %q", got)
	}
	h.mustCall(controlapi.MethodSandboxInspect, controlapi.NameParams{Name: "demo-1"}, &info)
	if info.Sandbox.ObservedRuntimeState != string(sandbox.RuntimeStopped) {
		t.Fatalf("fetch must stop the sandbox it started: %s", info.Sandbox.ObservedRuntimeState)
	}
	cli.mustRunIn(work, false, "destroy", "1", "--purge", "--yes")
}

// TestIntegrationM13dFolderWithoutGitThroughUp is ADR-0019 section 9 (B-b)
// on the real image: a bound folder without git arrives over SFTP with
// .gitignore applied and the exec bit kept, the sandbox side computes the
// same content IDs with its own git, stop records what the agent changed,
// the purge refuses it, and fetch writes the sandbox state next to the
// folder without touching the original.
func TestIntegrationM13dFolderWithoutGitThroughUp(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed on this host")
	}
	h := newHarnessWith(t, harnessOptions{interactive: true})
	cli := newTransferCLI(t, h)

	work := filepath.Join(t.TempDir(), "notes")
	files := map[string]string{"README.md": "local\n", "run.sh": "#!/bin/sh\necho hi\n", ".gitignore": "build/\n", "build/out.bin": "ignored\n", "sub/dir/file.txt": "deep\n"}
	for p, c := range files {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(work, p)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(work, p), []byte(c), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chmod(filepath.Join(work, "run.sh"), 0o755); err != nil {
		t.Fatal(err)
	}

	cli.mustRunIn(work, false, "project", "add", "notes")
	cli.mustRunIn(work, false, "project", "use", "notes")
	cli.mustRunIn(work, false, "project", "set", "notes", "--agent", "fake")
	_, errOut := cli.mustRunIn(work, true, "up", "--no-attach")
	if !strings.Contains(errOut, "✓ transferred notes (4 files") {
		t.Fatalf("up stderr:\n%s", errOut)
	}
	var info sandbox.SandboxInfo
	h.mustCall(controlapi.MethodSandboxInspect, controlapi.NameParams{Name: "notes-1"}, &info)
	got := shellOut(t, h, info, "cd /workspace/notes && find . -type f -printf '%u %m %p\\n' | sort")
	want := "dev 644 ./.gitignore\ndev 644 ./README.md\ndev 644 ./sub/dir/file.txt\ndev 755 ./run.sh"
	if got != want {
		t.Fatalf("sandbox folder:\n%s\nwant\n%s", got, want)
	}

	// The agent works. The check before stop runs with the default SSH
	// file locations, which ssh resolves through the passwd home rather than
	// this test's HOME, so here it cannot compare and leaves the sandbox
	// unverified; the purge refuses either way, and the fetch of the
	// stopped sandbox runs the comparison in the sandbox for real (the CLI
	// test covers the note stop prints).
	shellOut(t, h, info, "cd /workspace/notes && echo changed > README.md && echo new > new.md && rm run.sh && mkdir -p build && echo x > build/tmp")
	cli.mustRunIn(work, false, "stop", "1")
	if _, errOut, code := cli.runIn(work, false, "destroy", "1", "--purge", "--yes"); code == 0 || !strings.Contains(errOut, "smith fetch 1") {
		t.Fatalf("purge with unfetched work: exit %d\n%s", code, errOut)
	}

	_, errOut = cli.mustRunIn(work, true, "fetch", "1")
	dest := work + ".smith-notes-1"
	if !strings.Contains(errOut, "✓ fetched notes into") || !strings.Contains(errOut, "1 changed, 1 new, 1 deleted · 2 downloaded, 2 copied locally") || !strings.Contains(errOut, "diff -ru") {
		t.Fatalf("fetch stderr:\n%s", errOut)
	}
	for p, wantContent := range map[string]string{"README.md": "changed\n", "new.md": "new\n", "sub/dir/file.txt": "deep\n", ".gitignore": "build/\n"} {
		if b, err := os.ReadFile(filepath.Join(dest, p)); err != nil || string(b) != wantContent {
			t.Fatalf("fetched %s = %q %v", p, b, err)
		}
	}
	for _, p := range []string{"run.sh", "build"} {
		if _, err := os.Stat(filepath.Join(dest, p)); !os.IsNotExist(err) {
			t.Fatalf("%s must not come back", p)
		}
	}
	if b, _ := os.ReadFile(filepath.Join(work, "README.md")); string(b) != "local\n" {
		t.Fatal("fetch touched the original folder")
	}
	cli.mustRunIn(work, false, "destroy", "1", "--purge", "--yes")
}
