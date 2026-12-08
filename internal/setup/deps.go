// Package setup implements `smith install`: it inspects the host, asks the
// operator what they want, renders a reviewable plan with diffs, and applies
// only an approved plan while running as root. Nothing in this package
// executes shell strings; every command is argv. Provenance follows ADR-0004:
// distribution repositories or official upstream sources only.
package setup

import (
	"fmt"
	"strings"

	"github.com/darkodemic/smith/internal/hostfacts"
	"github.com/darkodemic/smith/internal/imagelock"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/paths"
)

// Download is an artifact fetched natively by Apply: downloaded to a
// temporary file, verified against SHA256, then installed at Dest.
type Download struct {
	URL    string      `json:"url"`
	SHA256 string      `json:"sha256"`
	Dest   string      `json:"dest"`
	Mode   uint32      `json:"mode"`
	Unpack *UnpackSpec `json:"unpack,omitempty"`
	// Installed maps each file the download leaves on the host to the
	// SHA-256 an earlier apply recorded for it. When every file is present
	// with that checksum the applier does not download again, so a
	// re-apply works on a host without network access.
	Installed map[string]string `json:"installed,omitempty"`
}

// UnpackSpec extracts selected members of a gzip tarball into Dest.
type UnpackSpec struct {
	Members []string `json:"members"`
	Strip   int      `json:"strip"`
}

// Paths are the distribution-specific locations setup relies on.
type Paths struct {
	Nologin string
	Shell   string
	// RootlessBin is where Docker's rootless helper scripts live on a family
	// whose distribution has no package for them (Arch): setup downloads
	// them there. On the other families they come from the distribution
	// package and live in /usr/bin.
	RootlessBin   string
	SSHDService   string
	SSHDConfigDir string
	// Libexec is the directory of the SSH helpers (smith-authorized-keys,
	// smith-control-stdio); it goes into the sshd drop-in and follows the
	// build's paths.Libexecdir.
	Libexec string
	// DockerCLI is the distribution's docker client. Docker's own
	// dockerd-rootless-setuptool.sh runs `$BIN/docker version` to verify
	// the install, where BIN is the directory it found dockerd-rootless.sh
	// in, because the official static release puts the client and the
	// rootless scripts in the same directory. Both families install the
	// client here.
	DockerCLI string
}

// PathsFor returns the conventional paths of a family. The defaults are what
// Fedora, the RHEL family and openSUSE share: nologin from util-linux in
// /usr/sbin (openSUSE Factory util-linux 2.42 installs %{_sbindir}/nologin,
// verified 2026-09-22), sshd.service from openssh-server (openSUSE Factory
// openssh 10.5p1 installs sshd.service, sshd@.service and sshd.socket in
// %_unitdir, same date), the administrator's drop-ins in
// /etc/ssh/sshd_config.d, and the rootless scripts in /usr/bin from the
// distribution's or Docker's rootless-extras package (openSUSE
// docker-rootless-extras: %{_bindir}/dockerd-rootless.sh and
// dockerd-rootless-setuptool.sh). Arch and Debian differ and are listed.
func PathsFor(f hostfacts.Family) Paths {
	p := Paths{
		Nologin:       "/usr/sbin/nologin",
		Shell:         "/bin/sh",
		RootlessBin:   "/usr/bin",
		SSHDService:   "sshd.service",
		SSHDConfigDir: "/etc/ssh/sshd_config.d",
		Libexec:       paths.Libexecdir,
		DockerCLI:     "/usr/bin/docker",
	}
	switch f {
	case hostfacts.FamilyFedora, hostfacts.FamilyRHEL, hostfacts.FamilySUSE:
		// The defaults. openSUSE keeps the vendor sshd_config under
		// /usr/etc/ssh; hostfacts reads it when /etc has none, and the
		// drop-in directory is /etc/ssh/sshd_config.d there too.
	case hostfacts.FamilyArch:
		p.Nologin = "/usr/bin/nologin"
		// Arch has no official rootless-extras package; the scripts come
		// from Docker's static tarball. The directory is /usr/local in
		// BOTH install modes on purpose and does not follow paths.Libexecdir:
		// the two scripts are downloaded by setup as the administrator's
		// host state, not shipped as package content, and /usr/local is the
		// administrator's domain even on a host where Smith itself came from
		// a package. Putting them under /usr/lib/smith would make a
		// directory the package owns hold files the package did not install,
		// which is what `pacman -Qkk` and the package's uninstall would then
		// mis-report.
		p.RootlessBin = "/usr/local/libexec/docker-rootless"
	case hostfacts.FamilyDebian:
		p.SSHDService = "ssh.service"
	}
	return p
}

// PackageSet is what a family needs installed before rootless Docker works.
type PackageSet struct {
	Manager   string     `json:"manager"`
	Install   [][]string `json:"install"`
	Packages  []string   `json:"packages"`
	Downloads []Download `json:"downloads,omitempty"`
	Notes     []string   `json:"notes,omitempty"`
}

// DockerSource says where the Docker engine and its rootless helper scripts
// come from on a family (ADR-0017 D10). Dependencies puts it in the plan's
// notes and doctor quotes it when the engine on the host is older than the
// version Smith was tested with.
type DockerSource struct {
	// Packages are the engine and rootless-extras packages by their name in
	// that source.
	Packages []string
	// Source is the repository, in words an operator can act on.
	Source string
}

// dockerSources is the D10 table. Fedora and openSUSE take Docker from the
// distribution itself, which ADR-0004 prefers; Debian, Ubuntu and the RHEL
// family take it from Docker's official repository because the distribution
// package either does not exist or ships no rootless scripts; Arch takes the
// engine from `extra` and the two scripts from Docker's static tarball.
var dockerSources = map[hostfacts.Family]DockerSource{
	hostfacts.FamilyArch: {
		Packages: []string{"docker"},
		Source:   "the official Arch extra repository; the rootless helper scripts dockerd-rootless.sh and dockerd-rootless-setuptool.sh come from Docker's official static tarball, downloaded and checksum-verified by setup (ADR-0004)",
	},
	hostfacts.FamilyDebian: {
		Packages: []string{"docker-ce", "docker-ce-cli", "containerd.io", "docker-ce-rootless-extras"},
		Source:   "Docker's official apt repository (download.docker.com/linux/debian or /ubuntu); configure it first following docs.docker.com/engine/install, the distribution's docker.io package ships no rootless scripts",
	},
	hostfacts.FamilyFedora: {
		Packages: []string{"moby-engine", "moby-engine-rootless-extras"},
		Source:   "the official Fedora repositories (updates); no third-party repository is needed",
	},
	hostfacts.FamilySUSE: {
		Packages: []string{"docker", "docker-rootless-extras"},
		Source:   "the official openSUSE OSS repository; no third-party repository is needed",
	},
	hostfacts.FamilyRHEL: {
		Packages: []string{"docker-ce", "docker-ce-cli", "containerd.io", "docker-ce-rootless-extras"},
		Source:   "Docker's official yum repository for rhel or centos (download.docker.com/linux/rhel, /centos); Rocky and AlmaLinux use the rhel/centos repository too, their own download.docker.com directories carry no docker-ce",
	},
}

// DockerSourceFor returns the Docker source of a family; ok is false for a
// family without one (unknown).
func DockerSourceFor(f hostfacts.Family) (DockerSource, bool) {
	src, ok := dockerSources[f]
	return src, ok
}

// VMPackages are the distribution packages of the VM backend (ADR-0037 D1,
// ADR-0004 amendment of 2026-10-30): the x86 system emulator with KVM,
// qemu-img, virtiofsd, passt (already a rootless Docker prerequisite, listed
// again so the set is complete on its own) and an ISO 9660 writer for the
// guest build (mkisofs, genisoimage or xorrisofs). Names verified on the
// distributions' package indexes on 2026-11-07: Ubuntu 24.04 virtiofsd
// 1.10.0 (universe) and genisoimage (main), Debian 13 virtiofsd 1.13.2,
// Fedora 43 to 45 virtiofsd 1.14.0, qemu-kvm-core and genisoimage (cdrkit);
// openSUSE and the RHEL family are tier 3 and carry a note.
func VMPackages(f hostfacts.Family) ([]string, []string, error) {
	switch f {
	case hostfacts.FamilyArch:
		return []string{"qemu-base", "qemu-img", "virtiofsd", "passt", "cdrtools"}, []string{
			"qemu-base is the headless QEMU of extra (qemu-system-x86 and qemu-img); cdrtools provides mkisofs for the guest image build.",
		}, nil
	case hostfacts.FamilyDebian:
		return []string{"qemu-system-x86", "qemu-utils", "virtiofsd", "passt", "genisoimage"}, []string{
			"virtiofsd is in universe on Ubuntu 24.04 (1.10.0); the backend needs at least that release for --translate-uid.",
		}, nil
	case hostfacts.FamilyFedora:
		return []string{"qemu-kvm-core", "qemu-img", "virtiofsd", "passt", "genisoimage"}, []string{
			"qemu-kvm-core is Fedora's KVM metapackage (qemu-system-x86-core); virtiofsd and genisoimage come from the same repositories.",
		}, nil
	case hostfacts.FamilySUSE:
		return []string{"qemu-x86", "qemu-tools", "virtiofsd", "passt", "xorriso"}, []string{
			"qemu-x86 and qemu-tools (qemu-img) and virtiofsd come from the OSS repository; xorriso writes the guest image's ISOs (mkisofs has no Leap 16.0 package). Tier 3: the names were read from the package index, not exercised.",
		}, nil
	case hostfacts.FamilyRHEL:
		return []string{"qemu-kvm", "qemu-img", "virtiofsd", "passt", "genisoimage"}, []string{
			"qemu-kvm, qemu-img, virtiofsd and passt are AppStream packages of RHEL 9.2 and later; genisoimage may need EPEL on some rebuilds. Tier 3, unverified.",
		}, nil
	default:
		return nil, nil, ops.New(ops.CategoryUnsupported, fmt.Sprintf("distribution family %q is not supported by setup", f))
	}
}

// WithPackages returns the set with extra packages added to its list and to
// its install command, which is the last command of the set (the apt and
// dnf sets run an index update first). Duplicates are dropped.
func (s PackageSet) WithPackages(extra []string) PackageSet {
	out := s
	out.Packages = append([]string{}, s.Packages...)
	seen := map[string]bool{}
	for _, p := range out.Packages {
		seen[p] = true
	}
	var added []string
	for _, p := range extra {
		if !seen[p] {
			seen[p] = true
			added = append(added, p)
		}
	}
	out.Packages = append(out.Packages, added...)
	out.Install = make([][]string, len(s.Install))
	copy(out.Install, s.Install)
	if n := len(out.Install); n > 0 && len(added) > 0 {
		out.Install[n-1] = append(append([]string{}, s.Install[n-1]...), added...)
	}
	out.Notes = append([]string{}, s.Notes...)
	return out
}

// HostDependencies is Dependencies for a concrete host: it refuses a
// distribution that is detected but out of scope (hostfacts.UnsupportedReason)
// before looking at the family, so that SLES does not get openSUSE's
// package set.
func HostDependencies(f *hostfacts.Facts, lock *imagelock.Lock) (PackageSet, error) {
	if f == nil {
		return PackageSet{}, ops.New(ops.CategoryInvalidInput, "host facts are required to resolve dependencies")
	}
	if reason := hostfacts.UnsupportedReason(f.OS); reason != "" {
		return PackageSet{}, ops.New(ops.CategoryUnsupported, "distribution "+f.OS.ID+" is not supported by setup: "+reason).
			WithRemediation("install Smith on a distribution from ADR-0017 D7, or install rootless Docker prerequisites manually and open an issue with your /etc/os-release")
	}
	return Dependencies(f.Family, lock)
}

// Dependencies returns the package set for a family (ADR-0017 D10, one set
// per family). On Arch the rootless helper scripts are downloaded from
// Docker's official static release with the SHA-256 recorded in the image
// lock. The other four families get everything from packages: the seven
// prerequisites from the distribution and the Docker engine from the source
// in DockerSourceFor.
func Dependencies(f hostfacts.Family, lock *imagelock.Lock) (PackageSet, error) {
	docker := dockerSources[f]
	switch f {
	case hostfacts.FamilyArch:
		pkgs := []string{"docker", "rootlesskit", "slirp4netns", "passt", "fuse-overlayfs", "shadow", "openssh", "nftables"}
		set := PackageSet{
			Manager:  "pacman",
			Packages: pkgs,
			Install:  [][]string{append([]string{"pacman", "-S", "--needed", "--noconfirm"}, pkgs...)},
			Notes: []string{
				"docker-rootless-extras exists only in the AUR, which is not an accepted source; the two helper scripts come from Docker's official static tarball instead.",
			},
		}
		if lock == nil {
			return set, ops.New(ops.CategoryPrecondition, "image lock is required on Arch to pin the docker-rootless-extras tarball").
				WithRemediation("pass --lock images/versions.lock.yaml")
		}
		extras, ok := lock.HostComponents["docker-rootless-extras"]
		if !ok || extras.URL == "" || extras.SHA256 == "" || extras.SHA256 == imagelock.PinRequired {
			return set, ops.New(ops.CategoryPrecondition, "image lock does not pin host_components.docker-rootless-extras (url and sha256)").
				WithRemediation("record the tarball URL and SHA-256 in images/versions.lock.yaml")
		}
		set.Downloads = []Download{{
			URL:    extras.URL,
			SHA256: extras.SHA256,
			Dest:   PathsFor(f).RootlessBin,
			Mode:   0o755,
			Unpack: &UnpackSpec{Members: []string{"docker-rootless-extras/dockerd-rootless.sh", "docker-rootless-extras/dockerd-rootless-setuptool.sh"}, Strip: 1},
		}}
		return set, nil
	case hostfacts.FamilyDebian:
		// Debian 13, Ubuntu 24.04 and 26.04. rootlesskit is deliberately
		// absent: docker-ce-rootless-extras carries its own and declares
		// Conflicts/Breaks/Replaces on the distribution's rootlesskit package
		// (review 2026-09-08, section 5.2). dbus-user-session gives the
		// runtime account the session bus its systemd user manager needs.
		pkgs := []string{"uidmap", "dbus-user-session", "slirp4netns", "passt", "fuse-overlayfs", "openssh-server", "nftables"}
		pkgs = append(pkgs, docker.Packages...)
		return PackageSet{
			Manager:  "apt",
			Packages: pkgs,
			Install: [][]string{
				{"apt-get", "update"},
				append([]string{"apt-get", "install", "-y"}, pkgs...),
			},
			Notes: []string{
				strings.Join(docker.Packages, ", ") + " come from " + docker.Source + ".",
				"rootlesskit is not listed on purpose: docker-ce-rootless-extras ships its own and conflicts with the distribution package of the same name.",
				"On Ubuntu 24.04 and later the apparmor package confines /usr/bin/rootlesskit with a profile that permits user namespaces; a rootlesskit anywhere else is blocked while kernel.apparmor_restrict_unprivileged_userns=1 (`smith doctor` checks this).",
			},
		}, nil
	case hostfacts.FamilyFedora:
		// Fedora 43 and 44, everything from Fedora's own repositories:
		// moby-engine-rootless-extras depends on moby-engine, rootlesskit
		// and slirp4netns or passt, so rootlesskit is not listed here.
		pkgs := []string{"shadow-utils", "slirp4netns", "passt", "fuse-overlayfs", "openssh-server", "nftables"}
		pkgs = append(pkgs, docker.Packages...)
		return PackageSet{
			Manager:  "dnf",
			Packages: pkgs,
			Install:  [][]string{append([]string{"dnf", "install", "-y"}, pkgs...)},
			Notes: []string{
				strings.Join(docker.Packages, ", ") + " come from " + docker.Source + "; moby-engine-rootless-extras pulls rootlesskit in itself.",
				"Fedora manages nftables through firewalld; Smith keeps its rules in its own table inet smith_egress and does not touch firewalld's ruleset (ADR-0002).",
			},
		}, nil
	case hostfacts.FamilySUSE:
		// openSUSE Tumbleweed and Leap 16.0, everything from the OSS
		// repository. docker-rootless-extras requires rootlesskit,
		// slirp4netns and fuse-overlayfs itself (openSUSE Factory docker.spec,
		// verified 2026-09-22); passt is listed here because the rootless
		// daemon is configured with the pasta driver (ADR-0009).
		pkgs := []string{"shadow", "slirp4netns", "passt", "fuse-overlayfs", "openssh-server", "nftables"}
		pkgs = append(pkgs, docker.Packages...)
		return PackageSet{
			Manager:  "zypper",
			Packages: pkgs,
			Install:  [][]string{append([]string{"zypper", "--non-interactive", "install"}, pkgs...)},
			Notes: []string{
				strings.Join(docker.Packages, ", ") + " come from " + docker.Source + ".",
				"openSUSE's docker package may be older than the engine Smith was tested with (29.7.2, API 1.51); `smith doctor` reports the engine version against that.",
				"openSUSE manages nftables through firewalld; Smith keeps its rules in its own table inet smith_egress and does not touch firewalld's ruleset (ADR-0002).",
			},
		}, nil
	case hostfacts.FamilyRHEL:
		// RHEL, CentOS Stream, Rocky and AlmaLinux 9 and 10. Same package
		// names as Fedora for the prerequisites, Docker from Docker's own
		// repository because none of these carry docker-ce.
		pkgs := []string{"shadow-utils", "slirp4netns", "passt", "fuse-overlayfs", "openssh-server", "nftables"}
		pkgs = append(pkgs, docker.Packages...)
		return PackageSet{
			Manager:  "dnf",
			Packages: pkgs,
			Install:  [][]string{append([]string{"dnf", "install", "-y"}, pkgs...)},
			Notes: []string{
				strings.Join(docker.Packages, ", ") + " come from " + docker.Source + "; add it with dnf config-manager first.",
				"rootlesskit is not listed on purpose: docker-ce-rootless-extras ships its own and conflicts with a distribution package of the same name.",
				"Whether slirp4netns, passt and fuse-overlayfs are available from RHEL's own repositories or need EPEL was not verified (review 2026-09-08 covered Fedora, Debian, Ubuntu, Arch and openSUSE); this family is tier 3 in ADR-0017 D7.",
			},
		}, nil
	default:
		return PackageSet{}, ops.New(ops.CategoryUnsupported, fmt.Sprintf("distribution family %q is not supported by setup", f)).
			WithRemediation("install rootless Docker prerequisites manually and re-run setup, or open an issue with your /etc/os-release")
	}
}
