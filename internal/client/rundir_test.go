package client_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/darkodemic/smith/internal/client"
)

// aged makes a directory with a file in it and dates it hours back.
func aged(t *testing.T, dir string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "file"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-3 * time.Hour)
	if err := os.Chtimes(dir, old, old); err != nil {
		t.Fatal(err)
	}
	return dir
}

func there(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

// bases points the three bases of a run directory at directories of the
// test, and returns them: the runtime, the temporary and the cache one.
func bases(t *testing.T) (run, tmp, cache string) {
	t.Helper()
	root := t.TempDir()
	run, tmp, cache = filepath.Join(root, "run"), filepath.Join(root, "tmp"), filepath.Join(root, "cache")
	for _, d := range []string{run, tmp, cache} {
		if err := os.Mkdir(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("XDG_RUNTIME_DIR", run)
	t.Setenv("TMPDIR", tmp)
	t.Setenv("XDG_CACHE_HOME", cache)
	return run, tmp, cache
}

// TestASweepStaysInItsOwnDirectory holds the property whose absence
// emptied a shared temporary directory once: a sweep is handed a kind, not
// a path, and removes old entries of that kind's own run directory and
// nothing anywhere else, whatever it is handed.
func TestASweepStaysInItsOwnDirectory(t *testing.T) {
	run, tmp, _ := bases(t)
	own, err := client.RunDir("scripts")
	if err != nil || own != filepath.Join(run, "smith-app", "scripts") {
		t.Fatalf("the run directory = %q, %v", own, err)
	}
	if info, err := os.Stat(own); err != nil || info.Mode().Perm() != 0o700 {
		t.Fatalf("the run directory is not the person's alone: %v, %v", info, err)
	}
	// Old directories with the very prefix everywhere around it: beside
	// the run directories, in the base, in the temporary directory, and in
	// the run directory of another kind.
	others := []string{
		aged(t, filepath.Join(run, "run-in-the-base")),
		aged(t, filepath.Join(run, "smith-app", "run-beside")),
		aged(t, filepath.Join(tmp, "run-of-someone")),
		aged(t, filepath.Join(run, "smith-app", "logins", "run-of-a-login")),
	}
	for _, kind := range []string{"", ".", "..", "a/b", "../..", "scripts/..", "/", own, filepath.Join(own, "..")} {
		client.SweepRunDir(kind, "run-", time.Minute)
	}
	client.SweepRunDir("scripts", "", time.Minute)
	for _, dir := range others {
		if !there(dir) {
			t.Fatalf("a sweep removed %s, which is in no run directory of its kind", dir)
		}
	}

	// In its own directory: what is old and has the prefix goes; what is
	// young, what has another name, a file and a link stay.
	stale := aged(t, filepath.Join(own, "run-stale"))
	other := aged(t, filepath.Join(own, "kept-old"))
	young := filepath.Join(own, "run-young")
	if err := os.Mkdir(young, 0o700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(own, "run-a-file")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(own, "run-a-link")
	if err := os.Symlink(others[2], link); err != nil {
		t.Fatal(err)
	}
	if n := client.CountRunDir("scripts", "run-"); n != 2 {
		t.Fatalf("count before the sweep = %d", n)
	}
	client.SweepRunDir("scripts", "run-", time.Minute)
	if there(stale) || !there(young) || !there(other) || !there(file) || !there(link) || !there(others[2]) {
		t.Fatalf("after the sweep: stale %v, young %v, another name %v, a file %v, a link %v, its target %v",
			there(stale), there(young), there(other), there(file), there(link), there(others[2]))
	}
	if n := client.CountRunDir("scripts", "run-"); n != 1 {
		t.Fatalf("count after the sweep = %d", n)
	}
}

// TestARunDirectoryLiesWhereNobodyElseCanReplaceIt: a base another user
// could write to is skipped for the next, a smith-app that is not the
// person's alone is skipped as well, and a relative base is no base.
func TestARunDirectoryLiesWhereNobodyElseCanReplaceIt(t *testing.T) {
	run, tmp, cache := bases(t)
	in := func(base string) string { return filepath.Join(base, "smith-app", "logins") }

	// The runtime directory first.
	if dir, err := client.RunDir("logins"); err != nil || dir != in(run) {
		t.Fatalf("with a runtime directory = %q, %v", dir, err)
	}
	// A runtime directory others can write to, without the sticky bit:
	// one of them could put their own smith-app in place of the person's.
	// The temporary directory is next.
	if err := os.Chmod(run, 0o777); err != nil {
		t.Fatal(err)
	}
	if dir, err := client.RunDir("logins"); err != nil || dir != in(tmp) {
		t.Fatalf("with a runtime directory others can write to = %q, %v", dir, err)
	}
	// With the sticky bit, entries stay their owners': usable again.
	if err := os.Chmod(run, 0o777|os.ModeSticky); err != nil {
		t.Fatal(err)
	}
	if dir, err := client.RunDir("logins"); err != nil || dir != in(run) {
		t.Fatalf("with a sticky runtime directory = %q, %v", dir, err)
	}
	if err := os.Chmod(run, 0o700); err != nil {
		t.Fatal(err)
	}
	// A directory above the base that others can write to counts as well.
	parent := filepath.Dir(run)
	if err := os.Chmod(parent, 0o777); err != nil {
		t.Fatal(err)
	}
	_, err := client.RunDir("logins")
	if err := os.Chmod(parent, 0o700); err != nil {
		t.Fatal(err)
	}
	if err == nil {
		t.Fatal("a run directory was kept below a directory others can write to")
	}
	// A relative runtime directory, even one that is there, is no base.
	t.Chdir(filepath.Dir(run))
	t.Setenv("XDG_RUNTIME_DIR", "run")
	if dir, err := client.RunDir("logins"); err != nil || dir != in(tmp) {
		t.Fatalf("with a relative runtime directory = %q, %v", dir, err)
	}
	t.Setenv("XDG_RUNTIME_DIR", run)

	// A smith-app in the base that is a link, or open to others, is not
	// the person's own: that base is skipped.
	if err := os.RemoveAll(filepath.Join(run, "smith-app")); err != nil {
		t.Fatal(err)
	}
	// The link leads to a directory of the person's alone: only that it
	// is a link refuses it.
	elsewhere := t.TempDir()
	if err := os.Chmod(elsewhere, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(elsewhere, filepath.Join(run, "smith-app")); err != nil {
		t.Fatal(err)
	}
	if dir, err := client.RunDir("logins"); err != nil || dir != in(tmp) {
		t.Fatalf("with a smith-app that is a link = %q, %v", dir, err)
	}
	if entries, _ := os.ReadDir(elsewhere); len(entries) != 0 {
		t.Fatalf("something was made where the link points: %v", entries)
	}
	if err := os.Chmod(filepath.Join(tmp, "smith-app"), 0o755); err != nil {
		t.Fatal(err)
	}
	if dir, err := client.RunDir("logins"); err != nil || dir != in(cache) {
		t.Fatalf("with a smith-app others can read = %q, %v", dir, err)
	}
	// None is left: the refusal names what was refused.
	if err := os.Chmod(filepath.Join(cache, "smith-app"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := client.RunDir("logins"); err == nil || !strings.Contains(err.Error(), "is not a directory of yours alone") {
		t.Fatalf("with no base left = %v", err)
	}
	for _, kind := range []string{"", "a/b", "..", "a.b"} {
		if _, err := client.RunDir(kind); err == nil {
			t.Fatalf("the kind %q was taken", kind)
		}
	}
}
