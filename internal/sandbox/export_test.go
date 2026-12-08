package sandbox

import (
	"archive/tar"
	"bytes"
	"io"
	"strings"
	"testing"

	"github.com/darkodemic/smith/internal/ops"
)

func TestExportExcludesCredentialsAndImportRestoresContent(t *testing.T) {
	h := newHarness(t)
	h.create("source")
	info := h.start("source", false)
	// Seed the volumes: workspace content, home content, and credential
	// paths that must never leave the host.
	_, home := volumeNames(info.Sandbox.ID)
	workspace, _ := volumeNames(info.Sandbox.ID)
	hv := h.be.Volume(home)
	wv := h.be.Volume(workspace)
	hv.Files["/home/dev/.bashrc"] = "export EDITOR=vim\n"
	hv.Files["/home/dev/.smith/claude/CLAUDE.md"] = "# instructions\n"
	hv.Files["/home/dev/.smith/claude/.credentials.json"] = `{"token":"sk-ant-oat01-SECRET"}`
	hv.Files["/home/dev/.ssh/id_ed25519"] = "PRIVATE KEY SECRET\n"
	hv.Files["/home/dev/.aws/credentials"] = "aws_secret_access_key = SECRET\n"
	hv.Files["/home/dev/.netrc"] = "machine x password SECRET\n"
	wv.Files["/workspace/main.go"] = "package main\n"
	h.be.PlantSymlink(home, "/home/dev/link-to-etc")

	// An export needs a stopped runtime.
	var buf bytes.Buffer
	if _, err := h.svc.Export(h.ctx, h.oc(), "source", &buf, ExportOptions{}); ops.CategoryOf(err) != ops.CategoryConflict {
		t.Fatalf("export of a running sandbox = %v", err)
	}
	h.stop("source")
	manifest, err := h.svc.Export(h.ctx, h.oc(), "source", &buf, ExportOptions{})
	if err != nil {
		t.Fatalf("export: %v", err)
	}
	if manifest.Sandbox.NativeSessionID == "" || manifest.Sandbox.Adapter != "fake" || len(manifest.Volumes) != 2 {
		t.Fatalf("manifest = %+v", manifest)
	}
	body := buf.String()
	for _, leak := range []string{"SECRET", "sk-ant-oat01"} {
		if strings.Contains(body, leak) {
			t.Fatalf("the export carries %s", leak)
		}
	}
	if !strings.Contains(body, "# instructions") || !strings.Contains(body, "package main") {
		t.Fatal("the export lost sandbox content")
	}
	if !strings.Contains(strings.Join(manifest.Excluded, " "), ".ssh") {
		t.Fatalf("exclusions = %v", manifest.Excluded)
	}
	// The symlink is dropped rather than exported.
	files := listExportFiles(t, buf.Bytes(), "volumes/home.tar")
	if _, ok := files["link-to-etc"]; ok {
		t.Fatal("a symbolic link was exported")
	}
	if files[".credentials.json"] != nil || files[".ssh/id_ed25519"] != nil {
		t.Fatalf("credential paths in the archive: %v", keysOfBytes(files))
	}

	// Import creates a new sandbox with new identifiers and the same
	// conversation identity, and restores the content.
	plan, err := h.svc.Import(h.ctx, h.oc(), bytes.NewReader(buf.Bytes()), ImportOptions{Name: "restored", DryRun: true})
	if err != nil || plan.Created || plan.Name != "restored" {
		t.Fatalf("dry run = %+v %v", plan, err)
	}
	if _, err := h.svc.Inspect(h.ctx, "restored"); err == nil {
		t.Fatal("a dry run must not create the sandbox")
	}
	if _, err := h.svc.Import(h.ctx, h.oc(), bytes.NewReader(buf.Bytes()), ImportOptions{}); ops.CategoryOf(err) != ops.CategoryConflict {
		t.Fatalf("importing over an existing name = %v", err)
	}
	plan, err = h.svc.Import(h.ctx, h.oc(), bytes.NewReader(buf.Bytes()), ImportOptions{Name: "restored"})
	if err != nil || !plan.Created {
		t.Fatalf("import = %+v %v", plan, err)
	}
	restoredInfo, err := h.svc.Inspect(h.ctx, "restored")
	if err != nil {
		t.Fatal(err)
	}
	if restoredInfo.Sandbox.ID == info.Sandbox.ID {
		t.Fatal("import must create a new sandbox id")
	}
	if restoredInfo.Agent.NativeSessionID != manifest.Sandbox.NativeSessionID {
		t.Fatalf("conversation identity lost: %+v", restoredInfo.Agent)
	}
	_, newHome := volumeNames(restoredInfo.Sandbox.ID)
	newWorkspace, _ := volumeNames(restoredInfo.Sandbox.ID)
	if got := h.be.Volume(newHome).Files["/home/dev/.smith/claude/CLAUDE.md"]; got != "# instructions\n" {
		t.Fatalf("home content = %q", got)
	}
	if got := h.be.Volume(newWorkspace).Files["/workspace/main.go"]; got != "package main\n" {
		t.Fatalf("workspace content = %q", got)
	}
	for _, p := range []string{"/home/dev/.credentials.json", "/home/dev/.ssh/id_ed25519", "/home/dev/.aws/credentials", "/home/dev/.netrc"} {
		if _, ok := h.be.Volume(newHome).Files[p]; ok {
			t.Fatalf("credential path restored: %s", p)
		}
	}
}

func TestImportRejectsTamperedArchives(t *testing.T) {
	h := newHarness(t)
	h.create("source")
	h.start("source", false)
	h.stop("source")
	var buf bytes.Buffer
	if _, err := h.svc.Export(h.ctx, h.oc(), "source", &buf, ExportOptions{}); err != nil {
		t.Fatal(err)
	}
	good := buf.Bytes()
	// A changed file no longer matches the recorded checksum.
	tampered := rewriteExport(t, good, func(name string, data []byte) (string, []byte, bool) {
		if name == "volumes/home.tar" {
			return name, rewriteInner(t, data, "extra.md", []byte("injected\n")), true
		}
		return name, data, true
	})
	if _, err := h.svc.Import(h.ctx, h.oc(), bytes.NewReader(tampered), ImportOptions{Name: "t1"}); err == nil || !strings.Contains(err.Error(), "checksum") {
		t.Fatalf("tampered archive = %v", err)
	}
	// A traversal path is refused before anything is created.
	traversal := rewriteExport(t, good, func(name string, data []byte) (string, []byte, bool) {
		if name == "volumes/home.tar" {
			return name, rewriteInner(t, data, "../../etc/passwd", []byte("root\n")), true
		}
		return name, data, true
	})
	if _, err := h.svc.Import(h.ctx, h.oc(), bytes.NewReader(traversal), ImportOptions{Name: "t2"}); err == nil || !strings.Contains(err.Error(), "unsafe path") {
		t.Fatalf("traversal archive = %v", err)
	}
	// A missing manifest is not a Smith export.
	noManifest := rewriteExport(t, good, func(name string, data []byte) (string, []byte, bool) {
		return name, data, name != ManifestName
	})
	if _, err := h.svc.Import(h.ctx, h.oc(), bytes.NewReader(noManifest), ImportOptions{Name: "t3"}); err == nil || !strings.Contains(err.Error(), "not a Smith export") {
		t.Fatalf("archive without a manifest = %v", err)
	}
	// An adapter this host does not have is refused with a remediation.
	if _, err := h.svc.Import(h.ctx, h.oc(), bytes.NewReader(good), ImportOptions{Name: "t4", Adapter: "ghost"}); err == nil || !strings.Contains(err.Error(), "does not have") {
		t.Fatalf("unknown adapter = %v", err)
	}
	for _, name := range []string{"t1", "t2", "t3", "t4"} {
		if _, err := h.svc.Inspect(h.ctx, name); err == nil {
			t.Fatalf("a refused import created sandbox %s", name)
		}
	}
}

func listExportFiles(t *testing.T, archive []byte, entry string) map[string][]byte {
	t.Helper()
	tr := tar.NewReader(bytes.NewReader(archive))
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			t.Fatalf("entry %s not found", entry)
		}
		if err != nil {
			t.Fatal(err)
		}
		if hdr.Name != entry {
			continue
		}
		data, _ := io.ReadAll(tr)
		out := map[string][]byte{}
		inner := tar.NewReader(bytes.NewReader(data))
		for {
			ih, err := inner.Next()
			if err == io.EOF {
				return out
			}
			if err != nil {
				t.Fatal(err)
			}
			b, _ := io.ReadAll(inner)
			out[strings.TrimSuffix(ih.Name, "/")] = b
		}
	}
}

func keysOfBytes(m map[string][]byte) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

// rewriteExport rebuilds an outer archive, letting the caller change or drop
// entries.
func rewriteExport(t *testing.T, archive []byte, fn func(name string, data []byte) (string, []byte, bool)) []byte {
	t.Helper()
	var out bytes.Buffer
	tw := tar.NewWriter(&out)
	tr := tar.NewReader(bytes.NewReader(archive))
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		data, _ := io.ReadAll(tr)
		name, body, keep := fn(hdr.Name, data)
		if !keep {
			continue
		}
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o600, Size: int64(len(body)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(body); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

// rewriteInner appends a file to a nested volume archive.
func rewriteInner(t *testing.T, archive []byte, name string, content []byte) []byte {
	t.Helper()
	var out bytes.Buffer
	tw := tar.NewWriter(&out)
	tr := tar.NewReader(bytes.NewReader(archive))
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		data, _ := io.ReadAll(tr)
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o600, Size: int64(len(content)), Typeflag: tar.TypeReg}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(content); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}
