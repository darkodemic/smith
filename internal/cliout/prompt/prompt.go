// Package prompt asks the operator questions on the terminal (ADR-0030):
// yes/no, a line of text, one choice of a list and several choices of a
// list. Every question goes through the UI on stderr (ADR-0020), so it is
// marked with "?", separated from the output before it, and never drawn
// over by the animated progress line.
//
// On a terminal the list prompts take the keyboard over: arrows move a
// cursor, typing filters, Enter chooses, Esc cancels. Without raw mode
// (stdin is no terminal, TERM is dumb, or the terminal refuses) the same
// prompts fall back to a numbered list and a typed number, which is also
// how tests drive them.
package prompt

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"

	"golang.org/x/term"

	"github.com/darkodemic/smith/internal/cliout/ui"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/redact"
)

// ErrCancelled is returned when the operator ends a prompt with Esc or
// Ctrl-C. The command stops without changing anything.
var ErrCancelled = errors.New("cancelled")

// Options configure a Prompter; the zero value uses the real terminal.
type Options struct {
	// Keys replaces the key decoder over stdin (tests).
	Keys KeyReader
	// ForceRaw runs the list prompts in key mode although stdin is no
	// terminal; it needs Keys (tests).
	ForceRaw bool
	// MakeRaw, Size and Exit replace the terminal primitives (tests).
	MakeRaw func(fd int) (func() error, error)
	Size    func(fd int) (int, int, error)
	Exit    func(code int)
	// Getenv reads TERM; nil means os.Getenv.
	Getenv func(string) string
}

// Prompter asks the questions of one CLI invocation. Every answer is read
// through one buffered reader, so an answer typed ahead is never swallowed
// by a reader that is thrown away.
type Prompter struct {
	ui   *ui.UI
	in   *bufio.Reader
	file *os.File // stdin when it is a terminal
	fd   int
	keys KeyReader
	raw  bool
	term termHooks
	env  func(string) string
}

// New builds the prompter of an invocation over the UI and stdin.
func New(u *ui.UI, stdin io.Reader, o Options) *Prompter {
	p := &Prompter{ui: u, in: bufio.NewReader(stdin), fd: -1, keys: o.Keys, term: defaultTermHooks(), env: o.Getenv}
	if p.env == nil {
		p.env = os.Getenv
	}
	if o.MakeRaw != nil {
		p.term.makeRaw = o.MakeRaw
	}
	if o.Size != nil {
		p.term.size = o.Size
	}
	if o.Exit != nil {
		p.term.exit = o.Exit
	}
	if f, ok := stdin.(*os.File); ok && term.IsTerminal(int(f.Fd())) {
		p.file, p.fd = f, int(f.Fd())
	}
	p.raw = o.ForceRaw || (p.fd >= 0 && u.StderrTerminal() && p.env("TERM") != "dumb")
	return p
}

// ReadLine reads one answer, trimmed. It fails when stdin ends first; the
// caller says what the missing answer was for.
func (p *Prompter) ReadLine() (string, error) {
	line, err := p.in.ReadString('\n')
	if err != nil && (!errors.Is(err, io.EOF) || line == "") {
		return "", noAnswer(err)
	}
	return strings.TrimSpace(line), nil
}

func noAnswer(err error) error {
	if err == nil {
		err = io.EOF
	}
	return ops.Wrap(ops.CategoryInvalidInput, err, "no answer on stdin").
		WithRemediation("run the command on a terminal, or pass the answer as a flag (see --help)")
}

// Confirm asks a yes/no question; an empty answer is the default.
func (p *Prompter) Confirm(question string, def bool) (bool, error) {
	hint := "y/N"
	if def {
		hint = "Y/n"
	}
	for {
		p.ui.Question(question, hint)
		line, err := p.ReadLine()
		p.ui.Answered()
		if err != nil {
			return false, err
		}
		switch strings.ToLower(line) {
		case "":
			return def, nil
		case "y", "yes":
			return true, nil
		case "n", "no":
			return false, nil
		}
		p.ui.Note("please answer yes or no")
	}
}

// Input asks for a line of text; an empty answer is the default.
func (p *Prompter) Input(question, def string) (string, error) {
	p.ui.Question(question, def)
	line, err := p.ReadLine()
	p.ui.Answered()
	if err != nil {
		return "", err
	}
	if line == "" {
		return def, nil
	}
	return line, nil
}

// Select offers plain labels and returns the chosen index; def is the
// index an empty answer picks, or -1. It is the form internal/setup asks
// through; Choose is the richer one.
func (p *Prompter) Select(question string, options []string, def int) (int, error) {
	opts := make([]Option, len(options))
	for i, o := range options {
		opts[i] = Option{Label: o}
	}
	return p.Choose(question, opts, def)
}

// Choose offers options and returns the index of the chosen one. def is
// the option the cursor starts on (key mode) or an empty answer picks
// (line mode); -1 means none.
func (p *Prompter) Choose(question string, opts []Option, def int) (int, error) {
	if len(opts) == 0 {
		return -1, ops.New(ops.CategoryInternal, "nothing to choose from: "+question)
	}
	s := newListState(question, opts, def, false)
	if p.raw {
		if done, idx, err := p.runList(s); done {
			return idx, err
		}
	}
	return p.chooseByNumber(s, def)
}

// ChooseMany offers options and returns the indexes of the selected ones,
// in option order. Options with Selected set start selected.
func (p *Prompter) ChooseMany(question string, opts []Option) ([]int, error) {
	if len(opts) == 0 {
		return nil, ops.New(ops.CategoryInternal, "nothing to choose from: "+question)
	}
	s := newListState(question, opts, -1, true)
	if p.raw {
		if done, _, err := p.runList(s); done {
			if err != nil {
				return nil, err
			}
			return s.selection(), nil
		}
	}
	return p.chooseManyByNumber(s)
}

// runList drives a list prompt in key mode. done is false when raw mode
// could not be entered, so the caller falls back to the numbered list.
func (p *Prompter) runList(s *listState) (done bool, idx int, err error) {
	keys := p.keys
	if keys == nil {
		if p.file == nil {
			return false, -1, nil
		}
		var pending []byte
		if n := p.in.Buffered(); n > 0 {
			pending, _ = p.in.Peek(n)
			pending = append([]byte(nil), pending...)
			_, _ = p.in.Discard(n)
		}
		keys = newDecoder(p.file, pending)
	}
	restore := func() {}
	if p.fd >= 0 {
		r, rerr := p.term.makeRaw(p.fd)
		if rerr != nil {
			return false, -1, nil
		}
		restore = func() { _ = r() }
	}
	st := p.ui.ErrStyle()
	out := p.ui.Stderr()
	stop := p.watchSignals(func() { restore(); _, _ = io.WriteString(out, "\x1b[?25h\r\n") })
	defer stop()
	defer restore()

	// The question line goes through the UI, which separates it from the
	// output before it and parks the animated line; the rest of the block
	// is drawn by hand and redrawn in place on every key.
	p.ui.Question(s.question, "")
	_, _ = io.WriteString(out, "\x1b[?25l")
	drawn := 0
	redraw := func() {
		width, height, _ := p.term.size(p.fd)
		if height > 0 {
			s.rows = max(1, height-4)
		}
		s.scroll()
		if width > 0 {
			width--
		}
		lines := s.render(st, width)
		var b strings.Builder
		b.WriteString("\r")
		if drawn > 1 {
			b.WriteString("\x1b[" + strconv.Itoa(drawn-1) + "A")
		}
		b.WriteString("\x1b[J")
		b.WriteString(strings.Join(lines, "\r\n"))
		_, _ = io.WriteString(out, b.String())
		drawn = len(lines)
	}
	finish := func(answer string) {
		var b strings.Builder
		b.WriteString("\r")
		if drawn > 1 {
			b.WriteString("\x1b[" + strconv.Itoa(drawn-1) + "A")
		}
		b.WriteString("\x1b[J")
		b.WriteString(s.answerLine(st, answer))
		b.WriteString("\x1b[?25h\n")
		_, _ = io.WriteString(out, b.String())
		restore()
		p.ui.Answered()
	}
	redraw()
	for {
		k, kerr := keys.ReadKey()
		if kerr != nil {
			finish("cancelled")
			return true, -1, noAnswer(kerr)
		}
		switch k.Kind {
		case KeyEsc, KeyCtrlC:
			finish("cancelled")
			return true, -1, ErrCancelled
		case KeyEnter:
			if s.multi {
				sel := s.selection()
				finish(s.labels(sel))
				return true, -1, nil
			}
			if i := s.chosen(); i >= 0 {
				finish(s.opts[i].Label)
				return true, i, nil
			}
		case KeyUp:
			s.move(-1)
		case KeyDown:
			s.move(1)
		case KeyPageUp:
			s.move(-s.rows)
		case KeyPageDown:
			s.move(s.rows)
		case KeyHome:
			s.home()
		case KeyEnd:
			s.end()
		case KeySpace:
			s.toggle()
		case KeyCtrlA:
			s.toggleAll()
		case KeyBackspace:
			s.backspace()
		case KeyRune:
			s.typeRune(k.Rune)
		}
		redraw()
	}
}

// chooseByNumber is the numbered fallback of Choose.
func (p *Prompter) chooseByNumber(s *listState, def int) (int, error) {
	for {
		p.ui.Question(s.question, "")
		p.writeNumbered(s, def)
		hint := ""
		if def >= 0 && s.opts[def].Disabled == "" {
			hint = strconv.Itoa(def + 1)
		}
		p.writeChoicePrompt("choice", hint)
		line, err := p.ReadLine()
		p.ui.Answered()
		if err != nil {
			return -1, err
		}
		if line == "" && hint != "" {
			return def, nil
		}
		n, err := strconv.Atoi(line)
		if err != nil || n < 1 || n > len(s.opts) {
			p.ui.Note(fmt.Sprintf("enter a number between 1 and %d", len(s.opts)))
			continue
		}
		if reason := s.opts[n-1].Disabled; reason != "" {
			p.ui.Note(fmt.Sprintf("%d cannot be chosen: %s", n, redact.Line(reason)))
			continue
		}
		return n - 1, nil
	}
}

// chooseManyByNumber is the numbered fallback of ChooseMany: numbers
// separated by spaces or commas, "all", "none", or Enter for the
// preselected options.
func (p *Prompter) chooseManyByNumber(s *listState) ([]int, error) {
	for {
		p.ui.Question(s.question, "")
		p.writeNumbered(s, -1)
		var pre []string
		for _, i := range s.selection() {
			pre = append(pre, strconv.Itoa(i+1))
		}
		p.writeChoicePrompt("choices (numbers, all, none)", strings.Join(pre, " "))
		line, err := p.ReadLine()
		p.ui.Answered()
		if err != nil {
			return nil, err
		}
		switch strings.ToLower(line) {
		case "":
			return s.selection(), nil
		case "all":
			for i, o := range s.opts {
				s.selected[i] = o.Disabled == ""
			}
			return s.selection(), nil
		case "none":
			return nil, nil
		}
		var picked []int
		ok := true
		for _, f := range strings.FieldsFunc(line, func(r rune) bool { return r == ' ' || r == ',' }) {
			n, err := strconv.Atoi(f)
			if err != nil || n < 1 || n > len(s.opts) {
				p.ui.Note(fmt.Sprintf("enter numbers between 1 and %d", len(s.opts)))
				ok = false
				break
			}
			if reason := s.opts[n-1].Disabled; reason != "" {
				p.ui.Note(fmt.Sprintf("%d cannot be chosen: %s", n, redact.Line(reason)))
				ok = false
				break
			}
			picked = append(picked, n-1)
		}
		if !ok {
			continue
		}
		for i := range s.selected {
			s.selected[i] = false
		}
		for _, i := range picked {
			s.selected[i] = true
		}
		return s.selection(), nil
	}
}

// writeNumbered lists the options with numbers below the question line.
func (p *Prompter) writeNumbered(s *listState, def int) {
	st := p.ui.ErrStyle()
	labelWidth := 0
	for _, o := range s.opts {
		labelWidth = max(labelWidth, ui.Width(redact.Line(o.Label)))
	}
	var b strings.Builder
	b.WriteString("\n")
	for i, o := range s.opts {
		line := fmt.Sprintf("    %d) ", i+1)
		if s.multi {
			line += st.Check(s.selected[i]) + " "
		}
		label := ui.Pad(redact.Line(o.Label), labelWidth)
		switch {
		case o.Disabled != "":
			line += st.Dim(label + "  " + redact.Line(o.Disabled))
		case o.Detail != "":
			line += label + "  " + st.Dim(redact.Line(o.Detail))
		default:
			line += redact.Line(o.Label)
		}
		if i == def && o.Disabled == "" {
			line = st.Bold(strings.TrimRight(line, " ")) + st.Dim("  (default)")
		}
		b.WriteString(strings.TrimRight(line, " ") + "\n")
	}
	_, _ = io.WriteString(p.ui.Stderr(), b.String())
}

// writeChoicePrompt writes the "choice [hint]: " line the number is typed on.
func (p *Prompter) writeChoicePrompt(word, hint string) {
	st := p.ui.ErrStyle()
	line := "  " + st.Bold(word)
	if hint != "" {
		line += " " + st.Dim("["+hint+"]")
	}
	_, _ = io.WriteString(p.ui.Stderr(), line+": ")
}
