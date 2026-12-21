package packaging

import (
	"os/exec"
	"strconv"
	"strings"
	"testing"
)

func TestParseDescribeMapping(t *testing.T) {
	cases := []struct {
		in                      string
		release, dirty          bool
		deb, rpm, arch, relFild string
	}{
		{"v0.1.0", true, false, "0.1.0", "0.1.0", "0.1.0", "1"},
		{"v0.1.0-8-g0458e9d", false, false, "0.1.0+dev.8.g0458e9d", "0.1.0^dev.8.g0458e9d", "0.1.0.dev.8.g0458e9d", "1"},
		{"v0.1.0-8-g0458e9d-dirty", false, true, "0.1.0+dev.8.g0458e9d.dirty", "0.1.0^dev.8.g0458e9d.dirty", "0.1.0.dev.8.g0458e9d.dirty", "1"},
		{"v12.3.44-120-gabcdef0123", false, false, "12.3.44+dev.120.gabcdef0123", "12.3.44^dev.120.gabcdef0123", "12.3.44.dev.120.gabcdef0123", "1"},
		{"v0.2.0-rc.2", true, false, "0.2.0~rc.2", "0.2.0~rc.2", "0.2.0rc.2", "1"},
		{"v0.2.0-rc.12\n", true, false, "0.2.0~rc.12", "0.2.0~rc.12", "0.2.0rc.12", "1"},
		{"v0.2.0-rc.2-27-ge952c6d", false, false, "0.2.0~rc.2+dev.27.ge952c6d", "0.2.0~rc.2^dev.27.ge952c6d", "0.2.0rc.2.dev.27.ge952c6d", "1"},
		{"v0.2.0-rc.2-27-ge952c6d-dirty", false, true, "0.2.0~rc.2+dev.27.ge952c6d.dirty", "0.2.0~rc.2^dev.27.ge952c6d.dirty", "0.2.0rc.2.dev.27.ge952c6d.dirty", "1"},
	}
	for _, c := range cases {
		v, err := ParseDescribe(c.in)
		if err != nil {
			t.Fatalf("%s: %v", c.in, err)
		}
		if v.IsRelease() != c.release || v.Dirty != c.dirty {
			t.Errorf("%s: release=%v dirty=%v", c.in, v.IsRelease(), v.Dirty)
		}
		for f, want := range map[Format]string{FormatDeb: c.deb, FormatRPM: c.rpm, FormatArch: c.arch} {
			ver, rel := v.Fields(f)
			if ver != want || rel != c.relFild {
				t.Errorf("%s %s = %s-%s, want %s-%s", c.in, f, ver, rel, want, c.relFild)
			}
			if f == FormatArch && strings.Contains(ver, "-") {
				t.Errorf("%s: Arch pkgver %q contains a hyphen", c.in, ver)
			}
		}
	}
	for _, bad := range []string{"", "v0.1.0-dirty", "0458e9d", "0458e9d-dirty", "v0.2.0-rc1", "v0.2.0-rc1-3-gabc1234", "0.1.0", "v0.1", "v0.1.0-0-g0458e9d", "v0.1.0-8-g0458e9d-dirty-dirty", "v0.2.0-rc.0", "v0.2.0-rc.2-dirty", "v0.2.0-rc.2-0-ge952c6d", "v0.2.0-beta.1", "v0.2.0-rc.2-rc.3", "v0.2.0-rc.-1", "v0.2.0-rc.01", "v0.2.0-rc.02-3-gabc1234", "v0.02.0", "v00.2.0", "v0.2.01"} {
		if _, err := ParseDescribe(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	if _, err := ParseDescribe("v0.1.0-dirty"); err == nil || !strings.Contains(err.Error(), "dirty") || !strings.Contains(err.Error(), "v0.1.0") {
		t.Errorf("dirty release error = %v", err)
	}
	if _, err := ParseDescribe("v0.2.0-rc.2-dirty"); err == nil || !strings.Contains(err.Error(), "dirty") || !strings.Contains(err.Error(), "v0.2.0-rc.2;") {
		t.Errorf("dirty release candidate error = %v", err)
	}
	if _, err := ParseDescribe("v0.2.0-beta.1"); err == nil || !strings.Contains(err.Error(), "vX.Y.Z-rc.N") {
		t.Errorf("other tag form error = %v", err)
	}
	if rc := mustParseDescribe(t, "v0.2.0-rc.2"); !rc.Prerelease() || rc.RC != 2 || rc.Base != "0.2.0" {
		t.Errorf("release candidate = %+v", rc)
	}
	if rel := mustParseDescribe(t, "v0.2.0"); rel.Prerelease() {
		t.Error("a release tag reports a release candidate")
	}
	if _, err := ParseDescribe("0458e9d"); err == nil || !strings.Contains(err.Error(), "tag") {
		t.Errorf("no-tag error = %v", err)
	}
}

// mustParseDescribe stops the test on an input that does not parse: a zero
// Version sorts below everything, so a comparison with it would pass for the
// wrong reason.
func mustParseDescribe(t *testing.T, s string) Version {
	t.Helper()
	v, err := ParseDescribe(s)
	if err != nil {
		t.Fatalf("%s: %v", s, err)
	}
	return v
}

func TestVersionEnv(t *testing.T) {
	v, err := ParseDescribe("v0.1.0-8-g0458e9d")
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Join(v.Env(), "\n")
	want := strings.Join([]string{
		"SMITH_VERSION_KIND=dev",
		"SMITH_ARCH_VERSION=0.1.0.dev.8.g0458e9d", "SMITH_ARCH_RELEASE=1",
		"SMITH_DEB_VERSION=0.1.0+dev.8.g0458e9d", "SMITH_DEB_RELEASE=1",
		"SMITH_RPM_VERSION=0.1.0^dev.8.g0458e9d", "SMITH_RPM_RELEASE=1",
		"SMITH_FEDORA_VERSION=0.1.0^dev.8.g0458e9d", "SMITH_FEDORA_RELEASE=1.fedora",
		"SMITH_SUSE_VERSION=0.1.0^dev.8.g0458e9d", "SMITH_SUSE_RELEASE=1.suse",
		"SMITH_EL_VERSION=0.1.0^dev.8.g0458e9d", "SMITH_EL_RELEASE=1.el",
	}, "\n")
	if got != want {
		t.Errorf("env:\n%s\nwant:\n%s", got, want)
	}
	rel := mustParseDescribe(t, "v0.1.0")
	if env := rel.Env(); env[0] != "SMITH_VERSION_KIND=release" || env[2] != "SMITH_ARCH_RELEASE=1" {
		t.Errorf("release env = %v", env)
	}
	rc := mustParseDescribe(t, "v0.2.0-rc.2")
	if env := rc.Env(); env[0] != "SMITH_VERSION_KIND=prerelease" || env[1] != "SMITH_ARCH_VERSION=0.2.0rc.2" || env[3] != "SMITH_DEB_VERSION=0.2.0~rc.2" || env[7] != "SMITH_FEDORA_VERSION=0.2.0~rc.2" || env[8] != "SMITH_FEDORA_RELEASE=1.fedora" {
		t.Errorf("release candidate env = %v", env)
	}
	rcDev := mustParseDescribe(t, "v0.2.0-rc.2-27-ge952c6d")
	if env := rcDev.Env(); env[0] != "SMITH_VERSION_KIND=dev" {
		t.Errorf("development build after a release candidate: env = %v", env)
	}
}

// TestDevelopmentVersionsSortAfterTheRelease proves the ordering claims of
// version.go with reference implementations of the comparison algorithms of
// dpkg (Debian Policy 5.6.12), rpm (rpmvercmp with ~ and ^) and pacman
// (libalpm), and where pacman's own vercmp binary is on PATH it also requires
// the pacman reference to agree with it.
func TestDevelopmentVersionsSortAfterTheRelease(t *testing.T) {
	release := mustParseDescribe(t, "v0.1.0")
	dev := mustParseDescribe(t, "v0.1.0-8-g0458e9d")
	dev9 := mustParseDescribe(t, "v0.1.0-9-g1111111")
	dev10 := mustParseDescribe(t, "v0.1.0-10-g2222222")
	dirty := mustParseDescribe(t, "v0.1.0-8-g0458e9d-dirty")
	nextPatch := mustParseDescribe(t, "v0.1.1")
	nextMinor := mustParseDescribe(t, "v0.2.0")
	rc1 := mustParseDescribe(t, "v0.2.0-rc.1")
	rc2 := mustParseDescribe(t, "v0.2.0-rc.2")
	rc3 := mustParseDescribe(t, "v0.2.0-rc.3")
	rc10 := mustParseDescribe(t, "v0.2.0-rc.10")
	rcDev := mustParseDescribe(t, "v0.2.0-rc.2-27-ge952c6d")
	rcDev28 := mustParseDescribe(t, "v0.2.0-rc.2-28-g3333333")
	rcDirty := mustParseDescribe(t, "v0.2.0-rc.2-27-ge952c6d-dirty")
	rc9Dev := mustParseDescribe(t, "v0.2.0-rc.9-3-g4444444")
	rc9Dev10 := mustParseDescribe(t, "v0.2.0-rc.9-10-g5555555")
	minorDev := mustParseDescribe(t, "v0.2.0-1-g6666666")
	pairs := []struct {
		older, newer Version
		why          string
	}{
		{release, dev, "a development build after the tag is newer than the release"},
		{dev, dirty, "the dirty marker sorts after the clean development build"},
		{dev, dev9, "more commits since the tag is newer"},
		{dev9, dev10, "the commit count compares numerically, not lexically"},
		{dev, nextPatch, "a development build stays below the next patch release"},
		{dirty, nextPatch, "so does a dirty one"},
		{dev, nextMinor, "and below the next minor release"},
		{rc1, nextMinor, "a release candidate is older than its release"},
		{rc1, rc2, "a later candidate is newer"},
		{rc2, rc10, "the candidate number compares numerically, not lexically"},
		{rc10, nextMinor, "also with two digits"},
		{nextPatch, rc1, "a candidate is newer than every release before it"},
		{dev, rc1, "and newer than a development build after the release before it"},
		{dirty, rc1, "a dirty one too"},
		{rc2, rcDev, "a development build after a candidate is newer than the candidate"},
		{rcDev, rcDirty, "the dirty marker sorts after it"},
		{rcDev, rc3, "it stays below the next candidate"},
		{rcDirty, rc3, "so does a dirty one"},
		{rcDev, nextMinor, "and below the release"},
		{rcDirty, nextMinor, "so does a dirty one"},
		{rcDev, rcDev28, "more commits since the candidate is newer"},
		{rc9Dev, rc9Dev10, "the commit count after a candidate compares numerically"},
		{rc9Dev10, rc10, "a development build after candidate 9 stays below candidate 10"},
		{rc10, minorDev, "a development build after the release is newer than every candidate of it"},
		{rcDirty, minorDev, "and newer than a development build after a candidate"},
	}
	full := func(v Version, f Format) string {
		ver, rel := v.Fields(f)
		return ver + "-" + rel
	}
	for _, p := range pairs {
		if c := debCompare(full(p.older, FormatDeb), full(p.newer, FormatDeb)); c >= 0 {
			t.Errorf("deb: %s: %s should sort before %s (got %d)", p.why, full(p.older, FormatDeb), full(p.newer, FormatDeb), c)
		}
		if c := rpmCompareEVR(full(p.older, FormatRPM), full(p.newer, FormatRPM)); c >= 0 {
			t.Errorf("rpm: %s: %s should sort before %s (got %d)", p.why, full(p.older, FormatRPM), full(p.newer, FormatRPM), c)
		}
	}
	// The rpm smith-host release carries a variant suffix; smith requires
	// `smith = version`, and the versions must still order the same way.
	if rpmCompareEVR("0.1.0-1.fedora", "0.1.0^dev.8.g0458e9d-1.fedora") >= 0 || rpmCompareEVR("0.2.0~rc.2-1.fedora", "0.2.0-1.fedora") >= 0 {
		t.Error("rpm: variant release suffix breaks the ordering")
	}
	// pacman: the reference implementation everywhere, and pacman's own
	// vercmp where it is installed, which must agree with the reference.
	for _, p := range pairs {
		a, b := full(p.older, FormatArch), full(p.newer, FormatArch)
		if c := pacmanCompare(a, b); c >= 0 {
			t.Errorf("pacman: %s: %s should sort before %s (got %d)", p.why, a, b, c)
		}
	}
	vercmp, err := exec.LookPath("vercmp")
	if err != nil {
		t.Log("pacman's vercmp is not on PATH; the Arch ordering rests on the reference implementation here")
		return
	}
	for _, p := range pairs {
		a, b := full(p.older, FormatArch), full(p.newer, FormatArch)
		for _, args := range [][2]string{{a, b}, {b, a}} {
			out, err := exec.Command(vercmp, args[0], args[1]).Output()
			if err != nil {
				t.Fatal(err)
			}
			n, err := strconv.Atoi(strings.TrimSpace(string(out)))
			if err != nil {
				t.Fatalf("vercmp %s %s printed %q", args[0], args[1], out)
			}
			if ref := sign(pacmanCompare(args[0], args[1])); ref != n {
				t.Errorf("pacman vercmp %s %s = %d, the reference implementation says %d", args[0], args[1], n, ref)
			}
		}
	}
}

// debCompare implements the version comparison of Debian Policy 5.6.12
// (dpkg's verrevcmp): epoch, upstream version and revision; within a part,
// alternating non-digit and digit runs, where in a non-digit run letters
// sort before non-letters, "~" sorts before everything including the end of
// the part, and the end sorts before every other character.
func debCompare(a, b string) int {
	ua, ra := splitDebRevision(a)
	ub, rb := splitDebRevision(b)
	if c := verrevcmp(ua, ub); c != 0 {
		return c
	}
	return verrevcmp(ra, rb)
}

func splitDebRevision(v string) (string, string) {
	if i := strings.LastIndex(v, "-"); i >= 0 {
		return v[:i], v[i+1:]
	}
	return v, ""
}

func debOrder(c byte) int {
	switch {
	case c >= '0' && c <= '9':
		return 0
	case (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z'):
		return int(c)
	case c == '~':
		return -1
	case c != 0:
		return int(c) + 256
	}
	return 0
}

func verrevcmp(a, b string) int {
	at := func(s string, i int) byte {
		if i < len(s) {
			return s[i]
		}
		return 0
	}
	isDigit := func(c byte) bool { return c >= '0' && c <= '9' }
	i, j := 0, 0
	for i < len(a) || j < len(b) {
		firstDiff := 0
		for (i < len(a) && !isDigit(a[i])) || (j < len(b) && !isDigit(b[j])) {
			ac, bc := debOrder(at(a, i)), debOrder(at(b, j))
			if ac != bc {
				return ac - bc
			}
			i++
			j++
		}
		for i < len(a) && a[i] == '0' {
			i++
		}
		for j < len(b) && b[j] == '0' {
			j++
		}
		for i < len(a) && isDigit(a[i]) && j < len(b) && isDigit(b[j]) {
			if firstDiff == 0 {
				firstDiff = int(a[i]) - int(b[j])
			}
			i++
			j++
		}
		if i < len(a) && isDigit(a[i]) {
			return 1
		}
		if j < len(b) && isDigit(b[j]) {
			return -1
		}
		if firstDiff != 0 {
			return firstDiff
		}
	}
	return 0
}

// rpmCompareEVR compares version-release pairs with rpmvercmp, version first.
func rpmCompareEVR(a, b string) int {
	va, ra := splitDebRevision(a)
	vb, rb := splitDebRevision(b)
	if c := rpmvercmp(va, vb); c != 0 {
		return c
	}
	return rpmvercmp(ra, rb)
}

// rpmvercmp is rpm's segment comparison (rpmio/rpmvercmp.c): runs of digits
// or letters compared numerically or lexically, separators ignored, "~"
// sorting before everything including the end, "^" sorting after the end but
// before any other character, and a version with segments left over winning.
func rpmvercmp(a, b string) int {
	isAlnum := func(c byte) bool {
		return (c >= '0' && c <= '9') || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
	}
	isDigit := func(c byte) bool { return c >= '0' && c <= '9' }
	i, j := 0, 0
	for i < len(a) || j < len(b) {
		for i < len(a) && !isAlnum(a[i]) && a[i] != '~' && a[i] != '^' {
			i++
		}
		for j < len(b) && !isAlnum(b[j]) && b[j] != '~' && b[j] != '^' {
			j++
		}
		ta := i < len(a) && a[i] == '~'
		tb := j < len(b) && b[j] == '~'
		if ta || tb {
			if !ta {
				return 1
			}
			if !tb {
				return -1
			}
			i++
			j++
			continue
		}
		ca := i < len(a) && a[i] == '^'
		cb := j < len(b) && b[j] == '^'
		if ca || cb {
			switch {
			case i >= len(a):
				return -1
			case j >= len(b):
				return 1
			case !ca:
				return 1
			case !cb:
				return -1
			}
			i++
			j++
			continue
		}
		if i >= len(a) || j >= len(b) {
			break
		}
		si, sj := i, j
		num := isDigit(a[i])
		if num {
			for i < len(a) && isDigit(a[i]) {
				i++
			}
			for j < len(b) && isDigit(b[j]) {
				j++
			}
		} else {
			for i < len(a) && isAlnum(a[i]) && !isDigit(a[i]) {
				i++
			}
			for j < len(b) && isAlnum(b[j]) && !isDigit(b[j]) {
				j++
			}
		}
		one, two := a[si:i], b[sj:j]
		if two == "" {
			if num {
				return 1
			}
			return -1
		}
		if num {
			one, two = strings.TrimLeft(one, "0"), strings.TrimLeft(two, "0")
			if len(one) != len(two) {
				if len(one) > len(two) {
					return 1
				}
				return -1
			}
		}
		if c := strings.Compare(one, two); c != 0 {
			return c
		}
	}
	if i >= len(a) && j >= len(b) {
		return 0
	}
	if i >= len(a) {
		return -1
	}
	return 1
}

// pacmanCompare compares pkgver-pkgrel pairs the way libalpm's
// alpm_pkg_vercmp does for versions without an epoch: the version first, the
// release only when both sides have a hyphen, an empty release after it
// included.
func pacmanCompare(a, b string) int {
	va, ra := splitDebRevision(a)
	vb, rb := splitDebRevision(b)
	if c := alpmVercmp(va, vb); c != 0 {
		return c
	}
	if strings.Contains(a, "-") && strings.Contains(b, "-") {
		return alpmVercmp(ra, rb)
	}
	return 0
}

// alpmVercmp is the segment comparison of libalpm (lib/libalpm/version.c,
// rpmvercmp), an older descendant of rpm's without "~" and "^": runs of
// digits or of letters compared numerically or lexically, a numeric segment
// newer than an alphabetic one, a longer run of separators newer than a
// shorter one, and at the end a remaining part that starts with a letter
// older than the end of the string ("1.0rc" < "1.0") while any other
// remaining part is newer ("1.0" < "1.0.a").
func alpmVercmp(a, b string) int {
	if a == b {
		return 0
	}
	isDigit := func(c byte) bool { return c >= '0' && c <= '9' }
	isAlpha := func(c byte) bool { return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') }
	isAlnum := func(c byte) bool { return isDigit(c) || isAlpha(c) }
	one, two, ptr1, ptr2 := 0, 0, 0, 0
	for one < len(a) && two < len(b) {
		for one < len(a) && !isAlnum(a[one]) {
			one++
		}
		for two < len(b) && !isAlnum(b[two]) {
			two++
		}
		if one >= len(a) || two >= len(b) {
			break
		}
		if one-ptr1 != two-ptr2 {
			if one-ptr1 < two-ptr2 {
				return -1
			}
			return 1
		}
		ptr1, ptr2 = one, two
		num := isDigit(a[ptr1])
		if num {
			for ptr1 < len(a) && isDigit(a[ptr1]) {
				ptr1++
			}
			for ptr2 < len(b) && isDigit(b[ptr2]) {
				ptr2++
			}
		} else {
			for ptr1 < len(a) && isAlpha(a[ptr1]) {
				ptr1++
			}
			for ptr2 < len(b) && isAlpha(b[ptr2]) {
				ptr2++
			}
		}
		seg1, seg2 := a[one:ptr1], b[two:ptr2]
		if seg2 == "" {
			if num {
				return 1
			}
			return -1
		}
		if num {
			seg1, seg2 = strings.TrimLeft(seg1, "0"), strings.TrimLeft(seg2, "0")
			if len(seg1) != len(seg2) {
				if len(seg1) > len(seg2) {
					return 1
				}
				return -1
			}
		}
		if c := strings.Compare(seg1, seg2); c != 0 {
			return c
		}
		one, two = ptr1, ptr2
	}
	if one >= len(a) && two >= len(b) {
		return 0
	}
	if (one >= len(a) && !isAlpha(b[two])) || (one < len(a) && isAlpha(a[one])) {
		return -1
	}
	return 1
}

// TestReferenceComparators checks the reference implementations against
// examples from the format documentation before they are trusted above.
func TestReferenceComparators(t *testing.T) {
	deb := []struct {
		a, b string
		want int
	}{
		{"1.0", "1.0", 0}, {"1.0~rc1", "1.0", -1}, {"1.0", "1.0+b1", -1}, {"1.0+b1", "1.0.1", -1}, {"1.9", "1.10", -1}, {"1.0-1", "1.0-2", -1}, {"1.0a", "1.0", 1}, {"1.0a", "1.0+", -1}, {"1.0~rc.2", "1.0~rc.10", -1}, {"1.0~rc.2", "1.0~rc.2+dev.1", -1}, {"1.0~rc.2+dev.1", "1.0~rc.3", -1}, {"1.0~~", "1.0~", -1},
	}
	for _, c := range deb {
		if got := sign(debCompare(c.a, c.b)); got != c.want {
			t.Errorf("deb %s vs %s = %d, want %d", c.a, c.b, got, c.want)
		}
	}
	rpm := []struct {
		a, b string
		want int
	}{
		{"1.0", "1.0", 0}, {"1.0~rc1", "1.0", -1}, {"1.0", "1.0^git1", -1}, {"1.0^git1", "1.0.1", -1}, {"1.0^git1", "1.0a", -1}, {"1.9", "1.10", -1}, {"1.0a", "1.0", 1}, {"1.0", "1.0.0", -1}, {"1.0-1", "1.0-2", -1}, {"1.0^dev.9", "1.0^dev.10", -1}, {"1.0~rc.2", "1.0~rc.10", -1}, {"1.0~rc.2", "1.0~rc.2^dev.1", -1}, {"1.0~rc.2^dev.1", "1.0~rc.3", -1}, {"1.0~rc.2^dev.1", "1.0", -1}, {"1.0~~", "1.0~", -1},
	}
	for _, c := range rpm {
		if got := sign(rpmCompareEVR(c.a, c.b)); got != c.want {
			t.Errorf("rpm %s vs %s = %d, want %d", c.a, c.b, got, c.want)
		}
	}
	// The chain of vercmp(8), "1.0a < 1.0b < 1.0beta < 1.0p < 1.0pre < 1.0rc
	// < 1.0 < 1.0.a < 1.0.1", and its other examples.
	chain := []string{"1.0a", "1.0b", "1.0beta", "1.0p", "1.0pre", "1.0rc", "1.0", "1.0.a", "1.0.1"}
	for i := range chain {
		for j := range chain {
			want := sign(i - j)
			if got := sign(pacmanCompare(chain[i], chain[j])); got != want {
				t.Errorf("pacman %s vs %s = %d, want %d", chain[i], chain[j], got, want)
			}
		}
	}
	pacman := []struct {
		a, b string
		want int
	}{
		{"1", "1.0", -1}, {"1.0", "1.1", -1}, {"1.1", "1.1.1", -1}, {"1.1.1", "1.2", -1}, {"1.2", "2.0", -1}, {"2.0", "3.0.0", -1},
		{"1.0-1", "1.0-2", -1}, {"1.0", "1.0-2", 0}, {"1.9", "1.10", -1}, {"1.09", "1.9", 0}, {"1.0.rc2", "1.0", 1}, {"1.0~rc1", "1.0", 1}, {"1.0-", "1.0-r", 1}, {"1.0-", "1.0-1", -1},
	}
	for _, c := range pacman {
		if got := sign(pacmanCompare(c.a, c.b)); got != c.want {
			t.Errorf("pacman %s vs %s = %d, want %d", c.a, c.b, got, c.want)
		}
	}
}

func sign(n int) int {
	switch {
	case n < 0:
		return -1
	case n > 0:
		return 1
	}
	return 0
}
