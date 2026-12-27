package packaging

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// Version is what `git describe --tags --always --dirty` says about the tree,
// mapped to the version fields of each package format.
//
// A release build is an exact tag vX.Y.Z on a clean tree and becomes X.Y.Z
// with release 1 everywhere. A development build is N commits after the tag
// and must sort AFTER X.Y.Z in every format (it is newer than the release,
// so an installed release must upgrade to it and not the other way round)
// and BEFORE the next patch release X.Y.Z+1, while carrying N and the commit
// hash. Each format has its own post-release separator, verified against the
// comparison rules of the format:
//
//   - deb: X.Y.Z+dev.N.gHASH (Debian Policy 5.6.12: after the common prefix
//     the end of a string sorts before every character except "~", so "+..."
//     sorts after "" and before ".1", the next patch component);
//   - rpm: X.Y.Z^dev.N.gHASH (rpm's rpmvercmp: "^" sorts after the end of the
//     version but before any other character, which is exactly the
//     post-release snapshot operator Fedora's versioning guideline uses);
//   - Arch: X.Y.Z.dev.N.gHASH (pacman's vercmp: a remaining segment that
//     starts with a separator beats the end of the string, "1.0 < 1.0.a",
//     while "1.0a < 1.0", so the dot before dev is what makes it newer; pkgver
//     may not contain a hyphen, and "-" of the describe output becomes ".").
//
// A release candidate is a tag vX.Y.Z-rc.N (ADR-0042 D1) and must sort BEFORE
// X.Y.Z in every format, so that the release replaces its candidates, and
// candidates must sort among themselves by N as a number. Again each format
// has its own way:
//
//   - deb: X.Y.Z~rc.N (Debian Policy 5.6.12: "~" sorts before everything,
//     the end of the string included);
//   - rpm: X.Y.Z~rc.N (rpmvercmp gives "~" the same meaning; Fedora's
//     versioning guideline writes pre-releases this way);
//   - Arch: X.Y.Zrc.N (pacman's vercmp knows no "~"; a remaining segment
//     that starts with a letter loses against the end of the string,
//     "1.0rc < 1.0", so the letters follow the patch number directly).
//
// A development build after a candidate takes the candidate's version and
// the same development suffix as above (X.Y.Z~rc.N+dev.N.gHASH,
// X.Y.Z~rc.N^dev.N.gHASH, X.Y.Zrc.N.dev.N.gHASH): newer than the candidate,
// older than the next candidate and than the release.
//
// A dirty tree gets the visible marker ".dirty" appended in every format,
// which sorts after the clean development version. A dirty tree at an exact
// tag is refused: such a build would carry the release version without being
// the release.
type Version struct {
	Base    string // X.Y.Z from the tag
	RC      int    // N of a release candidate tag vX.Y.Z-rc.N; 0 for a release tag
	Commits int    // commits since the tag; 0 for an exact tag
	Hash    string // abbreviated commit hash, without the g prefix; "" for an exact tag
	Dirty   bool
	release int // rebuild counter of the same source; 1 unless bumped
}

var hashOnlyRe = regexp.MustCompile(`^[0-9a-f]{7,40}(-dirty)?$`)

// ParseDescribe maps the output of `git describe --tags --always --dirty`.
// Accepted: vX.Y.Z and vX.Y.Z-rc.N, each also with -N-gHASH and with -dirty
// (the exact tag only with an error); the tag forms are the ones
// ParseReleaseDescribe takes for the tarball. Refused with a clear message: a
// bare hash (no tag reachable, which a shallow clone in CI produces) and any
// other tag, because only those two forms name a release (ADR-0042 D1) and
// have a mapping. A number with a leading zero is such another tag.
func ParseDescribe(s string) (Version, error) {
	s = strings.TrimSpace(s)
	if hashOnlyRe.MatchString(s) {
		return Version{}, fmt.Errorf("git describe gave %q: no vX.Y.Z or vX.Y.Z-rc.N tag is reachable from HEAD (a shallow clone?); packages need a release tag to derive their version from", s)
	}
	m := releaseDescribeRe.FindStringSubmatch(s)
	if m == nil {
		return Version{}, fmt.Errorf("git describe gave %q, which is not vX.Y.Z or vX.Y.Z-rc.N (optionally with -N-gHASH and -dirty; no number with a leading zero, N from 1); no other tag form has a package version mapping", s)
	}
	v := Version{Base: m[1], Hash: m[4], Dirty: m[5] != "", release: 1}
	if m[2] != "" {
		n, err := strconv.Atoi(m[2])
		if err != nil || n == 0 {
			return Version{}, fmt.Errorf("git describe gave %q: the release candidate number must be a positive integer", s)
		}
		v.RC = n
	}
	if m[3] != "" {
		n, err := strconv.Atoi(m[3])
		if err != nil || n == 0 {
			return Version{}, fmt.Errorf("git describe gave %q: the commit count must be a positive integer", s)
		}
		v.Commits = n
	}
	if v.Commits == 0 && v.Dirty {
		return Version{}, fmt.Errorf("git describe gave %q: the tree is dirty at the tag %s; commit or stash the changes, or build from a commit after the tag to get a development version", s, v.tag())
	}
	return v, nil
}

// IsRelease reports an exact, clean tag: a release or a release candidate.
func (v Version) IsRelease() bool { return v.Commits == 0 && v.Hash == "" && !v.Dirty }

// Prerelease reports a release candidate tag.
func (v Version) Prerelease() bool { return v.RC > 0 }

// tag is the tag the version was derived from.
func (v Version) tag() string {
	if v.RC > 0 {
		return fmt.Sprintf("v%s-rc.%d", v.Base, v.RC)
	}
	return "v" + v.Base
}

// base is the version of the tag itself in the format: X.Y.Z, or the
// candidate spelled the way the format sorts before X.Y.Z.
func (v Version) base(f Format) string {
	if v.RC == 0 {
		return v.Base
	}
	if f == FormatArch {
		return fmt.Sprintf("%src.%d", v.Base, v.RC)
	}
	return fmt.Sprintf("%s~rc.%d", v.Base, v.RC)
}

// suffix is the development part after the format's separator.
func (v Version) suffix() string {
	if v.IsRelease() {
		return ""
	}
	s := fmt.Sprintf("dev.%d.g%s", v.Commits, v.Hash)
	if v.Dirty {
		s += ".dirty"
	}
	return s
}

// Fields returns the version and release nfpm gets for the format, before
// any target release suffix.
func (v Version) Fields(f Format) (version, release string) {
	release = strconv.Itoa(v.release)
	base, suffix := v.base(f), v.suffix()
	if suffix == "" {
		return base, release
	}
	switch f {
	case FormatDeb:
		return base + "+" + suffix, release
	case FormatRPM:
		return base + "^" + suffix, release
	default:
		return base + "." + suffix, release
	}
}

// Env returns the environment lines `task packages` and CI read: one
// SMITH_<TARGET>_VERSION and SMITH_<TARGET>_RELEASE pair per build target
// (ARCH, DEB, RPM for the smith rpm, FEDORA, SUSE, EL with their release
// suffix), plus SMITH_VERSION_KIND: release, prerelease (an exact release
// candidate tag) or dev. Values are plain shell words, safe to source
// without quoting.
func (v Version) Env() []string {
	kind := "dev"
	switch {
	case v.IsRelease() && v.Prerelease():
		kind = "prerelease"
	case v.IsRelease():
		kind = "release"
	}
	lines := []string{"SMITH_VERSION_KIND=" + kind}
	seen := map[string]bool{}
	for _, b := range Builds() {
		if seen[b.Target] {
			continue
		}
		seen[b.Target] = true
		ver, rel := v.Fields(b.Format)
		key := strings.ToUpper(b.Target)
		lines = append(lines, fmt.Sprintf("SMITH_%s_VERSION=%s", key, ver), fmt.Sprintf("SMITH_%s_RELEASE=%s", key, rel+b.ReleaseSuffix))
	}
	return lines
}
