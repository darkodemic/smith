package prompt

import (
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"golang.org/x/term"

	"github.com/darkodemic/smith/internal/ops"
)

// termHooks are the terminal primitives of the list prompts. The defaults
// use golang.org/x/term on the stdin descriptor; tests replace them.
type termHooks struct {
	// makeRaw switches the terminal to raw mode and returns the restore.
	makeRaw func(fd int) (func() error, error)
	// size returns the terminal's columns and rows.
	size func(fd int) (int, int, error)
	// exit ends the process after a signal restored the terminal.
	exit func(code int)
}

func defaultTermHooks() termHooks {
	return termHooks{
		makeRaw: func(fd int) (func() error, error) {
			state, err := term.MakeRaw(fd)
			if err != nil {
				return nil, err
			}
			return func() error { return term.Restore(fd, state) }, nil
		},
		size: term.GetSize,
		exit: os.Exit,
	}
}

// watchSignals restores the terminal and ends the process when SIGTERM or
// SIGHUP arrives while a prompt holds the terminal in raw mode; Ctrl-C is
// a key then (ISIG is off) and the prompt handles it itself. The returned
// function stops watching.
func (p *Prompter) watchSignals(restore func()) func() {
	ch := make(chan os.Signal, 1)
	signal.Notify(ch, syscall.SIGTERM, syscall.SIGHUP)
	done := make(chan struct{})
	go func() {
		select {
		case sig := <-ch:
			restore()
			code := 128
			if n, ok := sig.(syscall.Signal); ok {
				code += int(n)
			}
			p.term.exit(code)
		case <-done:
		}
	}()
	return func() {
		signal.Stop(ch)
		close(done)
	}
}

// ttyPath is the controlling terminal of the process; a test points it at a
// path that cannot be opened.
var ttyPath = "/dev/tty"

// NoTerminalError is what the credential prompt answers when the process has
// no controlling terminal to ask on.
func NoTerminalError() error {
	return ops.New(ops.CategoryPrecondition, "no terminal for the credential prompt").WithRemediation("pipe the credential with --secret-stdin")
}

// ReadSecretTTY is the no-echo prompt on the controlling terminal: the
// credential never passes through the UI's writers or a pipe.
func ReadSecretTTY(prompt string) (string, error) {
	tty, err := os.OpenFile(ttyPath, os.O_RDWR, 0)
	if err != nil {
		return "", NoTerminalError()
	}
	defer func() { _ = tty.Close() }()
	fmt.Fprint(tty, prompt)
	fd := int(tty.Fd())
	// ReadPassword turns echo off and has nothing to turn it back on when
	// the process is interrupted at the prompt; the operator's shell would
	// then show nothing of what they type until `stty sane`. The state is
	// restored on an interrupt here, and the signal is handed on.
	state, stateErr := term.GetState(fd)
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	done := make(chan struct{})
	go func() {
		select {
		case s := <-sig:
			if stateErr == nil {
				_ = term.Restore(fd, state)
			}
			fmt.Fprintln(tty)
			signal.Stop(sig)
			_ = syscall.Kill(syscall.Getpid(), s.(syscall.Signal))
		case <-done:
		}
	}()
	b, err := term.ReadPassword(fd)
	close(done)
	signal.Stop(sig)
	fmt.Fprintln(tty)
	if err != nil {
		return "", ops.Wrap(ops.CategoryInvalidInput, err, "credential prompt failed")
	}
	s := strings.TrimRight(string(b), "\r\n")
	if s == "" {
		return "", ops.New(ops.CategoryInvalidInput, "empty credential")
	}
	return s, nil
}
