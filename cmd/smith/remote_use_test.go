package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/remote"
)

// remoteRun runs smith against a private remotes file and returns the
// combined output and the exit code.
func remoteRun(t *testing.T, args ...string) (string, int) {
	t.Helper()
	var out, errOut bytes.Buffer
	code := run(args, &out, &errOut)
	return out.String() + errOut.String(), code
}

// TestRemoteUseRecordsTheDeviceChoiceAndExitClearsIt drives the device's
// current remote through the registry commands (ADR-0033 D3): use needs a
// registered name, use without a name says what applies and why, list
// marks the remote in effect, exit and use local clear it, and removing
// the current remote clears it too.
func TestRemoteUseRecordsTheDeviceChoiceAndExitClearsIt(t *testing.T) {
	path := filepath.Join(t.TempDir(), "remotes.yaml")
	t.Setenv("SMITH_REMOTES", path)
	t.Setenv(remote.SourceEnv, "")

	if seen, code := remoteRun(t, "remote", "use", "home"); code != ops.CategoryNotFound.ExitCode() || !strings.Contains(seen, "remote home is not registered") {
		t.Fatalf("use of an unregistered remote: %d\n%s", code, seen)
	}
	if seen, code := remoteRun(t, "remote", "add", "local", "--gateway", "ws.example"); code != ops.CategoryInvalidInput.ExitCode() || !strings.Contains(seen, "reserved") {
		t.Fatalf("add local: %d\n%s", code, seen)
	}
	if seen, code := remoteRun(t, "remote", "add", "home", "--gateway", "ws.example"); code != 0 || !strings.Contains(seen, "smith remote use home") {
		t.Fatalf("add: %d\n%s", code, seen)
	}
	if seen, code := remoteRun(t, "remote", "use"); code != 0 || !strings.Contains(seen, "local: commands on this device run against this host (no remote is chosen)") {
		t.Fatalf("use without a choice: %d\n%s", code, seen)
	}

	seen, code := remoteRun(t, "remote", "use", "home")
	if code != 0 || !strings.Contains(seen, "✓ using remote home (ws.example) on this device") || !strings.Contains(seen, "smith remote sync home") {
		t.Fatalf("use home: %d\n%s", code, seen)
	}
	if data, _ := os.ReadFile(path); !strings.Contains(string(data), "current: home\n") {
		t.Fatalf("the file records the choice:\n%s", data)
	}
	if seen, code := remoteRun(t, "remote", "use"); code != 0 || !strings.Contains(seen, "home") || !strings.Contains(seen, remote.SourceFile) || !strings.Contains(seen, "smith remote exit") {
		t.Fatalf("use shows the choice and its source: %d\n%s", code, seen)
	}
	if seen, code := remoteRun(t, "--remote", "local", "remote", "use"); code != 0 || !strings.Contains(seen, "(--remote says local)") {
		t.Fatalf("--remote local wins over the file: %d\n%s", code, seen)
	}
	t.Setenv(remote.SourceEnv, "local")
	if seen, code := remoteRun(t, "remote", "use"); code != 0 || !strings.Contains(seen, "(SMITH_REMOTE says local)") {
		t.Fatalf("SMITH_REMOTE wins over the file: %d\n%s", code, seen)
	}
	t.Setenv(remote.SourceEnv, "")

	if seen, code := remoteRun(t, "remote", "list"); code != 0 || !strings.Contains(seen, "home *") || !strings.Contains(seen, "current: home (remotes.yaml)") {
		t.Fatalf("list marks the current remote: %d\n%s", code, seen)
	}
	if seen, code := remoteRun(t, "remote", "list", "--json"); code != 0 || !strings.Contains(seen, `"current": true`) {
		t.Fatalf("list --json carries the marker: %d\n%s", code, seen)
	}

	if seen, code := remoteRun(t, "remote", "exit"); code != 0 || !strings.Contains(seen, "✓ left remote home: commands on this device run against this host again") {
		t.Fatalf("exit: %d\n%s", code, seen)
	}
	if data, _ := os.ReadFile(path); strings.Contains(string(data), "current:") {
		t.Fatalf("exit clears the file:\n%s", data)
	}
	if seen, code := remoteRun(t, "remote", "exit"); code != 0 || !strings.Contains(seen, "this device has no current remote") {
		t.Fatalf("exit twice: %d\n%s", code, seen)
	}
	t.Setenv(remote.SourceEnv, "home")
	if seen, code := remoteRun(t, "remote", "use", "local"); code != 0 || !strings.Contains(seen, "SMITH_REMOTE=home is set in this shell and still selects that remote") {
		t.Fatalf("use local says the shell still chooses: %d\n%s", code, seen)
	}
	t.Setenv(remote.SourceEnv, "")
	if seen, code := remoteRun(t, "remote", "list"); code != 0 || strings.Contains(seen, "home *") || !strings.Contains(seen, "current: local") {
		t.Fatalf("list without a choice: %d\n%s", code, seen)
	}

	if _, code := remoteRun(t, "remote", "use", "home"); code != 0 {
		t.Fatal("use home again")
	}
	if seen, code := remoteRun(t, "remote", "remove", "home"); code != 0 || !strings.Contains(seen, "it was this device's current remote") {
		t.Fatalf("remove of the current remote: %d\n%s", code, seen)
	}
	if data, _ := os.ReadFile(path); strings.Contains(string(data), "current:") {
		t.Fatalf("remove clears the choice:\n%s", data)
	}
}

// TestRemoteResolutionRefusesAStaleChoiceBeforeConnecting covers D1 and
// D5: a remote from the shell that no one registered is not_found before
// any connection, a stale current remote is reported with the way out, and
// the `smith remote` commands and the host commands still run so that it
// can be fixed or removed.
func TestRemoteResolutionRefusesAStaleChoiceBeforeConnecting(t *testing.T) {
	path := filepath.Join(t.TempDir(), "remotes.yaml")
	t.Setenv("SMITH_REMOTES", path)
	t.Setenv(remote.SourceEnv, "")
	none := filepath.Join(t.TempDir(), "none.yaml")

	// A typed --remote is checked when the channel opens, as before.
	if seen, code := remoteRun(t, "--config", none, "--remote", "nope", "list"); code != ops.CategoryNotFound.ExitCode() || !strings.Contains(seen, "remote nope is not registered") {
		t.Fatalf("typed unknown remote: %d\n%s", code, seen)
	}
	t.Setenv(remote.SourceEnv, "nope")
	if seen, code := remoteRun(t, "--config", none, "list"); code != ops.CategoryNotFound.ExitCode() || !strings.Contains(seen, "remote nope is not registered (from SMITH_REMOTE)") {
		t.Fatalf("unknown remote from the shell: %d\n%s", code, seen)
	}
	t.Setenv(remote.SourceEnv, "")

	stale := "schema_version: 1\ncurrent: ghost\nremotes:\n  home:\n    gateway_host: ws.example\n    operator_user: smith-operator\n    operator_identity: ~/.ssh/id\n    known_hosts_file: ~/.ssh/kh\n"
	if err := os.WriteFile(path, []byte(stale), 0o600); err != nil {
		t.Fatal(err)
	}
	if seen, code := remoteRun(t, "--config", none, "list"); code != ops.CategoryNotFound.ExitCode() || !strings.Contains(seen, "the current remote ghost of this device is not registered") || !strings.Contains(seen, "smith remote exit") {
		t.Fatalf("stale current remote: %d\n%s", code, seen)
	}
	if seen, code := remoteRun(t, "remote", "list"); code != 0 || !strings.Contains(seen, "the current remote ghost of this device is not registered") || strings.Contains(seen, "home *") {
		t.Fatalf("remote list still runs and names the problem: %d\n%s", code, seen)
	}
	if seen, code := remoteRun(t, "remote", "use", "home"); code != 0 {
		t.Fatalf("remote use fixes a stale choice: %d\n%s", code, seen)
	}
	// The host and file commands never read the choice: a registry that
	// does not parse does not stop them.
	if err := os.WriteFile(path, []byte("x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if seen, code := remoteRun(t, "lock", "--help"); code != 0 || !strings.Contains(seen, "Usage:") {
		t.Fatalf("a file command with a broken registry: %d\n%s", code, seen)
	}
	if seen, code := remoteRun(t, "--config", none, "list"); code == 0 || !strings.Contains(seen, "remotes file does not parse") {
		t.Fatalf("a daemon command reports the broken registry: %d\n%s", code, seen)
	}
	// --remote local runs against this host whatever the file says: the
	// failure is then the missing local configuration, not the remote.
	if seen, code := remoteRun(t, "--config", none, "--remote", "local", "list"); code == 0 || strings.Contains(seen, "not registered") || !strings.Contains(seen, "configuration file not readable") {
		t.Fatalf("--remote local: %d\n%s", code, seen)
	}
}

// TestHeaderNamesARemoteThatWasNotTypedOnce covers D4: the first header of
// an invocation carries the remote when it came from the shell or the
// device, a second announcement adds nothing, a later context of the
// command's own still gets its line, and a typed --remote stays silent.
func TestHeaderNamesARemoteThatWasNotTypedOnce(t *testing.T) {
	var out, errOut bytes.Buffer
	a := newApp(&out, &errOut)
	a.cmdPath = "smith list"
	a.remote, a.remoteSource = "home", remote.SourceFile
	a.announceRemote()
	a.announceRemote()
	a.announceProject(&projectContext{Name: "app", Source: "SMITH_PROJECT"})
	a.out().Stop()
	seen := errOut.String()
	if strings.Count(seen, "remote home (remotes.yaml)") != 1 || !strings.Contains(seen, "smith list · remote home (remotes.yaml)") {
		t.Fatalf("the remote is announced once:\n%s", seen)
	}
	if !strings.Contains(seen, "smith list · project app (SMITH_PROJECT)") {
		t.Fatalf("the project still gets its header:\n%s", seen)
	}

	out.Reset()
	errOut.Reset()
	a = newApp(&out, &errOut)
	a.cmdPath = "smith stop"
	a.remote, a.remoteSource = "home", remote.SourceEnv
	a.announceProject(&projectContext{Name: "app", Source: "binding ~/src/app"})
	a.announceRemote()
	a.out().Stop()
	if seen := errOut.String(); !strings.Contains(seen, "smith stop · remote home (SMITH_REMOTE) · project app (binding ~/src/app)") || strings.Count(seen, "remote home") != 1 {
		t.Fatalf("remote and project share one header:\n%s", seen)
	}

	out.Reset()
	errOut.Reset()
	a = newApp(&out, &errOut)
	a.cmdPath = "smith list"
	a.remote = "home"
	a.announceRemote()
	a.out().Stop()
	if errOut.Len() != 0 {
		t.Fatalf("a typed --remote is not announced:\n%s", errOut.String())
	}
	if a.hostLabel() != "workstation home" {
		t.Fatalf("hostLabel = %q", a.hostLabel())
	}
}

// TestRemoteNamesCompleteForUseAndTheFlag: `remote use` and --remote offer
// the registered names and the reserved local (D3).
func TestRemoteNamesCompleteForUseAndTheFlag(t *testing.T) {
	path := filepath.Join(t.TempDir(), "remotes.yaml")
	t.Setenv("SMITH_REMOTES", path)
	t.Setenv(remote.SourceEnv, "")
	if _, code := remoteRun(t, "remote", "add", "home", "--gateway", "ws.example"); code != 0 {
		t.Fatal("add")
	}
	none := filepath.Join(t.TempDir(), "none.yaml")
	for _, args := range [][]string{{"remote", "use", ""}, {"--remote", ""}} {
		var out, errOut bytes.Buffer
		if code := run(append([]string{"__complete", "--config", none}, args...), &out, &errOut); code != 0 {
			t.Fatalf("__complete %v: %d\n%s", args, code, errOut.String())
		}
		if seen := out.String(); !strings.Contains(seen, "home\tws.example\n") || !strings.Contains(seen, "local\tthis host\n") {
			t.Fatalf("completion of %v:\n%s", args, seen)
		}
	}
	var out, errOut bytes.Buffer
	if code := run([]string{"__complete", "--config", none, "remote", "remove", ""}, &out, &errOut); code != 0 || strings.Contains(out.String(), "local\t") {
		t.Fatalf("remove does not offer local: %d\n%s", code, out.String())
	}
}
