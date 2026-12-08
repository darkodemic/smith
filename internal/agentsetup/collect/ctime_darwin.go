package collect

import "syscall"

// changeTimeNS is the inode change time of a file in nanoseconds; the
// field has another name in darwin's stat structure.
func changeTimeNS(st *syscall.Stat_t) int64 { return st.Ctimespec.Nano() }
