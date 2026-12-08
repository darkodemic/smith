package agentsetup

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/darkodemic/smith/internal/ops"
)

// Directories under the service dir, per setup: live/ mirrors the current
// revision and is what sandboxes of the setup mount; rev/<id>/ holds a
// revision a sandbox is pinned to.
const (
	liveDirName = "live"
	revDirName  = "rev"
)

// LiveDir is the tree sandboxes of a setup mount when they follow its
// current revision.
func (s *Service) LiveDir(name string) string { return filepath.Join(s.dir, name, liveDirName) }

// RevisionDir is the tree of one pinned revision.
func (s *Service) RevisionDir(name, id string) string {
	return filepath.Join(s.dir, name, revDirName, id)
}

// MaterializeLive brings live/ of a setup to its current revision. Each
// changed file is replaced by a rename inside its own directory, so a
// watcher in a sandbox sees one event per file and never half a file;
// unchanged files are not touched; files the revision no longer has go
// away. The tree is readable by every account because the sandbox user is
// not its owner in a rootless runtime; the setup directory above it stays
// private to the daemon's account on the host.
func (s *Service) MaterializeLive(ctx context.Context, name string) error {
	a, err := s.store.GetAgentSetup(ctx, name)
	if err != nil {
		return err
	}
	if a.CurrentRevision == "" {
		return nil
	}
	rev, err := s.Revision(ctx, a.CurrentRevision)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.materialize(rev, s.LiveDir(name))
}

// MaterializeRevision makes sure rev/<id>/ of a pinned revision exists and
// returns it. A pinned tree never changes once written.
func (s *Service) MaterializeRevision(ctx context.Context, name, id string) (string, error) {
	rev, err := s.Revision(ctx, id)
	if err != nil {
		return "", err
	}
	if rev.Setup != name {
		return "", ops.Newf(ops.CategoryInvalidInput, "revision %s belongs to setup %s, not %s", id, rev.Setup, name)
	}
	dir := s.RevisionDir(name, id)
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.materialize(rev, dir); err != nil {
		return "", err
	}
	return dir, nil
}

// materialize writes a revision into dir; the caller holds s.mu.
func (s *Service) materialize(rev *Revision, dir string) error {
	// The setups root is private whatever order things happen in: the
	// live trees below it are world-readable by design (the rootless uid
	// mapping needs that), so the root is the only thing between another
	// host account and every setup's mcp.json and skills.
	if err := ensureDir(s.dir, 0o700); err != nil {
		return err
	}
	if err := ensureDir(filepath.Dir(dir), 0o755); err != nil {
		return err
	}
	if err := ensureDir(dir, 0o755); err != nil {
		return err
	}
	want := map[string]FileEntry{}
	for _, f := range rev.Files {
		want[f.Path] = f
	}
	// Remove what the revision does not have first, so that a path that
	// turns from a file into a directory (or back) is free when written.
	if err := s.removeStray(dir, want); err != nil {
		return err
	}
	paths := make([]string, 0, len(want))
	for p := range want {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	for _, p := range paths {
		if err := s.placeFile(dir, want[p]); err != nil {
			return err
		}
	}
	return nil
}

// placeFile writes one file unless an identical one is already there.
func (s *Service) placeFile(dir string, f FileEntry) error {
	target := filepath.Join(dir, filepath.FromSlash(f.Path))
	parent := filepath.Dir(target)
	if err := ensureTree(dir, parent); err != nil {
		return err
	}
	if info, err := os.Lstat(target); err == nil {
		if info.Mode().IsRegular() && info.Size() == f.Size && uint32(info.Mode().Perm()) == f.Mode {
			if sum, err := hashPath(target); err == nil && sum == f.SHA256 {
				return nil
			}
		}
		if info.IsDir() {
			if err := os.RemoveAll(target); err != nil {
				return ops.Wrap(ops.CategoryBackend, err, "cannot replace "+target)
			}
		}
	}
	data, err := os.ReadFile(filepath.Join(s.BlobDir(), f.SHA256))
	if err != nil {
		return ops.Wrap(ops.CategoryInternal, err, "setup content "+f.SHA256+" for "+f.Path+" is missing")
	}
	if HashBytes(data) != f.SHA256 {
		return ops.Newf(ops.CategoryInternal, "setup content %s for %s is corrupt", f.SHA256, f.Path)
	}
	var suffix [6]byte
	_, _ = rand.Read(suffix[:])
	tmp := filepath.Join(parent, ".smith-tmp-"+hex.EncodeToString(suffix[:]))
	if err := os.WriteFile(tmp, data, 0o600); err != nil { //nolint:gosec // G703: the path is built from validated components, not taken from the request as given
		return ops.Wrap(ops.CategoryBackend, err, "cannot write "+target)
	}
	if err := os.Chmod(tmp, fs.FileMode(f.Mode)); err != nil {
		_ = os.Remove(tmp)
		return ops.Wrap(ops.CategoryBackend, err, "cannot write "+target)
	}
	if err := os.Rename(tmp, target); err != nil {
		_ = os.Remove(tmp)
		return ops.Wrap(ops.CategoryBackend, err, "cannot write "+target)
	}
	return nil
}

// removeStray deletes files, links and directories under dir that the
// revision does not have, deepest first.
func (s *Service) removeStray(dir string, want map[string]FileEntry) error {
	dirs := map[string]bool{}
	for p := range want {
		for d := parentDir(p); d != ""; d = parentDir(d) {
			dirs[d] = true
		}
	}
	var gone []string
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if p == dir {
			return nil
		}
		rel := filepath.ToSlash(strings.TrimPrefix(p, dir+string(filepath.Separator)))
		switch {
		case d.Type()&fs.ModeSymlink != 0:
			gone = append(gone, p)
		case d.IsDir():
			if !dirs[rel] {
				gone = append(gone, p)
				return filepath.SkipDir
			}
		default:
			if _, ok := want[rel]; !ok {
				gone = append(gone, p)
			}
		}
		return nil
	})
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return ops.Wrap(ops.CategoryBackend, err, "cannot read "+dir)
	}
	sort.Slice(gone, func(i, j int) bool { return len(gone[i]) > len(gone[j]) })
	for _, p := range gone {
		if err := os.RemoveAll(p); err != nil {
			return ops.Wrap(ops.CategoryBackend, err, "cannot remove "+p)
		}
	}
	return nil
}

// ensureDir creates dir with mode and refuses a symbolic link in its place.
func ensureDir(dir string, mode fs.FileMode) error {
	if info, err := os.Lstat(dir); err == nil {
		if !info.IsDir() {
			return ops.Newf(ops.CategoryBackend, "%s is not a directory", dir)
		}
		return os.Chmod(dir, mode)
	}
	if err := os.MkdirAll(dir, mode); err != nil {
		return ops.Wrap(ops.CategoryBackend, err, "cannot create "+dir)
	}
	return os.Chmod(dir, mode)
}

// ensureTree creates the directories from root down to dir, each a real
// directory readable by every account.
func ensureTree(root, dir string) error {
	rel, err := filepath.Rel(root, dir)
	if err != nil || strings.HasPrefix(rel, "..") {
		return ops.Newf(ops.CategoryInternal, "%s is outside %s", dir, root)
	}
	cur := root
	if rel == "." {
		return nil
	}
	for _, part := range strings.Split(rel, string(filepath.Separator)) {
		cur = filepath.Join(cur, part)
		info, err := os.Lstat(cur)
		switch {
		case err == nil && info.IsDir():
			continue
		case err == nil:
			// A file sits where the revision has a directory.
			if err := os.Remove(cur); err != nil {
				return ops.Wrap(ops.CategoryBackend, err, "cannot replace "+cur)
			}
		case !errors.Is(err, fs.ErrNotExist):
			return ops.Wrap(ops.CategoryBackend, err, "cannot inspect "+cur)
		}
		// World-readable on purpose: in a rootless runtime the sandbox user does
		// not own the tree, and the setup directory above it stays private.
		if err := os.Mkdir(cur, 0o755); err != nil {
			return ops.Wrap(ops.CategoryBackend, err, "cannot create "+cur)
		}
		if err := os.Chmod(cur, 0o755); err != nil {
			return ops.Wrap(ops.CategoryBackend, err, "cannot create "+cur)
		}
	}
	return nil
}

// MCPServers reads the mcpServers document of a revision from the blob
// store, for adapters that translate it instead of reading the mount.
func (s *Service) MCPServers(rev *Revision) (map[string]map[string]any, error) {
	for _, f := range rev.Files {
		if f.Path != SetupMCP {
			continue
		}
		data, err := os.ReadFile(filepath.Join(s.BlobDir(), f.SHA256))
		if err != nil {
			return nil, ops.Wrap(ops.CategoryInternal, err, "the setup's MCP configuration is missing")
		}
		var doc struct {
			Servers map[string]map[string]any `json:"mcpServers"`
		}
		if err := json.Unmarshal(data, &doc); err != nil {
			return nil, ops.Wrap(ops.CategoryInternal, err, "the setup's MCP configuration does not parse")
		}
		return doc.Servers, nil
	}
	return nil, nil
}
