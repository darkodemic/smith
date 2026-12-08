package sandbox

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"path"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/darkodemic/smith/internal/backend"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/repos"
	"github.com/darkodemic/smith/internal/sessioninit"
	"github.com/darkodemic/smith/internal/store"
)

// Workspace repositories and the task hand-over (ADR-0015 Decisions 1 and 3,
// milestone M10b) on the smithd side of the start path.

// DefaultCloneTimeout bounds one repository clone at start.
const DefaultCloneTimeout = 5 * time.Minute

// TaskFileRel is where the task text lands in the sandbox home, outside
// every repository: `<home>/.smith/task.md`, mode 0600, owned by the sandbox
// user.
const TaskFileRel = ".smith/task.md"

// TaskPreviewRunes bounds the preview inspect shows.
const TaskPreviewRunes = 80

// TaskInfo is the task part of a sandbox view: enough to see that a task is
// recorded, what it begins with and whether an agent received it, without
// putting the whole text into every inspect and list.
type TaskInfo struct {
	Bytes    int        `json:"bytes"`
	SHA256   string     `json:"sha256"`
	Preview  string     `json:"preview"`
	Path     string     `json:"path"`
	SetAt    *time.Time `json:"set_at,omitempty"`
	HandedAt *time.Time `json:"handed_at,omitempty"`
}

// taskFilePath is the in-runtime path of the task file.
func taskFilePath(home string) string { return path.Join(home, TaskFileRel) }

// taskInfo builds the view of a sandbox's task; nil when none is recorded.
func taskInfo(sess *store.Sandbox, policy Policy) *TaskInfo {
	if sess.Task == "" {
		return nil
	}
	sum := sha256.Sum256([]byte(sess.Task))
	return &TaskInfo{Bytes: len(sess.Task), SHA256: "sha256:" + hex.EncodeToString(sum[:]), Preview: TaskPreview(sess.Task),
		Path: taskFilePath(policy.Home), SetAt: sess.TaskSetAt, HandedAt: sess.TaskHandedAt}
}

// TaskPreview renders the first TaskPreviewRunes runes of a task on one line.
func TaskPreview(task string) string {
	fields := strings.FieldsFunc(task, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) })
	line := strings.Join(fields, " ")
	runes := []rune(line)
	if len(runes) > TaskPreviewRunes {
		return string(runes[:TaskPreviewRunes]) + "..."
	}
	return line
}

// journalTask replaces the task text in a journalled request with its size
// and digest: the journal is for audit, not for carrying operator content.
func journalTask(task string) string {
	if task == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(task))
	return "<task " + strconv.Itoa(len(task)) + " bytes sha256:" + hex.EncodeToString(sum[:8]) + ">"
}

// writeTaskFile puts the task text into the sandbox as the sandbox user and
// narrows it to 0600: it is operator content, not for every process that
// happens to share the runtime's read paths.
func writeTaskFile(ctx context.Context, exec backend.Executor, user, target, task string) error {
	if err := writeSandboxFile(ctx, exec, user, target, []byte(task)); err != nil {
		return err
	}
	res, err := exec.Exec(ctx, backend.Command{Argv: []string{"/bin/chmod", "0600", target}, User: user, Timeout: 15 * time.Second})
	if err != nil {
		return ops.Wrap(ops.CategoryBackend, err, "cannot narrow the task file mode")
	}
	if res.ExitCode != 0 {
		return ops.Newf(ops.CategoryBackend, "chmod %s exited %d: %s", target, res.ExitCode, strings.TrimSpace(string(res.Stderr)))
	}
	return nil
}

// repoRows converts a policy's repository list into pending sandbox rows.
func repoRows(list []repos.Spec) []store.SandboxRepo {
	out := make([]store.SandboxRepo, 0, len(list))
	for _, r := range list {
		out = append(out, store.SandboxRepo{Name: r.Name, URL: r.URL, Ref: r.Ref, Primary: r.Primary, Status: store.RepoStatusPending})
	}
	return out
}

// initWorkspaceRepos brings the policy's repositories into the workspace by
// executing `smith-session-init workspace init` in the running runtime, once
// the runtime is ready and before the agent starts. The document travels on
// stdin; the proxy variables in it are the same the container environment
// carries, so a clone reaches the forge through the egress proxy like every
// other process. Nothing here fails the start: every outcome, including an
// exec that could not run at all, is recorded per repository for inspect
// and logged without URLs that could carry credentials (none do by policy).
//
// In the interactive profile the subcommand runs as container root so that
// its per-repository status files land in the root-owned ready directory;
// it drops to the sandbox user for every git process. The headless runtime
// has no root with capabilities, so there the subcommand runs as the
// sandbox user and the ready directory is the user-writable one.
func (s *Service) initWorkspaceRepos(ctx context.Context, sess *store.Sandbox, ref backend.RuntimeRef, policy Policy, proxyEnv map[string]string) {
	if len(policy.Repos) == 0 {
		return
	}
	now := s.now()
	req := sessioninit.WorkspaceInitRequest{Workspace: policy.Workspace, Home: policy.Home, User: policy.User,
		UID: sessioninit.DefaultUID, GID: sessioninit.DefaultGID, Env: proxyEnv, TimeoutSeconds: int(s.cloneTimeout.Seconds())}
	for _, r := range policy.Repos {
		req.Repos = append(req.Repos, sessioninit.WorkspaceRepo{Name: r.Name, URL: r.URL, Ref: r.Ref, Primary: r.Primary})
	}
	failAll := func(reason string) {
		s.log.Warn("workspace init did not run; every repository is recorded as failed", "sandbox", sess.Name, "reason", reason)
		for _, r := range policy.Repos {
			_ = s.store.UpdateSandboxRepoStatus(ctx, sess.ID, r.Name, store.RepoStatusFailed, reason, nil, "", now)
		}
	}
	doc, err := json.Marshal(req)
	if err != nil {
		failAll("workspace init request is not serializable: " + err.Error())
		return
	}
	user := policy.User
	if interactive(policy) {
		user = "root"
	}
	// The exec limit really ends the wait (T-0011), so it must cover every
	// step session-init may take, not only the clones.
	timeout := sessioninit.WorkspaceInitBudget(len(policy.Repos), s.cloneTimeout) + 30*time.Second
	res, err := s.backend.Executor(ref).Exec(ctx, backend.Command{Argv: []string{SessionInitPath, "workspace", "init"}, User: user, Stdin: bytes.NewReader(doc), Timeout: timeout})
	if err != nil {
		failAll("workspace init could not be executed: " + err.Error())
		return
	}
	if res.ExitCode != 0 {
		failAll("workspace init exited " + strconv.Itoa(res.ExitCode) + ": " + strings.TrimSpace(string(res.Stderr)))
		return
	}
	var sum sessioninit.WorkspaceInitSummary
	if err := json.Unmarshal(res.Stdout, &sum); err != nil {
		failAll("workspace init summary is not JSON: " + err.Error())
		return
	}
	reported := map[string]bool{}
	for _, r := range sum.Repos {
		if reported[r.Name] {
			continue
		}
		reported[r.Name] = true
		status := r.Status
		switch status {
		case sessioninit.RepoStatusCloned, sessioninit.RepoStatusExists, sessioninit.RepoStatusFailed:
		default:
			status = store.RepoStatusFailed
			r.Reason = "workspace init reported an unknown status " + r.Status
		}
		if err := s.store.UpdateSandboxRepoStatus(ctx, sess.ID, r.Name, status, r.Reason, r.Warnings, r.Head, now); err != nil {
			s.log.Warn("repository outcome could not be recorded", "sandbox", sess.Name, "repo", r.Name, "error", err.Error())
		}
		if status == store.RepoStatusFailed {
			s.log.Warn("repository could not be cloned into the workspace", "sandbox", sess.Name, "repo", r.Name, "reason", r.Reason)
		} else {
			s.log.Info("workspace repository ready", "sandbox", sess.Name, "repo", r.Name, "status", status, "head", r.Head, "warnings", len(r.Warnings))
		}
	}
	for _, r := range policy.Repos {
		if !reported[r.Name] {
			_ = s.store.UpdateSandboxRepoStatus(ctx, sess.ID, r.Name, store.RepoStatusFailed, "workspace init did not report this repository", nil, "", now)
		}
	}
}
