package main

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/darkodemic/smith/internal/packaging"
)

func TestVersionSubcommand(t *testing.T) {
	var out, errOut bytes.Buffer
	if code := run([]string{"version", "-describe", "v0.1.0-8-g0458e9d"}, &out, &errOut); code != 0 {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
	if !strings.HasPrefix(out.String(), "SMITH_VERSION_KIND=dev\n") || !strings.Contains(out.String(), "SMITH_DEB_VERSION=0.1.0+dev.8.g0458e9d\n") {
		t.Fatalf("out = %q", out.String())
	}
	for _, args := range [][]string{
		{"version"},
		{"version", "-describe", "v0.1.0-dirty"},
		{"version", "-describe", "0458e9d"},
		{"version", "-describe", "v0.1.0-8-g0458e9d", "-release"},
		{"version", "-describe", "v0.2.0-rc.2-3-gabc1234", "-release"},
		{"version", "-describe", "v0.2.0-rc.01"},
		{"package", "-describe", "v0.1.0", "-out", t.TempDir()},
		{"unknown"},
	} {
		out.Reset()
		errOut.Reset()
		if code := run(args, &out, &errOut); code == 0 {
			t.Errorf("%v succeeded, stdout %q", args, out.String())
		}
	}
	out.Reset()
	errOut.Reset()
	if code := run([]string{"version", "-describe", "v0.2.0-rc.2", "-release"}, &out, &errOut); code != 0 || !strings.HasPrefix(out.String(), "SMITH_VERSION_KIND=prerelease\n") || !strings.Contains(out.String(), "SMITH_DEB_VERSION=0.2.0~rc.2\n") || !strings.Contains(out.String(), "SMITH_ARCH_VERSION=0.2.0rc.2\n") {
		t.Errorf("release candidate with -release: exit %d, stdout %q, stderr %q", code, out.String(), errOut.String())
	}
	out.Reset()
	errOut.Reset()
	if code := run([]string{"version", "-describe", "v0.1.0", "-release"}, &out, &errOut); code != 0 || !strings.HasPrefix(out.String(), "SMITH_VERSION_KIND=release\n") {
		t.Fatalf("release: exit %d, out %q, err %q", code, out.String(), errOut.String())
	}
}

// TestRenderCheckPassesOnTheCommittedFiles is the CI form of the sync test.
func TestRenderCheckPassesOnTheCommittedFiles(t *testing.T) {
	root, err := packaging.RepoRoot(".")
	if err != nil {
		t.Fatal(err)
	}
	var out, errOut bytes.Buffer
	if code := run([]string{"render", "-check", "-root", root}, &out, &errOut); code != 0 {
		t.Fatalf("render -check: exit %d\n%s%s", code, out.String(), errOut.String())
	}
}

// tarballRoot is a tree with everything `nfpmgen tarball` reads: the outputs
// of the build tasks, an images tree with a lock, and a changelog. With
// pinned, the lock pins the helpers that are there; otherwise its helper
// entry is PIN_REQUIRED.
func tarballRoot(t *testing.T, pinned bool) string {
	t.Helper()
	root := t.TempDir()
	write := func(name, content string, mode os.FileMode) {
		t.Helper()
		p := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), mode); err != nil {
			t.Fatal(err)
		}
	}
	for _, list := range [][]string{packaging.ClientBinaries, packaging.HostBinaries, packaging.HostHelpers} {
		for _, b := range list {
			write(packaging.DistBin+"/"+b, "host "+b, 0o755)
		}
	}
	helpers := "  smith-helpers: {version: PIN_REQUIRED}\n"
	if pinned {
		helpers = "  smith-helpers:\n    version: \"0.2.0\"\n    binaries:\n"
	}
	for _, h := range packaging.ImageHelpers {
		write(packaging.DistImageBin+"/"+h, "helper "+h, 0o755)
		if pinned {
			helpers += fmt.Sprintf("      %s: %x\n", h, sha256.Sum256([]byte("helper "+h)))
		}
	}
	write("images/versions.lock.yaml", `schema_version: 1
image:
  name: smith-runtime
  tag: t1
  base: {image: ubuntu:26.04, digest: sha256:0000000000000000000000000000000000000000000000000000000000000000}
components:
`+helpers, 0o644)
	write("images/interactive/Dockerfile", "FROM scratch\n", 0o644)
	write(packaging.ThirdPartyLicenses, "licenses\n", 0o644)
	write("LICENSE", "license\n", 0o644)
	write("README.md", "readme\n", 0o644)
	write("CHANGELOG.md", "# Changelog\n\n## [Unreleased]\n\n- pending\n\n## [0.2.0] - 2026-12-01\n\n- released\n", 0o644)
	return root
}

func runTarball(t *testing.T, root, describe string, release bool) (code int, outDir, stdout, stderr string) {
	t.Helper()
	outDir = filepath.Join(t.TempDir(), "release")
	args := []string{"tarball", "-root", root, "-describe", describe, "-epoch", "1764000000", "-out", outDir}
	if release {
		args = append(args, "-release")
	}
	var out, errOut bytes.Buffer
	code = run(args, &out, &errOut)
	return code, outDir, out.String(), errOut.String()
}

func TestTarballSubcommandWritesTheTarballItsSumAndTheNotes(t *testing.T) {
	root := tarballRoot(t, true)
	for describe, wantNotes := range map[string]string{"v0.2.0": "- released\n", "v0.3.0-rc.1": "- pending\n"} {
		code, outDir, stdout, stderr := runTarball(t, root, describe, true)
		if code != 0 {
			t.Fatalf("%s: exit %d\n%s%s", describe, code, stdout, stderr)
		}
		name := "smith-" + strings.TrimPrefix(describe, "v") + "-linux-amd64.tar.gz"
		data, err := os.ReadFile(filepath.Join(outDir, name))
		if err != nil {
			t.Fatal(err)
		}
		sums, err := os.ReadFile(filepath.Join(outDir, "SHA256SUMS"))
		if want := fmt.Sprintf("%x  %s\n", sha256.Sum256(data), name); err != nil || string(sums) != want {
			t.Fatalf("%s: SHA256SUMS = %q (%v), want %q", describe, sums, err, want)
		}
		notes, err := os.ReadFile(filepath.Join(outDir, "RELEASE_NOTES.md"))
		if err != nil || string(notes) != wantNotes {
			t.Fatalf("%s: notes = %q (%v), want %q", describe, notes, err, wantNotes)
		}
		if !strings.Contains(stdout, "the image lock pins these helpers") || !strings.Contains(stdout, "  smith-session-init\n") {
			t.Fatalf("%s: stdout = %q", describe, stdout)
		}
	}
}

func TestTarballSubcommandReleaseGates(t *testing.T) {
	pinned, unpinned := tarballRoot(t, true), tarballRoot(t, false)
	stale := tarballRoot(t, true)
	if err := os.WriteFile(filepath.Join(stale, "dist", "image-bin", "smith-connect"), []byte("changed since the pin"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, root, describe, want string
	}{
		{"a commit after the tag", pinned, "v0.2.0-3-gabc1234", "not a clean exact tag"},
		{"a dirty tree at the tag", pinned, "v0.2.0-dirty", "not a clean exact tag"},
		{"a tag of another form", pinned, "v0.2.0-beta.1", "vX.Y.Z-rc.N"},
		{"an unresolved pin", unpinned, "v0.2.0", "unresolved pins"},
		{"a helper that differs from its pin", stale, "v0.2.0", "smith-connect"},
		{"no changelog section", pinned, "v0.4.0", "## [0.4.0]"},
	} {
		code, outDir, stdout, stderr := runTarball(t, tc.root, tc.describe, true)
		if code == 0 || !strings.Contains(stderr, tc.want) {
			t.Errorf("%s: exit %d, stderr %q, want %q\n%s", tc.name, code, stderr, tc.want, stdout)
		}
		if entries, _ := os.ReadDir(outDir); len(entries) != 0 {
			t.Errorf("%s: a refused release left %d file(s) in the output directory", tc.name, len(entries))
		}
	}
}

// Without -release the same tree gives a development tarball, and the
// output says what a release would have refused.
func TestTarballSubcommandDevelopmentBuild(t *testing.T) {
	code, outDir, stdout, stderr := runTarball(t, tarballRoot(t, false), "v0.2.0-3-gabc1234", false)
	if code != 0 {
		t.Fatalf("exit %d\n%s%s", code, stdout, stderr)
	}
	if !strings.Contains(stdout, "development tarball: ") || !strings.Contains(stdout, "unresolved pins") {
		t.Fatalf("stdout = %q", stdout)
	}
	if _, err := os.Stat(filepath.Join(outDir, "smith-0.2.0-3-gabc1234-linux-amd64.tar.gz")); err != nil {
		t.Fatal(err)
	}
}

// -pins is the lock gate alone: it holds on any commit, and refuses what
// -release would refuse about the lock.
func TestTarballSubcommandPinsGate(t *testing.T) {
	gate := func(root string) (int, string, string) {
		outDir := filepath.Join(t.TempDir(), "release")
		var out, errOut bytes.Buffer
		code := run([]string{"tarball", "-root", root, "-describe", "v0.2.0-3-gabc1234", "-epoch", "1764000000", "-out", outDir, "-pins"}, &out, &errOut)
		return code, out.String(), errOut.String()
	}
	if code, stdout, stderr := gate(tarballRoot(t, true)); code != 0 || !strings.Contains(stdout, "the image lock pins these helpers") {
		t.Fatalf("pinned: exit %d\n%s%s", code, stdout, stderr)
	}
	if code, _, stderr := gate(tarballRoot(t, false)); code == 0 || !strings.Contains(stderr, "unresolved pins") {
		t.Fatalf("unpinned: exit %d, stderr %q", code, stderr)
	}
}
