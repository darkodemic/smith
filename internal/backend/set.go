package backend

import (
	"context"
	"io"
	"sort"

	"github.com/darkodemic/smith/internal/ops"
)

// Set is the backend of a daemon that runs more than one: the container
// backend for the container profiles and the QEMU backend for vm-isolated
// (ADR-0037 D8, plan P5). It routes every call by the backend a sandbox runs
// on, which the profile decides at create time and the sandbox record and
// the runtime reference carry afterwards. Image operations are not routed:
// they belong to the container backend, which Images returns, because the
// VM backend keeps its own image store.
//
// A Set with one member behaves exactly like that member.
type Set struct {
	members map[string]Backend
	// caps holds what the last Probe learned from every member, so that
	// the daemon can report each backend (system.info, doctor) without
	// probing again.
	caps map[string]Capabilities
	// Lookup resolves the backend name of a sandbox for the one call that
	// carries neither a spec nor a reference, DestroyVolumes. When nil, the
	// container backend is assumed.
	Lookup func(ctx context.Context, sandboxID string) (string, error)
}

// NewSet returns a Set with the container backend as the member named
// BackendDocker and the others under their names. A nil other is skipped.
func NewSet(container Backend, others map[string]Backend) *Set {
	s := &Set{members: map[string]Backend{BackendDocker: container}}
	for name, be := range others {
		if be != nil {
			s.members[name] = be
		}
	}
	return s
}

// Images returns the backend that holds the container images, the member
// named BackendDocker.
func (s *Set) Images() Backend { return s.members[BackendDocker] }

// Member returns the backend registered under name.
func (s *Set) Member(name string) (Backend, bool) {
	be, ok := s.members[name]
	return be, ok
}

// Names lists the registered backends in a stable order.
func (s *Set) Names() []string {
	names := make([]string, 0, len(s.members))
	for n := range s.members {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

// ForProfile returns the backend that runs profile.
func (s *Set) ForProfile(profile Profile) (Backend, error) {
	return s.named(profile.Backend())
}

func (s *Set) named(name string) (Backend, error) {
	if name == "" {
		name = BackendDocker
	}
	be, ok := s.members[name]
	if !ok {
		return nil, ops.Newf(ops.CategoryUnsupported, "backend %s is not available on this daemon", name).
			WithRemediation("enable it in the configuration (backends." + name + ") and restart smithd")
	}
	return be, nil
}

func (s *Set) forSpec(spec SandboxSpec) (Backend, error) { return s.ForProfile(spec.Profile) }

func (s *Set) forRef(ref RuntimeRef) (Backend, error) { return s.named(ref.Backend) }

// Probe probes every member and reports the container backend's
// capabilities, which is what the daemon shows as its backend.
func (s *Set) Probe(ctx context.Context) (Capabilities, error) {
	var caps Capabilities
	probed := map[string]Capabilities{}
	for _, name := range s.Names() {
		c, err := s.members[name].Probe(ctx)
		if err != nil {
			return Capabilities{}, err
		}
		probed[name] = c
		if name == BackendDocker {
			caps = c
		}
	}
	s.caps = probed
	return caps, nil
}

// Capabilities returns what the last successful Probe learned from each
// member, by backend name; nil before the first Probe.
func (s *Set) Capabilities() map[string]Capabilities {
	if s.caps == nil {
		return nil
	}
	out := make(map[string]Capabilities, len(s.caps))
	for k, v := range s.caps {
		out[k] = v
	}
	return out
}

// ResolveImage resolves a container image; the VM backend's images are
// resolved through ForProfile by the caller that knows the profile.
func (s *Set) ResolveImage(ctx context.Context, ref string) (string, error) {
	return s.Images().ResolveImage(ctx, ref)
}

func (s *Set) EnsureVolumes(ctx context.Context, spec SandboxSpec) error {
	be, err := s.forSpec(spec)
	if err != nil {
		return err
	}
	return be.EnsureVolumes(ctx, spec)
}

func (s *Set) Provision(ctx context.Context, spec SandboxSpec) (RuntimeRef, error) {
	be, err := s.forSpec(spec)
	if err != nil {
		return RuntimeRef{}, err
	}
	ref, err := be.Provision(ctx, spec)
	if err != nil {
		return RuntimeRef{}, err
	}
	ref.Backend = spec.Profile.Backend()
	return ref, nil
}

func (s *Set) Start(ctx context.Context, ref RuntimeRef) error {
	be, err := s.forRef(ref)
	if err != nil {
		return err
	}
	return be.Start(ctx, ref)
}

// Executor returns the executor of the runtime's backend; for an unknown
// backend it returns one whose every call fails, because the signature has
// no error to report.
func (s *Set) Executor(ref RuntimeRef) Executor {
	be, err := s.forRef(ref)
	if err != nil {
		return failingExecutor{err: err}
	}
	return be.Executor(ref)
}

func (s *Set) Inspect(ctx context.Context, ref RuntimeRef) (RuntimeStatus, error) {
	be, err := s.forRef(ref)
	if err != nil {
		return RuntimeStatus{}, err
	}
	return be.Inspect(ctx, ref)
}

func (s *Set) Stop(ctx context.Context, ref RuntimeRef, mode StopMode) error {
	be, err := s.forRef(ref)
	if err != nil {
		return err
	}
	return be.Stop(ctx, ref, mode)
}

func (s *Set) DestroyRuntime(ctx context.Context, ref RuntimeRef) error {
	be, err := s.forRef(ref)
	if err != nil {
		return err
	}
	return be.DestroyRuntime(ctx, ref)
}

func (s *Set) DestroyVolumes(ctx context.Context, sandboxID string, names []string) error {
	name := BackendDocker
	if s.Lookup != nil {
		n, err := s.Lookup(ctx, sandboxID)
		if err != nil {
			return err
		}
		name = n
	}
	be, err := s.named(name)
	if err != nil {
		return err
	}
	return be.DestroyVolumes(ctx, sandboxID, names)
}

// ListRuntimes lists the runtimes of every member, each reference tagged
// with its backend so that later calls route back to it.
func (s *Set) ListRuntimes(ctx context.Context) ([]RuntimeRef, error) {
	var all []RuntimeRef
	for _, name := range s.Names() {
		refs, err := s.members[name].ListRuntimes(ctx)
		if err != nil {
			return nil, err
		}
		for _, r := range refs {
			r.Backend = name
			all = append(all, r)
		}
	}
	return all, nil
}

// Pause implements Pauser by routing; a member without the capability is an
// unsupported operation, as the service already reports it.
func (s *Set) Pause(ctx context.Context, ref RuntimeRef) error {
	be, err := s.forRef(ref)
	if err != nil {
		return err
	}
	p, ok := be.(Pauser)
	if !ok {
		return unsupported(ref.Backend, "pause runtimes")
	}
	return p.Pause(ctx, ref)
}

func (s *Set) Unpause(ctx context.Context, ref RuntimeRef) error {
	be, err := s.forRef(ref)
	if err != nil {
		return err
	}
	p, ok := be.(Pauser)
	if !ok {
		return unsupported(ref.Backend, "unpause runtimes")
	}
	return p.Unpause(ctx, ref)
}

func (s *Set) RuntimeStats(ctx context.Context, ref RuntimeRef) (RuntimeStats, error) {
	be, err := s.forRef(ref)
	if err != nil {
		return RuntimeStats{}, err
	}
	r, ok := be.(RuntimeStatsReader)
	if !ok {
		return RuntimeStats{}, unsupported(ref.Backend, "report runtime statistics")
	}
	return r.RuntimeStats(ctx, ref)
}

func (s *Set) RuntimeLogs(ctx context.Context, ref RuntimeRef, limit int64) ([]byte, []byte, error) {
	be, err := s.forRef(ref)
	if err != nil {
		return nil, nil, err
	}
	r, ok := be.(RuntimeLogReader)
	if !ok {
		return nil, nil, unsupported(ref.Backend, "expose runtime logs")
	}
	return r.RuntimeLogs(ctx, ref, limit)
}

func (s *Set) ReadVolumeFiles(ctx context.Context, spec SandboxSpec, req VolumeFileRequest) (map[string][]byte, error) {
	be, err := s.forSpec(spec)
	if err != nil {
		return nil, err
	}
	a, ok := be.(VolumeFileAccess)
	if !ok {
		return nil, unsupported(spec.Profile.Backend(), "read volume files")
	}
	return a.ReadVolumeFiles(ctx, spec, req)
}

func (s *Set) WriteVolumeFiles(ctx context.Context, spec SandboxSpec, req VolumeWriteRequest) error {
	be, err := s.forSpec(spec)
	if err != nil {
		return err
	}
	a, ok := be.(VolumeFileAccess)
	if !ok {
		return unsupported(spec.Profile.Backend(), "write volume files")
	}
	return a.WriteVolumeFiles(ctx, spec, req)
}

func (s *Set) ArchiveVolume(ctx context.Context, spec SandboxSpec, mountPath string) (io.ReadCloser, error) {
	be, err := s.forSpec(spec)
	if err != nil {
		return nil, err
	}
	a, ok := be.(VolumeArchiver)
	if !ok {
		return nil, unsupported(spec.Profile.Backend(), "archive sandbox volumes")
	}
	return a.ArchiveVolume(ctx, spec, mountPath)
}

func (s *Set) RestoreVolume(ctx context.Context, spec SandboxSpec, mountPath string, archive io.Reader) error {
	be, err := s.forSpec(spec)
	if err != nil {
		return err
	}
	a, ok := be.(VolumeArchiver)
	if !ok {
		return unsupported(spec.Profile.Backend(), "restore sandbox volumes")
	}
	return a.RestoreVolume(ctx, spec, mountPath, archive)
}

// EnsureVolumesDetailed implements VolumeInitializer; a member without it
// gets EnsureVolumes and reports nothing as newly created, which is the
// same fallback the service applied before the Set existed.
func (s *Set) EnsureVolumesDetailed(ctx context.Context, spec SandboxSpec) ([]string, error) {
	be, err := s.forSpec(spec)
	if err != nil {
		return nil, err
	}
	if v, ok := be.(VolumeInitializer); ok {
		return v.EnsureVolumesDetailed(ctx, spec)
	}
	return nil, be.EnsureVolumes(ctx, spec)
}

func (s *Set) InitVolumes(ctx context.Context, spec SandboxSpec, names []string) error {
	be, err := s.forSpec(spec)
	if err != nil {
		return err
	}
	v, ok := be.(VolumeInitializer)
	if !ok {
		return unsupported(spec.Profile.Backend(), "initialize volumes")
	}
	return v.InitVolumes(ctx, spec, names)
}

func unsupported(name, what string) error {
	if name == "" {
		name = BackendDocker
	}
	return ops.Newf(ops.CategoryUnsupported, "backend %s cannot %s", name, what)
}

// failingExecutor stands in for the executor of a backend that is not
// registered; every call returns the routing error.
type failingExecutor struct{ err error }

func (f failingExecutor) Exec(context.Context, Command) (ExecResult, error) {
	return ExecResult{}, f.err
}

func (f failingExecutor) Stream(context.Context, Command) (Stream, error) { return nil, f.err }

// Compile-time checks: a Set offers every runtime-scoped capability, routed.
var (
	_ Backend            = (*Set)(nil)
	_ Pauser             = (*Set)(nil)
	_ RuntimeStatsReader = (*Set)(nil)
	_ RuntimeLogReader   = (*Set)(nil)
	_ VolumeFileAccess   = (*Set)(nil)
	_ VolumeArchiver     = (*Set)(nil)
	_ VolumeInitializer  = (*Set)(nil)
)

// VMHousekeeper returns the VM member's housekeeping capability, when the
// Set has one (ADR-0037 slice 7).
func (s *Set) VMHousekeeper() (VMHousekeeper, bool) {
	member, ok := s.members[BackendQEMU]
	if !ok {
		return nil, false
	}
	h, ok := member.(VMHousekeeper)
	return h, ok
}
