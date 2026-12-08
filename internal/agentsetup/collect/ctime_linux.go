package collect

import "syscall"

// changeTimeNS is the inode change time of a file in nanoseconds.
func changeTimeNS(st *syscall.Stat_t) int64 { return st.Ctim.Nano() }
