package imagerefresh

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/darkodemic/smith/internal/ops"
)

const (
	// herdrCoreReleases is the release service of herdr-core: latest.json
	// names the newest release, <version>/manifest.json one release, and
	// the archives live next to that manifest. herdr-core has no GitHub
	// releases (ADR-0038 D6).
	herdrCoreReleases = "https://releases.herdr.dev/core"
	// herdrCoreBinary is the executable's name in the cache, the image and
	// a tools generation.
	herdrCoreBinary = "herdr-core"
)

// herdrCoreManifest is latest.json and a release's own manifest.json: the
// two have the same shape.
type herdrCoreManifest struct {
	Version    string                     `json:"version"`
	Generation int                        `json:"generation"`
	Targets    map[string]herdrCoreTarget `json:"targets"`
}

type herdrCoreTarget struct {
	URL    string `json:"url"`
	SHA256 string `json:"sha256"`
}

type herdrCoreSource struct {
	f *Fetcher
	// assetKey is the platform key in the manifests and in the lock's
	// assets; member is the executable inside the archive.
	assetKey, member string
}

// plainVersionRE is a release number as it may stand in a URL path.
var plainVersionRE = regexp.MustCompile(`^[0-9]+(\.[0-9]+)*$`)

// pick takes the release latest.json names when it keeps the pin's major
// version and protocol generation and is at least min_age old.
//
// The release service is the only source: it publishes neither a list of
// earlier releases nor a signature, and nothing outside it carries the
// checksum (ADR-0038 D6, taken by the operator as enough for now). So the
// pick has two limits the other components do not have. A latest release
// that is too young means waiting, since there is no earlier one to walk
// back to. And the release's age is the Last-Modified time of its own
// manifest.json, an immutable document on that same service, which also
// has to name the same archive and SHA-256 as latest.json does.
func (s *herdrCoreSource) pick(ctx context.Context, p Policy, now time.Time) (*candidate, string, error) {
	var latest herdrCoreManifest
	if err := s.f.JSON(ctx, herdrCoreReleases+"/latest.json", nil, &latest); err != nil {
		return nil, "", err
	}
	version := latest.Version
	if !plainVersionRE.MatchString(version) || !p.Acceptable(version) {
		return nil, fmt.Sprintf("no herdr-core release at or above the pin %s within its major version (the newest is %q)", p.Floor, version), nil
	}
	if latest.Generation != p.Generation {
		return nil, fmt.Sprintf("herdr-core %s has protocol generation %d, the pin keeps %d", version, latest.Generation, p.Generation), nil
	}
	target := latest.Targets[s.assetKey]
	sum := strings.ToLower(target.SHA256)
	if len(sum) != 64 || !strings.HasPrefix(target.URL, herdrCoreReleases+"/"+version+"/") {
		return nil, "", ops.Newf(ops.CategoryBackend, "latest.json has no %s archive of herdr-core %s with a SHA-256 under %s/%s/", s.assetKey, version, herdrCoreReleases, version)
	}
	data, modified, err := s.f.BytesModified(ctx, herdrCoreReleases+"/"+version+"/manifest.json", nil)
	if err != nil {
		return nil, "", err
	}
	var own herdrCoreManifest
	if err := json.Unmarshal(data, &own); err != nil {
		return nil, "", ops.Wrap(ops.CategoryBackend, err, "the manifest of herdr-core "+version+" is not the JSON the refresh expects")
	}
	ownTarget := own.Targets[s.assetKey]
	if own.Version != version || own.Generation != latest.Generation || ownTarget.URL != target.URL || strings.ToLower(ownTarget.SHA256) != sum {
		return nil, "", ops.Newf(ops.CategoryPrecondition, "latest.json and the manifest of herdr-core %s disagree about the %s archive", version, s.assetKey)
	}
	if p.MinAge > 0 {
		if modified.IsZero() {
			return nil, "", ops.Newf(ops.CategoryBackend, "the release service names no date for herdr-core %s, so min_age %s cannot be checked", version, p.MinAge)
		}
		if now.Sub(modified) < p.MinAge {
			return nil, fmt.Sprintf("herdr-core %s is younger than min_age %s", version, p.MinAge), nil
		}
	}
	return &candidate{
		version:     version,
		publishedAt: modified,
		url:         target.URL,
		sha256:      sum,
		generation:  latest.Generation,
		verified:    []string{"SHA-256 from releases.herdr.dev/core/latest.json, equal to the release's own manifest on the same service (herdr-core publishes no signature and no second source)"},
	}, "", nil
}

func (s *herdrCoreSource) fetch(ctx context.Context, _ Policy, c *candidate, dir string) (*Release, error) {
	archive := filepath.Join(dir, path.Base(c.url))
	bin := filepath.Join(dir, herdrCoreBinary)
	if archive == bin {
		return nil, ops.Newf(ops.CategoryBackend, "the herdr-core archive %s has the executable's own name", c.url)
	}
	sum, err := s.f.Download(ctx, c.url, archive, c.sha256)
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.Remove(archive) }()
	if err := extractMember(archive, s.member, bin); err != nil {
		return nil, err
	}
	binSum, err := fileSHA256(bin)
	if err != nil {
		return nil, ops.Wrap(ops.CategoryBackend, err, "cannot hash "+bin)
	}
	return &Release{Component: HerdrCore, Version: c.version, URL: c.url, SHA256: sum, PublishedAt: c.publishedAt,
		Verified: strings.Join(c.verified, "; "), Generation: c.generation, Binary: bin, BinarySHA256: binSum}, nil
}
