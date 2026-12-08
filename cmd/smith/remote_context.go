package main

import (
	core "github.com/darkodemic/smith/internal/client"

	"github.com/spf13/cobra"

	"github.com/darkodemic/smith/internal/remote"
)

// Remote context (ADR-0033): the workstation a command runs against when
// --remote is not typed. It comes from SMITH_REMOTE, then from the current
// remote `smith remote use` recorded in the registry; `local` from any
// source means this host. The resolved name is what every reader of
// a.remote sees, so bindings, the SSH aliases and the control channel
// follow it the same way they follow a typed --remote (D5).

// resolveRemote settles a.remote for this invocation. The `smith remote`
// commands manage the registry itself and skip it, so that a stale current
// remote can be fixed by the commands meant for that; the commands that act
// on this host or on its files alone skip it too (ADR-0033 D5). A shell
// completion request resolves it, because the sandbox names come from the
// remote daemon, but never fails on it: TAB prints no error.
func (a *app) resolveRemote(cmd *cobra.Command) error {
	if skipsRemoteResolution(cmd) {
		return nil
	}
	name, source, err := core.ResolveRemote(a.remote)
	if err != nil {
		if completionCommand(cmd) {
			return nil
		}
		return err
	}
	a.remote = name
	if source != remote.SourceFlag {
		a.remoteSource = source
	}
	return nil
}

// localOnlyGroups are the top-level commands that never open the control
// channel of a chosen workstation: the registry commands themselves, the
// host setup, which acts on this host whatever the device's choice says,
// and the commands over this host's files. A typed --remote on them keeps
// whatever meaning it has today; the shell's and the device's choice are
// not read, so a registry that does not parse cannot stop `uninstall
// --client` from removing it.
var localOnlyGroups = map[string]bool{"remote": true, "install": true, "uninstall": true, "config": true, "lock": true, "completion": true}

// skipsRemoteResolution reports whether cmd, or the top-level command it
// belongs to, is one of localOnlyGroups.
func skipsRemoteResolution(cmd *cobra.Command) bool {
	for c := cmd; c != nil && c.HasParent(); c = c.Parent() {
		if !c.Parent().HasParent() {
			return localOnlyGroups[c.Name()]
		}
	}
	return false
}

// completionCommand reports whether cmd is cobra's hidden completion
// request (`smith __complete ...`).
func completionCommand(cmd *cobra.Command) bool {
	return cmd.Name() == cobra.ShellCompRequestCmd || cmd.Name() == cobra.ShellCompNoDescRequestCmd
}

// remoteContext is the header text for a remote that was not typed on the
// command line, "remote home (remotes.yaml)" (ADR-0033 D4); empty for a
// typed --remote and for the local daemon.
func (a *app) remoteContext() string {
	if a.remote == "" || a.remoteSource == "" {
		return ""
	}
	return "remote " + a.remote + " (" + a.remoteSource + ")"
}

// header prints a header line: the command and its context. The first
// header of an invocation also carries the remote when it was not typed,
// so that the operator sees which workstation the command acts on once,
// before anything else.
func (a *app) header(command, context string) {
	if !a.headerDone {
		a.headerDone = true
		if rc := a.remoteContext(); rc != "" {
			if context == "" {
				context = rc
			} else {
				context = rc + " · " + context
			}
		}
	}
	a.out().Header(command, context)
}

// announceRemote prints the header with the remote alone, for a command
// that opens the control channel or an SSH alias before, or without, a
// context of its own. It prints nothing when the remote was typed, when
// the local daemon applies, or when a header is already out.
func (a *app) announceRemote() {
	if a.headerDone || a.remoteContext() == "" {
		return
	}
	cmd := a.cmdPath
	if cmd == "" {
		cmd = "smith"
	}
	a.header(cmd, "")
}

// remoteInEffect describes the remote this invocation would run against
// and why, for `smith remote use` without a name and the `remote list`
// footer. It resolves from the raw flag, the environment and the file,
// because the `smith remote` commands skip resolveRemote.
func (a *app) remoteInEffect() (name, source string, err error) {
	return core.ResolveRemote(a.remote)
}

// remoteSourceSuffix completes a message about --remote when the remote
// was not typed: " (in effect from SMITH_REMOTE)". The operator who did
// not type the flag otherwise reads the refusal as a mistake of the
// command.
func remoteSourceSuffix(source string) string {
	if source == "" {
		return ""
	}
	return " (in effect from " + source + ")"
}
