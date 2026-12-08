// Command smith is the operator CLI. It talks to smithd over the local control
// socket or, with --remote, over the SSH control channel. This milestone
// provides the skeleton plus configuration and lock inspection commands;
// sandbox commands arrive with the daemon.
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/spf13/cobra"

	"github.com/darkodemic/smith/internal/cliout"
	"github.com/darkodemic/smith/internal/cliout/prompt"
	"github.com/darkodemic/smith/internal/cliout/ui"
	"github.com/darkodemic/smith/internal/ops"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

// run executes the CLI and maps errors to exit codes. It is separated from
// main so that tests can drive the whole command tree in-process.
func run(args []string, stdout, stderr io.Writer) int {
	return runWithStdin(args, os.Stdin, stdout, stderr)
}

// runWithStdin is run with an explicit stdin, for piped credentials and tests.
func runWithStdin(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	app := newApp(stdout, stderr)
	app.stdin = stdin
	defer func() {
		if app.ui != nil {
			app.ui.Stop()
		}
	}()
	root := app.rootCommand()
	root.SetArgs(args)
	// The lookup below runs before cobra parses any flag, so the output
	// mode of an error found there is read from the arguments directly.
	app.json = wantsJSON(args)
	// An unresolvable command is a typo, not an internal failure. Cobra
	// reports it from Execute as a plain error, so it is resolved here with
	// cobra's own lookup rather than by matching its message. A shell
	// completion request (`smith __complete ...`, issued by the completion
	// scripts) is served by a hidden command cobra adds inside Execute, so it
	// must not go through this lookup.
	if !completionRequest(args) {
		if err := unknownCommand(root, args); err != nil {
			e := ops.Wrap(ops.CategoryInvalidInput, err, err.Error()).
				WithRemediation("see `smith --help` for the available commands")
			if app.json {
				_ = cliout.WriteJSONError(stdout, e)
			} else {
				app.out().Error(e)
			}
			return e.Category.ExitCode()
		}
	}
	// Ctrl-C and SIGTERM cancel the command's context instead of killing
	// the process on the spot: child processes started with that context
	// (sftp, ssh, git) are ended, and the deferred clean-up of staging
	// directories runs, so no partial download stays behind.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := root.ExecuteContext(ctx); err != nil {
		if ctx.Err() != nil && !errors.Is(err, prompt.ErrCancelled) {
			app.out().Step(ui.Skipped, "interrupted")
			return 130
		}
		var ec exitCodeError
		if errors.As(err, &ec) {
			return ec.code
		}
		if errors.Is(err, prompt.ErrCancelled) {
			// The operator ended a prompt with Esc or Ctrl-C: nothing was
			// changed, and the exit code is the one an interrupt gives.
			app.out().Step(ui.Skipped, "cancelled")
			return 130
		}
		e := ops.Coerce(err)
		if e.Category == ops.CategoryInternal && (errors.Is(err, context.DeadlineExceeded) || errors.Is(err, os.ErrDeadlineExceeded)) {
			// A deadline that ran out is a timeout, with the timeout exit
			// code, wherever in the client it was hit.
			e = ops.Wrap(ops.CategoryTimeout, err, err.Error())
		}
		if app.json {
			_ = cliout.WriteJSONError(stdout, e)
		} else {
			app.out().Error(e)
		}
		return e.Category.ExitCode()
	}
	return 0
}

// unknownCommand reports a command path that names nothing: a word cobra
// cannot resolve at the root, or a word left over under a group command
// that only holds subcommands (`smith project bogus`). Cobra would print
// the group's help for the latter and exit 0, which a script reads as
// success.
func unknownCommand(root *cobra.Command, args []string) error {
	cmd, rest, err := root.Find(args)
	if err != nil {
		return err
	}
	if cmd == nil || cmd.Runnable() || !cmd.HasSubCommands() {
		return nil
	}
	// Find leaves the flags and their values in rest; the group's own flag
	// set (persistent ones from the root included) tells them apart from
	// words. A flag cobra does not know is cobra's error to report.
	if err := cmd.ParseFlags(rest); err != nil {
		return nil //nolint:nilerr // cobra reports the flag error itself
	}
	for _, a := range cmd.Flags().Args() {
		if a == "--" {
			return nil
		}
		if strings.HasPrefix(a, "-") {
			continue
		}
		return fmt.Errorf("unknown command %q for %q", a, cmd.CommandPath())
	}
	return nil
}

// wantsJSON reports whether the arguments select JSON output, for errors
// raised before cobra parses the flags. A `--` ends the flags.
func wantsJSON(args []string) bool {
	for _, a := range args {
		switch a {
		case "--":
			return false
		case "--json", "--json=true":
			return true
		}
	}
	return false
}

// completionRequest reports the hidden command the generated completion
// scripts call back into (`smith __complete ...`, or the no-description
// variant); cobra registers it inside Execute.
func completionRequest(args []string) bool {
	return len(args) > 0 && (args[0] == cobra.ShellCompRequestCmd || args[0] == cobra.ShellCompNoDescRequestCmd)
}
