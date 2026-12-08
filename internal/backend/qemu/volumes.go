package qemu

import (
	"archive/tar"
	"context"
	"errors"
	"io"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"github.com/darkodemic/smith/internal/backend"
	"github.com/darkodemic/smith/internal/ops"
)

// The persistent data of a VM sandbox are plain directories on the host
// (ADR-0037 D3): the guest sees them through virtiofs as the sandbox user,
// the host side initializes, reads, writes and archives them directly, with
// no helper container. The owner on the host is the daemon account; the
// guest's id translation maps it to the sandbox user.

// volumeDir maps a volume of the spec to its directory.
func (b *Backend) volumeDir(spec backend.SandboxSpec, v backend.VolumeSpec) (string, error) {
	role, err := volumeRole(spec, v.MountPath)
	if err != nil {
		return "", err
	}
	return filepath.Join(b.vmDir(spec.SandboxID), role), nil
}

// volumeRole names the share of a mount path: workspace, home or cache.
func volumeRole(spec backend.SandboxSpec, mountPath string) (string, error) {
	switch mountPath {
	case spec.Workspace:
		return "workspace", nil
	case spec.Home:
		return "home", nil
	case "/cache":
		return "cache", nil
	}
	return "", ops.Newf(ops.CategoryInvalidInput, "the VM backend has no share for mount path %q", mountPath)
}

// EnsureVolumes implements backend.Backend.
func (b *Backend) EnsureVolumes(ctx context.Context, spec backend.SandboxSpec) error {
	_, err := b.EnsureVolumesDetailed(ctx, spec)
	return err
}

// EnsureVolumesDetailed implements backend.VolumeInitializer: the share
// directories and the Docker disk exist afterwards; the names of the ones
// created now are returned so that the service initializes them.
func (b *Backend) EnsureVolumesDetailed(ctx context.Context, spec backend.SandboxSpec) ([]string, error) {
	if err := b.validateSpec(spec); err != nil {
		return nil, err
	}
	var created []string
	for _, v := range spec.Volumes {
		dir, err := b.volumeDir(spec, v)
		if err != nil {
			return nil, err
		}
		if _, err := os.Stat(dir); err == nil {
			continue
		}
		if err := os.MkdirAll(dir, 0o750); err != nil {
			return nil, ops.Wrap(ops.CategoryBackend, err, "cannot create "+dir)
		}
		created = append(created, v.Name)
	}
	disk := filepath.Join(b.vmDir(spec.SandboxID), dockerDiskFile)
	if _, err := os.Stat(disk); errors.Is(err, os.ErrNotExist) {
		size := strconv.FormatInt(int64(b.cfg.DockerDiskMax), 10)
		if out, err := b.exec(ctx, b.qemuImg(), "create", "-q", "-f", "qcow2", disk, size); err != nil {
			return nil, ops.Wrap(ops.CategoryBackend, err, "cannot create the Docker disk: "+out)
		}
	}
	return created, nil
}

// InitVolumes implements backend.VolumeInitializer: the home gets the
// image's seed once, the others get their marker. Ownership stays the
// daemon's; the guest maps it to the sandbox user.
func (b *Backend) InitVolumes(ctx context.Context, spec backend.SandboxSpec, names []string) error {
	want := map[string]bool{}
	for _, n := range names {
		want[n] = true
	}
	for _, v := range spec.Volumes {
		if !want[v.Name] {
			continue
		}
		dir, err := b.volumeDir(spec, v)
		if err != nil {
			return err
		}
		mark := filepath.Join(dir, initializedMark)
		if _, err := os.Stat(mark); err == nil {
			continue
		}
		if v.MountPath == spec.Home {
			im, err := b.images.Resolve(ctx, spec.Image)
			if err != nil {
				return err
			}
			if err := copyTree(filepath.Join(im.Seed(), "home-dev"), dir); err != nil {
				return err
			}
		}
		if err := os.WriteFile(mark, nil, 0o600); err != nil {
			return ops.Wrap(ops.CategoryBackend, err, "cannot mark "+dir+" initialized")
		}
	}
	return nil
}

// copyTree copies regular files and directories; the seed has nothing else.
func copyTree(src, dst string) error {
	if _, err := os.Stat(src); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	var files []string
	err := filepath.WalkDir(src, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.Type()&os.ModeSymlink != 0 {
			return ops.New(ops.CategoryPolicy, "the seed must not contain symlinks: "+p)
		}
		rel, err := filepath.Rel(src, p)
		if err != nil {
			return err
		}
		files = append(files, rel)
		return nil
	})
	if err != nil {
		if e, ok := ops.As(err); ok {
			return e
		}
		return ops.Wrap(ops.CategoryBackend, err, "cannot read the seed "+src)
	}
	for _, rel := range files {
		if strings.HasPrefix(rel, "..") || filepath.IsAbs(rel) {
			return ops.New(ops.CategoryPolicy, "the seed names a path outside itself: "+rel)
		}
		from, to := filepath.Join(src, rel), filepath.Join(dst, rel)
		st, err := os.Stat(from)
		if err != nil {
			return ops.Wrap(ops.CategoryBackend, err, "cannot stat "+from)
		}
		if st.IsDir() {
			if err := os.MkdirAll(to, 0o750); err != nil {
				return ops.Wrap(ops.CategoryBackend, err, "cannot create "+to)
			}
			continue
		}
		data, err := os.ReadFile(from)
		if err != nil {
			return ops.Wrap(ops.CategoryBackend, err, "cannot read "+from)
		}
		if err := os.WriteFile(to, data, st.Mode().Perm()&0o755|0o600); err != nil { //nolint:gosec // G703: rel comes from WalkDir under src and is checked above
			return ops.Wrap(ops.CategoryBackend, err, "cannot write "+to)
		}
	}
	return nil
}

// DestroyVolumes implements backend.Backend: the purge path removes every
// share, the Docker disk and the seed.
func (b *Backend) DestroyVolumes(ctx context.Context, sandboxID string, names []string) error {
	if !sandboxIDRE.MatchString(sandboxID) {
		return ops.New(ops.CategoryInvalidInput, "sandbox id must be a UUID")
	}
	dir := b.vmDir(sandboxID)
	if runs, err := os.ReadDir(filepath.Join(dir, runsDirName)); err == nil && len(runs) > 0 {
		for _, r := range runs {
			if info, err := b.readRun(sandboxID, r.Name()); err == nil {
				if st, err := b.sd.show(ctx, unitName(sandboxID, info.RunID, "")); err == nil && st.Active == "active" {
					return ops.New(ops.CategoryConflict, "the VM of sandbox "+sandboxID+" is still running").
						WithRemediation("stop it first")
				}
			}
		}
	}
	if err := os.RemoveAll(dir); err != nil {
		return ops.Wrap(ops.CategoryBackend, err, "cannot remove "+dir)
	}
	return nil
}

// ListVolumes implements backend.ResourceLister for gc: every share
// directory of every VM sandbox under the state directory.
func (b *Backend) ListVolumes(ctx context.Context) ([]backend.VolumeRef, error) {
	entries, err := os.ReadDir(filepath.Join(b.stateDir, "sandboxes"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, ops.Wrap(ops.CategoryBackend, err, "cannot list sandboxes")
	}
	var out []backend.VolumeRef
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		for _, role := range []string{"workspace", "home", "cache"} {
			if _, err := os.Stat(filepath.Join(b.vmDir(e.Name()), role)); err == nil {
				out = append(out, backend.VolumeRef{Name: "smith-" + e.Name() + "-" + role, SandboxID: e.Name(), Role: role})
			}
		}
	}
	return out, nil
}

// --- VolumeFileAccess ---------------------------------------------------

const defaultMaxFileBytes = 8 << 20

func validateFileRequest(root string, paths []string) error {
	if !path.IsAbs(root) || root != path.Clean(root) || strings.ContainsAny(root, "\x00\n") {
		return ops.Newf(ops.CategoryInvalidInput, "configuration root %q must be an absolute clean path", root)
	}
	for _, p := range paths {
		if p == "" || path.IsAbs(p) || p != path.Clean(p) || strings.HasPrefix(p, "..") || strings.ContainsAny(p, "\x00\n:") {
			return ops.Newf(ops.CategoryInvalidInput, "configuration path %q must be a clean relative path without ':'", p)
		}
	}
	return nil
}

// hostRoot maps a guest-absolute root inside one of the volumes to the
// host directory.
func (b *Backend) hostRoot(spec backend.SandboxSpec, root string) (string, error) {
	for _, v := range spec.Volumes {
		if root == v.MountPath || strings.HasPrefix(root, v.MountPath+"/") {
			dir, err := b.volumeDir(spec, v)
			if err != nil {
				return "", err
			}
			rel := strings.TrimPrefix(root, v.MountPath)
			return filepath.Join(dir, filepath.FromSlash(rel)), nil
		}
	}
	return "", ops.Newf(ops.CategoryInvalidInput, "root %q is not inside a volume of the sandbox", root)
}

// noSymlinkOnPath refuses a target whose path crosses a symlink anywhere
// below base.
func noSymlinkOnPath(base, rel string) error {
	cur := base
	for _, part := range strings.Split(filepath.ToSlash(rel), "/") {
		if part == "" {
			continue
		}
		cur = filepath.Join(cur, part)
		st, err := os.Lstat(cur)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return ops.Wrap(ops.CategoryBackend, err, "cannot stat "+cur)
		}
		if st.Mode()&os.ModeSymlink != 0 {
			return ops.New(ops.CategoryPolicy, "symbolic link on the path of "+rel)
		}
	}
	return nil
}

// ReadVolumeFiles implements backend.VolumeFileAccess.
func (b *Backend) ReadVolumeFiles(ctx context.Context, spec backend.SandboxSpec, req backend.VolumeFileRequest) (map[string][]byte, error) {
	if err := validateFileRequest(req.Root, req.Paths); err != nil {
		return nil, err
	}
	out := map[string][]byte{}
	if len(req.Paths) == 0 {
		return out, nil
	}
	base, err := b.hostRoot(spec, req.Root)
	if err != nil {
		return nil, err
	}
	limit := req.MaxBytes
	if limit <= 0 {
		limit = defaultMaxFileBytes
	}
	var total int64
	for _, rel := range req.Paths {
		if err := noSymlinkOnPath(base, rel); err != nil {
			return nil, err
		}
		p := filepath.Join(base, filepath.FromSlash(rel))
		st, err := os.Lstat(p)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, ops.Wrap(ops.CategoryBackend, err, "cannot stat "+rel)
		}
		if !st.Mode().IsRegular() {
			return nil, ops.New(ops.CategoryPolicy, rel+" is not a regular file")
		}
		total += st.Size()
		if total > limit {
			return nil, ops.Newf(ops.CategoryInvalidInput, "the requested files exceed %d bytes", limit)
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return nil, ops.Wrap(ops.CategoryBackend, err, "cannot read "+rel)
		}
		out[rel] = data
	}
	return out, nil
}

// WriteVolumeFiles implements backend.VolumeFileAccess.
func (b *Backend) WriteVolumeFiles(ctx context.Context, spec backend.SandboxSpec, req backend.VolumeWriteRequest) error {
	paths := make([]string, 0, len(req.Files)+len(req.Remove))
	for p := range req.Files {
		paths = append(paths, p)
	}
	paths = append(paths, req.Remove...)
	if err := validateFileRequest(req.Root, paths); err != nil {
		return err
	}
	if len(paths) == 0 {
		return nil
	}
	base, err := b.hostRoot(spec, req.Root)
	if err != nil {
		return err
	}
	for rel, data := range req.Files {
		if err := noSymlinkOnPath(base, rel); err != nil {
			return err
		}
		p := filepath.Join(base, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
			return ops.Wrap(ops.CategoryBackend, err, "cannot create the directory of "+rel)
		}
		tmp := p + ".smith-tmp"
		if err := os.WriteFile(tmp, data, 0o600); err != nil {
			return ops.Wrap(ops.CategoryBackend, err, "cannot write "+rel)
		}
		if err := os.Rename(tmp, p); err != nil {
			return ops.Wrap(ops.CategoryBackend, err, "cannot replace "+rel)
		}
	}
	for _, rel := range req.Remove {
		if err := noSymlinkOnPath(base, rel); err != nil {
			return err
		}
		if err := os.Remove(filepath.Join(base, filepath.FromSlash(rel))); err != nil && !errors.Is(err, os.ErrNotExist) {
			return ops.Wrap(ops.CategoryBackend, err, "cannot remove "+rel)
		}
	}
	return nil
}

// --- VolumeArchiver ------------------------------------------------------

// ArchiveVolume implements backend.VolumeArchiver: a tar stream of the
// share, paths relative to it, regular files and directories only.
func (b *Backend) ArchiveVolume(ctx context.Context, spec backend.SandboxSpec, mountPath string) (io.ReadCloser, error) {
	role, err := volumeRole(spec, mountPath)
	if err != nil {
		return nil, err
	}
	dir := filepath.Join(b.vmDir(spec.SandboxID), role)
	base := path.Base(mountPath)
	// The walk only lists; the files are read afterwards, outside the
	// callback, from the paths it recorded.
	var entries []string
	err = filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil || rel == "." || rel == initializedMark {
			return err
		}
		entries = append(entries, rel)
		return nil
	})
	if err != nil {
		return nil, ops.Wrap(ops.CategoryBackend, err, "cannot list "+dir)
	}
	pr, pw := io.Pipe()
	go func() {
		tw := tar.NewWriter(pw)
		err := func() error {
			for _, rel := range entries {
				p := filepath.Join(dir, rel)
				st, err := os.Lstat(p)
				if err != nil {
					return err
				}
				hdr, err := tar.FileInfoHeader(st, "")
				if err != nil {
					return err
				}
				// The names sit under the base name of the mount, as the
				// container backend's archive of the same path has them.
				hdr.Name = base + "/" + filepath.ToSlash(rel)
				if st.IsDir() {
					hdr.Name += "/"
				}
				hdr.Uid, hdr.Gid, hdr.Uname, hdr.Gname = 1000, 1000, spec.User, spec.User
				if st.Mode()&os.ModeSymlink != 0 {
					target, err := os.Readlink(p)
					if err != nil {
						return err
					}
					hdr.Linkname = target
				}
				if err := tw.WriteHeader(hdr); err != nil {
					return err
				}
				if !st.Mode().IsRegular() {
					continue
				}
				f, err := os.Open(p)
				if err != nil {
					return err
				}
				_, err = io.Copy(tw, f)
				_ = f.Close()
				if err != nil {
					return err
				}
			}
			return tw.Close()
		}()
		_ = pw.CloseWithError(err)
	}()
	return pr, nil
}

// RestoreVolume implements backend.VolumeArchiver: the archive's regular
// files, directories and symlinks, named under the base name of the mount
// as ArchiveVolume names them, land under the share; absolute names, parent
// references, links leaving the share and any entry whose path runs through
// a link are refused. The extract runs on the host as the runtime account,
// so it never follows a link it finds on its way: a chain of links, each
// inside the share on its own, would otherwise carry a file out of it.
func (b *Backend) RestoreVolume(ctx context.Context, spec backend.SandboxSpec, mountPath string, archive io.Reader) error {
	role, err := volumeRole(spec, mountPath)
	if err != nil {
		return err
	}
	dir := filepath.Join(b.vmDir(spec.SandboxID), role)
	base := path.Base(mountPath)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return ops.Wrap(ops.CategoryBackend, err, "cannot create "+dir)
	}
	tr := tar.NewReader(archive)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return ops.Wrap(ops.CategoryInvalidInput, err, "archive is not a tar stream")
		}
		rel, ok := strings.CutPrefix(strings.TrimSuffix(hdr.Name, "/"), base)
		if ok && rel == "" {
			continue // the mount itself
		}
		if !ok || !strings.HasPrefix(rel, "/") {
			return ops.New(ops.CategoryPolicy, "archive entry is not under "+base+"/: "+hdr.Name)
		}
		name := filepath.Clean(filepath.FromSlash(rel[1:]))
		dst := filepath.Join(dir, name)
		if name == "." || filepath.IsAbs(name) || name == ".." || strings.HasPrefix(name, ".."+string(os.PathSeparator)) || !strings.HasPrefix(dst, filepath.Clean(dir)+string(os.PathSeparator)) {
			return ops.New(ops.CategoryPolicy, "archive entry leaves the volume: "+hdr.Name)
		}
		if name == initializedMark {
			return ops.New(ops.CategoryPolicy, "archive entry takes the name of the volume's own mark: "+hdr.Name)
		}
		if err := noLinkOnPath(dir, name, hdr.Typeflag != tar.TypeSymlink); err != nil {
			return err
		}
		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(dst, 0o750); err != nil {
				return ops.Wrap(ops.CategoryBackend, err, "cannot create "+dst)
			}
		case tar.TypeSymlink:
			if filepath.IsAbs(hdr.Linkname) || strings.HasPrefix(filepath.Clean(filepath.Join(filepath.Dir(name), hdr.Linkname)), "..") { //nolint:gosec // G305: the entry name is checked against the volume above and the link target here
				return ops.New(ops.CategoryPolicy, "archive symlink leaves the volume: "+hdr.Name)
			}
			_ = os.Remove(dst)
			if err := os.MkdirAll(filepath.Dir(dst), 0o750); err != nil {
				return ops.Wrap(ops.CategoryBackend, err, "cannot create the directory of "+dst)
			}
			if err := os.Symlink(hdr.Linkname, dst); err != nil {
				return ops.Wrap(ops.CategoryBackend, err, "cannot link "+dst)
			}
		case tar.TypeReg:
			if err := os.MkdirAll(filepath.Dir(dst), 0o750); err != nil {
				return ops.Wrap(ops.CategoryBackend, err, "cannot create the directory of "+dst)
			}
			mode := os.FileMode(hdr.Mode) & 0o777 //nolint:gosec // G115: masked to permission bits
			f, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC|syscall.O_NOFOLLOW, mode|0o600)
			if err != nil {
				return ops.Wrap(ops.CategoryBackend, err, "cannot write "+dst)
			}
			if _, err := io.Copy(f, tr); err != nil { //nolint:gosec // G110: the archive is the daemon's own export
				_ = f.Close()
				return ops.Wrap(ops.CategoryBackend, err, "cannot write "+dst)
			}
			_ = f.Close()
		default:
			// Devices, fifos and hard links never belong to a sandbox volume.
			continue
		}
	}
	// The mark is written without following a link, though the archive
	// cannot name it: whatever is at its place is not followed.
	mark, err := os.OpenFile(filepath.Join(dir, initializedMark), os.O_CREATE|os.O_WRONLY|os.O_TRUNC|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return ops.Wrap(ops.CategoryBackend, err, "cannot mark "+dir)
	}
	return mark.Close()
}

// noLinkOnPath refuses when a directory on the way from dir to name, or with
// self the entry itself, is a symbolic link. A link entry replaces what is
// at its own name, so for it only the directories on the way count.
func noLinkOnPath(dir, name string, self bool) error {
	p := filepath.Dir(name)
	if self {
		p = name
	}
	for ; p != "." && p != string(os.PathSeparator); p = filepath.Dir(p) {
		st, err := os.Lstat(filepath.Join(dir, p))
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return ops.Wrap(ops.CategoryBackend, err, "cannot inspect "+p)
		}
		if st.Mode()&os.ModeSymlink != 0 {
			return ops.New(ops.CategoryPolicy, "archive entry "+filepath.ToSlash(name)+" runs through the link "+filepath.ToSlash(p))
		}
	}
	return nil
}
