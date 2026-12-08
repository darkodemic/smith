package daemon

import (
	"context"
	"reflect"
	"testing"

	"github.com/darkodemic/smith/internal/backend/fake"
	"github.com/darkodemic/smith/internal/imagerefresh"
	"github.com/darkodemic/smith/internal/images"
	"github.com/darkodemic/smith/internal/ops"
)

func TestImageStatusTellsPresentFromMissingAndRefusesBadRefs(t *testing.T) {
	ctx := context.Background()
	be := fake.New()
	be.AddImage("smith-runtime:ubuntu-26.04-v1", "smith-runtime@sha256:abc")

	got, err := imageStatus(ctx, be, "smith-runtime:ubuntu-26.04-v1")
	if err != nil || !got.Present || got.Digest != "smith-runtime@sha256:abc" || got.Ref != "smith-runtime:ubuntu-26.04-v1" {
		t.Fatalf("present image: %+v %v", got, err)
	}
	got, err = imageStatus(ctx, be, "smith-runtime:other")
	if err != nil || got.Present || got.Digest != "" {
		t.Fatalf("a missing image is an answer, not an error: %+v %v", got, err)
	}
	for _, bad := range []string{"", "a b", "ref\n", string(make([]byte, maxImageRefBytes+1))} {
		if _, err := imageStatus(ctx, be, bad); ops.CategoryOf(err) != ops.CategoryInvalidInput {
			t.Fatalf("ref %q: err %v, want invalid_input", bad, err)
		}
	}
	// Any other backend failure is reported as it is.
	be.FailNext("ResolveImage", ops.New(ops.CategoryBackend, "daemon gone"))
	if _, err := imageStatus(ctx, be, "smith-runtime:ubuntu-26.04-v1"); ops.CategoryOf(err) != ops.CategoryBackend {
		t.Fatalf("backend failure: %v", err)
	}
}

func TestImageStatusReportsTheFullBuildAndItsInputs(t *testing.T) {
	ctx := context.Background()
	be := fake.New()
	ref := "smith-runtime:ubuntu-26.04-v1"
	inputs := map[string]string{images.InputsLabel: "sha256:in", images.InputsLabel + ".helpers": "sha256:h"}

	// A full build: its own ID and inputs; other labels stay out.
	be.AddImage(ref, "sha256:full")
	labels := map[string]string{"smith.component.herdr": "0.9.5"}
	for k, v := range inputs {
		labels[k] = v
	}
	be.SetImageLabels(ref, labels)
	got, err := imageStatus(ctx, be, ref)
	if err != nil || got.FullBuild != "sha256:full" || !reflect.DeepEqual(got.Inputs, inputs) {
		t.Fatalf("full build: %+v %v", got, err)
	}

	// A refreshed image: the full build it names, with that build's labels.
	be.AddImage(ref, "sha256:refreshed")
	be.SetImageLabels(ref, map[string]string{imagerefresh.LabelRefreshOf: "sha256:full", images.InputsLabel: "sha256:inherited"})
	got, err = imageStatus(ctx, be, ref)
	if err != nil || got.Digest != "sha256:refreshed" || got.FullBuild != "sha256:full" || !reflect.DeepEqual(got.Inputs, inputs) {
		t.Fatalf("refreshed image: %+v %v", got, err)
	}

	// The full build is gone: the refreshed image's inherited labels.
	be.RemoveImage("sha256:full")
	got, err = imageStatus(ctx, be, ref)
	if err != nil || got.FullBuild != "sha256:full" || got.Inputs[images.InputsLabel] != "sha256:inherited" {
		t.Fatalf("refreshed image without its full build: %+v %v", got, err)
	}

	// Labels that cannot be read for a reference that resolved: the full
	// build stays unknown; any other failure is reported.
	be.FailNext("ImageLabels", ops.New(ops.CategoryNotFound, "gone"))
	if got, err = imageStatus(ctx, be, ref); err != nil || !got.Present || got.FullBuild != "" {
		t.Fatalf("labels gone: %+v %v", got, err)
	}
	be.FailNext("ImageLabels", ops.New(ops.CategoryBackend, "daemon gone"))
	if _, err = imageStatus(ctx, be, ref); ops.CategoryOf(err) != ops.CategoryBackend {
		t.Fatalf("labels failure: %v", err)
	}

	// An image built before images recorded their inputs.
	be.AddImage("smith-runtime:old", "sha256:old")
	got, err = imageStatus(ctx, be, "smith-runtime:old")
	if err != nil || got.FullBuild != "sha256:old" || got.Inputs != nil {
		t.Fatalf("unlabelled image: %+v %v", got, err)
	}
}
