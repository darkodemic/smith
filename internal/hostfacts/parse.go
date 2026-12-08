package hostfacts

import (
	"bufio"
	"errors"
	"regexp"
	"strconv"
	"strings"
)

// ParseOSRelease parses /etc/os-release content.
func ParseOSRelease(content string) OSRelease {
	var out OSRelease
	sc := bufio.NewScanner(strings.NewReader(content))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, val, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		val = strings.Trim(strings.TrimSpace(val), `"'`)
		switch key {
		case "ID":
			out.ID = val
		case "ID_LIKE":
			out.IDLike = strings.Fields(val)
		case "VERSION_ID":
			out.VersionID = val
		case "PRETTY_NAME":
			out.PrettyName = val
		}
	}
	return out
}

// FamilyOf maps an os-release to a distribution family. ID is consulted
// before ID_LIKE, in the order the file lists them, so that a rebuild whose
// ID_LIKE ends in "fedora" (rocky: "rhel centos fedora") lands in the RHEL
// family by its own ID, and an unknown ID with ID_LIKE "suse" lands in SUSE.
func FamilyOf(os OSRelease) Family {
	ids := append([]string{os.ID}, os.IDLike...)
	for _, id := range ids {
		id = strings.ToLower(id)
		switch id {
		case "arch", "archlinux", "manjaro", "endeavouros", "cachyos":
			return FamilyArch
		case "debian", "ubuntu", "linuxmint", "pop", "raspbian":
			return FamilyDebian
		case "fedora", "nobara":
			return FamilyFedora
		case "rhel", "centos", "rocky", "almalinux":
			return FamilyRHEL
		case "suse", "opensuse", "sles", "sled", "sle-micro":
			return FamilySUSE
		}
		// opensuse-tumbleweed, opensuse-leap, opensuse-microos, opensuse-slowroll.
		if strings.HasPrefix(id, "opensuse") {
			return FamilySUSE
		}
	}
	return FamilyUnknown
}

// UnsupportedReason says why a distribution that has a family is still out
// of scope (ADR-0017 D7), or "" when nothing rules it out. Setup refuses to
// plan on such a host and doctor reports it; both quote the reason. The
// family alone is not enough: SLES is detected as SUSE because its paths
// and package manager are openSUSE's, but Docker's SLES repository ships
// s390x only, and openSUSE's OSS packages are a supported source only on
// openSUSE itself.
func UnsupportedReason(os OSRelease) string {
	switch strings.ToLower(os.ID) {
	case "sles", "sled", "sle-micro":
		return "SLES is out of scope (ADR-0017 D7): Docker's SLES repository ships s390x only and openSUSE's OSS packages are a supported source only on openSUSE; use openSUSE Tumbleweed or Leap"
	}
	return ""
}

// IsUbuntuAtLeast reports whether the os-release is Ubuntu at or above the
// given release (VERSION_ID such as "24.04"). Derivatives that carry ubuntu
// only in ID_LIKE are not Ubuntu for this purpose: their VERSION_ID is on
// their own scale. An unparsable VERSION_ID is never "at least".
func IsUbuntuAtLeast(os OSRelease, release string) bool {
	if !strings.EqualFold(os.ID, "ubuntu") {
		return false
	}
	got, err1 := parseDotted(os.VersionID)
	want, err2 := parseDotted(release)
	if err1 != nil || err2 != nil {
		return false
	}
	for i := 0; i < len(got) || i < len(want); i++ {
		var x, y int
		if i < len(got) {
			x = got[i]
		}
		if i < len(want) {
			y = want[i]
		}
		if x != y {
			return x > y
		}
	}
	return true
}

// parseDotted parses "24.04" into [24, 4]; anything but digits and dots is
// an error.
func parseDotted(v string) ([]int, error) {
	v = strings.TrimSpace(v)
	if v == "" {
		return nil, errors.New("empty version")
	}
	parts := strings.Split(v, ".")
	out := make([]int, 0, len(parts))
	for _, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 {
			return nil, errors.New("not a dotted version: " + v)
		}
		out = append(out, n)
	}
	return out, nil
}

// ParseSubIDs parses /etc/subuid or /etc/subgid content. Malformed lines
// are skipped; they are the administrator's problem, not a fatal one.
func ParseSubIDs(content string) []SubIDRange {
	var out []SubIDRange
	sc := bufio.NewScanner(strings.NewReader(content))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		parts := strings.Split(line, ":")
		if len(parts) != 3 {
			continue
		}
		start, err1 := strconv.Atoi(parts[1])
		count, err2 := strconv.Atoi(parts[2])
		if err1 != nil || err2 != nil || count <= 0 || start < 0 {
			continue
		}
		out = append(out, SubIDRange{Owner: parts[0], Start: start, Count: count})
	}
	return out
}

// ParsePasswdIDs returns the numeric IDs in the third column of a passwd or
// group file.
func ParsePasswdIDs(content string) []int {
	var out []int
	sc := bufio.NewScanner(strings.NewReader(content))
	for sc.Scan() {
		parts := strings.Split(sc.Text(), ":")
		if len(parts) < 3 {
			continue
		}
		if id, err := strconv.Atoi(parts[2]); err == nil {
			out = append(out, id)
		}
	}
	return out
}

// ParseGroups returns group name to GID from /etc/group content.
// ParseGroupMembers reads the explicit members of every group from the
// content of /etc/group.
func ParseGroupMembers(content string) map[string][]string {
	out := map[string][]string{}
	sc := bufio.NewScanner(strings.NewReader(content))
	for sc.Scan() {
		parts := strings.Split(sc.Text(), ":")
		if len(parts) < 4 || parts[0] == "" {
			continue
		}
		var members []string
		for _, m := range strings.Split(parts[3], ",") {
			if m = strings.TrimSpace(m); m != "" {
				members = append(members, m)
			}
		}
		out[parts[0]] = members
	}
	return out
}

// IsMember reports whether account is an explicit member of group.
func (f *Facts) IsMember(account, group string) bool {
	for _, m := range f.GroupMembers[group] {
		if m == account {
			return true
		}
	}
	return false
}

func ParseGroups(content string) map[string]int {
	out := map[string]int{}
	sc := bufio.NewScanner(strings.NewReader(content))
	for sc.Scan() {
		parts := strings.Split(sc.Text(), ":")
		if len(parts) < 3 {
			continue
		}
		if id, err := strconv.Atoi(parts[2]); err == nil {
			out[parts[0]] = id
		}
	}
	return out
}

// ParseLoginDefs extracts integer settings such as SYS_UID_MIN.
func ParseLoginDefs(content string) map[string]int {
	out := map[string]int{}
	sc := bufio.NewScanner(strings.NewReader(content))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) != 2 {
			continue
		}
		if v, err := strconv.Atoi(fields[1]); err == nil {
			out[fields[0]] = v
		}
	}
	return out
}

var versionRE = regexp.MustCompile(`\bv?(\d+\.\d+(?:\.\d+)?(?:[-_][0-9A-Za-z.]+)?)\b`)

var dateVersionRE = regexp.MustCompile(`\b(\d{4}_\d{2}_\d{2}(?:\.[0-9a-f]+)?)\b`)

// ParseVersion extracts the first version-looking token from tool output.
// It understands dotted versions and passt's date-based versions.
func ParseVersion(output string) string {
	first, _, _ := strings.Cut(strings.TrimSpace(output), "\n")
	for _, candidate := range []string{first, output} {
		if m := versionRE.FindStringSubmatch(candidate); m != nil {
			return m[1]
		}
		if m := dateVersionRE.FindStringSubmatch(candidate); m != nil {
			return m[1]
		}
	}
	return ""
}

// ParseSystemdVersion extracts the major version from `systemctl --version`.
func ParseSystemdVersion(output string) string {
	fields := strings.Fields(output)
	for i, f := range fields {
		if f == "systemd" && i+1 < len(fields) {
			return fields[i+1]
		}
	}
	return ParseVersion(output)
}

// ParseDelegate extracts controller names from a `Delegate=` value such as
// "pids memory cpu" or "yes".
func ParseDelegate(value string) []string {
	value = strings.TrimSpace(strings.TrimPrefix(value, "Delegate="))
	if value == "" || value == "no" {
		return nil
	}
	if value == "yes" {
		return []string{"cpu", "cpuset", "io", "memory", "pids"}
	}
	return strings.Fields(value)
}

// distroDropIns are sshd_config.d files shipped by distributions; their
// presence does not indicate operator customization.
var distroDropIns = map[string]bool{
	"99-archlinux.conf":      true,
	"20-systemd-userdb.conf": true,
	"50-cloud-init.conf":     true,
	"50-redhat.conf":         true,
	"40-ubuntu.conf":         true,
}

// IsDistroDropIn reports whether a drop-in file name is distribution-shipped.
func IsDistroDropIn(name string) bool { return distroDropIns[name] }
