//go:build !unix

package client

import "os"

// privateDir has nothing to check where the system reports no owner and
// no permissions of the kind (on Windows Go shows every directory as 0777):
// the directory lies in the person's own profile there.
func privateDir(os.FileInfo) bool { return true }

// usableBase is every directory there is, for the same reason.
func usableBase(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

// checkedBases says that nothing of a base can be checked here.
const checkedBases = false
