// Package docker implements the rootless Docker backend. It talks to one
// explicitly configured Unix socket through the engine client, verifies the
// daemon identity before doing anything, and turns a SandboxSpec into a
// hardened container: capabilities dropped, root filesystem read-only,
// private namespaces, no port publishing, mounts restricted to named volumes
// and read-only control-plane material.
package docker

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/darkodemic/smith/internal/backend"
	"github.com/darkodemic/smith/internal/backend/docker/engine"
	"github.com/darkodemic/smith/internal/ops"
)

// Labels placed on every resource the backend creates. Reconciliation and
// cleanup select by these labels; a name alone never authorizes deletion.
const (
	LabelSandbox  = "smith.session"
	LabelRun      = "smith.run"
	LabelRole     = "smith.role"
	LabelInstance = "smith.instance"
	LabelMount    = "smith.mount"

	RoleSandbox = "session"
	RoleVolume  = "volume"
	RoleNetwork = "network"
	RoleHelper  = "helper"
)

// Versions of the Docker engine the recorded test runs used. These constants
// are the record: they are raised only after a test run on the newer daemon,
// and the changelog notes the change. They are facts about the test run, not
// minimums: the engine client negotiates any API from
// engine.MinRequiredAPIVersion up, and doctor reports an engine below these
// as older than tested (WARN) rather than unsupported. TestedAPIVersion is
// the API the tests negotiated, which is by construction
// engine.MaxSupportedAPIVersion: negotiation never goes above it, so a daemon
// newer than the client still speaks this version. The openSUSE docker
// package (29.4.0_ce at the time of ADR-0017) is the reason this is a doctor
// check and not an assumption.
const (
	TestedEngineVersion = "29.7.2"
	TestedAPIVersion    = "1.51"
	// MinAPIVersion is the oldest daemon API the backend accepts; below it
	// Probe fails and doctor reports FAIL.
	MinAPIVersion = engine.MinRequiredAPIVersion
)

// Options configure the backend. Everything is explicit: no environment
// variables or Docker CLI configuration are consulted.
type Options struct {
	// Endpoint is the rootless daemon socket, unix:///run/user/<uid>/docker.sock.
	Endpoint string
	// ExpectedDaemonUID must own the socket; it is the runtime account's UID.
	ExpectedDaemonUID int
	// StateDir is the only host directory from which read-only bind mounts
	// may originate (sandbox identities, managed authorized keys).
	StateDir string
	// InstanceID labels resources with the host installation identity.
	InstanceID string
	Logger     *slog.Logger
}

// Backend is the rootless Docker implementation of backend.Backend.
type Backend struct {
	opts   Options
	client *engine.Client
	log    *slog.Logger

	mu   sync.Mutex
	caps *backend.Capabilities
}

// Compile-time interface checks.
var (
	_ backend.Backend      = (*Backend)(nil)
	_ backend.Pauser       = (*Backend)(nil)
	_ backend.ImageBuilder = (*Backend)(nil)
)

// New validates the options and prepares a client. It does not contact the
// daemon; Probe does.
func New(opts Options) (*Backend, error) {
	client, err := engine.New(opts.Endpoint)
	if err != nil {
		return nil, err
	}
	if opts.ExpectedDaemonUID < 0 {
		return nil, ops.New(ops.CategoryInvalidInput, "expected daemon UID must not be negative")
	}
	if !filepath.IsAbs(opts.StateDir) {
		return nil, ops.Newf(ops.CategoryInvalidInput, "state directory must be absolute, got %q", opts.StateDir)
	}
	opts.StateDir = filepath.Clean(opts.StateDir)
	if opts.InstanceID == "" {
		opts.InstanceID = LegacyInstanceID
	}
	if opts.Logger == nil {
		opts.Logger = slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelWarn}))
	}
	return &Backend{opts: opts, client: client, log: opts.Logger}, nil
}

// Engine exposes the underlying client for integration tests and helpers
// that need operations outside the backend contract.
func (b *Backend) Engine() *engine.Client { return b.client }

// Probe verifies the socket owner, negotiates the API version and checks
// that the daemon runs rootless. Capabilities are cached for later calls.
func (b *Backend) Probe(ctx context.Context) (backend.Capabilities, error) {
	var caps backend.Capabilities
	st, err := os.Stat(b.client.SocketPath())
	if err != nil {
		return caps, ops.Wrap(ops.CategoryPrecondition, err, "docker socket not accessible: "+b.client.SocketPath()).
			WithCode(backend.CodeSocketMissing).
			WithRemediation("start the rootless docker user service for the runtime account")
	}
	if st.Mode()&os.ModeSocket == 0 {
		return caps, ops.Newf(ops.CategoryPolicy, "%s is not a Unix socket", b.client.SocketPath())
	}
	sys, ok := st.Sys().(*syscall.Stat_t)
	if !ok {
		return caps, ops.New(ops.CategoryInternal, "cannot read socket ownership")
	}
	if int(sys.Uid) != b.opts.ExpectedDaemonUID {
		return caps, ops.Newf(ops.CategoryPolicy, "docker socket %s is owned by UID %d, expected the runtime account UID %d", b.client.SocketPath(), sys.Uid, b.opts.ExpectedDaemonUID).
			WithRemediation("point runtime.docker_endpoint at the rootless daemon of the runtime account; a rootful or foreign daemon is refused")
	}
	ver, err := b.client.Negotiate(ctx)
	if err != nil {
		return caps, err
	}
	info, err := b.client.Info(ctx)
	if err != nil {
		return caps, err
	}
	rootless := false
	for _, o := range info.SecurityOptions {
		if o == "name=rootless" {
			rootless = true
		}
	}
	if !rootless {
		return caps, ops.Newf(ops.CategoryPolicy, "docker daemon at %s is not rootless (security options: %s)", b.client.SocketPath(), strings.Join(info.SecurityOptions, ", ")).
			WithRemediation("use the dedicated rootless daemon; the rootful host daemon is never a Smith backend")
	}
	cgroupVersion, _ := strconv.Atoi(info.CgroupVersion)
	caps = backend.Capabilities{
		Backend:         "docker-rootless",
		ServerVersion:   info.ServerVersion,
		APIVersion:      b.client.APIVersion(),
		Rootless:        true,
		DaemonUID:       int(sys.Uid),
		CgroupVersion:   cgroupVersion,
		CgroupDriver:    info.CgroupDriver,
		StorageDriver:   info.Driver,
		SecurityOptions: append([]string(nil), info.SecurityOptions...),
		// Pausing needs the cgroup v2 freezer; the integration suite proves
		// it positively, this only states the precondition.
		SupportsPause: cgroupVersion == 2,
	}
	if ver.Os != "" && ver.Os != "linux" {
		return caps, ops.Newf(ops.CategoryUnsupported, "daemon OS %q is not linux", ver.Os)
	}
	b.mu.Lock()
	b.caps = &caps
	b.mu.Unlock()
	return caps, nil
}

// ensureProbed runs Probe once so that no operation reaches an unverified
// daemon.
func (b *Backend) ensureProbed(ctx context.Context) error {
	b.mu.Lock()
	probed := b.caps != nil
	b.mu.Unlock()
	if probed {
		return nil
	}
	_, err := b.Probe(ctx)
	return err
}

// ResolveImage returns the immutable reference of a locally present image:
// its repo digest when available, otherwise its content ID. It never pulls.
func (b *Backend) ResolveImage(ctx context.Context, ref string) (string, error) {
	if err := b.ensureProbed(ctx); err != nil {
		return "", err
	}
	img, err := b.client.ImageInspect(ctx, ref)
	if err != nil && engine.IsNotFound(err) {
		// A sandbox pins the form the daemon reported at start,
		// "<name>@sha256:<digest>". For an image that was built or imported
		// rather than pulled, that digest is the image ID, and the daemon
		// reports the pairing only while the name still points at that
		// image: importing a newer build under the same tag makes the old
		// pairing disappear although the image itself is still there. The
		// image is content-addressed by its ID, so the pinned content is
		// exactly what the ID names; a registry digest that is not an ID
		// simply stays not found.
		if id, ok := digestOf(ref); ok {
			if byID, idErr := b.client.ImageInspect(ctx, id); idErr == nil {
				img, err = byID, nil
			}
		}
	}
	if err != nil {
		if engine.IsNotFound(err) {
			return "", ops.Newf(ops.CategoryNotFound, "image %q is not present on the rootless daemon", ref).
				WithRemediation("build or import the pinned image explicitly; images are never pulled implicitly")
		}
		return "", err
	}
	for _, d := range img.RepoDigests {
		if strings.Contains(d, "@sha256:") {
			return d, nil
		}
	}
	if img.ID == "" {
		return "", ops.New(ops.CategoryBackend, "image inspect returned no ID")
	}
	// An image found by ID after its name moved on has no repo digest left.
	// The result is what containers are created from, so it has to be a
	// reference the daemon still answers to: the ID, not the stale pairing.
	return img.ID, nil
}

// digestOf extracts the "sha256:<hex>" part of a "<name>@sha256:<hex>"
// reference, which for a built or imported image is also its ID.
func digestOf(ref string) (string, bool) {
	_, digest, ok := strings.Cut(ref, "@")
	if !ok || !strings.HasPrefix(digest, "sha256:") || len(digest) != len("sha256:")+64 {
		return "", false
	}
	for _, c := range digest[len("sha256:"):] {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return "", false
		}
	}
	return digest, true
}

// BuildImage builds an image from a tar context and returns its ID.
func (b *Backend) BuildImage(ctx context.Context, contextTar io.Reader, tag string, buildArgs, labels map[string]string) (string, error) {
	if err := b.ensureProbed(ctx); err != nil {
		return "", err
	}
	if !imageTagRE.MatchString(tag) {
		return "", ops.Newf(ops.CategoryInvalidInput, "image tag %q is not a valid repository:tag", tag)
	}
	all := map[string]string{}
	for k, v := range labels {
		all[k] = v
	}
	all[LabelInstance], all[LabelRole] = b.opts.InstanceID, "image"
	return b.client.Build(ctx, contextTar, tag, buildArgs, all, func(line string) {
		b.log.Debug("build", "line", strings.TrimRight(line, "\n"))
	})
}

// LoadImage implements backend.ImageLoader.
func (b *Backend) LoadImage(ctx context.Context, archive io.Reader, progress func(string)) ([]string, error) {
	if err := b.ensureProbed(ctx); err != nil {
		return nil, err
	}
	return b.client.ImageLoad(ctx, archive, progress)
}

// sandboxLabels are the labels shared by all resources of a sandbox.
func (b *Backend) sandboxLabels(sandboxID, role string) map[string]string {
	return map[string]string{
		LabelSandbox:  sandboxID,
		LabelRole:     role,
		LabelInstance: b.opts.InstanceID,
	}
}

// EnsureVolumes creates missing sandbox volumes and verifies existing ones.
func (b *Backend) EnsureVolumes(ctx context.Context, spec backend.SandboxSpec) error {
	_, err := b.EnsureVolumesDetailed(ctx, spec)
	return err
}

// EnsureVolumesDetailed is EnsureVolumes that also reports which volumes it
// created, so that InitVolumes can seed exactly those.
func (b *Backend) EnsureVolumesDetailed(ctx context.Context, spec backend.SandboxSpec) ([]string, error) {
	if err := b.ensureProbed(ctx); err != nil {
		return nil, err
	}
	if err := validateIdentity(spec); err != nil {
		return nil, err
	}
	var created []string
	for _, v := range spec.Volumes {
		if err := validateVolume(v); err != nil {
			return created, err
		}
		existing, err := b.client.VolumeInspect(ctx, v.Name)
		switch {
		case err == nil:
			if existing.Labels[LabelSandbox] != spec.SandboxID {
				return created, ops.Newf(ops.CategoryConflict, "volume %q exists but belongs to sandbox %q, not %q", v.Name, existing.Labels[LabelSandbox], spec.SandboxID).
					WithRemediation("choose a different sandbox name or purge the stale sandbox explicitly")
			}
			if existing.Labels[LabelRole] != RoleVolume {
				return created, ops.Newf(ops.CategoryConflict, "volume %q is not a Smith sandbox volume", v.Name)
			}
		case engine.IsNotFound(err):
			labels := b.sandboxLabels(spec.SandboxID, RoleVolume)
			labels[LabelMount] = v.MountPath
			if _, err := b.client.VolumeCreate(ctx, engine.VolumeCreateRequest{Name: v.Name, Driver: "local", Labels: labels}); err != nil {
				return created, err
			}
			created = append(created, v.Name)
		default:
			return created, err
		}
	}
	return created, nil
}

// ensureNetwork returns the sandbox-private network ID for restricted
// egress, creating the network on first use.
func (b *Backend) ensureNetwork(ctx context.Context, spec backend.SandboxSpec) (string, error) {
	name := networkName(spec.SandboxID)
	if n, err := b.client.NetworkInspect(ctx, name); err == nil {
		if n.Labels[LabelSandbox] != spec.SandboxID {
			return "", ops.Newf(ops.CategoryConflict, "network %q exists but belongs to another sandbox", name)
		}
		return n.ID, nil
	} else if !engine.IsNotFound(err) {
		return "", err
	}
	resp, err := b.client.NetworkCreate(ctx, engine.NetworkCreateRequest{
		Name:     name,
		Driver:   "bridge",
		Internal: false,
		Labels:   b.sandboxLabels(spec.SandboxID, RoleNetwork),
	})
	if err != nil {
		if engine.IsConflict(err) {
			if n, ierr := b.client.NetworkInspect(ctx, name); ierr == nil {
				return n.ID, nil
			}
		}
		return "", err
	}
	if resp.Warning != "" {
		b.log.Warn("network create warning", "network", name, "warning", resp.Warning)
	}
	return resp.ID, nil
}

// Provision creates the sandbox container without starting it.
func (b *Backend) Provision(ctx context.Context, spec backend.SandboxSpec) (backend.RuntimeRef, error) {
	var ref backend.RuntimeRef
	if err := b.ensureProbed(ctx); err != nil {
		return ref, err
	}
	if err := validateSpec(spec, b.opts.StateDir); err != nil {
		return ref, err
	}
	image, err := b.ResolveImage(ctx, spec.Image)
	if err != nil {
		return ref, err
	}
	networkID := ""
	if spec.Network == backend.NetworkRestrictedEgress {
		networkID, err = b.ensureNetwork(ctx, spec)
		if err != nil {
			return ref, err
		}
	}
	resolvConf, err := ensureSealedResolvConf(b.opts.StateDir)
	if err != nil {
		return ref, err
	}
	req, err := buildCreateRequest(spec, image, networkID, b.opts.InstanceID, resolvConf)
	if err != nil {
		return ref, err
	}
	resp, err := b.client.ContainerCreate(ctx, containerName(spec.RunID), req)
	if err != nil {
		if engine.IsConflict(err) {
			return ref, ops.Wrap(ops.CategoryConflict, err, "a runtime for run "+spec.RunID+" already exists").
				WithRemediation("reconcile the registry before provisioning again")
		}
		return ref, err
	}
	for _, w := range resp.Warnings {
		b.log.Warn("container create warning", "run", spec.RunID, "warning", w)
	}
	return backend.RuntimeRef{ID: resp.ID, SandboxID: spec.SandboxID, RunID: spec.RunID}, nil
}

// Start starts a provisioned runtime.
func (b *Backend) Start(ctx context.Context, ref backend.RuntimeRef) error {
	if err := b.ensureProbed(ctx); err != nil {
		return err
	}
	if err := b.verifyOwnership(ctx, ref); err != nil {
		return err
	}
	return b.client.ContainerStart(ctx, ref.ID)
}

// verifyOwnership checks that the container carries the labels the ref
// claims, so that a stale or forged ref cannot operate on foreign
// containers.
func (b *Backend) verifyOwnership(ctx context.Context, ref backend.RuntimeRef) error {
	insp, err := b.client.ContainerInspect(ctx, ref.ID)
	if err != nil {
		return err
	}
	labels := insp.Config.Labels
	if labels[LabelRole] != RoleSandbox && labels[LabelRole] != RoleHelper {
		return ops.Newf(ops.CategoryPolicy, "container %s is not a Smith runtime", shortID(ref.ID))
	}
	if ref.SandboxID != "" && labels[LabelSandbox] != ref.SandboxID {
		return ops.Newf(ops.CategoryPolicy, "container %s belongs to sandbox %q, not %q", shortID(ref.ID), labels[LabelSandbox], ref.SandboxID)
	}
	if ref.RunID != "" && labels[LabelRun] != ref.RunID {
		return ops.Newf(ops.CategoryPolicy, "container %s belongs to run %q, not %q", shortID(ref.ID), labels[LabelRun], ref.RunID)
	}
	return nil
}

// Executor returns an executor bound to the runtime.
func (b *Backend) Executor(ref backend.RuntimeRef) backend.Executor {
	return &executor{b: b, ref: ref}
}

// Inspect observes the runtime.
func (b *Backend) Inspect(ctx context.Context, ref backend.RuntimeRef) (backend.RuntimeStatus, error) {
	if err := b.ensureProbed(ctx); err != nil {
		return backend.RuntimeStatus{}, err
	}
	insp, err := b.client.ContainerInspect(ctx, ref.ID)
	if err != nil {
		if engine.IsNotFound(err) {
			return backend.RuntimeStatus{State: backend.RuntimeMissing}, nil
		}
		return backend.RuntimeStatus{}, err
	}
	return statusFromInspect(insp), nil
}

// statusFromInspect maps the daemon's state object to the contract.
func statusFromInspect(insp engine.ContainerInspect) backend.RuntimeStatus {
	st := backend.RuntimeStatus{
		ExitCode:  insp.State.ExitCode,
		OOMKilled: insp.State.OOMKilled,
		PID:       insp.State.Pid,
		Labels:    insp.Config.Labels,
	}
	switch {
	case insp.State.Paused:
		st.State = backend.RuntimePaused
	case insp.State.Running:
		st.State = backend.RuntimeRunning
	case insp.State.Dead:
		st.State = backend.RuntimeDead
	case insp.State.Status == "created":
		st.State = backend.RuntimeCreated
	default:
		st.State = backend.RuntimeExited
	}
	if t, err := time.Parse(time.RFC3339Nano, insp.State.StartedAt); err == nil && t.Unix() > 0 {
		st.StartedAt = t
	}
	if t, err := time.Parse(time.RFC3339Nano, insp.State.FinishedAt); err == nil && t.Unix() > 0 {
		st.FinishedAt = t
	}
	return st
}

// Stop stops a runtime. The grace period is rounded up to whole seconds as
// the daemon requires; Force skips the grace period.
func (b *Backend) Stop(ctx context.Context, ref backend.RuntimeRef, mode backend.StopMode) error {
	if err := b.ensureProbed(ctx); err != nil {
		return err
	}
	if err := b.verifyOwnership(ctx, ref); err != nil {
		return err
	}
	if mode.Force {
		err := b.client.ContainerKill(ctx, ref.ID, "SIGKILL")
		if err != nil && !engine.IsConflict(err) && !engine.IsNotFound(err) {
			return err
		}
		return nil
	}
	secs := int((mode.GracePeriod + time.Second - 1) / time.Second)
	if secs <= 0 {
		secs = 10
	}
	stopCtx, cancel := context.WithTimeout(ctx, time.Duration(secs+30)*time.Second)
	defer cancel()
	err := b.client.ContainerStop(stopCtx, ref.ID, secs)
	if err != nil && engine.IsConflict(err) {
		// 304/409 style: already stopped.
		return nil
	}
	return err
}

// DestroyRuntime removes the container and, when no other container uses
// it, the sandbox network. Volumes are untouched.
func (b *Backend) DestroyRuntime(ctx context.Context, ref backend.RuntimeRef) error {
	if err := b.ensureProbed(ctx); err != nil {
		return err
	}
	insp, err := b.client.ContainerInspect(ctx, ref.ID)
	if err != nil {
		if engine.IsNotFound(err) {
			return nil
		}
		return err
	}
	if err := b.verifyOwnership(ctx, ref); err != nil {
		return err
	}
	if err := b.client.ContainerRemove(ctx, ref.ID, true); err != nil && !engine.IsNotFound(err) {
		return err
	}
	sandboxID := insp.Config.Labels[LabelSandbox]
	if sandboxID == "" {
		return nil
	}
	n, err := b.client.NetworkInspect(ctx, networkName(sandboxID))
	if err != nil {
		if engine.IsNotFound(err) {
			return nil
		}
		return err
	}
	if len(n.Containers) == 0 && n.Labels[LabelSandbox] == sandboxID {
		if err := b.client.NetworkRemove(ctx, n.ID); err != nil && !engine.IsNotFound(err) {
			return err
		}
	}
	return nil
}

// DestroyVolumes removes the named volumes of a sandbox. Each volume must
// carry the sandbox label; anything else is refused.
func (b *Backend) DestroyVolumes(ctx context.Context, sandboxID string, names []string) error {
	if err := b.ensureProbed(ctx); err != nil {
		return err
	}
	if sandboxID == "" {
		return ops.New(ops.CategoryInvalidInput, "sandbox ID is required to destroy volumes")
	}
	for _, name := range names {
		v, err := b.client.VolumeInspect(ctx, name)
		if err != nil {
			if engine.IsNotFound(err) {
				continue
			}
			return err
		}
		if v.Labels[LabelSandbox] != sandboxID || v.Labels[LabelRole] != RoleVolume {
			return ops.Newf(ops.CategoryPolicy, "refusing to remove volume %q: it does not belong to sandbox %q", name, sandboxID)
		}
		if err := b.client.VolumeRemove(ctx, name); err != nil && !engine.IsNotFound(err) {
			return err
		}
	}
	return nil
}

// ListRuntimes returns every sandbox container of this instance.
func (b *Backend) ListRuntimes(ctx context.Context) ([]backend.RuntimeRef, error) {
	if err := b.ensureProbed(ctx); err != nil {
		return nil, err
	}
	list, err := b.listContainers(ctx, map[string]string{LabelRole: RoleSandbox})
	if err != nil {
		return nil, err
	}
	refs := make([]backend.RuntimeRef, 0, len(list))
	for _, c := range list {
		refs = append(refs, backend.RuntimeRef{ID: c.ID, SandboxID: c.Labels[LabelSandbox], RunID: c.Labels[LabelRun]})
	}
	return refs, nil
}

// ListStaleHelpers implements backend.HelperLister: helper containers of
// this instance that are not running. A running helper is at work for an
// operation in flight and is left alone.
func (b *Backend) ListStaleHelpers(ctx context.Context) ([]backend.RuntimeRef, error) {
	if err := b.ensureProbed(ctx); err != nil {
		return nil, err
	}
	list, err := b.listContainers(ctx, map[string]string{LabelRole: RoleHelper})
	if err != nil {
		return nil, err
	}
	var refs []backend.RuntimeRef
	for _, c := range list {
		if c.State == "running" || c.State == "paused" || c.State == "restarting" {
			continue
		}
		refs = append(refs, backend.RuntimeRef{ID: c.ID, SandboxID: c.Labels[LabelSandbox]})
	}
	return refs, nil
}

// Pause freezes the runtime.
func (b *Backend) Pause(ctx context.Context, ref backend.RuntimeRef) error {
	if err := b.ensureProbed(ctx); err != nil {
		return err
	}
	if err := b.verifyOwnership(ctx, ref); err != nil {
		return err
	}
	return b.client.ContainerPause(ctx, ref.ID)
}

// Unpause thaws the runtime.
func (b *Backend) Unpause(ctx context.Context, ref backend.RuntimeRef) error {
	if err := b.ensureProbed(ctx); err != nil {
		return err
	}
	if err := b.verifyOwnership(ctx, ref); err != nil {
		return err
	}
	return b.client.ContainerUnpause(ctx, ref.ID)
}

func containerName(runID string) string { return "smith-run-" + sanitizeName(runID) }

func networkName(sandboxID string) string { return "smith-net-" + sanitizeName(sandboxID) }

// sanitizeName keeps only characters Docker accepts in resource names.
func sanitizeName(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_', r == '.':
			b.WriteRune(r)
		default:
			b.WriteRune('-')
		}
	}
	out := b.String()
	if out == "" {
		out = "x"
	}
	if len(out) > 60 {
		out = out[:60]
	}
	return out
}

func shortID(id string) string {
	if len(id) > 12 {
		return id[:12]
	}
	return id
}

// String describes the backend for logs.
func (b *Backend) String() string {
	return fmt.Sprintf("docker-rootless(%s, uid=%d)", b.client.SocketPath(), b.opts.ExpectedDaemonUID)
}

// ListVolumes implements backend.ResourceLister over the volumes labelled
// for this instance. It never removes anything.
func (b *Backend) ListVolumes(ctx context.Context) ([]backend.VolumeRef, error) {
	if err := b.ensureProbed(ctx); err != nil {
		return nil, err
	}
	list, err := b.listVolumes(ctx, nil)
	if err != nil {
		return nil, err
	}
	out := make([]backend.VolumeRef, 0, len(list))
	for _, v := range list {
		out = append(out, backend.VolumeRef{Name: v.Name, SandboxID: v.Labels[LabelSandbox], Role: v.Labels[LabelRole]})
	}
	return out, nil
}

// RuntimeLogs implements backend.RuntimeLogReader with a byte bound so that
// a noisy sandbox can never flood the caller.
func (b *Backend) RuntimeLogs(ctx context.Context, ref backend.RuntimeRef, limit int64) ([]byte, []byte, error) {
	if err := b.ensureProbed(ctx); err != nil {
		return nil, nil, err
	}
	if err := b.verifyOwnership(ctx, ref); err != nil {
		return nil, nil, err
	}
	if limit <= 0 || limit > 4<<20 {
		limit = 256 << 10
	}
	return b.client.ContainerLogs(ctx, ref.ID, limit)
}

var (
	_ backend.ResourceLister   = (*Backend)(nil)
	_ backend.RuntimeLogReader = (*Backend)(nil)
)

// RuntimeStats implements backend.RuntimeStatsReader with a single sample.
// CPU is the share between the two cgroup readings the daemon returns; when
// the deltas are not usable the value stays zero and the caller says so.
func (b *Backend) RuntimeStats(ctx context.Context, ref backend.RuntimeRef) (backend.RuntimeStats, error) {
	if err := b.ensureProbed(ctx); err != nil {
		return backend.RuntimeStats{}, err
	}
	if err := b.verifyOwnership(ctx, ref); err != nil {
		return backend.RuntimeStats{}, err
	}
	s, err := b.client.ContainerStats(ctx, ref.ID)
	if err != nil {
		return backend.RuntimeStats{}, err
	}
	out := backend.RuntimeStats{MemoryBytes: s.MemoryStats.Usage, MemoryLimit: s.MemoryStats.Limit,
		Pids: s.PidsStats.Current, PidsLimit: s.PidsStats.Limit}
	// The daemon reports the page cache inside the usage figure; the working
	// set is the honest number to compare with a limit.
	if inactive, ok := s.MemoryStats.Stats["inactive_file"]; ok && inactive <= out.MemoryBytes {
		out.MemoryBytes -= inactive
	}
	cpuDelta := s.CPUStats.CPUUsage.TotalUsage - s.PreCPUStats.CPUUsage.TotalUsage
	sysDelta := s.CPUStats.SystemUsage - s.PreCPUStats.SystemUsage
	if cpuDelta > 0 && sysDelta > 0 {
		cpus := float64(s.CPUStats.OnlineCPUs)
		if cpus == 0 {
			cpus = 1
		}
		out.CPUPercent = float64(cpuDelta) / float64(sysDelta) * cpus * 100
	}
	return out, nil
}

var _ backend.RuntimeStatsReader = (*Backend)(nil)

// LegacyInstanceID is the instance label every container and volume
// carried before 2026-10-24, when the daemon did not pass its host uuid and
// New fell back to this value. From 2026-10-24 to 2026-10-25 the container
// and volume listings accepted it next to the real id (T-0019); they no
// longer do, and CountLegacyInstance reports what still carries it so that
// doctor can name it. It stays the default of a backend without an id,
// which only builds images (smith-imagebuild) and lists nothing by instance.
const LegacyInstanceID = "unset"

// instanceLabels are labels plus this instance's id, the filter of every
// container and volume listing.
func (b *Backend) instanceLabels(labels map[string]string) map[string]string {
	return instanceLabels(b.opts.InstanceID, labels)
}

func instanceLabels(instance string, labels map[string]string) map[string]string {
	m := make(map[string]string, len(labels)+1)
	for k, v := range labels {
		m[k] = v
	}
	m[LabelInstance] = instance
	return m
}

// listContainers lists the containers of this instance that carry labels.
func (b *Backend) listContainers(ctx context.Context, labels map[string]string) ([]engine.ContainerSummary, error) {
	return b.client.ContainerList(ctx, b.instanceLabels(labels))
}

// listVolumes lists the volumes of this instance that carry labels.
func (b *Backend) listVolumes(ctx context.Context, labels map[string]string) ([]engine.Volume, error) {
	return b.client.VolumeList(ctx, b.instanceLabels(labels))
}

// listImages lists images by their labels alone. Images are not scoped to
// an instance: a full build carries the instance label of the daemon that
// built it (smith-imagebuild on the operator's daemon, which has no host
// uuid) and is loaded into the runtime daemon as it is, while a refreshed
// image carries this daemon's id. Both are this instance's images; the
// smith.image labels say what they are.
func (b *Backend) listImages(ctx context.Context, labels map[string]string) ([]engine.ImageSummary, error) {
	return b.client.ImageList(ctx, labels)
}

// CountLegacyInstance implements backend.LegacyCounter: the containers and
// volumes that still carry LegacyInstanceID, which the listings no longer
// return. A backend whose own id is the legacy value has nothing to migrate
// from and reports zero. Images are not counted; see listImages.
func (b *Backend) CountLegacyInstance(ctx context.Context) (backend.LegacyCount, error) {
	var out backend.LegacyCount
	if err := b.ensureProbed(ctx); err != nil {
		return out, err
	}
	if b.opts.InstanceID == LegacyInstanceID {
		return out, nil
	}
	legacy := map[string]string{LabelInstance: LegacyInstanceID}
	containers, err := b.client.ContainerList(ctx, legacy)
	if err != nil {
		return out, err
	}
	volumes, err := b.client.VolumeList(ctx, legacy)
	if err != nil {
		return out, err
	}
	out.Containers, out.Volumes = len(containers), len(volumes)
	return out, nil
}
