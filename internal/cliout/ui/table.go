package ui

import (
	"fmt"
	"io"
	"strings"

	"github.com/darkodemic/smith/internal/redact"
)

// Paint colors one cell of a table without breaking the alignment, because
// widths ignore color; nil leaves the cells plain.
type Paint func(row, col int, cell string) string

// Table renders rows in aligned columns with a dim header, two spaces
// between columns and no lines: the form pipes, logs and `grep` get, and
// the one every table had before ADR-0030. Cells are sanitized first.
func Table(w io.Writer, st Style, headers []string, rows [][]string, paint Paint) {
	widths, clean := measure(headers, rows)
	writeRow := func(cells []string) {
		var b strings.Builder
		for i, cell := range cells {
			if i > 0 {
				b.WriteString("  ")
			}
			if i < len(cells)-1 {
				b.WriteString(pad(cell, widths[i]))
			} else {
				b.WriteString(cell)
			}
		}
		fmt.Fprintln(w, strings.TrimRight(b.String(), " "))
	}
	head := make([]string, len(headers))
	for i, h := range headers {
		head[i] = st.Dim(pad(h, widths[i]))
		if i == len(headers)-1 {
			head[i] = st.Dim(h)
		}
	}
	fmt.Fprintln(w, strings.TrimRight(strings.Join(head, "  "), " "))
	for r, row := range clean {
		cells := make([]string, len(row))
		for c, cell := range row {
			cells[c] = cell
			if paint != nil && cell != "" {
				cells[c] = paint(r, c, cell)
			}
		}
		writeRow(cells)
	}
}

// measure sanitizes the cells and returns the column widths.
func measure(headers []string, rows [][]string) ([]int, [][]string) {
	widths := make([]int, len(headers))
	for i, h := range headers {
		widths[i] = Width(h)
	}
	clean := make([][]string, len(rows))
	for r, row := range rows {
		clean[r] = make([]string, len(headers))
		for c := range headers {
			cell := ""
			if c < len(row) {
				cell = redact.Line(row[c])
			}
			clean[r][c] = cell
			widths[c] = max(widths[c], Width(cell))
		}
	}
	return widths, clean
}

// TableOptions shape a terminal table (UI.Table).
type TableOptions struct {
	// DropFirst lists the columns, by index, that leave the table first
	// when it does not fit the terminal, in the order they go; -v keeps
	// them all.
	DropFirst []int
}

// Table renders a table on stdout. On a terminal it has a frame, a rule
// under the header and column separators (ADR-0030 D6, the operator's
// choice), fits the terminal width by leaving out the DropFirst columns
// and then shortening the widest cells, and says which columns it left
// out. Everywhere else it is the plain Table, byte for byte.
func (u *UI) Table(headers []string, rows [][]string, paint Paint, opts ...TableOptions) {
	var o TableOptions
	if len(opts) > 0 {
		o = opts[0]
	}
	if !u.out.tty {
		Table(u.out, u.outStyle, headers, rows, paint)
		return
	}
	width := termWidthOf(u, u.out)
	drop := o.DropFirst
	if u.verbose {
		drop = nil
	}
	left := framedTable(u.out, u.outStyle, headers, rows, paint, width, drop)
	if len(left) > 0 {
		u.Detail("columns left out to fit the terminal: " + strings.Join(left, ", ") + " (-v shows them)")
	}
}

// termWidthOf is the terminal width of a stream, zero when unknown.
func termWidthOf(u *UI, s *stream) int {
	if s == u.err {
		return u.width
	}
	return u.outWidth()
}

// framedTable draws the terminal form of a table into w and returns the
// headers of the columns it left out. width zero means unlimited.
func framedTable(w io.Writer, st Style, headers []string, rows [][]string, paint Paint, width int, dropFirst []int) []string {
	widths, clean := measure(headers, rows)
	for i, h := range headers {
		headers[i] = strings.ReplaceAll(h, "_", " ")
		widths[i] = max(widths[i], Width(headers[i]))
	}
	keep := make([]bool, len(headers))
	for i := range keep {
		keep[i] = true
	}
	total := func() int {
		n := 1
		for i, wd := range widths {
			if keep[i] {
				n += wd + 3
			}
		}
		return n
	}
	var left []string
	for _, c := range dropFirst {
		if width <= 0 || total() <= width || c < 0 || c >= len(headers) || !keep[c] {
			continue
		}
		keep[c] = false
		left = append(left, headers[c])
	}
	// Still too wide: shorten the widest column, a column at a time, down
	// to a floor that keeps a word readable.
	const floor = 6
	for width > 0 && total() > width {
		widest := -1
		for i, wd := range widths {
			if keep[i] && wd > floor && (widest < 0 || wd > widths[widest]) {
				widest = i
			}
		}
		if widest < 0 {
			break
		}
		widths[widest]--
	}
	h, v := "─", "│"
	tl, tr, bl, br, tj, bj, lj, rj, x := "┌", "┐", "└", "┘", "┬", "┴", "├", "┤", "┼"
	if !st.Unicode {
		h, v = "-", "|"
		tl, tr, bl, br, tj, bj, lj, rj, x = "+", "+", "+", "+", "+", "+", "+", "+", "+"
	}
	rule := func(l, mid, r string) string {
		var b strings.Builder
		b.WriteString(l)
		first := true
		for i, wd := range widths {
			if !keep[i] {
				continue
			}
			if !first {
				b.WriteString(mid)
			}
			first = false
			b.WriteString(strings.Repeat(h, wd+2))
		}
		b.WriteString(r)
		return st.Dim(b.String())
	}
	line := func(cells []string, dim bool, row int) string {
		var b strings.Builder
		b.WriteString(st.Dim(v))
		for i, cell := range cells {
			if !keep[i] {
				continue
			}
			cell = st.Truncate(cell, widths[i])
			shown := cell
			switch {
			case dim:
				shown = st.Dim(cell)
			case paint != nil && cell != "":
				shown = paint(row, i, cell)
			}
			b.WriteString(" " + pad(shown, widths[i]) + " " + st.Dim(v))
		}
		return b.String()
	}
	fmt.Fprintln(w, rule(tl, tj, tr))
	fmt.Fprintln(w, line(headers, true, -1))
	fmt.Fprintln(w, rule(lj, x, rj))
	for r, row := range clean {
		fmt.Fprintln(w, line(row, false, r))
	}
	fmt.Fprintln(w, rule(bl, bj, br))
	return left
}

// KeyValues renders "key   value" lines with dim keys and sanitized values.
func KeyValues(w io.Writer, st Style, pairs [][2]string) {
	width := 0
	for _, p := range pairs {
		width = max(width, Width(p[0]))
	}
	for _, p := range pairs {
		fmt.Fprintf(w, "%s  %s\n", st.Dim(pad(p[0]+":", width+1)), redact.Line(p[1]))
	}
}

// KeyValues renders key-value lines on stdout.
func (u *UI) KeyValues(pairs [][2]string) {
	KeyValues(u.out, u.outStyle, pairs)
}

// Section is one titled group of key-value lines (UI.Sections).
type KVSection struct {
	Title string
	Pairs [][2]string
}

// Sections renders groups of key-value lines on stdout, each under a bold
// title and indented (ADR-0030 D7): the way `inspect` and `show` group
// what they know. A section without a title comes first and unindented;
// an empty section is left out.
func (u *UI) Sections(sections []KVSection) {
	st := u.outStyle
	for n, s := range sections {
		if len(s.Pairs) == 0 {
			continue
		}
		if s.Title == "" {
			KeyValues(u.out, st, s.Pairs)
			continue
		}
		if n > 0 {
			fmt.Fprintln(u.out)
		}
		fmt.Fprintln(u.out, st.Bold(clean(s.Title)))
		width := 0
		for _, p := range s.Pairs {
			width = max(width, Width(p[0]))
		}
		for _, p := range s.Pairs {
			fmt.Fprintf(u.out, "  %s  %s\n", st.Dim(pad(p[0]+":", width+1)), redact.Line(p[1]))
		}
	}
}
