//go:build !unix

package services

import "os"

// interrupt ends a command the application holds; where there is no
// signal to ask with, it is killed.
func interrupt(p *os.Process) error { return p.Kill() }
