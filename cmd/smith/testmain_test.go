package main

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/darkodemic/smith/internal/cliout/prompt"
	"github.com/darkodemic/smith/internal/hcmachines"
	"github.com/darkodemic/smith/internal/herdrmachines"
)

// TestMain keeps every test away from the operator's own files and daemon.
// Without it a test that resolves a project context would read
// ~/.config/smith/bindings.yaml of whoever runs the tests (ADR-0018
// D1), and a command that passes its own validation without --config would
// reach the host's smithd through /etc/smith/config.yaml. The default
// configuration therefore points at a file that does not exist, and the
// remote registry at an empty temporary one. The human output is pinned to
// a UTF-8 locale without forced color, so its symbols do not depend on the
// environment of whoever runs the tests (ADR-0020), and git reads no global
// or system configuration.
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "smith-bindings-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	_ = os.Setenv("SMITH_BINDINGS", filepath.Join(dir, "bindings.yaml"))
	_ = os.Setenv("SMITH_CONFIG", filepath.Join(dir, "no-config.yaml"))
	_ = os.Setenv("SMITH_REMOTES", filepath.Join(dir, "remotes.yaml"))
	_ = os.Setenv("SMITH_LOCAL_REPOS", filepath.Join(dir, "local-repos.json"))
	_ = os.Unsetenv("SMITH_PROJECT")
	_ = os.Setenv("LC_ALL", "C.UTF-8")
	// create and up read the operator's git identity (ADR-0021 D6); the
	// tests must not depend on, or send, the identity of whoever runs them.
	_ = os.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	_ = os.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	_ = os.Unsetenv("NO_COLOR")
	_ = os.Unsetenv("CLICOLOR_FORCE")
	// The client step offers shell completion for the login shell and
	// uninstall --client edits .zshrc and per-user completion directories;
	// with these unset a test's own HOME decides where they are, and the
	// offer stays off unless a test names a shell.
	for _, v := range []string{"ZDOTDIR", "XDG_DATA_HOME", "XDG_CONFIG_HOME", "BASH_COMPLETION_USER_DIR"} {
		_ = os.Unsetenv(v)
	}
	_ = os.Setenv("SHELL", "/bin/sh")
	// The Herdr machine sync runs after every lifecycle command; no test may
	// reach the operator's own Herdr (ADR-0028). Tests of the sync install a
	// fake herdr of their own.
	herdrMachinesCLI = func() (herdrmachines.CLI, string, bool) { return herdrmachines.CLI{}, "", false }
	// The same for the operator's herdr-core (ADR-0038 D8): a call to the
	// real hc would even start their core.
	herdrCoreCLI = func() (hcmachines.CLI, string, bool) { return hcmachines.CLI{}, "", false }
	// The credential prompt opens the controlling terminal, which stdin and
	// the output buffers of a test do not replace: a run started from a
	// shell or a git hook has one, and a command that reached the prompt
	// would wait there for the operator to type until the test binary timed
	// out. Every test therefore sees the answer of a process without a
	// terminal; a test of a typed credential installs its own prompt.
	promptSecret = func(string) (string, error) { return "", prompt.NoTerminalError() }
	code := m.Run()
	_ = os.RemoveAll(dir)
	os.Exit(code)
}
