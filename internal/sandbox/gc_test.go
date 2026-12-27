package sandbox

import (
	"strings"
	"testing"

	"github.com/darkodemic/smith/internal/backend"
)

func TestGCListsOnlyUnownedResources(t *testing.T) {
	h := newHarness(t)
	h.create("keep")
	kept := h.start("keep", false)
	h.create("gone")
	goneInfo := h.start("gone", false)
	h.stop("gone")

	// Nothing is collectable while both sandboxes exist.
	report, err := h.svc.GC(h.ctx, h.oc(), GCOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Items) != 0 {
		t.Fatalf("live sandboxes must not be collectable: %+v", report.Items)
	}
	// Destroying without purge keeps the volumes; the sandbox is still live,
	// so its volumes are still not collectable.
	if _, err := h.svc.Destroy(h.ctx, h.oc(), "gone", DestroyOptions{}); err != nil {
		t.Fatal(err)
	}
	report, _ = h.svc.GC(h.ctx, h.oc(), GCOptions{})
	if len(report.Items) != 0 {
		t.Fatalf("a stopped sandbox's data is not garbage: %+v", report.Items)
	}
	// A runtime whose sandbox the registry no longer knows is collectable.
	orphanSpec := backend.SandboxSpec{SandboxID: "44444444-4444-4444-8444-444444444444", RunID: "r-orphan", Name: "orphan",
		Image: h.cfg.SandboxDefaults.Image, Profile: backend.ProfileHeadless, User: "dev", Workspace: "/workspace", Home: "/home/dev",
		Volumes: []backend.VolumeSpec{{Name: "smith-orphan-workspace", MountPath: "/workspace"}}}
	if err := h.be.EnsureVolumes(h.ctx, orphanSpec); err != nil {
		t.Fatal(err)
	}
	orphan, err := h.be.Provision(h.ctx, orphanSpec)
	if err != nil {
		t.Fatal(err)
	}
	report, _ = h.svc.GC(h.ctx, h.oc(), GCOptions{})
	var kinds []string
	for _, it := range report.Items {
		kinds = append(kinds, it.Kind+":"+it.Name)
		if it.SandboxID == kept.Sandbox.ID || it.SandboxID == goneInfo.Sandbox.ID {
			t.Fatalf("a live sandbox's resource was listed: %+v", it)
		}
	}
	if len(report.Items) == 0 {
		t.Fatalf("the orphan runtime %s was not listed", orphan.ID)
	}
	found := false
	for _, it := range report.Items {
		if it.Kind == "runtime" && it.Name == orphan.ID {
			found = true
		}
	}
	if !found {
		t.Fatalf("orphan runtime missing from %v", kinds)
	}
	// Applying removes it and leaves the live sandbox alone.
	report, err = h.svc.GC(h.ctx, h.oc(), GCOptions{Apply: true})
	if err != nil {
		t.Fatal(err)
	}
	for _, it := range report.Items {
		if !it.Removed {
			t.Fatalf("item not removed: %+v", it)
		}
	}
	if st, err := h.be.Inspect(h.ctx, backend.RuntimeRef{ID: orphan.ID}); err == nil && st.State != backend.RuntimeMissing {
		t.Fatalf("orphan runtime still present: %+v", st)
	}
	if info, err := h.svc.Inspect(h.ctx, "keep"); err != nil || info.Sandbox.ObservedRuntimeState != string(RuntimeRunning) {
		t.Fatalf("the live sandbox was disturbed: %+v %v", info, err)
	}
	report, _ = h.svc.GC(h.ctx, h.oc(), GCOptions{})
	if len(report.Items) != 0 {
		t.Fatalf("a second pass must find nothing: %+v", report.Items)
	}
}

func TestLogsAreBoundedAndSanitized(t *testing.T) {
	h := newHarness(t)
	h.create("demo")
	info := h.start("demo", false)
	rt := h.be.Runtime(info.Run.RuntimeID)
	rt.State.Set("logs:stdout", "starting\x1b[31mred\x1b[0m token=sk-ant-oat01-ABCDEFGHIJKLMNOPQRSTUVWX\n")
	rt.State.Set("logs:stderr", "warning\n")
	out, errOut, err := h.svc.Logs(h.ctx, "demo", 0)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "[REDACTED]") {
		t.Fatalf("secret not redacted: %q", out)
	}
	if strings.Contains(out, "\x1b") || strings.Contains(out, "sk-ant-oat01") {
		t.Fatalf("logs leak escapes or a token: %q", out)
	}
	if errOut != "warning\n" {
		t.Fatalf("stderr = %q", errOut)
	}
	// A sandbox without a runtime says so instead of returning nothing.
	h.stop("demo")
	if _, err := h.svc.Destroy(h.ctx, h.oc(), "demo", DestroyOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := h.svc.Logs(h.ctx, "demo", 0); err == nil {
		t.Fatal("logs of a destroyed runtime must fail with a reason")
	}
}

func TestStatsShowsBudgetsAndSamplesOnlyRunningSandboxes(t *testing.T) {
	h := newHarness(t)
	h.create("running")
	info := h.start("running", false)
	h.create("stopped")
	h.start("stopped", false)
	h.stop("stopped")
	rt := h.be.Runtime(info.Run.RuntimeID)
	rt.State.Set("stats", backend.RuntimeStats{CPUPercent: 12.5, MemoryBytes: 512 << 20, Pids: 42})

	rows, err := h.svc.Stats(h.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 || rows[0].Name != "running" || rows[1].Name != "stopped" {
		t.Fatalf("rows = %+v", rows)
	}
	if !rows[0].Sampled || rows[0].CPUPercent != 12.5 || rows[0].MemoryBytes != 512<<20 || rows[0].Pids != 42 {
		t.Fatalf("running row = %+v", rows[0])
	}
	if rows[0].MemoryMax == 0 || rows[0].PidsMax == 0 {
		t.Fatalf("limits missing: %+v", rows[0])
	}
	// A stopped sandbox is never sampled but still shows its budget.
	if rows[1].Sampled || rows[1].MemoryBytes != 0 || rows[1].MemoryMax == 0 {
		t.Fatalf("stopped row = %+v", rows[1])
	}
}

// TestSandboxMountsExactlyTheVolumesPurgeRemoves pins the two paths to one
// source. The names recorded at create time are what `destroy --purge`
// removes, so they must also be what the sandbox mounts; otherwise a change
// to the naming scheme leaks the older set.
func TestSandboxMountsExactlyTheVolumesPurgeRemoves(t *testing.T) {
	h := newHarness(t)
	info := h.create("one")
	sess, err := h.st.GetSandbox(h.ctx, info.Sandbox.ID)
	if err != nil {
		t.Fatal(err)
	}
	if sess.WorkspaceVolume == "" || sess.HomeVolume == "" {
		t.Fatal("create must record the volume names")
	}
	policy, err := h.svc.loadPolicy(sess)
	if err != nil {
		t.Fatal(err)
	}
	mounted := map[string]bool{}
	for _, v := range offlineSpec(sess, policy).Volumes {
		mounted[v.Name] = true
	}
	for _, name := range h.svc.volumes(sess) {
		if name != "" && !mounted[name] {
			t.Fatalf("purge would remove %s but the sandbox does not mount it: %v", name, mounted)
		}
	}

	// The recorded names win over the computed ones, so a sandbox created
	// under an older scheme keeps mounting the volumes it actually owns.
	legacy := *sess
	legacy.WorkspaceVolume, legacy.HomeVolume = "legacy-workspace", "legacy-home"
	w, hm := sandboxVolumes(&legacy)
	if w != "legacy-workspace" || hm != "legacy-home" {
		t.Fatalf("recorded names ignored: %s %s", w, hm)
	}
	mounted = map[string]bool{}
	for _, v := range offlineSpec(&legacy, policy).Volumes {
		mounted[v.Name] = true
	}
	if !mounted["legacy-workspace"] || !mounted["legacy-home"] {
		t.Fatalf("the spec did not follow the recorded names: %v", mounted)
	}

	// A row written before the columns existed still resolves to the
	// computed names rather than to empty volume names.
	old := *sess
	old.WorkspaceVolume, old.HomeVolume = "", ""
	cw, ch := volumeNames(sess.ID)
	if w, hm := sandboxVolumes(&old); w != cw || hm != ch {
		t.Fatalf("fallback = %s %s, want %s %s", w, hm, cw, ch)
	}
}
