package sandbox

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"testing"

	"github.com/darkodemic/smith/internal/backend"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/transfers"
)

// spoolLeft lists the spool files of exports and imports in the transfers
// directory of h.
func spoolLeft(t *testing.T, h *harness) []string {
	t.Helper()
	list, err := os.ReadDir(transfers.Dir(h.cfg.Runtime.StateDir))
	if err != nil {
		t.Fatalf("the transfers directory: %v", err)
	}
	var out []string
	for _, e := range list {
		out = append(out, e.Name())
	}
	return out
}

// TestAnImportSpoolsToDiskAndLeavesNothing: export and import spool to the
// transfers directory, never to the system's temporary directory, and
// remove their files whatever the outcome.
func TestAnImportSpoolsToDiskAndLeavesNothing(t *testing.T) {
	h := newHarness(t)
	t.Setenv("TMPDIR", t.TempDir()+"/absent")
	h.create("source")
	h.start("source", false)
	h.stop("source")
	var buf bytes.Buffer
	if _, err := h.svc.Export(h.ctx, h.oc(), "source", &buf, ExportOptions{}); err != nil {
		t.Fatalf("an export without a system temporary directory = %v", err)
	}
	good := buf.Bytes()
	if left := spoolLeft(t, h); len(left) != 0 {
		t.Fatalf("the export left %v", left)
	}
	if _, err := h.svc.Import(h.ctx, h.oc(), bytes.NewReader(good), ImportOptions{Name: "dry", DryRun: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.svc.Import(h.ctx, h.oc(), bytes.NewReader(good), ImportOptions{Name: "copy"}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.svc.Import(h.ctx, h.oc(), bytes.NewReader(good[:len(good)/2]), ImportOptions{Name: "half"}); err == nil {
		t.Fatal("half an archive was imported")
	}
	if left := spoolLeft(t, h); len(left) != 0 {
		t.Fatalf("the imports left %v", left)
	}
}

// TestAnArchiveOfAnotherShapeIsRefused: an entry twice, too many entries,
// a manifest above its bound, a volume named twice, and a file above the
// limit of one file are refused before anything is created.
func TestAnArchiveOfAnotherShapeIsRefused(t *testing.T) {
	h := newHarness(t)
	h.create("source")
	h.start("source", false)
	h.stop("source")
	var buf bytes.Buffer
	if _, err := h.svc.Export(h.ctx, h.oc(), "source", &buf, ExportOptions{}); err != nil {
		t.Fatal(err)
	}
	good := buf.Bytes()
	entry := func(name string, data []byte) func(*tar.Writer) {
		return func(tw *tar.Writer) {
			if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o600, Size: int64(len(data)), Typeflag: tar.TypeReg}); err != nil {
				t.Fatal(err)
			}
			if _, err := tw.Write(data); err != nil {
				t.Fatal(err)
			}
		}
	}
	prepend := func(extra ...func(*tar.Writer)) []byte {
		var out bytes.Buffer
		tw := tar.NewWriter(&out)
		for _, e := range extra {
			e(tw)
		}
		tr := tar.NewReader(bytes.NewReader(good))
		for {
			hdr, err := tr.Next()
			if err == io.EOF {
				break
			}
			if err != nil {
				t.Fatal(err)
			}
			data, _ := io.ReadAll(tr)
			entry(hdr.Name, data)(tw)
		}
		if err := tw.Close(); err != nil {
			t.Fatal(err)
		}
		return out.Bytes()
	}
	var many []func(*tar.Writer)
	for i := range maxExportEntries + 1 {
		many = append(many, entry("extra/"+strings.Repeat("x", i+1), []byte("x")))
	}
	// A volume archive whose file announces more than the limit; the header
	// alone is enough, the walk stops there.
	var big bytes.Buffer
	btw := tar.NewWriter(&big)
	if err := btw.WriteHeader(&tar.Header{Name: "big.bin", Mode: 0o600, Size: MaxExportFileBytes + 1, Typeflag: tar.TypeReg}); err != nil {
		t.Fatal(err)
	}
	bigVolume := rewriteExport(t, good, func(name string, data []byte) (string, []byte, bool) {
		if name == "volumes/home.tar" {
			return name, big.Bytes(), true
		}
		return name, data, true
	})
	twice := rewriteExport(t, good, func(name string, data []byte) (string, []byte, bool) {
		if name == ManifestName {
			return name, bytes.Replace(data, []byte(`"entry": "volumes/home.tar"`), []byte(`"entry": "volumes/workspace.tar"`), 1), true
		}
		return name, data, true
	})
	sameRole := rewriteExport(t, good, func(name string, data []byte) (string, []byte, bool) {
		if name == ManifestName {
			return name, bytes.Replace(data, []byte(`"role": "home"`), []byte(`"role": "workspace"`), 1), true
		}
		return name, data, true
	})
	for _, c := range []struct {
		what    string
		archive []byte
		says    string
	}{
		{"an entry twice", prepend(entry("volumes/home.tar", []byte("x"))), "twice"},
		{"two manifests", prepend(entry(ManifestName, []byte("{}"))), "two manifests"},
		{"too many entries", prepend(many...), "more than"},
		{"a manifest above its bound", prepend(entry(ManifestName, bytes.Repeat([]byte(" "), maxManifestBytes+1))), "above"},
		{"a file above the limit", bigVolume, "limit of a file"},
		{"a volume named twice", sameRole, "twice"},
		{"an entry used for two volumes", twice, "checksum"},
	} {
		_, err := h.svc.Import(h.ctx, h.oc(), bytes.NewReader(c.archive), ImportOptions{Name: "refused"})
		if ops.CategoryOf(err) != ops.CategoryInvalidInput || !strings.Contains(err.Error(), c.says) {
			t.Errorf("%s = %v", c.what, err)
		}
	}
	if _, err := h.svc.Inspect(h.ctx, "refused"); err == nil {
		t.Fatal("a refused import created the sandbox")
	}
	if left := spoolLeft(t, h); len(left) != 0 {
		t.Fatalf("the refused imports left %v", left)
	}
}

// TestAVolumeStreamReportsAReaderThatStoppedEarly: a restore whose backend
// stopped reading a volume before its end fails instead of passing with
// part of the volume; one that read every entry passes even when it did not
// read the end-of-archive marker.
func TestAVolumeStreamReportsAReaderThatStoppedEarly(t *testing.T) {
	var vol bytes.Buffer
	tw := tar.NewWriter(&vol)
	for _, name := range []string{"a.txt", "b.txt"} {
		data := bytes.Repeat([]byte(name), 64<<10)
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(data)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	f, err := os.CreateTemp(t.TempDir(), "volume")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	if _, err := f.Write(vol.Bytes()); err != nil {
		t.Fatal(err)
	}

	r, stop, err := volumeStream(f, "workspace")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadFull(r, make([]byte, 1024)); err != nil {
		t.Fatal(err)
	}
	if err := stop(); err == nil {
		t.Fatal("a reader that stopped in the first file passed")
	}

	r, stop, err = volumeStream(f, "workspace")
	if err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(r)
	var names []string
	for range 2 {
		hdr, err := tr.Next()
		if err != nil {
			t.Fatal(err)
		}
		names = append(names, hdr.Name)
		if _, err := io.Copy(io.Discard, tr); err != nil {
			t.Fatal(err)
		}
	}
	if err := stop(); err != nil {
		t.Fatalf("a reader that read every entry = %v", err)
	}
	if strings.Join(names, ",") != "workspace/a.txt,workspace/b.txt" {
		t.Fatalf("the entries = %v", names)
	}

	r, stop, err = volumeStream(f, "workspace")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(io.Discard, r); err != nil {
		t.Fatal(err)
	}
	if err := stop(); err != nil && !errors.Is(err, io.EOF) {
		t.Fatalf("a reader that read to the end = %v", err)
	}
}

// volumeFile writes a volume archive with the given entries into a file.
func volumeFile(t *testing.T, names ...string) *os.File {
	t.Helper()
	var vol bytes.Buffer
	tw := tar.NewWriter(&vol)
	for _, name := range names {
		data := bytes.Repeat([]byte("x"), 64<<10)
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(data)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	f, err := os.CreateTemp(t.TempDir(), "volume")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })
	if _, err := f.Write(vol.Bytes()); err != nil {
		t.Fatal(err)
	}
	return f
}

// TestAVolumeStreamReportsWhatItRefused: a volume the stream refuses while
// it rewrites it (a path that leaves the volume) fails the reader and the
// stop alike.
func TestAVolumeStreamReportsWhatItRefused(t *testing.T) {
	f := volumeFile(t, "ok.txt", "../escape.txt")
	r, stop, err := volumeStream(f, "workspace")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(io.Discard, r); err == nil {
		t.Fatal("the reader of a refused volume saw no error")
	}
	if err := stop(); err == nil || !strings.Contains(err.Error(), "unsafe path") {
		t.Fatalf("the stop of a refused volume = %v", err)
	}
}

// shortRestore is a backend that reads the first bytes of a volume and
// reports success, as an extractor that gave up quietly would.
type shortRestore struct{ backend.VolumeArchiver }

func (shortRestore) RestoreVolume(_ context.Context, _ backend.SandboxSpec, _ string, archive io.Reader) error {
	_, err := io.ReadFull(archive, make([]byte, 1024))
	return err
}

// TestARestoreThatStoppedEarlyFails: the restore of an import does not pass
// when the backend stopped reading a volume before its last entry.
func TestARestoreThatStoppedEarlyFails(t *testing.T) {
	h := newHarness(t)
	info := h.create("target")
	f := volumeFile(t, "a.txt", "b.txt")
	err := h.svc.restoreImported(h.ctx, info.Sandbox.ID, shortRestore{}, map[string]*os.File{"workspace": f}, &ExportManifest{})
	if err == nil || !strings.Contains(err.Error(), "stopped reading") {
		t.Fatalf("a restore the backend stopped early = %v", err)
	}
}

// TestAnExportLeavesRoomForTheRegistry: an export does not start its
// spool on a disk without the reserve.
func TestAnExportLeavesRoomForTheRegistry(t *testing.T) {
	h := newHarness(t)
	h.create("source")
	saved := transfers.FreeOf
	transfers.FreeOf = func(string) (int64, error) { return transfers.Reserve - 1, nil }
	t.Cleanup(func() { transfers.FreeOf = saved })
	if _, err := h.svc.Export(h.ctx, h.oc(), "source", io.Discard, ExportOptions{}); ops.CodeOf(err) != "TRANSFER_NO_SPACE" {
		t.Fatalf("an export on a full disk = %v", err)
	}
}

// rawHeader is one ustar header block, written by hand: the archive writer
// of the standard library drops the records of a sparse file, which an
// archive from elsewhere may carry.
func rawHeader(name string, typeflag byte, size int64) []byte {
	b := make([]byte, 512)
	copy(b[0:100], name)
	copy(b[100:108], "0000644\x00")
	copy(b[108:116], "0001750\x00")
	copy(b[116:124], "0001750\x00")
	copy(b[124:136], fmt.Sprintf("%011o\x00", size))
	copy(b[136:148], "00000000000\x00")
	b[156] = typeflag
	copy(b[257:265], "ustar\x0000")
	copy(b[148:156], "        ")
	sum := 0
	for _, c := range b {
		sum += int(c)
	}
	copy(b[148:156], fmt.Sprintf("%06o\x00 ", sum))
	return b
}

func padBlock(b []byte) []byte {
	if r := len(b) % 512; r != 0 {
		b = append(b, make([]byte, 512-r)...)
	}
	return b
}

func paxRecord(k, v string) string {
	s := " " + k + "=" + v + "\n"
	n := len(s) + 1
	for len(fmt.Sprint(n))+len(s) != n {
		n++
	}
	return fmt.Sprint(n) + s
}

// sparseArchive is a tar archive whose one entry, name, holds one byte and
// declares logical bytes as a GNU sparse file (format 0.1).
func sparseArchive(name string, logical int64) []byte {
	pax := paxRecord("GNU.sparse.map", "0,1") + paxRecord("GNU.sparse.numblocks", "1") + paxRecord("GNU.sparse.size", fmt.Sprint(logical))
	var out []byte
	out = append(out, rawHeader("PaxHeaders/x", 'x', int64(len(pax)))...)
	out = append(out, padBlock([]byte(pax))...)
	out = append(out, rawHeader(name, '0', 1)...)
	out = append(out, padBlock([]byte("z"))...)
	return append(out, make([]byte, 1024)...)
}

// innerTar is a volume archive of the given headers; a regular file holds
// one byte.
func innerTar(t *testing.T, entries ...tar.Header) []byte {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, h := range entries {
		if h.Typeflag == tar.TypeReg {
			h.Size = 1
		}
		if err := tw.WriteHeader(&h); err != nil {
			t.Fatal(err)
		}
		if h.Typeflag == tar.TypeReg {
			if _, err := tw.Write([]byte("x")); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// TestAnArchiveCannotGrowOrClimb: a sparse entry, which the archive reader
// expands to any number of zeros, is refused in the archive and in a
// volume before it is written out; a chain of links, each inside the volume
// on its own, and a name that is not clean are refused too.
func TestAnArchiveCannotGrowOrClimb(t *testing.T) {
	h := newHarness(t)
	h.create("source")
	h.start("source", false)
	h.stop("source")
	var buf bytes.Buffer
	if _, err := h.svc.Export(h.ctx, h.oc(), "source", &buf, ExportOptions{}); err != nil {
		t.Fatal(err)
	}
	good := buf.Bytes()
	withHome := func(home []byte) []byte {
		return rewriteExport(t, good, func(name string, data []byte) (string, []byte, bool) {
			if name == "volumes/home.tar" {
				return name, home, true
			}
			return name, data, true
		})
	}
	outerSparse := sparseArchive("volumes/workspace.tar", 1<<40)
	for _, c := range []struct {
		what    string
		archive []byte
		says    string
	}{
		{"a sparse entry of the archive", outerSparse, "sparse"},
		{"a sparse file in a volume", withHome(sparseArchive("big.bin", 256<<20)), "sparse"},
		{"a chain of links", withHome(innerTar(t,
			tar.Header{Name: "d/", Mode: 0o755, Typeflag: tar.TypeDir},
			tar.Header{Name: "d/up", Typeflag: tar.TypeSymlink, Linkname: ".."},
			tar.Header{Name: "d/up/esc", Typeflag: tar.TypeSymlink, Linkname: ".."},
			tar.Header{Name: "d/up/esc/pwned", Mode: 0o644, Typeflag: tar.TypeReg})), "below a link"},
		{"a file over a link", withHome(innerTar(t,
			tar.Header{Name: "l", Typeflag: tar.TypeSymlink, Linkname: "x"},
			tar.Header{Name: "l", Mode: 0o644, Typeflag: tar.TypeReg})), "below a link"},
		{"a name that is not clean", withHome(innerTar(t, tar.Header{Name: "a//b", Mode: 0o644, Typeflag: tar.TypeReg})), "unsafe path"},
	} {
		_, err := h.svc.Import(h.ctx, h.oc(), bytes.NewReader(c.archive), ImportOptions{Name: "refused", DryRun: true})
		if ops.CategoryOf(err) != ops.CategoryInvalidInput || !strings.Contains(err.Error(), c.says) {
			t.Errorf("%s = %v", c.what, err)
		}
	}
	if left := spoolLeft(t, h); len(left) != 0 {
		t.Fatalf("the refused imports left %v", left)
	}
}

// TestAnImportKeepsTheReserve: the spool of an import stops at the reserve
// of the transfers directory, the restore does not start without room for
// the volumes it writes, and a cancelled call stops the spool.
func TestAnImportKeepsTheReserve(t *testing.T) {
	h := newHarness(t)
	h.create("source")
	h.start("source", false)
	h.stop("source")
	var buf bytes.Buffer
	if _, err := h.svc.Export(h.ctx, h.oc(), "source", &buf, ExportOptions{}); err != nil {
		t.Fatal(err)
	}
	good := buf.Bytes()
	saved := transfers.FreeOf
	t.Cleanup(func() { transfers.FreeOf = saved })

	transfers.FreeOf = func(string) (int64, error) { return transfers.Reserve + spoolCheckEvery - 1, nil }
	if _, err := h.svc.Import(h.ctx, h.oc(), bytes.NewReader(good), ImportOptions{Name: "full", DryRun: true}); ops.CodeOf(err) != "TRANSFER_NO_SPACE" {
		t.Fatalf("a spool on a full disk = %v", err)
	}
	// Room for the spool of the two volumes (one look each), none for the
	// restore after it.
	calls := 0
	transfers.FreeOf = func(string) (int64, error) {
		calls++
		if calls <= 2 {
			return 1 << 40, nil
		}
		return transfers.Reserve, nil
	}
	if _, err := h.svc.Import(h.ctx, h.oc(), bytes.NewReader(good), ImportOptions{Name: "full"}); ops.CodeOf(err) != "TRANSFER_NO_SPACE" {
		t.Fatalf("a restore without room = %v", err)
	}
	if _, err := h.svc.Inspect(h.ctx, "full"); err == nil {
		t.Fatal("an import without room created the sandbox")
	}
	transfers.FreeOf = saved

	ctx, cancel := context.WithCancel(h.ctx)
	cancel()
	if _, err := h.svc.Import(ctx, h.oc(), bytes.NewReader(good), ImportOptions{Name: "cancelled", DryRun: true}); !errors.Is(err, context.Canceled) {
		t.Fatalf("a cancelled import = %v", err)
	}
	if left := spoolLeft(t, h); len(left) != 0 {
		t.Fatalf("the imports left %v", left)
	}
}

// namedArchive is a backend whose archive of a volume is data.
type namedArchive struct {
	backend.VolumeArchiver
	data []byte
}

func (n namedArchive) ArchiveVolume(context.Context, backend.SandboxSpec, string) (io.ReadCloser, error) {
	return io.NopCloser(bytes.NewReader(n.data)), nil
}

// TestAnExportRefusesNamesOutsideTheMount: a backend that names the entries
// of a volume without the base name of its mount (the VM backend did) is
// refused instead of having its files renamed: workspace.code-workspace
// must not become .code-workspace.
func TestAnExportRefusesNamesOutsideTheMount(t *testing.T) {
	h := newHarness(t)
	data := innerTar(t, tar.Header{Name: "workspace.code-workspace", Mode: 0o644, Typeflag: tar.TypeReg})
	tw := tar.NewWriter(io.Discard)
	_, err := h.svc.archiveVolume(h.ctx, namedArchive{data: data}, backend.SandboxSpec{}, "/workspace", "volumes/workspace.tar", tw, exclusion{})
	if ops.CategoryOf(err) != ops.CategoryBackend || !strings.Contains(err.Error(), "not under workspace/") {
		t.Fatalf("an archive with names outside the mount = %v", err)
	}
	data = innerTar(t, tar.Header{Name: "workspace/", Mode: 0o755, Typeflag: tar.TypeDir}, tar.Header{Name: "workspace/workspace.code-workspace", Mode: 0o644, Typeflag: tar.TypeReg})
	rec, err := h.svc.archiveVolume(h.ctx, namedArchive{data: data}, backend.SandboxSpec{}, "/workspace", "volumes/workspace.tar", tw, exclusion{})
	if err != nil || rec.Files != 1 {
		t.Fatalf("an archive with names under the mount = %+v, %v", rec, err)
	}
}

// TestARealExportWithDirectoriesImports: the backends name a directory with
// a trailing slash; an export of a volume with directories imports, and so
// does an archive from before this change, which named them with two.
func TestARealExportWithDirectoriesImports(t *testing.T) {
	h := newHarness(t)
	stream := innerTar(t,
		tar.Header{Name: "workspace/", Mode: 0o755, Typeflag: tar.TypeDir},
		tar.Header{Name: "workspace/pkg/", Mode: 0o755, Typeflag: tar.TypeDir},
		tar.Header{Name: "workspace/pkg/main.go", Mode: 0o644, Typeflag: tar.TypeReg},
		tar.Header{Name: "workspace/pages/", Mode: 0o755, Typeflag: tar.TypeDir},
		tar.Header{Name: "workspace/pages/[...slug].tsx", Mode: 0o644, Typeflag: tar.TypeReg})
	var outer bytes.Buffer
	tw := tar.NewWriter(&outer)
	rec, err := h.svc.archiveVolume(h.ctx, namedArchive{data: stream}, backend.SandboxSpec{}, "/workspace", "volumes/workspace.tar", tw, exclusion{})
	if err != nil || rec.Files != 2 {
		t.Fatalf("the export of a volume with directories = %+v, %v", rec, err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	inner := listExportFiles(t, outer.Bytes(), "volumes/workspace.tar")
	if _, ok := inner["pkg"]; !ok {
		t.Fatalf("the exported names = %v", keysOfBytes(inner))
	}
	tr := tar.NewReader(&outer)
	if _, err := tr.Next(); err != nil {
		t.Fatal(err)
	}
	vol, _ := io.ReadAll(tr)
	for what, data := range map[string][]byte{
		"this export":     vol,
		"an older export": innerTar(t, tar.Header{Name: "pkg//", Mode: 0o755, Typeflag: tar.TypeDir}, tar.Header{Name: "pkg/main.go", Mode: 0o644, Typeflag: tar.TypeReg}),
	} {
		f, err := os.CreateTemp(t.TempDir(), "volume")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.Write(data); err != nil {
			t.Fatal(err)
		}
		digest, err := checkVolume(f)
		_ = f.Close()
		if err != nil {
			t.Fatalf("%s does not import: %v", what, err)
		}
		if what == "this export" && digest != rec.SHA256 {
			t.Fatalf("the digest = %s, the export recorded %s", digest, rec.SHA256)
		}
	}
}

// TestAVolumeHoldsOneThingPerPath: what would fail the restore after the
// sandbox exists is refused before: a link or file over a directory, a
// directory over a file, a file used as a directory, and the name ".".
func TestAVolumeHoldsOneThingPerPath(t *testing.T) {
	for what, data := range map[string][]byte{
		"a link over a directory": innerTar(t, tar.Header{Name: "d/", Mode: 0o755, Typeflag: tar.TypeDir}, tar.Header{Name: "d/f", Mode: 0o644, Typeflag: tar.TypeReg}, tar.Header{Name: "d", Typeflag: tar.TypeSymlink, Linkname: "sub"}),
		"a file over a directory": innerTar(t, tar.Header{Name: "d/", Mode: 0o755, Typeflag: tar.TypeDir}, tar.Header{Name: "d", Mode: 0o644, Typeflag: tar.TypeReg}),
		"a directory over a file": innerTar(t, tar.Header{Name: "d", Mode: 0o644, Typeflag: tar.TypeReg}, tar.Header{Name: "d/", Mode: 0o755, Typeflag: tar.TypeDir}),
		"a file twice":            innerTar(t, tar.Header{Name: "f", Mode: 0o644, Typeflag: tar.TypeReg}, tar.Header{Name: "f", Mode: 0o644, Typeflag: tar.TypeReg}),
		"a file as a directory":   innerTar(t, tar.Header{Name: "f", Mode: 0o644, Typeflag: tar.TypeReg}, tar.Header{Name: "f/g", Mode: 0o644, Typeflag: tar.TypeReg}),
		"the volume itself":       innerTar(t, tar.Header{Name: "./", Mode: 0o755, Typeflag: tar.TypeDir}),
	} {
		f, err := os.CreateTemp(t.TempDir(), "volume")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.Write(data); err != nil {
			t.Fatal(err)
		}
		_, err = checkVolume(f)
		_ = f.Close()
		if ops.CategoryOf(err) != ops.CategoryInvalidInput {
			t.Errorf("%s = %v", what, err)
		}
	}
	// A directory may come twice.
	f, err := os.CreateTemp(t.TempDir(), "volume")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	if _, err := f.Write(innerTar(t, tar.Header{Name: "d/", Mode: 0o755, Typeflag: tar.TypeDir}, tar.Header{Name: "d/", Mode: 0o755, Typeflag: tar.TypeDir})); err != nil {
		t.Fatal(err)
	}
	if _, err := checkVolume(f); err != nil {
		t.Fatalf("a directory twice = %v", err)
	}
}

// TestATruncatedArchiveIsTheInputsFault: an archive cut in an entry is
// refused as invalid input, not as a failure of the daemon's disk.
func TestATruncatedArchiveIsTheInputsFault(t *testing.T) {
	h := newHarness(t)
	h.create("source")
	h.start("source", false)
	h.stop("source")
	var buf bytes.Buffer
	if _, err := h.svc.Export(h.ctx, h.oc(), "source", &buf, ExportOptions{}); err != nil {
		t.Fatal(err)
	}
	cut := buf.Bytes()[:700]
	if _, err := h.svc.Import(h.ctx, h.oc(), bytes.NewReader(cut), ImportOptions{Name: "cut", DryRun: true}); ops.CategoryOf(err) != ops.CategoryInvalidInput {
		t.Fatalf("a truncated archive = %v", err)
	}
}
