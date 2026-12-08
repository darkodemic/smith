//go:build !linux

package services

import "os/exec"

// endWithParent does nothing where the system has no signal for the end
// of a parent: a held command there is ended by StopForwards alone, and
// one whose application was killed stays until its sandbox stops.
func endWithParent(*exec.Cmd) {}
