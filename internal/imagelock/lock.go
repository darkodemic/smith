// Package imagelock reads images/versions.lock.yaml. The lock pins every
// component that enters the runtime image or the host by version, URL and
// SHA-256. Entries still marked PIN_REQUIRED block builds and setup until P0
// resolves them; this package makes that check explicit.
package imagelock

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/darkodemic/smith/internal/ops"
)

// PinRequired is the sentinel value for an unresolved pin.
const PinRequired = "PIN_REQUIRED"

// Lock is the typed view of the lock file.
type Lock struct {
	SchemaVersion  int                  `yaml:"schema_version"`
	Generated      string               `yaml:"generated"`
	Image          Image                `yaml:"image"`
	Components     map[string]Component `yaml:"components"`
	HostComponents map[string]Component `yaml:"host_components"`

	pending []string
}

// Image identifies the runtime image and its base.
type Image struct {
	Name     string `yaml:"name"`
	Tag      string `yaml:"tag"`
	Platform string `yaml:"platform"`
	Base     Base   `yaml:"base"`
	// AptSnapshot is the Ubuntu archive snapshot the recipes install their
	// apt packages from, as snapshot.ubuntu.com names it (YYYYMMDDTHHMMSSZ).
	// It reaches the build as APT_SNAPSHOT and so is one of the build's
	// inputs: moving it is a full rebuild (T-0023). Empty leaves the live
	// archive, which only a development lock should.
	AptSnapshot string `yaml:"apt_snapshot,omitempty"`
	// VM pins the guest image of the VM backend (ADR-0037 D2); nil when
	// the lock predates it.
	VM *VMImage `yaml:"vm,omitempty"`
}

// VMImage is the guest image of the VM backend: the cloud image its build
// boot starts from. Its components are the ones of the container image plus
// components.docker-ce.
type VMImage struct {
	Base VMBase `yaml:"base"`
}

// VMBase is the pinned official cloud image: a dated serial, the image
// URL and SHA-256, the signed SHA256SUMS list of that serial and the
// fingerprint of the key that signs it, which must match the key embedded
// in the repository.
type VMBase struct {
	Serial                string `yaml:"serial"`
	URL                   string `yaml:"url"`
	SHA256                string `yaml:"sha256"`
	SumsURL               string `yaml:"sums_url"`
	SigningKeyFingerprint string `yaml:"signing_key_fingerprint"`
	Verified              string `yaml:"verified,omitempty"`
}

// aptSnapshotRE is the snapshot id form of snapshot.ubuntu.com.
var aptSnapshotRE = regexp.MustCompile(`^[0-9]{8}T[0-9]{6}Z$`)

// Base is the pinned base image.
type Base struct {
	Image  string `yaml:"image"`
	Digest string `yaml:"digest"`
}

// Component is one pinned tool or artifact.
type Component struct {
	Version      string           `yaml:"version"`
	Protocol     int              `yaml:"protocol,omitempty"`
	Source       string           `yaml:"source,omitempty"`
	PinnedOn     string           `yaml:"pinned_on,omitempty"`
	URL          string           `yaml:"url,omitempty"`
	SHA256       string           `yaml:"sha256,omitempty"`
	Assets       map[string]Asset `yaml:"assets,omitempty"`
	ClientAssets map[string]Asset `yaml:"client_assets,omitempty"`
	Contents     []string         `yaml:"contents,omitempty"`
	// Sigstore points at an upstream signature bundle when one exists.
	Sigstore string `yaml:"sigstore,omitempty"`
	// Verified records how the SHA-256 of a single-artifact component was
	// checked at pin time, like Asset.Verified does per asset.
	Verified string `yaml:"verified,omitempty"`
	// BinaryInArchive names the file to extract when URL is an archive.
	BinaryInArchive string `yaml:"binary_in_archive,omitempty"`
	// Companions are further executables of the same release that the
	// component needs next to its own, keyed by the name they get under
	// /usr/local/bin (Codex's code-mode host, which Codex spawns for its
	// shell tool when a ChatGPT account turns Code Mode on). Each one is
	// pinned like the component itself, verified the same way, and moves
	// with it on a refresh: one release, several files.
	Companions map[string]Companion `yaml:"companions,omitempty"`
	// Repo is an apt repository line ("<url> <suite> <component>") for a
	// component installed from a package repository inside a guest, and
	// KeyFingerprint the fingerprint of the key that signs it.
	Repo           string `yaml:"repo,omitempty"`
	KeyFingerprint string `yaml:"key_fingerprint,omitempty"`
	// Binaries pins files that are built from this repository rather than
	// downloaded, by name and SHA-256 of the static binary. It is how
	// components.smith-helpers records the four image helpers: the release
	// build hashes dist/image-bin/ (`smith-imagebuild --print-helper-pins`)
	// and the image pipeline refuses a helper whose hash differs.
	Binaries map[string]string `yaml:"binaries,omitempty"`
	// EndpointGeneration is Herdr's remote-attach endpoint generation of the
	// pinned release (latest.json `endpoint_generation`); a refresh follows
	// Herdr only while a release keeps it (ADR-0027 D2).
	EndpointGeneration int `yaml:"endpoint_generation,omitempty"`
	// Generation is herdr-core's protocol generation of the pinned release
	// (its release manifest's `generation`); clients and cores of one
	// generation talk to each other (ADR-0038 D6).
	Generation int `yaml:"generation,omitempty"`
	// Refresh is the default policy for moving past the pin (ADR-0027 D2).
	// Without it the pin is exact. The pinned Version stays the floor: a
	// refresh never goes below it and never leaves its major version.
	Refresh *Refresh `yaml:"refresh,omitempty"`
}

// Refresh is the refresh policy a Smith release ships for one component.
// The operator may narrow it in image_refresh.components (ADR-0027 D2.1);
// how a release is verified is fixed in code and never configured.
type Refresh struct {
	// Follow is "latest" (the newest release the channel offers) or "none".
	Follow string `yaml:"follow,omitempty"`
	// Channel names the upstream release channel where one exists (Claude
	// Code: "stable" or "latest"); empty where upstream has one stream.
	Channel string `yaml:"channel,omitempty"`
	// MinAge is how old a release must be before it is taken, as a Go
	// duration such as "48h"; empty means no wait.
	MinAge string `yaml:"min_age,omitempty"`
}

// Companion is one further executable of a component's release: the
// archive that holds it, the archive's SHA-256, the upstream signature
// bundle of the executable and the executable's name inside the archive.
type Companion struct {
	URL             string `yaml:"url"`
	SHA256          string `yaml:"sha256"`
	Sigstore        string `yaml:"sigstore,omitempty"`
	Verified        string `yaml:"verified,omitempty"`
	BinaryInArchive string `yaml:"binary_in_archive"`
}

// Asset is one downloadable artifact of a component.
type Asset struct {
	URL      string `yaml:"url"`
	SHA256   string `yaml:"sha256"`
	Verified string `yaml:"verified,omitempty"`
}

// Load parses the lock file and records every path whose value is still
// PIN_REQUIRED.
func Load(path string) (*Lock, error) {
	data, err := os.ReadFile(filepath.Clean(path))
	if err != nil {
		return nil, ops.Wrap(ops.CategoryNotFound, err, "image lock not readable: "+path)
	}
	return Parse(data)
}

// Parse decodes lock file content.
func Parse(data []byte) (*Lock, error) {
	var root yaml.Node
	if err := yaml.Unmarshal(data, &root); err != nil {
		return nil, ops.Wrap(ops.CategoryInvalidInput, err, "image lock does not parse: "+err.Error())
	}
	var lock Lock
	dec := yaml.NewDecoder(strings.NewReader(string(data)))
	dec.KnownFields(true)
	if err := dec.Decode(&lock); err != nil {
		return nil, ops.Wrap(ops.CategoryInvalidInput, err, "image lock has an unexpected shape: "+err.Error())
	}
	if lock.SchemaVersion != 1 {
		return nil, ops.Newf(ops.CategoryInvalidInput, "image lock schema_version must be 1, got %d", lock.SchemaVersion)
	}
	if s := lock.Image.AptSnapshot; s != "" && s != PinRequired && !aptSnapshotRE.MatchString(s) {
		return nil, ops.Newf(ops.CategoryInvalidInput, "image lock apt_snapshot %q is not a snapshot id of the form 20261024T000000Z", s)
	}
	walk(&root, "", &lock.pending)
	sort.Strings(lock.pending)
	return &lock, nil
}

// walk records dotted paths of scalar values equal to PIN_REQUIRED.
func walk(n *yaml.Node, path string, out *[]string) {
	switch n.Kind {
	case yaml.DocumentNode:
		for _, c := range n.Content {
			walk(c, path, out)
		}
	case yaml.MappingNode:
		for i := 0; i+1 < len(n.Content); i += 2 {
			key := n.Content[i].Value
			child := path + "." + key
			if path == "" {
				child = key
			}
			walk(n.Content[i+1], child, out)
		}
	case yaml.SequenceNode:
		for i, c := range n.Content {
			walk(c, fmt.Sprintf("%s[%d]", path, i), out)
		}
	case yaml.ScalarNode:
		if n.Value == PinRequired {
			*out = append(*out, path)
		}
	}
}

// Pending lists the dotted paths that still carry PIN_REQUIRED.
func (l *Lock) Pending() []string {
	out := make([]string, len(l.pending))
	copy(out, l.pending)
	return out
}

// Verify fails when any pin is unresolved. It is the gate used by image
// builds and by setup before installing host components.
func (l *Lock) Verify() error {
	if len(l.pending) == 0 {
		return nil
	}
	return ops.New(ops.CategoryPrecondition, "image lock has unresolved pins:\n  - "+strings.Join(l.pending, "\n  - ")).
		WithRemediation("resolve every PIN_REQUIRED entry with a verified version and SHA-256 before building or installing")
}

// VerifyPrefix fails only for unresolved pins under the given dotted prefix,
// for callers that need one component rather than the whole lock.
func (l *Lock) VerifyPrefix(prefix string) error {
	var hits []string
	for _, p := range l.pending {
		if p == prefix || strings.HasPrefix(p, prefix+".") {
			hits = append(hits, p)
		}
	}
	if len(hits) == 0 {
		return nil
	}
	return ops.New(ops.CategoryPrecondition, "unresolved pins under "+prefix+":\n  - "+strings.Join(hits, "\n  - ")).
		WithRemediation("resolve the listed PIN_REQUIRED entries")
}

// HostAssetKey names the asset entry for the machine this binary runs on.
// The lock keys assets by the upstream naming convention (`linux-x86_64`,
// `linux-aarch64`), which is not Go's GOARCH spelling.
func HostAssetKey() string {
	switch runtime.GOARCH {
	case "amd64":
		return "linux-x86_64"
	case "arm64":
		return "linux-aarch64"
	default:
		return "linux-" + runtime.GOARCH
	}
}

// HostAsset returns the component's asset for this machine. The second
// result is false when the lock has no asset for this platform, which a
// caller must report rather than silently offering another architecture.
func (c Component) HostAsset() (Asset, bool) {
	a, ok := c.Assets[HostAssetKey()]
	return a, ok
}
