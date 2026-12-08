package engine

import (
	"archive/tar"
	"bytes"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/darkodemic/smith/internal/ops"
)

// TarDirectory packs a directory into a deterministic tar build context.
// Entries are sorted, timestamps are zeroed and ownership is root so that
// the same tree always yields the same bytes. Symlinks are stored as links;
// sockets and devices are skipped.
func TarDirectory(dir string) ([]byte, error) {
	dir = filepath.Clean(dir)
	info, err := os.Stat(dir)
	if err != nil {
		return nil, ops.Wrap(ops.CategoryNotFound, err, "build context not readable: "+dir)
	}
	if !info.IsDir() {
		return nil, ops.New(ops.CategoryInvalidInput, "build context must be a directory: "+dir)
	}
	var paths []string
	err = filepath.WalkDir(dir, func(p string, d fs.DirEntry, werr error) error {
		if werr != nil {
			return werr
		}
		if p == dir {
			return nil
		}
		paths = append(paths, p)
		return nil
	})
	if err != nil {
		return nil, ops.Wrap(ops.CategoryBackend, err, "walking build context: "+err.Error())
	}
	sort.Strings(paths)
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, p := range paths {
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return nil, err
		}
		rel = filepath.ToSlash(rel)
		fi, err := os.Lstat(p)
		if err != nil {
			return nil, err
		}
		var hdr *tar.Header
		switch {
		case fi.Mode().IsDir():
			hdr = &tar.Header{Typeflag: tar.TypeDir, Name: rel + "/", Mode: int64(fi.Mode().Perm())}
		case fi.Mode().IsRegular():
			hdr = &tar.Header{Typeflag: tar.TypeReg, Name: rel, Mode: int64(fi.Mode().Perm()), Size: fi.Size()}
		case fi.Mode()&os.ModeSymlink != 0:
			target, err := os.Readlink(p)
			if err != nil {
				return nil, err
			}
			hdr = &tar.Header{Typeflag: tar.TypeSymlink, Name: rel, Linkname: target, Mode: 0o777}
		default:
			continue
		}
		hdr.ModTime = time.Unix(0, 0)
		hdr.Uid, hdr.Gid = 0, 0
		hdr.Uname, hdr.Gname = "root", "root"
		hdr.Format = tar.FormatPAX
		if err := tw.WriteHeader(hdr); err != nil {
			return nil, err
		}
		if hdr.Typeflag == tar.TypeReg {
			f, err := os.Open(filepath.Clean(p))
			if err != nil {
				return nil, err
			}
			_, cerr := io.Copy(tw, f)
			_ = f.Close()
			if cerr != nil {
				return nil, cerr
			}
		}
	}
	if err := tw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// TarFiles packs in-memory files into a tar build context. Keys are
// slash-separated relative paths.
func TarFiles(files map[string][]byte) ([]byte, error) {
	names := make([]string, 0, len(files))
	for n := range files {
		if strings.HasPrefix(n, "/") || strings.Contains(n, "..") {
			return nil, ops.New(ops.CategoryInvalidInput, "build context paths must be relative: "+n)
		}
		names = append(names, n)
	}
	sort.Strings(names)
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, n := range names {
		hdr := &tar.Header{Typeflag: tar.TypeReg, Name: n, Mode: 0o644, Size: int64(len(files[n])), ModTime: time.Unix(0, 0), Format: tar.FormatPAX}
		if err := tw.WriteHeader(hdr); err != nil {
			return nil, err
		}
		if _, err := tw.Write(files[n]); err != nil {
			return nil, err
		}
	}
	if err := tw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
