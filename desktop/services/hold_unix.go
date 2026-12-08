//go:build unix

package services

import (
	"os"
	"syscall"
)

// interrupt asks a command the application holds to end.
func interrupt(p *os.Process) error { return p.Signal(syscall.SIGTERM) }
