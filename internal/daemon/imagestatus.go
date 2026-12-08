package daemon

import (
	"context"
	"strings"

	"github.com/darkodemic/smith/internal/backend"
	"github.com/darkodemic/smith/internal/controlapi"
	"github.com/darkodemic/smith/internal/imagerefresh"
	"github.com/darkodemic/smith/internal/images"
	"github.com/darkodemic/smith/internal/ops"
)

// maxImageRefBytes bounds the reference an image.status call may name; a
// real reference with a digest is well under it.
const maxImageRefBytes = 512

// imageStatus answers image.status: the container daemon first, then the
// guest image store of the VM backend, whose images carry their inputs in
// the manifest rather than in labels (ADR-0037 D2).
func (d *Daemon) imageStatus(ctx context.Context, ref string) (*controlapi.ImageStatusResult, error) {
	res, err := imageStatus(ctx, d.images, ref)
	if err != nil || res.Present {
		return res, err
	}
	im, err := d.vmImages.Resolve(ctx, ref)
	switch {
	case err == nil:
		return &controlapi.ImageStatusResult{Ref: ref, Present: true, Digest: im.Manifest.Digest, FullBuild: im.Manifest.Digest,
			Inputs: im.Manifest.Inputs.Labels(), Kind: controlapi.ImageKindVM}, nil
	case ops.CategoryOf(err) == ops.CategoryNotFound:
		return res, nil
	default:
		return nil, err
	}
}

// imageStatus reports whether ref resolves on the runtime account's daemon
// (ADR-0018 D9). It asks the backend the same question sandbox.create asks,
// so "present" means exactly that a sandbox with this image can be created.
// A missing image is an answer, not an error; the backend never pulls.
func imageStatus(ctx context.Context, be backend.Backend, ref string) (*controlapi.ImageStatusResult, error) {
	if ref == "" || len(ref) > maxImageRefBytes || strings.ContainsAny(ref, " \t\r\n\x00") {
		return nil, ops.New(ops.CategoryInvalidInput, "image.status needs one image reference without whitespace")
	}
	digest, err := be.ResolveImage(ctx, ref)
	switch {
	case err == nil:
		res := &controlapi.ImageStatusResult{Ref: ref, Present: true, Digest: digest}
		if labeler, ok := be.(backend.ImageLabeler); ok {
			if err := readFullBuild(ctx, labeler, res); err != nil {
				return nil, err
			}
		}
		return res, nil
	case ops.CategoryOf(err) == ops.CategoryNotFound:
		return &controlapi.ImageStatusResult{Ref: ref}, nil
	default:
		return nil, err
	}
}

// readFullBuild fills in the full build under res.Ref and the inputs its
// labels record, which `smith install` compares with what a build would
// get now (T-0003). A refreshed image names its full build. When that one
// is gone, the refreshed image's own labels still carry the inputs: the
// refresh commits a layer on the full build, and a commit keeps its labels.
// A reference that resolves but has no labels to read (the tag moved
// between the two lookups) leaves the full build unknown, which install
// treats as "keep the image"; any other backend failure is reported.
func readFullBuild(ctx context.Context, b backend.ImageLabeler, res *controlapi.ImageStatusResult) error {
	id, labels, err := b.ImageLabels(ctx, res.Ref)
	switch {
	case ops.CategoryOf(err) == ops.CategoryNotFound:
		return nil
	case err != nil:
		return err
	}
	res.FullBuild = id
	if base := labels[imagerefresh.LabelRefreshOf]; base != "" {
		res.FullBuild = base
		if _, baseLabels, err := b.ImageLabels(ctx, base); err == nil {
			labels = baseLabels
		}
	}
	for k, v := range labels {
		if k == images.InputsLabel || strings.HasPrefix(k, images.InputsLabel+".") {
			if res.Inputs == nil {
				res.Inputs = map[string]string{}
			}
			res.Inputs[k] = v
		}
	}
	return nil
}
