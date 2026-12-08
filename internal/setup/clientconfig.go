package setup

import (
	"strings"

	"github.com/darkodemic/smith/internal/hostfacts"
)

// The operator's ~/.ssh/config is a shared file like the host sshd_config:
// setup owns exactly one fenced block in it and nothing else (ADR-0014). The
// block carries the Include of the Smith-managed alias file, which herdr and
// VS Code need because they read ~/.ssh/config themselves; `smith ssh` passes
// the alias file to ssh directly and works without it.

// IncludeAction says what EnsureSSHInclude did to the file.
type IncludeAction string

const (
	// IncludeAdded means a fenced block was inserted at the top.
	IncludeAdded IncludeAction = "added"
	// IncludeFenced means an unfenced Include the operator had written by
	// hand was wrapped in place, so uninstall can remove it later.
	IncludeFenced IncludeAction = "fenced"
	// IncludePresent means the fenced block was already there.
	IncludePresent IncludeAction = "present"
)

// EnsureSSHInclude returns content with a fenced `Include` of the alias file.
// The block goes at the top, because an Include inside a Host block applies
// to that block only and a typical config starts with `Host *`. Either
// spelling of the path is recognised, ~/.ssh/... or absolute; the block is
// written with the ~ form, the same one the alias file itself uses.
func EnsureSSHInclude(content, tildePath, absPath string) (string, IncludeAction) {
	lines := strings.SplitAfter(content, "\n")
	fenced, bare := locateInclude(lines, tildePath, absPath)
	switch {
	case fenced:
		return content, IncludePresent
	case bare >= 0:
		out := append([]string{}, lines[:bare]...)
		out = append(out, Fenced("Include "+tildePath))
		out = append(out, lines[bare+1:]...)
		return strings.Join(out, ""), IncludeFenced
	default:
		block := Fenced("Include " + tildePath)
		if strings.TrimSpace(content) != "" {
			block += "\n"
		}
		return block + content, IncludeAdded
	}
}

// RemoveSSHInclude strips the fenced block if it carries the Include, and
// reports whether it did. An Include the operator wrote and setup never
// fenced is left alone: it is theirs.
func RemoveSSHInclude(content, tildePath, absPath string) (string, bool) {
	lines := strings.SplitAfter(content, "\n")
	fenced, _ := locateInclude(lines, tildePath, absPath)
	if !fenced {
		return content, false
	}
	out, ok := StripFenced(content)
	if !ok {
		return content, false
	}
	// StripFenced leaves the blank line that separated the block from the
	// operator's own content.
	return strings.TrimLeft(out, "\n"), true
}

// locateInclude reports whether an Include of the alias file sits inside a
// fenced block, and otherwise the index of a bare Include line, or -1.
func locateInclude(lines []string, tildePath, absPath string) (fenced bool, bare int) {
	bare = -1
	inFence := false
	for i, l := range lines {
		t := strings.TrimSpace(l)
		switch {
		case strings.HasPrefix(t, hostfacts.SmithFenceBegin):
			inFence = true
			continue
		case strings.HasPrefix(t, hostfacts.SmithFenceEnd):
			inFence = false
			continue
		}
		if !isIncludeOf(t, tildePath, absPath) {
			continue
		}
		if inFence {
			return true, -1
		}
		if bare < 0 {
			bare = i
		}
	}
	return false, bare
}

// isIncludeOf matches `Include <path>` with either spelling, ignoring the
// ssh_config convention of optional `=` and extra whitespace.
func isIncludeOf(line, tildePath, absPath string) bool {
	fields := strings.Fields(strings.ReplaceAll(line, "=", " "))
	if len(fields) < 2 || !strings.EqualFold(fields[0], "Include") {
		return false
	}
	for _, f := range fields[1:] {
		if f == tildePath || f == absPath {
			return true
		}
	}
	return false
}

// ZshCompletionLine loads the zsh completion of smith from the operator's
// .zshrc when no completion script is installed where zsh looks by itself
// (ADR-0017, amendment of 22 October 2026). It renders the script from the
// smith on PATH, so it never goes stale, and it does nothing when smith is
// missing or compinit has not run: a new shell must never start with an
// error. The if form keeps the exit status 0 either way, which is what a
// prompt shows after the last line of .zshrc.
const ZshCompletionLine = "if (( $+commands[smith] && $+functions[compdef] )); then source <(smith completion zsh); fi"

// zshCompletionCall is what marks a .zshrc as already loading the zsh
// completion of smith, fenced or written by the operator.
const zshCompletionCall = "smith completion zsh"

// HasZshCompletion reports whether a .zshrc already loads the zsh completion
// of smith, inside the fence or on a line of the operator's own. A comment
// that mentions the call loads nothing and does not count.
func HasZshCompletion(content string) bool {
	for _, l := range strings.Split(content, "\n") {
		if t := strings.TrimSpace(l); !strings.HasPrefix(t, "#") && strings.Contains(t, zshCompletionCall) {
			return true
		}
	}
	return false
}

// AppendZshCompletion returns content with the fenced ZshCompletionLine at
// the end, after the compinit the file runs earlier, separated from the
// operator's content by one blank line. Content that already loads the
// completion is returned unchanged with false. A last line without its
// newline gets one, which RemoveZshCompletion keeps: the only byte a round
// trip can change.
func AppendZshCompletion(content string) (string, bool) {
	if HasZshCompletion(content) {
		return content, false
	}
	if content != "" && !strings.HasSuffix(content, "\n") {
		content += "\n"
	}
	if strings.TrimSpace(content) != "" {
		content += "\n"
	}
	return content + Fenced(ZshCompletionLine), true
}

// RemoveZshCompletion strips the fenced block that carries the completion
// line, and the blank line AppendZshCompletion put before it, and reports
// whether it did. A line the operator wrote outside the fence is theirs.
func RemoveZshCompletion(content string) (string, bool) {
	lines := strings.SplitAfter(content, "\n")
	begin := -1
	for i, l := range lines {
		t := strings.TrimSpace(l)
		switch {
		case strings.HasPrefix(t, hostfacts.SmithFenceBegin):
			begin = i
		case strings.HasPrefix(t, hostfacts.SmithFenceEnd) && begin >= 0:
			if !strings.Contains(strings.Join(lines[begin:i], ""), zshCompletionCall) {
				begin = -1
				continue
			}
			// The separator AppendZshCompletion adds is exactly one empty
			// line after non-blank content, and only at the end of the file.
			end := i + 1
			if begin > 0 && lines[begin-1] == "\n" && strings.TrimSpace(strings.Join(lines[:begin-1], "")) != "" && strings.TrimSpace(strings.Join(lines[end:], "")) == "" {
				begin--
			}
			out := append(append([]string{}, lines[:begin]...), lines[end:]...)
			return strings.Join(out, ""), true
		}
	}
	return content, false
}
