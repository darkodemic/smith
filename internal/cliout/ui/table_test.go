package ui

import (
	"bytes"
	"io"
	"strings"
	"testing"
)

func listRows() ([]string, [][]string) {
	return []string{"N", "NAME", "RUNTIME", "AGENT", "AUTH", "ACCESS", "BACKEND", "LAST_ACTIVITY"}, [][]string{
		{"1", "my-project-1", "RUNNING", "claude", "claude-alice", "READY", "docker-rootless", "2 min ago"},
		{"2", "my-project-2", "STOPPED", "claude", "claude-alice", "NONE", "docker-rootless", "yesterday"},
	}
}

func TestFramedTableUnlimitedWidth(t *testing.T) {
	var b bytes.Buffer
	headers, rows := listRows()
	left := framedTable(&b, Style{Unicode: true}, headers, rows, nil, 0, []int{6, 5})
	want := strings.Join([]string{
		"┌───┬──────────────┬─────────┬────────┬──────────────┬────────┬─────────────────┬───────────────┐",
		"│ N │ NAME         │ RUNTIME │ AGENT  │ AUTH         │ ACCESS │ BACKEND         │ LAST ACTIVITY │",
		"├───┼──────────────┼─────────┼────────┼──────────────┼────────┼─────────────────┼───────────────┤",
		"│ 1 │ my-project-1 │ RUNNING │ claude │ claude-alice │ READY  │ docker-rootless │ 2 min ago     │",
		"│ 2 │ my-project-2 │ STOPPED │ claude │ claude-alice │ NONE   │ docker-rootless │ yesterday     │",
		"└───┴──────────────┴─────────┴────────┴──────────────┴────────┴─────────────────┴───────────────┘",
		"",
	}, "\n")
	if b.String() != want || len(left) != 0 {
		t.Fatalf("framed table:\n%s\nwant:\n%s\nleft: %v", b.String(), want, left)
	}
}

func TestFramedTableDropsColumnsThenShortens(t *testing.T) {
	var b bytes.Buffer
	headers, rows := listRows()
	left := framedTable(&b, Style{Unicode: true}, headers, rows, nil, 70, []int{6, 5})
	if len(left) != 2 || left[0] != "BACKEND" || left[1] != "ACCESS" {
		t.Fatalf("columns left out: %v", left)
	}
	for _, line := range strings.Split(strings.TrimRight(b.String(), "\n"), "\n") {
		if Width(line) > 70 {
			t.Fatalf("line wider than 70: %q", line)
		}
		if strings.Contains(line, "BACKEND") || strings.Contains(line, "docker") {
			t.Fatalf("a dropped column is still drawn: %q", line)
		}
	}
	// Narrower still: the widest cells are shortened with an ellipsis.
	b.Reset()
	left = framedTable(&b, Style{Unicode: true}, headers, rows, nil, 50, []int{6, 5})
	if len(left) != 2 {
		t.Fatalf("left: %v", left)
	}
	out := b.String()
	for _, line := range strings.Split(strings.TrimRight(out, "\n"), "\n") {
		if Width(line) > 50 {
			t.Fatalf("line wider than 50: %q", line)
		}
	}
	if !strings.Contains(out, "…") {
		t.Fatalf("no ellipsis in the shortened table:\n%s", out)
	}
}

func TestFramedTableASCIIAndPaint(t *testing.T) {
	var b bytes.Buffer
	st := Style{Color: true}
	paint := func(_, col int, cell string) string {
		if col == 1 {
			return st.Cyan(cell)
		}
		return cell
	}
	framedTable(&b, st, []string{"A", "NAME"}, [][]string{{"1", "x\x1b[2Jy"}}, paint, 0, nil)
	plain := StripSGR(b.String())
	want := strings.Join([]string{
		"+---+------+",
		"| A | NAME |",
		"+---+------+",
		"| 1 | xy   |",
		"+---+------+",
		"",
	}, "\n")
	if plain != want {
		t.Fatalf("ascii table:\n%s\nwant:\n%s", plain, want)
	}
	if !strings.Contains(b.String(), "\x1b[36mxy\x1b[0m") {
		t.Fatalf("paint lost:\n%q", b.String())
	}
}

func TestUITablePlainWithoutTerminal(t *testing.T) {
	var out, errOut bytes.Buffer
	u := New(&out, &errOut, Options{Getenv: func(string) string { return "" }, Tick: -1})
	headers, rows := listRows()
	u.Table(headers, rows, nil, TableOptions{DropFirst: []int{6, 5}})
	var plain bytes.Buffer
	Table(&plain, Style{}, headers, rows, nil)
	if out.String() != plain.String() || errOut.Len() != 0 {
		t.Fatalf("without a terminal the plain table is written:\n%s\n%s", out.String(), errOut.String())
	}
}

func TestUITableOnTerminalFramesAndReports(t *testing.T) {
	var out, errOut bytes.Buffer
	isTerm := func(io.Writer) bool { return true }
	u := New(&out, &errOut, Options{Getenv: func(k string) string {
		if k == "LC_ALL" {
			return "C.UTF-8"
		}
		return ""
	}, Tick: -1, IsTerminal: isTerm, TermWidth: func(io.Writer) int { return 70 }})
	headers, rows := listRows()
	u.Table(headers, rows, nil, TableOptions{DropFirst: []int{6, 5}})
	if !strings.HasPrefix(StripSGR(out.String()), "┌") {
		t.Fatalf("framed on a terminal:\n%s", out.String())
	}
	if note := strings.Join(strings.Fields(StripSGR(errOut.String())), " "); !strings.Contains(note, "columns left out to fit the terminal: BACKEND, ACCESS (-v shows them)") {
		t.Fatalf("left-out note:\n%s", errOut.String())
	}
	// -v keeps every column.
	out.Reset()
	errOut.Reset()
	u = New(&out, &errOut, Options{Verbose: true, Getenv: func(string) string { return "" }, Tick: -1, IsTerminal: isTerm, TermWidth: func(io.Writer) int { return 70 }})
	u.Table(headers, rows, nil, TableOptions{DropFirst: []int{6, 5}})
	if !strings.Contains(out.String(), "BACKEND") || strings.Contains(errOut.String(), "left out") {
		t.Fatalf("-v must keep the columns:\n%s\n%s", out.String(), errOut.String())
	}
}

func TestSections(t *testing.T) {
	var out, errOut bytes.Buffer
	u := New(&out, &errOut, Options{Getenv: func(string) string { return "" }, Tick: -1})
	u.Sections([]KVSection{
		{Pairs: [][2]string{{"name", "my-project-1"}, {"runtime", "RUNNING"}}},
		{Title: "agent", Pairs: [][2]string{{"adapter", "claude"}, {"conversation", "abc"}}},
		{Title: "empty"},
		{Title: "access", Pairs: [][2]string{{"ssh", "127.0.0.1:2201\x07"}}},
	})
	want := strings.Join([]string{
		"name:     my-project-1",
		"runtime:  RUNNING",
		"",
		"agent",
		"  adapter:       claude",
		"  conversation:  abc",
		"",
		"access",
		"  ssh:  127.0.0.1:2201",
		"",
	}, "\n")
	if out.String() != want {
		t.Fatalf("sections:\n%s\nwant:\n%s", out.String(), want)
	}
}
