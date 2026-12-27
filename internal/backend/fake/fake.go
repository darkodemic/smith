// Package fake is an in-memory backend.Backend for unit tests. It records
// every call, supports failure injection per method and dispatches Exec on
// argv[0] to test-registered handlers, so service flows can be exercised
// without Docker.
package fake

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"path"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/darkodemic/smith/internal/backend"
	"github.com/darkodemic/smith/internal/ops"
)

// Handler simulates a command inside a runtime.
type Handler func(ctx context.Context, rt *Runtime, cmd backend.Command) (backend.ExecResult, error)

// Volume is a simulated named volume with a tiny key/value file system.
type Volume struct {
	Name   string
	Labels map[string]string
	Files  map[string]string
}

// Runtime is a simulated container.
type Runtime struct {
	Ref    backend.RuntimeRef
	Spec   backend.SandboxSpec
	Status backend.RuntimeStatus
	// State is scratch space for handlers, for example simulated processes.
	State State
}

// State is a key/value store with its own lock. Handlers run without the
// backend's lock, while the backend and other handlers use the same runtime.
type State struct {
	mu     sync.Mutex
	values map[string]any
}

// Get returns the value of key, or nil when it is not set.
func (s *State) Get(key string) any {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.values[key]
}

// Set stores value under key.
func (s *State) Set(key string, value any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.values == nil {
		s.values = map[string]any{}
	}
	s.values[key] = value
}

// Delete removes key.
func (s *State) Delete(key string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.values, key)
}

// Call is one recorded backend invocation.
type Call struct {
	Method string
	Args   []any
}

// Backend implements backend.Backend, backend.Pauser, backend.Executor,
// backend.ImageLabeler and backend.ImageTagger.
type Backend struct {
	mu         sync.Mutex
	Caps       backend.Capabilities
	Pausable   bool
	images     map[string]string
	labels     map[string]map[string]string
	volumes    map[string]*Volume
	runtimes   map[string]*Runtime
	handlers   map[string]Handler
	calls      []Call
	failOnce   map[string]error
	failAlways map[string]error
	seq        int
	clock      func() time.Time
}

// New returns a backend that looks like a healthy rootless Docker daemon.
func New() *Backend {
	return &Backend{
		Caps: backend.Capabilities{
			Backend: "docker-rootless", ServerVersion: "29.7.2", APIVersion: "1.52", Rootless: true, DaemonUID: 1000,
			CgroupVersion: 2, CgroupDriver: "systemd", StorageDriver: "overlayfs",
			SecurityOptions: []string{"name=seccomp,profile=builtin", "name=rootless", "name=cgroupns"}, SupportsPause: true,
		},
		Pausable:   true,
		images:     map[string]string{},
		labels:     map[string]map[string]string{},
		volumes:    map[string]*Volume{},
		runtimes:   map[string]*Runtime{},
		handlers:   map[string]Handler{},
		failOnce:   map[string]error{},
		failAlways: map[string]error{},
		clock:      time.Now,
	}
}

// AddImage registers an image reference with its digest.
func (b *Backend) AddImage(ref, digest string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.images[ref] = digest
	b.images[digest] = digest
}

// SetImageLabels gives an image labels, by reference or digest, for tests
// of what smithd reads from them.
func (b *Backend) SetImageLabels(ref string, labels map[string]string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if d, ok := b.images[ref]; ok {
		ref = d
	}
	b.labels[ref] = labels
}

// ImageLabels implements backend.ImageLabeler: the image's digest stands in
// for its ID.
func (b *Backend) ImageLabels(ctx context.Context, ref string) (string, map[string]string, error) {
	if err := b.record("ImageLabels", ref); err != nil {
		return "", nil, err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	d, ok := b.images[ref]
	if !ok {
		return "", nil, ops.Newf(ops.CategoryNotFound, "image %q is not present locally", ref)
	}
	out := make(map[string]string, len(b.labels[d]))
	for k, v := range b.labels[d] {
		out[k] = v
	}
	return d, out, nil
}

// TagImage implements backend.ImageTagger: ref resolves to what image
// resolves to.
func (b *Backend) TagImage(ctx context.Context, image, ref string) error {
	if err := b.record("TagImage", image, ref); err != nil {
		return err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	d, ok := b.images[image]
	if !ok {
		return ops.Newf(ops.CategoryNotFound, "image %q is not present locally", image)
	}
	b.images[ref] = d
	return nil
}

// RemoveImage forgets an image, by reference or by digest, so tests can
// describe a backend whose image was pruned or whose tag moved on.
func (b *Backend) RemoveImage(ref string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	digest, ok := b.images[ref]
	delete(b.images, ref)
	if ok {
		for r, d := range b.images {
			if d == digest {
				delete(b.images, r)
			}
		}
	}
}

// Handle registers a handler for commands whose argv[0] equals path.
func (b *Backend) Handle(path string, h Handler) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.handlers[path] = h
}

// FailNext makes the next call of method return err.
func (b *Backend) FailNext(method string, err error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.failOnce[method] = err
}

// FailAlways makes every call of method return err until ClearFailures.
func (b *Backend) FailAlways(method string, err error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.failAlways[method] = err
}

// ClearFailures removes all injected failures.
func (b *Backend) ClearFailures() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.failOnce = map[string]error{}
	b.failAlways = map[string]error{}
}

// Calls returns a copy of the recorded calls.
func (b *Backend) Calls() []Call {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make([]Call, len(b.calls))
	copy(out, b.calls)
	return out
}

// CallCount returns how many times method was invoked.
func (b *Backend) CallCount(method string) int {
	n := 0
	for _, c := range b.Calls() {
		if c.Method == method {
			n++
		}
	}
	return n
}

// ResetCalls clears the recorded calls.
func (b *Backend) ResetCalls() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.calls = nil
}

// Volume returns a simulated volume or nil.
func (b *Backend) Volume(name string) *Volume {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.volumes[name]
}

// VolumeNames lists existing volumes sorted by name.
func (b *Backend) VolumeNames() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make([]string, 0, len(b.volumes))
	for n := range b.volumes {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

// Runtime returns a simulated runtime or nil.
func (b *Backend) Runtime(id string) *Runtime {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.runtimes[id]
}

// RemoveRuntimeExternally deletes a runtime as if something outside Smith
// removed the container.
func (b *Backend) RemoveRuntimeExternally(id string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.runtimes, id)
}

// InjectRuntime adds a runtime that Smith did not create, to test orphan
// detection during reconciliation.
func (b *Backend) InjectRuntime(id string, labels map[string]string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.runtimes[id] = &Runtime{Ref: backend.RuntimeRef{ID: id, SandboxID: labels["smith.session"], RunID: labels["smith.run"]},
		Spec: backend.SandboxSpec{Labels: labels}, Status: backend.RuntimeStatus{State: backend.RuntimeRunning, Labels: labels}}
}

// ListStaleHelpers implements backend.HelperLister: injected runtimes with
// the helper role that are not running.
func (b *Backend) ListStaleHelpers(ctx context.Context) ([]backend.RuntimeRef, error) {
	if err := b.record("ListStaleHelpers"); err != nil {
		return nil, err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []backend.RuntimeRef
	for _, rt := range b.runtimes {
		if rt.Spec.Labels["smith.role"] == "helper" && rt.Status.State != backend.RuntimeRunning && rt.Status.State != backend.RuntimePaused {
			out = append(out, rt.Ref)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

// VolumeAt returns the volume mounted at mountPath in rt, or nil.
func (b *Backend) VolumeAt(rt *Runtime, mountPath string) *Volume {
	for _, v := range rt.Spec.Volumes {
		if v.MountPath == mountPath {
			return b.Volume(v.Name)
		}
	}
	return nil
}

func (b *Backend) record(method string, args ...any) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.calls = append(b.calls, Call{Method: method, Args: args})
	if err, ok := b.failOnce[method]; ok {
		delete(b.failOnce, method)
		return err
	}
	if err, ok := b.failAlways[method]; ok {
		return err
	}
	return nil
}

// Probe implements backend.Backend.
func (b *Backend) Probe(ctx context.Context) (backend.Capabilities, error) {
	if err := b.record("Probe"); err != nil {
		return backend.Capabilities{}, err
	}
	return b.Caps, nil
}

// ResolveImage implements backend.Backend; unknown references are not found.
func (b *Backend) ResolveImage(ctx context.Context, ref string) (string, error) {
	if err := b.record("ResolveImage", ref); err != nil {
		return "", err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	d, ok := b.images[ref]
	if !ok {
		return "", ops.Newf(ops.CategoryNotFound, "image %q is not present locally", ref).WithRemediation("build or import the pinned image first")
	}
	return d, nil
}

// EnsureVolumes implements backend.Backend.
func (b *Backend) EnsureVolumes(ctx context.Context, spec backend.SandboxSpec) error {
	if err := b.record("EnsureVolumes", spec.SandboxID); err != nil {
		return err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, v := range spec.Volumes {
		existing, ok := b.volumes[v.Name]
		if ok {
			if existing.Labels["smith.session"] != spec.SandboxID {
				return ops.Newf(ops.CategoryConflict, "volume %s belongs to another sandbox", v.Name)
			}
			continue
		}
		b.volumes[v.Name] = &Volume{Name: v.Name, Labels: map[string]string{"smith.session": spec.SandboxID, "smith.role": "volume"}, Files: map[string]string{}}
	}
	return nil
}

// EnsureVolumesDetailed implements backend.VolumeInitializer: EnsureVolumes
// that names the volumes it created.
func (b *Backend) EnsureVolumesDetailed(ctx context.Context, spec backend.SandboxSpec) ([]string, error) {
	b.mu.Lock()
	var created []string
	for _, v := range spec.Volumes {
		if _, ok := b.volumes[v.Name]; !ok {
			created = append(created, v.Name)
		}
	}
	b.mu.Unlock()
	if err := b.EnsureVolumes(ctx, spec); err != nil {
		return nil, err
	}
	return created, nil
}

// InitVolumes implements backend.VolumeInitializer. The real helper seeds
// and chowns a volume once and leaves a marker; here the marker is a file in
// the volume, so a test can see which volumes were handed to the helper and
// that a second pass changes nothing.
func (b *Backend) InitVolumes(ctx context.Context, spec backend.SandboxSpec, names []string) error {
	if err := b.record("InitVolumes", spec.SandboxID, names); err != nil {
		return err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, n := range names {
		v, ok := b.volumes[n]
		if !ok {
			return ops.Newf(ops.CategoryNotFound, "volume %s does not exist", n)
		}
		if v.Labels["smith.session"] != spec.SandboxID {
			return ops.Newf(ops.CategoryPolicy, "volume %s is not owned by sandbox %s", n, spec.SandboxID)
		}
		if _, done := v.Files[".smith-initialized"]; !done {
			v.Files[".smith-initialized"] = ""
		}
	}
	return nil
}

var allowedServiceCaps = map[string]bool{"SETUID": true, "SETGID": true, "SYS_CHROOT": true, "CHOWN": true, "KILL": true, "AUDIT_WRITE": true}

// Provision implements backend.Backend with the same policy checks a real
// backend must perform.
func (b *Backend) Provision(ctx context.Context, spec backend.SandboxSpec) (backend.RuntimeRef, error) {
	if err := b.record("Provision", spec.SandboxID, spec.RunID); err != nil {
		return backend.RuntimeRef{}, err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if _, ok := b.images[spec.Image]; !ok {
		return backend.RuntimeRef{}, ops.Newf(ops.CategoryNotFound, "image %q is not present locally", spec.Image)
	}
	if spec.Profile == backend.ProfileHeadless && len(spec.ServiceCapabilities) > 0 {
		return backend.RuntimeRef{}, ops.New(ops.CategoryPolicy, "headless runtimes keep no capabilities")
	}
	for _, c := range spec.ServiceCapabilities {
		if !allowedServiceCaps[c] {
			return backend.RuntimeRef{}, ops.Newf(ops.CategoryPolicy, "capability %s is not in the service allowlist", c)
		}
	}
	for _, m := range spec.Mounts {
		if !strings.HasPrefix(m.HostPath, "/var/lib/smith/") && !strings.Contains(m.HostPath, "/smith/") {
			return backend.RuntimeRef{}, ops.Newf(ops.CategoryPolicy, "host path %s is outside the daemon state directory", m.HostPath)
		}
	}
	for _, v := range spec.Volumes {
		if _, ok := b.volumes[v.Name]; !ok {
			return backend.RuntimeRef{}, ops.Newf(ops.CategoryPrecondition, "volume %s does not exist", v.Name)
		}
	}
	b.seq++
	id := fmt.Sprintf("fake-rt-%04d", b.seq)
	labels := map[string]string{}
	for k, v := range spec.Labels {
		labels[k] = v
	}
	ref := backend.RuntimeRef{ID: id, SandboxID: spec.SandboxID, RunID: spec.RunID}
	b.runtimes[id] = &Runtime{Ref: ref, Spec: spec, Status: backend.RuntimeStatus{State: backend.RuntimeCreated, Labels: labels}}
	return ref, nil
}

func (b *Backend) runtime(ref backend.RuntimeRef) (*Runtime, error) {
	rt, ok := b.runtimes[ref.ID]
	if !ok {
		return nil, ops.Newf(ops.CategoryNotFound, "runtime %s does not exist", ref.ID)
	}
	return rt, nil
}

// Start implements backend.Backend.
func (b *Backend) Start(ctx context.Context, ref backend.RuntimeRef) error {
	if err := b.record("Start", ref.ID); err != nil {
		return err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	rt, err := b.runtime(ref)
	if err != nil {
		return err
	}
	rt.Status.State = backend.RuntimeRunning
	rt.Status.PID = 1000 + b.seq
	rt.Status.StartedAt = b.clock()
	return nil
}

// Executor implements backend.Backend.
func (b *Backend) Executor(ref backend.RuntimeRef) backend.Executor {
	return &Executor{b: b, ref: ref}
}

// Inspect implements backend.Backend. A missing runtime is reported as
// RuntimeMissing without an error, like a 404 from the daemon.
func (b *Backend) Inspect(ctx context.Context, ref backend.RuntimeRef) (backend.RuntimeStatus, error) {
	if err := b.record("Inspect", ref.ID); err != nil {
		return backend.RuntimeStatus{}, err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	rt, ok := b.runtimes[ref.ID]
	if !ok {
		return backend.RuntimeStatus{State: backend.RuntimeMissing}, nil
	}
	return rt.Status, nil
}

// Stop implements backend.Backend.
func (b *Backend) Stop(ctx context.Context, ref backend.RuntimeRef, mode backend.StopMode) error {
	if err := b.record("Stop", ref.ID, mode.Force); err != nil {
		return err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	rt, err := b.runtime(ref)
	if err != nil {
		return err
	}
	if rt.Status.State == backend.RuntimePaused {
		return ops.New(ops.CategoryConflict, "runtime is paused; unpause before stopping")
	}
	rt.Status.State = backend.RuntimeExited
	rt.Status.FinishedAt = b.clock()
	if mode.Force {
		rt.Status.ExitCode = 137
	}
	return nil
}

// DestroyRuntime implements backend.Backend; volumes are never touched.
func (b *Backend) DestroyRuntime(ctx context.Context, ref backend.RuntimeRef) error {
	if err := b.record("DestroyRuntime", ref.ID); err != nil {
		return err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if _, err := b.runtime(ref); err != nil {
		return err
	}
	delete(b.runtimes, ref.ID)
	return nil
}

// DestroyVolumes implements backend.Backend and refuses volumes of other
// sandboxes.
func (b *Backend) DestroyVolumes(ctx context.Context, sandboxID string, names []string) error {
	if err := b.record("DestroyVolumes", sandboxID, names); err != nil {
		return err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, n := range names {
		v, ok := b.volumes[n]
		if !ok {
			continue
		}
		if v.Labels["smith.session"] != sandboxID {
			return ops.Newf(ops.CategoryPolicy, "volume %s is not owned by sandbox %s", n, sandboxID)
		}
	}
	for _, rt := range b.runtimes {
		for _, v := range rt.Spec.Volumes {
			for _, n := range names {
				if v.Name == n {
					return ops.Newf(ops.CategoryConflict, "volume %s is still attached to runtime %s", n, rt.Ref.ID)
				}
			}
		}
	}
	for _, n := range names {
		delete(b.volumes, n)
	}
	return nil
}

// ListRuntimes implements backend.Backend.
func (b *Backend) ListRuntimes(ctx context.Context) ([]backend.RuntimeRef, error) {
	if err := b.record("ListRuntimes"); err != nil {
		return nil, err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make([]backend.RuntimeRef, 0, len(b.runtimes))
	for _, rt := range b.runtimes {
		out = append(out, rt.Ref)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

// Pause implements backend.Pauser.
func (b *Backend) Pause(ctx context.Context, ref backend.RuntimeRef) error {
	if err := b.record("Pause", ref.ID); err != nil {
		return err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.Pausable {
		return ops.New(ops.CategoryUnsupported, "pause is not supported by this backend")
	}
	rt, err := b.runtime(ref)
	if err != nil {
		return err
	}
	if rt.Status.State != backend.RuntimeRunning {
		return ops.New(ops.CategoryConflict, "only a running runtime can be paused")
	}
	rt.Status.State = backend.RuntimePaused
	return nil
}

// Unpause implements backend.Pauser.
func (b *Backend) Unpause(ctx context.Context, ref backend.RuntimeRef) error {
	if err := b.record("Unpause", ref.ID); err != nil {
		return err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	rt, err := b.runtime(ref)
	if err != nil {
		return err
	}
	if rt.Status.State != backend.RuntimePaused {
		return ops.New(ops.CategoryConflict, "runtime is not paused")
	}
	rt.Status.State = backend.RuntimeRunning
	return nil
}

// Executor runs registered handlers inside a simulated runtime.
type Executor struct {
	b   *Backend
	ref backend.RuntimeRef
}

// Exec implements backend.Executor.
func (e *Executor) Exec(ctx context.Context, cmd backend.Command) (backend.ExecResult, error) {
	if err := e.b.record("Exec", e.ref.ID, cmd.Argv); err != nil {
		return backend.ExecResult{}, err
	}
	if len(cmd.Argv) == 0 {
		return backend.ExecResult{}, ops.New(ops.CategoryInvalidInput, "empty argv")
	}
	e.b.mu.Lock()
	rt, ok := e.b.runtimes[e.ref.ID]
	h, hasHandler := e.b.handlers[cmd.Argv[0]]
	var state backend.RuntimeState
	if ok {
		state = rt.Status.State
	}
	e.b.mu.Unlock()
	if !ok {
		return backend.ExecResult{}, ops.Newf(ops.CategoryNotFound, "runtime %s does not exist", e.ref.ID)
	}
	if state != backend.RuntimeRunning {
		return backend.ExecResult{}, ops.Newf(ops.CategoryConflict, "runtime %s is %s, not running", e.ref.ID, state)
	}
	if !hasHandler {
		return backend.ExecResult{ExitCode: 127, Stderr: []byte("no such file: " + cmd.Argv[0])}, nil
	}
	return h(ctx, rt, cmd)
}

// Stream implements backend.Executor; the fake has no byte streams.
func (e *Executor) Stream(ctx context.Context, cmd backend.Command) (backend.Stream, error) {
	if err := e.b.record("Stream", e.ref.ID, cmd.Argv); err != nil {
		return nil, err
	}
	return nil, ops.New(ops.CategoryUnsupported, "fake backend does not stream")
}

var (
	_ backend.Backend  = (*Backend)(nil)
	_ backend.Pauser   = (*Backend)(nil)
	_ backend.Executor = (*Executor)(nil)
)

// ReadVolumeFiles implements backend.VolumeFileAccess over the in-memory
// volume contents, so that offline configuration reads can be exercised
// without a container runtime.
func (b *Backend) ReadVolumeFiles(ctx context.Context, spec backend.SandboxSpec, req backend.VolumeFileRequest) (map[string][]byte, error) {
	if err := b.record("ReadVolumeFiles", spec.SandboxID); err != nil {
		return nil, err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	vol, err := b.volumeFor(spec, req.Root)
	if err != nil {
		return nil, err
	}
	out := map[string][]byte{}
	for _, rel := range req.Paths {
		if v, ok := vol.Files[req.Root+"/"+rel]; ok {
			if v == symlinkMarker {
				return nil, ops.Newf(ops.CategoryBackend, "configuration helper refused symlinked file %s", rel)
			}
			out[rel] = []byte(v)
		}
	}
	return out, nil
}

// WriteVolumeFiles implements backend.VolumeFileAccess.
func (b *Backend) WriteVolumeFiles(ctx context.Context, spec backend.SandboxSpec, req backend.VolumeWriteRequest) error {
	if err := b.record("WriteVolumeFiles", spec.SandboxID); err != nil {
		return err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	vol, err := b.volumeFor(spec, req.Root)
	if err != nil {
		return err
	}
	for rel, content := range req.Files {
		key := req.Root + "/" + rel
		if vol.Files[key] == symlinkMarker {
			return ops.Newf(ops.CategoryBackend, "configuration helper refused symlinked file %s", rel)
		}
		vol.Files[key] = string(content)
	}
	for _, rel := range req.Remove {
		delete(vol.Files, req.Root+"/"+rel)
	}
	return nil
}

// symlinkMarker marks a path a test planted as a symbolic link.
const symlinkMarker = "\x00symlink\x00"

// PlantSymlink marks a path inside a volume as a symbolic link so that the
// offline helper refuses to read or replace it.
func (b *Backend) PlantSymlink(volume, path string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if v, ok := b.volumes[volume]; ok {
		v.Files[path] = symlinkMarker
	}
}

// volumeFor picks the volume whose mount path contains root.
func (b *Backend) volumeFor(spec backend.SandboxSpec, root string) (*Volume, error) {
	best := ""
	var vol *Volume
	for _, v := range spec.Volumes {
		if (root == v.MountPath || strings.HasPrefix(root, v.MountPath+"/")) && len(v.MountPath) > len(best) {
			if existing, ok := b.volumes[v.Name]; ok {
				best, vol = v.MountPath, existing
			}
		}
	}
	if vol == nil {
		return nil, ops.Newf(ops.CategoryPrecondition, "no volume of sandbox %s covers %s", spec.SandboxID, root)
	}
	if vol.Files == nil {
		vol.Files = map[string]string{}
	}
	return vol, nil
}

var _ backend.VolumeFileAccess = (*Backend)(nil)

// ListVolumes implements backend.ResourceLister.
func (b *Backend) ListVolumes(ctx context.Context) ([]backend.VolumeRef, error) {
	if err := b.record("ListVolumes", ""); err != nil {
		return nil, err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make([]backend.VolumeRef, 0, len(b.volumes))
	for _, v := range b.volumes {
		out = append(out, backend.VolumeRef{Name: v.Name, SandboxID: v.Labels["smith.session"], Role: v.Labels["smith.role"]})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// RuntimeLogs implements backend.RuntimeLogReader from the recorded output.
func (b *Backend) RuntimeLogs(ctx context.Context, ref backend.RuntimeRef, limit int64) ([]byte, []byte, error) {
	if err := b.record("RuntimeLogs", ref.SandboxID); err != nil {
		return nil, nil, err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	rt, ok := b.runtimes[ref.ID]
	if !ok {
		return nil, nil, ops.Newf(ops.CategoryNotFound, "runtime %s not found", ref.ID)
	}
	out, _ := rt.State.Get("logs:stdout").(string)
	errOut, _ := rt.State.Get("logs:stderr").(string)
	if limit > 0 && int64(len(out)) > limit {
		out = out[int64(len(out))-limit:]
	}
	return []byte(out), []byte(errOut), nil
}

var (
	_ backend.ResourceLister   = (*Backend)(nil)
	_ backend.RuntimeLogReader = (*Backend)(nil)
)

// ArchiveVolume implements backend.VolumeArchiver over the in-memory volume
// contents, so export and import can be exercised without a runtime.
func (b *Backend) ArchiveVolume(ctx context.Context, spec backend.SandboxSpec, mountPath string) (io.ReadCloser, error) {
	if err := b.record("ArchiveVolume", spec.SandboxID); err != nil {
		return nil, err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	vol, err := b.volumeFor(spec, mountPath)
	if err != nil {
		return nil, err
	}
	base := path.Base(mountPath)
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	names := make([]string, 0, len(vol.Files))
	for k := range vol.Files {
		names = append(names, k)
	}
	sort.Strings(names)
	for _, full := range names {
		if !strings.HasPrefix(full, mountPath+"/") {
			continue
		}
		content := vol.Files[full]
		hdr := &tar.Header{Name: base + "/" + strings.TrimPrefix(full, mountPath+"/"), Mode: 0o600, Size: int64(len(content)), Typeflag: tar.TypeReg}
		if content == symlinkMarker {
			hdr.Typeflag, hdr.Size, hdr.Linkname = tar.TypeSymlink, 0, "/etc/hostname"
			content = ""
		}
		if err := tw.WriteHeader(hdr); err != nil {
			return nil, err
		}
		if _, err := tw.Write([]byte(content)); err != nil {
			return nil, err
		}
	}
	if err := tw.Close(); err != nil {
		return nil, err
	}
	return io.NopCloser(bytes.NewReader(buf.Bytes())), nil
}

// RestoreVolume implements backend.VolumeArchiver.
func (b *Backend) RestoreVolume(ctx context.Context, spec backend.SandboxSpec, mountPath string, archive io.Reader) error {
	if err := b.record("RestoreVolume", spec.SandboxID); err != nil {
		return err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	vol, err := b.volumeFor(spec, mountPath)
	if err != nil {
		return err
	}
	base := path.Base(mountPath)
	tr := tar.NewReader(archive)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		if hdr.Typeflag != tar.TypeReg {
			continue
		}
		data, err := io.ReadAll(tr)
		if err != nil {
			return err
		}
		rel := strings.TrimPrefix(strings.TrimPrefix(hdr.Name, base), "/")
		if rel == "" {
			continue
		}
		vol.Files[mountPath+"/"+rel] = string(data)
	}
}

var _ backend.VolumeArchiver = (*Backend)(nil)

// RuntimeStats implements backend.RuntimeStatsReader from recorded values.
func (b *Backend) RuntimeStats(ctx context.Context, ref backend.RuntimeRef) (backend.RuntimeStats, error) {
	if err := b.record("RuntimeStats", ref.SandboxID); err != nil {
		return backend.RuntimeStats{}, err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	rt, ok := b.runtimes[ref.ID]
	if !ok {
		return backend.RuntimeStats{}, ops.Newf(ops.CategoryNotFound, "runtime %s not found", ref.ID)
	}
	if s, ok := rt.State.Get("stats").(backend.RuntimeStats); ok {
		return s, nil
	}
	return backend.RuntimeStats{}, nil
}

var _ backend.RuntimeStatsReader = (*Backend)(nil)

// LoadImage implements backend.ImageLoader for archives in the `docker save`
// layout: manifest.json names the tags, and the digest is derived from the
// archive bytes so two different archives never resolve alike.
func (b *Backend) LoadImage(ctx context.Context, archive io.Reader, progress func(string)) ([]string, error) {
	if err := b.record("LoadImage"); err != nil {
		return nil, err
	}
	if progress != nil {
		progress("Loading layer")
	}
	data, err := io.ReadAll(archive)
	if err != nil {
		return nil, ops.Wrap(ops.CategoryInvalidInput, err, "image archive cannot be read")
	}
	tr := tar.NewReader(bytes.NewReader(data))
	var tags []string
	found := false
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, ops.Wrap(ops.CategoryInvalidInput, err, "image archive is not a tar stream")
		}
		if hdr.Name != "manifest.json" {
			continue
		}
		found = true
		var entries []struct {
			RepoTags []string `json:"RepoTags"`
		}
		if err := json.NewDecoder(io.LimitReader(tr, 1<<20)).Decode(&entries); err != nil {
			return nil, ops.Wrap(ops.CategoryInvalidInput, err, "manifest.json does not parse")
		}
		for _, e := range entries {
			tags = append(tags, e.RepoTags...)
		}
	}
	if !found {
		return nil, ops.New(ops.CategoryInvalidInput, "image archive carries no manifest.json; it is not a docker save archive")
	}
	sum := sha256.Sum256(data)
	digest := "sha256:" + hex.EncodeToString(sum[:])
	if len(tags) == 0 {
		b.AddImage(digest, digest)
		return []string{digest}, nil
	}
	for _, t := range tags {
		b.AddImage(t, digest)
	}
	return tags, nil
}
