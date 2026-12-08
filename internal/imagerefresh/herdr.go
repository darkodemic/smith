package imagerefresh

import (
	"context"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/darkodemic/smith/internal/ops"
)

const (
	herdrManifest = "https://herdr.dev/latest.json"
	herdrRepo     = "herdrdev/herdr"
	// herdrMaxLookups bounds the GitHub calls one pick makes while it walks
	// back from releases that are younger than min_age.
	herdrMaxLookups = 4
)

// herdrRelease is one entry of latest.json's "releases" map.
type herdrRelease struct {
	Protocol           int               `json:"protocol"`
	EndpointGeneration int               `json:"endpoint_generation"`
	Assets             map[string]string `json:"assets"`
	SHA256             map[string]string `json:"sha256"`
}

type herdrLatest struct {
	Version string `json:"version"`
	herdrRelease
	Releases map[string]herdrRelease `json:"releases"`
}

type herdrSource struct {
	f *Fetcher
	// assetKey is the platform key in latest.json and in the lock's assets.
	assetKey string
}

// pick takes the newest release in latest.json that keeps the pin's
// endpoint generation and major version and is at least min_age old by its
// GitHub release date. Herdr signs nothing, so the SHA-256 must agree in two
// places: latest.json and GitHub's digest of the same asset.
func (s *herdrSource) pick(ctx context.Context, p Policy, now time.Time) (*candidate, string, error) {
	var latest herdrLatest
	if err := s.f.JSON(ctx, herdrManifest, nil, &latest); err != nil {
		return nil, "", err
	}
	releases := map[string]herdrRelease{}
	for v, r := range latest.Releases {
		releases[v] = r
	}
	if latest.Version != "" {
		releases[latest.Version] = latest.herdrRelease
	}
	versions := make([]string, 0, len(releases))
	for v, r := range releases {
		if p.Acceptable(v) && r.EndpointGeneration == p.EndpointGeneration {
			versions = append(versions, v)
		}
	}
	sort.Slice(versions, func(i, j int) bool { return newer(versions[i], versions[j]) })
	note := ""
	for i, version := range versions {
		if i == herdrMaxLookups {
			break
		}
		var gh githubRelease
		if err := s.f.JSON(ctx, githubAPI+"/repos/"+herdrRepo+"/releases/tags/v"+version, githubHeaders, &gh); err != nil {
			return nil, "", err
		}
		if gh.Draft || gh.Prerelease {
			continue
		}
		if age := now.Sub(gh.PublishedAt); age < p.MinAge {
			if note == "" {
				note = fmt.Sprintf("Herdr %s is younger than min_age %s", version, p.MinAge)
			}
			continue
		}
		r := releases[version]
		url, sum := r.Assets[s.assetKey], strings.ToLower(r.SHA256[s.assetKey])
		if url == "" || len(sum) != 64 {
			return nil, "", ops.Newf(ops.CategoryBackend, "latest.json has no %s asset with a SHA-256 for Herdr %s", s.assetKey, version)
		}
		asset, ok := gh.asset(filepath.Base(url))
		if !ok || sha256Digest(asset.Digest) != sum {
			return nil, "", ops.Newf(ops.CategoryPrecondition, "the SHA-256 of Herdr %s %s in latest.json does not match GitHub's digest of the same asset", version, s.assetKey)
		}
		return &candidate{
			version:     version,
			publishedAt: gh.PublishedAt,
			url:         url,
			sha256:      sum,
			protocol:    r.Protocol,
			generation:  r.EndpointGeneration,
			verified:    []string{"SHA-256 from herdr.dev/latest.json, equal to GitHub's asset digest (Herdr publishes no signature)"},
		}, "", nil
	}
	if note != "" {
		return nil, note, nil
	}
	return nil, fmt.Sprintf("no Herdr release at or above the pin %s keeps endpoint generation %d", p.Floor, p.EndpointGeneration), nil
}

func (s *herdrSource) fetch(ctx context.Context, _ Policy, c *candidate, dir string) (*Release, error) {
	bin := filepath.Join(dir, "herdr")
	sum, err := s.f.Download(ctx, c.url, bin, c.sha256)
	if err != nil {
		return nil, err
	}
	return &Release{Component: Herdr, Version: c.version, URL: c.url, SHA256: sum, PublishedAt: c.publishedAt,
		Verified: strings.Join(c.verified, "; "), Protocol: c.protocol, EndpointGeneration: c.generation,
		Binary: bin, BinarySHA256: sum}, nil
}
