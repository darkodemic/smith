package client

import (
	"os"
	"os/user"
	"path/filepath"

	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/paths"
	"github.com/darkodemic/smith/internal/remote"
)

// DefaultConfigPath is the host configuration file a front end reads when
// none was named: SMITH_CONFIG, then the system location, then the per-user
// XDG location, so that a development setup works without root.
func DefaultConfigPath() string {
	if p := os.Getenv("SMITH_CONFIG"); p != "" {
		return p
	}
	if _, err := os.Stat("/etc/smith/config.yaml"); err == nil {
		return "/etc/smith/config.yaml"
	}
	base := os.Getenv("XDG_CONFIG_HOME")
	if base == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "/etc/smith/config.yaml"
		}
		base = filepath.Join(home, ".config")
	}
	return filepath.Join(base, paths.DirName, "config.yaml")
}

// RemotesPath is the registry of workstations of this device: SMITH_REMOTES,
// else the default location (ADR-0033).
func RemotesPath() string {
	if p := os.Getenv("SMITH_REMOTES"); p != "" {
		return p
	}
	return remote.DefaultPath()
}

// ResolveRemote picks the workstation a front end runs against when the
// person did not name one in this invocation (ADR-0033 D1): flag, when it
// is not empty, then SMITH_REMOTE, then the device's current remote in the
// registry, else the daemon of this host. It returns the name, "" for the
// local daemon, and the source the choice came from (see remote.Resolve).
func ResolveRemote(flag string) (name, source string, err error) {
	return remote.Resolve(flag, os.Getenv(remote.SourceEnv), func() (*remote.Registry, error) {
		return remote.Load(RemotesPath())
	})
}

// ConfigDir is the client-local directory of this device for setup
// manifests, the client id and other device-only state: SMITH_CLIENT_DIR,
// else the Smith directory under the XDG configuration home. Paths never
// leave the device.
func ConfigDir() (string, error) {
	if p := os.Getenv("SMITH_CLIENT_DIR"); p != "" {
		return p, nil
	}
	base := os.Getenv("XDG_CONFIG_HOME")
	if base == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", ops.Wrap(ops.CategoryPrecondition, err, "cannot determine the home directory")
		}
		base = filepath.Join(home, ".config")
	}
	return filepath.Join(base, paths.DirName), nil
}

// OperatorHome is the home of the person at the keyboard, also when the
// process runs under sudo; empty when it cannot be found.
func OperatorHome() string {
	if os.Geteuid() == 0 {
		if su := os.Getenv("SUDO_USER"); su != "" {
			if u, err := user.Lookup(su); err == nil && u.HomeDir != "" {
				return u.HomeDir
			}
		}
	}
	if h, err := os.UserHomeDir(); err == nil {
		return h
	}
	return ""
}

// StatePath is the path of a file in the client's state directory, where
// the reviewed install plan and the records of the machine sync live:
// under XDG_STATE_HOME, which root ignores, else under the operator's home.
// It is empty when there is no home directory.
func StatePath(name string) string {
	if base := os.Getenv("XDG_STATE_HOME"); base != "" && os.Geteuid() != 0 {
		return filepath.Join(base, paths.DirName, name)
	}
	home := OperatorHome()
	if home == "" {
		return ""
	}
	return filepath.Join(home, ".local", "state", paths.DirName, name)
}
