package imagerefresh

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/darkodemic/smith/internal/ops"
)

const codexRepo = "openai/codex"

type codexSource struct {
	f *Fetcher
	// asset is the release asset the image installs (the lock's URL names
	// it), member the executable inside it.
	asset, member string
	// companions are the release's further archives the image installs,
	// by executable name: the member inside <member>.tar.gz, signed by
	// the same workflow as codex (<member>.sigstore).
	companions map[string]string
	trusted    TrustedRootFunc
	// verify replaces the sigstore check in tests, which cannot ship a
	// signed 300 MB binary.
	verify func(ctx context.Context, bundle []byte, binary, version string) error
}

// codexMaxLookups bounds the release lookups one pick makes while it walks
// back from releases that are drafts, prereleases or younger than min_age.
const codexMaxLookups = 4

// pick takes the newest release of openai/codex that is neither a draft
// nor a prerelease, keeps the pin's major version and is at least min_age
// old. The release list itself is several MB per page (every release
// carries about fifty assets), so it reads the tag names, which are small,
// and then only the releases it needs. GitHub's asset digest is the
// checksum; the sigstore bundle is checked in fetch, against the extracted
// executable.
func (s *codexSource) pick(ctx context.Context, p Policy, now time.Time) (*candidate, string, error) {
	var refs []struct {
		Ref string `json:"ref"`
	}
	if err := s.f.JSON(ctx, githubAPI+"/repos/"+codexRepo+"/git/matching-refs/tags/rust-v", githubHeaders, &refs); err != nil {
		return nil, "", err
	}
	var versions []string
	for _, r := range refs {
		if v, ok := strings.CutPrefix(r.Ref, "refs/tags/rust-v"); ok && p.Acceptable(v) {
			versions = append(versions, v)
		}
	}
	sort.Slice(versions, func(i, j int) bool { return newer(versions[i], versions[j]) })
	note := ""
	for i, version := range versions {
		if i == codexMaxLookups {
			break
		}
		var rel githubRelease
		if err := s.f.JSON(ctx, githubAPI+"/repos/"+codexRepo+"/releases/tags/rust-v"+version, githubHeaders, &rel); err != nil {
			return nil, "", err
		}
		if rel.Draft || rel.Prerelease {
			continue
		}
		if age := now.Sub(rel.PublishedAt); age < p.MinAge {
			if note == "" {
				note = fmt.Sprintf("Codex %s is younger than min_age %s", version, p.MinAge)
			}
			continue
		}
		asset, ok := rel.asset(s.asset)
		if !ok {
			return nil, "", ops.Newf(ops.CategoryBackend, "Codex %s has no asset %s", version, s.asset)
		}
		bundle, ok := rel.asset(s.member + ".sigstore")
		if !ok {
			return nil, "", ops.Newf(ops.CategoryBackend, "Codex %s has no sigstore bundle %s.sigstore", version, s.member)
		}
		sum := sha256Digest(asset.Digest)
		if sum == "" {
			return nil, "", ops.Newf(ops.CategoryBackend, "GitHub reports no SHA-256 digest for %s of Codex %s", s.asset, version)
		}
		c := &candidate{
			version:     version,
			publishedAt: rel.PublishedAt,
			url:         asset.URL,
			sha256:      sum,
			bundleURL:   bundle.URL,
			verified:    []string{"SHA-256 from GitHub's asset digest", "sigstore bundle: Fulcio certificate of " + codexSignerPrefix + version + ", Rekor entry"},
		}
		for name, member := range s.companions {
			asset, ok := rel.asset(member + ".tar.gz")
			if !ok {
				return nil, "", ops.Newf(ops.CategoryBackend, "Codex %s has no asset %s.tar.gz for its companion %s", version, member, name)
			}
			bundle, ok := rel.asset(member + ".sigstore")
			if !ok {
				return nil, "", ops.Newf(ops.CategoryBackend, "Codex %s has no sigstore bundle %s.sigstore for its companion %s", version, member, name)
			}
			sum := sha256Digest(asset.Digest)
			if sum == "" {
				return nil, "", ops.Newf(ops.CategoryBackend, "GitHub reports no SHA-256 digest for %s.tar.gz of Codex %s", member, version)
			}
			if c.companions == nil {
				c.companions = map[string]companionCandidate{}
			}
			c.companions[name] = companionCandidate{url: asset.URL, sha256: sum, bundleURL: bundle.URL, member: member}
		}
		if len(c.companions) > 0 {
			c.verified = append(c.verified, "companions verified the same way")
		}
		return c, note, nil
	}
	if note != "" {
		return nil, note, nil
	}
	return nil, "no stable Codex release at or above the pin " + p.Floor, nil
}

func (s *codexSource) fetch(ctx context.Context, _ Policy, c *candidate, dir string) (*Release, error) {
	verify := s.verify
	if verify == nil {
		verify = func(ctx context.Context, bundle []byte, binary, version string) error {
			trusted, err := s.trusted(ctx)
			if err != nil {
				return err
			}
			return verifyCodexBinary(trusted, bundle, binary, version)
		}
	}
	rel, err := s.fetchFiles(ctx, c, dir, verify)
	if err != nil {
		return nil, err
	}
	rel.PublishedAt = c.publishedAt
	return rel, nil
}

// fetchPinned takes the lock's own Codex: the tarballs' SHA-256 are the
// lock's, so no sigstore check is needed.
func (s *codexSource) fetchPinned(ctx context.Context, c *candidate, dir string) (*Release, error) {
	return s.fetchFiles(ctx, c, dir, nil)
}

// fetchFiles downloads the archive of codex and of every companion into
// dir, extracts each executable and, with a verify function, checks it
// against its sigstore bundle. A companion is extracted under its own name,
// which is also its name under /usr/local/bin.
func (s *codexSource) fetchFiles(ctx context.Context, c *candidate, dir string, verify func(ctx context.Context, bundle []byte, binary, version string) error) (*Release, error) {
	fetchOne := func(url, sha, archiveName, member, bundleURL, name string) (string, string, error) {
		archive := filepath.Join(dir, archiveName)
		sum, err := s.f.Download(ctx, url, archive, sha)
		if err != nil {
			return "", "", err
		}
		defer func() { _ = os.Remove(archive) }()
		bin := filepath.Join(dir, name)
		if err := extractMember(archive, member, bin); err != nil {
			return "", "", err
		}
		if verify != nil {
			bundle, err := s.f.Bytes(ctx, bundleURL, nil)
			if err != nil {
				return "", "", err
			}
			if err := verify(ctx, bundle, bin, c.version); err != nil {
				return "", "", err
			}
		}
		binSum, err := fileSHA256(bin)
		if err != nil {
			return "", "", ops.Wrap(ops.CategoryBackend, err, "cannot hash "+bin)
		}
		return sum, binSum, nil
	}
	sum, binSum, err := fetchOne(c.url, c.sha256, s.asset, s.member, c.bundleURL, "codex")
	if err != nil {
		return nil, err
	}
	rel := &Release{Component: CodexCLI, Version: c.version, URL: c.url, SHA256: sum,
		Verified: strings.Join(c.verified, "; "), Binary: filepath.Join(dir, "codex"), BinarySHA256: binSum}
	names := make([]string, 0, len(c.companions))
	for name := range c.companions {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		cc := c.companions[name]
		sum, binSum, err := fetchOne(cc.url, cc.sha256, cc.member+".tar.gz", cc.member, cc.bundleURL, name)
		if err != nil {
			return nil, err
		}
		if rel.Companions == nil {
			rel.Companions = map[string]CompanionFile{}
		}
		rel.Companions[name] = CompanionFile{URL: cc.url, SHA256: sum, Binary: filepath.Join(dir, name), BinarySHA256: binSum}
	}
	return rel, nil
}

// newer reports whether version a is above b; an empty b is below anything.
func newer(a, b string) bool {
	if b == "" {
		return a != ""
	}
	cmp, ok := compareVersions(a, b)
	return ok && cmp > 0
}
