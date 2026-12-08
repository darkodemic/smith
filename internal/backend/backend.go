// Package backend defines the contract between the sandbox service and a
// runtime backend. The first implementation is rootless Docker; a VM backend
// may follow. The contract is deliberately narrow: the sandbox service owns
// ordering, locking and policy, the backend owns containers, volumes, images
// and process execution inside a runtime.
package backend

import (
	"context"
	"io"
	"strings"
	"time"
)

// Profile selects the trust profile of a runtime (handover chapter 4).
type Profile string

// Supported profiles. VMIsolated runs on the QEMU backend (ADR-0037); a
// container backend must reject it, it never falls back to a container.
const (
	ProfileInteractive Profile = "container-interactive"
	ProfileHeadless    Profile = "container-headless"
	ProfileVMIsolated  Profile = "vm-isolated"
)

// Names of the backends a sandbox can run on. The sandbox record carries the
// name so that the service and reconciliation after a restart ask the right
// backend (ADR-0037 D8, plan P5).
const (
	BackendDocker = "docker-rootless"
	BackendQEMU   = "qemu"
)

// GuestImageRef derives the guest image reference of the VM backend from
// the container image reference the configuration names: the recipe "vm"
// is built under the same name and tag with a "-vm" suffix on the name
// (images.DefaultTag), so "smith-runtime:ubuntu-26.04-v1" becomes
// "smith-runtime-vm:ubuntu-26.04-v1". A reference that already carries the
// suffix is returned as it is. A digest reference ("sha256:..." or
// "name@sha256:...") names one container build and has no guest
// counterpart: the result is "", and a VM sandbox then needs --image.
func GuestImageRef(containerRef string) string {
	if containerRef == "" || strings.HasPrefix(containerRef, "sha256:") || strings.Contains(containerRef, "@") {
		return ""
	}
	name, tag := containerRef, ""
	if i := strings.LastIndex(containerRef, ":"); i > strings.LastIndex(containerRef, "/") {
		name, tag = containerRef[:i], containerRef[i:]
	}
	if strings.HasSuffix(name, "-vm") {
		return containerRef
	}
	return name + "-vm" + tag
}

// CodeSocketMissing marks the precondition failure of a Probe that found no
// daemon socket yet. It is the one start failure smithd waits out: at boot
// the rootless dockerd of the runtime account comes up seconds after its
// user manager. Every other precondition failure is final.
const CodeSocketMissing = "BACKEND_SOCKET_MISSING"

// ProfileAliases are the short spellings the CLI and the configuration
// accept for a profile; the canonical name is what gets stored and shown.
var ProfileAliases = map[string]Profile{"vm": ProfileVMIsolated}

// Profiles lists the canonical profiles in display order.
var Profiles = []Profile{ProfileInteractive, ProfileHeadless, ProfileVMIsolated}

// NormalizeProfile returns the canonical profile for name, resolving
// aliases. ok is false for a name that is neither a profile nor an alias.
// The empty name is returned as is with ok true: it means "the default".
func NormalizeProfile(name string) (Profile, bool) {
	if name == "" {
		return "", true
	}
	if p, ok := ProfileAliases[name]; ok {
		return p, true
	}
	for _, p := range Profiles {
		if Profile(name) == p {
			return p, true
		}
	}
	return Profile(name), false
}

// Interactive reports whether the profile runs sshd and Herdr and therefore
// needs SSH access material: the interactive container and the VM do, the
// headless container does not.
func (p Profile) Interactive() bool {
	return p == ProfileInteractive || p == ProfileVMIsolated
}

// Backend names the backend that runs the profile.
func (p Profile) Backend() string {
	if p == ProfileVMIsolated {
		return BackendQEMU
	}
	return BackendDocker
}

// NetworkPolicy selects the egress policy of a runtime (handover chapter 19).
type NetworkPolicy string

// Supported network policies. NoEgress is realized as a runtime without any
// network interface besides loopback; ingress goes through the exec relay.
const (
	NetworkRestrictedEgress NetworkPolicy = "restricted-egress"
	NetworkNoEgress         NetworkPolicy = "no-egress"
)

// EgressMode says which destinations a restricted-egress sandbox may reach
// through the proxy. It only matters for NetworkRestrictedEgress: a no-egress
// sandbox reaches nothing either way.
type EgressMode string

const (
	// EgressAllowlist admits only the hosts and ports on the operator's
	// allowlist. This is the default.
	EgressAllowlist EgressMode = "allowlist"
	// EgressPublic admits any host that resolves to public addresses as
	// well, on the configured ports. Private, loopback, link-local and
	// metadata addresses stay denied: the mode opens the internet, never the
	// host or the LAN.
	EgressPublic EgressMode = "public"
)

// Capabilities reports what a probed backend actually provides. Every field
// is observed, never assumed; the sandbox service refuses profiles whose
// requirements are not met.
type Capabilities struct {
	Backend         string
	ServerVersion   string
	APIVersion      string
	Rootless        bool
	DaemonUID       int
	CgroupVersion   int
	CgroupDriver    string
	StorageDriver   string
	SecurityOptions []string
	SupportsPause   bool
}

// VolumeSpec is a named volume owned by the backend and mounted into the
// runtime. Names are derived from the sandbox UUID by the sandbox service.
type VolumeSpec struct {
	Name      string
	MountPath string
	ReadOnly  bool
}

// MountSpec is a read-only bind mount of control-plane material such as the
// sandbox host key or the managed authorized_keys directory. Backends must
// reject host paths outside the daemon's state directory.
type MountSpec struct {
	HostPath      string
	ContainerPath string
}

// ResourceLimits bound one runtime. Zero values mean "not set"; the sandbox
// service always fills them from configuration before provisioning.
type ResourceLimits struct {
	MemoryMax int64
	PidsMax   int
	CPUQuota  *float64
	CPUWeight int
}

// SandboxSpec is everything a backend needs to provision one runtime for one
// run of a sandbox. It is fully resolved: image reference pinned, policy
// merged, secrets referenced by mount, never by value.
type SandboxSpec struct {
	SandboxID string
	RunID     string
	Name      string
	Image     string
	Profile   Profile
	Network   NetworkPolicy
	User      string
	Workspace string
	Home      string
	Volumes   []VolumeSpec
	Mounts    []MountSpec
	Env       map[string]string
	Limits    ResourceLimits
	Labels    map[string]string
	// ServiceCapabilities lists the Linux capabilities kept for the
	// privileged service parent in the interactive profile (handover 11).
	// The backend validates them against its allowlist; anything else is a
	// policy error. Headless runtimes must leave it empty.
	ServiceCapabilities []string
	// Entrypoint and Args override the image defaults; the sandbox service
	// uses them to run smith-session-init with a per-run configuration.
	Entrypoint []string
	Args       []string
	// Terminal names the terminal server of an interactive runtime
	// (ADR-0038 D3). A backend that starts the supervisor from Args reads
	// it there; the VM backend, whose guest starts its own supervisor,
	// carries it in the session document.
	Terminal string
}

// RuntimeRef identifies a provisioned runtime.
type RuntimeRef struct {
	ID        string
	SandboxID string
	RunID     string
	// Backend names the backend the runtime belongs to (BackendDocker when
	// empty, for references made before there was a second backend).
	Backend string
}

// RuntimeState is the observed state of a runtime.
type RuntimeState string

// Observed runtime states.
const (
	RuntimeCreated RuntimeState = "created"
	RuntimeRunning RuntimeState = "running"
	RuntimePaused  RuntimeState = "paused"
	RuntimeExited  RuntimeState = "exited"
	RuntimeDead    RuntimeState = "dead"
	RuntimeMissing RuntimeState = "missing"
)

// RuntimeStatus is a point-in-time observation.
type RuntimeStatus struct {
	State      RuntimeState
	ExitCode   int
	OOMKilled  bool
	PID        int
	StartedAt  time.Time
	FinishedAt time.Time
	Labels     map[string]string
}

// Command is a validated process specification. Argv is passed verbatim to
// the runtime; there is no shell interpolation anywhere in the stack.
type Command struct {
	Argv    []string
	Env     []string
	Cwd     string
	User    string
	Stdin   io.Reader
	Timeout time.Duration
	// TTY requests a pseudo-terminal; only interactive attach paths use it.
	TTY bool
}

// ExecResult is the outcome of a completed command.
type ExecResult struct {
	ExitCode int
	Stdout   []byte
	Stderr   []byte
}

// StopMode controls how a runtime is stopped.
type StopMode struct {
	GracePeriod time.Duration
	Force       bool
}

// Executor runs commands inside one runtime as the unprivileged user.
type Executor interface {
	// Exec runs the command to completion and captures its output.
	Exec(ctx context.Context, cmd Command) (ExecResult, error)
	// Stream runs the command with a bidirectional byte stream attached to
	// its stdin and stdout. It is the primitive behind the ingress relay.
	Stream(ctx context.Context, cmd Command) (Stream, error)
}

// Stream is a live connection to a running command.
type Stream interface {
	io.ReadWriteCloser
	// CloseWrite signals end of input while keeping the read side open.
	CloseWrite() error
	// Wait blocks until the command exits and returns its exit code.
	Wait(ctx context.Context) (int, error)
}

// Backend is implemented by every runtime backend.
type Backend interface {
	// Probe verifies the endpoint identity and reports capabilities. It must
	// fail on a rootful daemon, on an unexpected daemon UID and on an
	// ambient endpoint that differs from the configured one.
	Probe(ctx context.Context) (Capabilities, error)
	// ResolveImage returns the immutable digest for an image reference that
	// is already present locally. It never pulls implicitly.
	ResolveImage(ctx context.Context, ref string) (string, error)
	// EnsureVolumes creates the sandbox's named volumes if they do not exist
	// and verifies labels on the ones that do.
	EnsureVolumes(ctx context.Context, spec SandboxSpec) error
	// Provision creates a runtime without starting it.
	Provision(ctx context.Context, spec SandboxSpec) (RuntimeRef, error)
	// Start starts a provisioned runtime.
	Start(ctx context.Context, ref RuntimeRef) error
	// Executor returns an executor that runs commands as the sandbox user.
	Executor(ref RuntimeRef) Executor
	// Inspect observes the runtime state.
	Inspect(ctx context.Context, ref RuntimeRef) (RuntimeStatus, error)
	// Stop stops a runtime with the given grace period.
	Stop(ctx context.Context, ref RuntimeRef, mode StopMode) error
	// DestroyRuntime removes the runtime but never its volumes.
	DestroyRuntime(ctx context.Context, ref RuntimeRef) error
	// DestroyVolumes removes the named volumes of a sandbox. Only the purge
	// path calls it, after the sandbox service has confirmed ownership.
	DestroyVolumes(ctx context.Context, sandboxID string, names []string) error
	// ListRuntimes returns every runtime carrying Smith labels, for
	// reconciliation after a daemon restart.
	ListRuntimes(ctx context.Context) ([]RuntimeRef, error)
}

// Pauser is an optional capability. Backends that cannot freeze a runtime do
// not implement it; the sandbox service reports pause as unsupported instead
// of faking success.
type Pauser interface {
	Pause(ctx context.Context, ref RuntimeRef) error
	Unpause(ctx context.Context, ref RuntimeRef) error
}

// ImageBuilder is an optional capability used by the image pipeline and by
// integration tests to build pinned images through the daemon. labels are
// set on the image next to the ones the recipe declares.
type ImageBuilder interface {
	BuildImage(ctx context.Context, contextTar io.Reader, tag string, buildArgs, labels map[string]string) (string, error)
}

// TerminalSupporter is an optional capability of a backend whose image does
// not say through labels which terminal servers it can run. The VM backend
// has it: a guest image carries the links and the supervisor, and the
// executables come from the tools generation (ADR-0038 D9).
type TerminalSupporter interface {
	// SupportsTerminal returns nil when a runtime of image can run the
	// named terminal server now, and otherwise an error that says what is
	// missing and how to get it.
	SupportsTerminal(ctx context.Context, image, terminal string) error
}

// ImageLabeler is an optional capability that reads an image's labels:
// the image refresh reads the component versions from them, and
// image.status the inputs a full build records (T-0003).
type ImageLabeler interface {
	// ImageLabels returns the image's ID and labels; a missing image is
	// not_found.
	ImageLabels(ctx context.Context, ref string) (id string, labels map[string]string, err error)
}

// ImageTagger is an optional capability that points a tag at an image the
// daemon already has: the image refresh moves tags with it, and an import
// of an image the daemon already holds only moves the tag (T-0003).
type ImageTagger interface {
	// TagImage points ref ("name:tag") at image.
	TagImage(ctx context.Context, image, ref string) error
}

// ImageRefresher is an optional capability for the image refresh (ADR-0027
// D3): read an image's labels, build a layer without network, run a check
// command in a throwaway container without network, and move a tag. The
// refresh never pulls; everything it adds was fetched and verified by
// smithd before the build.
type ImageRefresher interface {
	ImageLabeler
	ImageTagger
	// CommitLayer makes one new layer on base without building and without
	// network: files (a tar) is copied to dir in a container of base that
	// never starts, the labels are added, and the container is committed
	// as ref and removed. It returns the new image's ID. A Dockerfile build
	// would leave intermediate images behind, the copy layer among them,
	// that nothing removes (found on the reference host 2026-10-20).
	CommitLayer(ctx context.Context, base, dir string, files io.Reader, labels map[string]string, ref string) (string, error)
	// RunImageOffline runs argv in a throwaway container of image: no
	// network, no capabilities, a read-only root with a scratch home, an
	// unprivileged user. It returns the exit code and the combined output,
	// and removes the container.
	RunImageOffline(ctx context.Context, image string, argv []string, timeout time.Duration) (int, []byte, error)
	// UntagImage removes ref; an image left with no reference and no
	// container goes with it, which is how a refused candidate disappears.
	UntagImage(ctx context.Context, ref string) error
	// RefreshedImages lists the images this host's refresh built (they
	// carry the refresh-of label); RemoveImage deletes one by ID and fails
	// while a container still uses it. Neither removal touches the image's
	// parents: a refreshed image is one layer on a full build that stays.
	RefreshedImages(ctx context.Context) ([]ImageInfo, error)
	RemoveImage(ctx context.Context, id string) error
}

// RemoveImageTimeout bounds one RemoveImage of the refresh's clean-up and
// of gc. A healthy daemon deletes one layer in well under a second; one
// that never answers a delete (the reference host 2026-10-22: Docker 29 with the
// containerd image store, after a cycle of image parents) must not hold
// the rest of the list or the refresh's lock.
var RemoveImageTimeout = time.Minute

// ImageInfo is one image on the daemon: one a refresh built, or a full
// build (FullBuildLister).
type ImageInfo struct {
	ID      string
	Tags    []string
	Created time.Time
	Size    int64
	// RefreshOf is the full build a refreshed image was committed on (its
	// refresh-of label); empty for a full build.
	RefreshOf string
}

// FullBuildLister is an optional capability: list the full image builds on
// the daemon that no tag names. Every `smith image import` after a change of
// the helpers or the base image moves the tag to a new full build and
// leaves the previous one behind, two gigabytes each (T-0018); gc lists
// them, keeps the newest as the way back, and removes the rest.
type FullBuildLister interface {
	UntaggedFullBuilds(ctx context.Context) ([]ImageInfo, error)
}

// LegacyCount is how many containers and volumes still carry the instance
// label from before the daemon passed its host uuid to the backend. Images
// are not counted: a full build is labelled by the daemon that built it
// (smith-imagebuild on the operator's daemon, without a host uuid) and
// loaded as it is, so images are never scoped to an instance.
type LegacyCount struct {
	Containers int `json:"containers"`
	Volumes    int `json:"volumes"`
}

// LegacyCounter is an optional capability: count the containers and
// volumes that carry the legacy instance label, so that doctor can say when
// none is left and the acceptance of that label can go (T-0019).
type LegacyCounter interface {
	CountLegacyInstance(ctx context.Context) (LegacyCount, error)
}

// ImageLoader is an optional capability: load an image archive in the
// `docker save` format into the daemon and report the references it carried.
// It is how a built image reaches the runtime account's daemon without that
// account having network access or a shell (ADR-0013).
type ImageLoader interface {
	// progress receives the daemon's load messages as they arrive; nil is
	// allowed. A load of a multi-gigabyte archive takes minutes, and the
	// caller keeps its client informed through it.
	LoadImage(ctx context.Context, archive io.Reader, progress func(string)) ([]string, error)
}

// RuntimeStatsReader is an optional capability: one non-streaming resource
// sample of a running runtime, for `smith stats`.
type RuntimeStatsReader interface {
	RuntimeStats(ctx context.Context, ref RuntimeRef) (RuntimeStats, error)
}

// RuntimeStats is one sample. Values a backend cannot report stay zero and
// the caller shows them as unknown rather than as zero usage.
type RuntimeStats struct {
	CPUPercent  float64 `json:"cpu_percent"`
	MemoryBytes int64   `json:"memory_bytes"`
	MemoryLimit int64   `json:"memory_limit"`
	Pids        int64   `json:"pids"`
	PidsLimit   int64   `json:"pids_limit"`
}

// ResourceLister is an optional capability used by garbage collection: it
// enumerates the volumes this instance owns so that the service can compare
// them with the registry. It never removes anything.
type ResourceLister interface {
	ListVolumes(ctx context.Context) ([]VolumeRef, error)
}

// VMHousekeeper is an optional capability of the VM backend (ADR-0037,
// plan slice 7): what `smith gc` lists and removes beyond runtimes and
// volumes, and what no sandbox row knows about: the guest images of the
// store, the tools generations and the Docker disks of stopped guests.
type VMHousekeeper interface {
	GuestImages(ctx context.Context) ([]GuestImage, error)
	RemoveGuestImage(ctx context.Context, digest string) error
	ToolsGenerations(ctx context.Context) ([]ToolsGeneration, error)
	RemoveToolsGeneration(ctx context.Context, name string) error
	DockerDisks(ctx context.Context) ([]DockerDisk, error)
	// CompactDockerDisk rewrites a stopped guest's Docker disk without the
	// space its guest freed; it refuses while the guest runs.
	CompactDockerDisk(ctx context.Context, sandboxID string) error
}

// GuestImage is one guest image of the VM backend's store.
type GuestImage struct {
	Digest string `json:"digest"`
	Tag    string `json:"tag"`
	Size   int64  `json:"size"`
	// InUse is true while a recorded run was provisioned from it.
	InUse bool `json:"in_use"`
	// Shadowed is true when a newer build in the store carries the same
	// tag: the tag resolves to that newer build, so this one is reachable
	// only by its digest.
	Shadowed bool `json:"shadowed,omitempty"`
}

// ToolsGeneration is one tools generation of the VM backend.
type ToolsGeneration struct {
	Name    string `json:"name"`
	Current bool   `json:"current"`
	// InUse is true while a recorded run shares it.
	InUse bool `json:"in_use"`
}

// DockerDisk is the Docker disk of one VM sandbox.
type DockerDisk struct {
	SandboxID string `json:"sandbox_id"`
	Path      string `json:"path"`
	// Size is the space the disk file takes on the host now.
	Size int64 `json:"size"`
	// Running is true while the sandbox's guest runs, which forbids a
	// compaction.
	Running bool `json:"running"`
}

// HelperLister is an optional capability: backends that run short-lived
// helper containers (volume init, archive, restore) can list the ones a
// crash left behind, stopped or never started, so that gc removes them. A
// leftover helper holds the sandbox's volumes and blocks their purge.
type HelperLister interface {
	ListStaleHelpers(ctx context.Context) ([]RuntimeRef, error)
}

// VolumeRef identifies one owned volume.
type VolumeRef struct {
	Name      string `json:"name"`
	SandboxID string `json:"sandbox_id"`
	Role      string `json:"role"`
}

// RuntimeLogReader is an optional capability: bounded logs of a runtime.
type RuntimeLogReader interface {
	RuntimeLogs(ctx context.Context, ref RuntimeRef, limit int64) (stdout, stderr []byte, err error)
}

// VolumeFileAccess is an optional capability: read and replace a bounded set
// of files inside a stopped sandbox's volumes through a short-lived offline
// helper with no network, no credentials and only those volumes mounted. It
// exists so that configuration can be inspected and applied while the
// sandbox is stopped (ACP-1.0 chapter 12.2); it is never a general host or
// guest file API.
type VolumeFileAccess interface {
	// ReadVolumeFiles returns the content of the root-relative paths that
	// exist as regular files. Symbolic links, special files and files above
	// the size bound are reported as errors, never followed or truncated.
	ReadVolumeFiles(ctx context.Context, spec SandboxSpec, req VolumeFileRequest) (map[string][]byte, error)
	// WriteVolumeFiles replaces the given root-relative files atomically and
	// removes the listed ones, all owned by the sandbox user. A symbolic
	// link anywhere on a target path is an error.
	WriteVolumeFiles(ctx context.Context, spec SandboxSpec, req VolumeWriteRequest) error
}

// VolumeFileRequest names the files to read.
type VolumeFileRequest struct {
	// Root is the absolute directory inside a mounted volume.
	Root string
	// Paths are root-relative file paths.
	Paths []string
	// MaxBytes bounds the total payload; zero means the default.
	MaxBytes int64
}

// VolumeWriteRequest names the files to write and remove.
type VolumeWriteRequest struct {
	Root   string
	Files  map[string][]byte
	Remove []string
	// UID and GID own the written files; zero means the sandbox default.
	UID int
	GID int
}

// VolumeArchiver is an optional capability used by export and import: it
// streams the content of a sandbox volume as a tar archive and restores one
// from a tar archive, both with the runtime stopped. The backend does not
// decide what belongs in the archive; the caller filters it.
type VolumeArchiver interface {
	// ArchiveVolume streams the mount path of a sandbox volume as tar.
	ArchiveVolume(ctx context.Context, spec SandboxSpec, mountPath string) (io.ReadCloser, error)
	// RestoreVolume extracts a tar archive into the mount path of a sandbox
	// volume, owned by the sandbox user.
	RestoreVolume(ctx context.Context, spec SandboxSpec, mountPath string, archive io.Reader) error
}

// VolumeInitializer is an optional capability. Named volumes of a rootless
// daemon start out owned by the container root; backends that need a
// controlled helper to hand ownership to the sandbox user and seed an empty
// home (handover 9.3, 9.4) implement it, and the sandbox service calls it for
// every newly created volume before the first start.
type VolumeInitializer interface {
	// EnsureVolumesDetailed behaves like EnsureVolumes and also returns the
	// names of the volumes it created in this call.
	EnsureVolumesDetailed(ctx context.Context, spec SandboxSpec) (created []string, err error)
	// InitVolumes initializes ownership and seed content of the named
	// volumes without touching existing data.
	InitVolumes(ctx context.Context, spec SandboxSpec, names []string) error
}
