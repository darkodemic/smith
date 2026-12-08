package imagerefresh

import (
	"archive/tar"
	"compress/gzip"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/darkodemic/smith/internal/ops"
)

const githubAPI = "https://api.github.com"

// githubHeaders are the headers GitHub's REST API documents for version
// 2022-11-28.
var githubHeaders = map[string]string{
	"Accept":               "application/vnd.github+json",
	"X-GitHub-Api-Version": "2022-11-28",
}

// githubRelease is the part of a GitHub release the refresh reads.
type githubRelease struct {
	TagName     string        `json:"tag_name"`
	Draft       bool          `json:"draft"`
	Prerelease  bool          `json:"prerelease"`
	PublishedAt time.Time     `json:"published_at"`
	Assets      []githubAsset `json:"assets"`
}

type githubAsset struct {
	Name string `json:"name"`
	URL  string `json:"browser_download_url"`
	// Digest is "sha256:<hex>", computed by GitHub when the asset was
	// uploaded.
	Digest string `json:"digest"`
}

func (r githubRelease) asset(name string) (githubAsset, bool) {
	for _, a := range r.Assets {
		if a.Name == name {
			return a, true
		}
	}
	return githubAsset{}, false
}

// sha256Digest returns the hex of a "sha256:<hex>" digest, or "".
func sha256Digest(d string) string {
	hexsum, ok := strings.CutPrefix(d, "sha256:")
	if !ok || len(hexsum) != 64 {
		return ""
	}
	return strings.ToLower(hexsum)
}

// extractMember streams one regular file out of a .tar.gz into dest.
func extractMember(archive, member, dest string) error {
	f, err := os.Open(archive)
	if err != nil {
		return ops.Wrap(ops.CategoryBackend, err, "cannot open "+archive)
	}
	defer func() { _ = f.Close() }()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return ops.Wrap(ops.CategoryBackend, err, archive+" is not gzip")
	}
	tr := tar.NewReader(gz)
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return ops.Newf(ops.CategoryBackend, "%s has no %s", filepath.Base(archive), member)
		}
		if err != nil {
			return ops.Wrap(ops.CategoryBackend, err, "reading "+archive)
		}
		if h.Typeflag != tar.TypeReg || filepath.Clean(h.Name) != member {
			continue
		}
		if h.Size > maxBinaryBytes {
			return ops.Newf(ops.CategoryBackend, "%s in %s is larger than %d bytes", member, filepath.Base(archive), int64(maxBinaryBytes))
		}
		out, err := os.CreateTemp(filepath.Dir(dest), ".extract-*")
		if err != nil {
			return ops.Wrap(ops.CategoryBackend, err, "cannot create an extract file")
		}
		defer func() { _ = os.Remove(out.Name()) }()
		_, err = io.Copy(out, io.LimitReader(tr, maxBinaryBytes))
		if cerr := out.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			return ops.Wrap(ops.CategoryBackend, err, "extracting "+member)
		}
		return os.Rename(out.Name(), dest)
	}
}
