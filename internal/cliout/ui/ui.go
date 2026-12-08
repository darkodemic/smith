// Package ui renders the human side of the smith CLI (ADR-0020): a header,
// one line per step with a status symbol, details under it, notes that
// change the outcome, questions, a closing block of next commands, and
// errors with their fix. Colors and symbols appear only where they help:
// SGR colors on terminals (or when forced), Unicode symbols when the locale
// is UTF-8, and an animated line with elapsed time only on a terminal.
// Pipes and logs get the same text without color and without animation.
//
// Every untrusted string is passed through terminal sanitization before it
// is printed. JSON output never goes through this package.
package ui

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"time"

	"golang.org/x/term"

	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/redact"
)

// ColorMode is the value of --color.
type ColorMode string

// The accepted --color values.
const (
	ColorAuto   ColorMode = "auto"
	ColorAlways ColorMode = "always"
	ColorNever  ColorMode = "never"
)

// ParseColorMode validates a --color value.
func ParseColorMode(s string) (ColorMode, error) {
	switch m := ColorMode(strings.ToLower(strings.TrimSpace(s))); m {
	case ColorAuto, ColorAlways, ColorNever:
		return m, nil
	case "":
		return ColorAuto, nil
	}
	return "", ops.Newf(ops.CategoryInvalidInput, "--color must be auto, always or never, not %q", s)
}

// Options configure a UI. The function fields exist for tests; nil means
// the real environment.
type Options struct {
	Color   ColorMode
	Verbose bool
	Quiet   bool
	// InputEchoed says the terminal shows what the operator types, Enter
	// included; answers piped in are not echoed, so the UI ends the prompt
	// line itself.
	InputEchoed bool
	// Getenv reads the environment (NO_COLOR, CLICOLOR_FORCE, TERM and the
	// locale variables).
	Getenv func(string) string
	// IsTerminal reports whether a writer is a terminal.
	IsTerminal func(io.Writer) bool
	// TermWidth returns the column count of a terminal writer.
	TermWidth func(io.Writer) int
	// Now is the clock of elapsed times and the spinner.
	Now func() time.Time
	// Tick is the spinner refresh interval; zero means 100ms, and a
	// negative value disables the background refresh (tests draw by hand).
	Tick time.Duration
	// Events, when set, replaces rendering: every element is written to
	// it as one JSON line for the smith that started this one to render
	// (see events.go). Quiet and Verbose are then the parent's to apply.
	Events io.Writer
}

// UI writes for one CLI invocation. Results go to the stdout writer, while
// steps, notes, questions and errors go to stderr. Both writers returned by
// Stdout and Stderr coordinate with the animated line, so any write, also
// from code that does not use the elements, first clears that line and
// redraws it afterwards.
type UI struct {
	mu sync.Mutex

	out, err *stream
	outStyle Style
	errStyle Style

	verbose, quiet bool
	inputEchoed    bool
	// live means stderr may carry the animated line.
	live bool
	// width is the terminal width of stderr, zero when it is no terminal;
	// termWidth measures a terminal writer (stdout tables ask at draw time).
	width     int
	termWidth func(io.Writer) int
	now       func() time.Time
	tick      time.Duration

	// events is where elements go as events instead of being rendered;
	// nil means rendering.
	events io.Writer
	// task is the step whose line is animated, if any.
	task *Task
	// drawn says the animated line is on screen right now.
	drawn bool
	// lineOpen says the cursor is not at the start of a line on the
	// terminal: a prompt waits for its answer. Nothing is drawn then.
	lineOpen       bool
	lineOpenBefore bool
	// printed and blank track the stderr layout so that sections are
	// separated by exactly one empty line.
	printed, blank bool
	stopTick       chan struct{}
	frame          int
}

// stream is one wrapped output writer.
type stream struct {
	ui  *UI
	w   io.Writer
	tty bool
	// isErr marks stderr, whose layout the UI tracks.
	isErr bool
	// part is the unfinished line of text written past the UI while
	// elements go out as events.
	part []byte
}

// New builds the UI for one invocation.
func New(stdout, stderr io.Writer, o Options) *UI {
	getenv := o.Getenv
	if getenv == nil {
		getenv = os.Getenv
	}
	isTerm := o.IsTerminal
	if isTerm == nil {
		isTerm = IsTerminal
	}
	termWidth := o.TermWidth
	if termWidth == nil {
		termWidth = TerminalWidth
	}
	now := o.Now
	if now == nil {
		now = time.Now
	}
	tick := o.Tick
	if tick == 0 {
		tick = 100 * time.Millisecond
	}
	u := &UI{verbose: o.Verbose, quiet: o.Quiet, inputEchoed: o.InputEchoed, now: now, tick: tick, termWidth: termWidth}
	outTTY, errTTY := isTerm(stdout), isTerm(stderr)
	u.out = &stream{ui: u, w: stdout, tty: outTTY}
	u.err = &stream{ui: u, w: stderr, tty: errTTY, isErr: true}
	unicode := utf8Locale(getenv)
	u.outStyle = Style{Color: useColor(o.Color, outTTY, getenv), Unicode: unicode}
	u.errStyle = Style{Color: useColor(o.Color, errTTY, getenv), Unicode: unicode}
	dumb := getenv("TERM") == "dumb"
	u.live = errTTY && !dumb && !o.Quiet
	if errTTY {
		u.width = termWidth(stderr)
	}
	if o.Events != nil {
		u.events = o.Events
		u.live = false
	}
	return u
}

// IsTerminalReader reports whether r is a file descriptor attached to a
// terminal, which echoes what is typed.
func IsTerminalReader(r io.Reader) bool {
	f, ok := r.(interface{ Fd() uintptr })
	return ok && term.IsTerminal(int(f.Fd()))
}

// IsTerminal reports whether w is a file descriptor attached to a terminal.
func IsTerminal(w io.Writer) bool {
	f, ok := w.(interface{ Fd() uintptr })
	return ok && term.IsTerminal(int(f.Fd()))
}

// TerminalWidth returns the columns of a terminal writer, or zero.
func TerminalWidth(w io.Writer) int {
	f, ok := w.(interface{ Fd() uintptr })
	if !ok {
		return 0
	}
	cols, _, err := term.GetSize(int(f.Fd()))
	if err != nil {
		return 0
	}
	return cols
}

// useColor applies --color, NO_COLOR (no-color.org), CLICOLOR_FORCE and
// TERM=dumb, in that order of precedence.
func useColor(mode ColorMode, tty bool, getenv func(string) string) bool {
	switch mode {
	case ColorAlways:
		return true
	case ColorNever:
		return false
	}
	if getenv("NO_COLOR") != "" {
		return false
	}
	if f := getenv("CLICOLOR_FORCE"); f != "" && f != "0" {
		return true
	}
	if getenv("TERM") == "dumb" {
		return false
	}
	return tty
}

// utf8Locale reports whether the effective locale (LC_ALL, then LC_CTYPE,
// then LANG) uses UTF-8.
func utf8Locale(getenv func(string) string) bool {
	for _, k := range []string{"LC_ALL", "LC_CTYPE", "LANG"} {
		if v := getenv(k); v != "" {
			v = strings.ToLower(v)
			return strings.Contains(v, "utf-8") || strings.Contains(v, "utf8")
		}
	}
	return false
}

// Stdout is the writer for results.
func (u *UI) Stdout() io.Writer { return u.out }

// Stderr is the writer for everything around the results.
func (u *UI) Stderr() io.Writer { return u.err }

// OutStyle is the style of the stdout stream, for results that use color.
func (u *UI) OutStyle() Style { return u.outStyle }

// ErrStyle is the style of the stderr stream.
func (u *UI) ErrStyle() Style { return u.errStyle }

// Verbose reports -v.
func (u *UI) Verbose() bool { return u.verbose }

// Quiet reports -q.
func (u *UI) Quiet() bool { return u.quiet }

// Interactive reports whether stderr shows the animated line.
func (u *UI) Interactive() bool { return u.live }

// StderrTerminal reports whether stderr is a terminal, whatever -q and
// --json say; prompts that take the keyboard over need it (ADR-0030 D2).
func (u *UI) StderrTerminal() bool { return u.err.tty }

// StdoutTerminal reports whether stdout is a terminal: tables get their
// frame and times their relative form there (ADR-0030 D6).
func (u *UI) StdoutTerminal() bool { return u.out.tty }

// outWidth is the terminal width of stdout, zero when it is no terminal.
func (u *UI) outWidth() int {
	if !u.out.tty {
		return 0
	}
	return u.termWidth(u.out.w)
}

// Write implements io.Writer for a stream: the animated line is cleared
// before the bytes go out and redrawn after them.
func (s *stream) Write(p []byte) (int, error) {
	u := s.ui
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.writeLocked(s, p)
}

func (u *UI) writeLocked(s *stream, p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if u.events != nil {
		return u.forwardLocked(s, p)
	}
	if s.tty {
		u.clearLocked()
	}
	u.lineOpenBefore = u.lineOpen
	n, err := s.w.Write(p)
	if s.tty {
		u.lineOpen = p[len(p)-1] != '\n'
	}
	if s.isErr || (s.tty && u.err.tty) {
		// The layout is tracked for what the operator sees: stderr, and
		// stdout too when both share the terminal.
		u.printed = true
		u.blank = (len(p) == 1 && p[0] == '\n' && !u.lineOpenBefore) || strings.HasSuffix(string(p), "\n\n")
	}
	if s.tty {
		u.drawLocked()
	}
	return n, err
}

func (u *UI) printErrLocked(lines ...string) {
	if len(lines) == 0 {
		return
	}
	_, _ = u.writeLocked(u.err, []byte(strings.Join(lines, "\n")+"\n"))
}

// gapLocked separates a new section from what stderr already shows by one
// empty line; the first output of the invocation needs none.
func (u *UI) gapLocked() {
	if u.printed && !u.blank {
		_, _ = u.writeLocked(u.err, []byte("\n"))
	}
}

// Gap separates the next section by one empty line.
func (u *UI) Gap() {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.events != nil {
		u.emitLocked(Event{Kind: eventGap})
		return
	}
	u.gapLocked()
}

// clean sanitizes untrusted text for one line.
func clean(text string) string { return redact.Line(text) }

// textWidth is the width wrapping works with: the terminal's, capped so
// that lines stay readable, and none without a terminal.
func (u *UI) textWidth() int {
	if u.width <= 0 {
		return 0
	}
	return min(u.width, 100)
}

// asideColumn is where right-aligned times end.
func (u *UI) asideColumn() int {
	if u.width > 0 {
		return min(u.width, 72)
	}
	return 72
}

// indented wraps text under a prefix: the first line starts with prefix,
// the next ones with spaces of the same width.
func (u *UI) indented(prefix string, prefixWidth int, text string) []string {
	width := u.textWidth()
	if width > 0 {
		width -= prefixWidth
		if width < 20 {
			width = 20
		}
	}
	parts := wrap(text, width)
	lines := make([]string, len(parts))
	for i, p := range parts {
		if i == 0 {
			lines[i] = prefix + p
		} else {
			lines[i] = strings.Repeat(" ", prefixWidth) + p
		}
	}
	return lines
}

// withAside appends a dim right-aligned remark (an elapsed time) to the last
// line.
func (u *UI) withAside(lines []string, aside string) []string {
	if aside == "" || len(lines) == 0 {
		return lines
	}
	last := lines[len(lines)-1]
	gap := u.asideColumn() - Width(last) - Width(aside)
	if gap < 2 {
		gap = 2
	}
	lines[len(lines)-1] = last + strings.Repeat(" ", gap) + u.errStyle.Dim(aside)
	return lines
}

// Header names the command and the context it acts in, followed by an
// empty line: "smith up · project test-repo (binding ~/Projects/test-repo)".
func (u *UI) Header(command, context string) {
	if u.events != nil {
		u.emit(Event{Kind: eventHeader, Text: command, Context: context})
		return
	}
	if u.quiet {
		return
	}
	st := u.errStyle
	line := st.Bold(clean(command))
	if context != "" {
		line += " " + st.Dim(st.Bullet()) + " " + clean(context)
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	u.gapLocked()
	u.printErrLocked(line, "")
}

// Section opens one part of a longer command (a setup phase) with a bold
// title after an empty line: "Host · root step, through sudo".
func (u *UI) Section(title, context string) {
	if u.events != nil {
		u.emit(Event{Kind: eventSection, Text: title, Context: context})
		return
	}
	if u.quiet {
		return
	}
	st := u.errStyle
	line := st.Bold(clean(title))
	if context != "" {
		line += " " + st.Dim(st.Bullet()+" "+clean(context))
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	u.gapLocked()
	u.printErrLocked(line)
}

// Step prints one finished step: "  ✓ sandbox test-repo-2 created   8s".
// aside is an optional right-aligned remark such as an elapsed time.
func (u *UI) Step(s Status, text string, aside ...string) {
	if u.events != nil {
		u.emit(Event{Kind: eventStep, Status: s.String(), Text: text, Aside: first(aside)})
		return
	}
	if u.quiet && s != Warning && s != Failed {
		return
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	u.stepLocked(s, text, first(aside))
}

func (u *UI) stepLocked(s Status, text, aside string) {
	st := u.errStyle
	prefix := "  " + st.Symbol(s) + " "
	lines := u.indented(prefix, 3+st.symbolWidth(), clean(text))
	u.printErrLocked(u.withAside(lines, aside)...)
}

// Detail prints a dim line under the step before it.
func (u *UI) Detail(text string, aside ...string) {
	if u.events != nil {
		u.emit(Event{Kind: eventDetail, Text: text, Aside: first(aside)})
		return
	}
	if u.quiet {
		return
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	u.detailLocked(text, first(aside))
}

func (u *UI) detailLocked(text, aside string) {
	indent := 5 + u.errStyle.symbolWidth()
	lines := u.indented(strings.Repeat(" ", indent), indent, clean(text))
	for i, l := range lines {
		lines[i] = u.errStyle.Dim(l)
	}
	u.printErrLocked(u.withAside(lines, aside)...)
}

// Note prints something that changes the outcome without being an error:
// "  ! .env looks like a credential and stays local". Notes show with -q.
func (u *UI) Note(text string) {
	u.Step(Warning, text)
}

// Instruction tells the operator to do something outside smith, such as
// opening a URL, with the target on its own line in the command color so
// that it stands out and copies whole. Like a question it shows with -q.
//
//	→ open this URL and create the token
//	  https://github.com/settings/personal-access-tokens/new?...
func (u *UI) Instruction(text, target string) {
	if u.events != nil {
		u.emit(Event{Kind: eventInstruction, Text: text, Target: target})
		return
	}
	st := u.errStyle
	lines := u.indented("  "+st.Symbol(Pointer)+" ", 3+st.symbolWidth(), clean(text))
	if target != "" {
		lines = append(lines, strings.Repeat(" ", 3+st.symbolWidth())+st.Cmd(clean(target)))
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	u.gapLocked()
	u.printErrLocked(lines...)
}

// Info prints a neutral remark: "  · nothing to transfer".
func (u *UI) Info(text string) {
	u.Step(Skipped, text)
}

// Verbosef prints a detail only with -v.
func (u *UI) Verbosef(format string, args ...any) {
	if u.events != nil {
		u.emit(Event{Kind: eventDetail, Text: fmt.Sprintf(format, args...), Verbose: true})
		return
	}
	if !u.verbose {
		return
	}
	u.Detail(fmt.Sprintf(format, args...))
}

// nextAlignMax is the longest command the Next block aligns to.
const nextAlignMax = 40

// NextItem is one command of the closing block.
type NextItem struct {
	Command string `json:"command"`
	What    string `json:"what,omitempty"`
}

// Next closes a command with what the operator can do now:
//
//	Next
//	  smith attach 2      back to this sandbox later
func (u *UI) Next(items ...NextItem) {
	if len(items) == 0 {
		return
	}
	if u.events != nil {
		u.emit(Event{Kind: eventNext, Items: items})
		return
	}
	if u.quiet {
		return
	}
	st := u.errStyle
	// Descriptions line up after the commands, but a very long command (a
	// sudo line with a plan hash) does not push every description away:
	// it keeps its own description two spaces after it.
	width := 0
	for _, it := range items {
		if w := Width(clean(it.Command)); w <= nextAlignMax {
			width = max(width, w)
		}
	}
	lines := []string{st.Bold("Next")}
	for _, it := range items {
		cmd := clean(it.Command)
		line := "  " + st.Cmd(cmd)
		if it.What != "" {
			line += strings.Repeat(" ", max(width-Width(cmd), 0)+4) + st.Dim(clean(it.What))
		}
		lines = append(lines, line)
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	u.gapLocked()
	u.printErrLocked(lines...)
}

// Error prints a failure with its fix and operation:
//
//	✗ error  scratch-1 holds commits your local checkouts do not have
//	  fix    smith fetch scratch-1, then purge again
//	  op     2f6c1e0a
//
// The category shows with -v; an internal error says so in its first word.
func (u *UI) Error(err error) {
	e := ops.Coerce(err)
	if u.events != nil {
		u.mu.Lock()
		defer u.mu.Unlock()
		if u.task != nil {
			u.task.ended = true
			u.task = nil
		}
		u.emitLocked(Event{Kind: eventError, Error: &EventError{Category: string(e.Category), Code: e.Code,
			Message: e.Message, Remediation: e.Remediation, OperationID: e.OperationID, Cause: causeLine(causeOf(e))}})
		return
	}
	st := u.errStyle
	label := func(name string) string { return "  " + pad(name, 7) }
	// An internal error is a defect in smith, and reads as one; every other
	// category is the situation's, named only with -v.
	word := "error"
	if e.Category == ops.CategoryInternal {
		word = "internal error"
	}
	head := st.Symbol(Failed) + " " + st.Red(st.Bold(word)) + "  "
	headWidth := st.symbolWidth() + 1 + len(word) + 2
	lines := u.indented(head, headWidth, redact.Terminal(strings.TrimSpace(e.Message)))
	if cause := causeLine(causeOf(e)); cause != "" {
		lines = append(lines, u.indented(st.Dim(label("cause")), 9, cause)...)
	}
	if e.Remediation != "" {
		lines = append(lines, u.indented(st.Cyan(label("fix")), 9, clean(e.Remediation))...)
	}
	if e.OperationID != "" {
		lines = append(lines, st.Dim(label("op")+clean(e.OperationID)))
	}
	if u.verbose {
		kind := string(e.Category)
		if e.Code != "" {
			kind += " (" + e.Code + ")"
		}
		lines = append(lines, st.Dim(label("kind")+clean(kind)))
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	u.endTaskLocked(Failed, "")
	u.gapLocked()
	u.printErrLocked(lines...)
}

// causeOf is the text of the error a structured error wraps, such as what
// git printed: the message of a structured cause followed by its own cause,
// or a plain error's text. It is empty when it only repeats the message.
func causeOf(e *ops.Error) string {
	c := errors.Unwrap(e)
	if c == nil {
		return ""
	}
	text := c.Error()
	if ce, ok := c.(*ops.Error); ok {
		text = ce.Message
		if inner := causeOf(ce); inner != "" {
			text += ": " + inner
		}
	}
	text = strings.TrimSpace(text)
	if text == "" || strings.Contains(e.Message, text) {
		return ""
	}
	return text
}

// causeLine makes a cause fit the error block: the output of another
// program loses its hint lines and keeps its last three, on one line, with
// anything shaped like a credential masked.
func causeLine(text string) string {
	var kept []string
	for _, l := range strings.Split(redact.Secrets(text), "\n") {
		l = strings.TrimSpace(l)
		if l == "" || strings.HasPrefix(l, "hint:") {
			continue
		}
		kept = append(kept, l)
	}
	if len(kept) > 3 {
		kept = kept[len(kept)-3:]
	}
	return clean(strings.Join(kept, "; "))
}

// Question writes a prompt and leaves the cursor after it; the caller reads
// the answer and then calls Answered. hint is the choice, e.g. "Y/n".
//
//	? Run smith init here now? [Y/n]
func (u *UI) Question(text, hint string) {
	if u.events != nil {
		u.emit(Event{Kind: eventQuestion, Text: text, Hint: hint})
		return
	}
	st := u.errStyle
	line := st.Question() + " " + st.Bold(redact.Terminal(text))
	if hint != "" {
		line += " " + st.Dim("["+hint+"]")
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	u.gapLocked()
	_, _ = u.writeLocked(u.err, []byte(line+" "))
}

// Answered tells the UI that the operator's Enter has ended the prompt line.
func (u *UI) Answered() {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.events != nil {
		u.emitLocked(Event{Kind: eventAnswered})
		return
	}
	if !u.inputEchoed {
		_, _ = u.writeLocked(u.err, []byte("\n"))
	}
	u.lineOpen = false
	u.blank = false
	u.drawLocked()
}

// Stop ends the animation and clears the animated line; a running step is
// left without its final line. Call it before another program takes the
// terminal over and when the command ends.
func (u *UI) Stop() {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.events != nil {
		if u.task != nil {
			u.task.ended = true
			u.task = nil
		}
		u.emitLocked(Event{Kind: eventStop})
		return
	}
	u.clearLocked()
	u.task = nil
	u.stopTickerLocked()
}

// Child prints one line of a child process under the step it belongs to:
// dim, behind a gutter (ADR-0020 section 7). Leading spaces are kept, so
// that indented output such as a list stays readable. It shows with -q
// too; the caller decides what a quiet run holds back.
//
//	│ #1 [internal] load build definition
func (u *UI) Child(text string) {
	if u.events != nil {
		u.emit(Event{Kind: eventChild, Text: text})
		return
	}
	st := u.errStyle
	line := "    " + st.Gutter()
	if text = strings.TrimRight(redact.Terminal(strings.ReplaceAll(text, "\n", " ")), " \t"); text != "" {
		line += " " + st.Dim(text)
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	u.printErrLocked(line)
}

func first(s []string) string {
	if len(s) > 0 {
		return s[0]
	}
	return ""
}

// Elapsed formats a duration the way step lines show it: nothing under a
// second, then 8s, 1m05s, 1h02m.
func Elapsed(d time.Duration) string {
	switch {
	case d < time.Second:
		return ""
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d/time.Second))
	case d < time.Hour:
		return fmt.Sprintf("%dm%02ds", int(d/time.Minute), int(d%time.Minute/time.Second))
	}
	return fmt.Sprintf("%dh%02dm", int(d/time.Hour), int(d%time.Hour/time.Minute))
}

// Bytes formats a size in binary units: 512 B, 3.1 KiB, 2.0 GiB.
func Bytes(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit && exp < 4; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGTP"[exp])
}
