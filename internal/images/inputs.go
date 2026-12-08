package images

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"sort"
	"strings"

	"github.com/darkodemic/smith/internal/ops"
)

// InputsLabel names the image label that holds the digest over everything
// a full build is made of (T-0003). `smith install` compares it with what
// the build would get now and builds again when they differ. Each part has
// its own label, InputsLabel + "." + part, so that install can say what
// changed. A refreshed image (ADR-0027) is a layer committed on the full
// build and inherits these labels unchanged, so they keep describing the
// full build under it.
const InputsLabel = "smith.image.inputs"

// The parts of the inputs, in the order install names them.
const (
	// PartBase is the base image with its digest.
	PartBase = "base"
	// PartComponents is the URL, SHA-256 and version of each pinned
	// component and the apt snapshot: every build argument but the base
	// image and UNPINNED.
	PartComponents = "components"
	// PartHelpers is the helper binaries under context/bin/, and UNPINNED,
	// which names the helpers that differ from their pins.
	PartHelpers = "helpers"
	// PartRecipe is the recipe's own files: Dockerfile, settings, seed.
	PartRecipe = "recipe"
)

// InputParts lists the parts in the order install names them.
var InputParts = []string{PartBase, PartComponents, PartHelpers, PartRecipe}

// Inputs are the digests of what a full build is made of. The packages the
// recipe installs with apt follow the archive snapshot the lock names
// (APT_SNAPSHOT, T-0023), which is one of the components.
type Inputs struct {
	// Digest covers the recipe name and every part.
	Digest string `json:"digest"`
	// Parts maps each of InputParts to its own digest.
	Parts map[string]string `json:"parts"`
}

// ComputeInputs hashes exactly what a build sends to the daemon: the recipe
// name, the build arguments and the context tar. Files are hashed by name,
// mode and content, so the tar's own framing does not matter.
func ComputeInputs(recipe string, args map[string]string, contextTar []byte) (Inputs, error) {
	base := sha256.New()
	fmt.Fprintf(base, "BASE_IMAGE=%s\n", args["BASE_IMAGE"])
	keys := make([]string, 0, len(args))
	for k := range args {
		if k != "BASE_IMAGE" && k != "UNPINNED" {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	components := sha256.New()
	for _, k := range keys {
		fmt.Fprintf(components, "%s=%s\n", k, args[k])
	}
	helpers, files := sha256.New(), sha256.New()
	fmt.Fprintf(helpers, "UNPINNED=%s\n", args["UNPINNED"])
	tr := tar.NewReader(bytes.NewReader(contextTar))
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return Inputs{}, ops.Wrap(ops.CategoryInternal, err, "cannot read the build context")
		}
		content := sha256.New()
		if _, err := io.Copy(content, tr); err != nil { //nolint:gosec // G110: the read is bounded by a size limit checked above
			return Inputs{}, ops.Wrap(ops.CategoryInternal, err, "cannot read "+hdr.Name+" from the build context")
		}
		part := files
		if strings.HasPrefix(hdr.Name, "context/bin/") {
			part = helpers
		}
		fmt.Fprintf(part, "%s %o %x\n", hdr.Name, hdr.Mode, content.Sum(nil))
	}
	in := Inputs{Parts: map[string]string{
		PartBase:       digest(base.Sum(nil)),
		PartComponents: digest(components.Sum(nil)),
		PartHelpers:    digest(helpers.Sum(nil)),
		PartRecipe:     digest(files.Sum(nil)),
	}}
	all := sha256.New()
	fmt.Fprintf(all, "%s v1\nrecipe-name %s\n", InputsLabel, recipe)
	for _, p := range InputParts {
		fmt.Fprintf(all, "%s %s\n", p, in.Parts[p])
	}
	in.Digest = digest(all.Sum(nil))
	return in, nil
}

func digest(sum []byte) string { return "sha256:" + hex.EncodeToString(sum) }

// Labels are the image labels that record the inputs.
func (in Inputs) Labels() map[string]string {
	out := map[string]string{InputsLabel: in.Digest}
	for p, d := range in.Parts {
		out[InputsLabel+"."+p] = d
	}
	return out
}

// InputsFromLabels reads the inputs back from an image's labels. ok is
// false for an image built before images recorded them.
func InputsFromLabels(labels map[string]string) (in Inputs, ok bool) {
	in.Digest = labels[InputsLabel]
	if in.Digest == "" {
		return Inputs{}, false
	}
	in.Parts = map[string]string{}
	for k, v := range labels {
		if p, found := strings.CutPrefix(k, InputsLabel+"."); found {
			in.Parts[p] = v
		}
	}
	return in, true
}

// Changed names the parts whose digest differs from was, in the order of
// InputParts. It is empty when the digests match, and also when they
// differ only in something the parts do not show (the recipe name).
func (in Inputs) Changed(was Inputs) []string {
	if in.Digest == was.Digest {
		return nil
	}
	var out []string
	for _, p := range InputParts {
		if in.Parts[p] != was.Parts[p] {
			out = append(out, p)
		}
	}
	return out
}

// InputsReport is what `smith-imagebuild --print-inputs` prints as JSON:
// the inputs a build of the recipe would record, without building.
type InputsReport struct {
	Recipe string `json:"recipe"`
	Tag    string `json:"tag"`
	Inputs Inputs `json:"inputs"`
	// Refused is why a build with the same flags would be refused by the
	// pin policy although --allow-unpinned-helpers would let it run; the
	// inputs are then those of that development build.
	Refused string `json:"refused,omitempty"`
}
