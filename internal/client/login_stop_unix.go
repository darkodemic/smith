//go:build unix

package client

import (
	"os"
	"syscall"
)

// stopProcess asks a command to end. It is killed when it has not ended
// after the grace the caller gives it.
func stopProcess(p *os.Process) error { return p.Signal(syscall.SIGTERM) }
