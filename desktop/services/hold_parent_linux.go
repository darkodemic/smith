//go:build linux

package services

import (
	"os/exec"
	"syscall"
)

// endWithParent has the kernel ask a held command to end when the
// application is gone without having stopped it (a crash, a kill): a
// forward must not listen on after the application that shows it. The
// signal follows the thread that started the command, which is why
// holdCommand keeps that thread for as long as the command runs.
func endWithParent(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGTERM}
}
