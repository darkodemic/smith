package sessioninit

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/darkodemic/smith/internal/gitenv"
)

// gitRun runs git in dir with a clean identity, failing the test on error.
func gitRun(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(gitenv.Environ(), "GIT_TERMINAL_PROMPT=0", "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.org", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.org", "HOME="+t.TempDir())
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// bareRepo builds a bare repository with a main branch, a feature branch and
// a tag, and returns its file:// URL and the commit each ref points at.
func bareRepo(t *testing.T, name string, withSubmodules bool) (url string, heads map[string]string) {
	t.Helper()
	work := filepath.Join(t.TempDir(), name+"-work")
	if err := os.MkdirAll(work, 0o755); err != nil {
		t.Fatal(err)
	}
	gitRun(t, work, "init", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(work, "README.md"), []byte("# "+name+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if withSubmodules {
		if err := os.WriteFile(filepath.Join(work, ".gitmodules"), []byte("[submodule \"x\"]\n\tpath = x\n\turl = https://example.org/x\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	gitRun(t, work, "add", ".")
	gitRun(t, work, "commit", "-q", "-m", "first")
	gitRun(t, work, "tag", "v1")
	gitRun(t, work, "checkout", "-q", "-b", "feature/x")
	if err := os.WriteFile(filepath.Join(work, "feature.txt"), []byte("x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	gitRun(t, work, "add", ".")
	gitRun(t, work, "commit", "-q", "-m", "feature")
	gitRun(t, work, "checkout", "-q", "main")
	bare := filepath.Join(t.TempDir(), name+".git")
	gitRun(t, filepath.Dir(bare), "clone", "-q", "--bare", work, bare)
	heads = map[string]string{
		"main":      gitRun(t, work, "rev-parse", "--short", "main"),
		"feature/x": gitRun(t, work, "rev-parse", "--short", "feature/x"),
		"v1":        gitRun(t, work, "rev-parse", "--short", "v1^{commit}"),
	}
	return "file://" + bare, heads
}

func requireGit(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not on PATH")
	}
}

func TestWorkspaceInitClonesIdempotentlyAndIsolatesFailures(t *testing.T) {
	requireGit(t)
	apiURL, apiHeads := bareRepo(t, "api", false)
	webURL, webHeads := bareRepo(t, "web", true)
	workspace := t.TempDir()
	ready := t.TempDir()
	gitBin, _ := exec.LookPath("git")
	w := &WorkspaceIniter{Git: gitBin, allowLocalURLs: true}
	req := WorkspaceInitRequest{
		Workspace: workspace, Home: t.TempDir(), User: "dev", UID: 1000, GID: 1000, ReadyDir: ready,
		Repos: []WorkspaceRepo{
			{Name: "api", URL: apiURL, Primary: true},
			{Name: "web", URL: webURL, Ref: "feature/x"},
			{Name: "tagged", URL: apiURL, Ref: "v1"},
			{Name: "bogus", URL: "file:///nonexistent/nowhere.git"},
			{Name: "badref", URL: apiURL, Ref: "no-such-branch"},
			{Name: "api", URL: apiURL},
			{Name: ".hidden", URL: apiURL},
		},
	}
	if err := req.Validate(); err != nil {
		t.Fatal(err)
	}
	sum := w.Run(context.Background(), req)
	if sum.Workspace != workspace || len(sum.Repos) != 7 {
		t.Fatalf("summary = %+v", sum)
	}
	byName := map[string]WorkspaceRepoResult{}
	for i, r := range sum.Repos {
		// The duplicate api entry is the sixth; it keeps its name in the
		// summary so the operator sees which entry collided.
		key := r.Name
		if i == 5 {
			key = "api-dup"
		}
		byName[key] = r
	}
	if r := byName["api"]; r.Status != RepoStatusCloned || r.Head != apiHeads["main"] || len(r.Warnings) != 0 {
		t.Fatalf("api = %+v", r)
	}
	if r := byName["web"]; r.Status != RepoStatusCloned || r.Head != webHeads["feature/x"] || len(r.Warnings) != 1 || !strings.Contains(r.Warnings[0], ".gitmodules") {
		t.Fatalf("web = %+v", r)
	}
	if r := byName["tagged"]; r.Status != RepoStatusCloned || r.Head != apiHeads["v1"] {
		t.Fatalf("tagged = %+v", r)
	}
	if r := byName["bogus"]; r.Status != RepoStatusFailed || !strings.Contains(r.Reason, "git clone exited") {
		t.Fatalf("bogus = %+v", r)
	}
	if r := byName["badref"]; r.Status != RepoStatusFailed || !strings.Contains(r.Reason, "no-such-branch") {
		t.Fatalf("badref = %+v", r)
	}
	if r := byName["api-dup"]; r.Status != RepoStatusFailed || !strings.Contains(r.Reason, "already uses this name") {
		t.Fatalf("duplicate = %+v", r)
	}
	if r := byName[".hidden"]; r.Status != RepoStatusFailed || !strings.Contains(r.Reason, "not usable") {
		t.Fatalf("hidden = %+v", r)
	}
	// Cloned repositories are in place, temporary directories are gone, and
	// a push into the checked-out branch would update the working tree.
	for _, name := range []string{"api", "web", "tagged"} {
		if _, err := os.Stat(filepath.Join(workspace, name, ".git")); err != nil {
			t.Fatalf("%s not cloned: %v", name, err)
		}
		if got := gitRun(t, filepath.Join(workspace, name), "config", "receive.denyCurrentBranch"); got != "updateInstead" {
			t.Fatalf("%s receive.denyCurrentBranch = %q", name, got)
		}
	}
	if got := gitRun(t, filepath.Join(workspace, "web"), "rev-parse", "--abbrev-ref", "HEAD"); got != "feature/x" {
		t.Fatalf("web branch = %q", got)
	}
	entries, _ := os.ReadDir(workspace)
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".smith-clone-") {
			t.Fatalf("temporary clone directory left behind: %s", e.Name())
		}
	}
	// Markers and status files follow the ready directory convention.
	if _, err := os.Stat(RepoMarkerPath(ready, "api")); err != nil {
		t.Fatalf("api marker: %v", err)
	}
	if _, err := os.Stat(RepoMarkerPath(ready, "bogus")); !os.IsNotExist(err) {
		t.Fatal("a failed repository must not have a READY marker")
	}
	statuses, err := ReadStatuses(ready)
	if err != nil {
		t.Fatal(err)
	}
	found := map[string]Status{}
	for _, st := range statuses {
		found[st.Name] = st
	}
	if found["repo:api"].State != StateReady || found["repo:bogus"].State != StateFailed || found["repo:bogus"].Error == "" {
		t.Fatalf("statuses = %+v", found)
	}

	// Second run over the same workspace: nothing is re-cloned, the heads are
	// unchanged, and the failed ones are retried.
	if err := os.WriteFile(filepath.Join(workspace, "api", "local-work.txt"), []byte("keep me\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	again := w.Run(context.Background(), req)
	if again.Repos[0].Status != RepoStatusExists || again.Repos[0].Head != apiHeads["main"] || again.Repos[1].Status != RepoStatusExists || again.Repos[3].Status != RepoStatusFailed {
		t.Fatalf("second run = %+v", again.Repos)
	}
	if _, err := os.Stat(filepath.Join(workspace, "api", "local-work.txt")); err != nil {
		t.Fatal("an existing repository must be left alone on the second run")
	}
	// A directory that is not a repository is reported, never replaced.
	if err := os.MkdirAll(filepath.Join(workspace, "plain"), 0o755); err != nil {
		t.Fatal(err)
	}
	third := w.Run(context.Background(), WorkspaceInitRequest{Workspace: workspace, Home: t.TempDir(), User: "dev", UID: 1000, GID: 1000, ReadyDir: ready, Repos: []WorkspaceRepo{{Name: "plain", URL: apiURL}}})
	if third.Repos[0].Status != RepoStatusFailed || !strings.Contains(third.Repos[0].Reason, "not a git repository") {
		t.Fatalf("plain dir = %+v", third.Repos)
	}
	// An existing repository whose origin differs from the policy gets a warning.
	gitRun(t, filepath.Join(workspace, "api"), "remote", "set-url", "origin", "https://example.org/other/api")
	fourth := w.Run(context.Background(), WorkspaceInitRequest{Workspace: workspace, Home: t.TempDir(), User: "dev", UID: 1000, GID: 1000, ReadyDir: ready, Repos: []WorkspaceRepo{{Name: "api", URL: apiURL}}})
	if fourth.Repos[0].Status != RepoStatusExists || len(fourth.Repos[0].Warnings) != 1 || !strings.Contains(fourth.Repos[0].Warnings[0], "origin is") {
		t.Fatalf("origin mismatch = %+v", fourth.Repos)
	}
}

func TestWorkspaceInitRefusesNonHTTPSWithoutTheTestHook(t *testing.T) {
	requireGit(t)
	apiURL, _ := bareRepo(t, "api", false)
	w := &WorkspaceIniter{}
	sum := w.Run(context.Background(), WorkspaceInitRequest{Workspace: t.TempDir(), Home: t.TempDir(), User: "dev", UID: 1000, GID: 1000, ReadyDir: t.TempDir(),
		Repos: []WorkspaceRepo{{Name: "api", URL: apiURL}, {Name: "cred", URL: "https://user:pw@example.org/x/y"}}})
	for _, r := range sum.Repos {
		if r.Status != RepoStatusFailed || !strings.Contains(r.Reason, "https://") {
			t.Fatalf("%s = %+v", r.Name, r)
		}
	}
	// A missing workspace fails every repository with one clear reason.
	missing := w.Run(context.Background(), WorkspaceInitRequest{Workspace: filepath.Join(t.TempDir(), "nope"), Home: t.TempDir(), User: "dev", UID: 1000, GID: 1000, ReadyDir: t.TempDir(),
		Repos: []WorkspaceRepo{{Name: "api", URL: "https://github.com/octocat/Hello-World"}}})
	if missing.Repos[0].Status != RepoStatusFailed || !strings.Contains(missing.Repos[0].Reason, "workspace directory") {
		t.Fatalf("missing workspace = %+v", missing.Repos)
	}
}

func TestWorkspaceCommandExitCodes(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if code := RunWorkspaceCommand(context.Background(), nil, strings.NewReader(""), &stdout, &stderr); code != 2 {
		t.Fatalf("no subcommand = %d", code)
	}
	if code := RunWorkspaceCommand(context.Background(), []string{"init"}, strings.NewReader("{not json"), &stdout, &stderr); code != 2 {
		t.Fatalf("bad json = %d", code)
	}
	if code := RunWorkspaceCommand(context.Background(), []string{"init"}, strings.NewReader(`{"workspace":"relative","home":"/h","user":"dev","uid":1000,"gid":1000,"repos":[]}`), &stdout, &stderr); code != 2 {
		t.Fatalf("relative workspace = %d", code)
	}
	if code := RunWorkspaceCommand(context.Background(), []string{"init"}, strings.NewReader(`{"workspace":"/w","home":"/h","user":"dev","uid":0,"gid":0,"repos":[]}`), &stdout, &stderr); code != 2 {
		t.Fatalf("uid 0 = %d", code)
	}
	if code := RunWorkspaceCommand(context.Background(), []string{"init"}, strings.NewReader(`{"workspace":"/w","home":"/h","user":"dev","uid":1000,"gid":1000,"repos":[],"surprise":1}`), &stdout, &stderr); code != 2 {
		t.Fatalf("unknown field = %d", code)
	}
	if code := RunWorkspaceCommand(context.Background(), []string{"init", "--bogus"}, strings.NewReader("{}"), &stdout, &stderr); code != 2 {
		t.Fatalf("unknown flag = %d", code)
	}
	// A valid document with no repositories succeeds with an empty summary;
	// one whose only repository cannot be cloned still exits 0 and says why.
	ws := t.TempDir()
	stdout.Reset()
	doc := `{"workspace":"` + ws + `","home":"/h","user":"dev","uid":1000,"gid":1000,"ready_dir":"` + t.TempDir() + `","repos":[{"name":"x","url":"http://example.org/x"}]}`
	if code := RunWorkspaceCommand(context.Background(), []string{"init"}, strings.NewReader(doc), &stdout, &stderr); code != 0 {
		t.Fatalf("exit = %d stderr=%s", code, stderr.String())
	}
	var sum WorkspaceInitSummary
	if err := json.Unmarshal(stdout.Bytes(), &sum); err != nil || len(sum.Repos) != 1 || sum.Repos[0].Status != RepoStatusFailed || !strings.Contains(sum.Repos[0].Reason, "https://") {
		t.Fatalf("summary = %s (%v)", stdout.String(), err)
	}
}

func TestSanitizeReasonRedactsAndBounds(t *testing.T) {
	got := sanitizeReason("fatal: unable to access 'https://x-token:ghp_secret@github.com/o/r/':\n\tcould not resolve host\x1b[0m")
	if strings.Contains(got, "ghp_secret") || strings.Contains(got, "\n") || strings.Contains(got, "\x1b") || !strings.Contains(got, "://***@github.com") {
		t.Fatalf("sanitized = %q", got)
	}
	if long := sanitizeReason(strings.Repeat("a", 2000)); len(long) != maxReasonBytes+3 {
		t.Fatalf("bounded = %d", len(long))
	}
}

func TestWorkloadEnvDisablesGitPrompts(t *testing.T) {
	cfg := baseConfig(t)
	if !strings.Contains(strings.Join(cfg.WorkloadEnv(nil), "\n"), "GIT_TERMINAL_PROMPT=0") {
		t.Fatalf("WorkloadEnv = %v", cfg.WorkloadEnv(nil))
	}
}

// TestWorkspaceInitBudgetCoversEveryStep: the wait of whoever runs the init
// covers the clones and the steps around them (T-0011).
func TestWorkspaceInitBudgetCoversEveryStep(t *testing.T) {
	if got := WorkspaceInitBudget(1, 10*time.Minute); got != 20*time.Second+15*time.Minute {
		t.Fatalf("one repository = %s", got)
	}
	if got := WorkspaceInitBudget(2, time.Minute); got != 20*time.Second+12*time.Minute {
		t.Fatalf("two repositories = %s", got)
	}
	if got := WorkspaceInitBudget(1, 0); got != WorkspaceInitBudget(1, DefaultCloneTimeout) {
		t.Fatalf("zero clone limit = %s, want the default's", got)
	}
}
