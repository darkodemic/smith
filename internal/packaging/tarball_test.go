package packaging

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/darkodemic/smith/internal/setup"
)

func TestParseReleaseDescribe(t *testing.T) {
	for _, tc := range []struct {
		in         string
		label      string
		release    bool
		prerelease bool
	}{
		{"v0.2.0", "0.2.0", true, false},
		{"v0.2.0-rc.1", "0.2.0-rc.1", true, true},
		{"v0.2.0-rc.12\n", "0.2.0-rc.12", true, true},
		{"v0.2.0-dirty", "0.2.0-dirty", false, false},
		{"v0.2.0-rc.1-dirty", "0.2.0-rc.1-dirty", false, true},
		{"v0.1.0-351-g2b558b2", "0.1.0-351-g2b558b2", false, false},
		{"v0.2.0-rc.1-4-gabc1234-dirty", "0.2.0-rc.1-4-gabc1234-dirty", false, true},
		{"2b558b2", "2b558b2", false, false},
	} {
		v, err := ParseReleaseDescribe(tc.in)
		if err != nil {
			t.Errorf("%q: %v", tc.in, err)
			continue
		}
		if v.Label != tc.label || v.IsRelease() != tc.release || v.Prerelease() != tc.prerelease {
			t.Errorf("%q = %+v (release %v, prerelease %v), want label %q release %v prerelease %v",
				tc.in, v, v.IsRelease(), v.Prerelease(), tc.label, tc.release, tc.prerelease)
		}
	}
	for _, in := range []string{"", "0.2.0", "v0.2", "v0.2.0-rc1", "v0.2.0-rc.0", "v0.2.0-rc.01", "v0.02.0", "v00.2.0", "v0.2.00-rc.1", "v0.2.0-beta.1", "release-1"} {
		if v, err := ParseReleaseDescribe(in); err == nil {
			t.Errorf("%q accepted as %+v", in, v)
		}
	}
	v, _ := ParseReleaseDescribe("v0.2.0-rc.1")
	if v.TopDir() != "smith-0.2.0-rc.1" || v.TarballName() != "smith-0.2.0-rc.1-linux-amd64.tar.gz" || v.Base != "0.2.0" || v.RC != 1 {
		t.Fatalf("names of %+v: %s, %s", v, v.TopDir(), v.TarballName())
	}
}

// TestTarballContentsAreABuildTree keeps the tarball usable by `bin/smith
// install`: every binary setup copies to the host, smith-imagebuild next to
// smith, the pinned helpers where smith-imagebuild looks for them, and the
// lock and recipes under images/.
func TestTarballContentsAreABuildTree(t *testing.T) {
	contents, err := TarballContents(testRoot(t))
	if err != nil {
		t.Fatal(err)
	}
	src := map[string]string{}
	for _, c := range contents {
		if _, dup := src[c.Dst]; dup {
			t.Errorf("%s is listed twice", c.Dst)
		}
		src[c.Dst] = c.Src
	}
	for name := range setup.BinaryDests() {
		if src["bin/"+name] != "bin/"+name {
			t.Errorf("bin/%s comes from %q, want the task build output", name, src["bin/"+name])
		}
	}
	if src["bin/smith-imagebuild"] == "" {
		t.Error("bin/smith-imagebuild is missing; the image step runs it from the directory of smith")
	}
	for _, h := range ImageHelpers {
		if got := src["bin/linux-amd64/"+h]; got != DistImageBin+"/"+h {
			t.Errorf("bin/linux-amd64/%s comes from %q, want the task image-helpers output", h, got)
		}
		if _, ok := src["bin/"+h]; ok {
			t.Errorf("bin/%s is the host build of an image helper and must stay out of the tarball", h)
		}
	}
	for _, want := range []string{"images/versions.lock.yaml", "images/interactive/Dockerfile", "LICENSE", "README.md", "THIRD_PARTY_LICENSES"} {
		if _, ok := src[want]; !ok {
			t.Errorf("%s is missing", want)
		}
	}
	for dst := range src {
		if strings.HasPrefix(dst, "images/spikes/") || strings.HasSuffix(dst, ".go") {
			t.Errorf("%s must not be shipped", dst)
		}
	}
}

// tarballFixture is a small tree with a file of each kind.
func tarballFixture(t *testing.T) (root string, contents []Content) {
	t.Helper()
	root = t.TempDir()
	for name, mode := range map[string]os.FileMode{"bin/smith": 0o755, "dist/image-bin/helper": 0o700, "images/recipe/Dockerfile": 0o644, "LICENSE": 0o600} {
		p := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("content of "+name), mode); err != nil {
			t.Fatal(err)
		}
	}
	return root, []Content{
		{Src: "LICENSE", Dst: "LICENSE", Mode: 0o644},
		{Src: "images/recipe/Dockerfile", Dst: "images/recipe/Dockerfile", Mode: 0o644},
		{Src: "images/recipe/context/bin", Dst: "images/recipe/context/bin", Mode: 0o755, Dir: true},
		{Src: "dist/image-bin/helper", Dst: "bin/linux-amd64/helper", Mode: 0o755},
		{Src: "bin/smith", Dst: "bin/smith", Mode: 0o755},
	}
}

func TestWriteTarballIsReproducible(t *testing.T) {
	root, contents := tarballFixture(t)
	const epoch = 1764000000
	var a, b bytes.Buffer
	if err := WriteTarball(&a, root, "smith-1.2.3", contents, epoch); err != nil {
		t.Fatal(err)
	}
	// Another order of the list and other timestamps on disk change nothing.
	reversed := append([]Content(nil), contents...)
	sort.Slice(reversed, func(i, j int) bool { return reversed[i].Dst > reversed[j].Dst })
	if err := WriteTarball(&b, root, "smith-1.2.3", reversed, epoch); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(a.Bytes(), b.Bytes()) {
		t.Fatal("two runs over the same files gave different archives")
	}

	zr, err := gzip.NewReader(&a)
	if err != nil {
		t.Fatal(err)
	}
	if zr.Name != "" || !zr.ModTime.IsZero() {
		t.Errorf("gzip header carries name %q and time %v", zr.Name, zr.ModTime)
	}
	tr := tar.NewReader(zr)
	var got []string
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if hdr.Uid != 0 || hdr.Gid != 0 || hdr.Uname != "" || hdr.Gname != "" || hdr.ModTime.Unix() != epoch {
			t.Errorf("%s: owner %d:%d %q:%q, mtime %d", hdr.Name, hdr.Uid, hdr.Gid, hdr.Uname, hdr.Gname, hdr.ModTime.Unix())
		}
		line := hdr.Name + " " + os.FileMode(hdr.Mode).String()
		if hdr.Typeflag == tar.TypeReg {
			data, err := io.ReadAll(tr)
			if err != nil {
				t.Fatal(err)
			}
			line += " " + string(data)
		}
		got = append(got, line)
	}
	// Sorted by name, every directory explicit, the modes of the list and
	// not of the files on disk.
	want := []string{
		"smith-1.2.3/ -rwxr-xr-x",
		"smith-1.2.3/LICENSE -rw-r--r-- content of LICENSE",
		"smith-1.2.3/bin/ -rwxr-xr-x",
		"smith-1.2.3/bin/linux-amd64/ -rwxr-xr-x",
		"smith-1.2.3/bin/linux-amd64/helper -rwxr-xr-x content of dist/image-bin/helper",
		"smith-1.2.3/bin/smith -rwxr-xr-x content of bin/smith",
		"smith-1.2.3/images/ -rwxr-xr-x",
		"smith-1.2.3/images/recipe/ -rwxr-xr-x",
		"smith-1.2.3/images/recipe/Dockerfile -rw-r--r-- content of images/recipe/Dockerfile",
		"smith-1.2.3/images/recipe/context/ -rwxr-xr-x",
		"smith-1.2.3/images/recipe/context/bin/ -rwxr-xr-x",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("entries:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestWriteTarballRefusesWhatIsNotARegularFile(t *testing.T) {
	root, contents := tarballFixture(t)
	if err := WriteTarball(io.Discard, root, "top", append(contents, Content{Src: "bin/absent", Dst: "bin/absent", Mode: 0o755}), 0); err == nil || !strings.Contains(err.Error(), "task build") {
		t.Fatalf("a missing source: %v", err)
	}
	if err := os.Symlink("smith", filepath.Join(root, "bin", "link")); err != nil {
		t.Fatal(err)
	}
	if err := WriteTarball(io.Discard, root, "top", append(contents, Content{Src: "bin/link", Dst: "bin/link", Mode: 0o755}), 0); err == nil || !strings.Contains(err.Error(), "regular file") {
		t.Fatalf("a symlink: %v", err)
	}
	if err := WriteTarball(io.Discard, root, "top", append(contents, contents[0]), 0); err == nil || !strings.Contains(err.Error(), "twice") {
		t.Fatalf("a duplicate: %v", err)
	}
}

func TestReleaseNotes(t *testing.T) {
	const changelog = `# Changelog

Preamble.

## [Unreleased]

### Added

- a new thing

## [0.2.0] - 2026-12-01

- the release

## [0.1.5]

## [0.1.0] - 2026-09-11

- first
`
	parse := func(s string) ReleaseVersion {
		v, err := ParseReleaseDescribe(s)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	for describe, want := range map[string]string{
		"v0.2.0":              "- the release\n",
		"v0.1.0":              "- first\n",
		"v0.3.0-rc.1":         "### Added\n\n- a new thing\n",
		"v0.2.0-4-gabc1234":   "### Added\n\n- a new thing\n",
		"v0.2.0-dirty":        "### Added\n\n- a new thing\n",
		"abc1234":             "### Added\n\n- a new thing\n",
		"v0.3.0-rc.2-1-gabcd": "### Added\n\n- a new thing\n",
	} {
		got, err := ReleaseNotes(changelog, parse(describe))
		if err != nil || got != want {
			t.Errorf("%s: %q, %v; want %q", describe, got, err, want)
		}
	}
	if _, err := ReleaseNotes(changelog, parse("v0.3.0")); err == nil || !strings.Contains(err.Error(), "## [0.3.0]") {
		t.Errorf("a version without a section: %v", err)
	}
	if _, err := ReleaseNotes(changelog, parse("v0.1.5")); err == nil || !strings.Contains(err.Error(), "empty") {
		t.Errorf("an empty section: %v", err)
	}
	if _, err := ReleaseNotes("# Changelog\n", parse("v0.3.0-rc.1")); err == nil {
		t.Error("a changelog without [Unreleased] gave notes for a release candidate")
	}
}
