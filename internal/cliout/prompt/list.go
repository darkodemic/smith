package prompt

import (
	"strconv"
	"strings"

	"github.com/darkodemic/smith/internal/cliout/ui"
	"github.com/darkodemic/smith/internal/redact"
)

// Option is one choice of Choose and ChooseMany.
type Option struct {
	// Label is the choice itself, as the operator would type it as a flag
	// value; it is sanitized before it reaches the terminal.
	Label string
	// Detail is a short description shown dim after the label.
	Detail string
	// Disabled gives the reason the option cannot be chosen; the option is
	// shown dim with the reason and the cursor skips it.
	Disabled string
	// Selected preselects the option in ChooseMany.
	Selected bool
}

// listState is the pure state of a list prompt: the options, the filter,
// the cursor and the window. It knows nothing about the terminal, so it is
// tested with keys and rendered to lines.
type listState struct {
	question string
	multi    bool
	opts     []Option
	selected []bool
	filter   string
	// visible holds the indexes of the options the filter keeps.
	visible []int
	// cursor indexes visible; -1 when nothing can be chosen.
	cursor int
	// offset is the first visible row shown; rows is the window height.
	offset, rows int
}

func newListState(question string, opts []Option, def int, multi bool) *listState {
	s := &listState{question: question, multi: multi, opts: opts, selected: make([]bool, len(opts)), rows: 10}
	for i, o := range opts {
		s.selected[i] = multi && o.Selected && o.Disabled == ""
	}
	s.applyFilter()
	if def >= 0 && def < len(opts) && opts[def].Disabled == "" {
		for v, i := range s.visible {
			if i == def {
				s.cursor = v
			}
		}
	}
	return s
}

// applyFilter recomputes the visible options and keeps the cursor on an
// enabled option.
func (s *listState) applyFilter() {
	current := -1
	if s.cursor >= 0 && s.cursor < len(s.visible) {
		current = s.visible[s.cursor]
	}
	s.visible = s.visible[:0]
	needle := strings.ToLower(s.filter)
	for i, o := range s.opts {
		if needle == "" || strings.Contains(strings.ToLower(o.Label+" "+o.Detail), needle) {
			s.visible = append(s.visible, i)
		}
	}
	s.cursor = -1
	for v, i := range s.visible {
		if i == current && s.opts[i].Disabled == "" {
			s.cursor = v
		}
	}
	if s.cursor < 0 {
		for v, i := range s.visible {
			if s.opts[i].Disabled == "" {
				s.cursor = v
				break
			}
		}
	}
	s.scroll()
}

// move steps the cursor by delta visible rows, skipping disabled options.
func (s *listState) move(delta int) {
	if s.cursor < 0 || delta == 0 {
		return
	}
	step := 1
	if delta < 0 {
		step, delta = -1, -delta
	}
	pos := s.cursor
	for delta > 0 {
		next := pos + step
		for next >= 0 && next < len(s.visible) && s.opts[s.visible[next]].Disabled != "" {
			next += step
		}
		if next < 0 || next >= len(s.visible) {
			break
		}
		pos = next
		delta--
	}
	s.cursor = pos
	s.scroll()
}

// home and end jump to the first and last enabled option.
func (s *listState) home() { s.cursor = s.firstEnabled(0, 1); s.scroll() }
func (s *listState) end()  { s.cursor = s.firstEnabled(len(s.visible)-1, -1); s.scroll() }

func (s *listState) firstEnabled(from, step int) int {
	for v := from; v >= 0 && v < len(s.visible); v += step {
		if s.opts[s.visible[v]].Disabled == "" {
			return v
		}
	}
	return s.cursor
}

// scroll keeps the cursor inside the window.
func (s *listState) scroll() {
	if s.rows <= 0 {
		s.rows = 1
	}
	if s.cursor < 0 {
		s.offset = 0
		return
	}
	if s.cursor < s.offset {
		s.offset = s.cursor
	}
	if s.cursor >= s.offset+s.rows {
		s.offset = s.cursor - s.rows + 1
	}
	if s.offset > len(s.visible)-s.rows {
		s.offset = max(0, len(s.visible)-s.rows)
	}
}

// toggle flips the selection under the cursor (ChooseMany).
func (s *listState) toggle() {
	if !s.multi || s.cursor < 0 {
		return
	}
	i := s.visible[s.cursor]
	s.selected[i] = !s.selected[i]
}

// toggleAll selects every enabled visible option, or clears them when all
// are selected already.
func (s *listState) toggleAll() {
	if !s.multi {
		return
	}
	all := true
	for _, i := range s.visible {
		if s.opts[i].Disabled == "" && !s.selected[i] {
			all = false
		}
	}
	for _, i := range s.visible {
		if s.opts[i].Disabled == "" {
			s.selected[i] = !all
		}
	}
}

// typeRune appends to the filter; backspace removes the last rune.
func (s *listState) typeRune(r rune) {
	s.filter += string(r)
	s.applyFilter()
}

func (s *listState) backspace() {
	if s.filter == "" {
		return
	}
	rs := []rune(s.filter)
	s.filter = string(rs[:len(rs)-1])
	s.applyFilter()
}

// chosen returns the option under the cursor, or -1.
func (s *listState) chosen() int {
	if s.cursor < 0 {
		return -1
	}
	return s.visible[s.cursor]
}

// selection returns the selected option indexes in order.
func (s *listState) selection() []int {
	var out []int
	for i, on := range s.selected {
		if on {
			out = append(out, i)
		}
	}
	return out
}

// hint is the key help shown after the question.
func (s *listState) hint(st ui.Style) string {
	sep := " " + st.Bullet() + " "
	arrows := "↑↓ move"
	if !st.Unicode {
		arrows = "up/down move"
	}
	if s.multi {
		return strings.Join([]string{arrows, "type to filter", "space select", "ctrl-a all", "enter confirm", "esc cancel"}, sep)
	}
	return strings.Join([]string{arrows, "type to filter", "enter choose", "esc cancel"}, sep)
}

// render draws the prompt as lines without line endings, each at most
// width columns (zero means unlimited). Labels are padded so that details
// align; every string is sanitized first.
func (s *listState) render(st ui.Style, width int) []string {
	cut := func(text string, w int) string {
		if width <= 0 {
			return text
		}
		return st.Truncate(text, w)
	}
	head := st.Question() + " " + st.Bold(redact.Line(s.question))
	if s.filter != "" {
		head += "  " + st.Cyan(redact.Line(s.filter))
	}
	if hint := s.hint(st); width <= 0 || ui.Width(head)+2+ui.Width(hint) <= width {
		head += "  " + st.Dim(hint)
	}
	lines := []string{head}
	if len(s.visible) == 0 {
		lines = append(lines, "    "+st.Dim("(nothing matches)"))
		return lines
	}
	labelWidth := 0
	for _, i := range s.visible {
		labelWidth = max(labelWidth, ui.Width(redact.Line(s.opts[i].Label)))
	}
	if width > 0 {
		labelWidth = min(labelWidth, max(8, width/2))
	}
	prefixWidth := 4
	if s.multi {
		prefixWidth += 4
	}
	last := min(len(s.visible), s.offset+s.rows)
	if s.offset > 0 {
		lines = append(lines, "    "+st.Dim(strconv.Itoa(s.offset)+" more above"))
	}
	for v := s.offset; v < last; v++ {
		o := s.opts[s.visible[v]]
		prefix := "  "
		if v == s.cursor {
			prefix += st.Cursor() + " "
		} else {
			prefix += "  "
		}
		if s.multi {
			prefix += st.Check(s.selected[s.visible[v]]) + " "
		}
		label := cut(redact.Line(o.Label), labelWidth)
		rest := width - prefixWidth - labelWidth - 2
		var tail string
		switch {
		case o.Disabled != "":
			tail = cut(redact.Line(o.Disabled), rest)
		case o.Detail != "":
			tail = cut(redact.Line(o.Detail), rest)
		}
		var line string
		switch {
		case o.Disabled != "":
			line = prefix + st.Dim(ui.Pad(label, labelWidth)+"  "+tail)
		case tail != "":
			line = prefix + ui.Pad(label, labelWidth) + "  " + st.Dim(tail)
		default:
			line = prefix + label
		}
		lines = append(lines, strings.TrimRight(line, " "))
	}
	if last < len(s.visible) {
		lines = append(lines, "    "+st.Dim(strconv.Itoa(len(s.visible)-last)+" more below"))
	}
	return lines
}

// answerLine is what stays on the terminal once the prompt is over.
func (s *listState) answerLine(st ui.Style, answer string) string {
	return st.Question() + " " + st.Bold(redact.Line(s.question)) + "  " + st.Dim(redact.Line(answer))
}

// labels joins the labels of the given options for the answer line.
func (s *listState) labels(idx []int) string {
	if len(idx) == 0 {
		return "nothing selected"
	}
	parts := make([]string, len(idx))
	for n, i := range idx {
		parts[n] = s.opts[i].Label
	}
	return strings.Join(parts, ", ")
}
