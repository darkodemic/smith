package sandbox

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/darkodemic/smith/internal/ops"
)

func TestImportProfileOverrideAndTheVMCacheRefusal(t *testing.T) {
	h := newHarness(t)
	h.create("source")
	h.start("source", false)
	h.stop("source")
	var buf bytes.Buffer
	if _, err := h.svc.Export(h.ctx, h.oc(), "source", &buf, ExportOptions{}); err != nil {
		t.Fatal(err)
	}
	archive := buf.Bytes()
	// A dry run with the vm alias plans the canonical profile and says so.
	plan, err := h.svc.Import(h.ctx, h.oc(), bytes.NewReader(archive), ImportOptions{Name: "moved", DryRun: true, Profile: "vm"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(plan.Warnings, "\n"), "created with vm-isolated") {
		t.Fatalf("warnings = %v", plan.Warnings)
	}
	if _, err := h.svc.Import(h.ctx, h.oc(), bytes.NewReader(archive), ImportOptions{Name: "moved", DryRun: true, Profile: "bogus"}); ops.CategoryOf(err) != ops.CategoryInvalidInput {
		t.Fatalf("an unknown profile = %v", err)
	}
	// The same archive with a cache volume in its manifest is refused for
	// the VM profile and accepted for the exported one.
	withCache := rewriteExport(t, archive, func(name string, data []byte) (string, []byte, bool) {
		if name != ManifestName {
			return name, data, true
		}
		var m ExportManifest
		if err := json.Unmarshal(data, &m); err != nil {
			t.Fatal(err)
		}
		m.Volumes = append(m.Volumes, ExportedVolume{Role: "cache", MountPath: "/cache", Entry: "volumes/cache.tar", SHA256: "0"})
		out, _ := json.Marshal(m)
		return name, out, true
	})
	if _, err := h.svc.Import(h.ctx, h.oc(), bytes.NewReader(withCache), ImportOptions{Name: "moved", DryRun: true, Profile: "vm"}); ops.CategoryOf(err) != ops.CategoryInvalidInput || !strings.Contains(err.Error(), "cache volume") {
		t.Fatalf("a cache volume for the VM profile = %v", err)
	}
	if _, err := h.svc.Import(h.ctx, h.oc(), bytes.NewReader(withCache), ImportOptions{Name: "moved", DryRun: true}); err == nil || strings.Contains(err.Error(), "cache volume") {
		t.Fatalf("with the exported profile the cache entry reaches the archive check, not the profile refusal: %v", err)
	}
}
