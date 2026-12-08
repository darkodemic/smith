package sandbox

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/darkodemic/smith/internal/agent"
	fakeagent "github.com/darkodemic/smith/internal/agent/fake"
	"github.com/darkodemic/smith/internal/backend"
)

type fullBuildFake struct {
	*refreshedFake
	builds []backend.ImageInfo
}

func (f *fullBuildFake) UntaggedFullBuilds(context.Context) ([]backend.ImageInfo, error) {
	return f.builds, nil
}

// T-0018: gc lists the full builds that lost their tag to a newer import,
// keeps the newest of them, the one a tagged refresh was committed on and
// one a sandbox runs, and removes the rest with --apply.
func TestGCListsOldUntaggedFullBuilds(t *testing.T) {
	h := newHarness(t)
	one := h.create("one") // pins sha256:img
	t0 := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
	wrapped := &fullBuildFake{
		refreshedFake: &refreshedFake{Backend: h.be, images: []backend.ImageInfo{
			{ID: "sha256:refreshed", Tags: []string{"smith-runtime:v1"}, RefreshOf: "sha256:base-of-tag"},
		}},
		builds: []backend.ImageInfo{
			{ID: "sha256:img", Created: t0},                             // a sandbox runs it
			{ID: "sha256:base-of-tag", Created: t0.Add(24 * time.Hour)}, // the tagged refresh sits on it
			{ID: "sha256:newest", Created: t0.Add(72 * time.Hour)},      // the way back: kept
			{ID: "sha256:old-a", Created: t0.Add(48 * time.Hour)},       // goes
			{ID: "sha256:old-b", Created: t0.Add(-24 * time.Hour)},      // goes
		},
	}
	svc, err := New(Options{Store: h.st, Backend: wrapped, Adapters: map[string]agent.Adapter{"fake": fakeagent.New()}, Config: h.cfg,
		Holder: "test-daemon", AgentStopGrace: 60 * time.Millisecond, PollInterval: 5 * time.Millisecond, StopGrace: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	plan, err := svc.GC(h.ctx, OpContext{}, GCOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var images []string
	for _, it := range plan.Items {
		if it.Kind == "image" {
			images = append(images, it.Name)
		}
	}
	if len(images) != 2 || images[0] != "sha256:old-a" || images[1] != "sha256:old-b" {
		t.Fatalf("gc plan images = %v", images)
	}
	// What stays is listed too, each with its reason.
	kept := map[string]GCItem{}
	for _, it := range plan.Kept {
		kept[it.Name] = it
	}
	if len(kept) != 4 || kept["sha256:img"].SandboxID != one.Sandbox.ID || !strings.Contains(kept["sha256:img"].Reason, "sandbox one runs") ||
		!strings.Contains(kept["sha256:newest"].Reason, "way back") || !strings.Contains(kept["sha256:base-of-tag"].Reason, "committed on it") ||
		!strings.Contains(kept["sha256:refreshed"].Reason, "smith-runtime:v1") {
		t.Fatalf("kept = %+v", plan.Kept)
	}
	if _, err := svc.GC(h.ctx, OpContext{}, GCOptions{Apply: true}); err != nil {
		t.Fatal(err)
	}
	if len(wrapped.removed) != 2 || wrapped.removed[0] != "sha256:old-a" || wrapped.removed[1] != "sha256:old-b" {
		t.Fatalf("removed = %v", wrapped.removed)
	}
}

// A row marked DELETED is a purge that did not finish; its image pin must
// not keep an image (the reference host 2026-10-24: two old full builds stayed for such
// rows).
func TestGCIgnoresThePinsOfDeletedSandboxes(t *testing.T) {
	h := newHarness(t)
	created := h.create("gone") // pins sha256:img
	t0 := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
	wrapped := &fullBuildFake{
		refreshedFake: &refreshedFake{Backend: h.be, images: []backend.ImageInfo{
			{ID: "sha256:img", RefreshOf: "sha256:base"},
		}},
		builds: []backend.ImageInfo{
			{ID: "sha256:base", Created: t0},
			{ID: "sha256:newest", Created: t0.Add(72 * time.Hour)},
		},
	}
	svc, err := New(Options{Store: h.st, Backend: wrapped, Adapters: map[string]agent.Adapter{"fake": fakeagent.New()}, Config: h.cfg,
		Holder: "test-daemon", AgentStopGrace: 60 * time.Millisecond, PollInterval: 5 * time.Millisecond, StopGrace: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	images := func() []string {
		plan, err := svc.GC(h.ctx, OpContext{}, GCOptions{})
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, it := range plan.Items {
			if it.Kind == "image" {
				out = append(out, it.Name)
			}
		}
		return out
	}
	if got := images(); len(got) != 0 {
		t.Fatalf("a live sandbox pins the refreshed image and so its base: %v", got)
	}
	sess, err := h.st.GetSandbox(h.ctx, created.Sandbox.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.setRuntimeState(h.ctx, sess, RuntimeDeleted, ptr(RuntimeDeleted)); err != nil {
		t.Fatal(err)
	}
	if got := images(); len(got) != 2 || got[0] != "sha256:img" || got[1] != "sha256:base" {
		t.Fatalf("after the purge mark the pin must not hold: %v", got)
	}
}
