//go:build unix

package client

import (
	"os"
	"path/filepath"
	"syscall"
)

// privateDir reports whether a directory is the person's alone: theirs,
// and nobody else may read, enter or write it.
func privateDir(info os.FileInfo) bool {
	st, ok := info.Sys().(*syscall.Stat_t)
	return ok && int(st.Uid) == os.Getuid() && info.Mode().Perm()&0o077 == 0
}

// usableBase reports whether a run directory may lie in a directory: it,
// and every directory above it, belongs to the person or to root, and
// nobody else can write to it, or it keeps each user's entries their own
// (the sticky bit, as on /tmp). Then nobody else can rename or replace a
// smith-app the person makes in it. path is absolute with links resolved.
func usableBase(path string) bool {
	me := os.Getuid()
	for p := path; ; p = filepath.Dir(p) {
		info, err := os.Stat(p)
		if err != nil || !info.IsDir() {
			return false
		}
		st, ok := info.Sys().(*syscall.Stat_t)
		if !ok {
			return false
		}
		owner, mode := int(st.Uid), info.Mode()
		if owner != 0 && owner != me {
			return false
		}
		if mode.Perm()&0o022 != 0 && mode&os.ModeSticky == 0 {
			return false
		}
		if p == filepath.Dir(p) {
			return true
		}
	}
}

// checkedBases says that the owner and permissions of a base are checked
// here, so that a shared one can be told from a private one.
const checkedBases = true
