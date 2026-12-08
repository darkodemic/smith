package main

import (
	"io"

	"github.com/darkodemic/smith/internal/cliout/ui"
	"github.com/darkodemic/smith/internal/control"
)

// Shared output helpers (ADR-0020). Every command writes its human output
// through the UI: a header when it acts in a context (announceProject), one
// step line per action, notes for whatever changes the outcome, and a Next
// block when it leaves something for the operator. Results that scripts
// read stay on stdout and are unchanged under --json.

// step runs one action as a UI step: an animated line with the daemon's
// progress while fn runs, then running is replaced by done (or marked
// failed). fn receives the progress callback for cl.call.
func (a *app) step(running, done string, fn func(progress func(control.Progress)) error) error {
	t := a.out().Begin(running)
	return t.End(fn(a.progressPrinter()), done)
}

// next closes a command with the commands the operator can run now.
func (a *app) next(items ...ui.NextItem) {
	a.out().Next(items...)
}

// terminalStreams are the streams under the UI, for a child process that
// uses the terminal itself (ssh, VS Code, ssh-keygen's passphrase prompt,
// the setup chain under sg): the UI's writers are not files, so a child
// handed them would get pipes instead of the terminal. The animated line
// is cleared first.
func (a *app) terminalStreams() (io.Writer, io.Writer) {
	a.out().Stop()
	return a.rawStdout, a.rawStderr
}
