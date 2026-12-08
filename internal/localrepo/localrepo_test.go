package localrepo

import (
	"bytes"
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/darkodemic/smith/internal/gitenv"
)

// These tests drive the real git: the transfer is git plumbing end to end,
// and a fake would only test the fake. A local directory stands in for the
// sandbox repository, the scripts run under /bin/sh, and the push goes to
// the directory's path instead of the SSH alias.

func needGit(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
}

func run(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := ExecGit(context.Background(), dir, append([]string{"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1"}, snapshotIdentity...), nil, args...)
	if err != nil {
		t.Fatalf("git %v: %v", args, err)
	}
	return strings.TrimSpace(out)
}

func write(t *testing.T, p, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func sh(t *testing.T, script string) {
	t.Helper()
	cmd := exec.Command("/bin/sh", "-c", script)
	cmd.Env = append(gitenv.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("script failed: %v\n%s\n--- script ---\n%s", err, out, script)
	}
}

// isolated is a Runner without the operator's global git configuration.
func isolated(ctx context.Context, dir string, env []string, stdin io.Reader, args ...string) (string, error) {
	return ExecGit(ctx, dir, append([]string{"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1"}, env...), stdin, args...)
}

// newLocal makes a checkout with history on two branches, a tag, and
// uncommitted work of every kind on the current branch.
func newLocal(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "demo")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	run(t, dir, "init", "-q", "-b", "main")
	write(t, filepath.Join(dir, "README.md"), "hello\n")
	write(t, filepath.Join(dir, "gone.txt"), "to be deleted\n")
	write(t, filepath.Join(dir, ".gitignore"), "node_modules/\n")
	run(t, dir, "add", ".")
	run(t, dir, "commit", "-q", "-m", "first")
	run(t, dir, "tag", "v1")
	run(t, dir, "checkout", "-q", "-b", "feature/x")
	write(t, filepath.Join(dir, "feature.txt"), "feature\n")
	run(t, dir, "add", "feature.txt")
	run(t, dir, "commit", "-q", "-m", "feature")
	// Uncommitted: a modified file, a deleted file, a staged new file, an
	// untracked file, an untracked secret and an ignored directory.
	write(t, filepath.Join(dir, "README.md"), "hello, changed\n")
	if err := os.Remove(filepath.Join(dir, "gone.txt")); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(dir, "staged.txt"), "staged\n")
	run(t, dir, "add", "staged.txt")
	write(t, filepath.Join(dir, "notes/todo.md"), "todo\n")
	write(t, filepath.Join(dir, ".env"), "TOKEN=x\n")
	write(t, filepath.Join(dir, "node_modules/big.js"), "ignored\n")
	return dir
}

func TestInspectReadsBranchHeadAndUncommittedWork(t *testing.T) {
	needGit(t)
	ctx := context.Background()
	dir := newLocal(t)
	c, err := Inspect(ctx, isolated, dir)
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(c.Dirty)
	sort.Strings(c.Untracked)
	if c.Name != "demo" || c.Branch != "feature/x" || c.Head != run(t, dir, "rev-parse", "HEAD") || c.Origin != "" {
		t.Fatalf("checkout = %+v", c)
	}
	if !reflect.DeepEqual(c.Dirty, []string{"README.md", "gone.txt", "staged.txt"}) {
		t.Fatalf("dirty = %v", c.Dirty)
	}
	if !reflect.DeepEqual(c.Untracked, []string{".env", "notes/todo.md"}) {
		t.Fatalf("untracked = %v (ignored files must not appear)", c.Untracked)
	}
}

// TestTransferReproducesTheLocalStateAndLeavesItUntouched is the core of
// ADR-0019: the sandbox copy has every branch and tag, the operator's branch
// checked out and the uncommitted changes in its working tree with the index
// at HEAD, while the operator's index, working tree and refs do not change.
func TestTransferReproducesTheLocalStateAndLeavesItUntouched(t *testing.T) {
	needGit(t)
	ctx := context.Background()
	dir := newLocal(t)
	indexPath := filepath.Join(dir, ".git", "index")
	indexBefore, _ := os.ReadFile(indexPath)
	statusBefore := run(t, dir, "status", "--porcelain")
	refsBefore := run(t, dir, "for-each-ref")

	c, err := Inspect(ctx, isolated, dir)
	if err != nil {
		t.Fatal(err)
	}
	wip, err := Snapshot(ctx, isolated, c, true, []string{"notes/todo.md"})
	if err != nil || wip == "" {
		t.Fatalf("snapshot = %q, %v", wip, err)
	}
	if indexAfter, _ := os.ReadFile(indexPath); !bytes.Equal(indexBefore, indexAfter) {
		t.Fatal("the snapshot changed the operator's index")
	}
	if got := run(t, dir, "status", "--porcelain"); got != statusBefore {
		t.Fatalf("the snapshot changed the working tree status:\n%s\nwas\n%s", got, statusBefore)
	}
	if got := run(t, dir, "for-each-ref"); got != refsBefore {
		t.Fatal("the snapshot changed the operator's refs")
	}

	workspace := t.TempDir()
	target := Target{Alias: "unused", Workspace: workspace, Name: c.Name}
	sh(t, PrepareScript(target, ""))
	if _, err := isolated(ctx, dir, nil, nil, append([]string{"push", "--quiet", "--no-verify", target.Dir()}, PushRefspecs(wip)...)...); err != nil {
		t.Fatal(err)
	}
	sh(t, FinishScript(target, c, true))

	sandbox := target.Dir()
	if got := run(t, sandbox, "symbolic-ref", "--short", "HEAD"); got != "feature/x" {
		t.Fatalf("sandbox branch = %q", got)
	}
	if got := run(t, sandbox, "for-each-ref", "--format=%(refname)", "refs/heads", "refs/tags", "refs/smith"); got != "refs/heads/feature/x\nrefs/heads/main\nrefs/tags/v1" {
		t.Fatalf("sandbox refs = %q (the wip ref must be gone)", got)
	}
	for p, want := range map[string]string{"README.md": "hello, changed\n", "staged.txt": "staged\n", "notes/todo.md": "todo\n", "feature.txt": "feature\n"} {
		if data, err := os.ReadFile(filepath.Join(sandbox, p)); err != nil || string(data) != want {
			t.Fatalf("sandbox %s = %q, %v", p, data, err)
		}
	}
	for _, absent := range []string{"gone.txt", ".env", "node_modules"} {
		if _, err := os.Stat(filepath.Join(sandbox, absent)); !os.IsNotExist(err) {
			t.Fatalf("sandbox must not have %s", absent)
		}
	}
	// The index is at HEAD: the changes show as uncommitted, like locally.
	status, err := isolated(ctx, sandbox, nil, nil, "status", "--porcelain")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{" M README.md", " D gone.txt", "?? notes/", "?? staged.txt"} {
		if !strings.Contains(status, want) {
			t.Fatalf("sandbox status lacks %q:\n%s", want, status)
		}
	}

	// The agent commits; `smith fetch` brings it back under its own
	// remote-tracking namespace, and Missing tracks what is not home yet.
	write(t, filepath.Join(sandbox, "agent.txt"), "agent work\n")
	run(t, sandbox, "add", "agent.txt")
	run(t, sandbox, "commit", "-q", "-m", "agent")
	stOut := runScript(t, StatusScript(target))
	st, err := ParseStatus(stOut)
	if err != nil {
		t.Fatal(err)
	}
	if st.Uncommitted == 0 || st.Branches["feature/x"] != run(t, sandbox, "rev-parse", "HEAD") {
		t.Fatalf("status = %+v", st)
	}
	if missing := Missing(ctx, isolated, dir, st); !reflect.DeepEqual(missing, []string{"feature/x"}) {
		t.Fatalf("missing before fetch = %v", missing)
	}
	if _, err := isolated(ctx, dir, nil, nil, "fetch", "--quiet", "--no-tags", sandbox, FetchRefspec("smith-demo-1")); err != nil {
		t.Fatal(err)
	}
	if got := run(t, dir, "log", "-1", "--format=%s", "refs/remotes/smith-demo-1/feature/x"); got != "agent" {
		t.Fatalf("fetched tip = %q", got)
	}
	if missing := Missing(ctx, isolated, dir, st); len(missing) != 0 {
		t.Fatalf("missing after fetch = %v", missing)
	}
	if got := run(t, dir, "symbolic-ref", "--short", "HEAD"); got != "feature/x" || run(t, dir, "status", "--porcelain") != statusBefore {
		t.Fatal("fetch must not move the operator's branch or touch the working tree")
	}
}

func runScript(t *testing.T, script string) string {
	t.Helper()
	cmd := exec.Command("/bin/sh", "-c", script)
	cmd.Env = append(gitenv.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("script failed: %v\n%s", err, out)
	}
	return string(out)
}

// TestTransferOverTheDaemonsClone covers a checkout with an origin: the
// daemon has cloned upstream already, the push goes on top of it (only the
// missing objects travel), the local branch and its unpushed commit win,
// and origin stays the HTTPS URL for the agent's pull request.
func TestTransferOverTheDaemonsClone(t *testing.T) {
	needGit(t)
	ctx := context.Background()
	root := t.TempDir()
	upstream := filepath.Join(root, "upstream.git")
	run(t, root, "init", "-q", "--bare", "-b", "main", upstream)
	seed := filepath.Join(root, "seed")
	run(t, root, "clone", "-q", upstream, seed)
	write(t, filepath.Join(seed, "a.txt"), "a\n")
	run(t, seed, "add", ".")
	run(t, seed, "commit", "-q", "-m", "upstream")
	run(t, seed, "push", "-q", "origin", "main")

	local := filepath.Join(root, "api")
	run(t, root, "clone", "-q", upstream, local)
	write(t, filepath.Join(local, "b.txt"), "local only\n")
	run(t, local, "add", ".")
	run(t, local, "commit", "-q", "-m", "not pushed")

	workspace := filepath.Join(root, "workspace")
	run(t, root, "clone", "-q", upstream, filepath.Join(workspace, "api"))

	c, err := Inspect(ctx, isolated, local)
	if err != nil {
		t.Fatal(err)
	}
	target := Target{Alias: "unused", Workspace: workspace, Name: "api"}
	sh(t, PrepareScript(target, "https://github.com/example/api.git"))
	if _, err := isolated(ctx, local, nil, nil, append([]string{"push", "--quiet", "--no-verify", target.Dir()}, PushRefspecs("")...)...); err != nil {
		t.Fatal(err)
	}
	sh(t, FinishScript(target, c, false))
	sandbox := target.Dir()
	if got := run(t, sandbox, "log", "-1", "--format=%s"); got != "not pushed" {
		t.Fatalf("sandbox HEAD = %q", got)
	}
	if data, err := os.ReadFile(filepath.Join(sandbox, "b.txt")); err != nil || string(data) != "local only\n" {
		t.Fatalf("b.txt = %q, %v", data, err)
	}
	if got := run(t, sandbox, "remote", "get-url", "origin"); got != "https://github.com/example/api.git" {
		t.Fatalf("origin = %q", got)
	}
	if got := run(t, sandbox, "rev-parse", "refs/remotes/origin/main"); got != run(t, local, "rev-parse", "refs/remotes/origin/main") {
		t.Fatal("remote-tracking branches must match the local checkout")
	}
}

// TestTransferOfABranchWithoutCommits: a fresh `git init` with work that
// was never committed still arrives, on the same branch name.
func TestTransferOfABranchWithoutCommits(t *testing.T) {
	needGit(t)
	ctx := context.Background()
	dir := filepath.Join(t.TempDir(), "fresh")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	run(t, dir, "init", "-q", "-b", "trunk")
	write(t, filepath.Join(dir, "idea.txt"), "idea\n")
	run(t, dir, "add", "idea.txt")
	c, err := Inspect(ctx, isolated, dir)
	if err != nil {
		t.Fatal(err)
	}
	if c.Head != "" || c.Branch != "trunk" || len(c.Dirty) != 1 {
		t.Fatalf("checkout = %+v", c)
	}
	wip, err := Snapshot(ctx, isolated, c, true, nil)
	if err != nil || wip == "" {
		t.Fatalf("snapshot = %q, %v", wip, err)
	}
	target := Target{Alias: "unused", Workspace: t.TempDir(), Name: "fresh"}
	sh(t, PrepareScript(target, ""))
	if _, err := isolated(ctx, dir, nil, nil, append([]string{"push", "--quiet", "--no-verify", target.Dir()}, PushRefspecs(wip)...)...); err != nil {
		t.Fatal(err)
	}
	sh(t, FinishScript(target, c, true))
	if data, err := os.ReadFile(filepath.Join(target.Dir(), "idea.txt")); err != nil || string(data) != "idea\n" {
		t.Fatalf("idea.txt = %q, %v", data, err)
	}
	if got := run(t, target.Dir(), "symbolic-ref", "--short", "HEAD"); got != "trunk" {
		t.Fatalf("sandbox branch = %q", got)
	}
}

// TestSnapshotWhenGitTracksNothing: a fresh `git init` with only untracked
// files, and a checkout whose only tracked file was removed, both record
// their state; git tracks no file in either, which a ":/" pathspec refused.
func TestSnapshotWhenGitTracksNothing(t *testing.T) {
	needGit(t)
	ctx := context.Background()
	fresh := filepath.Join(t.TempDir(), "fresh")
	if err := os.MkdirAll(fresh, 0o755); err != nil {
		t.Fatal(err)
	}
	run(t, fresh, "init", "-q", "-b", "main")
	write(t, filepath.Join(fresh, "app.py"), "print(1)\n")
	c, err := Inspect(ctx, isolated, fresh)
	if err != nil {
		t.Fatal(err)
	}
	if c.Head != "" || len(c.Dirty) != 0 || len(c.Untracked) != 1 {
		t.Fatalf("checkout = %+v", c)
	}
	wip, err := Snapshot(ctx, isolated, c, true, c.Untracked)
	if err != nil || wip == "" {
		t.Fatalf("snapshot = %q, %v", wip, err)
	}
	if got := run(t, fresh, "show", wip+":app.py"); got != "print(1)" {
		t.Fatalf("app.py in the snapshot = %q", got)
	}

	emptied := filepath.Join(t.TempDir(), "emptied")
	if err := os.MkdirAll(emptied, 0o755); err != nil {
		t.Fatal(err)
	}
	run(t, emptied, "init", "-q", "-b", "main")
	write(t, filepath.Join(emptied, "a"), "a")
	run(t, emptied, "add", ".")
	run(t, emptied, "commit", "-q", "-m", "a")
	run(t, emptied, "rm", "-q", "a")
	c, err = Inspect(ctx, isolated, emptied)
	if err != nil {
		t.Fatal(err)
	}
	wip, err = Snapshot(ctx, isolated, c, true, nil)
	if err != nil || wip == "" {
		t.Fatalf("snapshot = %q, %v", wip, err)
	}
	if got := run(t, emptied, "ls-tree", "--name-only", wip); got != "" {
		t.Fatalf("the snapshot still holds %q", got)
	}
}

func TestSnapshotOfACleanCheckoutIsEmpty(t *testing.T) {
	needGit(t)
	dir := filepath.Join(t.TempDir(), "clean")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	run(t, dir, "init", "-q", "-b", "main")
	write(t, filepath.Join(dir, "a"), "a")
	run(t, dir, "add", ".")
	run(t, dir, "commit", "-q", "-m", "a")
	c, err := Inspect(context.Background(), isolated, dir)
	if err != nil {
		t.Fatal(err)
	}
	if wip, err := Snapshot(context.Background(), isolated, c, true, nil); err != nil || wip != "" {
		t.Fatalf("clean snapshot = %q, %v", wip, err)
	}
}

// TestSnapshotWithoutTrackedChangesCarriesOnlyTheNamedUntrackedFiles is
// `--no-dirty --include-untracked`: modified tracked files keep their
// committed content in the snapshot.
func TestSnapshotWithoutTrackedChangesCarriesOnlyTheNamedUntrackedFiles(t *testing.T) {
	needGit(t)
	ctx := context.Background()
	dir := newLocal(t)
	c, err := Inspect(ctx, isolated, dir)
	if err != nil {
		t.Fatal(err)
	}
	if wip, err := Snapshot(ctx, isolated, c, false, nil); err != nil || wip != "" {
		t.Fatalf("--no-dirty alone must record nothing: %q, %v", wip, err)
	}
	wip, err := Snapshot(ctx, isolated, c, false, []string{"notes/todo.md"})
	if err != nil || wip == "" {
		t.Fatalf("snapshot = %q, %v", wip, err)
	}
	if got := run(t, dir, "show", wip+":README.md"); got != "hello" {
		t.Fatalf("README.md in the snapshot = %q, want the committed content", got)
	}
	if got := run(t, dir, "show", wip+":notes/todo.md"); got != "todo" {
		t.Fatalf("notes/todo.md in the snapshot = %q", got)
	}
	if _, err := isolated(ctx, dir, nil, nil, "cat-file", "-e", wip+":gone.txt"); err != nil {
		t.Fatal("a deleted tracked file must stay in a --no-dirty snapshot")
	}
}

func TestParseStatusSkipsTheSourceOfARename(t *testing.T) {
	dirty, untracked := parseStatus("R  new.txt\x00old.txt\x00 M a.go\x00?? b.go\x00!! ignored\x00")
	if !reflect.DeepEqual(dirty, []string{"new.txt", "a.go"}) || !reflect.DeepEqual(untracked, []string{"b.go"}) {
		t.Fatalf("dirty %v, untracked %v", dirty, untracked)
	}
}

func TestSecretLike(t *testing.T) {
	for p, want := range map[string]bool{
		".env": true, "config/.env.local": true, ".env.example": false, "id_ed25519": true, "id_ed25519.pub": false,
		"server.pem": true, "tls.key": true, "aws-credentials.json": true, "my_secret.txt": true, ".npmrc": true,
		"notes/todo.md": false, "keyboard.go": false, "secrets.sample": false,
	} {
		if got := SecretLike(p); got != want {
			t.Errorf("SecretLike(%q) = %v, want %v", p, got, want)
		}
	}
}

func TestQuoteSurvivesTheShell(t *testing.T) {
	out := runScript(t, "printf %s "+Quote(`it's "a" $x; rm -rf /`))
	if out != `it's "a" $x; rm -rf /` {
		t.Fatalf("quoted = %q", out)
	}
}

func TestStateRoundTripAndVerification(t *testing.T) {
	p := filepath.Join(t.TempDir(), "state", "local-repos.json")
	st, err := LoadState(p)
	if err != nil || len(st.Sandboxes) != 0 {
		t.Fatalf("missing file = %+v, %v", st, err)
	}
	checked := time.Date(2026, 9, 27, 12, 0, 0, 0, time.UTC)
	st.Sandboxes["id-1"] = &Record{SandboxID: "id-1", Sandbox: "demo-1", Repos: []Repo{{Name: "demo", Dir: "/home/op/demo"}}, CheckedAt: &checked, Unfetched: []string{"demo: main"}}
	if err := st.Save(p); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(p); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("record file mode = %v, %v", fi, err)
	}
	back, err := LoadState(p)
	if err != nil || back.Sandboxes["id-1"].Sandbox != "demo-1" || back.Sandboxes["id-1"].Unfetched[0] != "demo: main" {
		t.Fatalf("round trip = %+v, %v", back, err)
	}
	r := back.Sandboxes["id-1"]
	if !r.Verified(checked.Add(-time.Hour)) || !r.Verified(time.Time{}) || r.Verified(checked.Add(time.Minute)) {
		t.Fatal("a check counts only for the run it happened in")
	}
	if (&Record{}).Verified(time.Time{}) {
		t.Fatal("a record that was never checked is not verified")
	}
}

// TestARepositoryIdentityTravels covers ADR-0021 D5: an identity set in the
// checkout's own configuration arrives in the sandbox copy's configuration;
// half of one stays behind.
func TestARepositoryIdentityTravels(t *testing.T) {
	needGit(t)
	ctx := context.Background()
	dir := newLocal(t)
	run(t, dir, "config", "user.name", "Seán O'Brien")
	run(t, dir, "config", "user.email", "sean@acme.example")
	c, err := Inspect(ctx, isolated, dir)
	if err != nil {
		t.Fatal(err)
	}
	if c.Identity == nil || c.Identity.String() != "Seán O'Brien <sean@acme.example>" {
		t.Fatalf("identity = %+v", c.Identity)
	}
	target := Target{Alias: "unused", Workspace: t.TempDir(), Name: "demo"}
	sh(t, PrepareScript(target, ""))
	if _, err := isolated(ctx, dir, nil, nil, append([]string{"push", "--quiet", "--no-verify", target.Dir()}, PushRefspecs("")...)...); err != nil {
		t.Fatal(err)
	}
	sh(t, FinishScript(target, c, false))
	if got := run(t, target.Dir(), "config", "--local", "user.name"); got != "Seán O'Brien" {
		t.Fatalf("sandbox user.name = %q", got)
	}
	if got := run(t, target.Dir(), "config", "--local", "user.email"); got != "sean@acme.example" {
		t.Fatalf("sandbox user.email = %q", got)
	}

	run(t, dir, "config", "--unset", "user.name")
	if c, err = Inspect(ctx, isolated, dir); err != nil || c.Identity != nil {
		t.Fatalf("half an identity must stay behind: %+v %v", c.Identity, err)
	}
	if strings.Contains(FinishScript(target, c, false), "user.email") {
		t.Fatal("no identity, no git config in the finish script")
	}
}
