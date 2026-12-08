//go:build integration

package integration

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/darkodemic/smith/internal/controlapi"
	"github.com/darkodemic/smith/internal/imagelock"
	"github.com/darkodemic/smith/internal/images"
	"github.com/darkodemic/smith/internal/sandbox"
	"github.com/darkodemic/smith/internal/terminal/herdrcore"
)

// TestIntegrationHerdrCoreInImage: the interactive image carries the pinned
// herdr-core next to Herdr TUI (ADR-0038 D6), under the path the adapter
// and the supervisor call, with the `hc` link a client's `hc machine add`
// looks for. Both are root-owned, so the sandbox user cannot replace the
// pinned build, and asking the binary for its version starts no core.
func TestIntegrationHerdrCoreInImage(t *testing.T) {
	h := newHarnessWith(t, harnessOptions{interactive: true})
	lock, err := imagelock.Load(filepath.Join(repoRoot(t), "images", "versions.lock.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	want := lock.Components[images.HerdrCore].Version
	if want == "" {
		t.Fatalf("the lock has no %s version", images.HerdrCore)
	}

	var created, started sandbox.SandboxInfo
	h.mustCall(controlapi.MethodSandboxCreate, sandbox.CreateRequest{Name: "hc-image", Adapter: "fake"}, &created)
	h.mustCall(controlapi.MethodSandboxStart, controlapi.StartParams{Name: "hc-image"}, &started)

	for _, bin := range []string{herdrcore.DefaultBinary, "/usr/local/bin/hc"} {
		out, code := h.exec(started, bin, "--version")
		if code != 0 || !strings.HasSuffix(out, " "+want) {
			t.Fatalf("%s --version = %q (exit %d), want version %s", bin, out, code, want)
		}
	}
	if out, code := h.exec(started, "/usr/bin/readlink", "/usr/local/bin/hc"); code != 0 || out != "herdr-core" {
		t.Fatalf("hc link = %q (exit %d)", out, code)
	}
	if out, code := h.exec(started, "/usr/bin/stat", "-c", "%U:%G %a", herdrcore.DefaultBinary); code != 0 || out != "root:root 755" {
		t.Fatalf("owner and mode of %s = %q (exit %d)", herdrcore.DefaultBinary, out, code)
	}
	if _, code := h.exec(started, "/usr/bin/test", "-w", "/usr/local/bin"); code == 0 {
		t.Fatal("the sandbox user can write /usr/local/bin, so it could replace the pinned herdr-core")
	}
	// The sandbox runs Herdr TUI; nothing above may have started a core.
	if _, code := h.exec(started, "/usr/bin/test", "-e", "/home/dev/.local/state/herdr-core"); code == 0 {
		t.Fatal("a herdr-core state directory appeared: a version check started a core")
	}
}
