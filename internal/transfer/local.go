package transfer

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/darkodemic/smith/internal/ops"
)

// Modes given to everything a transfer leaves behind on either side: private
// to the owner, never executable unless --mode says so for a put.
const (
	FileMode = os.FileMode(0o600)
	DirMode  = os.FileMode(0o700)
)

// LocalFile is one regular file found under a local source or a downloaded
// tree.
type LocalFile struct {
	// Path is the absolute local path.
	Path string
	// Rel is the path relative to the walked root, "." separated by "/"
	// (empty for a root that is itself a file).
	Rel    string
	Size   int64
	SHA256 string
}

// Tree is the result of walking a local directory without following links.
type Tree struct {
	// Dirs holds every directory below the root, relative, parents first.
	Dirs []string
	// Files holds every regular file below the root.
	Files []LocalFile
	// Skipped names entries that are neither regular files nor directories
	// (symbolic links, sockets, devices); sftp would skip them too, so they
	// are reported instead of transferred.
	Skipped []string
}

// WalkSource collects what a recursive put would upload from root. Symbolic
// links are not followed: the operator names a tree, not what it points at.
func WalkSource(root string) (*Tree, error) {
	t := &Tree{}
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, rerr := filepath.Rel(root, p)
		if rerr != nil {
			return rerr
		}
		rel = filepath.ToSlash(rel)
		if err := CheckPathText(p); err != nil {
			return err
		}
		switch {
		case d.IsDir():
			if rel != "." {
				t.Dirs = append(t.Dirs, rel)
			}
		case d.Type().IsRegular():
			info, err := d.Info()
			if err != nil {
				return err
			}
			t.Files = append(t.Files, LocalFile{Path: p, Rel: rel, Size: info.Size()})
		default:
			// WalkDir never descends into a symbolic link, so a link to a
			// directory is skipped as a whole here.
			t.Skipped = append(t.Skipped, p)
		}
		return nil
	})
	if err != nil {
		var oe *ops.Error
		if errors.As(err, &oe) {
			return nil, err
		}
		return nil, ops.Wrap(ops.CategoryInvalidInput, err, "cannot read local source "+root+": "+err.Error())
	}
	sort.Strings(t.Dirs)
	sort.Slice(t.Files, func(i, j int) bool { return t.Files[i].Rel < t.Files[j].Rel })
	return t, nil
}

// SHA256File hashes a file and returns the hex digest and the byte count.
func SHA256File(p string) (string, int64, error) {
	f, err := os.Open(p)
	if err != nil {
		return "", 0, ops.Wrap(ops.CategoryInvalidInput, err, "cannot read "+p+": "+err.Error())
	}
	defer func() { _ = f.Close() }()
	return sha256Reader(f, p)
}

// sha256Root hashes rel inside a root, so that a path component swapped for
// a link while the walk runs cannot redirect the read.
func sha256Root(r *os.Root, rel string) (string, int64, error) {
	f, err := r.Open(rel)
	if err != nil {
		return "", 0, ops.Wrap(ops.CategoryBackend, err, "cannot read downloaded file "+rel+": "+err.Error())
	}
	defer func() { _ = f.Close() }()
	return sha256Reader(f, rel)
}

func sha256Reader(f io.Reader, name string) (string, int64, error) {
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return "", 0, ops.Wrap(ops.CategoryBackend, err, "cannot hash "+name+": "+err.Error())
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}

// DirSize sums the sizes of the regular files under dir without following
// links. It is what the download monitor polls.
func DirSize(dir string) (int64, error) {
	var total int64
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			return err
		}
		if d.Type().IsRegular() {
			if info, err := d.Info(); err == nil {
				total += info.Size()
			}
		}
		return nil
	})
	return total, err
}

// Sanitized is what a post-download walk found and fixed.
type Sanitized struct {
	Files []LocalFile
	// Removed lists paths that were deleted because they were not regular
	// files or directories. The transport never creates them, so their
	// presence means something else wrote into the staging area.
	Removed []string
	Total   int64
}

// Sanitize walks a downloaded tree (or single file) at root: symbolic links
// and special files are removed and reported, files get FileMode and
// directories DirMode, every file is hashed and the total is checked against
// maxBytes (S14: what comes out of the sandbox is untrusted input). Nothing
// is extracted or followed.
func Sanitize(root string, maxBytes int64) (*Sanitized, error) {
	res := &Sanitized{}
	info, err := os.Lstat(root)
	if err != nil {
		return nil, ops.Wrap(ops.CategoryBackend, err, "downloaded path missing: "+root)
	}
	if !info.IsDir() {
		if !info.Mode().IsRegular() {
			_ = os.Remove(root)
			res.Removed = append(res.Removed, root)
			return res, nil
		}
		if err := os.Chmod(root, FileMode); err != nil {
			return nil, ops.Wrap(ops.CategoryBackend, err, "cannot set mode of "+root)
		}
		sum, n, err := SHA256File(root)
		if err != nil {
			return nil, err
		}
		res.Files = append(res.Files, LocalFile{Path: root, Rel: "", Size: n, SHA256: sum})
		res.Total = n
		return checkTotal(res, maxBytes)
	}
	// Every change below goes through a root scoped to the download, so
	// that nothing can redirect it out of the staging area while it runs.
	r, err := os.OpenRoot(root)
	if err != nil {
		return nil, ops.Wrap(ops.CategoryBackend, err, "cannot open downloaded directory "+root)
	}
	defer func() { _ = r.Close() }()
	var dirs []string
	err = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, rerr := filepath.Rel(root, p)
		if rerr != nil {
			return rerr
		}
		switch {
		case d.IsDir():
			dirs = append(dirs, rel)
		case d.Type().IsRegular():
			if err := r.Chmod(rel, FileMode); err != nil {
				return err
			}
			sum, n, herr := sha256Root(r, rel)
			if herr != nil {
				return herr
			}
			res.Files = append(res.Files, LocalFile{Path: p, Rel: filepath.ToSlash(rel), Size: n, SHA256: sum})
			res.Total += n
		default:
			if rerr := r.Remove(rel); rerr != nil {
				return rerr
			}
			res.Removed = append(res.Removed, p)
		}
		return nil
	})
	if err != nil {
		return nil, ops.Wrap(ops.CategoryBackend, err, "cannot check downloaded files: "+err.Error())
	}
	for _, d := range dirs {
		if err := r.Chmod(d, DirMode); err != nil {
			return nil, ops.Wrap(ops.CategoryBackend, err, "cannot set mode of "+filepath.Join(root, d))
		}
	}
	return checkTotal(res, maxBytes)
}

func checkTotal(res *Sanitized, maxBytes int64) (*Sanitized, error) {
	if maxBytes > 0 && res.Total > maxBytes {
		return res, ops.Newf(ops.CategoryPrecondition, "downloaded %d bytes, more than the --max-bytes limit of %d", res.Total, maxBytes).
			WithRemediation("raise --max-bytes if the size is expected; nothing was kept")
	}
	return res, nil
}

// Move places a sanitized download from staging at final. A file replaces a
// file only with force; a directory merges into an existing directory only
// with force, file by file; a type mismatch or a symbolic link at the target
// is always refused. Targets are inspected with Lstat, so nothing is ever
// written through a link. It returns the final paths of the moved files.
func Move(staging, final string, force bool) ([]string, error) {
	src, err := os.Lstat(staging)
	if err != nil {
		return nil, ops.Wrap(ops.CategoryBackend, err, "staged download missing: "+staging)
	}
	dst, err := os.Lstat(final)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		if err := os.Rename(staging, final); err != nil {
			return nil, ops.Wrap(ops.CategoryBackend, err, "cannot place "+final+": "+err.Error())
		}
		return filesUnder(final)
	case err != nil:
		return nil, ops.Wrap(ops.CategoryBackend, err, "cannot inspect "+final)
	}
	if !force {
		return nil, existsError(final)
	}
	if dst.Mode()&fs.ModeSymlink != 0 {
		return nil, ops.New(ops.CategoryPrecondition, final+" is a symbolic link; a download never replaces or follows one").
			WithRemediation("remove the link and retry")
	}
	switch {
	case src.Mode().IsRegular() && dst.Mode().IsRegular():
		if err := os.Rename(staging, final); err != nil {
			return nil, ops.Wrap(ops.CategoryBackend, err, "cannot replace "+final+": "+err.Error())
		}
		return []string{final}, nil
	case src.IsDir() && dst.IsDir():
		return mergeDir(staging, final)
	default:
		return nil, ops.New(ops.CategoryPrecondition, final+" exists with a different type than the download").
			WithRemediation("remove it or choose another --out directory")
	}
}

// PlanMove reports what Move would refuse, without moving anything: the
// caller checks every destination of a multi-path get before the first one
// is placed.
func PlanMove(staging, final string, force bool) error {
	src, err := os.Lstat(staging)
	if err != nil {
		return ops.Wrap(ops.CategoryBackend, err, "staged download missing: "+staging)
	}
	dst, err := os.Lstat(final)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil
	case err != nil:
		return ops.Wrap(ops.CategoryBackend, err, "cannot inspect "+final)
	}
	if !force {
		return existsError(final)
	}
	if dst.Mode()&fs.ModeSymlink != 0 {
		return ops.New(ops.CategoryPrecondition, final+" is a symbolic link; a download never replaces or follows one").
			WithRemediation("remove the link and retry")
	}
	if (src.Mode().IsRegular() && dst.Mode().IsRegular()) || (src.IsDir() && dst.IsDir()) {
		return nil
	}
	return ops.New(ops.CategoryPrecondition, final+" exists with a different type than the download").
		WithRemediation("remove it or choose another --out directory")
}

func existsError(final string) error {
	return ops.New(ops.CategoryConflict, "local path "+final+" already exists").
		WithRemediation("pass --force to replace a file or merge into a directory, or choose another --out directory")
}

// mergeDir moves every file of a staged directory into an existing one,
// creating subdirectories as needed and replacing files in place. The
// caller has already established force. Both trees live under the --out
// directory (the staging area is created there), and every operation goes
// through a root scoped to it.
func mergeDir(staging, final string) ([]string, error) {
	base := filepath.Dir(final)
	stagingRel, err := filepath.Rel(base, staging)
	if err != nil || stagingRel == ".." || strings.HasPrefix(stagingRel, "../") {
		return nil, ops.New(ops.CategoryInternal, "staged download "+staging+" is not inside "+base)
	}
	finalRel := filepath.Base(final)
	r, err := os.OpenRoot(base)
	if err != nil {
		return nil, ops.Wrap(ops.CategoryBackend, err, "cannot open "+base)
	}
	defer func() { _ = r.Close() }()
	var moved []string
	err = filepath.WalkDir(staging, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, rerr := filepath.Rel(staging, p)
		if rerr != nil {
			return rerr
		}
		if rel == "." {
			return nil
		}
		src, dst := filepath.Join(stagingRel, rel), filepath.Join(finalRel, rel)
		target := filepath.Join(base, dst)
		info, lerr := r.Lstat(dst)
		exists := lerr == nil
		if exists && info.Mode()&fs.ModeSymlink != 0 {
			return ops.New(ops.CategoryPrecondition, target+" is a symbolic link; a download never replaces or follows one")
		}
		if d.IsDir() {
			if exists && !info.IsDir() {
				return ops.New(ops.CategoryPrecondition, target+" is a file but the download has a directory there")
			}
			if !exists {
				if err := r.Mkdir(dst, DirMode); err != nil {
					return err
				}
			}
			return nil
		}
		if exists && info.IsDir() {
			return ops.New(ops.CategoryPrecondition, target+" is a directory but the download has a file there")
		}
		if err := r.Rename(src, dst); err != nil {
			return err
		}
		moved = append(moved, target)
		return nil
	})
	if err != nil {
		var oe *ops.Error
		if errors.As(err, &oe) {
			return moved, err
		}
		return moved, ops.Wrap(ops.CategoryBackend, err, "cannot merge into "+final+": "+err.Error())
	}
	return moved, nil
}

// filesUnder lists the regular files at or below p.
func filesUnder(p string) ([]string, error) {
	var out []string
	err := filepath.WalkDir(p, func(q string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.Type().IsRegular() {
			out = append(out, q)
		}
		return nil
	})
	if err != nil {
		return nil, ops.Wrap(ops.CategoryBackend, err, "cannot list "+p)
	}
	return out, nil
}

// EnsureOutDir makes sure --out names a directory, creating it privately
// when it does not exist yet.
func EnsureOutDir(out string) (string, error) {
	abs, err := filepath.Abs(out)
	if err != nil {
		return "", ops.Wrap(ops.CategoryInvalidInput, err, "--out: "+err.Error())
	}
	if err := CheckPathText(abs); err != nil {
		return "", err
	}
	info, err := os.Stat(abs)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		// Only the leaf is created, private: making missing parents 0700 as
		// well would quietly take a shared directory (`--out /tmp/x/y` with
		// no /tmp/x) private to this account.
		if err := os.Mkdir(abs, DirMode); err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return "", ops.New(ops.CategoryInvalidInput, "the parent of --out "+abs+" does not exist").
					WithRemediation("create the parent directory first; only the last component of --out is created, with mode 0700")
			}
			return "", ops.Wrap(ops.CategoryInvalidInput, err, "cannot create --out directory "+abs+": "+err.Error())
		}
	case err != nil:
		return "", ops.Wrap(ops.CategoryInvalidInput, err, "--out "+abs+": "+err.Error())
	case !info.IsDir():
		return "", ops.New(ops.CategoryInvalidInput, "--out "+abs+" is not a directory")
	}
	return abs, nil
}

// StagingDir creates the private directory a download is staged in before it
// is moved into --out. It lives inside --out so that the final move is a
// rename on the same filesystem.
func StagingDir(out string) (string, error) {
	dir, err := os.MkdirTemp(out, ".smith-get-")
	if err != nil {
		return "", ops.Wrap(ops.CategoryBackend, err, "cannot create a staging directory in "+out+": "+err.Error())
	}
	if err := os.Chmod(dir, DirMode); err != nil {
		_ = os.RemoveAll(dir)
		return "", ops.Wrap(ops.CategoryBackend, err, "cannot protect the staging directory")
	}
	return dir, nil
}

// LocalName is the base name recorded in the registry: never a host path.
func LocalName(p string) string {
	return filepath.Base(strings.TrimRight(p, "/"))
}
