package client

import (
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/darkodemic/smith/internal/ops"
)

// What a front end keeps for the length of a run (the private directory of
// a login, the script a terminal is started with) lives in a directory of
// its own, smith-app/KIND, that holds nothing else. A leftover is removed
// by a sweep of that directory, and a sweep finds the directory itself
// from the kind: it is handed no path. On 28 November 2026 a test run with
// the name check of an earlier sweep taken out emptied the shared
// temporary directory of the reference host, because that sweep was handed
// a shared directory and ran there.

// runDirName is the directory, in a base directory of the person's, that
// holds every run directory of the front ends.
const runDirName = "smith-app"

// runBases are the directories a run directory may lie in, in the order
// they are tried: the person's runtime directory, which is private and
// emptied at the end of the session; the temporary directory, which is
// emptied at a restart (per user on macOS, shared on Linux, where only a
// smith-app of the person's own in it is used); the person's cache
// directory, which survives a restart and comes last for that reason.
//
// Where the system has no owner and permissions to check (Windows), only
// the cache directory is used: it lies in the person's own profile
// (%LOCALAPPDATA%), where the temporary directory may not (a shared
// C:\Temp of a managed device).
func runBases() []string {
	var out []string
	if checkedBases {
		if dir := os.Getenv("XDG_RUNTIME_DIR"); dir != "" {
			out = append(out, dir)
		}
		out = append(out, os.TempDir())
	}
	if dir, err := os.UserCacheDir(); err == nil {
		out = append(out, dir)
	}
	return out
}

// RunDir returns the private directory of one kind of run file, made when
// it is not there: BASE/smith-app/KIND in the first base of runBases that
// can hold it.
//
// A base can hold it when its path is absolute and nobody but the person
// and root can rename what lies in it or above it (usableBase): a base
// that another user can write to, without the sticky bit that keeps each
// user's entries their own, is skipped, since that user could put a
// smith-app of their own in place of the person's. The smith-app and KIND
// directories have to be directories of the person's alone (privateDir);
// a base whose smith-app is not, because it is a link or someone else's,
// is skipped as well.
func RunDir(kind string) (string, error) {
	if kind == "" || strings.ContainsAny(kind, `/\.`) {
		return "", ops.New(ops.CategoryInternal, "that is no kind of run file")
	}
	var refused []string
	for _, base := range runBases() {
		if !filepath.IsAbs(base) {
			continue
		}
		real, err := filepath.EvalSymlinks(base)
		if err != nil || !usableBase(real) {
			continue
		}
		// Each level is made, or taken, without following a link: a link
		// in place of smith-app would lead the run files elsewhere.
		dir := filepath.Join(real, runDirName, kind)
		if top := filepath.Dir(dir); !ownLevel(top) {
			refused = append(refused, top)
			continue
		}
		if !ownLevel(dir) {
			refused = append(refused, dir)
			continue
		}
		return dir, nil
	}
	if len(refused) > 0 {
		return "", ops.New(ops.CategoryPrecondition, strings.Join(refused, ", ")+" is not a directory of yours alone; nothing is kept there").
			WithRemediation("remove it, or make it yours with mode 0700")
	}
	return "", ops.New(ops.CategoryPrecondition, "this device has no runtime, temporary or cache directory of yours to keep run files in")
}

// ownLevel makes a directory of the person's alone where there is
// nothing, and reports whether what is there now is one. It follows no
// link.
func ownLevel(dir string) bool {
	info, err := os.Lstat(dir)
	if os.IsNotExist(err) {
		if err := os.Mkdir(dir, 0o700); err != nil && !os.IsExist(err) {
			return false
		}
		info, err = os.Lstat(dir)
	}
	return err == nil && info.IsDir() && privateDir(info)
}

// SweepRunDir removes, from the run directory of a kind, the directories
// whose name starts with prefix and that are older than age: what a front
// end that was killed left behind. It is handed no path: the directory is
// the one RunDir gives for the kind, and nothing outside it is looked at.
func SweepRunDir(kind, prefix string, age time.Duration) {
	if prefix == "" {
		return
	}
	dir, err := RunDir(kind)
	if err != nil {
		return
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if !e.IsDir() || !strings.HasPrefix(e.Name(), prefix) {
			continue
		}
		info, err := e.Info()
		if err != nil || time.Since(info.ModTime()) < age {
			continue
		}
		_ = os.RemoveAll(filepath.Join(dir, e.Name()))
	}
}

// CountRunDir counts the directories in the run directory of a kind whose
// name starts with prefix, for a front end that bounds how many it keeps.
func CountRunDir(kind, prefix string) int {
	dir, err := RunDir(kind)
	if err != nil {
		return 0
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0
	}
	n := 0
	for _, e := range entries {
		if e.IsDir() && strings.HasPrefix(e.Name(), prefix) {
			n++
		}
	}
	return n
}
