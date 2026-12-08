// Package images turns the version lock into reproducible image builds: it
// maps pinned components to Dockerfile build arguments, refuses unresolved
// pins, assembles the build context and drives the backend's image builder.
// Building is a release activity, not a sandbox operation.
package images

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/darkodemic/smith/internal/backend"
	"github.com/darkodemic/smith/internal/imagelock"
	"github.com/darkodemic/smith/internal/ops"
)

// Recipe names known to the pipeline.
const (
	RecipeHeadless    = "headless"
	RecipeInteractive = "interactive"
	// RecipeVM is the guest image of the VM backend (ADR-0037 D2), built
	// by a build boot rather than by Docker; see internal/vmimage.
	RecipeVM = "vm"
)

// Spec describes one image build.
type Spec struct {
	Recipe string
	Dir    string
	Tag    string
	// Binaries maps helper binary names to local paths copied into
	// context/bin/ inside the build context.
	Binaries map[string]string
	// AllowUnpinnedHelpers permits a build while `components.smith-helpers`
	// is still PIN_REQUIRED, or while the helpers in Binaries do not match
	// the hashes that entry pins. The helpers are compiled from this
	// repository rather than downloaded, so a development build has either
	// nothing to pin yet or binaries newer than the last release; a release
	// build must never set it. Every other unresolved pin refuses the build
	// regardless, and an image built this way is labelled so the gap stays
	// visible on the image itself.
	AllowUnpinnedHelpers bool
}

// helperPin is the one lock entry a development build may leave unresolved.
const helperPin = "components.smith-helpers"

// UnpinnedLabel names the image label that records which lock entries were
// unresolved when the image was built.
const UnpinnedLabel = "smith.image.unpinned"

// BuildArgs derives Dockerfile arguments from the lock. Every component the
// recipe needs must be fully pinned; otherwise the build is refused before
// any network access happens.
func BuildArgs(lock *imagelock.Lock, recipe string) (map[string]string, error) {
	if recipe == RecipeVM {
		return vmBuildArgs(lock)
	}
	args := map[string]string{}
	if lock.Image.Base.Image == "" || lock.Image.Base.Digest == "" {
		return nil, ops.New(ops.CategoryPrecondition, "image lock has no base image digest")
	}
	if err := lock.VerifyPrefix("image.base"); err != nil {
		return nil, err
	}
	args["BASE_IMAGE"] = lock.Image.Base.Image + "@" + lock.Image.Base.Digest
	// The apt snapshot pins the packages the recipe installs (T-0023); as
	// a build argument it is part of the components input, so moving it
	// is a full rebuild.
	if err := lock.VerifyPrefix("image.apt_snapshot"); err != nil {
		return nil, err
	}
	if lock.Image.AptSnapshot != "" {
		args["APT_SNAPSHOT"] = lock.Image.AptSnapshot
	}
	if recipe == RecipeHeadless {
		return args, nil
	}
	if recipe != RecipeInteractive {
		return nil, ops.New(ops.CategoryInvalidInput, "unknown recipe "+recipe)
	}
	need := []struct {
		component string
		prefix    string
		asset     string
	}{
		{"herdr", "HERDR", "linux-x86_64"},
		{HerdrCore, "HERDR_CORE", "linux-x86_64"},
		{"claude-code", "CLAUDE", ""},
		{"codex-cli", "CODEX", ""},
		{"mise", "MISE", ""},
		{"gh", "GH", ""},
	}
	for _, n := range need {
		if err := lock.VerifyPrefix("components." + n.component); err != nil {
			return nil, err
		}
		c, ok := lock.Components[n.component]
		if !ok {
			return nil, ops.New(ops.CategoryPrecondition, "image lock lacks component "+n.component)
		}
		url, sha := c.URL, c.SHA256
		if n.asset != "" {
			a, ok := c.Assets[n.asset]
			if !ok {
				return nil, ops.New(ops.CategoryPrecondition, "image lock lacks asset "+n.asset+" for "+n.component)
			}
			url, sha = a.URL, a.SHA256
		}
		if !strings.HasPrefix(url, "https://") || len(sha) != 64 {
			return nil, ops.Newf(ops.CategoryPrecondition, "component %s needs an https url and a 64-hex sha256", n.component)
		}
		args[n.prefix+"_URL"] = url
		args[n.prefix+"_SHA256"] = sha
		args[n.prefix+"_VERSION"] = c.Version
	}
	// herdr-core comes as an archive (ADR-0038 D6); the recipe extracts the
	// one file the lock names.
	if b := lock.Components[HerdrCore].BinaryInArchive; b != "" {
		args["HERDR_CORE_BINARY"] = b
	} else {
		return nil, ops.New(ops.CategoryPrecondition, "image lock lacks components."+HerdrCore+".binary_in_archive")
	}
	// Codex's code-mode host rides with codex (ADR-0027 amendment of 16
	// November 2026): the recipe fetches it from the same release.
	host, ok := lock.Components["codex-cli"].Companions[CodeModeHost]
	if !ok || !strings.HasPrefix(host.URL, "https://") || len(host.SHA256) != 64 || host.BinaryInArchive == "" {
		return nil, ops.New(ops.CategoryPrecondition, "image lock lacks components.codex-cli.companions."+CodeModeHost+" with an https url, a 64-hex sha256 and binary_in_archive")
	}
	args["CODEX_CODE_MODE_HOST_URL"] = host.URL
	args["CODEX_CODE_MODE_HOST_SHA256"] = host.SHA256
	args["CODEX_CODE_MODE_HOST_BINARY"] = host.BinaryInArchive
	return args, nil
}

// HerdrCore is the lock component of the herdr-core terminal server and the
// name of its executable under /usr/local/bin (ADR-0038 D6).
const HerdrCore = "herdr-core"

// CodeModeHost is the companion of codex-cli in the lock and the name of
// its executable under /usr/local/bin.
const CodeModeHost = "codex-code-mode-host"

// vmBuildArgs derives the arguments of the VM guest build (ADR-0037 D2):
// the pinned cloud image, the apt snapshot, Docker CE from its apt
// repository, and mise and gh from their releases. Claude Code, Codex and
// Herdr are not inputs of the guest image: they reach the guest through
// the host's tools generation (ADR-0037 D7).
func vmBuildArgs(lock *imagelock.Lock) (map[string]string, error) {
	args := map[string]string{}
	if lock.Image.VM == nil {
		return nil, ops.New(ops.CategoryPrecondition, "image lock has no image.vm section").
			WithRemediation("pin the guest base image under image.vm.base (ADR-0037 D2)")
	}
	if err := lock.VerifyPrefix("image.vm"); err != nil {
		return nil, err
	}
	b := lock.Image.VM.Base
	if b.Serial == "" || !strings.HasPrefix(b.URL, "https://") || len(b.SHA256) != 64 || !strings.HasPrefix(b.SumsURL, "https://") || len(b.SigningKeyFingerprint) != 40 {
		return nil, ops.New(ops.CategoryPrecondition, "image.vm.base needs a serial, https url and sums_url, a 64-hex sha256 and a 40-hex signing_key_fingerprint")
	}
	args["BASE_SERIAL"] = b.Serial
	args["BASE_URL"] = b.URL
	args["BASE_SHA256"] = b.SHA256
	args["BASE_SUMS_URL"] = b.SumsURL
	args["BASE_KEY_FINGERPRINT"] = strings.ToUpper(b.SigningKeyFingerprint)
	if err := lock.VerifyPrefix("image.apt_snapshot"); err != nil {
		return nil, err
	}
	if lock.Image.AptSnapshot != "" {
		args["APT_SNAPSHOT"] = lock.Image.AptSnapshot
	}
	if err := lock.VerifyPrefix("components.docker-ce"); err != nil {
		return nil, err
	}
	d, ok := lock.Components["docker-ce"]
	if !ok || d.Version == "" || d.Repo == "" || len(d.KeyFingerprint) != 40 {
		return nil, ops.New(ops.CategoryPrecondition, "image lock needs components.docker-ce with a version, an apt repo line and a 40-hex key_fingerprint")
	}
	args["DOCKER_VERSION"] = d.Version
	args["DOCKER_REPO"] = d.Repo
	args["DOCKER_KEY_FINGERPRINT"] = strings.ToUpper(d.KeyFingerprint)
	for _, n := range []struct{ component, prefix string }{{"mise", "MISE"}, {"gh", "GH"}} {
		if err := lock.VerifyPrefix("components." + n.component); err != nil {
			return nil, err
		}
		c, ok := lock.Components[n.component]
		if !ok {
			return nil, ops.New(ops.CategoryPrecondition, "image lock lacks component "+n.component)
		}
		if !strings.HasPrefix(c.URL, "https://") || len(c.SHA256) != 64 {
			return nil, ops.Newf(ops.CategoryPrecondition, "component %s needs an https url and a 64-hex sha256", n.component)
		}
		args[n.prefix+"_URL"] = c.URL
		args[n.prefix+"_SHA256"] = c.SHA256
		args[n.prefix+"_VERSION"] = c.Version
	}
	return args, nil
}

// ExtraFile is a file a build adds to its context from outside the recipe
// directory, under the published name; the VM recipe shares the home seed
// and the managed settings with the interactive one this way.
type ExtraFile struct {
	Name string
	Data []byte
	Mode int64
}

// ContextTar builds the deterministic tar stream of the recipe directory
// plus the helper binaries under context/bin/. Symlinks are refused so that
// a recipe cannot pull files from outside its directory.
func ContextTar(spec Spec) ([]byte, error) { return ContextTarWith(spec, nil) }

// ContextTarWith is ContextTar with extra files appended after the recipe's
// own, sorted by name, so that the stream stays deterministic.
func ContextTarWith(spec Spec, extra []ExtraFile) ([]byte, error) {
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	var files []string
	err := filepath.WalkDir(spec.Dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		if d.Type()&fs.ModeSymlink != 0 {
			return ops.New(ops.CategoryPolicy, "symlinks are not allowed in a build context: "+path)
		}
		rel, err := filepath.Rel(spec.Dir, path)
		if err != nil {
			return err
		}
		if strings.HasPrefix(rel, "context/bin/") && filepath.Base(rel) != ".gitignore" {
			// Binaries come from the spec, never from stale files on disk.
			return nil
		}
		files = append(files, rel)
		return nil
	})
	if err != nil {
		if e, ok := ops.As(err); ok {
			return nil, e
		}
		return nil, ops.Wrap(ops.CategoryBackend, err, "cannot read build context "+spec.Dir)
	}
	sort.Strings(files)
	epoch := time.Unix(0, 0)
	for _, rel := range files {
		data, err := os.ReadFile(filepath.Clean(filepath.Join(spec.Dir, rel)))
		if err != nil {
			return nil, ops.Wrap(ops.CategoryBackend, err, "cannot read "+rel)
		}
		mode := int64(0o644)
		if strings.HasSuffix(rel, ".sh") {
			mode = 0o755
		}
		if err := writeEntry(tw, filepath.ToSlash(rel), data, mode, epoch); err != nil {
			return nil, err
		}
	}
	sort.Slice(extra, func(i, j int) bool { return extra[i].Name < extra[j].Name })
	for _, e := range extra {
		if e.Name == "" || strings.HasPrefix(e.Name, "/") || strings.Contains(e.Name, "..") || strings.HasPrefix(e.Name, "context/bin/") {
			return nil, ops.New(ops.CategoryInvalidInput, "extra context file name must be a relative path outside context/bin/: "+e.Name)
		}
		mode := e.Mode
		if mode == 0 {
			mode = 0o644
		}
		if err := writeEntry(tw, filepath.ToSlash(e.Name), e.Data, mode, epoch); err != nil {
			return nil, err
		}
	}
	names := make([]string, 0, len(spec.Binaries))
	for name := range spec.Binaries {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		if strings.ContainsAny(name, "/\\") || !strings.HasPrefix(name, "smith-") {
			return nil, ops.New(ops.CategoryInvalidInput, "helper binary name must be smith-* without path separators: "+name)
		}
		data, err := os.ReadFile(filepath.Clean(spec.Binaries[name]))
		if err != nil {
			return nil, ops.Wrap(ops.CategoryPrecondition, err, "helper binary missing: "+name).
				WithRemediation("build the helper binaries first (task build)")
		}
		if err := writeEntry(tw, "context/bin/"+name, data, 0o755, epoch); err != nil {
			return nil, err
		}
	}
	if err := tw.Close(); err != nil {
		return nil, ops.Wrap(ops.CategoryInternal, err, "tar finalize failed")
	}
	return buf.Bytes(), nil
}

func writeEntry(tw *tar.Writer, name string, data []byte, mode int64, mtime time.Time) error {
	hdr := &tar.Header{Name: name, Mode: mode, Size: int64(len(data)), ModTime: mtime, Typeflag: tar.TypeReg, Uid: 0, Gid: 0}
	if err := tw.WriteHeader(hdr); err != nil {
		return ops.Wrap(ops.CategoryInternal, err, "tar header failed for "+name)
	}
	if _, err := tw.Write(data); err != nil {
		return ops.Wrap(ops.CategoryInternal, err, "tar write failed for "+name)
	}
	return nil
}

// Prepared is a build ready to send to a daemon.
type Prepared struct {
	Args    map[string]string
	Context []byte
	// Inputs are what Args and Context are made of; the image records
	// them as labels.
	Inputs Inputs
}

// Prepare checks the pins, derives the build arguments, assembles the
// context and computes the inputs, without a daemon.
func Prepare(lock *imagelock.Lock, spec Spec) (*Prepared, error) {
	unpinned, err := checkPins(lock, spec)
	if err != nil {
		return nil, err
	}
	args, err := BuildArgs(lock, spec.Recipe)
	if err != nil {
		return nil, err
	}
	if unpinned != "" {
		args["UNPINNED"] = unpinned
	}
	if digest, err := managedSettingsArg(spec); err != nil {
		return nil, err
	} else if digest != "" {
		args["MANAGED_SETTINGS_SHA256"] = digest
	}
	tarBytes, err := ContextTar(spec)
	if err != nil {
		return nil, err
	}
	in, err := ComputeInputs(spec.Recipe, args, tarBytes)
	if err != nil {
		return nil, err
	}
	return &Prepared{Args: args, Context: tarBytes, Inputs: in}, nil
}

// ManagedSettingsFile is Claude Code's managed settings file in the
// interactive recipe directory, copied to /etc/claude-code in the image.
const ManagedSettingsFile = "managed-settings.json"

// managedSettingsArg is the digest of the recipe's managed settings file,
// which the Dockerfile puts on the image as a label so that `smith doctor`
// can compare it with the repository's copy (T-0025); empty for a recipe
// without the file. The file is in the recipe part of the inputs already,
// so the argument changes nothing about when a rebuild is due.
func managedSettingsArg(spec Spec) (string, error) {
	content, err := os.ReadFile(filepath.Join(spec.Dir, ManagedSettingsFile))
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", ops.Wrap(ops.CategoryInvalidInput, err, "cannot read the recipe's "+ManagedSettingsFile)
	}
	sum := sha256.Sum256(content)
	return "sha256:" + hex.EncodeToString(sum[:]), nil
}

// Build runs the pipeline against a backend that can build images and
// returns the resulting image ID. The inputs go on the image as labels
// through the build request rather than through the recipe, so that no
// recipe can leave them out.
func Build(ctx context.Context, builder backend.ImageBuilder, lock *imagelock.Lock, spec Spec) (string, error) {
	p, err := Prepare(lock, spec)
	if err != nil {
		return "", err
	}
	id, err := builder.BuildImage(ctx, io.NopCloser(bytes.NewReader(p.Context)), spec.Tag, p.Args, p.Inputs.Labels())
	if err != nil {
		return "", err
	}
	return id, nil
}

// checkPins refuses a build while the lock has unresolved pins, and, once
// `components.smith-helpers` is resolved, a build whose helper binaries do
// not hash to what that entry pins (verifyHelpers). The single documented
// exception is that component on a development build: the affected lock
// paths are returned so the caller can record them on the image.
func checkPins(lock *imagelock.Lock, spec Spec) (string, error) { return CheckPins(lock, spec) }

// CheckPins is checkPins for builds outside this package (the VM guest).
func CheckPins(lock *imagelock.Lock, spec Spec) (string, error) {
	var allowed []string
	if err := lock.Verify(); err != nil {
		var blocking []string
		for _, p := range lock.Pending() {
			if spec.AllowUnpinnedHelpers && (p == helperPin || strings.HasPrefix(p, helperPin+".")) {
				allowed = append(allowed, p)
				continue
			}
			blocking = append(blocking, p)
		}
		if len(blocking) > 0 {
			return "", ops.New(ops.CategoryPrecondition, "image lock has unresolved pins:\n  - "+strings.Join(blocking, "\n  - ")).
				WithRemediation("resolve every PIN_REQUIRED entry with a verified version and SHA-256 before building")
		}
	}
	gaps, err := verifyHelpers(lock, spec)
	if err != nil {
		return "", err
	}
	allowed = append(allowed, gaps...)
	return strings.Join(allowed, ","), nil
}

// DefaultTag is the tag a build gets when the caller does not name one. It
// comes from the lock, so a default build and a default sandbox
// configuration agree on the image instead of failing to resolve it.
//
// The interactive recipe gets the plain family tag (`smith-runtime:<tag>`)
// because the handover names that family as the default image and the
// default sandbox profile is the interactive one. Every other recipe is
// suffixed, so the two builds never overwrite one another.
func DefaultTag(lock *imagelock.Lock, recipe string) string {
	name, tag := lock.Image.Name, lock.Image.Tag
	if name == "" {
		name = "smith-runtime"
	}
	if tag == "" {
		tag = "dev"
	}
	if recipe == RecipeInteractive {
		return name + ":" + tag
	}
	return name + "-" + recipe + ":" + tag
}
