package imagerefresh

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/darkodemic/smith/internal/atomicfile"
	"github.com/darkodemic/smith/internal/ops"
)

// Release is a verified release of one component, with its executable in
// the cache, ready to go into the image.
type Release struct {
	Component string `json:"component"`
	Version   string `json:"version"`
	// URL and SHA256 name the upstream artifact as the image lock would.
	URL         string    `json:"url"`
	SHA256      string    `json:"sha256"`
	PublishedAt time.Time `json:"published_at"`
	// Verified says what was checked, in words, for the resolved lock.
	Verified string `json:"verified"`
	// Protocol and EndpointGeneration are Herdr's.
	Protocol           int `json:"protocol,omitempty"`
	EndpointGeneration int `json:"endpoint_generation,omitempty"`
	// Generation is herdr-core's protocol generation.
	Generation int `json:"generation,omitempty"`
	// Binary is the executable as it goes into /usr/local/bin, and
	// BinarySHA256 its hash (the same as SHA256 unless URL is an archive).
	Binary       string `json:"binary"`
	BinarySHA256 string `json:"binary_sha256"`
	// Companions are the release's further executables (the lock's
	// companions of the component), by the name they get next to Binary
	// under /usr/local/bin.
	Companions map[string]CompanionFile `json:"companions,omitempty"`
}

// CompanionFile is one further executable of a release: the upstream
// archive as the lock names it, and the verified executable on disk.
type CompanionFile struct {
	URL          string `json:"url"`
	SHA256       string `json:"sha256"`
	Binary       string `json:"binary"`
	BinarySHA256 string `json:"binary_sha256"`
}

// candidate is the newest upstream release a policy accepts, before its
// artifact is downloaded.
type candidate struct {
	version     string
	publishedAt time.Time
	url         string
	sha256      string
	bundleURL   string
	protocol    int
	// generation is Herdr's endpoint generation, or herdr-core's protocol
	// generation.
	generation int
	verified   []string
	// companions are the release's further archives, by executable name.
	companions map[string]companionCandidate
}

// companionCandidate is one companion archive before it is downloaded.
type companionCandidate struct {
	url, sha256, bundleURL, member string
}

const releaseFile = "release.json"

// releaseDir is where one version of one component lives in the cache.
func releaseDir(cacheDir, component, version string) string {
	return filepath.Join(cacheDir, component, version)
}

// cachedRelease returns a release verified earlier, when its executable is
// still the file that was verified.
func cachedRelease(cacheDir, component, version string) (*Release, bool) {
	dir := releaseDir(cacheDir, component, version)
	data, err := os.ReadFile(filepath.Join(dir, releaseFile))
	if err != nil {
		return nil, false
	}
	var r Release
	if json.Unmarshal(data, &r) != nil || r.Component != component || r.Version != version || filepath.Dir(r.Binary) != dir {
		return nil, false
	}
	sum, err := fileSHA256(r.Binary)
	if err != nil || !strings.EqualFold(sum, r.BinarySHA256) {
		return nil, false
	}
	for _, c := range r.Companions {
		sum, err := fileSHA256(c.Binary)
		if err != nil || filepath.Dir(c.Binary) != dir || !strings.EqualFold(sum, c.BinarySHA256) {
			return nil, false
		}
	}
	return &r, true
}

// keepRelease records a verified release next to its executable; the record
// is written last, so a release without one was never verified.
func keepRelease(r *Release) error {
	data, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return ops.Wrap(ops.CategoryInternal, err, "release record does not serialize")
	}
	return atomicfile.Write(filepath.Join(filepath.Dir(r.Binary), releaseFile), append(data, '\n'), 0o640)
}

func fileSHA256(path string) (string, error) {
	f, err := os.Open(path)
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
