package images

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/darkodemic/smith/internal/imagelock"
	"github.com/darkodemic/smith/internal/ops"
)

// helperComponent is the lock component that pins the helper binaries built
// from this repository (components.smith-helpers). Unlike every other
// component it has no download URL: the release build hashes the binaries it
// ships and the pipeline compares the ones it is about to copy into the
// image against those hashes.
const helperComponent = "smith-helpers"

// SHA256File returns the lowercase hex SHA-256 of a file's content.
func SHA256File(path string) (string, error) {
	f, err := os.Open(filepath.Clean(path))
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// HelperPins hashes the helper binaries a build would copy into the image
// (name to local path, as in Spec.Binaries) and returns their SHA-256 by
// name, which is exactly what the lock records under
// components.smith-helpers.binaries.
func HelperPins(binaries map[string]string) (map[string]string, error) {
	pins := make(map[string]string, len(binaries))
	for name, path := range binaries {
		sum, err := SHA256File(path)
		if err != nil {
			return nil, ops.Wrap(ops.CategoryPrecondition, err, "cannot hash helper binary "+name)
		}
		pins[name] = sum
	}
	return pins, nil
}

// RenderHelperPins renders the components.smith-helpers entry of the lock
// with the given pins, indented for pasting under `components:`. Nothing
// rewrites the lock in place on purpose: the entry replaces PIN_REQUIRED in
// a diff the operator reviews, like every other pin in the file. version and
// commit identify the source tree the helpers were built from; pinnedOn is
// the date the pins were recorded.
func RenderHelperPins(pins map[string]string, version, commit, pinnedOn string) string {
	names := make([]string, 0, len(pins))
	for name := range pins {
		names = append(names, name)
	}
	sort.Strings(names)
	var b strings.Builder
	b.WriteString("  smith-helpers:\n")
	b.WriteString("    # Helper binaries built from this repository and copied into /usr/local/libexec\n")
	b.WriteString("    # of the image. The release build records the tree they came from and the\n")
	b.WriteString("    # SHA-256 of each static binary; smith-imagebuild refuses a helper whose hash\n")
	b.WriteString("    # differs unless --allow-unpinned-helpers marks the image as a development build.\n")
	fmt.Fprintf(&b, "    version: %q\n", version)
	fmt.Fprintf(&b, "    source: built from this repository at commit %s with `task image-helpers` (CGO_ENABLED=0 go build -trimpath -buildvcs=false -ldflags \"-s -w\", linux/amd64)\n", commit)
	fmt.Fprintf(&b, "    pinned_on: %s\n", pinnedOn)
	b.WriteString("    binaries:\n")
	for _, name := range names {
		fmt.Fprintf(&b, "      %s: %s\n", name, pins[name])
	}
	return b.String()
}

// verifyHelpers compares each helper binary in spec.Binaries with the
// SHA-256 the lock pins for it. It applies only once components.smith-helpers
// is resolved; while the entry is still PIN_REQUIRED, checkPins treats it as
// the documented development exception and there is nothing to compare.
//
// A helper without a pin, or with a different hash, refuses the build. With
// AllowUnpinnedHelpers the build proceeds and the affected lock paths are
// returned so the image label records them: a development image built from
// modified helpers is then as visible on the image as one built before any
// pin existed. Pins for helpers the spec does not ship are not an error; the
// recipe decides which helpers it installs.
func verifyHelpers(lock *imagelock.Lock, spec Spec) ([]string, error) {
	if len(spec.Binaries) == 0 || lock.VerifyPrefix(helperPin) != nil {
		return nil, nil
	}
	pins := lock.Components[helperComponent].Binaries
	names := make([]string, 0, len(spec.Binaries))
	for name := range spec.Binaries {
		names = append(names, name)
	}
	sort.Strings(names)
	var gaps, problems []string
	for _, name := range names {
		got, err := SHA256File(spec.Binaries[name])
		if err != nil {
			return nil, ops.Wrap(ops.CategoryPrecondition, err, "helper binary missing: "+name).
				WithRemediation("build the helper binaries first (task image-helpers)")
		}
		want, pinned := pins[name]
		switch {
		case !pinned:
			problems = append(problems, name+": no pin under "+helperPin+".binaries")
		case !strings.EqualFold(got, want):
			problems = append(problems, fmt.Sprintf("%s: sha256 %s, the lock pins %s", name, got, want))
		default:
			continue
		}
		gaps = append(gaps, helperPin+".binaries."+name)
	}
	if len(problems) == 0 {
		return nil, nil
	}
	if !spec.AllowUnpinnedHelpers {
		return nil, ops.New(ops.CategoryPolicy, "helper binaries do not match the image lock:\n  - "+strings.Join(problems, "\n  - ")).
			WithRemediation("build the helpers from the pinned commit (task image-helpers) and point --helpers-dir at them; a development image may pass --allow-unpinned-helpers, which records the gap on the image")
	}
	return gaps, nil
}
