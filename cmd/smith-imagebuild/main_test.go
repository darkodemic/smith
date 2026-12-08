package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/darkodemic/smith/internal/imagelock"
	"github.com/darkodemic/smith/internal/images"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/paths"
)

// packageMode switches internal/paths to the package layout for one test.
func packageMode(t *testing.T) {
	t.Helper()
	mode, data, libexec := paths.Mode, paths.Datadir, paths.Libexecdir
	t.Cleanup(func() { paths.Mode, paths.Datadir, paths.Libexecdir = mode, data, libexec })
	paths.Mode, paths.Datadir, paths.Libexecdir = paths.ModePackage, "/usr/share/smith", "/usr/lib/smith"
}

func TestDefaultsFollowTheInstallMode(t *testing.T) {
	if paths.Package() {
		t.Fatal("tests run a tarball build")
	}
	got := defaultsFor()
	want := defaults{lock: "images/versions.lock.yaml", contextDir: "images", helpersDir: "bin/linux-amd64"}
	if got != want {
		t.Fatalf("tarball defaults = %+v, want %+v", got, want)
	}
	packageMode(t)
	got = defaultsFor()
	want = defaults{lock: "/usr/share/smith/images/versions.lock.yaml", contextDir: "/usr/share/smith/images", helpersDir: "/usr/lib/smith/image"}
	if got != want {
		t.Fatalf("package defaults = %+v, want %+v", got, want)
	}
}

// writeHelperSet creates the four helper files (0755) in a fresh directory.
func writeHelperSet(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for _, name := range helperBinaries {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("#!"+name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestLocateHelpersAcceptsOnlyRegularExecutables(t *testing.T) {
	dir := writeHelperSet(t)
	found, missing, err := locateHelpers(dir, helperBinaries)
	if err != nil || len(missing) != 0 || len(found) != len(helperBinaries) {
		t.Fatalf("complete set: found=%v missing=%v err=%v", found, missing, err)
	}
	for _, name := range helperBinaries {
		if found[name] != filepath.Join(dir, name) {
			t.Fatalf("%s = %q", name, found[name])
		}
	}

	if err := os.Remove(filepath.Join(dir, "smith-connect")); err != nil {
		t.Fatal(err)
	}
	found, missing, err = locateHelpers(dir, helperBinaries)
	if err != nil || len(found) != 3 || strings.Join(missing, ",") != "smith-connect" {
		t.Fatalf("one absent: found=%v missing=%v err=%v", found, missing, err)
	}

	if err := os.Symlink(filepath.Join(dir, "smith-fake-agent"), filepath.Join(dir, "smith-connect")); err != nil {
		t.Fatal(err)
	}
	if _, _, err := locateHelpers(dir, helperBinaries); ops.CategoryOf(err) != ops.CategoryPolicy || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("a symlink must be refused as policy_denied: %v", err)
	}
	if err := os.Remove(filepath.Join(dir, "smith-connect")); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(dir, "smith-connect"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := locateHelpers(dir, helperBinaries); ops.CategoryOf(err) != ops.CategoryPrecondition || !strings.Contains(err.Error(), "not executable") {
		t.Fatalf("a non-executable file must be refused: %v", err)
	}
}

// harness wires fake dependencies and records what run performed.
type harness struct {
	stdout, stderr bytes.Buffer
	built          []string
	specs          []images.Spec
	endpoints      []string
	goAvailable    bool
	buildErr       error
}

func (h *harness) deps(t *testing.T) deps {
	t.Helper()
	return deps{
		stdout: &h.stdout,
		stderr: &h.stderr,
		goBuild: func(name, out string) error {
			h.built = append(h.built, name)
			return os.WriteFile(out, []byte("compiled "+name), 0o755)
		},
		sourceTree: inSourceTree,
		lookPath: func(file string) (string, error) {
			if file == "go" && h.goAvailable {
				return "/fake/go", nil
			}
			return "", errors.New("not found")
		},
		revision: func() string { return "v0.1.0-86-g5863435-dirty" },
		build: func(_ context.Context, endpoint string, _ *imagelock.Lock, spec images.Spec) (string, error) {
			h.endpoints = append(h.endpoints, endpoint)
			h.specs = append(h.specs, spec)
			if h.buildErr != nil {
				return "", h.buildErr
			}
			return "sha256:fake", nil
		},
		now: func() time.Time { return time.Date(2026, 9, 22, 12, 0, 0, 0, time.UTC) },
	}
}

// fixture is a context directory with a headless recipe and a lock whose
// helper entry is still PIN_REQUIRED, which is the repository's state.
func fixture(t *testing.T) (contextDir, lockPath string) {
	t.Helper()
	root := t.TempDir()
	contextDir = filepath.Join(root, "recipes")
	if err := os.MkdirAll(filepath.Join(contextDir, "headless", "context", "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(contextDir, "headless", "Dockerfile"), []byte("FROM scratch\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	lockPath = filepath.Join(root, "lock.yaml")
	lock := `schema_version: 1
image:
  name: smith-runtime
  tag: t1
  base: {image: ubuntu:26.04, digest: sha256:0000000000000000000000000000000000000000000000000000000000000000}
components:
  smith-helpers: {version: PIN_REQUIRED}
`
	if err := os.WriteFile(lockPath, []byte(lock), 0o644); err != nil {
		t.Fatal(err)
	}
	return contextDir, lockPath
}

func TestRunUsesPrebuiltHelpersAndNeverCompiles(t *testing.T) {
	contextDir, lockPath := fixture(t)
	helpers := writeHelperSet(t)
	h := &harness{goAvailable: true}
	code := run([]string{"--lock", lockPath, "--context-dir", contextDir, "--helpers-dir", helpers, "--allow-unpinned-helpers", "--docker-endpoint", "unix:///x.sock", "headless"}, h.deps(t))
	if code != 0 {
		t.Fatalf("exit %d\nstdout: %s\nstderr: %s", code, h.stdout.String(), h.stderr.String())
	}
	if len(h.built) != 0 {
		t.Fatalf("go build ran for %v although every helper was present", h.built)
	}
	if len(h.specs) != 1 {
		t.Fatalf("builds = %d", len(h.specs))
	}
	spec := h.specs[0]
	if spec.Recipe != "headless" || spec.Dir != filepath.Join(contextDir, "headless") || spec.Tag != "smith-runtime-headless:t1" || !spec.AllowUnpinnedHelpers {
		t.Fatalf("spec = %+v", spec)
	}
	for _, name := range helperBinaries {
		if spec.Binaries[name] != filepath.Join(helpers, name) {
			t.Fatalf("helper %s taken from %q, want %s", name, spec.Binaries[name], helpers)
		}
	}
	if h.endpoints[0] != "unix:///x.sock" {
		t.Fatalf("endpoint = %q", h.endpoints[0])
	}
	if !strings.Contains(h.stdout.String(), "using 4 prebuilt binaries from "+helpers) || !strings.Contains(h.stdout.String(), "built smith-runtime-headless:t1 as sha256:fake") {
		t.Fatalf("stdout = %q", h.stdout.String())
	}
}

// sourceTree makes the working directory the root of a source tree: an
// empty directory with a go.mod.
func sourceTree(t *testing.T) {
	t.Helper()
	t.Chdir(t.TempDir())
	if err := os.WriteFile("go.mod", []byte("module example.test/tree\n\ngo 1.27.4\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestRunCompilesTheWholeSetWhenOneHelperIsAbsentInTarballMode(t *testing.T) {
	contextDir, lockPath := fixture(t)
	sourceTree(t)
	helpers := writeHelperSet(t)
	if err := os.Remove(filepath.Join(helpers, "smith-git-credential")); err != nil {
		t.Fatal(err)
	}
	h := &harness{goAvailable: true}
	code := run([]string{"--lock", lockPath, "--context-dir", contextDir, "--helpers-dir", helpers, "--allow-unpinned-helpers", "headless"}, h.deps(t))
	if code != 0 {
		t.Fatalf("exit %d: %s", code, h.stderr.String())
	}
	if strings.Join(h.built, ",") != strings.Join(helperBinaries, ",") {
		t.Fatalf("compiled %v, want the whole set in order", h.built)
	}
	if len(h.specs) != 1 || h.specs[0].Binaries["smith-git-credential"] != filepath.Join(helpers, "smith-git-credential") {
		t.Fatalf("specs = %+v", h.specs)
	}
}

// sourceTreeHelpers makes the working directory a source tree whose default
// helper directory, bin/linux-amd64, holds a complete set left by an
// earlier build.
func sourceTreeHelpers(t *testing.T) string {
	t.Helper()
	sourceTree(t)
	return treeHelpers(t)
}

// treeHelpers fills bin/linux-amd64 of the working directory with a
// complete helper set.
func treeHelpers(t *testing.T) string {
	t.Helper()
	dir := filepath.Join("bin", "linux-amd64")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range helperBinaries {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("stale "+name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestRunCompilesTheTreeHelpersOnEveryBuild(t *testing.T) {
	contextDir, lockPath := fixture(t)
	dir := sourceTreeHelpers(t)
	h := &harness{goAvailable: true}
	code := run([]string{"--lock", lockPath, "--context-dir", contextDir, "--allow-unpinned-helpers", "headless"}, h.deps(t))
	if code != 0 {
		t.Fatalf("exit %d: %s", code, h.stderr.String())
	}
	// The complete set from an earlier build does not stop the compile
	// (T-0004): the image gets the tree's helpers.
	if strings.Join(h.built, ",") != strings.Join(helperBinaries, ",") {
		t.Fatalf("compiled %v, want the whole set although bin/linux-amd64 was full", h.built)
	}
	for _, name := range helperBinaries {
		data, err := os.ReadFile(h.specs[0].Binaries[name])
		if err != nil || string(data) != "compiled "+name {
			t.Fatalf("%s in the image is %q (%v), want the freshly compiled one", name, data, err)
		}
	}
	if want := "helpers: compiling " + strings.Join(helperBinaries, ", ") + " from the source tree at v0.1.0-86-g5863435-dirty into " + dir; !strings.Contains(h.stdout.String(), want) {
		t.Fatalf("stdout = %q, want %q", h.stdout.String(), want)
	}
}

func TestRunSkipGoBuildKeepsTheTreeHelpers(t *testing.T) {
	contextDir, lockPath := fixture(t)
	dir := sourceTreeHelpers(t)
	h := &harness{goAvailable: true}
	code := run([]string{"--lock", lockPath, "--context-dir", contextDir, "--skip-go-build", "--allow-unpinned-helpers", "headless"}, h.deps(t))
	if code != 0 || len(h.built) != 0 {
		t.Fatalf("exit %d built=%v: %s", code, h.built, h.stderr.String())
	}
	if h.specs[0].Binaries["smith-session-init"] != filepath.Join(dir, "smith-session-init") || !strings.Contains(h.stdout.String(), "using 4 prebuilt binaries from "+dir) {
		t.Fatalf("spec %+v stdout %q", h.specs[0], h.stdout.String())
	}
}

func TestRunRefusesTheTreeHelpersWithoutGo(t *testing.T) {
	contextDir, lockPath := fixture(t)
	sourceTreeHelpers(t)
	h := &harness{goAvailable: false}
	code := run([]string{"--lock", lockPath, "--context-dir", contextDir, "--allow-unpinned-helpers", "headless"}, h.deps(t))
	if code != ops.CategoryPrecondition.ExitCode() || len(h.built) != 0 || len(h.specs) != 0 {
		t.Fatalf("exit %d built=%v specs=%d", code, h.built, len(h.specs))
	}
	if msg := h.stderr.String(); !strings.Contains(msg, "no Go toolchain") || !strings.Contains(msg, "--skip-go-build") {
		t.Fatalf("stderr = %q", msg)
	}
}

// releaseTree makes the working directory an extracted release: the layout
// of a build tree, bin/linux-amd64 with the helpers the release shipped, and
// no go.mod.
func releaseTree(t *testing.T) string {
	t.Helper()
	t.Chdir(t.TempDir())
	return treeHelpers(t)
}

func TestRunUsesTheReleaseHelpersAndNeverCompiles(t *testing.T) {
	contextDir, lockPath := fixture(t)
	dir := releaseTree(t)
	// Go on PATH changes nothing: a release tree has nothing to compile from.
	for _, goAvailable := range []bool{false, true} {
		h := &harness{goAvailable: goAvailable}
		code := run([]string{"--lock", lockPath, "--context-dir", contextDir, "--allow-unpinned-helpers", "headless"}, h.deps(t))
		if code != 0 || len(h.built) != 0 {
			t.Fatalf("go=%v: exit %d built=%v: %s", goAvailable, code, h.built, h.stderr.String())
		}
		for _, name := range helperBinaries {
			data, err := os.ReadFile(h.specs[0].Binaries[name])
			if err != nil || string(data) != "stale "+name {
				t.Fatalf("go=%v: %s in the image is %q (%v), want the shipped file untouched", goAvailable, name, data, err)
			}
		}
		if want := "using 4 prebuilt binaries from " + dir + " (shipped with the release of smith "; !strings.Contains(h.stdout.String(), want) {
			t.Fatalf("go=%v: stdout = %q, want %q", goAvailable, h.stdout.String(), want)
		}
	}
}

func TestRunRefusesAnIncompleteReleaseTree(t *testing.T) {
	contextDir, lockPath := fixture(t)
	dir := releaseTree(t)
	if err := os.Remove(filepath.Join(dir, "smith-connect")); err != nil {
		t.Fatal(err)
	}
	h := &harness{goAvailable: true}
	code := run([]string{"--lock", lockPath, "--context-dir", contextDir, "--allow-unpinned-helpers", "headless"}, h.deps(t))
	if code != ops.CategoryPrecondition.ExitCode() || len(h.built) != 0 || len(h.specs) != 0 {
		t.Fatalf("exit %d built=%v specs=%d: %s", code, h.built, len(h.specs), h.stderr.String())
	}
	if msg := h.stderr.String(); !strings.Contains(msg, "smith-connect") || !strings.Contains(msg, "no go.mod") || !strings.Contains(msg, "extracted release") {
		t.Fatalf("stderr = %q", msg)
	}
}

func TestRunNeverCompilesOutsideASourceTree(t *testing.T) {
	contextDir, lockPath := fixture(t)
	releaseTree(t)
	helpers := writeHelperSet(t)
	if err := os.Remove(filepath.Join(helpers, "smith-connect")); err != nil {
		t.Fatal(err)
	}
	// An incomplete --helpers-dir is completed by a compile only in a
	// source tree; here `go build ./cmd/...` would have nothing to build.
	h := &harness{goAvailable: true}
	code := run([]string{"--lock", lockPath, "--context-dir", contextDir, "--helpers-dir", helpers, "--allow-unpinned-helpers", "headless"}, h.deps(t))
	if code != ops.CategoryPrecondition.ExitCode() || len(h.built) != 0 || len(h.specs) != 0 {
		t.Fatalf("exit %d built=%v specs=%d: %s", code, h.built, len(h.specs), h.stderr.String())
	}
	if msg := h.stderr.String(); !strings.Contains(msg, "smith-connect") || !strings.Contains(msg, "no go.mod") {
		t.Fatalf("stderr = %q", msg)
	}
}

func TestRunRefusesToCompileWithoutGo(t *testing.T) {
	contextDir, lockPath := fixture(t)
	sourceTree(t)
	helpers := writeHelperSet(t)
	if err := os.Remove(filepath.Join(helpers, "smith-connect")); err != nil {
		t.Fatal(err)
	}
	h := &harness{goAvailable: false}
	code := run([]string{"--lock", lockPath, "--context-dir", contextDir, "--helpers-dir", helpers, "--allow-unpinned-helpers", "headless"}, h.deps(t))
	if code != ops.CategoryPrecondition.ExitCode() {
		t.Fatalf("exit %d, want precondition_failed; stderr: %s", code, h.stderr.String())
	}
	if len(h.built) != 0 || len(h.specs) != 0 {
		t.Fatalf("built=%v specs=%d: nothing may run without the helpers", h.built, len(h.specs))
	}
	msg := h.stderr.String()
	if !strings.Contains(msg, "smith-connect") || !strings.Contains(msg, "no Go toolchain") || !strings.Contains(msg, "task image-helpers") {
		t.Fatalf("stderr = %q", msg)
	}
}

func TestRunNeverCompilesInPackageMode(t *testing.T) {
	packageMode(t)
	contextDir, lockPath := fixture(t)
	helpers := writeHelperSet(t)
	if err := os.Remove(filepath.Join(helpers, "smith-session-init")); err != nil {
		t.Fatal(err)
	}
	h := &harness{goAvailable: true}
	code := run([]string{"--lock", lockPath, "--context-dir", contextDir, "--helpers-dir", helpers, "--allow-unpinned-helpers", "headless"}, h.deps(t))
	if code != ops.CategoryPrecondition.ExitCode() {
		t.Fatalf("exit %d; stderr: %s", code, h.stderr.String())
	}
	if len(h.built) != 0 {
		t.Fatalf("go build ran in package mode for %v", h.built)
	}
	if !strings.Contains(h.stderr.String(), "/usr/lib/smith/image") {
		t.Fatalf("the refusal must name the package location: %s", h.stderr.String())
	}
}

func TestRunSkipGoBuildRefusesAMissingHelper(t *testing.T) {
	contextDir, lockPath := fixture(t)
	sourceTree(t)
	helpers := writeHelperSet(t)
	if err := os.Remove(filepath.Join(helpers, "smith-fake-agent")); err != nil {
		t.Fatal(err)
	}
	h := &harness{goAvailable: true}
	code := run([]string{"--lock", lockPath, "--context-dir", contextDir, "--helpers-dir", helpers, "--skip-go-build", "--allow-unpinned-helpers", "headless"}, h.deps(t))
	if code != ops.CategoryPrecondition.ExitCode() || len(h.built) != 0 {
		t.Fatalf("exit %d built=%v; stderr: %s", code, h.built, h.stderr.String())
	}
	if !strings.Contains(h.stderr.String(), "--skip-go-build") {
		t.Fatalf("stderr = %q", h.stderr.String())
	}
}

func TestRunRefusesBadRecipesAndMissingContext(t *testing.T) {
	contextDir, lockPath := fixture(t)
	helpers := writeHelperSet(t)
	for _, recipe := range []string{"../headless", "a/b", ".hidden"} {
		h := &harness{}
		if code := run([]string{"--lock", lockPath, "--context-dir", contextDir, "--helpers-dir", helpers, recipe}, h.deps(t)); code != 2 {
			t.Fatalf("recipe %q: exit %d, want 2", recipe, code)
		}
	}
	h := &harness{}
	code := run([]string{"--lock", lockPath, "--context-dir", contextDir, "--helpers-dir", helpers, "interactive"}, h.deps(t))
	if code != ops.CategoryNotFound.ExitCode() || !strings.Contains(h.stderr.String(), "--context-dir") {
		t.Fatalf("absent recipe dir: exit %d, stderr %q", code, h.stderr.String())
	}
	h = &harness{}
	if code := run([]string{"--lock", lockPath, "--context-dir", contextDir}, h.deps(t)); code != 2 {
		t.Fatalf("no recipe: exit %d", code)
	}
}

func TestRunPropagatesTheBuildErrorCategory(t *testing.T) {
	contextDir, lockPath := fixture(t)
	helpers := writeHelperSet(t)
	h := &harness{buildErr: ops.New(ops.CategoryPolicy, "helper binaries do not match the image lock")}
	code := run([]string{"--lock", lockPath, "--context-dir", contextDir, "--helpers-dir", helpers, "headless"}, h.deps(t))
	if code != ops.CategoryPolicy.ExitCode() || !strings.Contains(h.stderr.String(), "do not match") {
		t.Fatalf("exit %d stderr %q", code, h.stderr.String())
	}
}

func TestPrintInputsBuildsNothingAndKeepsStdoutForTheJSON(t *testing.T) {
	contextDir, lockPath := fixture(t)
	helpers := writeHelperSet(t)
	h := &harness{goAvailable: true}
	// No --allow-unpinned-helpers although the helpers are not pinned: the
	// inputs are what a development build would record, and the report says
	// that this build would be refused.
	code := run([]string{"--lock", lockPath, "--context-dir", contextDir, "--helpers-dir", helpers, "--print-inputs", "headless"}, h.deps(t))
	if code != 0 {
		t.Fatalf("exit %d: %s", code, h.stderr.String())
	}
	if len(h.specs) != 0 || len(h.built) != 0 {
		t.Fatalf("--print-inputs built %d images and compiled %v", len(h.specs), h.built)
	}
	var got images.InputsReport
	if err := json.Unmarshal(h.stdout.Bytes(), &got); err != nil {
		t.Fatalf("stdout is not the JSON report: %v\n%s", err, h.stdout.String())
	}
	lock, err := imagelock.Load(lockPath)
	if err != nil {
		t.Fatal(err)
	}
	bins, _, err := locateHelpers(helpers, helperBinaries)
	if err != nil {
		t.Fatal(err)
	}
	want, err := images.Prepare(lock, images.Spec{Recipe: "headless", Dir: filepath.Join(contextDir, "headless"), Tag: "smith-runtime-headless:t1", Binaries: bins, AllowUnpinnedHelpers: true})
	if err != nil {
		t.Fatal(err)
	}
	if got.Recipe != "headless" || got.Tag != "smith-runtime-headless:t1" || got.Inputs.Digest != want.Inputs.Digest || !strings.Contains(got.Refused, "components.smith-helpers") {
		t.Fatalf("report = %+v, want digest %s and a refusal", got, want.Inputs.Digest)
	}
	// With the flag the same inputs and no refusal.
	h = &harness{goAvailable: true}
	if code := run([]string{"--lock", lockPath, "--context-dir", contextDir, "--helpers-dir", helpers, "--allow-unpinned-helpers", "--print-inputs", "headless"}, h.deps(t)); code != 0 {
		t.Fatalf("exit %d: %s", code, h.stderr.String())
	}
	var dev images.InputsReport
	if err := json.Unmarshal(h.stdout.Bytes(), &dev); err != nil || dev.Inputs.Digest != want.Inputs.Digest || dev.Refused != "" {
		t.Fatalf("development report = %+v %v", dev, err)
	}
	if !strings.Contains(h.stderr.String(), "helpers: using 4 prebuilt binaries") {
		t.Fatalf("the helper line belongs on stderr: %q", h.stderr.String())
	}
}

func TestPrintHelperPinsRendersTheLockEntry(t *testing.T) {
	helpers := writeHelperSet(t)
	h := &harness{}
	code := run([]string{"--print-helper-pins", "--helpers-dir", helpers}, h.deps(t))
	if code != 0 {
		t.Fatalf("exit %d: %s", code, h.stderr.String())
	}
	if len(h.specs) != 0 || len(h.built) != 0 {
		t.Fatal("printing pins must neither build nor compile")
	}
	out := h.stdout.String()
	if !strings.HasPrefix(out, "  smith-helpers:\n") || !strings.Contains(out, "    binaries:\n") || !strings.Contains(out, "pinned_on: 2026-09-22") {
		t.Fatalf("stdout = %q", out)
	}
	for _, name := range helperBinaries {
		sum := sha256.Sum256([]byte("#!" + name))
		if !strings.Contains(out, "      "+name+": "+hex.EncodeToString(sum[:])+"\n") {
			t.Fatalf("pin for %s missing in\n%s", name, out)
		}
	}
	// The output is a lock entry: pasted under components it parses and
	// leaves nothing pending.
	full := "schema_version: 1\nimage:\n  name: x\n  tag: t\n  base: {image: u, digest: sha256:0000000000000000000000000000000000000000000000000000000000000000}\ncomponents:\n" + out
	lock, err := imagelock.Parse([]byte(full))
	if err != nil {
		t.Fatalf("fragment does not parse as a lock entry: %v\n%s", err, full)
	}
	if err := lock.Verify(); err != nil {
		t.Fatalf("fragment leaves pins pending: %v", err)
	}
	if len(lock.Components["smith-helpers"].Binaries) != len(helperBinaries) {
		t.Fatalf("binaries = %v", lock.Components["smith-helpers"].Binaries)
	}
	// An untagged build says so, since such pins must not enter a release lock.
	if !strings.Contains(h.stderr.String(), "warning") {
		t.Fatalf("stderr = %q", h.stderr.String())
	}
}

func TestPrintHelperPinsRefusesAnIncompleteSet(t *testing.T) {
	helpers := writeHelperSet(t)
	if err := os.Remove(filepath.Join(helpers, "smith-connect")); err != nil {
		t.Fatal(err)
	}
	h := &harness{}
	code := run([]string{"--print-helper-pins", "--helpers-dir", helpers}, h.deps(t))
	if code != ops.CategoryPrecondition.ExitCode() || !strings.Contains(h.stderr.String(), "smith-connect") {
		t.Fatalf("exit %d stderr %q", code, h.stderr.String())
	}
	if h.stdout.Len() != 0 {
		t.Fatalf("no fragment may be printed for an incomplete set: %q", h.stdout.String())
	}
	h = &harness{}
	if code := run([]string{"--print-helper-pins", "--helpers-dir", helpers, "headless"}, h.deps(t)); code != 2 {
		t.Fatalf("a recipe with --print-helper-pins is a usage error, got %d", code)
	}
}

func TestRunRefusesAnInvalidPathsBuild(t *testing.T) {
	mode := paths.Mode
	t.Cleanup(func() { paths.Mode = mode })
	paths.Mode = "bogus"
	h := &harness{}
	if code := run([]string{"headless"}, h.deps(t)); code != 1 || !strings.Contains(h.stderr.String(), "paths.Mode") {
		t.Fatalf("exit %d stderr %q", code, h.stderr.String())
	}
}
