package repos

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/darkodemic/smith/internal/gitenv"
	"github.com/darkodemic/smith/internal/ops"
)

// MaxScanDepth is how deep --repos-from-path descends below the given directory:
// the directory itself, its children, grandchildren and one more level. A
// repository is never descended into, so nested checkouts inside a working
// tree (vendored code, submodules) are not picked up.
const MaxScanDepth = 3

// RemoteFunc returns the `origin` URL of the checkout at dir, or an error
// when the checkout has no origin. Tests replace it; the default runs git.
type RemoteFunc func(ctx context.Context, dir string) (string, error)

// GitOrigin is the default RemoteFunc: `git -C dir remote get-url origin`.
func GitOrigin(ctx context.Context, dir string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", "-C", dir, "remote", "get-url", "origin")
	cmd.Env = append(gitenv.Environ(), "GIT_TERMINAL_PROMPT=0")
	out, err := cmd.Output()
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return "", errors.New(strings.TrimSpace(string(ee.Stderr)))
		}
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

// Scanned is one checkout the scan found and accepted.
type Scanned struct {
	Dir  string
	Spec Spec
}

// ScanResult is what a directory scan produced: the accepted checkouts in
// path order and the checkouts that were skipped, each with a reason.
type ScanResult struct {
	Repos   []Scanned
	Skipped []string
	// NoOrigin are the checkouts among Skipped that have no origin at all:
	// local-only repositories, which `smith up` transfers from a bound
	// folder instead (ADR-0019).
	NoOrigin []string
}

// Specs returns the accepted repositories in scan order.
func (r ScanResult) Specs() []Spec {
	out := make([]Spec, 0, len(r.Repos))
	for _, s := range r.Repos {
		out = append(out, s.Spec)
	}
	return out
}

// Scan walks dir up to MaxScanDepth for git checkouts (a `.git` directory),
// reads each one's origin and normalizes it to HTTPS. A checkout without an
// origin is skipped with a note; an origin that cannot be normalized is an
// error naming the checkout, because silently dropping a repository the
// operator expected in the sandbox is worse than a refused command.
func Scan(ctx context.Context, dir string, remote RemoteFunc) (ScanResult, error) {
	if remote == nil {
		remote = GitOrigin
	}
	var res ScanResult
	root, err := filepath.Abs(dir)
	if err != nil {
		return res, ops.Wrap(ops.CategoryInvalidInput, err, "cannot resolve "+dir)
	}
	info, err := os.Stat(root)
	if err != nil {
		return res, ops.Wrap(ops.CategoryInvalidInput, err, "cannot read "+root)
	}
	if !info.IsDir() {
		return res, ops.Newf(ops.CategoryInvalidInput, "%s is not a directory", root)
	}
	checkouts, err := FindCheckouts(root)
	if err != nil {
		return res, err
	}
	for _, c := range checkouts {
		origin, err := remote(ctx, c)
		if err != nil || origin == "" {
			why := "no origin remote"
			if err != nil && err.Error() != "" {
				why = err.Error()
			}
			res.Skipped = append(res.Skipped, c+": "+why)
			res.NoOrigin = append(res.NoOrigin, c)
			continue
		}
		u, err := Normalize(origin)
		if err != nil {
			return ScanResult{}, ops.Coerce(err).WithRemediation("fix or skip the checkout at " + c + ", or pass its HTTPS URL explicitly with --repo")
		}
		name := NameFromURL(u)
		if !ValidName(name) {
			return ScanResult{}, ops.Newf(ops.CategoryInvalidInput, "checkout %s: origin %s yields the layout name %q, which is not usable as a directory name", c, u, name).
				WithRemediation("pass it explicitly with --repo NAME=URL")
		}
		res.Repos = append(res.Repos, Scanned{Dir: c, Spec: Spec{Name: name, URL: u}})
	}
	if len(res.Repos) == 0 && len(res.Skipped) == 0 {
		return res, ops.Newf(ops.CategoryInvalidInput, "no git checkouts found under %s (depth %d)", root, MaxScanDepth)
	}
	return res, nil
}

// FindCheckouts lists the git checkouts (directories with a `.git`
// directory or a `.git` file of a linked worktree) under root, up to MaxScanDepth, in path order. It never
// descends into a checkout, a hidden directory or a symbolic link.
func FindCheckouts(root string) ([]string, error) {
	var checkouts []string
	if err := walk(root, 0, &checkouts); err != nil {
		return nil, err
	}
	sort.Strings(checkouts)
	return checkouts, nil
}

// walk collects directories that contain a .git entry, without descending
// into them, hidden directories or symbolic links.
func walk(dir string, depth int, out *[]string) error {
	if _, err := os.Lstat(filepath.Join(dir, ".git")); err == nil {
		// A .git directory, or a .git file pointing at the gitdir of a
		// linked worktree or a submodule: both are checkouts git works in
		// transparently (`git -C`), and the operator's own rule is to work
		// in `.worktrees/<name>`, which would otherwise be sent as a plain
		// folder without its history.
		*out = append(*out, dir)
		return nil
	}
	if depth >= MaxScanDepth {
		return nil
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return ops.Wrap(ops.CategoryInvalidInput, err, "cannot read "+dir)
	}
	for _, e := range entries {
		if !e.IsDir() || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		if err := walk(filepath.Join(dir, e.Name()), depth+1, out); err != nil {
			return err
		}
	}
	return nil
}

// Merge combines explicit --repo entries with scanned ones: explicit entries
// come first and win over a scanned entry with the same URL, so an operator
// resolves a name collision or pins a ref by repeating the repository with
// --repo NAME=URL#REF.
func Merge(explicit []Spec, scanned []Spec) []Spec {
	byURL := map[string]bool{}
	out := make([]Spec, 0, len(explicit)+len(scanned))
	for _, s := range explicit {
		byURL[strings.TrimSuffix(s.URL, ".git")] = true
		out = append(out, s)
	}
	for _, s := range scanned {
		if byURL[strings.TrimSuffix(s.URL, ".git")] {
			continue
		}
		out = append(out, s)
	}
	return out
}
