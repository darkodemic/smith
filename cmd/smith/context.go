package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	core "github.com/darkodemic/smith/internal/client"

	"golang.org/x/term"

	"github.com/darkodemic/smith/internal/bindings"
	"github.com/darkodemic/smith/internal/cliout/prompt"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/sandbox"
)

// Project context (ADR-0018 D1): the project a command acts on when it is
// not named on the command line. It comes from --project, then
// SMITH_PROJECT, then the binding of the working directory that `smith
// project use` wrote. The repository never supplies it.

// interactiveTerminal reports whether stdin, stdout and stderr are all
// terminals, which is what prompts (asked on stderr, answered on stdin)
// and `smith up`'s attach need. Tests replace it.
var interactiveTerminal = func() bool {
	return term.IsTerminal(int(os.Stdin.Fd())) && term.IsTerminal(int(os.Stdout.Fd())) && term.IsTerminal(int(os.Stderr.Fd()))
}

// workingDir is the directory bindings are looked up for; tests replace it.
var workingDir = os.Getwd

// projectContext is a resolved project and the reason it applies.
type projectContext struct {
	Name string `json:"project"`
	// Source says where the project came from: "--project",
	// "SMITH_PROJECT" or "binding DIR".
	Source string `json:"source"`
	// Dir is the bound directory when Source is a binding.
	Dir string `json:"dir,omitempty"`
}

// resolveProject returns the project context, or nil when there is none.
// flag is the value of a command's own --project flag, if it has one.
func (a *app) resolveProject(flag string) (*projectContext, error) {
	if flag != "" {
		return &projectContext{Name: flag, Source: "--project"}, nil
	}
	if env := os.Getenv("SMITH_PROJECT"); env != "" {
		return &projectContext{Name: env, Source: "SMITH_PROJECT"}, nil
	}
	dir, err := a.currentDir()
	if err != nil {
		return nil, err
	}
	f, err := bindings.Load(bindings.DefaultPath())
	if err != nil {
		return nil, err
	}
	e, ok := f.Lookup(dir, a.remote)
	if !ok {
		return nil, nil
	}
	return &projectContext{Name: e.Project, Source: "binding " + tildePath(e.Dir), Dir: e.Dir}, nil
}

// currentDir is the canonical working directory.
func (a *app) currentDir() (string, error) {
	wd, err := workingDir()
	if err != nil {
		return "", ops.Wrap(ops.CategoryPrecondition, err, "cannot determine the working directory")
	}
	return bindings.CanonicalDir(wd)
}

// announceProject opens the output with the command and the project it
// acts on, and why: "smith stop · project app (binding ~/src/app)". It
// prints once per invocation; JSON output stays free of it.
func (a *app) announceProject(pc *projectContext) {
	if pc == nil || a.pc != nil {
		return
	}
	a.pc = pc
	cmd := a.cmdPath
	if cmd == "" {
		cmd = "smith"
	}
	a.header(cmd, "project "+pc.Name+" ("+pc.Source+")")
}

// ref is how the output names a sandbox: its number within the announced
// project context, else its full name.
func (a *app) ref(name string) string {
	return shortRef(name, a.pc)
}

// tildePath shortens a path under the home directory to ~/...
func tildePath(p string) string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return p
	}
	if p == home {
		return "~"
	}
	if strings.HasPrefix(p, home+string(filepath.Separator)) {
		return "~" + p[len(home):]
	}
	return p
}

// isNumber reports whether s is a bare decimal number, the short form of a
// numbered sandbox name (ADR-0018 D3).
func isNumber(s string) bool { return core.IsNumber(s) }

// numberOf returns N when name is `<project>-N`, else "".
func numberOf(name, projectName string) string {
	if projectName == "" {
		return ""
	}
	n, ok := strings.CutPrefix(name, projectName+"-")
	if !ok || !isNumber(n) {
		return ""
	}
	return n
}

// sandboxArg resolves an explicit sandbox argument: a bare number within a
// project context means `<project>-<number>`; anything else, and a number
// outside a context, is the literal name.
func (a *app) sandboxArg(arg string) (string, error) {
	if !isNumber(arg) {
		return arg, nil
	}
	pc, err := a.resolveProject("")
	if err != nil || pc == nil {
		return arg, err
	}
	a.announceProject(pc)
	// Sandboxes are numbered without leading zeros; `smith attach 02` means
	// the same sandbox as `smith attach 2`.
	n, _ := strconv.Atoi(arg)
	return pc.Name + "-" + strconv.Itoa(n), nil
}

// sandboxRef resolves the sandbox a command acts on (ADR-0018 D6): the
// explicit argument through sandboxArg, or, when it is omitted, the only
// sandbox of the context project.
func (a *app) sandboxRef(ctx context.Context, args []string) (string, error) {
	if len(args) > 0 && args[0] != "" {
		return a.sandboxArg(args[0])
	}
	pc, err := a.resolveProject("")
	if err != nil {
		return "", err
	}
	if pc == nil {
		return "", ops.New(ops.CategoryInvalidInput, "no sandbox named and no project context here").
			WithRemediation("name the sandbox, or bind this folder to a project with `smith project use NAME` so the name can be left out")
	}
	a.announceProject(pc)
	rows, err := a.listSandboxes(ctx)
	if err != nil {
		return "", err
	}
	mine := projectRows(rows, pc.Name)
	switch len(mine) {
	case 1:
		return mine[0].Name, nil
	case 0:
		return "", ops.Newf(ops.CategoryNotFound, "project %s has no sandbox", pc.Name).
			WithRemediation("create one with `smith up`")
	}
	if a.interactive() {
		return a.chooseSandbox(mine, pc)
	}
	names := make([]string, 0, len(mine))
	for _, r := range mine {
		names = append(names, r.Name)
	}
	return "", ops.Newf(ops.CategoryInvalidInput, "project %s has %d sandboxes: %s", pc.Name, len(mine), strings.Join(names, ", ")).
		WithRemediation("name one, by its number or its full name (see `smith list`)")
}

// callOnce makes one call to the daemon over a short-lived connection.
func (a *app) callOnce(ctx context.Context, method string, params, result any) error {
	cl, err := a.connect(ctx)
	if err != nil {
		return err
	}
	defer cl.close()
	return cl.call(ctx, method, params, result, nil, time.Minute)
}

// listSandboxes fetches the sandbox list over a short-lived connection.
func (a *app) listSandboxes(ctx context.Context) ([]sandbox.Summary, error) {
	cl, err := a.connect(ctx)
	if err != nil {
		return nil, err
	}
	defer cl.close()
	var rows []sandbox.Summary
	if err := core.ListSandboxesInto(ctx, cl.Session, &rows); err != nil {
		return nil, err
	}
	return rows, nil
}

// projectRows keeps the rows of one project.
func projectRows(rows []sandbox.Summary, projectName string) []sandbox.Summary {
	var out []sandbox.Summary
	for _, r := range rows {
		if r.Project == projectName {
			out = append(out, r)
		}
	}
	return out
}

// Prompts read answers from a.stdin through one shared buffered reader, so
// consecutive questions do not lose input to each other's buffers.

// errNoAnswer is returned when stdin ends before a question is answered.
var errNoAnswer = errors.New("no answer")

func (a *app) readLine() (string, error) {
	line, err := a.prompter(a.stdin).ReadLine()
	if err != nil {
		return "", errNoAnswer
	}
	return line, nil
}

// ask prints question with its default and returns the answer, or the
// default for an empty line.
func (a *app) ask(question, def string) (string, error) {
	a.out().Question(question, def)
	line, err := a.readLine()
	a.out().Answered()
	if err != nil {
		return "", ops.New(ops.CategoryPrecondition, "no answer to: "+question).
			WithRemediation("answer on the terminal, or pass --yes to accept every proposal")
	}
	if line == "" {
		return def, nil
	}
	return line, nil
}

// confirm asks a yes/no question whose default is yes.
func (a *app) confirm(question string) (bool, error) {
	// Yes is the default here because init proposes and the operator
	// confirms.
	return a.confirmDefault(question, true)
}

// confirmDefault asks a yes/no question with the given default.
func (a *app) confirmDefault(question string, def bool) (bool, error) {
	// The same yes/no prompt every other question uses (an unclear answer
	// is asked again, Esc cancels).
	ok, err := a.prompter(a.stdin).Confirm(question, def)
	if err != nil {
		if errors.Is(err, prompt.ErrCancelled) {
			return false, err
		}
		return false, ops.New(ops.CategoryPrecondition, "no answer to: "+question).
			WithRemediation("answer on the terminal, or pass --yes to accept every proposal")
	}
	a.asked = true
	return ok, nil
}
