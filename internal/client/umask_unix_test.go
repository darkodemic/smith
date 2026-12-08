//go:build unix

package client_test

import (
	"syscall"
	"testing"
)

// setTestUmask gives the test program the usual umask (022).
func setTestUmask() { syscall.Umask(0o022) }

// TestATestProgramHasTheUsualUmask holds the umask the test program sets:
// with one that lets a group write, no directory a test makes could hold
// a run directory, and code under test would fall through to another.
func TestATestProgramHasTheUsualUmask(t *testing.T) {
	now := syscall.Umask(0o022)
	syscall.Umask(now)
	if now != 0o022 {
		t.Fatalf("the umask of the test program is %#o", now)
	}
}
