package daemon

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/darkodemic/smith/internal/backend"
	"github.com/darkodemic/smith/internal/backend/fake"
	"github.com/darkodemic/smith/internal/controlapi"
	"github.com/darkodemic/smith/internal/images"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/vmimage"
)

// saveArchive builds a minimal `docker save` layout the fake backend accepts.
func saveArchive(t *testing.T, tags ...string) []byte {
	t.Helper()
	return saveArchiveWithConfig(t, "cfg.json", tags...)
}

// saveArchiveWithConfig is saveArchive with the manifest naming the image's
// configuration as config, which is how the archive carries the image ID
// of Docker's classic image store.
func saveArchiveWithConfig(t *testing.T, config string, tags ...string) []byte {
	t.Helper()
	return saveArchiveWithIndex(t, config, "", tags...)
}

// saveArchiveWithIndex adds the index.json of Docker 25 and later, listing
// manifestDigest for every tag: the image ID of the containerd image store.
func saveArchiveWithIndex(t *testing.T, config, manifestDigest string, tags ...string) []byte {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	manifest := `[{"Config":"` + config + `","RepoTags":["` + strings.Join(tags, `","`) + `"],"Layers":["layer.tar"]}]`
	files := map[string]string{"manifest.json": manifest, "cfg.json": "{}", "layer.tar": strings.Repeat("x", 3000)}
	if manifestDigest != "" {
		var entries []string
		for _, tag := range tags {
			entries = append(entries, `{"mediaType":"application/vnd.oci.image.index.v1+json","digest":"`+manifestDigest+`","size":856,"annotations":{"io.containerd.image.name":"docker.io/library/`+tag+`"}}`)
		}
		files["index.json"] = `{"schemaVersion":2,"manifests":[` + strings.Join(entries, ",") + `]}`
	}
	for name, content := range files {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o600, Size: int64(len(content)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func sum(data []byte) string {
	s := sha256.Sum256(data)
	return hex.EncodeToString(s[:])
}

func TestImageUploadsRoundTrip(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "uploads")
	u := newImageUploads(dir)
	be := fake.New()
	archive := saveArchive(t, "smith-runtime:test")

	id, err := u.begin("operator:uid=1000", int64(len(archive)), sum(archive), be)
	if err != nil {
		t.Fatal(err)
	}
	// Two chunks, strictly sequential.
	half := len(archive) / 2
	got, err := u.chunk("operator:uid=1000", id, 0, archive[:half])
	if err != nil || got != int64(half) {
		t.Fatalf("chunk 1: %v got=%d", err, got)
	}
	// A retried or reordered chunk is refused, not silently appended.
	if _, err := u.chunk("operator:uid=1000", id, 0, archive[:half]); ops.CategoryOf(err) != ops.CategoryConflict {
		t.Fatalf("wrong offset must conflict: %v", err)
	}
	// Another caller cannot touch the upload.
	if _, err := u.chunk("remote_operator:uid=1001", id, int64(half), archive[half:]); ops.CategoryOf(err) != ops.CategoryUnauthorized {
		t.Fatalf("foreign caller must be refused: %v", err)
	}
	// Committing early is a precondition failure and keeps the upload, so
	// the remediation ("send the remaining chunks") actually works.
	if _, err := u.commit(context.Background(), "operator:uid=1000", id, be, nil); ops.CategoryOf(err) != ops.CategoryPrecondition {
		t.Fatalf("incomplete commit: %v", err)
	}
	if _, err := u.chunk("operator:uid=1000", id, int64(half), archive[half:]); err != nil {
		t.Fatalf("the upload must survive an early commit: %v", err)
	}
	res, err := u.commit(context.Background(), "operator:uid=1000", id, be, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Refs) != 1 || res.Refs[0] != "smith-runtime:test" || res.Bytes != int64(len(archive)) || res.SHA256 != sum(archive) {
		t.Fatalf("result = %+v", res)
	}
	if res.Digests["smith-runtime:test"] == "" {
		t.Fatalf("the loaded image must resolve on the backend: %+v", res)
	}
	if d, err := be.ResolveImage(context.Background(), "smith-runtime:test"); err != nil || d != res.Digests["smith-runtime:test"] {
		t.Fatalf("backend resolve = %q %v", d, err)
	}
	// Nothing is left in the spool directory.
	entries, _ := os.ReadDir(dir)
	if len(entries) != 0 {
		t.Fatalf("spool not cleaned: %v", entries)
	}
	if be.CallCount("LoadImage") != 1 {
		t.Fatalf("LoadImage calls = %d", be.CallCount("LoadImage"))
	}
}

func TestImageUploadsRejectBadAnnouncementsAndCorruption(t *testing.T) {
	u := newImageUploads(filepath.Join(t.TempDir(), "uploads"))
	be := fake.New()
	archive := saveArchive(t, "a:b")
	if _, err := u.begin("p", 0, sum(archive), be); ops.CategoryOf(err) != ops.CategoryInvalidInput {
		t.Fatalf("zero size: %v", err)
	}
	if _, err := u.begin("p", maxImageUploadBytes+1, sum(archive), be); ops.CategoryOf(err) != ops.CategoryInvalidInput {
		t.Fatalf("oversize: %v", err)
	}
	if _, err := u.begin("p", 10, "nothex", be); ops.CategoryOf(err) != ops.CategoryInvalidInput {
		t.Fatalf("bad sha: %v", err)
	}
	// Announced checksum differs from the bytes sent: nothing is loaded.
	id, err := u.begin("p", int64(len(archive)), strings.Repeat("0", 64), be)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := u.chunk("p", id, 0, archive); err != nil {
		t.Fatal(err)
	}
	if _, err := u.commit(context.Background(), "p", id, be, nil); ops.CategoryOf(err) != ops.CategoryInvalidInput {
		t.Fatalf("corrupt transfer must be refused: %v", err)
	}
	if be.CallCount("LoadImage") != 0 {
		t.Fatal("a corrupt archive must never reach the backend")
	}
	// More bytes than announced are refused.
	id, _ = u.begin("p", 10, sum(archive), be)
	if _, err := u.chunk("p", id, 0, archive); ops.CategoryOf(err) != ops.CategoryInvalidInput {
		t.Fatalf("oversized chunk: %v", err)
	}
	if err := u.abort("p", id); err != nil {
		t.Fatal(err)
	}
	if err := u.abort("p", id); ops.CategoryOf(err) != ops.CategoryNotFound {
		t.Fatalf("second abort: %v", err)
	}
}

func TestImageUploadsExpireStaleOnes(t *testing.T) {
	u := newImageUploads(filepath.Join(t.TempDir(), "uploads"))
	be := fake.New()
	now := time.Date(2026, 9, 6, 12, 0, 0, 0, time.UTC)
	u.now = func() time.Time { return now }
	id, err := u.begin("p", 100, strings.Repeat("a", 64), be)
	if err != nil {
		t.Fatal(err)
	}
	// A chunk on a stale upload finds it expired, without any other begin.
	now = now.Add(2 * imageUploadMaxAge)
	if _, err := u.chunk("p", id, 0, []byte("x")); ops.CategoryOf(err) != ops.CategoryNotFound {
		t.Fatalf("stale upload must be gone: %v", err)
	}
	u.closeAll()
	entries, _ := os.ReadDir(u.dir)
	if len(entries) != 0 {
		t.Fatalf("closeAll must remove spool files: %v", entries)
	}
}

func TestImageUploadsSweepLeftoversAndRefuseBackendsThatCannotLoad(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "uploads")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	// A spool file from a daemon that died mid upload, and an unrelated file.
	if err := os.WriteFile(filepath.Join(dir, "image-stale.tar"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "keep.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	u := newImageUploads(dir)
	if _, err := os.Stat(filepath.Join(dir, "image-stale.tar")); !os.IsNotExist(err) {
		t.Fatal("a leftover spool file must be swept on start")
	}
	if _, err := os.Stat(filepath.Join(dir, "keep.txt")); err != nil {
		t.Fatal("unrelated files are not touched")
	}
	// A backend without the capability is refused at begin, before any byte.
	var plain backend.Backend = noLoad{fake.New()}
	if _, err := u.begin("p", 10, strings.Repeat("a", 64), plain); ops.CategoryOf(err) != ops.CategoryUnsupported {
		t.Fatalf("begin must refuse a backend that cannot load: %v", err)
	}
	// An archive whose size is an exact multiple of the chunk size uploads
	// and commits cleanly.
	be := fake.New()
	archive := saveArchive(t, "exact:1")
	pad := controlapi.ImageChunkBytes*2 - len(archive)%(controlapi.ImageChunkBytes*2)
	archive = append(archive, make([]byte, pad)...) // tar readers ignore trailing zero blocks
	if len(archive)%controlapi.ImageChunkBytes != 0 {
		t.Fatal("test setup: size must be a chunk multiple")
	}
	id, err := u.begin("p", int64(len(archive)), sum(archive), be)
	if err != nil {
		t.Fatal(err)
	}
	for off := 0; off < len(archive); off += controlapi.ImageChunkBytes {
		if _, err := u.chunk("p", id, int64(off), archive[off:off+controlapi.ImageChunkBytes]); err != nil {
			t.Fatal(err)
		}
	}
	var lines []string
	res, err := u.commit(context.Background(), "p", id, be, func(l string) { lines = append(lines, l) })
	if err != nil || len(res.Refs) != 1 || res.Refs[0] != "exact:1" {
		t.Fatalf("commit = %+v %v", res, err)
	}
	if len(lines) == 0 {
		t.Fatal("progress must reach the caller")
	}
}

// noLoad hides LoadImage by embedding the interface value, not the type.
type noLoad struct{ backend.Backend }

// TestImageUploadsTagAnImageTheDaemonAlreadyHas covers T-0003's finding on
// the reference host: a rebuild identical to an earlier build is moved by its tag, not
// loaded again, because loading an image Docker already holds can close a
// cycle of image parents that a pruning delete never finishes.
func TestImageUploadsTagAnImageTheDaemonAlreadyHas(t *testing.T) {
	ctx := context.Background()
	id := "sha256:" + strings.Repeat("ab", 32)
	importArchive := func(be *fake.Backend, archive []byte) (*controlapi.ImageImportResult, []string) {
		t.Helper()
		u := newImageUploads(filepath.Join(t.TempDir(), "uploads"))
		up, err := u.begin("operator:uid=1000", int64(len(archive)), sum(archive), be)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := u.chunk("operator:uid=1000", up, 0, archive); err != nil {
			t.Fatal(err)
		}
		var progress []string
		res, err := u.commit(ctx, "operator:uid=1000", up, be, func(line string) { progress = append(progress, line) })
		if err != nil {
			t.Fatal(err)
		}
		return res, progress
	}
	for _, config := range []string{"blobs/sha256/" + strings.Repeat("ab", 32), strings.Repeat("ab", 32) + ".json"} {
		// Not on the daemon yet: loaded.
		be := fake.New()
		archive := saveArchiveWithConfig(t, config, "smith-runtime:test")
		if res, _ := importArchive(be, archive); be.CallCount("LoadImage") != 1 || be.CallCount("TagImage") != 0 || len(res.Refs) != 1 || res.Tagged {
			t.Fatalf("%s, absent image: loads=%d tags=%d %+v", config, be.CallCount("LoadImage"), be.CallCount("TagImage"), res)
		}

		// Already there under its ID (the tag moved on to another image):
		// only the tag moves.
		be = fake.New()
		be.AddImage(id, id)
		be.AddImage("smith-runtime:test", "sha256:other")
		res, progress := importArchive(be, archive)
		if be.CallCount("LoadImage") != 0 || be.CallCount("TagImage") != 1 || len(progress) != 1 || !strings.Contains(progress[0], "already on the daemon") {
			t.Fatalf("%s, present image: loads=%d tags=%d progress=%v", config, be.CallCount("LoadImage"), be.CallCount("TagImage"), progress)
		}
		if len(res.Refs) != 1 || res.Refs[0] != "smith-runtime:test" || res.Digests["smith-runtime:test"] != id || !res.Tagged {
			t.Fatalf("%s, present image: %+v", config, res)
		}
	}

	// The containerd image store knows the image by the digest index.json
	// lists for its tag, not by its configuration's.
	manifestID := "sha256:" + strings.Repeat("cd", 32)
	be := fake.New()
	be.AddImage(manifestID, manifestID)
	res, _ := importArchive(be, saveArchiveWithIndex(t, "blobs/sha256/"+strings.Repeat("ab", 32), manifestID, "smith-runtime:test"))
	if be.CallCount("LoadImage") != 0 || be.CallCount("TagImage") != 1 || res.Digests["smith-runtime:test"] != manifestID {
		t.Fatalf("containerd store: loads=%d tags=%d %+v", be.CallCount("LoadImage"), be.CallCount("TagImage"), res)
	}

	// A manifest that does not name the configuration by digest is loaded.
	be = fake.New()
	be.AddImage(id, id)
	importArchive(be, saveArchiveWithConfig(t, "config/latest.json", "smith-runtime:test"))
	if be.CallCount("LoadImage") != 1 || be.CallCount("TagImage") != 0 {
		t.Fatalf("unnamed configuration: loads=%d tags=%d", be.CallCount("LoadImage"), be.CallCount("TagImage"))
	}
}

// A guest image bundle of the VM backend goes to the guest image store, not
// to the container backend (ADR-0037 D2).
func TestImageUploadsStoreAGuestImageBundle(t *testing.T) {
	ctx := context.Background()
	u := newImageUploads(filepath.Join(t.TempDir(), "uploads"))
	be := fake.New()
	if _, err := u.beginVM("p", 10, strings.Repeat("a", 64)); ops.CategoryOf(err) != ops.CategoryUnsupported {
		t.Fatalf("without a store: %v", err)
	}
	store := vmimage.Store{Dir: filepath.Join(t.TempDir(), "images", "vm")}
	u.vmStore = &store
	src := filepath.Join(t.TempDir(), "build")
	rootfs := []byte("qcow2 bytes for the test")
	if err := os.MkdirAll(filepath.Join(src, vmimage.SeedDir), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, vmimage.RootfsName), rootfs, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, vmimage.SeedDir, ".zshrc"), []byte("# seed"), 0o644); err != nil {
		t.Fatal(err)
	}
	m := vmimage.Manifest{SchemaVersion: vmimage.SchemaVersion, Recipe: "vm", Tag: "smith-runtime-vm:test", Digest: "sha256:" + sum(rootfs), Size: int64(len(rootfs)),
		BuiltAt: time.Now(), BaseSerial: "20261016", Components: map[string]string{}, Inputs: images.Inputs{Digest: "sha256:" + strings.Repeat("c", 64), Parts: map[string]string{}}}
	if err := m.Write(src); err != nil {
		t.Fatal(err)
	}
	var bundle bytes.Buffer
	if err := vmimage.Bundle(src, &bundle); err != nil {
		t.Fatal(err)
	}
	data := bundle.Bytes()
	id, err := u.beginVM("p", int64(len(data)), sum(data))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := u.chunk("p", id, 0, data); err != nil {
		t.Fatal(err)
	}
	res, err := u.commit(ctx, "p", id, be, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Refs) != 1 || res.Refs[0] != m.Tag || res.Digests[m.Tag] != m.Digest || res.Tagged {
		t.Fatalf("result = %+v", res)
	}
	if be.CallCount("LoadImage") != 0 {
		t.Fatal("a guest image must not reach the container backend")
	}
	im, err := store.Resolve(ctx, m.Tag)
	if err != nil || im.Manifest.Digest != m.Digest {
		t.Fatalf("stored: %+v, %v", im, err)
	}
	// Uploading the same bundle again reports it present, as a container
	// image the daemon already had is reported tagged.
	id, err = u.beginVM("p", int64(len(data)), sum(data))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := u.chunk("p", id, 0, data); err != nil {
		t.Fatal(err)
	}
	if res, err := u.commit(ctx, "p", id, be, nil); err != nil || !res.Tagged {
		t.Fatalf("second commit: %+v, %v", res, err)
	}
	// image.status answers from the guest image store once the container
	// daemon does not know the reference.
	d := &Daemon{backend: be, images: be, vmImages: store}
	st, err := d.imageStatus(ctx, m.Tag)
	if err != nil || !st.Present || st.Kind != controlapi.ImageKindVM || st.Digest != m.Digest || st.Inputs[images.InputsLabel] != m.Inputs.Digest {
		t.Fatalf("image status = %+v, %v", st, err)
	}
	if st, err := d.imageStatus(ctx, "smith-runtime-vm:none"); err != nil || st.Present {
		t.Fatalf("unknown ref = %+v, %v", st, err)
	}
}
