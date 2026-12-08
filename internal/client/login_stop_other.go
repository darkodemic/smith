//go:build !unix

package client

import "os"

// stopProcess ends a command. Where there is no signal to ask with, it is
// killed at once.
func stopProcess(p *os.Process) error { return p.Kill() }
