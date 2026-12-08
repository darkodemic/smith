package main

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/spf13/cobra"

	"github.com/darkodemic/smith/internal/atomicfile"
	"github.com/darkodemic/smith/internal/cliout/ui"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/paths"
	"github.com/darkodemic/smith/internal/setup"
)

// Shell completion at install time (ADR-0017, amendment of 22 October 2026).
// A tarball install writes the scripts for every shell under paths.Sharedir,
// the way the smith package ships them under /usr/share. The client step
// covers an operator whose smith came without them: for the login shell
// only, and only with the operator's yes, it writes the script where that
// shell loads per-user completion from, or for zsh, which has no such
// directory, a fenced line at the end of .zshrc.

// clientCompletionMarker heads every completion script the client step
// writes into the operator's home, so that `smith uninstall --client`
// removes those and never a file of the operator's own.
const clientCompletionMarker = "# Written by `smith install --client`; removed by `smith uninstall --client`."

// completionScripts renders, from the command tree, the scripts `smith
// completion bash|zsh|fish` prints by default (with descriptions).
func completionScripts(root *cobra.Command) (map[string]string, error) {
	if root == nil {
		return nil, ops.New(ops.CategoryInternal, "no command tree to render the shell completion from")
	}
	var bash, zsh, fish bytes.Buffer
	if err := root.GenBashCompletionV2(&bash, true); err != nil {
		return nil, ops.Wrap(ops.CategoryInternal, err, "cannot render the bash completion script")
	}
	if err := root.GenZshCompletion(&zsh); err != nil {
		return nil, ops.Wrap(ops.CategoryInternal, err, "cannot render the zsh completion script")
	}
	if err := root.GenFishCompletion(&fish, true); err != nil {
		return nil, ops.Wrap(ops.CategoryInternal, err, "cannot render the fish completion script")
	}
	return map[string]string{paths.ShellBash: bash.String(), paths.ShellZsh: zsh.String(), paths.ShellFish: fish.String()}, nil
}

// userCompletionFile is where bash-completion and fish load a per-user
// completion script from without any configuration. zsh has no such
// directory and gets "".
func userCompletionFile(shell, home string) string {
	switch shell {
	case paths.ShellBash:
		if d, _, _ := strings.Cut(os.Getenv("BASH_COMPLETION_USER_DIR"), ":"); d != "" {
			return filepath.Join(d, "completions", "smith")
		}
		base := os.Getenv("XDG_DATA_HOME")
		if base == "" {
			base = filepath.Join(home, ".local", "share")
		}
		return filepath.Join(base, "bash-completion", "completions", "smith")
	case paths.ShellFish:
		base := os.Getenv("XDG_CONFIG_HOME")
		if base == "" {
			base = filepath.Join(home, ".config")
		}
		return filepath.Join(base, "fish", "completions", "smith.fish")
	}
	return ""
}

// zshrcPath is the .zshrc an interactive zsh reads: under ZDOTDIR when set.
func zshrcPath(home string) string {
	if d := os.Getenv("ZDOTDIR"); d != "" {
		return filepath.Join(d, ".zshrc")
	}
	return filepath.Join(home, ".zshrc")
}

// bashCompletionLoader is the script of the bash-completion package that
// loads per-user completion scripts on demand; the distributions smith
// supports install it there.
const bashCompletionLoader = "/usr/share/bash-completion/bash_completion"

// notReplaceable says why an existing file in the operator's home must not
// be replaced by the rename an atomic write ends with, or "" when it may: a
// file of another account would become the operator's, and a hard link
// would split from its other names.
func notReplaceable(fi os.FileInfo) string {
	st, ok := fi.Sys().(*syscall.Stat_t)
	switch {
	case !ok:
		return ""
	case int(st.Uid) != os.Getuid():
		return "belongs to another account"
	case st.Nlink > 1:
		return "has other hard links"
	}
	return ""
}

// isClientCompletion reports whether a completion script carries the marker
// of the client step.
func isClientCompletion(data []byte) bool {
	return bytes.HasPrefix(data, []byte(clientCompletionMarker+"\n"))
}

// offerShellCompletion is the shell completion part of the client step. It
// asks, with no as the default, before it writes anything; without a
// terminal and without --shell-completion it only says what to add.
func (a *app) offerShellCompletion(f setupFlags, home string, stdin io.Reader) error {
	answer, err := parseYesNo("shell-completion", f.shellCompletion)
	if err != nil {
		return err
	}
	shell := filepath.Base(os.Getenv("SHELL"))
	system, known := paths.CompletionFiles(paths.Sharedir())[shell]
	if !known {
		return nil
	}
	if _, err := os.Stat(system); err == nil {
		a.out().Info(shell + " completion for smith is installed system-wide in " + system)
		return nil
	}
	c := completionOffer{shell: shell, answer: answer, given: f.shellCompletion != "",
		ask: f.shellCompletion == "" && !f.nonInteractive && a.env().terminal()}
	if shell == paths.ShellZsh {
		return a.offerZshCompletion(c, home, stdin)
	}
	return a.offerCompletionFile(c, f, home, stdin)
}

// completionOffer is the operator's standing on the client step's shell
// completion: an answer given with --shell-completion, or a question to ask.
type completionOffer struct {
	shell      string
	answer     bool
	given, ask bool
}

// declined handles the two cases that write nothing: no answer and nobody
// to ask, or --shell-completion no. It prints how to do it by hand and
// reports whether the caller is done.
func (a *app) declined(c completionOffer, how, target string) bool {
	u := a.out()
	switch {
	case !c.given && !c.ask:
		u.Instruction(c.shell+" completion for smith: "+how, target)
		return true
	case c.given && !c.answer:
		u.Info(c.shell + " completion skipped (--shell-completion no)")
		u.Instruction(how, target)
		return true
	}
	return false
}

// offerZshCompletion adds the fenced setup.ZshCompletionLine at the end of
// .zshrc. A missing .zshrc runs no compinit, so it is not created; a .zshrc
// that is a symbolic link points into a file the operator manages elsewhere,
// so it is not written through.
func (a *app) offerZshCompletion(c completionOffer, home string, stdin io.Reader) error {
	u := a.out()
	rc := zshrcPath(home)
	shown := tildePath(rc)
	content, err := os.ReadFile(rc)
	if err != nil && !os.IsNotExist(err) {
		return ops.Wrap(ops.CategoryPrecondition, err, "cannot read "+rc)
	}
	if setup.HasZshCompletion(string(content)) {
		u.Info(shown + " already loads the zsh completion of smith")
		return nil
	}
	how := "add this line at the end of " + shown + ", after compinit, then open a new shell"
	if a.declined(c, how, setup.ZshCompletionLine) {
		return nil
	}
	fi, err := os.Lstat(rc)
	switch {
	case os.IsNotExist(err):
		u.Note(shown + " does not exist, so zsh runs no compinit and would not load the completion; smith does not create the file")
		u.Instruction("once "+shown+" runs compinit, "+how, setup.ZshCompletionLine)
		return nil
	case err != nil:
		return ops.Wrap(ops.CategoryPrecondition, err, "cannot read "+rc)
	case fi.Mode()&os.ModeSymlink != 0:
		u.Note(shown + " is a symbolic link; smith does not write through it into the file it points to")
		u.Instruction(how, setup.ZshCompletionLine)
		return nil
	case notReplaceable(fi) != "":
		u.Note(shown + " " + notReplaceable(fi) + "; smith does not rewrite it")
		u.Instruction(how, setup.ZshCompletionLine)
		return nil
	}
	if c.ask {
		u.Instruction("smith can add this line at the end of "+shown+", fenced so that `smith uninstall --client` removes it", setup.ZshCompletionLine)
		ok, err := a.prompter(stdin).Confirm("Add it to "+shown+"?", false)
		if err != nil {
			return err
		}
		if !ok {
			u.Info("zsh completion not added; the line above works when you add it by hand")
			return nil
		}
	}
	out, _ := setup.AppendZshCompletion(string(content))
	if err := atomicfile.Write(rc, []byte(out), fi.Mode().Perm()); err != nil {
		return ops.Wrap(ops.CategoryBackend, err, "cannot write "+rc)
	}
	u.Step(ui.OK, "added the zsh completion of smith at the end of "+shown)
	u.Instruction("load it in this shell", "exec zsh")
	return nil
}

// offerCompletionFile writes the bash or fish completion script, with the
// marker, into the shell's per-user completion directory. A file already
// there that smith did not write is the operator's and stays.
func (a *app) offerCompletionFile(c completionOffer, f setupFlags, home string, stdin io.Reader) error {
	u := a.out()
	target := userCompletionFile(c.shell, home)
	shown := tildePath(target)
	data, err := os.ReadFile(target)
	switch {
	case err == nil && isClientCompletion(data):
		u.Info(c.shell + " completion for smith is in " + shown)
		return nil
	case err == nil:
		u.Info(shown + " exists and smith did not write it; left alone")
		return nil
	case !os.IsNotExist(err):
		return ops.Wrap(ops.CategoryPrecondition, err, "cannot read "+target)
	}
	how := "write the script with"
	manual := "mkdir -p " + tildePath(filepath.Dir(target)) + " && smith completion " + c.shell + " > " + shown
	if a.declined(c, how, manual) {
		return nil
	}
	if c.ask {
		ok, err := a.prompter(stdin).Confirm("Write the "+c.shell+" completion script of smith to "+shown+"?", false)
		if err != nil {
			return err
		}
		if !ok {
			u.Info(c.shell + " completion not written")
			u.Instruction(how, manual)
			return nil
		}
	}
	scripts, err := completionScripts(f.root)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return ops.Wrap(ops.CategoryBackend, err, "cannot create "+filepath.Dir(target))
	}
	if err := atomicfile.Write(target, []byte(clientCompletionMarker+"\n"+scripts[c.shell]), 0o644); err != nil {
		return ops.Wrap(ops.CategoryBackend, err, "cannot write "+target)
	}
	u.Step(ui.OK, "wrote the "+c.shell+" completion of smith to "+shown)
	if c.shell == paths.ShellBash {
		if _, err := os.Stat(bashCompletionLoader); err != nil {
			u.Note("bash loads the script through the bash-completion package, which this host does not seem to have (" + bashCompletionLoader + "); install it from your distribution")
		} else {
			u.Detail("bash loads it through the bash-completion package")
		}
	}
	u.Instruction("load it in this shell", "exec "+c.shell)
	return nil
}

// clientCompletionFiles lists the completion scripts the client step wrote
// into the operator's home, whatever the login shell is today.
func clientCompletionFiles(home string) []string {
	var out []string
	for _, shell := range []string{paths.ShellBash, paths.ShellFish} {
		p := userCompletionFile(shell, home)
		if data, err := os.ReadFile(p); err == nil && isClientCompletion(data) {
			out = append(out, p)
		}
	}
	return out
}

// removeZshCompletion strips the fenced completion line from .zshrc. A line
// the operator wrote outside the fence is theirs and is only mentioned.
func (a *app) removeZshCompletion(home string) error {
	rc := zshrcPath(home)
	shown := tildePath(rc)
	fi, err := os.Lstat(rc)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return ops.Wrap(ops.CategoryPrecondition, err, "cannot read "+rc)
	}
	content, err := os.ReadFile(rc)
	if err != nil {
		return ops.Wrap(ops.CategoryPrecondition, err, "cannot read "+rc)
	}
	out, removed := setup.RemoveZshCompletion(string(content))
	switch {
	case !removed && setup.HasZshCompletion(string(content)):
		a.out().Note(shown + " loads the zsh completion of smith outside the smith fence; that line is yours, remove it by hand if you want it gone")
		return nil
	case !removed:
		return nil
	case fi.Mode()&os.ModeSymlink != 0:
		a.out().Note(shown + " is a symbolic link; remove the smith block with the completion line from the file it points to by hand")
		return nil
	case notReplaceable(fi) != "":
		a.out().Note(shown + " " + notReplaceable(fi) + "; remove the smith block with the completion line by hand")
		return nil
	}
	if err := atomicfile.Write(rc, []byte(out), fi.Mode().Perm()); err != nil {
		return ops.Wrap(ops.CategoryBackend, err, "cannot write "+rc)
	}
	a.out().Step(ui.OK, "removed the zsh completion block from "+shown)
	return nil
}

// zshCompletionFenced returns the .zshrc, as shown to the operator, when it
// carries the fenced completion line, and "" otherwise.
func zshCompletionFenced(home string) string {
	rc := zshrcPath(home)
	content, err := os.ReadFile(rc)
	if err != nil {
		return ""
	}
	if _, fenced := setup.RemoveZshCompletion(string(content)); !fenced {
		return ""
	}
	return tildePath(rc)
}
