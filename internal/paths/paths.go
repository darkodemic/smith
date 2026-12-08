// Package paths carries the install-time locations of the host-side Smith
// binaries, data and unit files. The values are injected through
// -ldflags "-X github.com/darkodemic/smith/internal/paths.Bindir=..." so that
// a tarball install under /usr/local and a native distribution package under
// /usr share one code base (ADR-0017 D2). Mode says which of the two this
// build is; it is baked in at build time and never chosen by the operator,
// because a wrong choice would make setup fight the package manager.
//
// Paths inside the sandbox image (/usr/local/bin/claude,
// /usr/local/libexec/smith-session-init and friends) are not here: the image
// is not a distribution package and keeps its own layout.
package paths

import (
	"fmt"
	"path/filepath"
)

// Install modes. A tarball install is what `smith install --apply` does from a
// build tree; a package install is what dpkg, rpm or pacman did before setup
// ever ran.
const (
	ModeTarball = "tarball"
	ModePackage = "package"
)

// DirName is the name of every directory Smith owns outside its install
// prefix: /etc/smith, /var/lib/smith, /run/smith and /var/log/smith on the
// host, and smith under the operator's XDG config, state and cache
// directories (ADR-0040). The unit files spell it out, because systemd reads
// them; TestUnitDirectoriesMatchDirName keeps the two together.
const DirName = "smith"

// Install-time locations. The defaults are the tarball layout; a package
// build overrides them with -ldflags (see the task package-build in Taskfile.yml).
var (
	// Bindir holds smith, smithd and smith-egress.
	Bindir = "/usr/local/bin"
	// Libexecdir holds the internal helpers: smith-ingress,
	// smith-authorized-keys, smith-control-stdio.
	Libexecdir = "/usr/local/libexec"
	// Datadir holds the image recipes and the version lock.
	Datadir = "/usr/local/share/smith"
	// Unitdir is where the static unit files live. In tarball mode setup
	// writes them there itself; in package mode the package owns them.
	Unitdir = "/etc/systemd/system"
	// Sysconfdir is the root of host configuration (/etc/smith,
	// /etc/systemd/system drop-ins, /etc/ssh/sshd_config.d).
	Sysconfdir = "/etc"
	// Mode is ModeTarball or ModePackage.
	Mode = ModeTarball
)

// Package reports whether this build was installed by a distribution package,
// in which case setup owns no binaries and no distribution packages.
func Package() bool { return Mode == ModePackage }

// Validate reports a build whose injected values are unusable: a relative or
// unclean path, or an unknown mode. It is called once at startup by the
// commands that act on the host, so that a bad -ldflags line fails loudly
// instead of installing into the wrong place.
func Validate() error {
	for name, v := range map[string]string{
		"Bindir": Bindir, "Libexecdir": Libexecdir, "Datadir": Datadir, "Unitdir": Unitdir, "Sysconfdir": Sysconfdir,
	} {
		if !filepath.IsAbs(v) || filepath.Clean(v) != v {
			return fmt.Errorf("paths.%s=%q is not an absolute clean path", name, v)
		}
	}
	if Mode != ModeTarball && Mode != ModePackage {
		return fmt.Errorf("paths.Mode=%q is neither %q nor %q", Mode, ModeTarball, ModePackage)
	}
	return nil
}

// Sharedir is the data root that holds Datadir: /usr/local/share for a
// tarball build, /usr/share for a package.
func Sharedir() string { return filepath.Dir(Datadir) }

// Completion shells: the shells smith installs a completion script for.
const (
	ShellBash = "bash"
	ShellZsh  = "zsh"
	ShellFish = "fish"
)

// CompletionFiles maps each completion shell to the path of the smith
// completion script under the data root share (Sharedir, or the package's
// /usr/share). Each directory is one the shell searches without any
// configuration: bash-completion and fish look under every XDG_DATA_DIRS
// entry, and zsh's default fpath carries the site-functions directory of
// both data roots.
func CompletionFiles(share string) map[string]string {
	return map[string]string{
		ShellBash: filepath.Join(share, "bash-completion", "completions", "smith"),
		ShellZsh:  filepath.Join(share, "zsh", "site-functions", "_smith"),
		ShellFish: filepath.Join(share, "fish", "vendor_completions.d", "smith.fish"),
	}
}
