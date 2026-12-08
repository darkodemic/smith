package localrepo

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/transfer"
)

// Folders without git (ADR-0019 section 9, decision B-b). A bound folder
// that holds no git checkout travels as plain files over SFTP. Which files
// travel is decided the way git decides untracked files: a temporary git
// directory outside the folder lists everything .gitignore (and the
// operator's global ignore) does not exclude, so no .git is ever created in
// the operator's folder. Every file is recorded with its git blob ID in the
// SHA-256 object format; the same IDs computed inside the sandbox show what
// the agent changed, which `smith fetch` brings back and `smith destroy
// --purge` protects.

// FolderFile is one file of a folder snapshot.
type FolderFile struct {
	// Rel is the path below the folder, separated by "/".
	Rel  string
	Size int64
	// Exec is true when the owner may execute the file locally.
	Exec bool
	// ID is the file's git blob ID (SHA-256 object format).
	ID string
}

// FolderSnapshot is what a folder without git sends into a sandbox.
type FolderSnapshot struct {
	Dir   string
	Files []FolderFile
	// Skipped lists what does not travel, as "path: reason".
	Skipped []string
	Bytes   int64
}

// IDs maps every file of the snapshot to its ID.
func (s *FolderSnapshot) IDs() map[string]string {
	out := make(map[string]string, len(s.Files))
	for _, f := range s.Files {
		out[f.Rel] = f.ID
	}
	return out
}

// tempGitDir creates an empty bare repository in the SHA-256 object format
// outside every folder this package reads, and returns it with its cleanup.
func tempGitDir(ctx context.Context, git Runner) (string, func(), error) {
	dir, err := os.MkdirTemp("", "smith-folder-")
	if err != nil {
		return "", nil, ops.Wrap(ops.CategoryBackend, err, "cannot create a temporary git directory")
	}
	cleanup := func() { _ = os.RemoveAll(dir) }
	if _, err := git(ctx, dir, nil, nil, "init", "-q", "--bare", "--object-format=sha256", "."); err != nil {
		cleanup()
		return "", nil, ops.Wrap(ops.CategoryBackend, err, "git cannot create a SHA-256 repository (git 2.29 or newer is needed)")
	}
	return dir, cleanup, nil
}

// ListFolder lists the files of dir that travel: everything .gitignore does
// not exclude, regular files only, each with its ID unless hash is false.
// dir itself is never written to.
func ListFolder(ctx context.Context, git Runner, dir string, hash bool) (*FolderSnapshot, error) {
	gitDir, cleanup, err := tempGitDir(ctx, git)
	if err != nil {
		return nil, err
	}
	defer cleanup()
	out, err := git(ctx, dir, nil, nil, "--git-dir="+gitDir, "--work-tree=.", "ls-files", "-z", "--others", "--exclude-standard")
	if err != nil {
		return nil, ops.Wrap(ops.CategoryBackend, err, "cannot list the files of "+dir)
	}
	snap := &FolderSnapshot{Dir: dir}
	var rels []string
	for _, rel := range strings.Split(out, "\x00") {
		if rel == "" {
			continue
		}
		if strings.HasSuffix(rel, "/") {
			snap.Skipped = append(snap.Skipped, strings.TrimSuffix(rel, "/")+": a nested git repository")
			continue
		}
		if vcsComponent(rel) {
			snap.Skipped = append(snap.Skipped, rel+": inside a version control directory")
			continue
		}
		if err := transfer.CheckPathText(rel); err != nil {
			snap.Skipped = append(snap.Skipped, rel+": a name SFTP cannot carry")
			continue
		}
		info, err := os.Lstat(filepath.Join(dir, filepath.FromSlash(rel)))
		if err != nil {
			continue
		}
		if !info.Mode().IsRegular() {
			snap.Skipped = append(snap.Skipped, rel+": "+kindOf(info.Mode()))
			continue
		}
		rels = append(rels, rel)
		snap.Files = append(snap.Files, FolderFile{Rel: rel, Size: info.Size(), Exec: info.Mode().Perm()&0o100 != 0})
		snap.Bytes += info.Size()
	}
	if hash {
		ids, err := hashPaths(ctx, git, gitDir, dir, rels)
		if err != nil {
			return nil, err
		}
		for i := range snap.Files {
			snap.Files[i].ID = ids[i]
		}
	}
	sort.Slice(snap.Files, func(i, j int) bool { return snap.Files[i].Rel < snap.Files[j].Rel })
	sort.Strings(snap.Skipped)
	return snap, nil
}

// HashFiles returns the IDs of the given files below dir, keyed by path.
// Files that are missing or not regular are left out.
func HashFiles(ctx context.Context, git Runner, dir string, rels []string) (map[string]string, error) {
	var present []string
	for _, rel := range rels {
		info, err := os.Lstat(filepath.Join(dir, filepath.FromSlash(rel)))
		if err == nil && info.Mode().IsRegular() {
			present = append(present, rel)
		}
	}
	out := map[string]string{}
	if len(present) == 0 {
		return out, nil
	}
	gitDir, cleanup, err := tempGitDir(ctx, git)
	if err != nil {
		return nil, err
	}
	defer cleanup()
	ids, err := hashPaths(ctx, git, gitDir, dir, present)
	if err != nil {
		return nil, err
	}
	for i, rel := range present {
		out[rel] = ids[i]
	}
	return out, nil
}

// hashPaths runs one `git hash-object --no-filters --stdin-paths` for all
// paths, relative to dir. --no-filters hashes the bytes as they are, so
// .gitattributes cannot make two different files look equal.
func hashPaths(ctx context.Context, git Runner, gitDir, dir string, rels []string) ([]string, error) {
	if len(rels) == 0 {
		return nil, nil
	}
	in := strings.Join(rels, "\n") + "\n"
	out, err := git(ctx, dir, nil, strings.NewReader(in), "--git-dir="+gitDir, "hash-object", "--no-filters", "--stdin-paths")
	if err != nil {
		return nil, ops.Wrap(ops.CategoryBackend, err, "cannot hash the files of "+dir)
	}
	ids := strings.Fields(out)
	if len(ids) != len(rels) {
		return nil, ops.Newf(ops.CategoryBackend, "git hashed %d of %d files in %s", len(ids), len(rels), dir)
	}
	return ids, nil
}

func kindOf(m fs.FileMode) string {
	switch {
	case m&fs.ModeSymlink != 0:
		return "a symbolic link"
	case m.IsDir():
		return "a directory"
	}
	return "a special file"
}

// folderStatusSeparator divides the paths from their IDs in the output of
// FolderStatusScript.
const folderStatusSeparator = "--smith-ids--"

// FolderStatusScript lists, inside the sandbox, the regular files of the
// folder that its .gitignore does not exclude, then their IDs in the same
// order. A missing folder prints nothing: everything was deleted.
func FolderStatusScript(t Target) string {
	var b strings.Builder
	b.WriteString("set -e\n")
	fmt.Fprintf(&b, "d=%s\n", Quote(t.Dir()))
	b.WriteString("[ -d \"$d\" ] || exit 0\n")
	b.WriteString("cd \"$d\"\n")
	b.WriteString("g=$(mktemp -d)\n")
	b.WriteString("trap 'rm -rf \"$g\"' EXIT\n")
	b.WriteString("git init -q --bare --object-format=sha256 \"$g\"\n")
	b.WriteString("git --git-dir=\"$g\" --work-tree=. ls-files -z --others --exclude-standard | tr '\\000' '\\n' | " +
		"while IFS= read -r f; do if [ -f \"$f\" ] && [ ! -L \"$f\" ]; then printf '%s\\n' \"$f\"; fi; done > \"$g/list\"\n")
	b.WriteString("cat \"$g/list\"\n")
	b.WriteString("echo " + folderStatusSeparator + "\n")
	b.WriteString("git --git-dir=\"$g\" hash-object --no-filters --stdin-paths < \"$g/list\"\n")
	return b.String()
}

// ParseFolderStatus reads the output of FolderStatusScript into path -> ID.
// Names the SFTP grammar cannot carry are left out: they could neither have
// arrived nor be fetched.
func ParseFolderStatus(out string) (map[string]string, error) {
	files := map[string]string{}
	if strings.TrimSpace(out) == "" {
		return files, nil
	}
	head, ids, ok := strings.Cut(out, folderStatusSeparator+"\n")
	if !ok {
		return nil, ops.New(ops.CategoryBackend, "the folder status from the sandbox is incomplete")
	}
	paths := strings.Split(strings.TrimSuffix(head, "\n"), "\n")
	if head == "" {
		paths = nil
	}
	sums := strings.Fields(ids)
	if len(paths) != len(sums) {
		return nil, ops.Newf(ops.CategoryBackend, "the sandbox listed %d files but hashed %d", len(paths), len(sums))
	}
	for i, p := range paths {
		if transfer.CheckPathText(p) != nil || p == "" || strings.HasPrefix(p, "/") || strings.Contains("/"+p+"/", "/../") {
			continue
		}
		// A .git/config written into the fetched folder would run its
		// commands (core.fsmonitor, core.pager, credential.helper) the first
		// time the operator runs git there; the sandbox decides these paths,
		// so they are dropped whatever the honest listing would contain.
		if vcsComponent(p) {
			continue
		}
		files[path.Clean(p)] = sums[i]
	}
	return files, nil
}

// vcsComponent reports whether a slash-separated path has a version control
// directory among its components.
func vcsComponent(p string) bool {
	for _, c := range strings.Split(p, "/") {
		switch c {
		case ".git", ".hg", ".svn", ".bzr":
			return true
		}
	}
	return false
}

// FolderChanges is what differs between two folder states.
type FolderChanges struct {
	Changed, Added, Deleted []string
}

// Empty reports whether nothing differs.
func (c FolderChanges) Empty() bool {
	return len(c.Changed) == 0 && len(c.Added) == 0 && len(c.Deleted) == 0
}

// String summarizes the changes: "3 changed, 1 new, 2 deleted".
func (c FolderChanges) String() string {
	var parts []string
	if n := len(c.Changed); n > 0 {
		parts = append(parts, fmt.Sprintf("%d changed", n))
	}
	if n := len(c.Added); n > 0 {
		parts = append(parts, fmt.Sprintf("%d new", n))
	}
	if n := len(c.Deleted); n > 0 {
		parts = append(parts, fmt.Sprintf("%d deleted", n))
	}
	if len(parts) == 0 {
		return "no changes"
	}
	return strings.Join(parts, ", ")
}

// CompareFolder compares the state the operator has seen (base) with the
// state in the sandbox (now).
func CompareFolder(base, now map[string]string) FolderChanges {
	var c FolderChanges
	for p, id := range now {
		old, ok := base[p]
		switch {
		case !ok:
			c.Added = append(c.Added, p)
		case old != id:
			c.Changed = append(c.Changed, p)
		}
	}
	for p := range base {
		if _, ok := now[p]; !ok {
			c.Deleted = append(c.Deleted, p)
		}
	}
	sort.Strings(c.Changed)
	sort.Strings(c.Added)
	sort.Strings(c.Deleted)
	return c
}
