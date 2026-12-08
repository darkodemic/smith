package images

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/darkodemic/smith/internal/imagelock"
	"github.com/darkodemic/smith/internal/ops"
)

// writeHelpers creates fake helper binaries and returns their paths by name.
func writeHelpers(t *testing.T, contents map[string]string) map[string]string {
	t.Helper()
	dir := t.TempDir()
	out := map[string]string{}
	for name, body := range contents {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
		out[name] = p
	}
	return out
}

func sha(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// pinnedLock is a fully resolved lock whose helper entry pins the given hashes.
func pinnedLock(t *testing.T, pins map[string]string) *imagelock.Lock {
	t.Helper()
	var b strings.Builder
	b.WriteString(`schema_version: 1
image:
  name: x
  tag: t
  base: {image: ubuntu:26.04, digest: sha256:0000000000000000000000000000000000000000000000000000000000000000}
components:
`)
	b.WriteString(RenderHelperPins(pins, "v9.9.9", "abc1234", "2026-09-22"))
	lock, err := imagelock.Parse([]byte(b.String()))
	if err != nil {
		t.Fatalf("lock with helper pins does not parse: %v\n%s", err, b.String())
	}
	if err := lock.Verify(); err != nil {
		t.Fatalf("lock with helper pins must be fully resolved: %v", err)
	}
	return lock
}

func TestHelperPinsHashTheFiles(t *testing.T) {
	bins := writeHelpers(t, map[string]string{"smith-connect": "one", "smith-session-init": "two"})
	pins, err := HelperPins(bins)
	if err != nil {
		t.Fatal(err)
	}
	if pins["smith-connect"] != sha("one") || pins["smith-session-init"] != sha("two") {
		t.Fatalf("pins = %v", pins)
	}
	bins["smith-fake-agent"] = filepath.Join(t.TempDir(), "absent")
	if _, err := HelperPins(bins); ops.CategoryOf(err) != ops.CategoryPrecondition {
		t.Fatalf("a missing helper must be a precondition failure, got %v", err)
	}
}

func TestRenderHelperPinsIsALockEntry(t *testing.T) {
	pins := map[string]string{"smith-session-init": sha("a"), "smith-connect": sha("b"), "smith-fake-agent": sha("c"), "smith-git-credential": sha("d")}
	lock := pinnedLock(t, pins)
	c, ok := lock.Components["smith-helpers"]
	if !ok {
		t.Fatal("rendered entry did not land under components.smith-helpers")
	}
	if c.Version != "v9.9.9" || c.PinnedOn != "2026-09-22" || !strings.Contains(c.Source, "abc1234") {
		t.Fatalf("component = %+v", c)
	}
	if len(c.Binaries) != 4 {
		t.Fatalf("binaries = %v", c.Binaries)
	}
	for name, want := range pins {
		if c.Binaries[name] != want {
			t.Errorf("%s = %q, want %q", name, c.Binaries[name], want)
		}
	}
	// The entry is rendered in name order so that two runs over the same
	// binaries produce the same text.
	out := RenderHelperPins(pins, "v9.9.9", "abc1234", "2026-09-22")
	order := []string{"smith-connect:", "smith-fake-agent:", "smith-git-credential:", "smith-session-init:"}
	last := -1
	for _, key := range order {
		i := strings.Index(out, key)
		if i < last {
			t.Fatalf("binaries are not sorted:\n%s", out)
		}
		last = i
	}
}

func TestBuildAcceptsHelpersThatMatchTheirPins(t *testing.T) {
	bins := writeHelpers(t, map[string]string{"smith-connect": "one", "smith-session-init": "two"})
	lock := pinnedLock(t, map[string]string{"smith-connect": sha("one"), "smith-session-init": sha("two")})
	var b fakeBuilder
	spec := Spec{Recipe: RecipeHeadless, Dir: buildContext(t), Tag: "t:1", Binaries: bins}
	if _, err := Build(context.Background(), &b, lock, spec); err != nil {
		t.Fatalf("matching helpers must build: %v", err)
	}
	if !b.seen {
		t.Fatal("the build did not reach the daemon")
	}
	if got, ok := b.args["UNPINNED"]; ok {
		t.Fatalf("a release build must not carry UNPINNED, got %q", got)
	}
}

func TestBuildRefusesAHelperThatDoesNotMatchItsPin(t *testing.T) {
	bins := writeHelpers(t, map[string]string{"smith-connect": "one", "smith-session-init": "changed"})
	lock := pinnedLock(t, map[string]string{"smith-connect": sha("one"), "smith-session-init": sha("two")})
	var b fakeBuilder
	spec := Spec{Recipe: RecipeHeadless, Dir: buildContext(t), Tag: "t:1", Binaries: bins}
	_, err := Build(context.Background(), &b, lock, spec)
	if ops.CategoryOf(err) != ops.CategoryPolicy {
		t.Fatalf("a mismatching helper must be refused as policy_denied, got %v", err)
	}
	if b.seen {
		t.Fatal("the refused build still reached the daemon")
	}
	if !strings.Contains(err.Error(), "smith-session-init") || strings.Contains(err.Error(), "smith-connect:") {
		t.Fatalf("the refusal must name only the mismatching helper: %v", err)
	}
	if !strings.Contains(err.Error(), sha("changed")) || !strings.Contains(err.Error(), sha("two")) {
		t.Fatalf("the refusal must show both hashes: %v", err)
	}

	// The development flag accepts the mismatch and records it on the image.
	spec.AllowUnpinnedHelpers = true
	if _, err := Build(context.Background(), &b, lock, spec); err != nil {
		t.Fatalf("a development build must accept the mismatch: %v", err)
	}
	if got := b.args["UNPINNED"]; got != helperPin+".binaries.smith-session-init" {
		t.Fatalf("UNPINNED = %q, want the mismatching helper's lock path", got)
	}
}

func TestBuildRefusesAHelperWithoutAPinOnceTheEntryIsResolved(t *testing.T) {
	bins := writeHelpers(t, map[string]string{"smith-connect": "one", "smith-fake-agent": "three"})
	lock := pinnedLock(t, map[string]string{"smith-connect": sha("one")})
	var b fakeBuilder
	spec := Spec{Recipe: RecipeHeadless, Dir: buildContext(t), Tag: "t:1", Binaries: bins}
	_, err := Build(context.Background(), &b, lock, spec)
	if ops.CategoryOf(err) != ops.CategoryPolicy || !strings.Contains(err.Error(), "smith-fake-agent: no pin") {
		t.Fatalf("an unpinned helper must be refused and named: %v", err)
	}
	spec.AllowUnpinnedHelpers = true
	if _, err := Build(context.Background(), &b, lock, spec); err != nil {
		t.Fatal(err)
	}
	if got := b.args["UNPINNED"]; got != helperPin+".binaries.smith-fake-agent" {
		t.Fatalf("UNPINNED = %q", got)
	}
}

func TestBuildIgnoresPinsForHelpersTheRecipeDoesNotShip(t *testing.T) {
	bins := writeHelpers(t, map[string]string{"smith-connect": "one"})
	lock := pinnedLock(t, map[string]string{"smith-connect": sha("one"), "smith-volume-init": sha("legacy")})
	var b fakeBuilder
	if _, err := Build(context.Background(), &b, lock, Spec{Recipe: RecipeHeadless, Dir: buildContext(t), Tag: "t:1", Binaries: bins}); err != nil {
		t.Fatalf("an extra pin in the lock must not refuse the build: %v", err)
	}
}

func TestBuildWithoutHelpersNeedsNoHelperPins(t *testing.T) {
	// A lock whose helper entry is resolved but empty, and a spec that ships
	// no helpers: nothing to compare, the build proceeds.
	lock := pinnedLock(t, map[string]string{})
	var b fakeBuilder
	if _, err := Build(context.Background(), &b, lock, Spec{Recipe: RecipeHeadless, Dir: buildContext(t), Tag: "t:1"}); err != nil {
		t.Fatal(err)
	}
	// With helpers but no pins at all, the resolved entry is a lie and the
	// release build is refused.
	bins := writeHelpers(t, map[string]string{"smith-connect": "one"})
	if _, err := Build(context.Background(), &b, lock, Spec{Recipe: RecipeHeadless, Dir: buildContext(t), Tag: "t:1", Binaries: bins}); ops.CategoryOf(err) != ops.CategoryPolicy {
		t.Fatalf("helpers without any pin must be refused: %v", err)
	}
}

func TestPendingHelperEntrySkipsHashVerification(t *testing.T) {
	// While the entry is PIN_REQUIRED, the development exception applies and
	// there is nothing to compare against; the label names the pending path.
	lock, err := imagelock.Parse([]byte(`schema_version: 1
image:
  name: x
  tag: t
  base: {image: ubuntu:26.04, digest: sha256:0000000000000000000000000000000000000000000000000000000000000000}
components:
  smith-helpers: {version: PIN_REQUIRED}
`))
	if err != nil {
		t.Fatal(err)
	}
	bins := writeHelpers(t, map[string]string{"smith-connect": "one"})
	var b fakeBuilder
	spec := Spec{Recipe: RecipeHeadless, Dir: buildContext(t), Tag: "t:1", Binaries: bins, AllowUnpinnedHelpers: true}
	if _, err := Build(context.Background(), &b, lock, spec); err != nil {
		t.Fatal(err)
	}
	if got := b.args["UNPINNED"]; got != helperPin+".version" {
		t.Fatalf("UNPINNED = %q", got)
	}
}
