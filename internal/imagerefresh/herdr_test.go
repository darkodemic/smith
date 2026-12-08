package imagerefresh

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

type herdrFake struct {
	version    string
	generation int
	published  time.Time
	binary     []byte
	// githubDigest overrides GitHub's digest of the asset, for a mismatch.
	githubDigest string
}

func serveHerdr(t *testing.T, u *upstream, releases ...herdrFake) {
	t.Helper()
	latest := herdrLatest{Releases: map[string]herdrRelease{}}
	for _, r := range releases {
		url := "https://github.com/herdrdev/herdr/releases/download/v" + r.version + "/herdr-linux-x86_64"
		latest.Releases[r.version] = herdrRelease{Protocol: 22, EndpointGeneration: r.generation,
			Assets: map[string]string{"linux-x86_64": url}, SHA256: map[string]string{"linux-x86_64": sha256Hex(r.binary)}}
		digest := r.githubDigest
		if digest == "" {
			digest = "sha256:" + sha256Hex(r.binary)
		}
		gh, _ := json.Marshal(githubRelease{TagName: "v" + r.version, PublishedAt: r.published,
			Assets: []githubAsset{{Name: "herdr-linux-x86_64", URL: url, Digest: digest}}})
		u.serve(githubAPI+"/repos/herdrdev/herdr/releases/tags/v"+r.version, gh)
		u.serve(url, r.binary)
	}
	body, _ := json.Marshal(latest)
	u.serve(herdrManifest, body)
}

func TestHerdrKeepsTheGenerationAndWaitsForMinAge(t *testing.T) {
	now := time.Date(2026, 10, 20, 12, 0, 0, 0, time.UTC)
	u := newUpstream(t)
	serveHerdr(t, u,
		herdrFake{version: "0.9.5", generation: 1, published: now.Add(-6 * 24 * time.Hour), binary: []byte("095")},
		herdrFake{version: "0.9.6", generation: 1, published: now.Add(-48 * time.Hour), binary: []byte("096")},
		herdrFake{version: "0.9.7", generation: 1, published: now.Add(-time.Hour), binary: []byte("097")},
		herdrFake{version: "0.10.0", generation: 2, published: now.Add(-72 * time.Hour), binary: []byte("0100")},
	)
	src := &herdrSource{f: u.fetcher(), assetKey: "linux-x86_64"}
	p := Policy{Component: Herdr, Floor: "0.9.5", Follow: true, MinAge: 24 * time.Hour, EndpointGeneration: 1}
	c, note, err := src.pick(context.Background(), p, now)
	if err != nil || c == nil || c.version != "0.9.6" || c.generation != 1 {
		t.Fatalf("pick = %+v %q %v", c, note, err)
	}
	if u.hits["api.github.com/repos/herdrdev/herdr/releases/tags/v0.10.0"] != 0 {
		t.Fatal("a release with another endpoint generation must not be considered")
	}
	rel, err := src.fetch(context.Background(), p, c, t.TempDir())
	if err != nil || rel.BinarySHA256 != sha256Hex([]byte("096")) || rel.EndpointGeneration != 1 {
		t.Fatalf("fetch = %+v %v", rel, err)
	}
}

func TestHerdrRefusesDisagreeingChecksums(t *testing.T) {
	now := time.Date(2026, 10, 20, 12, 0, 0, 0, time.UTC)
	u := newUpstream(t)
	serveHerdr(t, u, herdrFake{version: "0.9.6", generation: 1, published: now.Add(-48 * time.Hour), binary: []byte("096"),
		githubDigest: "sha256:" + strings.Repeat("a", 64)})
	src := &herdrSource{f: u.fetcher(), assetKey: "linux-x86_64"}
	p := Policy{Component: Herdr, Floor: "0.9.5", Follow: true, EndpointGeneration: 1}
	if _, _, err := src.pick(context.Background(), p, now); err == nil || !strings.Contains(err.Error(), "does not match GitHub's digest") {
		t.Fatalf("a latest.json checksum GitHub disagrees with must be refused: %v", err)
	}
}
