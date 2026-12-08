package sandbox

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/darkodemic/smith/internal/backend"
	"github.com/darkodemic/smith/internal/backend/fake"
)

// fakeVM is a VM member of the backend Set with canned housekeeping.
type fakeVM struct {
	*fake.Backend
	images  []backend.GuestImage
	gens    []backend.ToolsGeneration
	disks   []backend.DockerDisk
	removed []string
}

func (f *fakeVM) GuestImages(context.Context) ([]backend.GuestImage, error) { return f.images, nil }
func (f *fakeVM) RemoveGuestImage(_ context.Context, digest string) error {
	f.removed = append(f.removed, "image:"+digest)
	return nil
}
func (f *fakeVM) ToolsGenerations(context.Context) ([]backend.ToolsGeneration, error) {
	return f.gens, nil
}
func (f *fakeVM) RemoveToolsGeneration(_ context.Context, name string) error {
	f.removed = append(f.removed, "gen:"+name)
	return nil
}
func (f *fakeVM) DockerDisks(context.Context) ([]backend.DockerDisk, error) { return f.disks, nil }
func (f *fakeVM) CompactDockerDisk(_ context.Context, id string) error {
	if id == "broken" {
		return errors.New("qemu-img failed")
	}
	f.removed = append(f.removed, "disk:"+id)
	return nil
}

func TestGCListsTheVMBackendsStores(t *testing.T) {
	h := newHarness(t)
	h.cfg.Backends.QEMU.Enabled = true
	// The configuration names the container image; the guest image kept
	// for it is the one derived from it.
	h.cfg.SandboxDefaults.Image = "smith-runtime:ubuntu-26.04-v1"
	vm := &fakeVM{Backend: fake.New(),
		images: []backend.GuestImage{
			{Digest: "sha256:aaaa", Tag: "smith-runtime-vm:ubuntu-26.04-v1", Size: 1 << 30},
			{Digest: "sha256:bbbb", Tag: "smith-runtime-vm:old", Size: 1 << 30, InUse: true},
			{Digest: "sha256:cccc", Tag: "smith-runtime-vm:older", Size: 1 << 30},
			// Earlier builds under the configured tag: the tag names
			// sha256:aaaa, so these go unless a run still uses one.
			{Digest: "sha256:dddd", Tag: "smith-runtime-vm:ubuntu-26.04-v1", Size: 1 << 30, Shadowed: true},
			{Digest: "sha256:eeee", Tag: "smith-runtime-vm:ubuntu-26.04-v1", Size: 1 << 30, Shadowed: true, InUse: true},
		},
		gens:  []backend.ToolsGeneration{{Name: "g5", Current: true}, {Name: "g4"}, {Name: "g3", InUse: true}, {Name: "g2"}, {Name: "g1"}},
		disks: []backend.DockerDisk{{SandboxID: "running", Path: "/s/running/vm/docker.qcow2", Running: true}, {SandboxID: "stopped", Path: "/s/stopped/vm/docker.qcow2", Size: 5 << 30}, {SandboxID: "broken", Path: "/s/broken/vm/docker.qcow2"}},
	}
	svc, err := New(Options{Store: h.st, Backend: backend.NewSet(h.be, map[string]backend.Backend{backend.BackendQEMU: vm}), Adapters: h.svc.adapters, Config: h.cfg, Holder: "test-daemon"})
	if err != nil {
		t.Fatal(err)
	}
	report, err := svc.GC(h.ctx, h.oc(), GCOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var items, kept []string
	for _, it := range report.Items {
		items = append(items, it.Kind+":"+it.Name)
	}
	for _, it := range report.Kept {
		kept = append(kept, it.Kind+":"+it.Name)
	}
	want := []string{"guest-image:sha256:cccc", "guest-image:sha256:dddd", "tools-generation:g2", "tools-generation:g1", "docker-disk:/s/stopped/vm/docker.qcow2", "docker-disk:/s/broken/vm/docker.qcow2"}
	if strings.Join(items, ",") != strings.Join(want, ",") {
		t.Fatalf("items = %v, want %v", items, want)
	}
	for _, w := range []string{"guest-image:sha256:aaaa", "guest-image:sha256:bbbb", "guest-image:sha256:eeee", "tools-generation:g4", "docker-disk:/s/running/vm/docker.qcow2"} {
		if !strings.Contains(strings.Join(kept, ","), w) {
			t.Fatalf("kept lacks %s: %v", w, kept)
		}
	}
	applied, err := svc.GC(h.ctx, h.oc(), GCOptions{Apply: true})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(vm.removed, ",") != "image:sha256:cccc,image:sha256:dddd,gen:g2,gen:g1,disk:stopped" {
		t.Fatalf("removed = %v", vm.removed)
	}
	for _, it := range applied.Items {
		switch {
		case it.SandboxID == "broken" && (it.Removed || it.Error == ""):
			t.Fatalf("a failed compaction is reported: %+v", it)
		case it.SandboxID != "broken" && !it.Removed:
			t.Fatalf("not removed: %+v", it)
		}
	}
}
