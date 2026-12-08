package atomicfile

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestWriteReplacesTheTargetAndLeavesNoTemporary(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state.json")
	if err := os.WriteFile(path, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := Write(path, []byte("new"), 0o644); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != "new" {
		t.Fatalf("content = %q, %v", data, err)
	}
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o644 {
		t.Fatalf("mode = %o, want 644", st.Mode().Perm())
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.Name() != "state.json" {
			t.Fatalf("a temporary file survived: %s", e.Name())
		}
	}
}

func TestWriteKeepsTheOldContentWhenTheTargetIsUnwritable(t *testing.T) {
	dir := t.TempDir()
	// A directory in place of the target makes the rename fail after the
	// temporary file is already complete.
	path := filepath.Join(dir, "state.json")
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := Write(path, []byte("new"), 0o600); err == nil {
		t.Fatal("writing over a directory must fail")
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.Contains(e.Name(), ".state.json.") {
			t.Fatalf("the failed write left %s behind", e.Name())
		}
	}
}

func TestWriteUsesAUniqueTemporaryName(t *testing.T) {
	dir := t.TempDir()
	// A stale temporary from an earlier crash must not block a new write,
	// which a fixed "<path>.tmp" name would.
	if err := os.WriteFile(filepath.Join(dir, "state.json.tmp"), []byte("stale"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Write(filepath.Join(dir, "state.json"), []byte("new"), 0o600); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(dir, "state.json"))
	if err != nil || string(data) != "new" {
		t.Fatalf("content = %q, %v", data, err)
	}
}

// Review finding E16: a target that is a symbolic link is written through,
// not replaced by a regular file; stale temporaries of an earlier writer
// are swept.
func TestWriteFollowsALinkedTargetAndSweepsStaleTemporaries(t *testing.T) {
	dir := t.TempDir()
	real := filepath.Join(dir, "dotfiles", "bindings.yaml")
	if err := os.MkdirAll(filepath.Dir(real), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(real, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "bindings.yaml")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	if err := Write(link, []byte("new"), 0o600); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Lstat(link); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Fatal("the link must survive the write")
	}
	if got, _ := os.ReadFile(real); string(got) != "new" {
		t.Fatalf("the target must hold the new content: %q", got)
	}
	stale := filepath.Join(dir, "dotfiles", ".bindings.yaml.123456")
	if err := os.WriteFile(stale, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-2 * time.Hour)
	if err := os.Chtimes(stale, old, old); err != nil {
		t.Fatal(err)
	}
	fresh := filepath.Join(dir, "dotfiles", ".bindings.yaml.654321")
	if err := os.WriteFile(fresh, []byte("y"), 0o600); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(dir, "dotfiles", ".bindings.yaml.bak")
	if err := os.WriteFile(other, []byte("z"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(other, old, old); err != nil {
		t.Fatal(err)
	}
	if err := Write(link, []byte("newer"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Fatal("an hour-old temporary must be swept")
	}
	if _, err := os.Stat(fresh); err != nil {
		t.Fatal("a fresh temporary may belong to a running writer")
	}
	if _, err := os.Stat(other); err != nil {
		t.Fatal("a file that is not a CreateTemp name is never touched")
	}
}
