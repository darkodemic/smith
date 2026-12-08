//go:build integration

package integration

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/darkodemic/smith/internal/controlapi"
	"github.com/darkodemic/smith/internal/sandbox"
)

// TestIntegrationM9ExportImportRoundTrip exercises the offline volume
// archiver against the development daemon: a stopped sandbox is exported
// with its credential-shaped files removed, and imported back as a separate
// sandbox whose content matches and whose conversation identity is kept.
func TestIntegrationM9ExportImportRoundTrip(t *testing.T) {
	h := newHarness(t)
	var created, started sandbox.SandboxInfo
	h.mustCall(controlapi.MethodSandboxCreate, sandbox.CreateRequest{Name: "m9-src", Adapter: "fake"}, &created)
	h.mustCall(controlapi.MethodSandboxStart, controlapi.StartParams{Name: "m9-src"}, &started)

	// Content plus files that must never leave the host.
	script := `set -e
mkdir -p /home/dev/.smith/claude /home/dev/.ssh /workspace/pkg
printf '# instructions MARKER_KEEP\n' > /home/dev/.smith/claude/CLAUDE.md
printf '{"token":"sk-ant-oat01-MARKER_SECRET"}' > /home/dev/.smith/claude/.credentials.json
printf 'PRIVATE MARKER_SECRET\n' > /home/dev/.ssh/id_ed25519
printf 'machine x password MARKER_SECRET\n' > /home/dev/.netrc
printf 'package pkg // MARKER_KEEP\n' > /workspace/pkg/main.go
ln -sf /etc/hostname /home/dev/link-to-etc`
	if out, code := h.exec(started, "/bin/sh", "-c", script); code != 0 {
		t.Fatalf("seed: %s", out)
	}
	counterBefore := counterOf(t, h, started)
	nativeID := started.Agent.NativeSessionID

	var stopped sandbox.SandboxInfo
	h.mustCall(controlapi.MethodSandboxStop, controlapi.NameParams{Name: "m9-src"}, &stopped)
	var res controlapi.ExportResult
	h.mustCall(controlapi.MethodSandboxExport, controlapi.ExportParams{Name: "m9-src"}, &res)
	if len(res.Archive) == 0 {
		t.Fatal("empty archive")
	}
	if strings.Contains(string(res.Archive), "MARKER_SECRET") {
		t.Fatal("the export carries a credential marker")
	}
	if !strings.Contains(string(res.Archive), "MARKER_KEEP") {
		t.Fatal("the export lost sandbox content")
	}
	archive := filepath.Join(t.TempDir(), "sandbox.tar")
	if err := os.WriteFile(archive, res.Archive, 0o600); err != nil {
		t.Fatal(err)
	}

	var plan sandbox.ImportPlan
	h.mustCall(controlapi.MethodSandboxImport, controlapi.ImportParams{Archive: res.Archive, Name: "m9-copy"}, &plan)
	if !plan.Created || plan.Manifest.Sandbox.NativeSessionID != nativeID {
		t.Fatalf("import plan = %+v", plan)
	}
	var copied sandbox.SandboxInfo
	h.mustCall(controlapi.MethodSandboxStart, controlapi.StartParams{Name: "m9-copy", NoAgent: true}, &copied)
	if copied.Sandbox.ID == created.Sandbox.ID {
		t.Fatal("the import reused the source sandbox id")
	}
	if out, code := h.exec(copied, "/bin/cat", "/home/dev/.smith/claude/CLAUDE.md"); code != 0 || !strings.Contains(out, "MARKER_KEEP") {
		t.Fatalf("imported home content = %q (%d)", out, code)
	}
	if out, code := h.exec(copied, "/bin/cat", "/workspace/pkg/main.go"); code != 0 || !strings.Contains(out, "MARKER_KEEP") {
		t.Fatalf("imported workspace content = %q (%d)", out, code)
	}
	for _, p := range []string{"/home/dev/.smith/claude/.credentials.json", "/home/dev/.ssh/id_ed25519", "/home/dev/.netrc"} {
		if out, code := h.exec(copied, "/bin/cat", p); code == 0 {
			t.Fatalf("credential path restored: %s = %q", p, out)
		}
	}
	if out, code := h.exec(copied, "/bin/sh", "-c", "test -L /home/dev/link-to-etc && echo present || echo absent"); code != 0 || strings.TrimSpace(out) != "absent" {
		t.Fatalf("symbolic link survived the export: %q", out)
	}
	// The imported sandbox continues the same conversation with its own state.
	var resumed sandbox.SandboxInfo
	h.mustCall(controlapi.MethodAgentResume, controlapi.StartParams{Name: "m9-copy"}, &resumed)
	if resumed.Agent.NativeSessionID != nativeID {
		t.Fatalf("conversation identity lost: %+v", resumed.Agent)
	}
	if got := counterOf(t, h, resumed); got < counterBefore {
		t.Fatalf("the imported conversation lost progress: %d < %d", got, counterBefore)
	}
	// The source sandbox is untouched by the import.
	var again sandbox.SandboxInfo
	h.mustCall(controlapi.MethodSandboxStart, controlapi.StartParams{Name: "m9-src"}, &again)
	if again.Agent.NativeSessionID != nativeID || again.Sandbox.ID != created.Sandbox.ID {
		t.Fatalf("source sandbox changed: %+v", again.Sandbox)
	}
}
