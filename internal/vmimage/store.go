package vmimage

import (
	"archive/tar"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/darkodemic/smith/internal/ops"
)

// Store keeps the imported guest images under Dir, one directory per
// image named by the hex of its digest, each with RootfsName, ManifestName
// and SeedDir. An import lands in a temporary sibling and is renamed into
// place, so a directory that exists is complete.
type Store struct {
	Dir string
}

// Image is one stored guest image.
type Image struct {
	Dir      string
	Manifest Manifest
}

// Rootfs is the path of the image's root disk.
func (im Image) Rootfs() string { return filepath.Join(im.Dir, RootfsName) }

// Seed is the path of the image's home seed directory.
func (im Image) Seed() string { return filepath.Join(im.Dir, SeedDir) }

// List returns every stored image, newest build first.
func (s Store) List(ctx context.Context) ([]Image, error) {
	entries, err := os.ReadDir(s.Dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, ops.Wrap(ops.CategoryBackend, err, "cannot list the guest image store "+s.Dir)
	}
	var out []Image
	for _, e := range entries {
		if !e.IsDir() || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		dir := filepath.Join(s.Dir, e.Name())
		m, err := ReadManifest(dir)
		if err != nil {
			// A directory without a valid manifest is not an image; the gc
			// of a later slice reports it.
			continue
		}
		if m.DigestHex() != e.Name() {
			continue
		}
		out = append(out, Image{Dir: dir, Manifest: m})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Manifest.BuiltAt.After(out[j].Manifest.BuiltAt) })
	return out, nil
}

// Resolve finds an image by tag (the newest build with that tag), by
// "sha256:<hex>" or by the bare hex digest. A missing image is a not-found
// error, as the container backend reports it.
func (s Store) Resolve(ctx context.Context, ref string) (Image, error) {
	if ref == "" {
		return Image{}, ops.New(ops.CategoryInvalidInput, "empty guest image reference")
	}
	hex := strings.TrimPrefix(ref, "sha256:")
	if len(hex) == 64 && strings.Trim(hex, "0123456789abcdef") == "" {
		dir := filepath.Join(s.Dir, hex)
		m, err := ReadManifest(dir)
		if ops.CategoryOf(err) == ops.CategoryNotFound {
			return Image{}, ops.New(ops.CategoryNotFound, "guest image "+ref+" is not in the store")
		}
		if err != nil {
			return Image{}, err
		}
		return Image{Dir: dir, Manifest: m}, nil
	}
	all, err := s.List(ctx)
	if err != nil {
		return Image{}, err
	}
	for _, im := range all {
		if im.Manifest.Tag == ref {
			return im, nil
		}
	}
	return Image{}, ops.New(ops.CategoryNotFound, "guest image "+ref+" is not in the store").
		WithRemediation("build it with smith-imagebuild vm and import it with smith image import --vm DIR")
}

// Remove deletes one image directory.
func (s Store) Remove(ctx context.Context, digest string) error {
	hex := strings.TrimPrefix(digest, "sha256:")
	if len(hex) != 64 || strings.Trim(hex, "0123456789abcdef") != "" {
		return ops.New(ops.CategoryInvalidInput, "guest image digest must be sha256:<64 hex>")
	}
	if err := os.RemoveAll(filepath.Join(s.Dir, hex)); err != nil {
		return ops.Wrap(ops.CategoryBackend, err, "cannot remove guest image "+digest)
	}
	return nil
}

// maxBundleFileBytes bounds one file inside a bundle; the root disk of a
// guest with Docker CE and the build tools is a few GiB.
const maxBundleFileBytes = 16 << 30

// Import takes a bundle (a tar stream of an image directory: ManifestName,
// RootfsName and SeedDir, as Bundle writes it) and stores it. The root disk
// must hash to the manifest's digest; an image that is already stored is
// left as it is and reported with present true. progress, when not nil,
// receives one line per file.
func (s Store) Import(ctx context.Context, bundle io.Reader, progress func(string)) (Image, bool, error) {
	if err := os.MkdirAll(s.Dir, 0o750); err != nil {
		return Image{}, false, ops.Wrap(ops.CategoryBackend, err, "cannot create the guest image store "+s.Dir)
	}
	tmp, err := os.MkdirTemp(s.Dir, ".import-*")
	if err != nil {
		return Image{}, false, ops.Wrap(ops.CategoryBackend, err, "cannot create an import directory in "+s.Dir)
	}
	cleanup := func() { _ = os.RemoveAll(tmp) }
	rootfsSum := ""
	var rootfsSize int64
	tr := tar.NewReader(bundle)
	for {
		if err := ctx.Err(); err != nil {
			cleanup()
			return Image{}, false, ops.Wrap(ops.CategoryInternal, err, "import cancelled")
		}
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			cleanup()
			return Image{}, false, ops.Wrap(ops.CategoryInvalidInput, err, "guest image bundle is not a tar stream")
		}
		name := filepath.Clean(hdr.Name)
		if name == "." || strings.HasPrefix(name, "..") || filepath.IsAbs(name) || strings.Contains(name, "/../") {
			cleanup()
			return Image{}, false, ops.New(ops.CategoryPolicy, "guest image bundle names a path outside its directory: "+hdr.Name)
		}
		dst := filepath.Join(tmp, name)
		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(dst, 0o755); err != nil {
				cleanup()
				return Image{}, false, ops.Wrap(ops.CategoryBackend, err, "cannot create "+dst)
			}
			continue
		case tar.TypeReg:
		default:
			cleanup()
			return Image{}, false, ops.New(ops.CategoryPolicy, "guest image bundle may hold only files and directories: "+hdr.Name)
		}
		if hdr.Size > maxBundleFileBytes {
			cleanup()
			return Image{}, false, ops.Newf(ops.CategoryInvalidInput, "guest image bundle file %s exceeds %d bytes", hdr.Name, maxBundleFileBytes)
		}
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			cleanup()
			return Image{}, false, ops.Wrap(ops.CategoryBackend, err, "cannot create "+filepath.Dir(dst))
		}
		perm := hdr.Mode & 0o755
		mode := os.FileMode(perm)
		if mode == 0 {
			mode = 0o644
		}
		f, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_EXCL, mode)
		if err != nil {
			cleanup()
			return Image{}, false, ops.Wrap(ops.CategoryBackend, err, "cannot create "+dst)
		}
		h := sha256.New()
		n, err := io.Copy(io.MultiWriter(f, h), io.LimitReader(tr, hdr.Size))
		_ = f.Close()
		if err != nil || n != hdr.Size {
			cleanup()
			return Image{}, false, ops.New(ops.CategoryInvalidInput, "guest image bundle is truncated at "+hdr.Name)
		}
		if name == RootfsName {
			rootfsSum, rootfsSize = hex.EncodeToString(h.Sum(nil)), n
		}
		if progress != nil {
			progress("stored " + name)
		}
	}
	m, err := ReadManifest(tmp)
	if err != nil {
		cleanup()
		return Image{}, false, ops.Coerce(err).WithRemediation("the bundle must carry " + ManifestName + " as smith-imagebuild vm writes it")
	}
	if rootfsSum == "" {
		cleanup()
		return Image{}, false, ops.New(ops.CategoryInvalidInput, "guest image bundle has no "+RootfsName)
	}
	if "sha256:"+rootfsSum != m.Digest || rootfsSize != m.Size {
		cleanup()
		return Image{}, false, ops.New(ops.CategoryInvalidInput, "guest image root disk does not match its manifest (digest or size); the bundle is corrupt").
			WithRemediation("re-run the import from an intact build directory")
	}
	final := filepath.Join(s.Dir, m.DigestHex())
	if existing, err := ReadManifest(final); err == nil {
		cleanup()
		return Image{Dir: final, Manifest: existing}, true, nil
	}
	if err := os.Rename(tmp, final); err != nil {
		cleanup()
		return Image{}, false, ops.Wrap(ops.CategoryBackend, err, "cannot move the imported guest image into place")
	}
	return Image{Dir: final, Manifest: m}, false, nil
}

// Bundle writes an image directory (ManifestName, RootfsName, SeedDir) as
// the tar stream Import reads: regular files and directories only, with the
// manifest first so that a reader can refuse early.
func Bundle(dir string, w io.Writer) error {
	m, err := ReadManifest(dir)
	if err != nil {
		return err
	}
	tw := tar.NewWriter(w)
	add := func(rel string) error {
		path := filepath.Join(dir, rel)
		st, err := os.Lstat(path)
		if err != nil {
			return ops.Wrap(ops.CategoryInvalidInput, err, "guest image directory lacks "+rel)
		}
		if st.Mode()&os.ModeSymlink != 0 {
			return ops.New(ops.CategoryPolicy, "guest image directory must not contain symlinks: "+rel)
		}
		if st.IsDir() {
			if err := tw.WriteHeader(&tar.Header{Name: rel + "/", Mode: 0o755, Typeflag: tar.TypeDir}); err != nil {
				return ops.Wrap(ops.CategoryInternal, err, "tar header failed for "+rel)
			}
			return nil
		}
		if !st.Mode().IsRegular() {
			return ops.New(ops.CategoryPolicy, "guest image directory may hold only files and directories: "+rel)
		}
		f, err := os.Open(path)
		if err != nil {
			return ops.Wrap(ops.CategoryBackend, err, "cannot read "+rel)
		}
		defer func() { _ = f.Close() }()
		mode := int64(st.Mode().Perm() & 0o755)
		if err := tw.WriteHeader(&tar.Header{Name: rel, Mode: mode, Size: st.Size(), Typeflag: tar.TypeReg, ModTime: st.ModTime()}); err != nil {
			return ops.Wrap(ops.CategoryInternal, err, "tar header failed for "+rel)
		}
		if _, err := io.Copy(tw, f); err != nil {
			return ops.Wrap(ops.CategoryBackend, err, "cannot copy "+rel)
		}
		return nil
	}
	if err := add(ManifestName); err != nil {
		return err
	}
	if err := add(RootfsName); err != nil {
		return err
	}
	seed := filepath.Join(dir, SeedDir)
	if st, err := os.Stat(seed); err == nil && st.IsDir() {
		err := filepath.WalkDir(seed, func(path string, d os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			rel, err := filepath.Rel(dir, path)
			if err != nil {
				return err
			}
			return add(filepath.ToSlash(rel))
		})
		if err != nil {
			if e, ok := ops.As(err); ok {
				return e
			}
			return ops.Wrap(ops.CategoryBackend, err, "cannot walk "+seed)
		}
	}
	_ = m
	if err := tw.Close(); err != nil {
		return ops.Wrap(ops.CategoryInternal, err, "tar finalize failed")
	}
	return nil
}
