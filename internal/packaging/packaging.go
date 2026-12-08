// Package packaging is the source of truth for the native package recipes
// (ADR-0017 D3, D9, D10): what the `smith` and `smith-host` packages contain
// and where every file lands, which distribution packages each target depends
// on, and how a `git describe` string becomes the version fields of each
// package format. nfpmgen renders it into packaging/nfpm/, which is what a
// reviewer reads and what `task packages` feeds to nfpm; the test
// TestCommittedRecipesMatchRender keeps the committed files equal to the
// render, so the YAML can never drift from this package.
//
// Nothing here is used at run time by smith or smithd.
package packaging

import (
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"github.com/darkodemic/smith/internal/paths"
	"github.com/darkodemic/smith/internal/setup"
)

// Package metadata shared by both packages.
const (
	Maintainer = "Darko Demic <mail@darkodemic.com>"
	Vendor     = "Darko Demic"
	Homepage   = "https://github.com/darkodemic/smith"
	License    = "Apache-2.0"
	// CopyrightHolder and CopyrightYears go into the Debian copyright file.
	CopyrightHolder = "Darko Demic"
	CopyrightYears  = "2026"
	// RPMBuildHost replaces the build machine's hostname in the rpm header,
	// so that one commit gives the same rpm on every machine (D6).
	RPMBuildHost = "build.smith.invalid"
)

// Environment variables nfpm expands while reading a recipe. The recipes are
// committed with the placeholders; nfpmgen package sets the values per build
// from the version mapping (version.go). SMITH_GPG_KEY_FILE stays empty until
// M12.4 supplies the project key (ADR-0017 D6): nfpm treats an empty key file
// as "do not sign".
const (
	VersionVar    = "${SMITH_VERSION}"
	ReleaseVar    = "${SMITH_RELEASE}"
	GPGKeyFileVar = "${SMITH_GPG_KEY_FILE}"
)

// Layout is where a package build installs to. The values must equal the
// PKG_* variables of Taskfile.yml, which inject them into internal/paths at
// build time; TestListsMatchTaskfile checks that.
type Layout struct {
	Bindir     string
	Libexecdir string
	Datadir    string
	Unitdir    string
}

// PackageLayout is the layout of ADR-0017 D2 for every native package.
func PackageLayout() Layout {
	return Layout{
		Bindir:     "/usr/bin",
		Libexecdir: "/usr/lib/smith",
		Datadir:    "/usr/share/smith",
		Unitdir:    "/usr/lib/systemd/system",
	}
}

// Format is an nfpm packager name.
type Format string

// The three formats built (ADR-0017 D3).
const (
	FormatArch Format = "archlinux"
	FormatDeb  Format = "deb"
	FormatRPM  Format = "rpm"
)

// Formats lists every format, in the order the recipes render them.
var Formats = []Format{FormatArch, FormatDeb, FormatRPM}

// Target is one distribution family smith-host is built for. Three rpm
// targets share one content list and differ only in dependencies, because the
// distributions name their Docker and shadow packages differently (D10,
// review section 5.1).
type Target struct {
	// Name is the target's short name, used in environment variables, in the
	// rpm release suffix and in the artifact name: arch, deb, fedora, suse, el.
	Name   string
	Format Format
	// Distributions says what the target covers, for the recipe comment.
	Distributions string
	// Tier is the ADR-0017 D7 support tier of the best-supported
	// distribution in the target.
	Tier int
	// HostDepends are the hard dependencies of smith-host on this target,
	// besides the exact-version dependency on smith that every target has.
	HostDepends []string
	// HostRecommends are the weak dependencies: Docker where it comes from
	// Docker's own repository, which a hard dependency would make
	// uninstallable (D10).
	HostRecommends []string
	// DesktopDepends are the libraries smith-desktop links on this target:
	// GTK 4 and WebKitGTK 6.0 under the distribution's package names
	// (ADR-0041 D2, docs/observations/desktop-spike.md section 6). Empty
	// means the names were not verified there and no smith-desktop package
	// is built for the target.
	DesktopDepends []string
	// Notes are rendered as comments above the target's override.
	Notes []string
}

// ReleaseSuffix distinguishes the three smith-host rpm variants after
// installation (`rpm -q smith-host` prints smith-host-0.1.0-1.fedora.x86_64)
// and in the artifact name, the way Fedora's %{dist} tag does. deb and Arch
// have one variant each, and so has the smith rpm, so they carry no suffix.
func (t Target) ReleaseSuffix() string {
	if t.Format == FormatRPM {
		return "." + t.Name
	}
	return ""
}

// Targets of smith-host, from the ADR-0017 D9/D10 table and review 5.1/5.2.
// The names are verified package names of the named distributions; nothing
// here is invented.
var (
	TargetArch = Target{
		Name:           "arch",
		Format:         FormatArch,
		Distributions:  "Arch Linux (rolling)",
		Tier:           1,
		HostDepends:    []string{"docker", "rootlesskit", "slirp4netns", "passt", "fuse-overlayfs", "shadow", "openssh", "nftables"},
		HostRecommends: []string{"qemu-base", "qemu-img", "virtiofsd", "cdrtools"},
		DesktopDepends: []string{"gtk4", "webkitgtk-6.0"},
		Notes: []string{
			"Docker comes from extra. The two Docker rootless scripts exist in no",
			"official Arch package; `smith install` downloads them (step rootless-scripts),",
			"so they are not packaged. `openssh` is the whole OpenSSH on Arch (no",
			"openssh-server); `nftables` is not part of base and must be declared.",
		},
	}
	TargetDeb = Target{
		Name:           "deb",
		Format:         FormatDeb,
		Distributions:  "Debian 13, Ubuntu 24.04 LTS, Ubuntu 26.04 LTS",
		Tier:           1,
		HostDepends:    []string{"uidmap", "dbus-user-session", "slirp4netns", "passt", "fuse-overlayfs", "openssh-server", "nftables"},
		HostRecommends: []string{"docker-ce", "docker-ce-rootless-extras", "qemu-system-x86", "qemu-utils", "virtiofsd", "genisoimage"},
		DesktopDepends: []string{"libgtk-4-1", "libwebkitgtk-6.0-4"},
		Notes: []string{
			"Docker comes from Docker's apt repository (Ubuntu's docker.io ships no",
			"rootless scripts), so it is a Recommends, not a Depends: a hard dependency",
			"on a package outside the distribution makes the package uninstallable.",
			"NEVER depend on rootlesskit here: docker-ce-rootless-extras ships its own",
			"rootlesskit and declares Conflicts/Breaks/Replaces on the rootlesskit",
			"package (review 2026-09-08, section 5.2, finding 4).",
			"On Ubuntu 24.04 slirp4netns, passt and fuse-overlayfs are in universe.",
		},
	}
	TargetFedora = Target{
		Name:           "fedora",
		Format:         FormatRPM,
		Distributions:  "Fedora 43, Fedora 44",
		Tier:           1,
		HostDepends:    []string{"shadow-utils", "slirp4netns", "passt", "fuse-overlayfs", "openssh-server", "nftables", "moby-engine", "moby-engine-rootless-extras"},
		HostRecommends: []string{"qemu-kvm-core", "qemu-img", "virtiofsd", "genisoimage"},
		DesktopDepends: []string{"gtk4", "webkitgtk6.0"},
		Notes: []string{
			"Docker is Fedora's own moby-engine with moby-engine-rootless-extras from",
			"the official updates repository, so it is a hard dependency (D10).",
		},
	}
	TargetSUSE = Target{
		Name:           "suse",
		Format:         FormatRPM,
		Distributions:  "openSUSE Tumbleweed, openSUSE Leap 16.0",
		Tier:           3,
		HostDepends:    []string{"shadow", "slirp4netns", "passt", "fuse-overlayfs", "openssh-server", "nftables", "docker", "docker-rootless-extras"},
		HostRecommends: []string{"qemu-x86", "qemu-tools", "virtiofsd", "xorriso"},
		Notes: []string{
			"Docker is openSUSE's own docker with docker-rootless-extras from the",
			"official OSS repository, so it is a hard dependency (D10). The package is",
			"`shadow`, not shadow-utils, on openSUSE. Tier 3 until the Docker API",
			"version of 29.4.0_ce is checked against the backend (D7, D10).",
		},
	}
	TargetEL = Target{
		Name:           "el",
		Format:         FormatRPM,
		Distributions:  "RHEL, CentOS Stream, Rocky Linux, AlmaLinux 9 and 10",
		Tier:           3,
		HostDepends:    []string{"shadow-utils", "slirp4netns", "passt", "fuse-overlayfs", "openssh-server", "nftables"},
		HostRecommends: []string{"docker-ce", "docker-ce-rootless-extras", "qemu-kvm", "qemu-img", "virtiofsd", "genisoimage"},
		Notes: []string{
			"Tier 3, unverified. Docker comes from Docker's rhel/centos yum repository,",
			"so it is a weak dependency (D10). The availability of slirp4netns, passt",
			"and fuse-overlayfs in RHEL or EPEL was NOT verified by the review of",
			"2026-09-08; this target builds, nothing more is promised (D7).",
		},
	}
)

// vmPackagesNote explains the weak dependencies of the VM backend on every
// target (ADR-0037 D1, ADR-0004 amendment of 2026-10-30).
var vmPackagesNote = []string{
	"The VM backend's packages (QEMU with KVM, qemu-img, virtiofsd, an ISO writer)",
	"are weak dependencies: a host that keeps backends.qemu.enabled false needs",
	"none of them, and `smith install` installs them only when it is true.",
}

func init() {
	for _, t := range []*Target{&TargetArch, &TargetDeb, &TargetFedora, &TargetSUSE, &TargetEL} {
		t.Notes = append(t.Notes, vmPackagesNote...)
	}
	Targets = []Target{TargetArch, TargetDeb, TargetFedora, TargetSUSE, TargetEL}
}

// Targets in the order the artifacts are built.
var Targets []Target

// SmithRelation is the dependency of smith-host on smith in the exact-version
// form of each format (D9): deb compares the whole binary version including
// the revision, so it carries release; pacman does the same when the
// dependency names one; rpm gets the version alone, because the smith-host
// rpm release carries the variant suffix while the smith rpm release does
// not, and an EVR without a release matches any release of that version.
func SmithRelation(f Format) string {
	switch f {
	case FormatDeb:
		return "smith (= " + VersionVar + "-" + ReleaseVar + ")"
	case FormatArch:
		return "smith=" + VersionVar + "-" + ReleaseVar
	default:
		return "smith = " + VersionVar
	}
}

// Content is one file or directory of a package. Src is relative to the
// repository root, where nfpm runs; Dst is the absolute install path.
type Content struct {
	Src  string
	Dst  string
	Mode int
	Dir  bool
	// Formats restricts the entry to the listed formats; nil means every
	// format. nfpm takes one packager per entry, so the renderer emits one
	// entry per listed format.
	Formats []Format
}

// Package is one of the two packages of ADR-0017 D9, or the optional
// smith-desktop of ADR-0041.
type Package struct {
	Name        string
	Description string
	// Desktop marks smith-desktop: its binary is not a static Go program
	// (it links GTK and WebKitGTK and embeds a web frontend), it depends on
	// those libraries instead of on smith, it has its own third-party
	// license collection, and it is built by `task desktop-packages`, not
	// by `task packages`.
	Desktop bool
	// Scripts says whether the package has maintainer scripts. Only
	// smith-host has them, and they run `systemctl daemon-reload` and
	// nothing else: enabling and starting the units is `smith install --apply`.
	Scripts bool
}

// The two packages.
var (
	PackageSmith = Package{
		Name:        "smith",
		Description: "Smith client: persistent coding-agent sandboxes on a Linux workstation",
	}
	PackageSmithHost = Package{
		Name:        "smith-host",
		Description: "Smith host: daemon, egress proxy, image build inputs and systemd units",
		Scripts:     true,
	}
	// PackageSmithDesktop is the graphical client (ADR-0041): an optional
	// install next to smith, or alone on a device that only reaches a
	// remote. It depends on neither of the other two.
	PackageSmithDesktop = Package{
		Name:        "smith-desktop",
		Description: "Smith desktop: graphical client of smithd",
		Desktop:     true,
	}
)

// DesktopAppID names smith-desktop to the desktop: the desktop entry and
// the icon carry it, and it must equal applicationID in desktop/main.go
// (TestDesktopEntryMatchesTheApplication), or the window manager does not
// match a window to its launcher.
const DesktopAppID = "io.github.darkodemic.SmithDesktop"

// Sources of the smith-desktop package, relative to the repository root.
const (
	// DistDesktop is where `task desktop-package-build` puts the binary.
	DistDesktop = "dist/desktop"
	// ThirdPartyLicensesDesktop is written by `task desktop-licenses`.
	ThirdPartyLicensesDesktop = "dist/THIRD_PARTY_LICENSES.desktop"
	// DesktopEntry and DesktopIcon are committed files.
	DesktopEntry = "packaging/desktop/" + DesktopAppID + ".desktop"
	DesktopIcon  = "packaging/desktop/" + DesktopAppID + ".svg"
)

// Binaries of each package, by name under cmd/. Every cmd/* directory must
// appear in exactly one of these lists (TestEveryCommandIsPackaged), so that
// a new command is a packaging decision, not an accident.
var (
	// ClientBinaries go to Bindir in the smith package.
	ClientBinaries = []string{"smith"}
	// HostBinaries go to Bindir in the smith-host package.
	HostBinaries = []string{"smithd", "smith-egress", "smith-imagebuild"}
	// HostHelpers go to Libexecdir in the smith-host package.
	HostHelpers = []string{"smith-ingress", "smith-authorized-keys", "smith-control-stdio"}
	// ImageHelpers are compiled for the sandbox image and installed under
	// Libexecdir/image by smith-host (D5). The list must equal IMAGE_HELPERS
	// in Taskfile.yml (TestListsMatchTaskfile).
	ImageHelpers = []string{"smith-session-init", "smith-connect", "smith-fake-agent", "smith-git-credential"}
)

// Build outputs the Taskfile.yml tasks produce, relative to the repository root.
const (
	DistPackage     = "dist/package"     // task package-build
	DistUnits       = "dist/units"       // task units
	DistImageBin    = "dist/image-bin"   // task image-helpers
	DistCompletions = "dist/completions" // task completions
	// ThirdPartyLicenses is written by task licenses (nfpmgen licenses).
	ThirdPartyLicenses = "dist/THIRD_PARTY_LICENSES"
)

// DebianCopyrightSrc is the generated Debian copyright file of a package.
func DebianCopyrightSrc(pkg string) string {
	return "packaging/nfpm/debian/" + pkg + ".copyright"
}

// SmithContents lists the files of the smith package. The completion scripts
// go where a tarball install puts them too, under the layout's data root.
func SmithContents(l Layout) []Content {
	comp := paths.CompletionFiles(filepath.Dir(l.Datadir))
	c := []Content{
		{Src: DistPackage + "/smith", Dst: l.Bindir + "/smith", Mode: 0o755},
		{Src: DistCompletions + "/smith.bash", Dst: comp[paths.ShellBash], Mode: 0o644},
		{Src: DistCompletions + "/_smith", Dst: comp[paths.ShellZsh], Mode: 0o644},
		{Src: DistCompletions + "/smith.fish", Dst: comp[paths.ShellFish], Mode: 0o644},
		{Src: "README.md", Dst: "/usr/share/doc/smith/README.md", Mode: 0o644},
		{Src: "CHANGELOG.md", Dst: "/usr/share/doc/smith/CHANGELOG.md", Mode: 0o644},
	}
	return append(c, licenseContents("smith", ThirdPartyLicenses)...)
}

// SmithDesktopContents lists the files of the smith-desktop package: the
// binary, its desktop entry and icon at the places the freedesktop
// specifications name, and its documentation.
func SmithDesktopContents(l Layout) []Content {
	name := PackageSmithDesktop.Name
	c := []Content{
		{Src: DistDesktop + "/" + name, Dst: l.Bindir + "/" + name, Mode: 0o755},
		{Src: DesktopEntry, Dst: "/usr/share/applications/" + DesktopAppID + ".desktop", Mode: 0o644},
		{Src: DesktopIcon, Dst: "/usr/share/icons/hicolor/scalable/apps/" + DesktopAppID + ".svg", Mode: 0o644},
		{Src: "desktop/README.md", Dst: "/usr/share/doc/" + name + "/README.md", Mode: 0o644},
		{Src: "CHANGELOG.md", Dst: "/usr/share/doc/" + name + "/CHANGELOG.md", Mode: 0o644},
	}
	return append(c, licenseContents(name, ThirdPartyLicensesDesktop)...)
}

// SmithHostContents lists the files of the smith-host package. It walks the
// images and docs trees under root, so the render reflects the checked-out
// tree; the sync test makes a new file there a visible recipe change.
func SmithHostContents(root string, l Layout) ([]Content, error) {
	var c []Content
	for _, b := range HostBinaries {
		c = append(c, Content{Src: DistPackage + "/" + b, Dst: l.Bindir + "/" + b, Mode: 0o755})
	}
	for _, h := range HostHelpers {
		c = append(c, Content{Src: DistPackage + "/" + h, Dst: l.Libexecdir + "/" + h, Mode: 0o755})
	}
	for _, u := range setup.SystemUnits {
		c = append(c, Content{Src: DistUnits + "/" + u, Dst: l.Unitdir + "/" + u, Mode: 0o644})
	}
	for _, h := range ImageHelpers {
		c = append(c, Content{Src: DistImageBin + "/" + h, Dst: l.Libexecdir + "/image/" + h, Mode: 0o755})
	}
	images, err := ImageFiles(root)
	if err != nil {
		return nil, err
	}
	for _, f := range images {
		c = append(c, Content{Src: "images/" + f.Rel, Dst: l.Datadir + "/images/" + f.Rel, Mode: f.Mode, Dir: f.Dir})
	}
	docs, err := hostDocs(root)
	if err != nil {
		return nil, err
	}
	c = append(c, docs...)
	return append(c, licenseContents("smith-host", ThirdPartyLicenses)...), nil
}

// licenseContents places the license where each format expects it: Arch and
// rpm under /usr/share/licenses/<pkg>/; deb under /usr/share/doc/<pkg>/ next
// to the machine-readable copyright file Debian requires there. The
// third-party license collection, thirdParty, goes to the doc directory on
// every format.
func licenseContents(pkg, thirdParty string) []Content {
	return []Content{
		{Src: "LICENSE", Dst: "/usr/share/licenses/" + pkg + "/LICENSE", Mode: 0o644, Formats: []Format{FormatArch, FormatRPM}},
		{Src: "LICENSE", Dst: "/usr/share/doc/" + pkg + "/LICENSE", Mode: 0o644, Formats: []Format{FormatDeb}},
		{Src: DebianCopyrightSrc(pkg), Dst: "/usr/share/doc/" + pkg + "/copyright", Mode: 0o644, Formats: []Format{FormatDeb}},
		{Src: thirdParty, Dst: "/usr/share/doc/" + pkg + "/THIRD_PARTY_LICENSES", Mode: 0o644},
	}
}

// hostDocs ships the architecture document and every runbook with smith-host.
func hostDocs(root string) ([]Content, error) {
	c := []Content{{Src: "docs/ARCHITECTURE.md", Dst: "/usr/share/doc/smith-host/ARCHITECTURE.md", Mode: 0o644}}
	matches, err := filepath.Glob(filepath.Join(root, "docs", "runbooks", "*.md"))
	if err != nil {
		return nil, err
	}
	if len(matches) == 0 {
		return nil, fmt.Errorf("no runbooks found under %s", filepath.Join(root, "docs", "runbooks"))
	}
	sort.Strings(matches)
	for _, m := range matches {
		name := filepath.Base(m)
		c = append(c, Content{Src: "docs/runbooks/" + name, Dst: "/usr/share/doc/smith-host/runbooks/" + name, Mode: 0o644})
	}
	return c, nil
}

// ImageFile is one entry of the shipped images tree.
type ImageFile struct {
	Rel  string // path relative to images/, slash-separated
	Mode int
	Dir  bool
}

// ImageFiles lists what of the images/ tree a package ships (D5): the recipe
// directories with the lock file at its repository place,
// images/versions.lock.yaml. Excluded on purpose:
//
//   - images/spikes/: spike Dockerfiles, never shipped;
//   - every .gitignore: repository housekeeping;
//   - every .go file: the source of the `images` package, which embeds
//     recipe files into the binaries (T-0025) and is not package content;
//   - the contents of any context/ directory except its README.md: those
//     directories are build-time drop zones (context/bin/ receives the helper
//     binaries from Libexecdir/image at build time, headless/context/ the
//     operator's inputs), so whatever sits there locally is not package
//     content. The empty context/bin/ directory itself is shipped, so that
//     the installed tree has the layout of the repository.
//
// Symlinks are refused, as the image pipeline refuses them in the build
// context.
func ImageFiles(root string) ([]ImageFile, error) {
	base := filepath.Join(root, "images")
	var out []ImageFile
	err := filepath.WalkDir(base, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(base, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if rel == "." {
			return nil
		}
		if d.Type()&fs.ModeSymlink != 0 {
			return fmt.Errorf("images/%s is a symlink; the package ships regular files only", rel)
		}
		if d.IsDir() {
			switch {
			case rel == "spikes":
				return filepath.SkipDir
			case path.Base(rel) == "bin" && path.Base(path.Dir(rel)) == "context":
				out = append(out, ImageFile{Rel: rel, Mode: 0o755, Dir: true})
				return filepath.SkipDir
			}
			return nil
		}
		if d.Name() == ".gitignore" || strings.HasSuffix(d.Name(), ".go") {
			return nil
		}
		if inContext(rel) && (d.Name() != "README.md" || path.Base(path.Dir(rel)) != "context") {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		mode := 0o644
		if info.Mode()&0o111 != 0 {
			mode = 0o755
		}
		out = append(out, ImageFile{Rel: rel, Mode: mode})
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Rel < out[j].Rel })
	return out, nil
}

// inContext reports whether rel (relative to images/) lies under a directory
// named context.
func inContext(rel string) bool {
	for _, seg := range strings.Split(path.Dir(rel), "/") {
		if seg == "context" {
			return true
		}
	}
	return false
}

// Recipe is one committed nfpm YAML file. Every recipe builds every format;
// the Deb, Arch and RPM fields carry the dependency table rendered into the
// override of that format, nil meaning no dependencies (the smith package).
// smith-host needs three rpm recipes because nfpm has one rpm override per
// file, and the three rpm targets differ exactly there.
type Recipe struct {
	File    string
	Package Package
	Arch    *Target
	Deb     *Target
	RPM     *Target
	// Builds lists the formats `task packages` builds from this file. Every
	// recipe can build every format; the rpm variant files build only rpm,
	// because their deb and Arch output would duplicate smith-host.yaml's.
	Builds []Format
}

// Recipes are the committed recipe files, relative to the repository root.
func Recipes() []Recipe {
	arch, deb, fedora, suse, el := TargetArch, TargetDeb, TargetFedora, TargetSUSE, TargetEL
	rpmOnly := []Format{FormatRPM}
	return []Recipe{
		{File: "packaging/nfpm/smith.yaml", Package: PackageSmith, Builds: Formats},
		{File: "packaging/nfpm/smith-host.yaml", Package: PackageSmithHost, Arch: &arch, Deb: &deb, RPM: &fedora, Builds: Formats},
		{File: "packaging/nfpm/smith-host.suse.yaml", Package: PackageSmithHost, Arch: &arch, Deb: &deb, RPM: &suse, Builds: rpmOnly},
		{File: "packaging/nfpm/smith-host.el.yaml", Package: PackageSmithHost, Arch: &arch, Deb: &deb, RPM: &el, Builds: rpmOnly},
		// One rpm, for Fedora: the names of the two libraries on openSUSE
		// and the RHEL family were not verified (DesktopDepends).
		{File: "packaging/nfpm/smith-desktop.yaml", Package: PackageSmithDesktop, Arch: &arch, Deb: &deb, RPM: &fedora, Builds: Formats},
	}
}

// Target returns the dependency table the recipe renders for f, or nil.
func (r Recipe) Target(f Format) *Target {
	switch f {
	case FormatArch:
		return r.Arch
	case FormatDeb:
		return r.Deb
	default:
		return r.RPM
	}
}

// Maintainer scripts of smith-host, relative to the repository root. Each is
// `set -eu`, reads nothing but its arguments, and runs `systemctl
// daemon-reload` when systemd is the running init; nothing is enabled or
// started, that is `smith install --apply`.
// The pre-remove script changes nothing either: it refuses the removal
// while smithd.service is active, so that no daemon keeps running from a
// deleted binary, and names `smith uninstall` as the step that comes first.
const (
	ScriptPostInstall = "packaging/nfpm/scripts/postinstall.sh"
	ScriptPreRemove   = "packaging/nfpm/scripts/preremove.sh"
	ScriptPostRemove  = "packaging/nfpm/scripts/postremove.sh"
	ScriptPostUpgrade = "packaging/nfpm/scripts/postupgrade.sh"
)

// Build is one nfpm invocation of `task packages`: a recipe, a packager and
// the target whose version fields and release suffix it gets.
type Build struct {
	Recipe string
	Format Format
	// Target is the target name the artifact is for; "rpm" for the single
	// smith rpm, which serves every rpm target.
	Target        string
	ReleaseSuffix string
}

// Builds lists the eight artifacts of `task packages` in build order: smith
// as deb, Arch package and rpm; smith-host as deb, Arch package and the three
// rpm variants.
func Builds() []Build { return buildsOf(false) }

// DesktopBuilds lists the artifacts of `task desktop-packages`: smith-desktop
// as deb, Arch package and the Fedora rpm. They are apart from Builds
// because building them needs what the other packages do not: Node.js and
// the GTK and WebKitGTK development packages.
func DesktopBuilds() []Build { return buildsOf(true) }

func buildsOf(desktop bool) []Build {
	var out []Build
	for _, r := range Recipes() {
		if r.Package.Desktop != desktop {
			continue
		}
		for _, f := range r.Builds {
			t := r.Target(f)
			switch {
			case t != nil:
				out = append(out, Build{Recipe: r.File, Format: f, Target: t.Name, ReleaseSuffix: t.ReleaseSuffix()})
			case r.Package.Name == PackageSmith.Name:
				name := string(f)
				if f == FormatArch {
					name = TargetArch.Name
				}
				out = append(out, Build{Recipe: r.File, Format: f, Target: name})
			}
		}
	}
	return out
}

// RepoRoot finds the repository root from dir by looking for go.mod upwards.
func RepoRoot(dir string) (string, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	for d := abs; ; d = filepath.Dir(d) {
		if _, err := os.Stat(filepath.Join(d, "go.mod")); err == nil {
			return d, nil
		}
		if filepath.Dir(d) == d {
			return "", fmt.Errorf("no go.mod above %s", abs)
		}
	}
}
