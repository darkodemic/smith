package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	core "github.com/darkodemic/smith/internal/client"
	"github.com/darkodemic/smith/internal/cliout/ui"
	"github.com/darkodemic/smith/internal/config"
	"github.com/darkodemic/smith/internal/control"
	"github.com/darkodemic/smith/internal/controlapi"
	"github.com/darkodemic/smith/internal/daemon"
	"github.com/darkodemic/smith/internal/ops"
)

// TestExportAndImportOfASandboxLargerThanALine is the regression test of
// finding #86: an archive larger than one line of the control protocol
// (control.MaxLineBytes, 1 MiB) travels in chunks both ways, arrives whole,
// and leaves nothing in the daemon's transfers directory.
func TestExportAndImportOfASandboxLargerThanALine(t *testing.T) {
	var state, sock string
	h := newCLIHarnessWith(t, func(cfg *config.Config, _ *daemon.Options) {
		state = cfg.Runtime.StateDir
		sock = strings.TrimPrefix(cfg.Runtime.ControlEndpoint, "unix://")
	})
	h.mustRun("create", "big", "--agent", "fake")
	workspace := func(skip string) string {
		for _, n := range h.be.VolumeNames() {
			if strings.Contains(n, "workspace") && n != skip {
				return n
			}
		}
		t.Fatalf("no workspace volume besides %q in %v", skip, h.be.VolumeNames())
		return ""
	}
	source := workspace("")
	// Incompressible content of 3 MiB, as hex: an archive of about 6 MiB.
	raw := make([]byte, 3<<20)
	if _, err := rand.Read(raw); err != nil {
		t.Fatal(err)
	}
	content := hex.EncodeToString(raw)
	h.be.Volume(source).Files["/workspace/big.txt"] = content

	// A client from before the blob transfers asks for the archive in the
	// result; the daemon refuses it at what one line carries instead of
	// building it in memory.
	var inline controlapi.ExportResult
	err := directClient(t, sock).call(context.Background(), controlapi.MethodSandboxExport, controlapi.ExportParams{Name: "big"}, &inline, nil, time.Minute)
	if ops.CategoryOf(err) != ops.CategoryPrecondition || !strings.Contains(err.Error(), "one call carries") {
		t.Fatalf("an export in one call of a large sandbox = %v", err)
	}

	archive := filepath.Join(h.home, "big.tar")
	h.mustRunAll("export", "big", "--out", archive)
	info, err := os.Stat(archive)
	if err != nil || info.Size() < 4<<20 || info.Mode().Perm() != 0o600 {
		t.Fatalf("the archive = %v, %v", info, err)
	}
	if out := h.mustRunAll("import", archive, "--name", "copy", "--dry-run"); !strings.Contains(out, "dry run") {
		t.Fatalf("import dry run = %s", out)
	}
	if out := h.mustRunAll("import", archive, "--name", "copy"); !strings.Contains(out, "created sandbox copy") {
		t.Fatalf("import = %s", out)
	}
	if got := h.be.Volume(workspace(source)).Files["/workspace/big.txt"]; got != content {
		t.Fatalf("the imported workspace holds %d bytes of the file, want %d", len(got), len(content))
	}
	// Nothing is left behind: the export's download and the uploads of the
	// dry run and the import are gone, and no partial file is beside the
	// archive.
	// The directory was made and used (a test that never reached it would
	// see none), and its mode is the runtime account's alone.
	if entries, err := os.ReadDir(filepath.Join(state, "transfers")); err != nil || len(entries) != 0 {
		t.Fatalf("the transfers directory holds %v, %v", entries, err)
	}
	if dir, err := os.Stat(filepath.Join(state, "transfers")); err != nil || dir.Mode().Perm() != 0o700 {
		t.Fatalf("the transfers directory = %v, %v", dir, err)
	}
	// An export does not replace a file without --force, also one that
	// appeared while it ran; with --force it does.
	if _, errOut, code := h.run("export", "big", "--out", archive); code == 0 || !strings.Contains(errOut, "exists") {
		t.Fatalf("an export over an existing file: exit %d, %s", code, errOut)
	}
	if err := writeArchive(archive, false, func(w io.Writer) error { _, err := w.Write([]byte("x")); return err }); ops.CategoryOf(err) != ops.CategoryPrecondition {
		t.Fatalf("a file that appeared during the export = %v", err)
	}
	if again, err := os.Stat(archive); err != nil || again.Size() != info.Size() {
		t.Fatalf("the archive after a refused export = %v, %v", again, err)
	}
	h.mustRunAll("export", "big", "--out", archive, "--force")
	if entries, _ := os.ReadDir(h.home); len(entries) == 0 {
		t.Fatal("the home of the test is empty")
	} else {
		for _, e := range entries {
			if strings.Contains(e.Name(), ".part-") {
				t.Fatalf("a partial file was left: %s", e.Name())
			}
		}
	}
}

// standIn serves a control server of the test's own on a socket and
// returns a client of the CLI on it.
func standIn(t *testing.T, handle func(srv *control.Server)) *client {
	t.Helper()
	sock := filepath.Join(t.TempDir(), "c.sock")
	srv := control.NewServer(allowOperator{}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	handle(srv)
	l, err := control.ListenUnix(sock, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go func() { _ = srv.Serve(ctx, l) }()
	return directClient(t, sock)
}

// TestAnOlderDaemonIsToldApart: a daemon from before the blob transfers
// (no blob methods, the export and import parameters without download and
// upload_id) refuses the new calls the way cl.call reports them, and only
// those refusals send the archive in one call; any other does not.
func TestAnOlderDaemonIsToldApart(t *testing.T) {
	type olderExport struct {
		Name         string `json:"name"`
		IncludeCache bool   `json:"include_cache,omitempty"`
	}
	type olderImport struct {
		Archive []byte `json:"archive,omitempty"`
		Name    string `json:"name,omitempty"`
	}
	cl := standIn(t, func(srv *control.Server) {
		srv.Handle(controlapi.MethodSandboxExport, func(_ context.Context, call *control.Call) (any, error) {
			var p olderExport
			if err := call.Params(&p); err != nil {
				return nil, err
			}
			if p.Name == "ghost" {
				return nil, ops.New(ops.CategoryNotFound, "sandbox ghost not found")
			}
			return controlapi.ExportResult{Archive: []byte("archive")}, nil
		})
		srv.Handle(controlapi.MethodSandboxImport, func(_ context.Context, call *control.Call) (any, error) {
			var p olderImport
			return nil, call.Params(&p)
		})
	})
	ctx := context.Background()
	task := ui.New(io.Discard, io.Discard, ui.Options{}).Begin("test")
	f, err := os.Create(filepath.Join(t.TempDir(), "a.tar"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	if _, err := f.WriteString("archive"); err != nil {
		t.Fatal(err)
	}
	_, upload := uploadBlob(ctx, cl.scoped("upload"), f, 7, task)
	var res controlapi.ExportResult
	for _, c := range []struct {
		what  string
		err   error
		older bool
	}{
		{"an upload", upload, true},
		{"an export to a download", cl.scoped("download").call(ctx, controlapi.MethodSandboxExport, controlapi.ExportParams{Name: "big", Download: true}, &res, nil, time.Minute), true},
		{"an import of an upload", cl.scoped("import").call(ctx, controlapi.MethodSandboxImport, controlapi.ImportParams{Name: "copy", UploadID: "u"}, nil, nil, time.Minute), true},
		{"an export of a sandbox it does not have", cl.scoped("ghost").call(ctx, controlapi.MethodSandboxExport, controlapi.ExportParams{Name: "ghost"}, &res, nil, time.Minute), false},
		{"another method it does not know", cl.scoped("list").call(ctx, controlapi.MethodSandboxList, nil, nil, nil, time.Minute), false},
		{"the same words without the code of cl.call", ops.New(ops.CategoryPrecondition, "the running smithd does not know "+controlapi.MethodBlobUploadBegin), false},
		{"another parameter it does not know", cl.scoped("project").call(ctx, controlapi.MethodSandboxImport, controlapi.ImportParams{Name: "copy", Project: "p"}, nil, nil, time.Minute), false},
	} {
		if c.err == nil || olderDaemon(c.err) != c.older {
			t.Errorf("%s: olderDaemon(%v) = %v", c.what, c.err, !c.older)
		}
	}
	// The fallback itself: the archive in the result.
	if err := cl.scoped("inline").call(ctx, controlapi.MethodSandboxExport, controlapi.ExportParams{Name: "big"}, &res, nil, time.Minute); err != nil || string(res.Archive) != "archive" {
		t.Fatalf("the export in one call = %q, %v", res.Archive, err)
	}
}

// directClient is a client of the CLI on the control socket at sock.
func directClient(t *testing.T, sock string) *client {
	t.Helper()
	cl := &client{Session: core.NewSession(func(ctx context.Context) (*control.Client, func() error, error) {
		c, err := control.Dial(ctx, sock)
		if err != nil {
			return nil, nil, err
		}
		return c, c.Close, nil
	})}
	t.Cleanup(cl.close)
	return cl
}

// TestADryRunLeavesTheUploadForTheImport: the daemon keeps an upload a dry
// run read, so the import that follows needs no second upload, and the
// import uses it up.
func TestADryRunLeavesTheUploadForTheImport(t *testing.T) {
	var sock string
	h := newCLIHarnessWith(t, func(cfg *config.Config, _ *daemon.Options) {
		sock = strings.TrimPrefix(cfg.Runtime.ControlEndpoint, "unix://")
	})
	h.mustRun("create", "src", "--agent", "fake")
	archive := filepath.Join(h.home, "src.tar")
	h.mustRunAll("export", "src", "--out", archive)
	f, err := os.Open(archive)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	cl := directClient(t, sock)
	id, err := uploadBlob(ctx, cl, f, info.Size(), ui.New(io.Discard, io.Discard, ui.Options{}).Begin("upload"))
	if err != nil {
		t.Fatal(err)
	}
	// Each call has its own idempotency key, so the daemon answers each one
	// anew instead of from the journal of the one before.
	importAs := func(scope, name string, dry bool) error {
		return cl.scoped(scope).call(ctx, controlapi.MethodSandboxImport, controlapi.ImportParams{UploadID: id, Name: name, DryRun: dry}, nil, nil, time.Minute)
	}
	if err := importAs("dry", "copy", true); err != nil {
		t.Fatalf("the dry run = %v", err)
	}
	if err := importAs("import", "copy", false); err != nil {
		t.Fatalf("the import after the dry run = %v", err)
	}
	if err := importAs("again", "other", false); ops.CategoryOf(err) != ops.CategoryNotFound {
		t.Fatalf("a second import of the same upload = %v", err)
	}
}

// allowOperator lets every peer in as the operator, for a stand-in daemon.
type allowOperator struct{}

func (allowOperator) Authorize(control.Cred) (control.Principal, error) {
	return control.Principal{Role: control.RoleOperator}, nil
}

// TestADownloadThatIsNotWhatWasAnnouncedIsRefused: the CLI checks the
// checksum of what it read against the daemon's, and ends the download on
// the daemon either way.
func TestADownloadThatIsNotWhatWasAnnouncedIsRefused(t *testing.T) {
	ctx := context.Background()
	data := []byte(strings.Repeat("the archive ", 100))
	var ended atomic.Bool
	cl := standIn(t, func(srv *control.Server) {
		srv.Handle(controlapi.MethodBlobDownloadChunk, func(_ context.Context, call *control.Call) (any, error) {
			var p controlapi.BlobDownloadChunkParams
			if err := call.Params(&p); err != nil {
				return nil, err
			}
			return controlapi.BlobDownloadChunkResult{Data: data[p.Offset:]}, nil
		})
		srv.Handle(controlapi.MethodBlobDownloadEnd, func(context.Context, *control.Call) (any, error) {
			ended.Store(true)
			return nil, nil
		})
	})
	task := ui.New(io.Discard, io.Discard, ui.Options{}).Begin("download")
	var out bytes.Buffer
	sum := sha256.Sum256(data)
	if err := downloadBlob(ctx, cl, controlapi.BlobDownload{DownloadID: "d", Size: int64(len(data)), SHA256: hex.EncodeToString(sum[:])}, &out, task); err != nil || out.String() != string(data) || !ended.Load() {
		t.Fatalf("a whole download = %v, %d bytes, ended %v", err, out.Len(), ended.Load())
	}
	ended.Store(false)
	out.Reset()
	other := sha256.Sum256([]byte("something else"))
	if err := downloadBlob(ctx, cl, controlapi.BlobDownload{DownloadID: "d", Size: int64(len(data)), SHA256: hex.EncodeToString(other[:])}, &out, task); err == nil || !strings.Contains(err.Error(), "does not match") || !ended.Load() {
		t.Fatalf("a download that is not what was announced = %v, ended %v", err, ended.Load())
	}
}

// TestAnExportWithoutBytesWritesNothing: a download of no bytes, or none,
// is no archive, and --out is not made.
func TestAnExportWithoutBytesWritesNothing(t *testing.T) {
	out := filepath.Join(t.TempDir(), "a.tar")
	task := ui.New(io.Discard, io.Discard, ui.Options{}).Begin("test")
	for _, dl := range []*controlapi.BlobDownload{nil, {DownloadID: "d", Size: 0, SHA256: hex.EncodeToString(make([]byte, 32))}} {
		if err := saveDownload(context.Background(), nil, dl, out, false, task); ops.CategoryOf(err) != ops.CategoryBackend {
			t.Fatalf("a download of %+v = %v", dl, err)
		}
	}
	if entries, _ := os.ReadDir(filepath.Dir(out)); len(entries) != 0 {
		t.Fatalf("the directory holds %v", entries)
	}
}
