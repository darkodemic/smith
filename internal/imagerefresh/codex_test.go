package imagerefresh

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// codexBinarySHA256 is the SHA-256 of codex-x86_64-unknown-linux-musl from
// the rust-v0.163.0 release, the file testdata/codex-0.163.0.sigstore signs.
const codexBinarySHA256 = "399ff69c431c066e40de318fba45c2b07f45a76b19939d247ee4828fc70c4215"

// TestCodexSigstoreBundleVerifies checks the real bundle of Codex 0.163.0
// against Sigstore's trusted root as its TUF repository served it on
// 2026-10-20, offline.
func TestCodexSigstoreBundleVerifies(t *testing.T) {
	trusted, err := ParseTrustedRoot(readTestdata(t, "sigstore-trusted-root.json"))
	if err != nil {
		t.Fatal(err)
	}
	bundle := readTestdata(t, "codex-0.163.0.sigstore")
	digest, _ := hex.DecodeString(codexBinarySHA256)
	if err := verifyCodexDigest(trusted, bundle, digest, "0.163.0"); err != nil {
		t.Fatalf("the real bundle must verify: %v", err)
	}
	if err := verifyCodexDigest(trusted, bundle, digest, "0.162.0"); err == nil {
		t.Fatal("a bundle for another tag must not verify")
	}
	other := bytes.Clone(digest)
	other[0] ^= 1
	if err := verifyCodexDigest(trusted, bundle, other, "0.163.0"); err == nil {
		t.Fatal("another binary must not verify")
	}
}

// codeModeHostSHA256 is the SHA-256 of
// codex-code-mode-host-x86_64-unknown-linux-musl from the rust-v0.164.0
// release, the companion the lock pins next to codex 0.164.0; the file
// testdata/codex-code-mode-host-0.164.0.sigstore signs it.
const codeModeHostSHA256 = "8ee4f472e92ac226a189e98998633b2d07f989f208515750764db660369f2926"

// TestCodeModeHostSigstoreBundleVerifies: the companion is signed by the
// same release workflow at the same tag as codex, so the pin in the lock
// verifies with the codex check and nothing else.
func TestCodeModeHostSigstoreBundleVerifies(t *testing.T) {
	trusted, err := ParseTrustedRoot(readTestdata(t, "sigstore-trusted-root.json"))
	if err != nil {
		t.Fatal(err)
	}
	bundle := readTestdata(t, "codex-code-mode-host-0.164.0.sigstore")
	digest, _ := hex.DecodeString(codeModeHostSHA256)
	if err := verifyCodexDigest(trusted, bundle, digest, "0.164.0"); err != nil {
		t.Fatalf("the real bundle must verify: %v", err)
	}
	if err := verifyCodexDigest(trusted, bundle, digest, "0.163.0"); err == nil {
		t.Fatal("a bundle for another tag must not verify")
	}
}

func tarGz(t *testing.T, name string, content []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o755, Size: int64(len(content)), Typeflag: tar.TypeReg}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(content); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

const (
	codexMember = "codex-x86_64-unknown-linux-musl"
	hostMember  = "codex-code-mode-host-x86_64-unknown-linux-musl"
)

// codexRelease serves one GitHub release of openai/codex with its tarball
// and bundle, and the code-mode host's tarball and bundle next to them.
func codexRelease(t *testing.T, u *upstream, version string, published time.Time, prerelease bool, binary []byte) {
	t.Helper()
	archive := tarGz(t, codexMember, binary)
	hostArchive := tarGz(t, hostMember, append([]byte("host of "), binary...))
	dl := "https://github.com/openai/codex/releases/download/rust-v" + version + "/"
	rel := githubRelease{TagName: "rust-v" + version, Prerelease: prerelease, PublishedAt: published, Assets: []githubAsset{
		{Name: codexMember + ".tar.gz", URL: dl + codexMember + ".tar.gz", Digest: "sha256:" + sha256Hex(archive)},
		{Name: codexMember + ".sigstore", URL: dl + codexMember + ".sigstore", Digest: "sha256:" + sha256Hex([]byte("bundle"))},
		{Name: hostMember + ".tar.gz", URL: dl + hostMember + ".tar.gz", Digest: "sha256:" + sha256Hex(hostArchive)},
		{Name: hostMember + ".sigstore", URL: dl + hostMember + ".sigstore", Digest: "sha256:" + sha256Hex([]byte("host bundle"))},
	}}
	body, err := json.Marshal(rel)
	if err != nil {
		t.Fatal(err)
	}
	u.serve(githubAPI+"/repos/openai/codex/releases/tags/rust-v"+version, body)
	u.serve(dl+codexMember+".tar.gz", archive)
	u.serve(dl+codexMember+".sigstore", []byte("bundle of "+version))
	u.serve(dl+hostMember+".tar.gz", hostArchive)
	u.serve(dl+hostMember+".sigstore", []byte("host bundle of "+version))
}

func codexTags(t *testing.T, u *upstream, versions ...string) {
	t.Helper()
	refs := make([]map[string]string, 0, len(versions))
	for _, v := range versions {
		refs = append(refs, map[string]string{"ref": "refs/tags/rust-v" + v})
	}
	body, _ := json.Marshal(refs)
	u.serve(githubAPI+"/repos/openai/codex/git/matching-refs/tags/rust-v", body)
}

func TestCodexPicksTheNewestOldEnoughStableRelease(t *testing.T) {
	now := time.Date(2026, 10, 20, 12, 0, 0, 0, time.UTC)
	u := newUpstream(t)
	// 0.164.0-alpha.1 is a prerelease by name, 0.163.1 is marked one, 0.163.0
	// is too young, 0.162.0 is the one; 1.0.0 is another major version and
	// 0.150.0 is below the floor.
	codexTags(t, u, "0.150.0", "0.162.0", "0.163.0", "0.163.1", "0.164.0-alpha.1", "1.0.0")
	codexRelease(t, u, "0.163.1", now.Add(-72*time.Hour), true, []byte("pre"))
	codexRelease(t, u, "0.163.0", now.Add(-time.Hour), false, []byte("young"))
	codexRelease(t, u, "0.162.0", now.Add(-72*time.Hour), false, []byte("the one"))
	var verified []string
	src := &codexSource{f: u.fetcher(), asset: codexMember + ".tar.gz", member: codexMember, companions: map[string]string{"codex-code-mode-host": hostMember},
		verify: func(_ context.Context, bundle []byte, binary, version string) error {
			verified = append(verified, string(bundle)+" for "+version)
			return nil
		}}
	p := Policy{Component: CodexCLI, Floor: "0.153.4", Follow: true, MinAge: 48 * time.Hour}
	c, note, err := src.pick(context.Background(), p, now)
	if err != nil || c == nil || c.version != "0.162.0" || !strings.Contains(note, "0.163.0 is younger") {
		t.Fatalf("pick = %+v %q %v", c, note, err)
	}
	if u.hits["api.github.com/repos/openai/codex/releases/tags/rust-v1.0.0"] != 0 {
		t.Fatal("another major version must not even be looked up")
	}
	// The companion comes from the same release, with its own digest and
	// bundle.
	if cc, ok := c.companions["codex-code-mode-host"]; !ok || cc.member != hostMember || !strings.HasSuffix(cc.url, "/rust-v0.162.0/"+hostMember+".tar.gz") || len(cc.sha256) != 64 || !strings.HasSuffix(cc.bundleURL, hostMember+".sigstore") {
		t.Fatalf("companion candidate = %+v", c.companions)
	}
	rel, err := src.fetch(context.Background(), p, c, t.TempDir())
	if err != nil || rel.BinarySHA256 != sha256Hex([]byte("the one")) || strings.Join(verified, ", ") != "bundle of 0.162.0 for 0.162.0, host bundle of 0.162.0 for 0.162.0" {
		t.Fatalf("fetch = %+v %v (verified %q)", rel, err, verified)
	}
	host := rel.Companions["codex-code-mode-host"]
	if host.BinarySHA256 != sha256Hex([]byte("host of the one")) || filepath.Base(host.Binary) != "codex-code-mode-host" || host.URL != c.companions["codex-code-mode-host"].url {
		t.Fatalf("companion = %+v", host)
	}
	// Both executables are verified again when read from the cache.
	if err := keepRelease(rel); err != nil {
		t.Fatal(err)
	}
	if _, ok := cachedRelease(filepath.Dir(filepath.Dir(filepath.Dir(rel.Binary))), CodexCLI, "0.162.0"); ok {
		t.Fatal("a release outside the cache layout must not be found")
	}
	src.verify = func(context.Context, []byte, string, string) error { return errors.New("bad signature") }
	if _, err := src.fetch(context.Background(), p, c, t.TempDir()); err == nil {
		t.Fatal("a failed sigstore check must fail the fetch")
	}
}
