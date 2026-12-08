package prompt

import (
	"strings"
	"testing"

	"github.com/darkodemic/smith/internal/cliout/ui"
)

var plain = ui.Style{Unicode: true}

func sandboxes() []Option {
	return []Option{
		{Label: "my-project-1", Detail: "running · claude"},
		{Label: "my-project-2", Detail: "stopped · claude"},
		{Label: "old-3", Disabled: "paused; unpause it first"},
		{Label: "demo-app-1", Detail: "running · codex"},
	}
}

func TestRenderSingleChoice(t *testing.T) {
	s := newListState("Which sandbox?", sandboxes(), 1, false)
	got := strings.Join(s.render(plain, 0), "\n")
	want := strings.Join([]string{
		"? Which sandbox?  ↑↓ move · type to filter · enter choose · esc cancel",
		"    my-project-1  running · claude",
		"  ▸ my-project-2  stopped · claude",
		"    old-3         paused; unpause it first",
		"    demo-app-1    running · codex",
	}, "\n")
	if got != want {
		t.Fatalf("render:\n%s\nwant:\n%s", got, want)
	}
}

func TestRenderMultiAndFilter(t *testing.T) {
	opts := sandboxes()
	opts[0].Selected = true
	s := newListState("Sandboxes to stop", opts, -1, true)
	s.typeRune('m')
	s.typeRune('y')
	got := strings.Join(s.render(plain, 0), "\n")
	want := strings.Join([]string{
		"? Sandboxes to stop  my  ↑↓ move · type to filter · space select · ctrl-a all · enter confirm · esc cancel",
		"  ▸ [x] my-project-1  running · claude",
		"    [ ] my-project-2  stopped · claude",
	}, "\n")
	if got != want {
		t.Fatalf("render:\n%s\nwant:\n%s", got, want)
	}
	s.typeRune('z')
	if got := s.render(plain, 0); len(got) != 2 || !strings.Contains(got[1], "(nothing matches)") {
		t.Fatalf("no match: %q", got)
	}
	s.backspace()
	if s.chosen() != 0 {
		t.Fatalf("cursor back on the first match, got %d", s.chosen())
	}
}

func TestMoveSkipsDisabledAndClamps(t *testing.T) {
	s := newListState("q", sandboxes(), -1, false)
	if s.chosen() != 0 {
		t.Fatalf("start on the first enabled option, got %d", s.chosen())
	}
	s.move(1)
	s.move(1) // skips old-3
	if s.chosen() != 3 {
		t.Fatalf("after two moves down: %d", s.chosen())
	}
	s.move(5)
	if s.chosen() != 3 {
		t.Fatalf("clamped at the end: %d", s.chosen())
	}
	s.home()
	if s.chosen() != 0 {
		t.Fatalf("home: %d", s.chosen())
	}
	s.end()
	if s.chosen() != 3 {
		t.Fatalf("end: %d", s.chosen())
	}
}

func TestToggleAllRespectsDisabled(t *testing.T) {
	s := newListState("q", sandboxes(), -1, true)
	s.toggleAll()
	if got := s.selection(); len(got) != 3 || got[0] != 0 || got[1] != 1 || got[2] != 3 {
		t.Fatalf("all enabled selected, got %v", got)
	}
	s.toggleAll()
	if got := s.selection(); len(got) != 0 {
		t.Fatalf("cleared, got %v", got)
	}
	s.move(1)
	s.toggle()
	if got := s.selection(); len(got) != 1 || got[0] != 1 {
		t.Fatalf("one toggled, got %v", got)
	}
}

func TestRenderWindowAndWidth(t *testing.T) {
	var opts []Option
	for _, n := range []string{"a", "b", "c", "d", "e", "f"} {
		opts = append(opts, Option{Label: n + "-sandbox-with-a-long-name", Detail: "a detail that goes on and on and on"})
	}
	s := newListState("q", opts, -1, false)
	s.rows = 2
	s.move(3)
	lines := s.render(plain, 40)
	if len(lines) != 5 || !strings.Contains(lines[1], "2 more above") || !strings.Contains(lines[4], "2 more below") {
		t.Fatalf("window: %q", lines)
	}
	for _, l := range lines {
		if ui.Width(l) > 40 {
			t.Fatalf("line wider than 40: %q", l)
		}
	}
	if !strings.Contains(lines[2], "…") {
		t.Fatalf("details truncated with an ellipsis: %q", lines[2])
	}
}

func TestRenderSanitizes(t *testing.T) {
	s := newListState("q\x1b[31m", []Option{{Label: "evil\x1b[2J", Detail: "d\x07"}}, -1, false)
	for _, l := range s.render(plain, 0) {
		if strings.Contains(l, "\x1b[31m") || strings.Contains(l, "\x1b[2J") || strings.Contains(l, "\x07") {
			t.Fatalf("escape sequence reached the output: %q", l)
		}
	}
}
