package main

import (
	"fmt"

	"github.com/spf13/cobra"

	"github.com/darkodemic/smith/internal/cliout/prompt"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/sandbox"
)

// rootMenu is `smith` without arguments on a terminal (ADR-0030 D5, the
// operator's choice): the context in one line and the commands that make
// sense in it, to pick from; the pick runs as if it had been typed. Once
// ADR-0031 lands this is where the TUI opens. Without a terminal `smith`
// prints its help, as before.
func (a *app) rootMenu(root *cobra.Command) error {
	ctx := root.Context()
	u := a.out()
	pc, err := a.resolveProject("")
	if err != nil {
		return err
	}
	var argv []string
	if pc == nil {
		a.header("smith", "no project is bound to this folder")
		opts := []prompt.Option{
			{Label: "init", Detail: "set this folder up for smith: project, default agent, grants, binding"},
			{Label: "list", Detail: "every sandbox on " + a.hostLabel()},
			{Label: "auth", Detail: "the auth profiles"},
			{Label: "help", Detail: "every command"},
		}
		i, err := a.choose("What now?", opts, 0)
		if err != nil {
			return err
		}
		argv = [][]string{{"init"}, {"list", "--all"}, {"auth", "list"}, {"--help"}}[i]
	} else {
		var opts []prompt.Option
		var argvs [][]string
		add := func(label, detail string, args ...string) {
			opts = append(opts, prompt.Option{Label: label, Detail: detail})
			argvs = append(argvs, args)
		}
		rows, err := a.listSandboxes(ctx)
		if err != nil {
			// smithd is not reachable: the menu still appears, without the
			// counts and without the choices that need the daemon, and the
			// reason is a note above it. The old behaviour, the error alone
			// with a failing exit, hid every command behind one that could
			// not run.
			a.header("smith", fmt.Sprintf("project %s (%s)", pc.Name, pc.Source))
			u.Note("smithd is not reachable: " + ops.Coerce(err).Message)
			add("doctor", "check the host and smithd", "doctor")
			add("help", "every command", "--help")
		} else {
			mine := projectRows(rows, pc.Name)
			running := 0
			for _, r := range mine {
				if r.Runtime == string(sandbox.RuntimeRunning) {
					running++
				}
			}
			a.header("smith", fmt.Sprintf("project %s (%s) · %d %s, %d running", pc.Name, pc.Source, len(mine), plural(len(mine), "sandbox", "sandboxes"), running))
			if len(mine) > 0 {
				add("attach", "back to a sandbox of this project", "attach")
			}
			add("up", "a new sandbox with a fresh conversation", "up")
			add("list", "the sandboxes of this project", "list")
			if len(mine) > 0 {
				add("fetch", "bring an agent's commits home", "fetch")
			}
			if running > 0 {
				add("stop", "stop a sandbox; data and identities stay", "stop")
			}
			add("help", "every command", "--help")
		}
		i, err := a.choose("What now?", opts, 0)
		if err != nil {
			return err
		}
		argv = argvs[i]
	}
	a.sameAs(append([]string{"smith"}, argv...)...)
	root.SetArgs(argv)
	return root.Execute()
}
