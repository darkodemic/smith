package images

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/darkodemic/smith/internal/config"
	"github.com/darkodemic/smith/internal/imagelock"
	"github.com/darkodemic/smith/internal/ops"
)

func repoLock(t *testing.T) *imagelock.Lock {
	t.Helper()
	lock, err := imagelock.Load(filepath.Join("..", "..", "images", "versions.lock.yaml"))
	if err != nil {
		t.Skipf("repo lock unavailable: %v", err)
	}
	return lock
}

func TestBuildArgsFromRepoLock(t *testing.T) {
	lock := repoLock(t)
	args, err := BuildArgs(lock, RecipeInteractive)
	if err != nil {
		t.Fatalf("interactive args: %v", err)
	}
	for _, k := range []string{"BASE_IMAGE", "HERDR_URL", "HERDR_SHA256", "HERDR_CORE_URL", "HERDR_CORE_SHA256", "HERDR_CORE_BINARY", "HERDR_CORE_VERSION", "CLAUDE_URL", "CLAUDE_SHA256", "CODEX_URL", "CODEX_SHA256", "CODEX_CODE_MODE_HOST_URL", "CODEX_CODE_MODE_HOST_SHA256", "CODEX_CODE_MODE_HOST_BINARY", "MISE_URL", "MISE_SHA256", "GH_URL", "GH_SHA256"} {
		if v := args[k]; v == "" || v == imagelock.PinRequired {
			t.Errorf("%s = %q", k, v)
		}
	}
	if !strings.HasPrefix(args["BASE_IMAGE"], "ubuntu:26.04@sha256:") {
		t.Fatalf("BASE_IMAGE = %q", args["BASE_IMAGE"])
	}
	// The apt snapshot reaches both recipes (T-0023).
	if args["APT_SNAPSHOT"] != lock.Image.AptSnapshot || !strings.HasSuffix(args["APT_SNAPSHOT"], "Z") {
		t.Fatalf("APT_SNAPSHOT = %q, lock has %q", args["APT_SNAPSHOT"], lock.Image.AptSnapshot)
	}
	headless, err := BuildArgs(lock, RecipeHeadless)
	if err != nil {
		t.Fatalf("headless args: %v", err)
	}
	if headless["APT_SNAPSHOT"] != lock.Image.AptSnapshot {
		t.Fatalf("headless APT_SNAPSHOT = %q", headless["APT_SNAPSHOT"])
	}
	if _, err := BuildArgs(lock, "bogus"); ops.CategoryOf(err) != ops.CategoryInvalidInput {
		t.Fatalf("bogus recipe: %v", err)
	}
}

func TestBuildArgsRefuseUnresolvedPins(t *testing.T) {
	lock, err := imagelock.Parse([]byte(`schema_version: 1
image:
  name: x
  tag: t
  base: {image: ubuntu:26.04, digest: PIN_REQUIRED}
components:
  herdr: {version: "1", assets: {linux-x86_64: {url: https://a, sha256: PIN_REQUIRED}}}
`))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := BuildArgs(lock, RecipeHeadless); ops.CategoryOf(err) != ops.CategoryPrecondition {
		t.Fatalf("base pin: %v", err)
	}
}

func TestContextTarIsDeterministicAndRefusesSymlinks(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "Dockerfile"), []byte("FROM scratch\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "context", "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "context", "bin", "stale"), []byte("old"), 0o755); err != nil {
		t.Fatal(err)
	}
	binDir := t.TempDir()
	helper := filepath.Join(binDir, "smith-connect")
	if err := os.WriteFile(helper, []byte("#!bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	spec := Spec{Recipe: RecipeHeadless, Dir: dir, Tag: "t", Binaries: map[string]string{"smith-connect": helper}}
	a, err := ContextTar(spec)
	if err != nil {
		t.Fatal(err)
	}
	b, err := ContextTar(spec)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(a, b) {
		t.Fatal("tar output must be deterministic")
	}
	names := map[string]int64{}
	tr := tar.NewReader(bytes.NewReader(a))
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		names[h.Name] = h.Mode
	}
	if names["Dockerfile"] != 0o644 || names["context/bin/smith-connect"] != 0o755 {
		t.Fatalf("entries = %v", names)
	}
	if _, ok := names["context/bin/stale"]; ok {
		t.Fatal("stale binaries on disk must not enter the context")
	}
	if _, err := ContextTar(Spec{Recipe: RecipeHeadless, Dir: dir, Binaries: map[string]string{"../evil": helper}}); ops.CategoryOf(err) != ops.CategoryInvalidInput {
		t.Fatalf("bad binary name: %v", err)
	}
	if err := os.Symlink("/etc/passwd", filepath.Join(dir, "link")); err == nil {
		if _, err := ContextTar(spec); ops.CategoryOf(err) != ops.CategoryPolicy {
			t.Fatalf("symlink must be refused, got %v", err)
		}
	}
}

// fakeBuilder records what a build would have sent to the daemon.
type fakeBuilder struct {
	tag    string
	args   map[string]string
	labels map[string]string
	seen   bool
}

func (b *fakeBuilder) BuildImage(_ context.Context, r io.Reader, tag string, args, labels map[string]string) (string, error) {
	if _, err := io.Copy(io.Discard, r); err != nil {
		return "", err
	}
	b.tag, b.args, b.labels, b.seen = tag, args, labels, true
	return "sha256:built", nil
}

// buildContext is a minimal recipe directory the pipeline can package.
func buildContext(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "Dockerfile"), []byte("FROM scratch\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestBuildRefusesUnresolvedPinsAndRecordsTheDevelopmentException(t *testing.T) {
	lock := repoLock(t)
	// The repository lock still carries components.smith-helpers as
	// PIN_REQUIRED, which is exactly the entry a development build may skip.
	pending := lock.Pending()
	if len(pending) == 0 {
		t.Skip("the repository lock is fully pinned; this test covers the unresolved case")
	}
	for _, p := range pending {
		if p != helperPin && !strings.HasPrefix(p, helperPin+".") {
			t.Skipf("the lock has an unrelated unresolved pin %s", p)
		}
	}
	spec := Spec{Recipe: RecipeHeadless, Dir: buildContext(t), Tag: "t:1"}

	// A release build is refused while any pin is unresolved.
	var b fakeBuilder
	_, err := Build(context.Background(), &b, lock, spec)
	if ops.CategoryOf(err) != ops.CategoryPrecondition {
		t.Fatalf("an unresolved pin must refuse the build: %v", err)
	}
	if b.seen {
		t.Fatal("the refused build still reached the daemon")
	}
	if !strings.Contains(err.Error(), helperPin) {
		t.Fatalf("the refusal must name the entry: %v", err)
	}

	// A development build proceeds and stamps the gap onto the image.
	spec.AllowUnpinnedHelpers = true
	if _, err := Build(context.Background(), &b, lock, spec); err != nil {
		t.Fatal(err)
	}
	if got := b.args["UNPINNED"]; !strings.Contains(got, helperPin) {
		t.Fatalf("UNPINNED = %q, want it to name %s", got, helperPin)
	}
	// The image records its inputs, the same ones Prepare computes.
	p, err := Prepare(lock, spec)
	if err != nil {
		t.Fatal(err)
	}
	if b.labels[InputsLabel] == "" || b.labels[InputsLabel] != p.Inputs.Digest || len(b.labels) != 1+len(InputParts) {
		t.Fatalf("labels = %v, prepared inputs %+v", b.labels, p.Inputs)
	}
}

func TestBuildRefusesAnUnrelatedUnresolvedPinEvenInDevelopment(t *testing.T) {
	lock, err := imagelock.Parse([]byte(`schema_version: 1
image:
  name: x
  tag: t
  base: {image: ubuntu:26.04, digest: sha256:0000000000000000000000000000000000000000000000000000000000000000}
components:
  smith-helpers: {version: PIN_REQUIRED}
  mise: {version: PIN_REQUIRED}
`))
	if err != nil {
		t.Fatal(err)
	}
	var b fakeBuilder
	spec := Spec{Recipe: RecipeHeadless, Dir: buildContext(t), Tag: "t:1", AllowUnpinnedHelpers: true}
	_, err = Build(context.Background(), &b, lock, spec)
	if ops.CategoryOf(err) != ops.CategoryPrecondition {
		t.Fatalf("an unrelated pin must still refuse the build: %v", err)
	}
	if strings.Contains(err.Error(), helperPin) {
		t.Fatalf("the allowed entry must not be listed as blocking: %v", err)
	}
	if b.seen {
		t.Fatal("the refused build still reached the daemon")
	}
}

func TestDefaultTagComesFromTheLock(t *testing.T) {
	lock := repoLock(t)
	// The interactive recipe carries the family tag the handover names as
	// the default image, so a default build and a default create agree.
	if got, want := DefaultTag(lock, RecipeInteractive), lock.Image.Name+":"+lock.Image.Tag; got != want {
		t.Fatalf("interactive tag = %q, want %q", got, want)
	}
	if got, want := DefaultTag(lock, RecipeHeadless), lock.Image.Name+"-headless:"+lock.Image.Tag; got != want {
		t.Fatalf("headless tag = %q, want %q", got, want)
	}
	if got := DefaultTag(lock, RecipeInteractive); got != config.Default().SandboxDefaults.Image {
		t.Fatalf("the default build tag %q does not match the default sandbox image %q",
			got, config.Default().SandboxDefaults.Image)
	}
}

// TestManagedSettingsArgIsTheRecipeFileDigest: the interactive recipe's
// managed settings file goes on the image as a label with its digest
// (T-0025); a recipe without the file sets no argument.
func TestManagedSettingsArgIsTheRecipeFileDigest(t *testing.T) {
	dir := t.TempDir()
	if got, err := managedSettingsArg(Spec{Recipe: RecipeInteractive, Dir: dir}); err != nil || got != "" {
		t.Fatalf("without the file = %q %v", got, err)
	}
	if err := os.WriteFile(filepath.Join(dir, ManagedSettingsFile), []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := managedSettingsArg(Spec{Recipe: RecipeInteractive, Dir: dir})
	sum := sha256.Sum256([]byte("{}\n"))
	if err != nil || got != "sha256:"+hex.EncodeToString(sum[:]) {
		t.Fatalf("with the file = %q %v", got, err)
	}
}
