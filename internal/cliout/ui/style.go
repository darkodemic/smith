package ui

import (
	"strings"
	"unicode/utf8"
)

// SGR sequences of the palette (ADR-0020 D2). Only the 16 basic colors are
// used, so the operator's terminal theme decides the actual shades, and no
// background colors.
const (
	sgrReset  = "\x1b[0m"
	sgrBold   = "\x1b[1m"
	sgrDim    = "\x1b[2m"
	sgrRed    = "\x1b[31m"
	sgrGreen  = "\x1b[32m"
	sgrYellow = "\x1b[33m"
	sgrCyan   = "\x1b[36m"
)

// Status is the outcome a step line shows.
type Status int

const (
	// OK is a finished step.
	OK Status = iota
	// Failed is a step that did not succeed.
	Failed
	// Warning is a step or note that changes the outcome without failing.
	Warning
	// Skipped is a step that did not apply, or a neutral remark.
	Skipped
	// Pointer leads to something the operator does next.
	Pointer
)

// Style renders symbols and colors for one output stream. The zero value
// is plain ASCII without color, which is what pipes and logs get.
type Style struct {
	Color   bool
	Unicode bool
}

func (s Style) paint(sgr, text string) string {
	if !s.Color || text == "" {
		return text
	}
	return sgr + text + sgrReset
}

// Bold is for questions and section titles.
func (s Style) Bold(text string) string { return s.paint(sgrBold, text) }

// Dim is for identifiers, details and times.
func (s Style) Dim(text string) string { return s.paint(sgrDim, text) }

// Green marks success.
func (s Style) Green(text string) string { return s.paint(sgrGreen, text) }

// Red marks failure.
func (s Style) Red(text string) string { return s.paint(sgrRed, text) }

// Yellow marks warnings.
func (s Style) Yellow(text string) string { return s.paint(sgrYellow, text) }

// Cyan marks names and commands the operator types.
func (s Style) Cyan(text string) string { return s.paint(sgrCyan, text) }

// Cmd is a command the operator can type.
func (s Style) Cmd(text string) string { return s.Cyan(text) }

// Symbol returns the colored symbol of a status. The ASCII forms are padded
// to two columns so that the text after them stays aligned.
func (s Style) Symbol(st Status) string {
	var sym, ascii, sgr string
	switch st {
	case OK:
		sym, ascii, sgr = "✓", "ok", sgrGreen
	case Failed:
		sym, ascii, sgr = "✗", "x ", sgrRed
	case Warning:
		sym, ascii, sgr = "!", "! ", sgrYellow
	case Skipped:
		sym, ascii, sgr = "·", "- ", sgrDim
	default:
		sym, ascii, sgr = "→", "->", sgrCyan
	}
	if !s.Unicode {
		sym = ascii
	}
	return s.paint(sgr, sym)
}

// symbolWidth is the number of columns a symbol takes.
func (s Style) symbolWidth() int {
	if s.Unicode {
		return 1
	}
	return 2
}

// Question is the marker in front of a prompt.
func (s Style) Question() string { return s.paint(sgrCyan+sgrBold, "?") }

// Bullet separates parts of one line ("main · 3 uncommitted").
func (s Style) Bullet() string {
	if s.Unicode {
		return "·"
	}
	return "-"
}

// Cursor marks the highlighted item of a list prompt (ADR-0030 D2).
func (s Style) Cursor() string {
	if s.Unicode {
		return s.Cyan("▸")
	}
	return s.Cyan(">")
}

// Check renders the box of a multi-select prompt item.
func (s Style) Check(on bool) string {
	if on {
		return s.Cyan("[x]")
	}
	return "[ ]"
}

// Truncate cuts plain text (no SGR) to at most width columns, ending in an
// ellipsis when something was cut.
func (s Style) Truncate(text string, width int) string { return truncate(text, width, s.Unicode) }

// Pad appends spaces to text up to width columns, ignoring SGR sequences.
func Pad(text string, width int) string { return pad(text, width) }

// Gutter prefixes the output of a child process shown under a step.
func (s Style) Gutter() string {
	if s.Unicode {
		return s.Dim("│")
	}
	return s.Dim("|")
}

// Width returns the number of terminal columns text occupies, ignoring SGR
// sequences. Every rune counts as one column, which holds for the text smith
// prints (no wide characters, no emoji).
func Width(text string) int {
	return utf8.RuneCountInString(StripSGR(text))
}

// StripSGR removes the color sequences this package writes.
func StripSGR(text string) string {
	if !strings.Contains(text, "\x1b[") {
		return text
	}
	var b strings.Builder
	for i := 0; i < len(text); i++ {
		if text[i] == 0x1b && i+1 < len(text) && text[i+1] == '[' {
			j := i + 2
			for j < len(text) && (text[j] == ';' || (text[j] >= '0' && text[j] <= '9')) {
				j++
			}
			if j < len(text) && text[j] == 'm' {
				i = j
				continue
			}
		}
		b.WriteByte(text[i])
	}
	return b.String()
}

// pad appends spaces to text up to width columns.
func pad(text string, width int) string {
	if n := width - Width(text); n > 0 {
		return text + strings.Repeat(" ", n)
	}
	return text
}

// truncate cuts plain text (no SGR) to at most width columns, ending in an
// ellipsis when something was cut.
func truncate(text string, width int, unicode bool) string {
	if width <= 0 || utf8.RuneCountInString(text) <= width {
		return text
	}
	ell := "..."
	if unicode {
		ell = "…"
	}
	keep := width - utf8.RuneCountInString(ell)
	if keep <= 0 {
		return string([]rune(text)[:width])
	}
	return string([]rune(text)[:keep]) + ell
}

// wrap breaks text into lines of at most width columns at spaces. Words
// longer than the width (paths, URLs) stay whole on their own line. A width
// of zero or less disables wrapping.
func wrap(text string, width int) []string {
	if width <= 0 || Width(text) <= width {
		return []string{text}
	}
	var lines []string
	var cur strings.Builder
	curWidth := 0
	for _, word := range strings.Fields(text) {
		w := Width(word)
		switch {
		case curWidth == 0:
			cur.WriteString(word)
			curWidth = w
		case curWidth+1+w <= width:
			cur.WriteByte(' ')
			cur.WriteString(word)
			curWidth += 1 + w
		default:
			lines = append(lines, cur.String())
			cur.Reset()
			cur.WriteString(word)
			curWidth = w
		}
	}
	if curWidth > 0 || len(lines) == 0 {
		lines = append(lines, cur.String())
	}
	return lines
}
