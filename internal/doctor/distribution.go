package doctor

import (
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"sort"
	"strings"

	"github.com/darkodemic/smith/internal/backend/docker"
	"github.com/darkodemic/smith/internal/hostfacts"
	"github.com/darkodemic/smith/internal/images"
	"github.com/darkodemic/smith/internal/paths"
	"github.com/darkodemic/smith/internal/setup"
)

// The checks in this file follow from the distribution families and Docker
// sources of ADR-0017 (D7, D10) and from the package layout of D5. Each one
// adds a row only when it applies to the host, so a tarball install on Arch
// reports exactly what it reported before them.

// helpersComponent is the lock component that pins the image helper binaries
// (components.smith-helpers), the same name internal/images uses.
const helpersComponent = "smith-helpers"

// distribution reports a distribution that hostfacts recognises but ADR-0017
// D7 leaves out (SLES). Setup refuses to plan there; doctor says why, once,
// instead of letting every later check complain about the consequences.
func (r *runner) distribution() {
	reason := hostfacts.UnsupportedReason(r.in.Facts.OS)
	if reason == "" {
		return
	}
	r.add("distribution", "Distribution", StatusFail, r.in.Facts.OS.PrettyName+": "+reason,
		"install Smith on a distribution from ADR-0017 D7 (Arch, Debian 13, Ubuntu 24.04 or 26.04, Fedora 43 or 44, openSUSE Tumbleweed or Leap 16.0, RHEL family 9 or 10)")
}

// imageHelpers verifies, in a package install, that the helper binaries the
// package put under <libexecdir>/image are the ones the lock pins under
// components.smith-helpers.binaries (ADR-0017 D5). The image build copies
// them into the runtime image, so a helper that differs from its pin would
// silently make a development image out of a release one.
func (r *runner) imageHelpers() {
	if !paths.Package() {
		return
	}
	const id, title = "image-helpers", "Image helper binaries"
	dir := filepath.Join(paths.Libexecdir, "image")
	if r.in.Lock == nil {
		r.add(id, title, StatusWarn, "helpers under "+dir+" were not verified: no image lock", "pass --lock or set runtime.image_lock; the package installs its copy under "+filepath.Join(paths.Datadir, "images"))
		return
	}
	if err := r.in.Lock.VerifyPrefix("components." + helpersComponent); err != nil {
		r.add(id, title, StatusWarn, "components."+helpersComponent+" is not pinned yet, so the helpers under "+dir+" cannot be verified against the lock",
			"a release lock pins every helper (task helper-pins); with this lock the image build needs --allow-unpinned-helpers and labels the image as unpinned")
		return
	}
	pins := r.in.Lock.Components[helpersComponent].Binaries
	if len(pins) == 0 {
		r.add(id, title, StatusWarn, "the image lock pins no helper binaries under components."+helpersComponent+".binaries, so nothing under "+dir+" can be verified",
			"record the helper hashes in the lock (task helper-pins)")
		return
	}
	names := make([]string, 0, len(pins))
	for name := range pins {
		names = append(names, name)
	}
	sort.Strings(names)
	var problems []string
	for _, name := range names {
		path := filepath.Join(dir, name)
		got, err := images.SHA256File(path)
		switch {
		case err != nil:
			problems = append(problems, path+" is missing or unreadable ("+err.Error()+")")
		case !strings.EqualFold(got, pins[name]):
			problems = append(problems, fmt.Sprintf("%s has sha256 %s, the lock pins %s", path, got, pins[name]))
		}
	}
	if len(problems) > 0 {
		r.add(id, title, StatusFail, strings.Join(problems, "; "),
			"reinstall the smith-host package; the helpers under "+dir+" must be the binaries the release lock pins, and smith-imagebuild refuses a helper that differs")
		return
	}
	r.add(id, title, StatusPass, fmt.Sprintf("%d helpers under %s match components.%s.binaries (%s)", len(names), dir, helpersComponent, strings.Join(names, ", ")), "")
}

// dockerEngine compares the daemon the backend check probed with the engine
// Smith was tested against (docker.TestedEngineVersion and
// docker.TestedAPIVersion, ADR-0017 D10). An older engine is a warning that
// names the package and its source for this host's family; a daemon whose API
// is below what the backend negotiates at all is a failure. Without a
// successful probe there is nothing to compare and the backend row already
// says why.
func (r *runner) dockerEngine() {
	if r.caps == nil {
		return
	}
	const id, title = "docker-engine", "Docker engine version"
	caps := r.caps
	server, api := numericPrefix(caps.ServerVersion), numericPrefix(caps.APIVersion)
	remediation := "upgrade the Docker engine to " + docker.TestedEngineVersion + " or newer"
	if src, ok := setup.DockerSourceFor(r.in.Facts.Family); ok {
		remediation += ": " + strings.Join(src.Packages, ", ") + " from " + src.Source
	}
	switch {
	case api != "" && setup.CompareVersion(api, docker.MinAPIVersion) == setup.VersionOlder:
		r.add(id, title, StatusFail, fmt.Sprintf("daemon API %s is below %s, the oldest API the backend negotiates (engine %s, tested %s api %s)", caps.APIVersion, docker.MinAPIVersion, caps.ServerVersion, docker.TestedEngineVersion, docker.TestedAPIVersion), remediation)
	case server == "" || setup.CompareVersion(server, docker.TestedEngineVersion) == setup.VersionUnknown:
		r.add(id, title, StatusWarn, fmt.Sprintf("engine version %q could not be compared with the tested %s (api %s)", caps.ServerVersion, docker.TestedEngineVersion, caps.APIVersion), "check `docker version` on the runtime account's daemon")
	case setup.CompareVersion(server, docker.TestedEngineVersion) == setup.VersionOlder,
		api != "" && setup.CompareVersion(api, docker.TestedAPIVersion) == setup.VersionOlder:
		r.add(id, title, StatusWarn, fmt.Sprintf("engine %s api %s is older than the tested %s api %s; Smith is not verified on it", caps.ServerVersion, caps.APIVersion, docker.TestedEngineVersion, docker.TestedAPIVersion), remediation)
	default:
		r.add(id, title, StatusPass, fmt.Sprintf("engine %s api %s, at or above the tested %s api %s", caps.ServerVersion, caps.APIVersion, docker.TestedEngineVersion, docker.TestedAPIVersion), "")
	}
}

// numericPrefix keeps the leading dotted-number part of a version, so that a
// distribution suffix ("29.4.0_ce" on openSUSE, "29.7.2-1" elsewhere) does
// not make the comparison unknown. A leading "v" is dropped too.
func numericPrefix(v string) string {
	v = strings.TrimPrefix(strings.TrimSpace(v), "v")
	end := 0
	for end < len(v) && (v[end] == '.' || (v[end] >= '0' && v[end] <= '9')) {
		end++
	}
	return strings.TrimRight(v[:end], ".")
}

// firewalld adds an informational row when firewalld manages the host's
// nftables ruleset, which Fedora and openSUSE do by default (review
// 2026-09-08, section 5.4). Smith's rules live in their own table, inet
// smith_egress, and setup never edits firewalld's (ADR-0002), so the two are
// designed to coexist; nobody has yet run the egress tests on such a host,
// and the row says so instead of pretending. It is never a failure.
func (r *runner) firewalld() {
	if r.in.UnitActive == nil || r.in.UnitActive("firewalld.service") != hostfacts.Yes {
		return
	}
	r.add("firewalld", "firewalld", StatusPass,
		"firewalld.service is active and manages its own nftables ruleset; Smith keeps its rules in the separate table inet smith_egress (ADR-0002) and never edits firewalld's, so the two coexist by design, but that coexistence has not been verified on a real host yet (ADR-0017 D7, tier 1 Fedora pass)",
		"")
}

// apparmorUserns covers Ubuntu 24.04 and later, where the kernel and the
// apparmor package restrict unprivileged user namespaces to programs with an
// AppArmor profile that grants them (kernel.apparmor_restrict_unprivileged_userns=1).
// The apparmor package ships such a profile for exactly /usr/bin/rootlesskit
// (review 2026-09-08, section 5.3), which is where both Ubuntu's rootlesskit
// and Docker's docker-ce-rootless-extras install it. A rootlesskit anywhere
// else cannot create the daemon's user namespace, and the rootless daemon
// then fails in a way that names none of this.
func (r *runner) apparmorUserns() {
	f := r.in.Facts
	if f.Family != hostfacts.FamilyDebian || !hostfacts.IsUbuntuAtLeast(f.OS, "24.04") {
		return
	}
	const id, title, knob = "apparmor-userns", "AppArmor user namespaces", "kernel.apparmor_restrict_unprivileged_userns"
	const remediation = "install rootlesskit from the distribution or Docker's package so it lives at /usr/bin/rootlesskit; a rootlesskit elsewhere is blocked by AppArmor"
	if r.in.Sysctl == nil {
		r.add(id, title, StatusWarn, knob+" was not inspected", "check `sysctl "+knob+"` and that rootlesskit is /usr/bin/rootlesskit")
		return
	}
	value, err := r.in.Sysctl(knob)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		r.add(id, title, StatusPass, "this kernel has no "+knob+", so nothing restricts rootlesskit's user namespace", "")
		return
	case err != nil:
		r.add(id, title, StatusWarn, knob+" could not be read: "+err.Error(), "check `sysctl "+knob+"`")
		return
	case value != "1":
		r.add(id, title, StatusPass, knob+"="+value+"; unprivileged user namespaces are not restricted on this host", "")
		return
	}
	rk := f.Tools["rootlesskit"]
	switch {
	case !rk.Present:
		r.add(id, title, StatusFail, knob+"=1 and rootlesskit is not installed; the rootless daemon cannot create its user namespace", remediation)
	case coveredRootlesskitPath(rk.Path):
		r.add(id, title, StatusPass, knob+"=1; rootlesskit is "+rk.Path+", which the apparmor package's profile covers", "")
	default:
		r.add(id, title, StatusFail, knob+"=1 and rootlesskit resolves to "+rk.Path+", a path no AppArmor profile covers; the rootless daemon cannot create its user namespace", remediation)
	}
}

// coveredRootlesskitPath reports whether the executable path is the one the
// Ubuntu apparmor package's rootlesskit profile attaches to. /bin is a
// symlink to /usr/bin on Ubuntu (merged /usr), and AppArmor attaches by the
// canonical path, so the alias counts as covered.
func coveredRootlesskitPath(path string) bool {
	switch filepath.Clean(path) {
	case "/usr/bin/rootlesskit", "/bin/rootlesskit":
		return true
	}
	return false
}
