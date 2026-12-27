package packaging

import (
	"archive/tar"
	"compress/gzip"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// The release tarball (ADR-0042 D2) is a build tree without the sources: the
// layout `task build` leaves in a clone, so `bin/smith install` works in the
// extracted directory exactly as it does in a source tree. bin/ holds the
// host binaries, bin/linux-amd64/ the image helpers the lock pins, images/
// the recipes and the lock a package would ship.

// DistBin is where `task build` writes the host binaries, relative to the
// repository root.
const DistBin = "bin"

// TarballImageBin is the directory of the image helpers inside the tarball:
// the default --helpers-dir of smith-imagebuild in tarball mode.
const TarballImageBin = "bin/linux-amd64"

// TarballPlatform names the platform of the binaries in the tarball's file
// name. The image helpers are linux/amd64 by definition; the host binaries
// are built for the same platform by the release workflow.
const TarballPlatform = "linux-amd64"

// ReleaseVersion is what `git describe --tags --always --dirty` says about
// the tree a tarball is built from. Unlike Version it maps nothing to the
// version fields of a package format: the tarball carries the describe
// string as it is, without the leading v, and is also built where no tag is
// reachable.
type ReleaseVersion struct {
	// Label is the describe string without the leading v: 0.2.0, 0.2.0-rc.1,
	// 0.2.0-rc.1-4-gabc1234-dirty, or a bare commit hash when no tag is
	// reachable.
	Label string
	// Base is X.Y.Z of the tag, "" for a bare hash.
	Base string
	// RC is N of a release candidate tag vX.Y.Z-rc.N, 0 otherwise.
	RC int
	// exact is a clean tree at the tag itself.
	exact bool
}

// releaseDescribeRe is the one definition of the tag forms, for the tarball
// and for the packages (ParseDescribe). No number has a leading zero, as in
// Semantic Versioning: v0.2.0-rc.01 would otherwise be a second tag with the
// package version of v0.2.0-rc.1, and the package managers compare the
// numbers, not the spelling.
var releaseDescribeRe = regexp.MustCompile(`^v((?:0|[1-9]\d*)\.(?:0|[1-9]\d*)\.(?:0|[1-9]\d*))(?:-rc\.([1-9]\d*))?(?:-(\d+)-g([0-9a-f]+))?(-dirty)?$`)

// ParseReleaseDescribe maps the output of `git describe --tags --always
// --dirty`. Accepted: vX.Y.Z and vX.Y.Z-rc.N, each also with -N-gHASH and
// -dirty, and a bare hash. Any other tag is refused: a release is named by
// one of the two forms (ADR-0042 D1).
func ParseReleaseDescribe(s string) (ReleaseVersion, error) {
	s = strings.TrimSpace(s)
	if hashOnlyRe.MatchString(s) {
		return ReleaseVersion{Label: s}, nil
	}
	m := releaseDescribeRe.FindStringSubmatch(s)
	if m == nil {
		return ReleaseVersion{}, fmt.Errorf("git describe gave %q, which is not vX.Y.Z or vX.Y.Z-rc.N (optionally with -N-gHASH and -dirty; no number with a leading zero, N from 1)", s)
	}
	v := ReleaseVersion{Label: strings.TrimPrefix(s, "v"), Base: m[1], exact: m[3] == "" && m[5] == ""}
	if m[2] != "" {
		n, err := strconv.Atoi(m[2])
		if err != nil || n == 0 {
			return ReleaseVersion{}, fmt.Errorf("git describe gave %q: the release candidate number must be a positive integer", s)
		}
		v.RC = n
	}
	return v, nil
}

// IsRelease reports a clean tree at a release tag.
func (v ReleaseVersion) IsRelease() bool { return v.exact }

// Prerelease reports a release candidate tag.
func (v ReleaseVersion) Prerelease() bool { return v.RC > 0 }

// TopDir is the single directory the tarball extracts into.
func (v ReleaseVersion) TopDir() string { return "smith-" + v.Label }

// TarballName is the file name of the tarball.
func (v ReleaseVersion) TarballName() string {
	return v.TopDir() + "-" + TarballPlatform + ".tar.gz"
}

// TarballContents lists the files of the release tarball. Src is relative to
// the repository root, Dst to the tarball's top directory. It needs the
// outputs of `task build`, `task image-helpers` and `task licenses`.
//
// The host builds of the image helper commands, which `task build` also
// writes into bin/, are left out on purpose: nothing on the host runs them,
// and a second file of the same name with other bytes next to the pinned one
// would only invite a mix-up.
func TarballContents(root string) ([]Content, error) {
	var c []Content
	for _, list := range [][]string{ClientBinaries, HostBinaries, HostHelpers} {
		for _, b := range list {
			c = append(c, Content{Src: DistBin + "/" + b, Dst: "bin/" + b, Mode: 0o755})
		}
	}
	for _, h := range ImageHelpers {
		c = append(c, Content{Src: DistImageBin + "/" + h, Dst: TarballImageBin + "/" + h, Mode: 0o755})
	}
	images, err := ImageFiles(root)
	if err != nil {
		return nil, err
	}
	for _, f := range images {
		c = append(c, Content{Src: "images/" + f.Rel, Dst: "images/" + f.Rel, Mode: f.Mode, Dir: f.Dir})
	}
	c = append(c,
		Content{Src: "LICENSE", Dst: "LICENSE", Mode: 0o644},
		Content{Src: "README.md", Dst: "README.md", Mode: 0o644},
		Content{Src: ThirdPartyLicenses, Dst: "THIRD_PARTY_LICENSES", Mode: 0o644},
	)
	return c, nil
}

// WriteTarball writes contents as a gzip-compressed tar under the directory
// top. The archive is reproducible: entries sorted by name, every directory
// written explicitly, owner and group 0 without names, every timestamp
// epoch, and a gzip header without a name or a time. Two runs over the same
// files with the same Go give the same bytes, so a published checksum can be
// compared with a local build of the tag.
//
// Every source must be a regular file; a symlink is refused, as the image
// pipeline refuses one in its build context.
func WriteTarball(w io.Writer, root, top string, contents []Content, epoch int64) error {
	type entry struct {
		name string // slash-separated, under top
		src  string // "" for a directory
		mode int
	}
	entries := map[string]entry{top: {name: top, mode: 0o755}}
	for _, c := range contents {
		name := path.Join(top, c.Dst)
		for d := path.Dir(name); d != top && d != "." && d != "/"; d = path.Dir(d) {
			if _, ok := entries[d]; !ok {
				entries[d] = entry{name: d, mode: 0o755}
			}
		}
		if prev, ok := entries[name]; ok && (prev.src != "" || !c.Dir) {
			return fmt.Errorf("tarball entry %s is listed twice", name)
		}
		if c.Dir {
			entries[name] = entry{name: name, mode: c.Mode}
			continue
		}
		entries[name] = entry{name: name, src: filepath.Join(root, filepath.FromSlash(c.Src)), mode: c.Mode}
	}
	names := make([]string, 0, len(entries))
	for name := range entries {
		names = append(names, name)
	}
	sort.Strings(names)

	zw, err := gzip.NewWriterLevel(w, gzip.BestCompression)
	if err != nil {
		return err
	}
	tw := tar.NewWriter(zw)
	mtime := time.Unix(epoch, 0).UTC()
	for _, name := range names {
		e := entries[name]
		hdr := &tar.Header{Name: e.name, Mode: int64(e.mode), ModTime: mtime}
		if e.src == "" {
			hdr.Typeflag = tar.TypeDir
			hdr.Name += "/"
			if err := tw.WriteHeader(hdr); err != nil {
				return err
			}
			continue
		}
		st, err := os.Lstat(e.src)
		if err != nil {
			return fmt.Errorf("tarball source missing: %w (run task build, task image-helpers and task licenses first)", err)
		}
		if !st.Mode().IsRegular() {
			return fmt.Errorf("tarball source %s is not a regular file; the tarball ships regular files only", e.src)
		}
		data, err := os.ReadFile(e.src)
		if err != nil {
			return err
		}
		hdr.Typeflag = tar.TypeReg
		hdr.Size = int64(len(data))
		if err := tw.WriteHeader(hdr); err != nil {
			return err
		}
		if _, err := tw.Write(data); err != nil {
			return err
		}
	}
	if err := tw.Close(); err != nil {
		return err
	}
	return zw.Close()
}

// ReleaseNotes returns the text of a GitHub Release: the section of
// CHANGELOG.md for the version (ADR-0017, addendum of 21 November 2026). A
// release vX.Y.Z takes the section headed `## [X.Y.Z]`; a release candidate
// and a development build take `## [Unreleased]`, which is what a candidate
// is a candidate of. A missing or empty section is an error: a release
// without notes is not published.
func ReleaseNotes(changelog string, v ReleaseVersion) (string, error) {
	section := "Unreleased"
	if v.IsRelease() && !v.Prerelease() {
		section = v.Base
	}
	heading := "## [" + section + "]"
	var body []string
	found := false
	for _, line := range strings.Split(changelog, "\n") {
		switch {
		case found && strings.HasPrefix(line, "## "):
			return finishNotes(heading, body)
		case found:
			body = append(body, line)
		case line == heading || strings.HasPrefix(line, heading+" "):
			found = true
		}
	}
	if !found {
		return "", fmt.Errorf("CHANGELOG.md has no section %q", heading)
	}
	return finishNotes(heading, body)
}

func finishNotes(heading string, body []string) (string, error) {
	text := strings.TrimSpace(strings.Join(body, "\n"))
	if text == "" {
		return "", fmt.Errorf("the section %q of CHANGELOG.md is empty", heading)
	}
	return text + "\n", nil
}
