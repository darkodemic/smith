package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/darkodemic/smith/internal/gitenv"
	"github.com/darkodemic/smith/internal/localrepo"
	"github.com/darkodemic/smith/internal/sandbox"
)

// localSeams records what the local repository transfer would run: the
// host git runs for real except push and fetch, which need the sandbox's
// sshd, and ssh is answered by the test. The real push and fetch through a
// sandbox are covered by the integration test on the development daemon.
type localSeams struct {
	mu      sync.Mutex
	scripts []string
	pushes  [][]string
	fetches [][]string
	// status is what the sandbox reports for StatusScript; sshErr fails
	// every ssh call.
	status string
	sshErr error
}

func (s *localSeams) git(ctx context.Context, dir string, env []string, stdin io.Reader, args ...string) (string, error) {
	// The subcommand may follow `-c key=value` configuration pairs.
	sub := ""
	for i := 0; i < len(args); i++ {
		if args[i] == "-c" {
			i++
			continue
		}
		sub = args[i]
		break
	}
	if sub == "push" || sub == "fetch" {
		s.mu.Lock()
		defer s.mu.Unlock()
		if sub == "push" {
			s.pushes = append(s.pushes, append([]string{dir}, args...))
		} else {
			s.fetches = append(s.fetches, append([]string{dir}, args...))
		}
		if !strings.HasPrefix(strings.Join(env, " "), "GIT_SSH_COMMAND=") {
			return "", &localrepo.GitError{Args: args, Message: "no GIT_SSH_COMMAND"}
		}
		return "", nil
	}
	return localrepo.ExecGit(ctx, dir, append([]string{"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1"}, env...), stdin, args...)
}

func (s *localSeams) ssh(_ context.Context, argv []string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.sshErr != nil {
		return "", s.sshErr
	}
	script := argv[len(argv)-1]
	s.scripts = append(s.scripts, script)
	if strings.Contains(script, "for-each-ref") {
		return s.status, nil
	}
	return "", nil
}

// runLocal runs the CLI with the seams in place.
func (h *cliHarness) runLocal(s *localSeams, args ...string) (string, string, error) {
	h.t.Helper()
	var out, errOut bytes.Buffer
	app := newApp(&out, &errOut)
	app.stdin = strings.NewReader("")
	app.gitFn, app.sshRunFn = s.git, s.ssh
	app.execFn = func([]string) error { return nil }
	root := app.rootCommand()
	root.SetArgs(append([]string{"--config", h.configPath}, args...))
	err := root.Execute()
	return out.String(), errOut.String(), err
}

func gitIn(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(gitenv.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// TestUpTransfersTheBoundFolderAndProtectsTheWork covers ADR-0019 through
// the CLI: up starts without the agent, prepares, pushes the whole repository
// with the uncommitted changes and checks out the branch before the agent
// starts; stop records what never came back; destroy --purge refuses it
// until fetch brings it back or --discard-unfetched is given.
func TestUpTransfersTheBoundFolderAndProtectsTheWork(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	h := newCLIHarness(t)
	pub := writeDeviceKey(t, filepath.Join(h.home, ".ssh"), "id_ed25519_smith")
	work := filepath.Join(h.home, "Projects", "app")
	if err := os.MkdirAll(work, 0o700); err != nil {
		t.Fatal(err)
	}
	gitIn(t, work, "init", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(work, "main.go"), []byte("package main\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	gitIn(t, work, "add", ".")
	gitIn(t, work, "commit", "-q", "-m", "first")
	if err := os.WriteFile(filepath.Join(work, "main.go"), []byte("package main // changed\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(work, ".env"), []byte("TOKEN=x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	head := gitIn(t, work, "rev-parse", "HEAD")
	contextSeams(t, work, false)
	h.mustRun("project", "add", "app")
	h.mustRun("project", "use", "app")
	h.mustRun("project", "set", "app", "--agent", "fake")
	h.mustRun("access", "key", "add", "laptop", pub, "--all-sandboxes")

	s := &localSeams{}
	_, errOut, err := h.runLocal(s, "up", "--no-attach", "--task", "look at the code")
	if err != nil {
		t.Fatalf("up: %v\n%s", err, errOut)
	}
	for _, want := range []string{"✓ runtime started, SSH ready", "! app: .env looks like a credential and stays local (no terminal to confirm)", "✓ transferred app",
		"branch main · 1 uncommitted · 1 untracked · no origin · from ~/Projects/app", "✓ agent started (fake, new conversation, task handed over)", "smith fetch 1     bring the agent's work home"} {
		if !strings.Contains(errOut, want) {
			t.Fatalf("up stderr lacks %q:\n%s", want, errOut)
		}
	}
	if len(s.scripts) != 2 || !strings.Contains(s.scripts[0], "git init -q") || !strings.Contains(s.scripts[0], "receive.denyCurrentBranch updateInstead") ||
		!strings.Contains(s.scripts[1], "git checkout -q -f 'main'") || !strings.Contains(s.scripts[1], "git read-tree -u --reset refs/smith/wip") {
		t.Fatalf("sandbox scripts = %q", s.scripts)
	}
	if len(s.pushes) != 1 || s.pushes[0][0] != work {
		t.Fatalf("pushes = %v", s.pushes)
	}
	push := strings.Join(s.pushes[0], " ")
	if !strings.Contains(push, "smith-app-1:/workspace/app +refs/heads/*:refs/heads/* +refs/tags/*:refs/tags/* +refs/remotes/*:refs/remotes/* ^refs/remotes/*/HEAD +") ||
		!strings.Contains(push, ":refs/smith/wip") {
		t.Fatalf("push = %s", push)
	}
	var info sandbox.SandboxInfo
	h.runJSON(&info, "inspect", "1")
	if info.Agent == nil || info.Agent.ObservedAgentState != string(sandbox.AgentRunning) || info.Task == nil || info.Task.HandedAt == nil {
		t.Fatalf("after up the agent must run with the task handed over: agent %+v task %+v", info.Agent, info.Task)
	}
	if status := gitIn(t, work, "status", "--porcelain"); !strings.Contains(status, "M main.go") || !strings.Contains(status, "?? .env") {
		t.Fatalf("the local checkout must be untouched: %q", status)
	}

	// The agent committed something the local checkout lacks: stop records
	// it and the purge refuses.
	s.status = "0123456789abcdef0123456789abcdef01234567 main\n--smith-status--\n0\n"
	if _, errOut, err := h.runLocal(s, "stop", "1"); err != nil || !strings.Contains(errOut, "! app-1 holds work that is not local yet: app: main; `smith fetch 1` brings it back") {
		t.Fatalf("stop: %v\n%s", err, errOut)
	}
	if _, _, err := h.runLocal(s, "destroy", "1", "--purge", "--yes"); err == nil || !strings.Contains(err.Error(), "holds work that is not local yet: app: main") {
		t.Fatalf("purge with unfetched work = %v", err)
	}

	// fetch starts the stopped sandbox without its agent, fetches into
	// refs/remotes/smith-app-1/, checks, and stops it again.
	s.status = head + " main\n--smith-status--\n0\n"
	out, errOut, err := h.runLocal(s, "fetch", "1")
	if err != nil {
		t.Fatalf("fetch: %v\n%s", err, errOut)
	}
	if !strings.Contains(errOut, "✓ started app-1 without its agent") || !strings.Contains(errOut, "✓ fetched app into ~/Projects/app") ||
		!strings.Contains(errOut, "smith-app-1/main") || !strings.Contains(errOut, "✓ stopped app-1 again") {
		t.Fatalf("fetch output:\n%s\n%s", out, errOut)
	}
	if len(s.fetches) != 1 || !strings.Contains(strings.Join(s.fetches[0], " "), "smith-app-1:/workspace/app +refs/heads/*:refs/remotes/smith-app-1/*") {
		t.Fatalf("fetches = %v", s.fetches)
	}
	h.runJSON(&info, "inspect", "1")
	if info.Sandbox.ObservedRuntimeState != string(sandbox.RuntimeStopped) {
		t.Fatalf("fetch must stop the sandbox it started: %s", info.Sandbox.ObservedRuntimeState)
	}
	if _, errOut, err := h.runLocal(s, "destroy", "1", "--purge", "--yes"); err != nil {
		t.Fatalf("purge after fetch: %v\n%s", err, errOut)
	}
	st, err := localrepo.LoadState(localrepo.DefaultStatePath())
	if err != nil || len(st.Sandboxes) != 0 {
		t.Fatalf("the record must go with the purge: %+v %v", st, err)
	}

	// A check that could not run leaves the sandbox unverified: the purge
	// asks for a fetch, and --discard-unfetched overrides it.
	if _, errOut, err := h.runLocal(s, "up", "--no-attach"); err != nil {
		t.Fatalf("second up: %v\n%s", err, errOut)
	}
	s.sshErr = os.ErrDeadlineExceeded
	if _, errOut, err := h.runLocal(s, "stop", "1"); err != nil || !strings.Contains(errOut, "could not compare app-1 with ~/Projects/app") {
		t.Fatalf("stop without ssh: %v\n%s", err, errOut)
	}
	if _, _, err := h.runLocal(s, "destroy", "1", "--purge", "--yes"); err == nil || !strings.Contains(err.Error(), "was not compared with it since the sandbox last ran") {
		t.Fatalf("purge of an unverified sandbox = %v", err)
	}
	if _, errOut, err := h.runLocal(s, "destroy", "1", "--purge", "--yes", "--discard-unfetched"); err != nil {
		t.Fatalf("purge with --discard-unfetched: %v\n%s", err, errOut)
	}
}

// TestFetchRefusesASandboxWithoutLocalRepositories: only up in a bound
// folder records the checkouts a fetch goes back to.
func TestFetchRefusesASandboxWithoutLocalRepositories(t *testing.T) {
	h := newCLIHarness(t)
	writeDeviceKey(t, filepath.Join(h.home, ".ssh"), "id_ed25519_smith")
	h.mustRun("create", "plain", "--agent", "fake")
	if _, _, err := h.runLocal(&localSeams{}, "fetch", "plain"); err == nil || !strings.Contains(err.Error(), "was not created from a local folder") {
		t.Fatalf("fetch of a plain sandbox = %v", err)
	}
}

// folderSeams is a sandbox on disk for the transfer of a folder without
// git: sftp batches are applied to root, and the folder status script runs
// for real with /workspace mapped under root.
type folderSeams struct {
	root    string
	batches []string
}

func (s *folderSeams) remote(p string) string { return filepath.Join(s.root, filepath.FromSlash(p)) }

func (s *folderSeams) sftp(_ context.Context, _ []string, batch string, lim sftpLimits) ([]byte, []byte, error) {
	s.batches = append(s.batches, batch)
	var out strings.Builder
	for _, line := range strings.Split(strings.TrimSpace(batch), "\n") {
		fmt.Fprintf(&out, "sftp> %s\n", line)
		if lim.OnLine != nil {
			lim.OnLine("sftp> " + line)
		}
		verb, rest, _ := strings.Cut(strings.TrimPrefix(line, "-"), " ")
		args := splitQuoted(rest)
		var err error
		switch verb {
		case "mkdir":
			err = os.MkdirAll(s.remote(args[0]), 0o755)
		case "put":
			var data []byte
			if data, err = os.ReadFile(args[0]); err == nil {
				err = os.WriteFile(s.remote(args[1]), data, 0o600)
			}
		case "chmod":
			var mode uint64
			if mode, err = strconv.ParseUint(args[0], 8, 32); err == nil {
				err = os.Chmod(s.remote(args[1]), os.FileMode(mode))
			}
		case "get":
			var data []byte
			if data, err = os.ReadFile(s.remote(args[0])); err == nil {
				err = os.WriteFile(args[1], data, 0o644)
			}
		default:
			err = errors.New("unknown command " + verb)
		}
		if err != nil {
			return []byte(out.String()), []byte(err.Error()), err
		}
	}
	return []byte(out.String()), nil, nil
}

func (s *folderSeams) ssh(_ context.Context, argv []string) (string, error) {
	script := strings.ReplaceAll(argv[len(argv)-1], "'/workspace/", "'"+s.remote("/workspace")+"/")
	cmd := exec.Command("/bin/sh", "-c", script)
	cmd.Env = append(gitenv.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
	out, err := cmd.Output()
	return string(out), err
}

func (h *cliHarness) runFolder(s *folderSeams, args ...string) (string, error) {
	h.t.Helper()
	var out, errOut bytes.Buffer
	app := newApp(&out, &errOut)
	app.stdin = strings.NewReader("")
	app.gitFn = (&localSeams{}).git
	app.sshRunFn, app.sftpFn = s.ssh, s.sftp
	app.execFn = func([]string) error { return nil }
	root := app.rootCommand()
	root.SetArgs(append([]string{"--config", h.configPath}, args...))
	err := root.Execute()
	return out.String() + errOut.String(), err
}

// TestUpTransfersAFolderWithoutGitAndFetchesItBack covers ADR-0019 section
// 9 (B-b): a bound folder without git is uploaded with .gitignore applied
// and the exec bit kept, stop records what the agent changed, the purge
// refuses until fetch writes the sandbox state next to the folder, and the
// original folder is never touched.
func TestUpTransfersAFolderWithoutGitAndFetchesItBack(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	h := newCLIHarness(t)
	pub := writeDeviceKey(t, filepath.Join(h.home, ".ssh"), "id_ed25519_smith")
	work := filepath.Join(h.home, "Projects", "notes")
	for p, c := range map[string]string{"README.md": "hello\n", "run.sh": "#!/bin/sh\n", ".gitignore": "build/\n", "build/out.bin": "big\n", ".env": "TOKEN=x\n"} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(work, p)), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(work, p), []byte(c), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chmod(filepath.Join(work, "run.sh"), 0o700); err != nil {
		t.Fatal(err)
	}
	contextSeams(t, work, false)
	h.mustRun("project", "add", "notes")
	h.mustRun("project", "use", "notes")
	h.mustRun("project", "set", "notes", "--agent", "fake")
	h.mustRun("access", "key", "add", "laptop", pub, "--all-sandboxes")

	s := &folderSeams{root: t.TempDir()}
	errOut, err := h.runFolder(s, "up", "--no-attach")
	if err != nil {
		t.Fatalf("up: %v\n%s", err, errOut)
	}
	for _, want := range []string{"! notes: .env looks like a credential and stays local (no terminal to confirm)", "✓ transferred notes (3 files, ", "folder without git · from ~/Projects/notes", "smith fetch 1"} {
		if !strings.Contains(errOut, want) {
			t.Fatalf("up stderr lacks %q:\n%s", want, errOut)
		}
	}
	box := s.remote("/workspace/notes")
	modes := map[string]os.FileMode{}
	_ = filepath.WalkDir(box, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			info, _ := d.Info()
			rel, _ := filepath.Rel(box, p)
			modes[rel] = info.Mode().Perm()
		}
		return nil
	})
	if len(modes) != 3 || modes["README.md"] != 0o644 || modes["run.sh"] != 0o755 || modes[".gitignore"] != 0o644 {
		t.Fatalf("sandbox folder = %v", modes)
	}

	// The agent edits, adds and deletes; stop records it and purge refuses.
	if err := os.WriteFile(filepath.Join(box, "README.md"), []byte("hello, changed\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(box, "docs"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(box, "docs", "new.md"), []byte("new\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(box, "run.sh")); err != nil {
		t.Fatal(err)
	}
	if errOut, err := h.runFolder(s, "stop", "1"); err != nil || !strings.Contains(errOut, "holds work that is not local yet: notes: 1 changed, 1 new, 1 deleted") {
		t.Fatalf("stop: %v\n%s", err, errOut)
	}
	if _, err := h.runFolder(s, "destroy", "1", "--purge", "--yes"); err == nil || !strings.Contains(err.Error(), "notes: 1 changed, 1 new, 1 deleted") {
		t.Fatalf("purge with unfetched work = %v", err)
	}

	// fetch writes the sandbox state next to the folder and leaves the
	// original alone; then the purge goes through.
	errOut, err = h.runFolder(s, "fetch", "1")
	if err != nil {
		t.Fatalf("fetch: %v\n%s", err, errOut)
	}
	dest := work + ".smith-notes-1"
	if !strings.Contains(errOut, "✓ fetched notes into ~/Projects/notes.smith-notes-1") || !strings.Contains(errOut, "1 changed, 1 new, 1 deleted · 2 downloaded, 1 copied locally") ||
		!strings.Contains(errOut, "diff -ru ~/Projects/notes ~/Projects/notes.smith-notes-1") {
		t.Fatalf("fetch output:\n%s", errOut)
	}
	if b, _ := os.ReadFile(filepath.Join(dest, "README.md")); string(b) != "hello, changed\n" {
		t.Fatalf("fetched README.md = %q", b)
	}
	if _, err := os.Stat(filepath.Join(dest, "docs", "new.md")); err != nil {
		t.Fatal("the new file did not come back")
	}
	if _, err := os.Stat(filepath.Join(dest, "run.sh")); !os.IsNotExist(err) {
		t.Fatal("a file the agent deleted came back")
	}
	if info, err := os.Stat(filepath.Join(dest, "docs", "new.md")); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("fetched files must be private and not executable: %v", info.Mode())
	}
	if b, _ := os.ReadFile(filepath.Join(work, "README.md")); string(b) != "hello\n" {
		t.Fatal("fetch touched the original folder")
	}
	// A second fetch with nothing new says so and keeps the directory.
	if errOut, err := h.runFolder(s, "fetch", "1"); err != nil || !strings.Contains(errOut, "notes: no changes since the last fetch (~/Projects/notes.smith-notes-1)") {
		t.Fatalf("second fetch: %v\n%s", err, errOut)
	}
	if errOut, err := h.runFolder(s, "destroy", "1", "--purge", "--yes"); err != nil {
		t.Fatalf("purge after fetch: %v\n%s", err, errOut)
	}
}
