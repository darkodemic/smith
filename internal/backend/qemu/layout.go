package qemu

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/darkodemic/smith/internal/ops"
)

// On-disk layout of a VM sandbox under the daemon's state directory
// (ADR-0037 D3, plan section 4):
//
//	sandboxes/<id>/vm/workspace/        virtiofs share "workspace"
//	sandboxes/<id>/vm/home/             virtiofs share "home"
//	sandboxes/<id>/vm/cache/            virtiofs share "cache" (when the sandbox has one)
//	sandboxes/<id>/vm/docker.qcow2      the guest's /var/lib/docker
//	sandboxes/<id>/vm/seed/             virtiofs share "seed": session.json, control key
//	sandboxes/<id>/vm/runs/<run>/       overlay.qcow2, qmp.sock, fs-*.sock, passt.sock,
//	                                    control_key, serial.log, *.log, run.json
//
// The identity and access directories next to vm/ belong to the access
// manager and are shared as they are.
const (
	vmDirName   = "vm"
	runsDirName = "runs"
	// Files of a run directory.
	overlayFile    = "overlay.qcow2"
	qmpSocket      = "qmp.sock"
	passtSocket    = "passt.sock"
	controlKeyFile = "control_key"
	serialLog      = "serial.log"
	runRecord      = "run.json"
	// dockerDiskFile is the thin disk of /var/lib/docker.
	dockerDiskFile = "docker.qcow2"
	// dockerDiskSerial is the virtio serial the guest finds the disk by.
	dockerDiskSerial = "smith-docker"
	initializedMark  = ".smith-initialized"
)

var sandboxIDRE = regexp.MustCompile(`^[a-f0-9-]{8,64}$`)

func (b *Backend) sandboxDir(sandboxID string) string {
	return filepath.Join(b.stateDir, "sandboxes", sandboxID)
}

func (b *Backend) vmDir(sandboxID string) string {
	return filepath.Join(b.sandboxDir(sandboxID), vmDirName)
}

func (b *Backend) runDir(sandboxID, runID string) string {
	return filepath.Join(b.vmDir(sandboxID), runsDirName, runID)
}

// sockDir holds the unix sockets of a run (QMP, passt, one per share).
// Unix socket paths are limited to 107 bytes, and a run directory under
// the state directory with two UUIDs in it is longer than that, so the
// sockets live under a short runtime directory instead (XDG_RUNTIME_DIR
// of the daemon account, or a per-user directory under /tmp).
func (b *Backend) sockDir(sandboxID, runID string) string {
	return filepath.Join(b.socketRoot, shortID(sandboxID)+"-"+shortID(runID))
}

func shortID(id string) string {
	id = strings.ReplaceAll(id, "-", "")
	if len(id) > 8 {
		return id[:8]
	}
	return id
}

func (b *Backend) seedDir(sandboxID string) string { return filepath.Join(b.vmDir(sandboxID), "seed") }

func (b *Backend) identityDir(sandboxID string) string {
	return filepath.Join(b.sandboxDir(sandboxID), "identity")
}

// unitName returns the transient unit of one run's process.
func unitName(sandboxID, runID, role string) string {
	short := runID
	if len(short) > 8 {
		short = short[:8]
	}
	name := "smith-vm-" + sandboxID + "-" + short
	if role != "" {
		name += "-" + role
	}
	return name + ".service"
}

// sliceName returns the transient slice of one sandbox; every unit of its
// runs lives in it, so stopping the slice stops them all. systemd nests
// slices on every dash in the name, so the sandbox id goes in without its
// dashes: the slice sits under smith-vm.slice, not under a chain of
// slices named after the id's segments.
func sliceName(sandboxID string) string {
	return "smith-vm-" + strings.ReplaceAll(sandboxID, "-", "") + ".slice"
}

// runInfo is what a run directory records about the processes it started,
// so that Inspect, Stop and reconciliation after a daemon restart find them
// without any registry access.
type runInfo struct {
	SandboxID string    `json:"sandbox_id"`
	RunID     string    `json:"run_id"`
	Name      string    `json:"name"`
	CID       uint32    `json:"cid"`
	Image     string    `json:"image"`
	MemoryMiB int       `json:"memory_mib"`
	CPUs      int       `json:"cpus"`
	Network   string    `json:"network"`
	Shares    []share   `json:"shares"`
	Created   time.Time `json:"created"`
	// SocketDir is where the run's unix sockets live (see sockDir).
	SocketDir string `json:"socket_dir"`
	// Started is set by Start; a run without it was provisioned only.
	Started *time.Time `json:"started,omitempty"`
}

// share is one virtiofs export of a run.
type share struct {
	Tag      string `json:"tag"`
	HostPath string `json:"host_path"`
	// GuestPath is where the guest mounts it; empty for the tags the
	// guest's fstab already knows (workspace, home, tools, seed).
	GuestPath string `json:"guest_path,omitempty"`
	ReadOnly  bool   `json:"read_only,omitempty"`
}

func (b *Backend) writeRun(info runInfo) error {
	dir := b.runDir(info.SandboxID, info.RunID)
	data, err := json.MarshalIndent(info, "", "  ")
	if err != nil {
		return ops.Wrap(ops.CategoryInternal, err, "run record is not serializable")
	}
	tmp := filepath.Join(dir, runRecord+".tmp")
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return ops.Wrap(ops.CategoryBackend, err, "cannot write the run record")
	}
	return os.Rename(tmp, filepath.Join(dir, runRecord))
}

func (b *Backend) readRun(sandboxID, runID string) (runInfo, error) {
	data, err := os.ReadFile(filepath.Join(b.runDir(sandboxID, runID), runRecord))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return runInfo{}, ops.Newf(ops.CategoryNotFound, "no VM runtime recorded for run %s of sandbox %s", runID, sandboxID)
		}
		return runInfo{}, ops.Wrap(ops.CategoryBackend, err, "cannot read the run record")
	}
	var info runInfo
	if err := json.Unmarshal(data, &info); err != nil {
		return runInfo{}, ops.Wrap(ops.CategoryBackend, err, "run record does not parse")
	}
	return info, nil
}

// shareTag derives a virtiofs tag for a dynamic mount from its guest path:
// /run/smith-identity becomes "smith-identity", /run/smith-setup/... stays
// within 36 characters.
func shareTag(guestPath string) string {
	tag := strings.Trim(strings.ToLower(filepath.ToSlash(guestPath)), "/")
	tag = strings.NewReplacer("/", "-", "_", "-", ".", "-").Replace(tag)
	tag = strings.TrimPrefix(tag, "run-")
	if len(tag) > 36 {
		tag = tag[len(tag)-36:]
		tag = strings.TrimLeft(tag, "-")
	}
	if tag == "" {
		tag = "share"
	}
	return tag
}
