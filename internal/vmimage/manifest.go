// Package vmimage builds, stores and resolves the guest image of the VM
// backend (ADR-0037 D2): a qcow2 root disk made by booting the official
// Ubuntu cloud image once with a cloud-config rendered from the version
// lock, plus a manifest that records what the disk was built from, in the
// same input digests the container image carries as labels.
package vmimage

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/darkodemic/smith/internal/config"
	"github.com/darkodemic/smith/internal/images"
	"github.com/darkodemic/smith/internal/ops"
)

// Files of a guest image directory.
const (
	// RootfsName is the flattened, compressed root disk.
	RootfsName = "rootfs.qcow2"
	// ManifestName describes the build.
	ManifestName = "manifest.json"
	// SeedDir holds the home seed the host-side volume init copies into an
	// empty persistent home (the same files the container image keeps
	// under /opt/smith/seed).
	SeedDir = "seed"
	// SchemaVersion of the manifest.
	SchemaVersion = 1
)

// Manifest records what a guest image is and what it was built from.
type Manifest struct {
	SchemaVersion int    `json:"schema_version"`
	Recipe        string `json:"recipe"`
	// Tag is the reference sandboxes name, images.DefaultTag(lock, "vm").
	Tag string `json:"tag"`
	// Digest is "sha256:<hex>" of RootfsName; it identifies the image and
	// names its directory in the store.
	Digest string `json:"digest"`
	Size   int64  `json:"size"`
	// BuiltAt is when the build boot finished.
	BuiltAt time.Time `json:"built_at"`
	// BaseSerial and BaseSHA256 are the pinned cloud image.
	BaseSerial  string `json:"base_serial"`
	BaseSHA256  string `json:"base_sha256"`
	AptSnapshot string `json:"apt_snapshot,omitempty"`
	// Components maps the components the guest installed to their pinned
	// versions (docker-ce, mise, gh, smith-helpers).
	Components map[string]string `json:"components"`
	// Inputs are the digests of everything the build was made of, as the
	// container image records them in its labels (T-0003); `smith install`
	// compares them to decide whether a rebuild is due.
	Inputs images.Inputs `json:"inputs"`
	// Unpinned names the lock entries a development build left unresolved;
	// empty for a release build.
	Unpinned string `json:"unpinned,omitempty"`
	// ManagedSettings is the digest of Claude Code's managed settings file
	// the guest carries, for `smith doctor` (T-0025).
	ManagedSettings string `json:"managed_settings,omitempty"`
	// Builder is the smith version that built the image.
	Builder string `json:"builder,omitempty"`
	// Terminals names the terminal servers the guest can run: it has the
	// links into the tools generation and a supervisor that reads the
	// terminal's name from the session document (ADR-0038 D9). An image
	// built before the field existed runs Herdr TUI only.
	Terminals []string `json:"terminals,omitempty"`
}

// RunsTerminal reports whether a guest of this image can run the named
// terminal server. Every guest image runs Herdr TUI.
func (m Manifest) RunsTerminal(name string) bool {
	if name == "" || name == config.TerminalHerdrTUI {
		return true
	}
	for _, t := range m.Terminals {
		if t == name {
			return true
		}
	}
	return false
}

var digestRE = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

// Validate checks the fields a store and a backend rely on.
func (m Manifest) Validate() error {
	switch {
	case m.SchemaVersion != SchemaVersion:
		return ops.Newf(ops.CategoryInvalidInput, "guest image manifest schema_version must be %d, got %d", SchemaVersion, m.SchemaVersion)
	case m.Recipe != images.RecipeVM:
		return ops.Newf(ops.CategoryInvalidInput, "guest image manifest recipe must be %q, got %q", images.RecipeVM, m.Recipe)
	case m.Tag == "" || strings.ContainsAny(m.Tag, " \t\r\n/\\"):
		return ops.New(ops.CategoryInvalidInput, "guest image manifest needs a tag without whitespace or path separators")
	case !digestRE.MatchString(m.Digest):
		return ops.New(ops.CategoryInvalidInput, "guest image manifest digest must be sha256:<64 hex>")
	case m.Size <= 0:
		return ops.New(ops.CategoryInvalidInput, "guest image manifest size must be positive")
	case m.Inputs.Digest == "":
		return ops.New(ops.CategoryInvalidInput, "guest image manifest has no inputs digest")
	}
	return nil
}

// DigestHex is the hex part of Digest, the store directory name.
func (m Manifest) DigestHex() string { return strings.TrimPrefix(m.Digest, "sha256:") }

// ReadManifest reads and validates the manifest of an image directory.
func ReadManifest(dir string) (Manifest, error) {
	data, err := os.ReadFile(filepath.Join(dir, ManifestName))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return Manifest{}, ops.New(ops.CategoryNotFound, "no "+ManifestName+" in "+dir)
		}
		return Manifest{}, ops.Wrap(ops.CategoryBackend, err, "cannot read "+ManifestName+" in "+dir)
	}
	return ParseManifest(data)
}

// ParseManifest decodes and validates a manifest.
func ParseManifest(data []byte) (Manifest, error) {
	var m Manifest
	dec := json.NewDecoder(strings.NewReader(string(data)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&m); err != nil {
		return Manifest{}, ops.Wrap(ops.CategoryInvalidInput, err, "guest image manifest does not parse")
	}
	if err := m.Validate(); err != nil {
		return Manifest{}, err
	}
	return m, nil
}

// Write stores the manifest in dir.
func (m Manifest) Write(dir string) error {
	if err := m.Validate(); err != nil {
		return err
	}
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return ops.Wrap(ops.CategoryInternal, err, "guest image manifest is not serializable")
	}
	if err := os.WriteFile(filepath.Join(dir, ManifestName), append(data, '\n'), 0o644); err != nil {
		return ops.Wrap(ops.CategoryBackend, err, "cannot write "+ManifestName)
	}
	return nil
}
