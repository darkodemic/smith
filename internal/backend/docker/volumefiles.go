package docker

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"path"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/darkodemic/smith/internal/backend"
	"github.com/darkodemic/smith/internal/backend/docker/engine"
	"github.com/darkodemic/smith/internal/ops"
)

// MaxVolumeFileBytes bounds one file read or written through the helper.
const MaxVolumeFileBytes = 1 << 20

// MaxVolumePayloadBytes bounds a whole read or write batch.
const MaxVolumePayloadBytes = 8 << 20

// readScript emits one JSON object per existing regular file on stdout:
// {"path":"...","b64":"..."}. Missing files are skipped; links, special
// files and oversized files stop the helper with a diagnostic. The script is
// a constant and receives every path as a positional argument.
const readScript = `set -eu
root="$1"; max="$2"; shift 2
[ -d "$root" ] || exit 0
for rel in "$@"; do
  p="$root/$rel"
  d=$(dirname "$p")
  if [ -L "$d" ]; then echo "symlinked directory for $rel" >&2; exit 3; fi
  if [ -L "$p" ]; then echo "symlinked file $rel" >&2; exit 3; fi
  [ -e "$p" ] || continue
  if [ ! -f "$p" ]; then echo "$rel is not a regular file" >&2; exit 3; fi
  size=$(wc -c < "$p")
  if [ "$size" -gt "$max" ]; then echo "$rel exceeds $max bytes" >&2; exit 3; fi
  printf '{"path":"%s","b64":"%s"}\n' "$rel" "$(base64 -w0 < "$p")"
done
`

// stageRel is the directory, relative to the write root, where the daemon
// puts the content of a write batch before the helper runs. The content
// never appears in the helper's argv: an argument only names the target path
// and the staged file holding its bytes, so nothing readable through
// `docker inspect` or `ps` carries sandbox content.
//
// It lives inside the volume being written rather than on the rootfs,
// because the helper's rootfs is read-only and the daemon refuses to extract
// into it. The helper removes the directory when it is done.
const stageRel = ".smith-write"

// writeScript replaces files and removes others. Each argument is either
// "w:<rel>:<staged-name>" or "d:<rel>"; the content comes from stageDir,
// which the daemon extracted into the container before it started. Targets
// and their parents must not be symbolic links.
const writeScript = `set -eu
root="$1"; uid="$2"; gid="$3"; stage="$4"; shift 4
for arg in "$@"; do
  op=${arg%%:*}; rest=${arg#*:}
  case "$op" in
    w)
      rel=${rest%:*}; src="$stage/${rest##*:}"
      p="$root/$rel"; d=$(dirname "$p")
      if [ -L "$d" ]; then echo "symlinked directory for $rel" >&2; exit 3; fi
      if [ -L "$p" ]; then echo "symlinked file $rel" >&2; exit 3; fi
      if [ ! -f "$src" ]; then echo "staged content for $rel is missing" >&2; exit 3; fi
      mkdir -p "$d"
      cat "$src" > "$p.smith-tmp"
      mv -f "$p.smith-tmp" "$p"
      chown "$uid:$gid" "$p"
      ;;
    d)
      rel=$rest
      p="$root/$rel"
      if [ -L "$p" ]; then echo "symlinked file $rel" >&2; exit 3; fi
      rm -f "$p"
      ;;
    *) echo "bad op $op" >&2; exit 3 ;;
  esac
done
rm -rf "$stage"
chown -R "$uid:$gid" "$root" 2>/dev/null || true
`

// ReadVolumeFiles implements backend.VolumeFileAccess.
func (b *Backend) ReadVolumeFiles(ctx context.Context, spec backend.SandboxSpec, req backend.VolumeFileRequest) (map[string][]byte, error) {
	if err := validateVolumeFileRequest(req.Root, req.Paths); err != nil {
		return nil, err
	}
	if len(req.Paths) == 0 {
		return map[string][]byte{}, nil
	}
	maxBytes := req.MaxBytes
	if maxBytes <= 0 {
		maxBytes = MaxVolumePayloadBytes
	}
	args := append([]string{req.Root, strconv.FormatInt(MaxVolumeFileBytes, 10)}, req.Paths...)
	stdout, err := b.runVolumeHelper(ctx, spec, readScript, "smith-config-read", args, false, nil)
	if err != nil {
		return nil, err
	}
	out := map[string][]byte{}
	var total int64
	for _, line := range strings.Split(string(stdout), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var rec struct {
			Path string `json:"path"`
			B64  string `json:"b64"`
		}
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			return nil, ops.Wrap(ops.CategoryBackend, err, "configuration helper produced unexpected output")
		}
		data, err := base64.StdEncoding.DecodeString(rec.B64)
		if err != nil {
			return nil, ops.Wrap(ops.CategoryBackend, err, "configuration helper produced invalid content for "+rec.Path)
		}
		total += int64(len(data))
		if total > maxBytes {
			return nil, ops.Newf(ops.CategoryInvalidInput, "configuration read exceeds %d bytes", maxBytes)
		}
		out[rec.Path] = data
	}
	return out, nil
}

// WriteVolumeFiles implements backend.VolumeFileAccess.
func (b *Backend) WriteVolumeFiles(ctx context.Context, spec backend.SandboxSpec, req backend.VolumeWriteRequest) error {
	args, staged, err := writeHelperArgs(req)
	if err != nil || args == nil {
		return err
	}
	_, err = b.runVolumeHelper(ctx, spec, writeScript, "smith-config-write", args, true, staged)
	return err
}

// writeHelperArgs turns a write request into the helper's arguments and the
// content to stage. Nothing but paths goes into the arguments: file content
// is staged as files, because arguments are readable through the Docker API
// for as long as the helper exists. A nil result means there is nothing to
// do.
func writeHelperArgs(req backend.VolumeWriteRequest) ([]string, map[string][]byte, error) {
	paths := make([]string, 0, len(req.Files)+len(req.Remove))
	for p := range req.Files {
		paths = append(paths, p)
	}
	paths = append(paths, req.Remove...)
	if err := validateVolumeFileRequest(req.Root, paths); err != nil {
		return nil, nil, err
	}
	if len(paths) == 0 {
		return nil, nil, nil
	}
	uid, gid := req.UID, req.GID
	if uid == 0 {
		uid = 1000
	}
	if gid == 0 {
		gid = 1000
	}
	names := make([]string, 0, len(req.Files))
	for p := range req.Files {
		names = append(names, p)
	}
	sort.Strings(names)
	args := []string{req.Root, strconv.Itoa(uid), strconv.Itoa(gid), path.Join(req.Root, stageRel)}
	staged := make(map[string][]byte, len(names))
	var total int64
	for i, p := range names {
		content := req.Files[p]
		if int64(len(content)) > MaxVolumeFileBytes {
			return nil, nil, ops.Newf(ops.CategoryInvalidInput, "%s exceeds %d bytes", p, MaxVolumeFileBytes)
		}
		total += int64(len(content))
		// The staged name is an index, so the arguments say nothing about
		// the content beyond which target path it belongs to.
		name := strconv.Itoa(i)
		staged[name] = content
		args = append(args, "w:"+p+":"+name)
	}
	if total > MaxVolumePayloadBytes {
		return nil, nil, ops.Newf(ops.CategoryInvalidInput, "configuration write exceeds %d bytes", MaxVolumePayloadBytes)
	}
	for _, p := range req.Remove {
		args = append(args, "d:"+p)
	}
	return args, staged, nil
}

// stageArchive packs the write payload as a tar the daemon extracts into
// the write root before the helper runs.
func stageArchive(files map[string][]byte) (io.Reader, error) {
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	dir := stageRel
	if err := tw.WriteHeader(&tar.Header{Name: dir + "/", Mode: 0o700, Typeflag: tar.TypeDir}); err != nil {
		return nil, ops.Wrap(ops.CategoryInternal, err, "cannot stage the configuration write")
	}
	names := make([]string, 0, len(files))
	for n := range files {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		content := files[n]
		if err := tw.WriteHeader(&tar.Header{Name: dir + "/" + n, Mode: 0o600, Size: int64(len(content)), Typeflag: tar.TypeReg}); err != nil {
			return nil, ops.Wrap(ops.CategoryInternal, err, "cannot stage the configuration write")
		}
		if _, err := tw.Write(content); err != nil {
			return nil, ops.Wrap(ops.CategoryInternal, err, "cannot stage the configuration write")
		}
	}
	if err := tw.Close(); err != nil {
		return nil, ops.Wrap(ops.CategoryInternal, err, "cannot stage the configuration write")
	}
	return &buf, nil
}

// validateVolumeFileRequest checks the root and the relative paths.
func validateVolumeFileRequest(root string, paths []string) error {
	if !path.IsAbs(root) || root != path.Clean(root) || strings.ContainsAny(root, "\x00\n") {
		return ops.Newf(ops.CategoryInvalidInput, "configuration root %q must be an absolute clean path", root)
	}
	for _, p := range paths {
		if p == "" || path.IsAbs(p) || p != path.Clean(p) || strings.HasPrefix(p, "..") || strings.ContainsAny(p, "\x00\n:") {
			return ops.Newf(ops.CategoryInvalidInput, "configuration path %q must be a clean relative path without ':'", p)
		}
		// The write helper stages content under this directory and removes
		// it afterwards, so it cannot also be a target.
		if p == stageRel || strings.HasPrefix(p, stageRel+"/") {
			return ops.Newf(ops.CategoryInvalidInput, "configuration path %q is reserved", p)
		}
	}
	return nil
}

// runVolumeHelper runs a constant script in a short-lived helper with only
// the sandbox volumes mounted, no network and no credentials, and returns
// its stdout. Writers additionally get ownership capabilities.
func (b *Backend) runVolumeHelper(ctx context.Context, spec backend.SandboxSpec, script, name string, args []string, write bool, staged map[string][]byte) ([]byte, error) {
	if err := b.ensureProbed(ctx); err != nil {
		return nil, err
	}
	if err := validateIdentity(spec); err != nil {
		return nil, err
	}
	image, err := b.ResolveImage(ctx, spec.Image)
	if err != nil {
		return nil, err
	}
	var mounts []engine.Mount
	for _, v := range spec.Volumes {
		if err := validateVolume(v); err != nil {
			return nil, err
		}
		vol, err := b.client.VolumeInspect(ctx, v.Name)
		if err != nil {
			return nil, err
		}
		if vol.Labels[LabelSandbox] != spec.SandboxID {
			return nil, ops.Newf(ops.CategoryPolicy, "volume %q does not belong to sandbox %q", v.Name, spec.SandboxID)
		}
		mounts = append(mounts, engine.Mount{Type: "volume", Source: v.Name, Target: v.MountPath, VolumeOptions: &engine.VolumeOptions{NoCopy: true}})
	}
	if len(mounts) == 0 {
		return nil, ops.New(ops.CategoryPrecondition, "the sandbox has no volumes to inspect")
	}
	capAdd := []string{"DAC_READ_SEARCH"}
	if write {
		capAdd = []string{"CHOWN", "DAC_OVERRIDE", "DAC_READ_SEARCH", "FOWNER"}
	}
	labels := b.sandboxLabels(spec.SandboxID, RoleHelper)
	req := engine.ContainerCreateRequest{
		User:       "0:0",
		Image:      image,
		Entrypoint: []string{"/bin/sh", "-c", script, name},
		Cmd:        args,
		Labels:     labels,
		HostConfig: engine.HostConfig{
			Mounts:          mounts,
			NetworkMode:     "none",
			CapDrop:         []string{"ALL"},
			CapAdd:          capAdd,
			SecurityOpt:     []string{"no-new-privileges:true"},
			ReadonlyRootfs:  true,
			Tmpfs:           map[string]string{"/tmp": "rw,nosuid,nodev,size=16m"},
			IpcMode:         "private",
			CgroupnsMode:    "private",
			RestartPolicy:   engine.RestartPolicy{Name: "no"},
			PublishAllPorts: false,
			Devices:         []any{},
			PortBindings:    map[string]any{},
			Binds:           []string{},
		},
	}
	pids := int64(64)
	req.HostConfig.PidsLimit = &pids
	req.HostConfig.Memory = 256 << 20
	req.HostConfig.MemorySwap = 256 << 20
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	resp, err := b.client.ContainerCreate(ctx, helperName(name, spec.SandboxID, time.Now()), req)
	if err != nil {
		return nil, err
	}
	defer func() {
		rmCtx, rmCancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer rmCancel()
		_ = b.client.ContainerRemove(rmCtx, resp.ID, true)
	}()
	if len(staged) > 0 {
		archive, err := stageArchive(staged)
		if err != nil {
			return nil, err
		}
		// args[0] is the write root, a path inside one of the mounted
		// volumes; the helper is created but not started, so the daemon
		// extracts straight into the volume.
		if err := b.client.ContainerExtract(ctx, resp.ID, args[0], archive); err != nil {
			return nil, err
		}
	}
	if err := b.client.ContainerStart(ctx, resp.ID); err != nil {
		return nil, err
	}
	code, err := b.client.ContainerWait(ctx, resp.ID)
	if err != nil {
		return nil, err
	}
	stdout, stderr, logErr := b.client.ContainerLogs(ctx, resp.ID, MaxVolumePayloadBytes+(1<<20))
	if logErr != nil {
		return nil, ops.Wrap(ops.CategoryBackend, logErr, "cannot read the configuration helper output")
	}
	if code != 0 {
		return nil, ops.Newf(ops.CategoryBackend, "configuration helper exited with %d: %s", code, strings.TrimSpace(string(stderr)))
	}
	return stdout, nil
}

// helperName names a short-lived helper after its purpose, the sandbox and
// the moment so that concurrent runs never collide.
func helperName(kind, sandboxID string, at time.Time) string {
	short := sanitizeName(sandboxID)
	if len(short) > 8 {
		short = short[:8]
	}
	return fmt.Sprintf("%s-%s-%s", kind, short, strconv.FormatInt(at.UnixNano(), 36))
}

var _ backend.VolumeFileAccess = (*Backend)(nil)

// archiveHelper creates (but never starts) a helper container with the
// sandbox volumes mounted, so the daemon's archive endpoints can read and
// write them while the sandbox runtime is stopped. The caller removes it.
func (b *Backend) archiveHelper(ctx context.Context, spec backend.SandboxSpec, name string, writable bool) (string, error) {
	if err := b.ensureProbed(ctx); err != nil {
		return "", err
	}
	if err := validateIdentity(spec); err != nil {
		return "", err
	}
	image, err := b.ResolveImage(ctx, spec.Image)
	if err != nil {
		return "", err
	}
	var mounts []engine.Mount
	for _, v := range spec.Volumes {
		if err := validateVolume(v); err != nil {
			return "", err
		}
		vol, err := b.client.VolumeInspect(ctx, v.Name)
		if err != nil {
			return "", err
		}
		if vol.Labels[LabelSandbox] != spec.SandboxID {
			return "", ops.Newf(ops.CategoryPolicy, "volume %q does not belong to sandbox %q", v.Name, spec.SandboxID)
		}
		mounts = append(mounts, engine.Mount{Type: "volume", Source: v.Name, Target: v.MountPath, VolumeOptions: &engine.VolumeOptions{NoCopy: true}})
	}
	if len(mounts) == 0 {
		return "", ops.New(ops.CategoryPrecondition, "the sandbox has no volumes to archive")
	}
	req := engine.ContainerCreateRequest{
		User:       "0:0",
		Image:      image,
		Entrypoint: []string{"/bin/sh", "-c", "exit 0", name},
		Labels:     b.sandboxLabels(spec.SandboxID, RoleHelper),
		HostConfig: engine.HostConfig{
			Mounts: mounts, NetworkMode: "none", CapDrop: []string{"ALL"}, CapAdd: []string{"CHOWN", "DAC_OVERRIDE", "DAC_READ_SEARCH", "FOWNER"},
			SecurityOpt: []string{"no-new-privileges:true"}, IpcMode: "private", CgroupnsMode: "private",
			// The daemon refuses to extract an archive into a container with
			// a read-only rootfs, even when the target is a volume mount, so
			// the restore helper keeps a writable layer. It is never started
			// and is removed right after the transfer.
			ReadonlyRootfs: !writable,
			RestartPolicy:  engine.RestartPolicy{Name: "no"}, Devices: []any{}, PortBindings: map[string]any{}, Binds: []string{},
		},
	}
	resp, err := b.client.ContainerCreate(ctx, helperName(name, spec.SandboxID, time.Now()), req)
	if err != nil {
		return "", err
	}
	return resp.ID, nil
}

// ArchiveVolume implements backend.VolumeArchiver.
func (b *Backend) ArchiveVolume(ctx context.Context, spec backend.SandboxSpec, mountPath string) (io.ReadCloser, error) {
	if !path.IsAbs(mountPath) || mountPath != path.Clean(mountPath) {
		return nil, ops.Newf(ops.CategoryInvalidInput, "mount path %q must be absolute and clean", mountPath)
	}
	id, err := b.archiveHelper(ctx, spec, "smith-export", false)
	if err != nil {
		return nil, err
	}
	stream, err := b.client.ContainerArchive(ctx, id, mountPath)
	if err != nil {
		b.removeHelper(id)
		return nil, err
	}
	return &helperStream{ReadCloser: stream, remove: func() { b.removeHelper(id) }}, nil
}

// RestoreVolume implements backend.VolumeArchiver.
func (b *Backend) RestoreVolume(ctx context.Context, spec backend.SandboxSpec, mountPath string, archive io.Reader) error {
	if !path.IsAbs(mountPath) || mountPath != path.Clean(mountPath) {
		return ops.Newf(ops.CategoryInvalidInput, "mount path %q must be absolute and clean", mountPath)
	}
	id, err := b.archiveHelper(ctx, spec, "smith-import", true)
	if err != nil {
		return err
	}
	defer b.removeHelper(id)
	return b.client.ContainerExtract(ctx, id, path.Dir(mountPath), archive)
}

func (b *Backend) removeHelper(id string) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	_ = b.client.ContainerRemove(ctx, id, true)
}

// helperStream removes the helper container once the archive is consumed.
type helperStream struct {
	io.ReadCloser
	remove func()
	once   sync.Once
}

func (s *helperStream) Close() error {
	err := s.ReadCloser.Close()
	s.once.Do(s.remove)
	return err
}

var _ backend.VolumeArchiver = (*Backend)(nil)
