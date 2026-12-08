package egress

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// Review finding A-I6: the audit log rotates by size and keeps a bounded
// number of earlier files; no record is split across two files.
func TestRotatingFileRotatesBySizeAndKeepsABoundedHistory(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.jsonl")
	r, err := OpenRotatingFile(path, 40, 2)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 10; i++ {
		if _, err := r.Write([]byte(strings.Repeat("x", 14) + "\n")); err != nil {
			t.Fatal(err)
		}
	}
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{path, path + ".1", path + ".2"} {
		data, err := os.ReadFile(filepath.Clean(name))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if len(data) > 45 || len(data)%15 != 0 {
			t.Fatalf("%s holds %d bytes: a record was split or the size was not honoured", name, len(data))
		}
	}
	if _, err := os.Stat(path + ".3"); err == nil {
		t.Fatal("more rotations kept than asked for")
	}
}

// TestRotatingFileIsReadableByItsGroup covers the mode `smith egress log`
// depends on: the group may read a new log file, nobody else may. The
// group itself comes from the setgid directory `smith install` makes.
func TestRotatingFileIsReadableByItsGroup(t *testing.T) {
	old := syscall.Umask(0o027)
	defer syscall.Umask(old)
	path := filepath.Join(t.TempDir(), "egress-audit.jsonl")
	f, err := OpenRotatingFile(path, 0, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o640 {
		t.Fatalf("log file mode = %o, want 0640", info.Mode().Perm())
	}
}

// TestStaleForGroup covers when an existing log is moved aside at start: in
// a setgid directory, a file of another group or one the group cannot read
// is what an earlier build left, and smithd could never read it.
func TestStaleForGroup(t *testing.T) {
	setgid := os.ModeDir | os.ModeSetgid | 0o750
	for _, c := range []struct {
		name     string
		dirMode  os.FileMode
		dirGID   uint32
		fileMode os.FileMode
		fileGID  uint32
		want     bool
	}{
		{"file of the directory's group, group-readable", setgid, 951, 0o640, 951, false},
		{"file of the proxy's own group", setgid, 951, 0o600, 952, true},
		{"right group, owner-only mode", setgid, 951, 0o600, 951, true},
		{"directory without setgid says nothing", os.ModeDir | 0o750, 951, 0o600, 952, false},
	} {
		if got := staleForGroup(c.dirMode, c.dirGID, c.fileMode, c.fileGID); got != c.want {
			t.Errorf("%s: staleForGroup = %v, want %v", c.name, got, c.want)
		}
	}
}

// TestRotatingFileWidensAnOwnerOnlyLogInASetgidDirectory covers the half of
// the upgrade a test can reach without a second group: a log of the right
// group that only its owner could read becomes group-readable in place,
// with its records kept.
func TestRotatingFileWidensAnOwnerOnlyLogInASetgidDirectory(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, os.ModeSetgid|0o750); err != nil {
		t.Skipf("cannot set the setgid bit here: %v", err)
	}
	if info, err := os.Stat(dir); err != nil || info.Mode()&os.ModeSetgid == 0 {
		t.Skip("this file system does not keep the setgid bit")
	}
	path := filepath.Join(dir, "egress-audit.jsonl")
	if err := os.WriteFile(path, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := OpenRotatingFile(path, 0, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o640 || info.Size() != 3 {
		t.Fatalf("mode %o, size %d: the log must be widened in place", info.Mode().Perm(), info.Size())
	}
	if _, err := os.Stat(path + ".1"); !os.IsNotExist(err) {
		t.Fatalf("a log of the right group must not be rotated: %v", err)
	}
}
