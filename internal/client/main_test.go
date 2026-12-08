package client_test

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// TestMain gives the tests of this package a runtime, cache, temporary,
// configuration and state directory, a home, and the files that name a
// daemon or a workstation, all of their own. Code under test keeps run files there and sweeps old ones
// away; no test, whatever it sets up or forgets to, reaches those
// directories of the person who runs it.
func TestMain(m *testing.M) {
	// A short path: tests make unix sockets below the temporary directory,
	// and a socket's path is bounded (108 bytes on Linux). Where the
	// temporary directory has a longer path than /tmp, /tmp is taken; the directory
	// made there is the test program's own and is removed at its end (not
	// after a panic, a time-out or a signal, which leave it behind).
	short := ""
	if len(os.TempDir()) > len("/tmp") {
		if info, err := os.Stat("/tmp"); err == nil && info.IsDir() {
			short = "/tmp"
		}
	}
	dir, err := os.MkdirTemp(short, "s")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	run := filepath.Join(dir, "run")
	if err := os.Mkdir(run, 0o700); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	// Everything a test program can reach of the person's is pointed here:
	// the runtime, cache and temporary directories and the home, which
	// holds the cache on macOS. With a umask that lets a group write
	// (002), directories a test makes could not hold a run directory and
	// code under test would fall through to another base; the umask of the
	// test program is the usual one.
	setTestUmask()
	for _, sub := range []string{"home", "cache", "config", "state"} {
		if err := os.Mkdir(filepath.Join(dir, sub), 0o700); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
	}
	// The go command some tests run keeps the caches it has: with the
	// home and the cache moved it would fill a module cache of its own
	// there, whose read-only files nothing removes at the end.
	if os.Getenv("GOPATH") == "" {
		if home, err := os.UserHomeDir(); err == nil {
			_ = os.Setenv("GOPATH", filepath.Join(home, "go"))
		}
	}
	if os.Getenv("GOCACHE") == "" {
		if cache, err := os.UserCacheDir(); err == nil {
			_ = os.Setenv("GOCACHE", filepath.Join(cache, "go-build"))
		}
	}
	// And the settings of the go command (GOMODCACHE, GOPROXY, GOFLAGS),
	// which it reads from the configuration directory about to move.
	if os.Getenv("GOENV") == "" {
		if config, err := os.UserConfigDir(); err == nil {
			_ = os.Setenv("GOENV", filepath.Join(config, "go", "env"))
		}
	}
	_ = os.Setenv("XDG_RUNTIME_DIR", run)
	_ = os.Setenv("XDG_CACHE_HOME", filepath.Join(dir, "cache"))
	_ = os.Setenv("TMPDIR", dir)
	_ = os.Setenv("HOME", filepath.Join(dir, "home"))
	_ = os.Setenv("XDG_CONFIG_HOME", filepath.Join(dir, "config"))
	_ = os.Setenv("XDG_STATE_HOME", filepath.Join(dir, "state"))
	// What names a daemon, a registry of workstations or a record of this
	// device is the test program's too: without it a test that forgets
	// its harness would dial the daemon of the host it runs on.
	// The files of this device's own records are unset: their places
	// follow the configuration and state directories, which each test
	// harness sets for its test.
	_ = os.Setenv("SMITH_CONFIG", filepath.Join(dir, "no-config.yaml"))
	_ = os.Setenv("SMITH_REMOTES", filepath.Join(dir, "remotes.yaml"))
	// SUDO_USER leads code that runs as root to the person's real home.
	for _, v := range []string{"SMITH_REMOTE", "SMITH_PROJECT", "SMITH_BINDINGS", "SMITH_LOCAL_REPOS", "SMITH_CLIENT_DIR", "SUDO_USER"} {
		_ = os.Unsetenv(v)
	}
	code := m.Run()
	_ = os.RemoveAll(dir)
	os.Exit(code)
}
