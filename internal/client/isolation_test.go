package client_test

import (
	"os"
	"strings"
	"testing"
)

// TestATestProgramIsItsOwn holds what the test program of this package
// sets up for every test: nothing a test does reaches a directory or a
// daemon of the person who runs it.
func TestATestProgramIsItsOwn(t *testing.T) {
	tmp := os.Getenv("TMPDIR")
	if tmp == "" || !strings.HasPrefix(os.TempDir(), tmp) {
		t.Fatalf("the temporary directory is not the test program's: TMPDIR %q", tmp)
	}
	// Short enough for the sockets the tests make below it.
	if len(tmp) > len("/tmp")+12 {
		t.Errorf("the temporary directory %q is longer than the sockets below it allow", tmp)
	}
	for _, v := range []string{"HOME", "XDG_RUNTIME_DIR", "XDG_CACHE_HOME", "XDG_CONFIG_HOME", "XDG_STATE_HOME", "SMITH_CONFIG", "SMITH_REMOTES"} {
		if got := os.Getenv(v); !strings.HasPrefix(got, tmp+string(os.PathSeparator)) {
			t.Errorf("%s = %q, outside the test program's directory %s", v, got, tmp)
		}
	}
	for _, v := range []string{"SMITH_REMOTE", "SMITH_PROJECT", "SMITH_BINDINGS", "SMITH_LOCAL_REPOS", "SMITH_CLIENT_DIR", "SUDO_USER"} {
		if got, set := os.LookupEnv(v); set {
			t.Errorf("%s is set to %q", v, got)
		}
	}
	if os.Getenv("GOENV") == "" || os.Getenv("GOCACHE") == "" || os.Getenv("GOPATH") == "" {
		t.Errorf("the go command's settings were not kept")
	}
	dir := t.TempDir()
	if info, err := os.Stat(dir); err != nil || info.Mode().Perm()&0o022 != 0 {
		t.Fatalf("a directory of a test is open to others: %v, %v", info, err)
	}
}
