package imagelock

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/darkodemic/smith/internal/ops"
)

func repoLock(t *testing.T) *Lock {
	t.Helper()
	path := filepath.Join("..", "..", "images", "versions.lock.yaml")
	if _, err := os.Stat(path); err != nil {
		t.Skipf("repo lock not present: %v", err)
	}
	lock, err := Load(path)
	if err != nil {
		t.Fatalf("Load(repo lock) error: %v", err)
	}
	return lock
}

func TestRepoLockParsesAndPinsHerdr(t *testing.T) {
	lock := repoLock(t)
	h, ok := lock.Components["herdr"]
	if !ok {
		t.Fatal("herdr component missing")
	}
	if h.Version != "0.9.5" || h.Protocol != 22 {
		t.Fatalf("herdr = %+v", h)
	}
	asset := h.Assets["linux-x86_64"]
	if len(asset.SHA256) != 64 || !strings.HasPrefix(asset.URL, "https://github.com/herdrdev/herdr/releases/download/v0.9.5/") {
		t.Fatalf("herdr linux asset = %+v", asset)
	}
	if err := lock.VerifyPrefix("components.herdr"); err != nil {
		t.Fatalf("herdr must be fully pinned: %v", err)
	}
}

// TestRepoLockIsFullyPinned holds the state a release needs (ADR-0042 D3):
// no entry of the repository lock is PIN_REQUIRED, and components.smith-helpers
// names the four image helpers by SHA-256. A release pull request replaces the
// checksums; a change that brings PIN_REQUIRED back fails here and not at a tag.
func TestRepoLockIsFullyPinned(t *testing.T) {
	lock := repoLock(t)
	if err := lock.Verify(); err != nil {
		t.Fatalf("Verify() = %v, want a lock without pending pins (%v)", err, lock.Pending())
	}
	helpers := lock.Components["smith-helpers"].Binaries
	want := []string{"smith-connect", "smith-fake-agent", "smith-git-credential", "smith-session-init"}
	if len(helpers) != len(want) {
		t.Fatalf("components.smith-helpers.binaries = %v, want exactly %v", helpers, want)
	}
	for _, name := range want {
		sum := helpers[name]
		if len(sum) != 64 || strings.Trim(sum, "0123456789abcdef") != "" {
			t.Errorf("components.smith-helpers.binaries.%s = %q, want a SHA-256 in lower-case hex", name, sum)
		}
	}
}

func TestParseRejectsUnknownFieldsAndSchema(t *testing.T) {
	if _, err := Parse([]byte("schema_version: 1\nbogus: 1\n")); ops.CategoryOf(err) != ops.CategoryInvalidInput {
		t.Fatalf("unknown field: %v", err)
	}
	if _, err := Parse([]byte("schema_version: 2\n")); ops.CategoryOf(err) != ops.CategoryInvalidInput {
		t.Fatalf("schema version: %v", err)
	}
}

func TestFullyPinnedLockVerifies(t *testing.T) {
	lock, err := Parse([]byte(`schema_version: 1
generated: 2026-09-05
image:
  name: smith-runtime
  tag: t
  platform: linux/amd64
  base:
    image: ubuntu:26.04
    digest: sha256:0000
components:
  tool:
    version: "1.0"
    sha256: abcd
`))
	if err != nil {
		t.Fatal(err)
	}
	if err := lock.Verify(); err != nil {
		t.Fatalf("Verify() = %v", err)
	}
	if len(lock.Pending()) != 0 {
		t.Fatalf("Pending() = %v", lock.Pending())
	}
}

func TestPendingPathsIncludeNestedAndSequences(t *testing.T) {
	lock, err := Parse([]byte("schema_version: 1\ncomponents:\n  a:\n    version: PIN_REQUIRED\n    contents: [x, PIN_REQUIRED]\n"))
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Join(lock.Pending(), ",")
	if got != "components.a.contents[1],components.a.version" {
		t.Fatalf("Pending() = %q", got)
	}
}

func TestHostAssetPicksThisPlatformOrReportsItsAbsence(t *testing.T) {
	lock, err := Parse([]byte(`schema_version: 1
image:
  name: x
  tag: t
  base: {image: ubuntu:26.04, digest: sha256:0000000000000000000000000000000000000000000000000000000000000000}
components:
  herdr:
    version: "1"
    assets:
      linux-x86_64: {url: https://a/x86, sha256: aaaa}
      linux-aarch64: {url: https://a/arm, sha256: bbbb}
  lonely:
    version: "1"
    assets:
      linux-sparc64: {url: https://a/sparc, sha256: cccc}
`))
	if err != nil {
		t.Fatal(err)
	}
	key := HostAssetKey()
	if !strings.HasPrefix(key, "linux-") {
		t.Fatalf("asset key = %q", key)
	}
	a, ok := lock.Components["herdr"].HostAsset()
	switch key {
	case "linux-x86_64", "linux-aarch64":
		if !ok || a.URL == "" {
			t.Fatalf("herdr asset for %s missing: %+v %v", key, a, ok)
		}
	default:
		if ok {
			t.Fatalf("no asset should match %s", key)
		}
	}
	// A component without an asset for this platform must say so rather than
	// hand back another architecture's binary.
	if _, ok := lock.Components["lonely"].HostAsset(); ok && key != "linux-sparc64" {
		t.Fatal("an asset for another architecture was returned")
	}
}

func TestBinariesPinsParseAndReportPendingEntries(t *testing.T) {
	lock, err := Parse([]byte(`schema_version: 1
components:
  smith-helpers:
    version: "v0.2.0"
    binaries:
      smith-connect: aaaa
      smith-session-init: PIN_REQUIRED
`))
	if err != nil {
		t.Fatal(err)
	}
	c := lock.Components["smith-helpers"]
	if c.Binaries["smith-connect"] != "aaaa" || len(c.Binaries) != 2 {
		t.Fatalf("binaries = %v", c.Binaries)
	}
	if got := strings.Join(lock.Pending(), ","); got != "components.smith-helpers.binaries.smith-session-init" {
		t.Fatalf("Pending() = %q", got)
	}
	if err := lock.VerifyPrefix("components.smith-helpers"); ops.CategoryOf(err) != ops.CategoryPrecondition {
		t.Fatalf("VerifyPrefix must report the pending binary pin: %v", err)
	}
}

// apt_snapshot is a snapshot.ubuntu.com id or PIN_REQUIRED (T-0023).
func TestLockChecksTheAptSnapshotForm(t *testing.T) {
	head := "schema_version: 1\ngenerated: 2026-10-24\nimage:\n  name: smith-runtime\n  tag: t\n  platform: linux/amd64\n  base: {image: ubuntu:26.04, digest: sha256:0000}\n"
	lock, err := Parse([]byte(head + "  apt_snapshot: \"20261024T000000Z\"\n"))
	if err != nil || lock.Image.AptSnapshot != "20261024T000000Z" {
		t.Fatalf("snapshot id: %v %+v", err, lock)
	}
	if _, err := Parse([]byte(head + "  apt_snapshot: 2026-10-24\n")); err == nil {
		t.Fatal("a date in another form was accepted")
	}
	pending, err := Parse([]byte(head + "  apt_snapshot: PIN_REQUIRED\n"))
	if err != nil || len(pending.Pending()) != 1 || pending.Pending()[0] != "image.apt_snapshot" {
		t.Fatalf("pending snapshot: %v %v", err, pending.Pending())
	}
	if lock, err := Parse([]byte(head)); err != nil || lock.Image.AptSnapshot != "" {
		t.Fatalf("a lock without a snapshot must still parse: %v", err)
	}
}
