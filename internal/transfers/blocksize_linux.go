package transfers

import "golang.org/x/sys/unix"

// blockSize is the unit of the free block count: on Linux the fragment
// size, which some filesystems report smaller than the block size.
func blockSize(st *unix.Statfs_t) uint64 {
	return uint64(st.Frsize) //nolint:gosec // G115: a fragment size is small and positive
}
