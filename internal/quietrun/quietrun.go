// Package quietrun runs a client program of the operator's (herdr, hc) on
// behalf of another command, in a way that can never ask the operator
// anything: the machine sync runs after other commands, and neither the
// program nor an ssh it starts may prompt in the middle of them.
package quietrun

import (
	"bytes"
	"context"
	"os/exec"
	"syscall"
	"time"
)

// waitDelay bounds how long a killed call may still hold its output pipes
// through a child it started.
const waitDelay = 5 * time.Second

// Run executes argv and returns what it wrote. The program runs in a
// session of its own, without a controlling terminal and with stdin from
// the null device, so an ssh that needs a passphrase fails instead of
// prompting; when ctx ends, the whole session is killed, ssh included.
func Run(ctx context.Context, argv []string) (stdout, stderr []byte, err error) {
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	// A nil Stdin reads from the null device.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = waitDelay
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	err = cmd.Run()
	return out.Bytes(), errOut.Bytes(), err
}
