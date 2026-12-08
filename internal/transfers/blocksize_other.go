//go:build !linux

package transfers

import "golang.org/x/sys/unix"

// blockSize is the unit of the free block count: on the BSDs and macOS the
// fundamental block size.
func blockSize(st *unix.Statfs_t) uint64 {
	return uint64(st.Bsize)
}
