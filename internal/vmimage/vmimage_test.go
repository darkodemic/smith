package vmimage

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/darkodemic/smith/images"
	"github.com/darkodemic/smith/internal/config"
	"github.com/darkodemic/smith/internal/imagelock"
	internalimages "github.com/darkodemic/smith/internal/images"
	"github.com/darkodemic/smith/internal/ops"
)

func repoLock(t *testing.T) *imagelock.Lock {
	t.Helper()
	path := filepath.Join("..", "..", "images", "versions.lock.yaml")
	lock, err := imagelock.Load(path)
	if err != nil {
		t.Skipf("repo lock not present: %v", err)
	}
	return lock
}

func TestUserDataRendersFromTheRepoLock(t *testing.T) {
	lock := repoLock(t)
	data, err := RenderUserData(lock, filepath.Join("..", "..", "images", "vm"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	for _, want := range []string{
		"#cloud-config",
		"https://snapshot.ubuntu.com/ubuntu/" + lock.Image.AptSnapshot,
		"deb [arch=amd64 signed-by=$KEY_FILE] " + lock.Components["docker-ce"].Repo,
		`[docker-ce, "` + lock.Components["docker-ce"].Version + `"]`,
		"        -----BEGIN PGP PUBLIC KEY BLOCK-----",
		lock.Components["mise"].URL,
		lock.Components["gh"].SHA256,
		Marker,
		"mode: poweroff",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("rendered user-data lacks %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "<no value>") || strings.Contains(text, "{{") {
		t.Fatal("rendered user-data has unrendered template parts")
	}
}

func TestVMBuildArgsAndEmbeddedKeysMatchTheLock(t *testing.T) {
	lock := repoLock(t)
	args, err := internalimages.BuildArgs(lock, internalimages.RecipeVM)
	if err != nil {
		t.Fatal(err)
	}
	if err := checkKeyFingerprint(images.UbuntuCloudImageSigningKey, args["BASE_KEY_FINGERPRINT"], "ubuntu key"); err != nil {
		t.Fatal(err)
	}
	if err := checkKeyFingerprint(images.DockerAptKey, args["DOCKER_KEY_FINGERPRINT"], "docker key"); err != nil {
		t.Fatal(err)
	}
	if err := checkKeyFingerprint(images.DockerAptKey, args["BASE_KEY_FINGERPRINT"], "swapped"); ops.CategoryOf(err) != ops.CategoryPolicy {
		t.Fatalf("a key with another fingerprint must be refused: %v", err)
	}
	if args["BASE_SERIAL"] == "" || args["BASE_URL"] == "" || args["DOCKER_VERSION"] == "" {
		t.Fatalf("args = %v", args)
	}
}

func fakeImage(t *testing.T, dir, tag string, rootfs []byte) Manifest {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(dir, SeedDir, ".config"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, RootfsName), rootfs, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, SeedDir, ".zshrc"), []byte("# seed\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, SeedDir, ".config", "x.toml"), []byte("a=1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(rootfs)
	m := Manifest{SchemaVersion: SchemaVersion, Recipe: internalimages.RecipeVM, Tag: tag, Digest: "sha256:" + hex.EncodeToString(sum[:]),
		Size: int64(len(rootfs)), BuiltAt: time.Now().UTC().Truncate(time.Second), BaseSerial: "20261016", BaseSHA256: strings.Repeat("a", 64),
		Components: map[string]string{"docker-ce": "5:29.9.3"}, Inputs: internalimages.Inputs{Digest: "sha256:" + strings.Repeat("b", 64), Parts: map[string]string{}}}
	if err := m.Write(dir); err != nil {
		t.Fatal(err)
	}
	return m
}

func TestBundleImportResolveRoundTrip(t *testing.T) {
	ctx := context.Background()
	src := filepath.Join(t.TempDir(), "build")
	m := fakeImage(t, src, "smith-runtime-vm:test", []byte("not really a qcow2 but bytes enough"))
	var bundle bytes.Buffer
	if err := Bundle(src, &bundle); err != nil {
		t.Fatal(err)
	}
	store := Store{Dir: filepath.Join(t.TempDir(), "images", "vm")}
	var lines []string
	im, present, err := store.Import(ctx, bytes.NewReader(bundle.Bytes()), func(l string) { lines = append(lines, l) })
	if err != nil || present {
		t.Fatalf("import: %+v, present=%v, %v", im, present, err)
	}
	if im.Manifest.Digest != m.Digest || filepath.Base(im.Dir) != m.DigestHex() {
		t.Fatalf("stored as %+v", im)
	}
	if data, err := os.ReadFile(filepath.Join(im.Seed(), ".config", "x.toml")); err != nil || string(data) != "a=1\n" {
		t.Fatalf("seed not stored: %q, %v", data, err)
	}
	if len(lines) < 3 {
		t.Fatalf("progress lines = %v", lines)
	}
	// A second import of the same image is reported as present, not stored twice.
	if _, present, err := store.Import(ctx, bytes.NewReader(bundle.Bytes()), nil); err != nil || !present {
		t.Fatalf("second import: present=%v, %v", present, err)
	}
	if entries, _ := os.ReadDir(store.Dir); len(entries) != 1 {
		t.Fatalf("store holds %d entries, want 1", len(entries))
	}
	for _, ref := range []string{"smith-runtime-vm:test", m.Digest, m.DigestHex()} {
		got, err := store.Resolve(ctx, ref)
		if err != nil || got.Manifest.Digest != m.Digest {
			t.Fatalf("Resolve(%s) = %+v, %v", ref, got, err)
		}
	}
	if _, err := store.Resolve(ctx, "smith-runtime-vm:other"); ops.CategoryOf(err) != ops.CategoryNotFound {
		t.Fatalf("unknown tag: %v", err)
	}
	all, err := store.List(ctx)
	if err != nil || len(all) != 1 || all[0].Rootfs() != filepath.Join(im.Dir, RootfsName) {
		t.Fatalf("List = %+v, %v", all, err)
	}
	if err := store.Remove(ctx, m.Digest); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Resolve(ctx, m.Digest); ops.CategoryOf(err) != ops.CategoryNotFound {
		t.Fatalf("after Remove: %v", err)
	}
}

func TestImportRefusesACorruptOrUnsafeBundle(t *testing.T) {
	ctx := context.Background()
	src := filepath.Join(t.TempDir(), "build")
	fakeImage(t, src, "smith-runtime-vm:test", []byte("rootfs bytes"))
	// Corrupt: the root disk changes after the manifest was written.
	if err := os.WriteFile(filepath.Join(src, RootfsName), []byte("rootfs bytes!"), 0o644); err != nil {
		t.Fatal(err)
	}
	var bundle bytes.Buffer
	if err := Bundle(src, &bundle); err != nil {
		t.Fatal(err)
	}
	store := Store{Dir: filepath.Join(t.TempDir(), "vm")}
	if _, _, err := store.Import(ctx, bytes.NewReader(bundle.Bytes()), nil); ops.CategoryOf(err) != ops.CategoryInvalidInput {
		t.Fatalf("a root disk that does not match its manifest must be refused: %v", err)
	}
	if entries, _ := os.ReadDir(store.Dir); len(entries) != 0 {
		t.Fatalf("a refused import must leave nothing behind: %v", entries)
	}
	// Not a tar stream at all.
	if _, _, err := store.Import(ctx, strings.NewReader("garbage"), nil); ops.CategoryOf(err) != ops.CategoryInvalidInput {
		t.Fatalf("garbage: %v", err)
	}
	// A manifest with another recipe does not validate.
	if _, err := ParseManifest([]byte(`{"schema_version":1,"recipe":"interactive","tag":"x","digest":"sha256:` + strings.Repeat("a", 64) + `","size":1,"inputs":{"digest":"sha256:x","parts":{}}}`)); ops.CategoryOf(err) != ops.CategoryInvalidInput {
		t.Fatalf("recipe: %v", err)
	}
}

// TestGuestImageNamesTheTerminalsItRuns (ADR-0038 D9): the recipe links
// both terminal servers, and a manifest written before the field existed
// answers for Herdr TUI only.
func TestGuestImageNamesTheTerminalsItRuns(t *testing.T) {
	older := Manifest{}
	if !older.RunsTerminal("") || !older.RunsTerminal(config.TerminalHerdrTUI) || older.RunsTerminal(config.TerminalHerdrCore) {
		t.Fatal("an older guest image runs Herdr TUI only")
	}
	built := Manifest{Terminals: config.TerminalProviders()}
	if !built.RunsTerminal(config.TerminalHerdrCore) || !built.RunsTerminal(config.TerminalHerdrTUI) || built.RunsTerminal("tmux") {
		t.Fatalf("a guest image built now = %v", built.Terminals)
	}
	data, err := RenderUserData(repoLock(t), filepath.Join("..", "..", "images", "vm"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"codex-code-mode-host herdr herdr-core; do ln -sfn /opt/smith-tools/$t /usr/local/bin/$t", "ln -sfn herdr-core /usr/local/bin/hc"} {
		if !strings.Contains(string(data), want) {
			t.Errorf("user-data lacks %q", want)
		}
	}
}
