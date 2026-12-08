// Package atomicfile writes a file so that a reader never sees a partial
// one.
//
// The pattern is the usual write-temp-then-rename, with two details that the
// hand-written copies in this tree kept getting wrong: the temporary name is
// unique, so two writers cannot share it and clobber each other, and it is
// removed on every failure path instead of being left next to the target.
// The file and its directory are both synced, because a rename that is not
// durable can leave the old content after a power loss. A process killed
// between the create and the rename does leave its temporary behind; the
// next write to the same target sweeps temporaries older than an hour. A
// target that is a symbolic link (a file managed by a dotfiles tool) is
// written through to its target, not replaced by a regular file.
package atomicfile

import (
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Write replaces path with data. On any failure the target is left as it
// was and no temporary file survives.
func Write(path string, data []byte, perm os.FileMode) error {
	if target, err := filepath.EvalSymlinks(path); err == nil && target != path {
		if fi, err := os.Lstat(path); err == nil && fi.Mode()&os.ModeSymlink != 0 {
			path = target
		}
	}
	dir := filepath.Dir(path)
	sweepStale(dir, filepath.Base(path))
	f, err := os.CreateTemp(dir, "."+filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	fail := func(err error) error {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if _, err := f.Write(data); err != nil {
		return fail(err)
	}
	// CreateTemp always uses 0600; the caller's mode is applied explicitly so
	// that a file meant to be readable by others actually is.
	if err := f.Chmod(perm); err != nil {
		return fail(err)
	}
	if err := f.Sync(); err != nil {
		return fail(err)
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return syncDir(dir)
}

// sweepStale removes temporaries of base that an earlier writer left
// behind; one younger than an hour may belong to a writer still running.
func sweepStale(dir, base string) {
	matches, err := filepath.Glob(filepath.Join(dir, "."+base+".*"))
	if err != nil {
		return
	}
	for _, m := range matches {
		// CreateTemp appends digits only; anything else is not ours.
		suffix := strings.TrimPrefix(filepath.Base(m), "."+base+".")
		if suffix == "" || strings.Trim(suffix, "0123456789") != "" {
			continue
		}
		fi, err := os.Lstat(m)
		if err != nil || !fi.Mode().IsRegular() || time.Since(fi.ModTime()) < time.Hour {
			continue
		}
		_ = os.Remove(m)
	}
}

// syncDir makes the rename itself durable. A directory that cannot be opened
// for reading is not an error worth failing a completed write over.
func syncDir(dir string) error {

	// dir is the parent of the path the caller just wrote; it is opened
	// read-only to fsync it, never to read its content.
	d, err := os.Open(dir)
	if err != nil {
		return nil //nolint:nilerr // the data is already renamed into place
	}
	defer func() { _ = d.Close() }()
	return d.Sync()
}
