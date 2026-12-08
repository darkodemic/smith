package backend_test

import (
	"context"
	"errors"
	"testing"

	"github.com/darkodemic/smith/internal/backend"
	"github.com/darkodemic/smith/internal/backend/fake"
	"github.com/darkodemic/smith/internal/ops"
)

func twoMembers(t *testing.T) (*backend.Set, *fake.Backend, *fake.Backend) {
	t.Helper()
	docker, qemu := fake.New(), fake.New()
	qemu.Caps.Backend = backend.BackendQEMU
	docker.AddImage("smith-runtime:test", "sha256:docker")
	qemu.AddImage("smith-vm:test", "sha256:qemu")
	return backend.NewSet(docker, map[string]backend.Backend{backend.BackendQEMU: qemu}), docker, qemu
}

func spec(id string, profile backend.Profile, image string) backend.SandboxSpec {
	return backend.SandboxSpec{SandboxID: id, RunID: id + "-run", Name: id, Image: image, Profile: profile, User: "dev", Workspace: "/workspace", Home: "/home/dev"}
}

func TestSetRoutesByProfileAndTagsTheReference(t *testing.T) {
	ctx := context.Background()
	set, docker, qemu := twoMembers(t)
	vm := spec("vm1", backend.ProfileVMIsolated, "smith-vm:test")
	ct := spec("ct1", backend.ProfileInteractive, "smith-runtime:test")
	for _, s := range []backend.SandboxSpec{vm, ct} {
		if err := set.EnsureVolumes(ctx, s); err != nil {
			t.Fatal(err)
		}
	}
	vmRef, err := set.Provision(ctx, vm)
	if err != nil {
		t.Fatal(err)
	}
	ctRef, err := set.Provision(ctx, ct)
	if err != nil {
		t.Fatal(err)
	}
	if vmRef.Backend != backend.BackendQEMU || ctRef.Backend != backend.BackendDocker {
		t.Fatalf("references must carry their backend: vm %q, container %q", vmRef.Backend, ctRef.Backend)
	}
	if err := set.Start(ctx, vmRef); err != nil {
		t.Fatal(err)
	}
	// The VM runtime lives on the QEMU member only.
	if st, err := qemu.Inspect(ctx, vmRef); err != nil || st.State != backend.RuntimeRunning {
		t.Fatalf("qemu member: %+v, %v", st, err)
	}
	// Each member holds only its own runtime; runtime IDs are a per-backend
	// namespace (both fakes number from one), which is why the reference
	// carries the backend name.
	for _, m := range []struct {
		name string
		be   *fake.Backend
		want string
	}{{"docker", docker, "ct1"}, {"qemu", qemu, "vm1"}} {
		refs, err := m.be.ListRuntimes(ctx)
		if err != nil || len(refs) != 1 || refs[0].SandboxID != m.want {
			t.Fatalf("%s member runtimes = %+v, %v; want only %s", m.name, refs, err, m.want)
		}
	}
	refs, err := set.ListRuntimes(ctx)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, r := range refs {
		got[r.SandboxID] = r.Backend
	}
	if got["vm1"] != backend.BackendQEMU || got["ct1"] != backend.BackendDocker || len(got) != 2 {
		t.Fatalf("ListRuntimes must tag every member's runtimes: %v", got)
	}
	// A reference without a backend name is a container reference.
	if _, err := set.Inspect(ctx, backend.RuntimeRef{ID: ctRef.ID, SandboxID: ctRef.SandboxID, RunID: ctRef.RunID}); err != nil {
		t.Fatalf("an untagged reference must route to the container backend: %v", err)
	}
	if set.Images() != docker {
		t.Fatal("Images must be the container member")
	}
	if digest, err := set.ResolveImage(ctx, "smith-runtime:test"); err != nil || digest != "sha256:docker" {
		t.Fatalf("ResolveImage goes to the container backend: %q, %v", digest, err)
	}
	vmImages, err := set.ForProfile(backend.ProfileVMIsolated)
	if err != nil {
		t.Fatal(err)
	}
	if digest, err := vmImages.ResolveImage(ctx, "smith-vm:test"); err != nil || digest != "sha256:qemu" {
		t.Fatalf("the VM image resolves through the QEMU member: %q, %v", digest, err)
	}
}

func TestSetRefusesAnUnregisteredBackendWithoutFallingBack(t *testing.T) {
	ctx := context.Background()
	docker := fake.New()
	docker.AddImage("smith-runtime:test", "sha256:docker")
	set := backend.NewSet(docker, nil)
	vm := spec("vm1", backend.ProfileVMIsolated, "smith-runtime:test")
	if err := set.EnsureVolumes(ctx, vm); ops.CategoryOf(err) != ops.CategoryUnsupported {
		t.Fatalf("a VM profile on a daemon without the QEMU backend must be unsupported, got %v", err)
	}
	if _, err := set.Provision(ctx, vm); ops.CategoryOf(err) != ops.CategoryUnsupported {
		t.Fatalf("Provision: %v", err)
	}
	if err := set.Start(ctx, backend.RuntimeRef{ID: "x", Backend: backend.BackendQEMU}); ops.CategoryOf(err) != ops.CategoryUnsupported {
		t.Fatalf("Start: %v", err)
	}
	if _, err := set.Executor(backend.RuntimeRef{ID: "x", Backend: backend.BackendQEMU}).Exec(ctx, backend.Command{Argv: []string{"true"}}); ops.CategoryOf(err) != ops.CategoryUnsupported {
		t.Fatalf("Executor of an unknown backend must fail every call: %v", err)
	}
	if got := len(docker.Calls()); got != 0 {
		t.Fatalf("the container backend must not have been asked anything, got %d calls", got)
	}
}

func TestSetDestroyVolumesAsksTheLookupWhichBackendOwnsThem(t *testing.T) {
	ctx := context.Background()
	set, docker, qemu := twoMembers(t)
	vm := spec("vm1", backend.ProfileVMIsolated, "smith-vm:test")
	if err := set.EnsureVolumes(ctx, vm); err != nil {
		t.Fatal(err)
	}
	asked := ""
	set.Lookup = func(ctx context.Context, sandboxID string) (string, error) {
		asked = sandboxID
		return backend.BackendQEMU, nil
	}
	if err := set.DestroyVolumes(ctx, "vm1", []string{"smith-vm1-workspace"}); err != nil {
		t.Fatal(err)
	}
	if asked != "vm1" {
		t.Fatalf("Lookup was asked for %q", asked)
	}
	if n := countCalls(qemu, "DestroyVolumes"); n != 1 {
		t.Fatalf("qemu DestroyVolumes calls = %d", n)
	}
	if n := countCalls(docker, "DestroyVolumes"); n != 0 {
		t.Fatalf("docker DestroyVolumes calls = %d", n)
	}
	boom := errors.New("registry down")
	set.Lookup = func(context.Context, string) (string, error) { return "", boom }
	if err := set.DestroyVolumes(ctx, "vm1", nil); !errors.Is(err, boom) {
		t.Fatalf("a Lookup failure must surface: %v", err)
	}
}

// noPause is a member without the optional capabilities.
type noPause struct{ backend.Backend }

func TestSetReportsMissingOptionalCapabilitiesAsUnsupported(t *testing.T) {
	ctx := context.Background()
	qemu := fake.New()
	set := backend.NewSet(fake.New(), map[string]backend.Backend{backend.BackendQEMU: noPause{qemu}})
	ref := backend.RuntimeRef{ID: "r", Backend: backend.BackendQEMU}
	if err := set.Pause(ctx, ref); ops.CategoryOf(err) != ops.CategoryUnsupported {
		t.Fatalf("Pause: %v", err)
	}
	if _, err := set.RuntimeStats(ctx, ref); ops.CategoryOf(err) != ops.CategoryUnsupported {
		t.Fatalf("RuntimeStats: %v", err)
	}
	if _, _, err := set.RuntimeLogs(ctx, ref, 10); ops.CategoryOf(err) != ops.CategoryUnsupported {
		t.Fatalf("RuntimeLogs: %v", err)
	}
	vm := spec("vm1", backend.ProfileVMIsolated, "smith-vm:test")
	if _, err := set.ArchiveVolume(ctx, vm, "/workspace"); ops.CategoryOf(err) != ops.CategoryUnsupported {
		t.Fatalf("ArchiveVolume: %v", err)
	}
	// EnsureVolumesDetailed falls back to EnsureVolumes, as the service did.
	if created, err := set.EnsureVolumesDetailed(ctx, vm); err != nil || created != nil {
		t.Fatalf("EnsureVolumesDetailed fallback: %v, %v", created, err)
	}
	if n := countCalls(qemu, "EnsureVolumes"); n != 1 {
		t.Fatalf("EnsureVolumes calls = %d", n)
	}
}

func TestSetProbeReportsTheContainerCapabilitiesAndEveryMemberIsProbed(t *testing.T) {
	ctx := context.Background()
	set, docker, qemu := twoMembers(t)
	caps, err := set.Probe(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if caps.Backend != docker.Caps.Backend {
		t.Fatalf("caps = %+v", caps)
	}
	if countCalls(docker, "Probe") != 1 || countCalls(qemu, "Probe") != 1 {
		t.Fatal("every member must be probed")
	}
	if names := set.Names(); len(names) != 2 || names[0] != backend.BackendDocker || names[1] != backend.BackendQEMU {
		t.Fatalf("Names = %v", names)
	}
}

func countCalls(b *fake.Backend, method string) int {
	n := 0
	for _, c := range b.Calls() {
		if c.Method == method {
			n++
		}
	}
	return n
}

func TestSetRemembersEveryMembersCapabilities(t *testing.T) {
	set, _, _ := twoMembers(t)
	if set.Capabilities() != nil {
		t.Fatal("nothing before the first probe")
	}
	if _, err := set.Probe(context.Background()); err != nil {
		t.Fatal(err)
	}
	caps := set.Capabilities()
	if _, ok := caps[backend.BackendDocker]; !ok {
		t.Fatalf("caps = %v", caps)
	}
	if _, ok := caps[backend.BackendQEMU]; !ok {
		t.Fatalf("caps = %v", caps)
	}
}

func TestGuestImageRefDerivesTheVMImageFromTheContainerImage(t *testing.T) {
	// T2 on the reference host (13 November 2026): sandbox_defaults.image names the
	// container image, and a VM create looked that tag up in the guest
	// store. The guest image is the "vm" recipe's tag: the same name and
	// tag with the -vm suffix.
	for in, want := range map[string]string{
		"smith-runtime:ubuntu-26.04-v1":         "smith-runtime-vm:ubuntu-26.04-v1",
		"smith-runtime-vm:ubuntu-26.04-v1":      "smith-runtime-vm:ubuntu-26.04-v1",
		"smith-runtime":                         "smith-runtime-vm",
		"registry.local:5000/smith-runtime:dev": "registry.local:5000/smith-runtime-vm:dev",
		"sha256:0123456789abcdef":               "",
		"smith-runtime@sha256:0123":             "",
		"":                                      "",
	} {
		if got := backend.GuestImageRef(in); got != want {
			t.Errorf("backend.GuestImageRef(%q) = %q, want %q", in, got, want)
		}
	}
}
