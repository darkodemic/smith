package securedir

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func TestWriteFileCreatesParentsAndReplacesALinkAtTheTarget(t *testing.T) {
	root := t.TempDir()
	victim := filepath.Join(root, "victim")
	if err := os.WriteFile(victim, []byte("keep me"), 0o600); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(root, "a", "b", "file.conf")
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(victim, target); err != nil {
		t.Fatal(err)
	}
	if err := WriteFile(target, []byte("new"), 0o644, NoChange, NoChange); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(victim); string(got) != "keep me" {
		t.Fatalf("the link target was written through: %q", got)
	}
	fi, err := os.Lstat(target)
	if err != nil || fi.Mode()&os.ModeSymlink != 0 {
		t.Fatalf("target is still a link or missing: %v %v", fi, err)
	}
	if got, _ := os.ReadFile(target); string(got) != "new" {
		t.Fatalf("content = %q", got)
	}
	if fi.Mode().Perm() != 0o644 {
		t.Fatalf("mode = %o", fi.Mode().Perm())
	}
	deep := filepath.Join(root, "x", "y", "z.txt")
	if err := WriteFile(deep, []byte("d"), 0o600, NoChange, NoChange); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(deep); err != nil {
		t.Fatal(err)
	}
	leftovers, _ := filepath.Glob(filepath.Join(root, "x", "y", ".smith-setup-*"))
	if len(leftovers) != 0 {
		t.Fatalf("temporary files left behind: %v", leftovers)
	}
}

func TestLinkedParentIsRefusedOutsideRootOnlyDirectories(t *testing.T) {
	root := t.TempDir() // owned by the test user, so links here are not root's
	elsewhere := t.TempDir()
	if err := os.Symlink(elsewhere, filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}
	err := WriteFile(filepath.Join(root, "link", "file"), []byte("x"), 0o644, NoChange, NoChange)
	if !errors.Is(err, ErrSymlink) {
		t.Fatalf("expected ErrSymlink, got %v", err)
	}
	if entries, _ := os.ReadDir(elsewhere); len(entries) != 0 {
		t.Fatalf("wrote through the link: %v", entries)
	}
	if _, err := EnsureDir(filepath.Join(root, "link", "sub"), 0o755, NoChange, NoChange); !errors.Is(err, ErrSymlink) {
		t.Fatalf("EnsureDir through a link: %v", err)
	}
	if _, err := EnsureDir(filepath.Join(root, "link"), 0o700, NoChange, NoChange); !errors.Is(err, ErrSymlink) {
		t.Fatalf("EnsureDir on a link: %v", err)
	}
	if _, err := ReadFile(filepath.Join(root, "link", "file")); !errors.Is(err, ErrSymlink) {
		t.Fatalf("ReadFile through a link: %v", err)
	}
	fileLink := filepath.Join(root, "flink")
	if err := os.Symlink("/etc/hostname", fileLink); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadFile(fileLink); !errors.Is(err, ErrSymlink) {
		t.Fatalf("ReadFile of a link: %v", err)
	}
}

func TestLinksInRootOwnedSystemDirectoriesAreFollowed(t *testing.T) {
	// /var/run is root's own link to /run on every systemd host; a walk
	// through it must not be refused, because only root could have made it.
	fi, err := os.Lstat("/var/run")
	if err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Skip("/var/run is not a symbolic link on this host")
	}
	st, err := os.Stat("/var")
	if err != nil || st.Sys().(*syscall.Stat_t).Uid != 0 || st.Mode().Perm()&0o022 != 0 {
		t.Skip("/var is not a root-only directory on this host")
	}
	if _, err := ReadFile("/var/run/utmp"); err != nil && !errors.Is(err, os.ErrNotExist) && !errors.Is(err, os.ErrPermission) {
		t.Fatalf("walk through /var/run: %v", err)
	}
}

func TestEnsureDirSetsModeAndReportsCreation(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "state", "identities")
	created, err := EnsureDir(dir, 0o700, NoChange, NoChange)
	if err != nil || !created {
		t.Fatalf("created=%v err=%v", created, err)
	}
	fi, err := os.Stat(dir)
	if err != nil || fi.Mode().Perm() != 0o700 {
		t.Fatalf("mode = %v, err %v", fi.Mode(), err)
	}
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	created, err = EnsureDir(dir, 0o2750, NoChange, NoChange)
	if err != nil || created {
		t.Fatalf("second call: created=%v err=%v", created, err)
	}
	fi, _ = os.Stat(dir)
	if fi.Mode().Perm() != 0o750 || fi.Mode()&os.ModeSetgid == 0 {
		t.Fatalf("mode after re-apply = %v", fi.Mode())
	}
	file := filepath.Join(root, "afile")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := EnsureDir(file, 0o700, NoChange, NoChange); err == nil {
		t.Fatal("a file in the way must be an error")
	}
}
