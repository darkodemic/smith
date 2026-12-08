package qemu

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"syscall"

	"github.com/darkodemic/smith/internal/backend"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/toolsgen"
	"github.com/darkodemic/smith/internal/vmseed"
)

// The housekeeping of the VM backend (backend.VMHousekeeper, ADR-0037 plan
// slice 7): guest images, tools generations and Docker disks are what
// `smith gc` cannot see through the sandbox rows.

// GuestImages implements backend.VMHousekeeper.
func (b *Backend) GuestImages(ctx context.Context) ([]backend.GuestImage, error) {
	images, err := b.images.List(ctx)
	if err != nil {
		return nil, err
	}
	inUse := map[string]bool{}
	for _, info := range b.allRuns() {
		inUse[info.Image] = true
	}
	// The store lists the newest build first and resolves a tag to the
	// first image that carries it (vmimage.Store.Resolve), so every later
	// image with a tag already seen is shadowed.
	named := map[string]bool{}
	out := make([]backend.GuestImage, 0, len(images))
	for _, im := range images {
		out = append(out, backend.GuestImage{Digest: im.Manifest.Digest, Tag: im.Manifest.Tag, Size: im.Manifest.Size, InUse: inUse[im.Manifest.Digest], Shadowed: named[im.Manifest.Tag]})
		named[im.Manifest.Tag] = true
	}
	return out, nil
}

// RemoveGuestImage implements backend.VMHousekeeper; a run provisioned
// from the image keeps it.
func (b *Backend) RemoveGuestImage(ctx context.Context, digest string) error {
	for _, info := range b.allRuns() {
		if info.Image == digest {
			return ops.New(ops.CategoryConflict, "guest image "+digest+" is the base of run "+info.RunID+" of sandbox "+info.SandboxID)
		}
	}
	return b.images.Remove(ctx, digest)
}

func (b *Backend) toolsRoot() string { return filepath.Dir(b.toolsDir) }

// ToolsGenerations implements backend.VMHousekeeper.
func (b *Backend) ToolsGenerations(ctx context.Context) ([]backend.ToolsGeneration, error) {
	names, err := toolsgen.List(b.toolsRoot())
	if err != nil {
		return nil, err
	}
	current := ""
	if _, dir, err := toolsgen.Current(b.toolsRoot()); err == nil {
		current = filepath.Base(dir)
	}
	inUse := b.ToolsInUse()
	out := make([]backend.ToolsGeneration, 0, len(names))
	for _, n := range names {
		out = append(out, backend.ToolsGeneration{Name: n, Current: n == current, InUse: inUse[n]})
	}
	return out, nil
}

// RemoveToolsGeneration implements backend.VMHousekeeper; the current one
// and one a run shares stay.
func (b *Backend) RemoveToolsGeneration(ctx context.Context, name string) error {
	if name == "" || name != filepath.Base(name) || name[0] == '.' {
		return ops.New(ops.CategoryInvalidInput, "tools generation name must be a plain name")
	}
	if _, dir, err := toolsgen.Current(b.toolsRoot()); err == nil && filepath.Base(dir) == name {
		return ops.New(ops.CategoryConflict, "tools generation "+name+" is the current one")
	}
	if b.ToolsInUse()[name] {
		return ops.New(ops.CategoryConflict, "tools generation "+name+" is shared with a run")
	}
	if err := os.RemoveAll(filepath.Join(b.toolsRoot(), name)); err != nil {
		return ops.Wrap(ops.CategoryBackend, err, "cannot remove the tools generation "+name)
	}
	return nil
}

// DockerDisks implements backend.VMHousekeeper.
func (b *Backend) DockerDisks(ctx context.Context) ([]backend.DockerDisk, error) {
	dirs, _ := filepath.Glob(filepath.Join(b.stateDir, "sandboxes", "*", vmDirName, dockerDiskFile))
	var out []backend.DockerDisk
	for _, disk := range dirs {
		st, err := os.Stat(disk)
		if err != nil {
			continue
		}
		sandboxID := filepath.Base(filepath.Dir(filepath.Dir(disk)))
		out = append(out, backend.DockerDisk{SandboxID: sandboxID, Path: disk, Size: diskUsage(st), Running: b.runActive(ctx, sandboxID)})
	}
	return out, nil
}

// runActive reports whether any recorded run of the sandbox has an active
// QEMU unit.
func (b *Backend) runActive(ctx context.Context, sandboxID string) bool {
	for _, info := range b.allRuns() {
		if info.SandboxID != sandboxID || info.Started == nil {
			continue
		}
		if st, err := b.sd.show(ctx, unitName(sandboxID, info.RunID, "")); err == nil && (st.Active == "active" || st.Active == "activating") {
			return true
		}
	}
	return false
}

// CompactDockerDisk implements backend.VMHousekeeper: the disk is rewritten
// by qemu-img into a new file that holds only the clusters still in use
// (the guest's discards made the freed ones sparse already; a rewrite
// drops the qcow2 metadata and fragmentation that remain), then renamed
// over the old one. Nothing happens while the guest runs.
func (b *Backend) CompactDockerDisk(ctx context.Context, sandboxID string) error {
	if !sandboxIDRE.MatchString(sandboxID) {
		return ops.New(ops.CategoryInvalidInput, "a sandbox id is required")
	}
	if b.runActive(ctx, sandboxID) {
		return ops.New(ops.CategoryConflict, "the guest of sandbox "+sandboxID+" runs; stop it before compacting its Docker disk")
	}
	disk := filepath.Join(b.vmDir(sandboxID), dockerDiskFile)
	if _, err := os.Stat(disk); err != nil {
		return ops.Wrap(ops.CategoryNotFound, err, "no Docker disk for sandbox "+sandboxID)
	}
	tmp := disk + ".compact"
	_ = os.Remove(tmp)
	if out, err := b.exec(ctx, b.qemuImg(), "convert", "-q", "-O", "qcow2", disk, tmp); err != nil {
		_ = os.Remove(tmp)
		return ops.Wrap(ops.CategoryBackend, err, "qemu-img convert failed: "+out)
	}
	if err := os.Rename(tmp, disk); err != nil {
		_ = os.Remove(tmp)
		return ops.Wrap(ops.CategoryBackend, err, "cannot replace the Docker disk")
	}
	return nil
}

// vmLabels are the Inspect labels of a run that describe the guest.
func (b *Backend) vmLabels(info runInfo) map[string]string {
	labels := map[string]string{
		"smith.vsock-cid":     strconv.FormatUint(uint64(info.CID), 10),
		"smith.vm.memory-mib": strconv.Itoa(info.MemoryMiB),
		"smith.vm.cpus":       strconv.Itoa(info.CPUs),
		"smith.vm.image":      info.Image,
	}
	for _, s := range info.Shares {
		if s.Tag == vmseed.TagTools {
			labels["smith.vm.tools-generation"] = filepath.Base(s.HostPath)
		}
	}
	if st, err := os.Stat(filepath.Join(b.vmDir(info.SandboxID), dockerDiskFile)); err == nil {
		labels["smith.vm.docker-disk-bytes"] = strconv.FormatInt(diskUsage(st), 10)
	}
	return labels
}

// diskUsage is the space a file takes on the host: its allocated blocks,
// which for a sparse qcow2 is far less than its apparent size.
func diskUsage(st os.FileInfo) int64 {
	if sys, ok := st.Sys().(*syscall.Stat_t); ok && sys.Blocks > 0 {
		return sys.Blocks * 512
	}
	return st.Size()
}
