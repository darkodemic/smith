package qemu

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/darkodemic/smith/internal/backend"
	"github.com/darkodemic/smith/internal/imagerefresh"
	internalimages "github.com/darkodemic/smith/internal/images"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/toolsgen"
	"github.com/darkodemic/smith/internal/vmimage"
)

func TestVMLabelsAndHousekeeping(t *testing.T) {
	ctx := context.Background()
	b, rec, state := testBackend(t)
	// Two tools generations: the first is current when the run is
	// provisioned, so the run shares it; the second becomes current after.
	src := t.TempDir()
	tool := func(v string) *imagerefresh.Release {
		p := filepath.Join(src, "herdr-"+v)
		_ = os.WriteFile(p, []byte(v), 0o700)
		return &imagerefresh.Release{Component: imagerefresh.Herdr, Version: v, Binary: p, BinarySHA256: "sha-" + v}
	}
	first, err := toolsgen.Build(filepath.Join(state, "tools"), map[string]*imagerefresh.Release{imagerefresh.Herdr: tool("1")}, time.Date(2026, 11, 8, 1, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	spec := testSpec(state)
	created, err := b.EnsureVolumesDetailed(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	if err := b.InitVolumes(ctx, spec, created); err != nil {
		t.Fatal(err)
	}
	ref, err := b.Provision(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	second, err := toolsgen.Build(filepath.Join(state, "tools"), map[string]*imagerefresh.Release{imagerefresh.Herdr: tool("2")}, time.Date(2026, 11, 8, 2, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	// Labels of the runtime status describe the guest. The recorder never
	// changes a unit's state by itself; the test marks the QEMU unit
	// active, as systemd would after systemd-run.
	if err := b.Start(ctx, ref); err != nil {
		t.Fatal(err)
	}
	qemuUnit := unitName(sandboxID, "run-0001", "")
	rec.unit[qemuUnit] = unitState{Loaded: true, Active: "active", Sub: "running"}
	st, err := b.Inspect(ctx, ref)
	if err != nil {
		t.Fatal(err)
	}
	if st.Labels["smith.vm.memory-mib"] != "2048" || st.Labels["smith.vm.cpus"] != "2" || st.Labels["smith.vm.tools-generation"] != first.Generation || st.Labels["smith.vm.docker-disk-bytes"] == "" || st.Labels["smith.vm.image"] == "" {
		t.Fatalf("labels = %v", st.Labels)
	}
	// Housekeeping sees the image and the generation the run uses.
	images, err := b.GuestImages(ctx)
	if err != nil || len(images) != 1 || !images[0].InUse || images[0].Tag != "smith-runtime-vm:test" {
		t.Fatalf("guest images = %+v, %v", images, err)
	}
	if err := b.RemoveGuestImage(ctx, images[0].Digest); ops.CategoryOf(err) != ops.CategoryConflict {
		t.Fatalf("an image a run uses must stay: %v", err)
	}
	gens, err := b.ToolsGenerations(ctx)
	if err != nil || len(gens) != 2 || gens[0].Name != second.Generation || !gens[0].Current || gens[0].InUse || gens[1].Name != first.Generation || !gens[1].InUse || gens[1].Current {
		t.Fatalf("generations = %+v, %v", gens, err)
	}
	if err := b.RemoveToolsGeneration(ctx, first.Generation); ops.CategoryOf(err) != ops.CategoryConflict {
		t.Fatalf("a shared generation must stay: %v", err)
	}
	if err := b.RemoveToolsGeneration(ctx, second.Generation); ops.CategoryOf(err) != ops.CategoryConflict {
		t.Fatalf("the current generation must stay: %v", err)
	}
	if err := b.RemoveToolsGeneration(ctx, "../etc"); ops.CategoryOf(err) != ops.CategoryInvalidInput {
		t.Fatalf("a path is refused: %v", err)
	}
	disks, err := b.DockerDisks(ctx)
	if err != nil || len(disks) != 1 || disks[0].SandboxID != sandboxID || !disks[0].Running {
		t.Fatalf("disks = %+v, %v", disks, err)
	}
	if err := b.CompactDockerDisk(ctx, sandboxID); ops.CategoryOf(err) != ops.CategoryConflict {
		t.Fatalf("a running guest's disk is not compacted: %v", err)
	}
	// After the guest stops the disk compacts through qemu-img and the
	// generation and image are still pinned by the recorded run until the
	// runtime is destroyed.
	if err := b.Stop(ctx, ref, backend.StopMode{Force: true}); err != nil {
		t.Fatal(err)
	}
	rec.unit[qemuUnit] = unitState{Loaded: true, Active: "inactive", Sub: "dead"}
	// The fake qemu-img writes the converted disk it was asked for.
	converts := 0
	b.execFn = func(ctx context.Context, name string, args ...string) (string, error) {
		if filepath.Base(name) == "qemu-img" && len(args) > 0 && args[0] == "convert" {
			converts++
			_ = os.WriteFile(args[len(args)-1], []byte("compact"), 0o600)
		}
		return rec.exec(ctx, name, args...)
	}
	if err := b.CompactDockerDisk(ctx, sandboxID); err != nil {
		t.Fatal(err)
	}
	if converts != 1 {
		t.Fatalf("qemu-img convert calls = %d", converts)
	}
	if data, _ := os.ReadFile(filepath.Join(state, "sandboxes", sandboxID, "vm", dockerDiskFile)); string(data) != "compact" {
		t.Fatal("the converted disk replaces the old one")
	}
	if err := b.DestroyRuntime(ctx, ref); err != nil {
		t.Fatal(err)
	}
	if err := b.RemoveToolsGeneration(ctx, first.Generation); err != nil {
		t.Fatalf("an unshared, non-current generation goes: %v", err)
	}
	if images, _ := b.GuestImages(ctx); images[0].InUse {
		t.Fatal("no run left, the image is free")
	}
}

// Every image build of one host is imported under the same tag; only the
// newest one is what the tag resolves to, the earlier ones are shadowed.
func TestGuestImagesMarkAnEarlierBuildOfATagAsShadowed(t *testing.T) {
	b, _, state := testBackend(t)
	ctx := context.Background()
	storeDir := filepath.Join(state, "images", "vm")
	put := func(rootfs, tag string, built time.Time) string {
		t.Helper()
		sum := sha256.Sum256([]byte(rootfs))
		m := vmimage.Manifest{SchemaVersion: vmimage.SchemaVersion, Recipe: internalimages.RecipeVM, Tag: tag, Digest: "sha256:" + hex.EncodeToString(sum[:]),
			Size: int64(len(rootfs)), BuiltAt: built, BaseSerial: "20261016", Components: map[string]string{}, Inputs: internalimages.Inputs{Digest: "sha256:" + strings.Repeat("a", 64), Parts: map[string]string{}}}
		dir := filepath.Join(storeDir, m.DigestHex())
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, vmimage.RootfsName), []byte(rootfs), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := m.Write(dir); err != nil {
			t.Fatal(err)
		}
		return m.Digest
	}
	// testBackend stored the newest build of smith-runtime-vm:test.
	older := put("older", "smith-runtime-vm:test", time.Now().Add(-2*time.Hour))
	oldest := put("oldest", "smith-runtime-vm:test", time.Now().Add(-3*time.Hour))
	other := put("other", "smith-runtime-vm:other", time.Now().Add(-4*time.Hour))
	images, err := b.GuestImages(ctx)
	if err != nil || len(images) != 4 {
		t.Fatalf("guest images = %+v, %v", images, err)
	}
	shadowed := map[string]bool{}
	for _, im := range images {
		shadowed[im.Digest] = im.Shadowed
	}
	if images[0].Shadowed || images[0].Tag != "smith-runtime-vm:test" {
		t.Fatalf("the newest build is what its tag names: %+v", images[0])
	}
	if !shadowed[older] || !shadowed[oldest] {
		t.Fatalf("earlier builds of the same tag are shadowed: %+v", images)
	}
	if shadowed[other] {
		t.Fatalf("the only build of another tag is not shadowed: %+v", images)
	}
	// The tag still resolves to the newest build.
	im, err := b.images.Resolve(ctx, "smith-runtime-vm:test")
	if err != nil || im.Manifest.Digest != images[0].Digest {
		t.Fatalf("resolve = %+v, %v", im.Manifest, err)
	}
}
