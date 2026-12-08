package main

import (
	"strings"
	"time"

	"github.com/darkodemic/smith/internal/agentsetup"
	"github.com/darkodemic/smith/internal/auth"
	"github.com/darkodemic/smith/internal/cliout/prompt"
	"github.com/darkodemic/smith/internal/cliout/ui"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/sandbox"
)

// Questions of ADR-0030. A command asks only for input it needs and was
// not given, and only when a.interactive() holds; otherwise the missing
// input is an error that names the flag (needInput). After an answered
// question the command shows the command line that would have given the
// same answers (sameAs), so the flags are learnt from the questions.

// needInput is the error for input a question would have asked for when
// no question can be asked: what names the input, flag the way to pass it.
func (a *app) needInput(what, flag string) error {
	reason := "there is no terminal to ask on"
	if a.nonInteractive {
		reason = "--non-interactive is set"
	} else if a.json {
		reason = "--json is set"
	}
	return ops.New(ops.CategoryInvalidInput, what+" is required and "+reason).
		WithRemediation("pass " + flag + ", or run the command on a terminal")
}

// choose, chooseMany and input ask through the invocation's prompter and
// remember that a question was answered.
func (a *app) choose(question string, opts []prompt.Option, def int) (int, error) {
	i, err := a.prompter(a.stdin).Choose(question, opts, def)
	if err == nil {
		a.asked = true
	}
	return i, err
}

func (a *app) chooseMany(question string, opts []prompt.Option) ([]int, error) {
	idx, err := a.prompter(a.stdin).ChooseMany(question, opts)
	if err == nil {
		a.asked = true
	}
	return idx, err
}

func (a *app) input(question, def string) (string, error) {
	v, err := a.prompter(a.stdin).Input(question, def)
	if err == nil {
		a.asked = true
	}
	return v, err
}

// sameAs shows the command line equivalent to the answers given, once a
// question was asked (ADR-0030 D1). It is a detail: -q hides it.
func (a *app) sameAs(argv ...string) {
	if !a.asked || a.json {
		return
	}
	a.out().Detail("same as: " + shellWords(argv))
}

// shellWords joins argv for display, quoting what a shell would split.
func shellWords(argv []string) string {
	parts := make([]string, 0, len(argv))
	for _, w := range argv {
		if w == "" || strings.ContainsAny(w, " \t\"'$`\\!*?[]{}()<>|&;#~") {
			w = "'" + strings.ReplaceAll(w, "'", `'\''`) + "'"
		}
		parts = append(parts, w)
	}
	return strings.Join(parts, " ")
}

// sandboxState describes a sandbox in a word or two: the runtime state and,
// when an agent is bound, its state and profile ("running · agent running
// · claude-alice"). Summary.Agent is the agent's state, not its adapter.
func sandboxState(r sandbox.Summary) string {
	parts := []string{strings.ToLower(r.Runtime)}
	if r.Agent != "" && r.Agent != string(sandbox.AgentNone) {
		parts = append(parts, "agent "+strings.ToLower(r.Agent))
	}
	if r.Auth != "" {
		parts = append(parts, r.Auth)
	}
	return strings.Join(parts, " · ")
}

// sandboxOptions describes sandboxes for a list prompt.
func sandboxOptions(rows []sandbox.Summary, now time.Time) []prompt.Option {
	opts := make([]prompt.Option, len(rows))
	for i, r := range rows {
		opts[i] = prompt.Option{Label: r.Name, Detail: sandboxState(r) + " · " + ui.Relative(r.LastActivity, now)}
	}
	return opts
}

// chooseSandbox asks which of the sandboxes the command acts on and shows
// the command line that names it.
func (a *app) chooseSandbox(rows []sandbox.Summary, pc *projectContext) (string, error) {
	return a.chooseSandboxWith(rows, pc, 0)
}

// chooseSandboxWith is chooseSandbox with the preselected option; -1
// preselects nothing, for commands that delete.
func (a *app) chooseSandboxWith(rows []sandbox.Summary, pc *projectContext, def int) (string, error) {
	i, err := a.choose("Which sandbox?", sandboxOptions(rows, time.Now()), def)
	if err != nil {
		return "", err
	}
	name := rows[i].Name
	a.sameAs(append(strings.Fields(a.cmdPath), shortRef(name, pc))...)
	return name, nil
}

// profileOption describes an auth profile for a list prompt: its kind and
// what identifies the account (email, forge host or gateway URL).
func profileOption(v *auth.View) prompt.Option {
	parts := []string{v.Kind}
	switch {
	case v.Login != nil && v.Login.Email != "":
		parts = append(parts, v.Login.Email)
	case v.GitForge != nil:
		parts = append(parts, v.GitForge.Host)
	case len(v.Routes) > 0:
		parts = append(parts, v.Routes[0].BaseURL)
	}
	if v.Kind == auth.TypeClaudeSubscription && v.Credential != "" {
		parts = append(parts, v.Credential)
	}
	o := prompt.Option{Label: v.Alias, Detail: strings.Join(parts, " · ")}
	if !v.Enabled {
		o.Disabled = "disabled; enable it first"
	}
	return o
}

// adapterOptions lists the agent adapters a project or sandbox can run.
func adapterOptions() []prompt.Option {
	return []prompt.Option{
		{Label: auth.AgentClaude, Detail: "Claude Code"},
		{Label: "codex", Detail: "Codex"},
		{Label: "fake", Detail: "test adapter without a real agent"},
	}
}

// adapterIndex is the position of an adapter in adapterOptions, or -1.
func adapterIndex(name string) int {
	for i, o := range adapterOptions() {
		if o.Label == name {
			return i
		}
	}
	return -1
}

// setupOptions lists agent setups for a list prompt, with "none" first
// when the command accepts no setup.
func setupOptions(views []agentsetup.View, withNone bool) []prompt.Option {
	var opts []prompt.Option
	if withNone {
		opts = append(opts, prompt.Option{Label: "none", Detail: "no agent setup"})
	}
	for _, v := range views {
		detail := v.Mode
		if v.Revision != "" {
			detail += " · revision " + shortRevision(v.Revision)
		}
		if v.Default {
			detail += " · default"
		}
		opts = append(opts, prompt.Option{Label: v.Name, Detail: detail})
	}
	return opts
}

func shortRevision(rev string) string {
	if len(rev) > 7 {
		return rev[:7]
	}
	return rev
}
