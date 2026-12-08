package sessioninit

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/darkodemic/smith/internal/repos"
)

// Workspace init (ADR-0015 Decision 1, milestone M10b). After the runtime is
// ready and before the agent starts, smithd execs
// `smith-session-init workspace init` with a JSON document on stdin that
// lists the sandbox's repositories. Every repository is cloned as the sandbox
// user into a temporary directory under the workspace and renamed into
// place, so a half-finished clone never looks like a repository; one that is
// already there is left alone, which is what makes stop and resume
// idempotent. A failing repository never fails the others or the sandbox:
// the summary on stdout says what happened per repository, the ready
// directory gets one status file per repository for `status`, and smithd
// records the outcome for `smith inspect`.

// WorkspaceRepo is one repository to bring into the workspace.
type WorkspaceRepo struct {
	Name    string `json:"name"`
	URL     string `json:"url"`
	Ref     string `json:"ref,omitempty"`
	Primary bool   `json:"primary,omitempty"`
}

// WorkspaceInitRequest is the document `workspace init` reads on stdin.
type WorkspaceInitRequest struct {
	Workspace string `json:"workspace"`
	Home      string `json:"home"`
	User      string `json:"user"`
	UID       uint32 `json:"uid"`
	GID       uint32 `json:"gid"`
	// ReadyDir receives the per-repository status files; empty means the
	// default for the effective uid (ReadyDirFor).
	ReadyDir string          `json:"ready_dir,omitempty"`
	Repos    []WorkspaceRepo `json:"repos"`
	// Env carries the proxy variables of the sandbox; git reaches the forge
	// through them. It is merged into the workload environment, which adds
	// GIT_TERMINAL_PROMPT=0.
	Env map[string]string `json:"env,omitempty"`
	// TimeoutSeconds bounds one clone; zero means DefaultCloneTimeout.
	TimeoutSeconds int `json:"timeout_seconds,omitempty"`
}

// WorkspaceRepoResult is the outcome for one repository.
type WorkspaceRepoResult struct {
	Name     string   `json:"name"`
	Status   string   `json:"status"`
	Reason   string   `json:"reason,omitempty"`
	Warnings []string `json:"warnings,omitempty"`
	// Head is the checked-out commit (short), when the repository has one.
	Head string `json:"head,omitempty"`
}

// WorkspaceInitSummary is what `workspace init` prints on stdout.
type WorkspaceInitSummary struct {
	Workspace string                `json:"workspace"`
	Repos     []WorkspaceRepoResult `json:"repos"`
}

// Repository statuses in a summary.
const (
	RepoStatusCloned = "cloned"
	RepoStatusExists = "exists"
	RepoStatusFailed = "failed"
)

// Bounds and defaults.
const (
	MaxWorkspaceRequestBytes = 256 << 10
	DefaultCloneTimeout      = 10 * time.Minute
	maxReasonBytes           = 600
	// DefaultGitBinary is where the image installs git.
	DefaultGitBinary = "/usr/bin/git"
)

// WorkspaceIniter runs the clone plan. The zero value is what the
// subcommand uses; tests set the fields.
type WorkspaceIniter struct {
	// Git is the git binary; empty means DefaultGitBinary.
	Git string
	// Stderr receives progress lines; nil discards them.
	Stderr io.Writer
	// allowLocalURLs lets tests clone from file:// fixtures. The subcommand
	// never sets it: a sandbox clones https:// only.
	allowLocalURLs bool
}

// RunWorkspaceCommand implements `workspace init`: it reads the request on
// stdin, runs the plan and prints the summary. The exit status is 0 unless
// the document itself is unusable (2) or the summary cannot be written (1);
// a failed repository is reported in the summary, not in the exit status.
func RunWorkspaceCommand(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) == 0 || args[0] != "init" {
		fmt.Fprintln(stderr, "usage: smith-session-init workspace init < request.json")
		return 2
	}
	w := &WorkspaceIniter{Stderr: stderr}
	for rest := args[1:]; len(rest) > 0; {
		switch rest[0] {
		case "--git":
			if len(rest) < 2 || !filepath.IsAbs(rest[1]) {
				fmt.Fprintln(stderr, "smith-session-init workspace: --git needs an absolute path")
				return 2
			}
			w.Git = rest[1]
			rest = rest[2:]
		default:
			fmt.Fprintf(stderr, "smith-session-init workspace: unknown argument %q\n", rest[0])
			return 2
		}
	}
	data, err := io.ReadAll(io.LimitReader(stdin, MaxWorkspaceRequestBytes+1))
	if err != nil {
		fmt.Fprintf(stderr, "smith-session-init workspace: read request: %v\n", err)
		return 2
	}
	if len(data) > MaxWorkspaceRequestBytes {
		fmt.Fprintf(stderr, "smith-session-init workspace: request exceeds %d bytes\n", MaxWorkspaceRequestBytes)
		return 2
	}
	var req WorkspaceInitRequest
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		fmt.Fprintf(stderr, "smith-session-init workspace: request does not parse: %v\n", err)
		return 2
	}
	if err := req.Validate(); err != nil {
		fmt.Fprintf(stderr, "smith-session-init workspace: %v\n", err)
		return 2
	}
	summary := w.Run(ctx, req)
	enc := json.NewEncoder(stdout)
	if err := enc.Encode(summary); err != nil {
		return 1
	}
	return 0
}

// Validate checks the structural invariants of a request. Per-repository
// problems (a bad name or URL) are not structural: they become a failed
// entry in the summary so that the operator sees them in inspect.
func (r *WorkspaceInitRequest) Validate() error {
	var problems []string
	if !filepath.IsAbs(r.Workspace) || !filepath.IsAbs(r.Home) {
		problems = append(problems, "workspace and home must be absolute paths")
	}
	if r.User == "" {
		problems = append(problems, "user is required")
	}
	if r.UID == 0 {
		problems = append(problems, "uid must not be 0: clones never run as root")
	}
	if r.ReadyDir != "" && !filepath.IsAbs(r.ReadyDir) {
		problems = append(problems, "ready_dir must be absolute")
	}
	for k := range r.Env {
		if !validEnvName(k) {
			problems = append(problems, fmt.Sprintf("env name %q is invalid", k))
		}
	}
	if r.TimeoutSeconds < 0 {
		problems = append(problems, "timeout_seconds must not be negative")
	}
	// The list has no count limit here: smithd, the only caller, applied
	// repos.MaxRepos (or the operator's --no-repo-limit) when it took the
	// list, and each clone is bounded by TimeoutSeconds.
	if len(problems) > 0 {
		return errors.New("invalid workspace init request: " + strings.Join(problems, "; "))
	}
	return nil
}

func (w *WorkspaceIniter) git() string {
	if w.Git != "" {
		return w.Git
	}
	return DefaultGitBinary
}

func (w *WorkspaceIniter) logf(format string, args ...any) {
	if w.Stderr != nil {
		fmt.Fprintf(w.Stderr, "smith-session-init workspace: "+format+"\n", args...)
	}
}

// Run executes the plan and returns the summary. It never returns an error:
// a repository that cannot be cloned is a failed entry.
func (w *WorkspaceIniter) Run(ctx context.Context, req WorkspaceInitRequest) WorkspaceInitSummary {
	summary := WorkspaceInitSummary{Workspace: req.Workspace, Repos: []WorkspaceRepoResult{}}
	readyDir := req.ReadyDir
	if readyDir == "" {
		readyDir = ReadyDirFor(os.Geteuid())
	}
	if err := os.MkdirAll(readyDir, 0o755); err != nil {
		w.logf("cannot create %s: %v; repository status files are skipped", readyDir, err)
		readyDir = ""
	}
	cfg := &Config{User: req.User, UID: req.UID, GID: req.GID, Home: req.Home, Workspace: req.Workspace, Env: req.Env}
	env := cfg.WorkloadEnv(nil)
	timeout := DefaultCloneTimeout
	if req.TimeoutSeconds > 0 {
		timeout = time.Duration(req.TimeoutSeconds) * time.Second
	}
	runner := &userRunner{uid: req.UID, gid: req.GID, env: env, dir: req.Workspace}

	workspaceOK := true
	if _, _, code, err := runner.run(ctx, 15*time.Second, "/usr/bin/test", "-d", req.Workspace); err != nil || code != 0 {
		workspaceOK = false
	}
	seen := map[string]bool{}
	for _, repo := range req.Repos {
		res := WorkspaceRepoResult{Name: repo.Name}
		duplicate := false
		switch {
		case !workspaceOK:
			res.Status, res.Reason = RepoStatusFailed, "workspace directory "+req.Workspace+" is missing or not accessible to the sandbox user"
		case !repos.ValidName(repo.Name):
			res.Status, res.Reason = RepoStatusFailed, fmt.Sprintf("repository name %q is not usable as a directory name", repo.Name)
		case seen[repo.Name]:
			// The first entry owns the directory and its status file; this
			// one is reported in the summary only.
			duplicate = true
			res.Status, res.Reason = RepoStatusFailed, "another repository in the list already uses this name"
		case repo.Ref != "" && !repos.ValidRef(repo.Ref):
			res.Status, res.Reason = RepoStatusFailed, fmt.Sprintf("ref %q is not a branch or tag name git accepts", repo.Ref)
		case !w.allowLocalURLs && repos.ValidateURL(repo.URL) != nil:
			res.Status, res.Reason = RepoStatusFailed, "clone URL is not an https:// URL without credentials: "+repos.ValidateURL(repo.URL).Error()
		default:
			seen[repo.Name] = true
			res = w.one(ctx, runner, req.Workspace, repo, timeout)
		}
		w.logf("%s: %s %s", res.Name, res.Status, res.Reason)
		if !duplicate {
			writeRepoStatus(readyDir, res)
		}
		summary.Repos = append(summary.Repos, res)
	}
	return summary
}

// repoStepsBudget is the most the steps around one clone in one() can take
// at their own limits: the two tests before it, the removal of a stale
// temporary clone, then either the removal of a failed clone, or the git
// config, the .gitmodules test, the move into place and the removal after a
// failed move (the head takes less), plus the kill grace of each step.
const repoStepsBudget = 5 * time.Minute

// WorkspaceInitBudget is the longest a workspace init of repos repositories
// runs when every step takes its full limit, clone being the limit of one
// clone (zero means DefaultCloneTimeout). Whoever waits for the init must
// wait at least this long, or it gives up while a clone is still running
// and can start the agent next to it (T-0011).
func WorkspaceInitBudget(repos int, clone time.Duration) time.Duration {
	if clone <= 0 {
		clone = DefaultCloneTimeout
	}
	// The workspace test that comes before the first repository.
	return 20*time.Second + time.Duration(repos)*(clone+repoStepsBudget)
}

// one brings a single repository into the workspace.
func (w *WorkspaceIniter) one(ctx context.Context, r *userRunner, workspace string, repo WorkspaceRepo, timeout time.Duration) WorkspaceRepoResult {
	res := WorkspaceRepoResult{Name: repo.Name}
	target := filepath.Join(workspace, repo.Name)
	tmp := filepath.Join(workspace, ".smith-clone-"+repo.Name)
	git := w.git()

	// Already there: leave it alone, report its head and note a different
	// origin, which is the one thing worth telling the operator about.
	if _, _, code, err := r.run(ctx, 15*time.Second, "/usr/bin/test", "-d", filepath.Join(target, ".git")); err == nil && code == 0 {
		res.Status = RepoStatusExists
		if out, _, code, err := r.run(ctx, 30*time.Second, git, "-C", target, "remote", "get-url", "origin"); err == nil && code == 0 {
			if origin := strings.TrimSpace(out); origin != repo.URL && strings.TrimSuffix(origin, ".git") != strings.TrimSuffix(repo.URL, ".git") {
				res.Warnings = append(res.Warnings, "origin is "+sanitizeReason(origin)+", the policy says "+repo.URL)
			}
		}
		res.Head = w.head(ctx, r, target)
		return res
	}
	if _, _, code, err := r.run(ctx, 15*time.Second, "/usr/bin/test", "-e", target); err == nil && code == 0 {
		res.Status, res.Reason = RepoStatusFailed, target+" exists and is not a git repository"
		return res
	}

	// A stale temporary directory from an interrupted attempt is removed
	// first; the clone lands in a fresh one.
	_, _, _, _ = r.run(ctx, time.Minute, "/bin/rm", "-rf", "--", tmp)
	argv := []string{git, "clone"}
	if repo.Ref != "" {
		argv = append(argv, "--branch", repo.Ref)
	}
	argv = append(argv, "--", repo.URL, tmp)
	_, stderr, code, err := r.run(ctx, timeout, argv...)
	if err != nil || code != 0 {
		_, _, _, _ = r.run(context.WithoutCancel(ctx), time.Minute, "/bin/rm", "-rf", "--", tmp)
		res.Status = RepoStatusFailed
		switch {
		case err != nil && errors.Is(err, context.DeadlineExceeded):
			res.Reason = fmt.Sprintf("git clone did not finish within %s", timeout)
		case err != nil:
			res.Reason = "git clone could not run: " + sanitizeReason(err.Error())
		default:
			res.Reason = fmt.Sprintf("git clone exited %d: %s", code, sanitizeReason(stderr))
		}
		return res
	}
	// A push into the checked-out branch over SSH (ADR-0015 candidate A)
	// must refresh the working tree instead of being refused.
	if _, stderr, code, err := r.run(ctx, 30*time.Second, git, "-C", tmp, "config", "receive.denyCurrentBranch", "updateInstead"); err != nil || code != 0 {
		res.Warnings = append(res.Warnings, "receive.denyCurrentBranch could not be set: "+sanitizeReason(stderr))
	}
	if _, _, code, err := r.run(ctx, 15*time.Second, "/usr/bin/test", "-f", filepath.Join(tmp, ".gitmodules")); err == nil && code == 0 {
		res.Warnings = append(res.Warnings, "repository has a .gitmodules file; submodules were not fetched")
	}
	if _, stderr, code, err := r.run(ctx, time.Minute, "/bin/mv", "-T", "--", tmp, target); err != nil || code != 0 {
		_, _, _, _ = r.run(context.WithoutCancel(ctx), time.Minute, "/bin/rm", "-rf", "--", tmp)
		res.Status, res.Reason = RepoStatusFailed, "cloned repository could not be moved into place: "+sanitizeReason(stderr)
		return res
	}
	res.Status = RepoStatusCloned
	res.Head = w.head(ctx, r, target)
	if res.Head == "" {
		res.Warnings = append(res.Warnings, "repository has no commits")
	}
	return res
}

func (w *WorkspaceIniter) head(ctx context.Context, r *userRunner, dir string) string {
	out, _, code, err := r.run(ctx, 30*time.Second, w.git(), "-C", dir, "rev-parse", "--short", "HEAD")
	if err != nil || code != 0 {
		return ""
	}
	return strings.TrimSpace(out)
}

// userRunner executes fixed argv as the sandbox user. As container root it
// switches uid and gid per process (the same way mkdirAsUser does); already
// running as the sandbox user, or in a test, it runs as itself.
type userRunner struct {
	uid, gid uint32
	env      []string
	dir      string
}

func (r *userRunner) run(ctx context.Context, timeout time.Duration, argv ...string) (stdout, stderr string, exitCode int, err error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Env = r.env
	cmd.Dir = r.dir
	cmd.Stdin = nil
	var outBuf, errBuf bytes.Buffer
	cmd.Stdout = &limitedWriter{w: &outBuf, n: 64 << 10}
	cmd.Stderr = &limitedWriter{w: &errBuf, n: 64 << 10}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if os.Geteuid() == 0 && r.uid != 0 && uint32(os.Geteuid()) != r.uid { //nolint:gosec // G115: the value is bounded before the conversion
		cmd.SysProcAttr.Credential = &syscall.Credential{Uid: r.uid, Gid: r.gid, Groups: []uint32{}}
	}
	// git forks helpers (git-remote-https); a timeout must take the whole
	// group with it, or the wait would hang on the inherited pipes.
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 5 * time.Second
	runErr := cmd.Run()
	stdout, stderr = outBuf.String(), errBuf.String()
	if runErr == nil {
		return stdout, stderr, 0, nil
	}
	if ctx.Err() != nil {
		return stdout, stderr, -1, ctx.Err()
	}
	var ee *exec.ExitError
	if errors.As(runErr, &ee) {
		return stdout, stderr, ee.ExitCode(), nil
	}
	return stdout, stderr, -1, runErr
}

// limitedWriter keeps the first n bytes and drops the rest.
type limitedWriter struct {
	w *bytes.Buffer
	n int
}

func (l *limitedWriter) Write(p []byte) (int, error) {
	if room := l.n - l.w.Len(); room > 0 {
		if len(p) > room {
			l.w.Write(p[:room])
		} else {
			l.w.Write(p)
		}
	}
	return len(p), nil
}

var (
	userinfoRE   = regexp.MustCompile(`://[^/@\s]+@`)
	controlRE    = regexp.MustCompile(`[\x00-\x08\x0b-\x1f\x7f]`)
	whitespaceRE = regexp.MustCompile(`[ \t\r\n]+`)
)

// sanitizeReason turns tool output into one bounded, printable line. Any
// userinfo in a URL is redacted: a clone URL never carries a credential in
// this design, but git error text is not ours to trust.
func sanitizeReason(s string) string {
	s = userinfoRE.ReplaceAllString(s, "://***@")
	s = controlRE.ReplaceAllString(s, "")
	s = strings.TrimSpace(whitespaceRE.ReplaceAllString(s, " "))
	if len(s) > maxReasonBytes {
		s = s[:maxReasonBytes] + "..."
	}
	return s
}

// writeRepoStatus publishes one repository's outcome in the ready directory
// in the same shape as a service status (`repo-<name>.json`, read by
// `status`) plus a READY marker on success, following the SSH_READY and
// HERDR_READY convention. Failures to write are not failures of the clone.
func writeRepoStatus(readyDir string, res WorkspaceRepoResult) {
	if readyDir == "" {
		return
	}
	st := Status{Name: "repo:" + res.Name, At: time.Now().UTC()}
	switch res.Status {
	case RepoStatusFailed:
		st.State = StateFailed
		st.Error = res.Reason
	default:
		st.State = StateReady
	}
	if data, err := json.Marshal(st); err == nil {
		path := filepath.Join(readyDir, "repo-"+res.Name+".json")
		tmp := path + ".tmp"
		if err := os.WriteFile(tmp, data, 0o644); err == nil {
			_ = os.Rename(tmp, path)
		}
	}
	marker := filepath.Join(readyDir, "REPO_"+res.Name+"_READY")
	if st.State == StateReady {
		_ = os.WriteFile(marker, []byte(time.Now().UTC().Format(time.RFC3339)+"\n"), 0o644)
	} else {
		_ = os.Remove(marker)
	}
}

// RepoMarkerPath is where the READY marker of a repository lives, for tests
// and for smithd's diagnostics.
func RepoMarkerPath(readyDir, name string) string {
	return filepath.Join(readyDir, "REPO_"+name+"_READY")
}

// RepoStatusPath is the status file of a repository in the ready directory.
func RepoStatusPath(readyDir, name string) string {
	return filepath.Join(readyDir, "repo-"+name+".json")
}
