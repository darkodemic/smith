package images

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/darkodemic/smith/internal/imagelock"
)

// inputsFixture is a recipe directory, one helper and a lock that pins the
// helper, so that a build passes the pin policy without
// AllowUnpinnedHelpers.
type inputsFixture struct {
	dir, helper string
}

func newInputsFixture(t *testing.T) inputsFixture {
	t.Helper()
	f := inputsFixture{dir: t.TempDir(), helper: filepath.Join(t.TempDir(), "smith-session-init")}
	if err := os.WriteFile(filepath.Join(f.dir, "Dockerfile"), []byte("FROM scratch\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f.helper, []byte("helper v1"), 0o755); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f inputsFixture) spec() Spec {
	return Spec{Recipe: RecipeHeadless, Dir: f.dir, Tag: "t:1", Binaries: map[string]string{"smith-session-init": f.helper}}
}

// lock pins the base image and the helper's current content.
func (f inputsFixture) lock(t *testing.T, baseDigest string) *imagelock.Lock {
	t.Helper()
	sum, err := SHA256File(f.helper)
	if err != nil {
		t.Fatal(err)
	}
	lock, err := imagelock.Parse([]byte(`schema_version: 1
image:
  name: x
  tag: t
  base: {image: ubuntu:26.04, digest: ` + baseDigest + `}
components:
  smith-helpers:
    version: "1"
    binaries:
      smith-session-init: ` + sum + `
`))
	if err != nil {
		t.Fatal(err)
	}
	return lock
}

const (
	digestA = "sha256:1111111111111111111111111111111111111111111111111111111111111111"
	digestB = "sha256:2222222222222222222222222222222222222222222222222222222222222222"
)

func prepare(t *testing.T, lock *imagelock.Lock, spec Spec) Inputs {
	t.Helper()
	p, err := Prepare(lock, spec)
	if err != nil {
		t.Fatal(err)
	}
	return p.Inputs
}

func TestInputsChangeOnlyInThePartThatChanged(t *testing.T) {
	f := newInputsFixture(t)
	pinnedV1 := f.lock(t, digestA)
	first := prepare(t, pinnedV1, f.spec())
	if again := prepare(t, f.lock(t, digestA), f.spec()); !reflect.DeepEqual(first, again) {
		t.Fatalf("the same inputs must give the same digests: %+v vs %+v", first, again)
	}
	if len(first.Parts) != len(InputParts) {
		t.Fatalf("parts = %v", first.Parts)
	}

	// A new base image.
	base := prepare(t, f.lock(t, digestB), f.spec())
	if got := base.Changed(first); !reflect.DeepEqual(got, []string{PartBase}) {
		t.Fatalf("base change = %v", got)
	}

	// A changed helper; the development flag lets the build go on and
	// records the gap, which counts as part of the helpers.
	if err := os.WriteFile(f.helper, []byte("helper v2"), 0o755); err != nil {
		t.Fatal(err)
	}
	dev := f.spec()
	dev.AllowUnpinnedHelpers = true
	helper := prepare(t, pinnedV1, dev)
	if got := helper.Changed(first); !reflect.DeepEqual(got, []string{PartHelpers}) {
		t.Fatalf("helper change = %v", got)
	}
	// Pinned to the new helper, only the helper part differs.
	repinned := prepare(t, f.lock(t, digestA), f.spec())
	if got := repinned.Changed(first); !reflect.DeepEqual(got, []string{PartHelpers}) {
		t.Fatalf("repinned helper = %v", got)
	}

	// A changed recipe file.
	if err := os.WriteFile(filepath.Join(f.dir, "Dockerfile"), []byte("FROM scratch\nLABEL x=y\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	recipe := prepare(t, f.lock(t, digestA), f.spec())
	if got := recipe.Changed(repinned); !reflect.DeepEqual(got, []string{PartRecipe}) {
		t.Fatalf("recipe change = %v", got)
	}
	if got := recipe.Changed(recipe); got != nil {
		t.Fatalf("no change = %v", got)
	}
}

func TestInputsAreTheSameWithTheDevelopmentFlagWhenNothingIsUnpinned(t *testing.T) {
	// smith-imagebuild --print-inputs computes as if --allow-unpinned-helpers
	// were given; a build the policy accepts without it must agree.
	f := newInputsFixture(t)
	lock := f.lock(t, digestA)
	release := prepare(t, lock, f.spec())
	dev := f.spec()
	dev.AllowUnpinnedHelpers = true
	if got := prepare(t, lock, dev); got.Digest != release.Digest {
		t.Fatalf("development %s, release %s", got.Digest, release.Digest)
	}
}

func TestInputsRoundTripThroughLabels(t *testing.T) {
	f := newInputsFixture(t)
	in := prepare(t, f.lock(t, digestA), f.spec())
	labels := in.Labels()
	labels["smith.image.unpinned"] = ""
	labels["smith.component.herdr"] = "0.9.5"
	got, ok := InputsFromLabels(labels)
	if !ok || !reflect.DeepEqual(got, in) {
		t.Fatalf("round trip = %+v %v, want %+v", got, ok, in)
	}
	if _, ok := InputsFromLabels(map[string]string{"smith.image.recipe": "interactive"}); ok {
		t.Fatal("an image without the label has no inputs")
	}
	// An image whose labels carry only the digest still compares; every
	// part counts as changed.
	bare := Inputs{Digest: "sha256:old"}
	if got := in.Changed(bare); !reflect.DeepEqual(got, InputParts) {
		t.Fatalf("changed against a bare digest = %v", got)
	}
}

// Moving the apt snapshot is a change of the components input and of the
// digest, and of nothing else (T-0023).
func TestAptSnapshotIsAComponentsInput(t *testing.T) {
	fx := newInputsFixture(t)
	withSnapshot := func(id string) *imagelock.Lock {
		sum, err := SHA256File(fx.helper)
		if err != nil {
			t.Fatal(err)
		}
		lock, err := imagelock.Parse([]byte(`schema_version: 1
image:
  name: x
  tag: t
  base: {image: ubuntu:26.04, digest: ` + digestA + `}
  apt_snapshot: "` + id + `"
components:
  smith-helpers:
    version: "1"
    binaries:
      smith-session-init: ` + sum + `
`))
		if err != nil {
			t.Fatal(err)
		}
		return lock
	}
	a := prepare(t, withSnapshot("20261024T000000Z"), fx.spec())
	b := prepare(t, withSnapshot("20261101T000000Z"), fx.spec())
	if a.Digest == b.Digest || a.Parts[PartComponents] == b.Parts[PartComponents] {
		t.Fatalf("a moved snapshot must change the components input: %+v vs %+v", a, b)
	}
	for _, p := range []string{PartBase, PartHelpers, PartRecipe} {
		if a.Parts[p] != b.Parts[p] {
			t.Fatalf("part %s changed with the snapshot", p)
		}
	}
	// A lock without a snapshot builds from the live archive and says so
	// by sending no argument at all.
	args, err := BuildArgs(fx.lock(t, digestA), RecipeHeadless)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := args["APT_SNAPSHOT"]; ok {
		t.Fatalf("a lock without apt_snapshot must not send APT_SNAPSHOT: %v", args)
	}
}
