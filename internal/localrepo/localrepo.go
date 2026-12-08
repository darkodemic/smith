// Package localrepo moves the operator's local git checkouts into a sandbox
// and the agent's work back out (ADR-0019, the local transfer of ADR-0015
// P2, candidate A). Everything here runs as the operator on the host: the
// host's git pushes into the sandbox over its pinned SSH alias and fetches
// from it, so smithd never reads the operator's home and no host directory
// is ever mounted into a sandbox.
package localrepo

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"

	"github.com/darkodemic/smith/internal/gitenv"
	"github.com/darkodemic/smith/internal/gitident"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/repos"
)

// Runner runs git with args in dir and returns its standard output. env
// entries are added to the process environment; stdin may be nil.
type Runner func(ctx context.Context, dir string, env []string, stdin io.Reader, args ...string) (string, error)

// ExecGit is the default Runner: `git -C dir args...` with prompts disabled,
// so a transfer never stops on a credential question.
func ExecGit(ctx context.Context, dir string, env []string, stdin io.Reader, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(append(gitenv.Environ(), "GIT_TERMINAL_PROMPT=0"), env...)
	cmd.Stdin = stdin
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(errOut.String())
		if msg == "" {
			msg = err.Error()
		}
		return out.String(), &GitError{Args: args, Message: msg, Err: err}
	}
	return out.String(), nil
}

// GitError is a failed git invocation with what git said on stderr.
type GitError struct {
	Args    []string
	Message string
	Err     error
}

func (e *GitError) Error() string { return "git " + strings.Join(e.Args, " ") + ": " + e.Message }

func (e *GitError) Unwrap() error { return e.Err }

// Checkout is one local git checkout as the transfer sees it.
type Checkout struct {
	// Dir is the checkout's absolute path on this machine.
	Dir string `json:"dir"`
	// Name is the directory under the sandbox workspace it lands in.
	Name string `json:"name"`
	// Origin is the checkout's origin normalized to HTTPS, or "" when it
	// has none or the URL cannot be rewritten; OriginNote says which.
	Origin     string `json:"origin,omitempty"`
	OriginNote string `json:"origin_note,omitempty"`
	// Branch is the checked-out branch ("" for a detached HEAD); Head is
	// its commit ("" for a branch without commits yet).
	Branch string `json:"branch,omitempty"`
	Head   string `json:"head,omitempty"`
	// Identity is the git identity set in the checkout's own configuration
	// (`git config --local`); it travels into the sandbox copy, where it
	// beats every identity smith gives the sandbox (ADR-0021 D5).
	Identity *gitident.Identity `json:"identity,omitempty"`
	// Dirty are the tracked paths with changes that are not committed
	// (staged or not); Untracked the files git does not track and does
	// not ignore.
	Dirty     []string `json:"dirty,omitempty"`
	Untracked []string `json:"untracked,omitempty"`
	// Submodules is true when the checkout declares submodules, whose
	// content the transfer does not carry.
	Submodules bool `json:"submodules,omitempty"`
}

// Inspect reads what the transfer needs from the checkout at dir. It only
// reads: nothing in the checkout, its index or its configuration changes.
func Inspect(ctx context.Context, git Runner, dir string) (*Checkout, error) {
	c := &Checkout{Dir: dir, Name: filepath.Base(dir)}
	if raw, err := git(ctx, dir, nil, nil, "remote", "get-url", "origin"); err == nil && strings.TrimSpace(raw) != "" {
		if u, nerr := repos.Normalize(strings.TrimSpace(raw)); nerr == nil {
			c.Origin = u
		} else {
			c.OriginNote = "origin " + strings.TrimSpace(raw) + " has no HTTPS form; the sandbox copy gets no origin"
		}
	}
	if head, err := git(ctx, dir, nil, nil, "rev-parse", "-q", "--verify", "HEAD^{commit}"); err == nil {
		c.Head = strings.TrimSpace(head)
	}
	if branch, err := git(ctx, dir, nil, nil, "symbolic-ref", "-q", "--short", "HEAD"); err == nil {
		c.Branch = strings.TrimSpace(branch)
	}
	local := func(key string) string {
		v, _ := git(ctx, dir, nil, nil, "config", "--local", "--get", key)
		return strings.TrimSpace(v)
	}
	// Half an identity, or one the sandbox could not use, stays behind.
	if id, err := gitident.New(local("user.name"), local("user.email")); err == nil {
		c.Identity = id
	}
	status, err := git(ctx, dir, nil, nil, "status", "--porcelain=v1", "-z", "--untracked-files=all")
	if err != nil {
		return nil, ops.Wrap(ops.CategoryPrecondition, err, "cannot read the status of "+dir)
	}
	c.Dirty, c.Untracked = parseStatus(status)
	if st, err := os.Stat(filepath.Join(dir, ".gitmodules")); err == nil && st.Mode().IsRegular() {
		c.Submodules = true
	}
	return c, nil
}

// parseStatus splits `git status --porcelain=v1 -z` output into tracked
// paths with changes and untracked files. A rename or copy entry carries its
// source path as the next NUL-separated field, which is skipped.
func parseStatus(out string) (dirty, untracked []string) {
	fields := strings.Split(out, "\x00")
	for i := 0; i < len(fields); i++ {
		f := fields[i]
		if len(f) < 4 {
			continue
		}
		code, p := f[:2], f[3:]
		switch code {
		case "??":
			untracked = append(untracked, p)
		case "!!":
		default:
			dirty = append(dirty, p)
			if code[0] == 'R' || code[0] == 'C' {
				i++
			}
		}
	}
	return dirty, untracked
}

// snapshotIdentity names the author of the uncommitted-changes commit, so
// the snapshot works whether or not the operator configured user.name.
var snapshotIdentity = []string{
	"GIT_AUTHOR_NAME=smith", "GIT_AUTHOR_EMAIL=smith@localhost",
	"GIT_COMMITTER_NAME=smith", "GIT_COMMITTER_EMAIL=smith@localhost",
}

// Snapshot records the checkout's uncommitted state as a commit on top of
// HEAD (ADR-0015, candidate A): with tracked, the tracked changes, staged or
// not (ADR-0019: the default, `--no-dirty` turns it off), and the untracked
// files named in untracked. It works on a temporary index (GIT_INDEX_FILE),
// so the operator's index, working tree and refs stay exactly as they were;
// the only trace is an unreachable commit in the object store, which git's
// garbage collection removes in time. It returns "" when there is nothing to
// record.
func Snapshot(ctx context.Context, git Runner, c *Checkout, tracked bool, untracked []string) (string, error) {
	if (!tracked || len(c.Dirty) == 0) && len(untracked) == 0 {
		return "", nil
	}
	tmp, err := os.MkdirTemp("", "smith-index-")
	if err != nil {
		return "", ops.Wrap(ops.CategoryBackend, err, "cannot create a temporary index")
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	index := filepath.Join(tmp, "index")
	env := []string{"GIT_INDEX_FILE=" + index}
	if tracked {
		// The copy starts from the real index, not from HEAD: a file that
		// was added but never committed is tracked only there.
		if p, err := git(ctx, c.Dir, nil, nil, "rev-parse", "--path-format=absolute", "--git-path", "index"); err == nil {
			if data, rerr := os.ReadFile(filepath.Clean(strings.TrimSpace(p))); rerr == nil {
				if err := os.WriteFile(index, data, 0o600); err != nil { //nolint:gosec // G703: the path is built from validated components, not taken from the request as given
					return "", ops.Wrap(ops.CategoryBackend, err, "cannot copy the index")
				}
			}
		}
		// No pathspec: without one, `add --update` covers the whole tree
		// from any directory, and unlike ":/" it does not fail when git
		// tracks no file yet (a fresh `git init`, or the last tracked file
		// removed).
		if _, err := git(ctx, c.Dir, env, nil, "add", "--update"); err != nil {
			return "", ops.Wrap(ops.CategoryBackend, err, "cannot record the uncommitted changes of "+c.Dir)
		}
	} else if c.Head != "" {
		// Untracked files only: start from HEAD, leaving tracked changes out.
		if _, err := git(ctx, c.Dir, env, nil, "read-tree", c.Head); err != nil {
			return "", ops.Wrap(ops.CategoryBackend, err, "cannot start the snapshot of "+c.Dir)
		}
	}
	if len(untracked) > 0 {
		// Paths go through stdin, NUL separated, so no file name can be
		// read as an option or split by the shell.
		list := strings.Join(untracked, "\x00") + "\x00"
		if _, err := git(ctx, c.Dir, env, strings.NewReader(list), "add", "--pathspec-from-file=-", "--pathspec-file-nul", "--"); err != nil {
			return "", ops.Wrap(ops.CategoryBackend, err, "cannot record the untracked files of "+c.Dir)
		}
	}
	tree, err := git(ctx, c.Dir, env, nil, "write-tree")
	if err != nil {
		return "", ops.Wrap(ops.CategoryBackend, err, "cannot write the snapshot tree of "+c.Dir)
	}
	args := []string{"commit-tree", strings.TrimSpace(tree), "-m", "smith: uncommitted changes of the local checkout"}
	if c.Head != "" {
		args = append(args, "-p", c.Head)
	}
	commit, err := git(ctx, c.Dir, snapshotIdentity, nil, args...)
	if err != nil {
		return "", ops.Wrap(ops.CategoryBackend, err, "cannot write the snapshot commit of "+c.Dir)
	}
	return strings.TrimSpace(commit), nil
}

// WIPRef is where the snapshot of uncommitted changes lands in the sandbox
// repository until the finishing step applies it to the working tree.
const WIPRef = "refs/smith/wip"

// PushRefspecs is the whole repository (ADR-0019 section 7): every local
// branch, every tag and every remote-tracking branch, so the agent sees the
// relation to upstream too, forced because the sandbox copy is new and
// the local state is the truth. Remote HEAD symrefs are excluded; pushing
// one would try to overwrite the symbolic ref the clone already has.
func PushRefspecs(wip string) []string {
	specs := []string{"+refs/heads/*:refs/heads/*", "+refs/tags/*:refs/tags/*", "+refs/remotes/*:refs/remotes/*", "^refs/remotes/*/HEAD"}
	if wip != "" {
		specs = append(specs, "+"+wip+":"+WIPRef)
	}
	return specs
}

// FetchRefspec brings the sandbox's branches back as remote-tracking
// branches under refs/remotes/<remoteName>/, without adding a remote to the
// operator's configuration.
func FetchRefspec(remoteName string) string {
	return "+refs/heads/*:refs/remotes/" + remoteName + "/*"
}

// Quote renders s as one single-quoted POSIX shell word.
func Quote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// SSHCommand is the GIT_SSH_COMMAND value that makes git use the managed
// ssh_config (aliases, identity, pinned host keys) for the sandbox alias.
func SSHCommand(sshPath, configFile string) string {
	return Quote(sshPath) + " -F " + Quote(configFile)
}

// Target is the sandbox side of a transfer: the SSH alias and the
// repository directory under the workspace.
type Target struct {
	Alias     string
	Workspace string
	Name      string
}

// Dir is the repository directory inside the sandbox.
func (t Target) Dir() string { return path.Join(t.Workspace, t.Name) }

// URL is the scp-like git URL of the sandbox repository.
func (t Target) URL() string { return t.Alias + ":" + t.Dir() }

// PrepareScript runs in the sandbox before the push: an empty repository
// unless the daemon's clone is already there (ADR-0019 section 7, D1), a
// push into the checked-out branch that also updates the working tree, and
// the HTTPS origin so the agent can push and open a pull request.
func PrepareScript(t Target, origin string) string {
	var b strings.Builder
	b.WriteString("set -e\n")
	fmt.Fprintf(&b, "d=%s\n", Quote(t.Dir()))
	b.WriteString("if [ ! -d \"$d/.git\" ]; then mkdir -p \"$d\"; git init -q \"$d\"; fi\n")
	b.WriteString("cd \"$d\"\n")
	b.WriteString("git config receive.denyCurrentBranch updateInstead\n")
	if origin != "" {
		fmt.Fprintf(&b, "if git remote get-url origin >/dev/null 2>&1; then git remote set-url origin %[1]s; else git remote add origin %[1]s; fi\n", Quote(origin))
	}
	return b.String()
}

// FinishScript runs in the sandbox after the push: it checks out the branch
// the operator is on (or the detached commit) and applies the snapshot of
// uncommitted changes to the working tree only, so the agent sees the same
// modified, deleted and new files the operator has, with the index at HEAD.
func FinishScript(t Target, c *Checkout, wip bool) string {
	var b strings.Builder
	b.WriteString("set -e\n")
	fmt.Fprintf(&b, "cd %s\n", Quote(t.Dir()))
	if c.Identity != nil {
		fmt.Fprintf(&b, "git config user.name %s\n", Quote(c.Identity.Name))
		fmt.Fprintf(&b, "git config user.email %s\n", Quote(c.Identity.Email))
	}
	switch {
	case c.Branch != "" && c.Head != "":
		fmt.Fprintf(&b, "git checkout -q -f %s\n", Quote(c.Branch))
	case c.Branch != "":
		// A branch without commits: nothing to check out, only point HEAD
		// at it so a first commit in the sandbox lands on the same name.
		fmt.Fprintf(&b, "git symbolic-ref HEAD %s\n", Quote("refs/heads/"+c.Branch))
	case c.Head != "":
		fmt.Fprintf(&b, "git checkout -q -f --detach %s\n", Quote(c.Head))
	}
	if wip {
		fmt.Fprintf(&b, "git read-tree -u --reset %s\n", WIPRef)
		b.WriteString("git reset -q\n")
		fmt.Fprintf(&b, "git update-ref -d %s\n", WIPRef)
	}
	return b.String()
}

// StatusScript lists the sandbox repository's branches and counts its
// uncommitted changes, for `smith fetch` and the check before a purge.
func StatusScript(t Target) string {
	return "set -e\ncd " + Quote(t.Dir()) + "\ngit for-each-ref --format='%(objectname) %(refname:strip=2)' refs/heads\necho " + statusSeparator + "\ngit status --porcelain=v1 | wc -l\n"
}

const statusSeparator = "--smith-status--"

// SandboxStatus is what StatusScript reported.
type SandboxStatus struct {
	// Branches maps branch name to commit.
	Branches map[string]string
	// Uncommitted is the number of changed or untracked paths in the
	// sandbox working tree; they do not travel with a fetch.
	Uncommitted int
}

// ParseStatus reads StatusScript's output.
func ParseStatus(out string) (SandboxStatus, error) {
	st := SandboxStatus{Branches: map[string]string{}}
	head, tail, ok := strings.Cut(out, statusSeparator+"\n")
	if !ok {
		return st, errors.New("unexpected status output from the sandbox")
	}
	for _, line := range strings.Split(strings.TrimSpace(head), "\n") {
		sha, name, ok := strings.Cut(strings.TrimSpace(line), " ")
		if ok && sha != "" && name != "" {
			st.Branches[name] = sha
		}
	}
	n := 0
	if _, err := fmt.Sscanf(strings.TrimSpace(tail), "%d", &n); err != nil {
		return st, errors.New("unexpected status output from the sandbox")
	}
	st.Uncommitted = n
	return st, nil
}

// Missing lists the sandbox branches whose tip commit this checkout does
// not have: work that would be lost with the sandbox.
func Missing(ctx context.Context, git Runner, dir string, st SandboxStatus) []string {
	var out []string
	for name, sha := range st.Branches {
		if _, err := git(ctx, dir, nil, nil, "cat-file", "-e", sha+"^{commit}"); err != nil {
			out = append(out, name)
		}
	}
	sortStrings(out)
	return out
}

func sortStrings(s []string) {
	for i := 1; i < len(s); i++ {
		for j := i; j > 0 && s[j-1] > s[j]; j-- {
			s[j-1], s[j] = s[j], s[j-1]
		}
	}
}

// SecretLike reports whether an untracked file's name looks like a
// credential (ADR-0015): such files need a second confirmation before they
// enter a sandbox. Example and template variants are not secrets.
func SecretLike(p string) bool {
	base := strings.ToLower(path.Base(filepath.ToSlash(p)))
	for _, safe := range []string{".example", ".sample", ".template", ".dist"} {
		if strings.HasSuffix(base, safe) {
			return false
		}
	}
	switch {
	case base == ".env" || strings.HasPrefix(base, ".env."):
		return true
	case base == ".netrc" || base == ".npmrc" || base == ".pypirc" || base == ".git-credentials":
		return true
	case strings.HasPrefix(base, "id_") && !strings.HasSuffix(base, ".pub"):
		return true
	}
	for _, ext := range []string{".pem", ".key", ".p12", ".pfx", ".kdbx", ".keystore", ".jks"} {
		if strings.HasSuffix(base, ext) {
			return true
		}
	}
	return strings.Contains(base, "credential") || strings.Contains(base, "secret")
}
