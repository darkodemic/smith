package prompt

import (
	"bytes"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/darkodemic/smith/internal/cliout/ui"
	"github.com/darkodemic/smith/internal/ops"
)

func testUI(t *testing.T) (*ui.UI, *bytes.Buffer) {
	t.Helper()
	var out, errOut bytes.Buffer
	getenv := func(k string) string {
		if k == "LC_ALL" {
			return "C.UTF-8"
		}
		return ""
	}
	return ui.New(&out, &errOut, ui.Options{Getenv: getenv, Tick: -1}), &errOut
}

type scriptedKeys struct{ keys []Key }

func (s *scriptedKeys) ReadKey() (Key, error) {
	if len(s.keys) == 0 {
		return Key{}, errors.New("script ended")
	}
	k := s.keys[0]
	s.keys = s.keys[1:]
	return k, nil
}

func keyMode(t *testing.T, keys ...Key) (*Prompter, *bytes.Buffer) {
	t.Helper()
	u, errOut := testUI(t)
	p := New(u, strings.NewReader(""), Options{Keys: &scriptedKeys{keys: keys}, ForceRaw: true,
		Size: func(int) (int, int, error) { return 80, 24, nil }})
	return p, errOut
}

func runes(s string) []Key {
	var out []Key
	for _, r := range s {
		out = append(out, Key{Kind: KeyRune, Rune: r})
	}
	return out
}

func TestChooseKeyMode(t *testing.T) {
	p, errOut := keyMode(t, Key{Kind: KeyDown}, Key{Kind: KeyDown}, Key{Kind: KeyEnter})
	i, err := p.Choose("Which sandbox?", sandboxes(), -1)
	if err != nil || i != 3 {
		t.Fatalf("choose: %d, %v", i, err)
	}
	out := errOut.String()
	if !strings.Contains(out, "\x1b[?25l") || !strings.Contains(out, "\x1b[?25h") {
		t.Fatalf("cursor hidden and shown again:\n%q", out)
	}
	if !strings.HasSuffix(out, "? Which sandbox?  demo-app-1\x1b[?25h\n\n") {
		t.Fatalf("answer line stays:\n%q", out)
	}
}

func TestChooseKeyModeFilter(t *testing.T) {
	keys := append(runes("demo"), Key{Kind: KeyEnter})
	p, _ := keyMode(t, keys...)
	i, err := p.Choose("Which sandbox?", sandboxes(), -1)
	if err != nil || i != 3 {
		t.Fatalf("filter then enter: %d, %v", i, err)
	}
}

func TestChooseKeyModeCancel(t *testing.T) {
	for _, k := range []KeyKind{KeyEsc, KeyCtrlC} {
		p, errOut := keyMode(t, Key{Kind: k})
		if _, err := p.Choose("q", sandboxes(), -1); !errors.Is(err, ErrCancelled) {
			t.Fatalf("cancel with %d: %v", k, err)
		}
		if !strings.Contains(errOut.String(), "? q  cancelled") {
			t.Fatalf("cancelled answer line:\n%q", errOut.String())
		}
	}
}

func TestChooseKeyModeScriptEnds(t *testing.T) {
	p, _ := keyMode(t)
	if _, err := p.Choose("q", sandboxes(), -1); ops.CategoryOf(err) != ops.CategoryInvalidInput {
		t.Fatalf("end of keys: %v", err)
	}
}

func TestChooseManyKeyMode(t *testing.T) {
	p, errOut := keyMode(t, Key{Kind: KeySpace}, Key{Kind: KeyDown}, Key{Kind: KeyDown}, Key{Kind: KeySpace}, Key{Kind: KeyEnter})
	got, err := p.ChooseMany("Profiles", sandboxes())
	if err != nil || len(got) != 2 || got[0] != 0 || got[1] != 3 {
		t.Fatalf("choose many: %v, %v", got, err)
	}
	if !strings.Contains(errOut.String(), "? Profiles  my-project-1, demo-app-1\x1b[?25h\n") {
		t.Fatalf("answer line:\n%q", errOut.String())
	}
	p, _ = keyMode(t, Key{Kind: KeyCtrlA}, Key{Kind: KeyEnter})
	if got, err := p.ChooseMany("Profiles", sandboxes()); err != nil || len(got) != 3 {
		t.Fatalf("ctrl-a selects every enabled option: %v, %v", got, err)
	}
	p, errOut = keyMode(t, Key{Kind: KeyEnter})
	if got, err := p.ChooseMany("Profiles", sandboxes()); err != nil || len(got) != 0 {
		t.Fatalf("enter with nothing selected: %v, %v", got, err)
	}
	if !strings.Contains(errOut.String(), "nothing selected") {
		t.Fatalf("answer line:\n%q", errOut.String())
	}
}

func lineMode(t *testing.T, stdin string) (*Prompter, *bytes.Buffer) {
	t.Helper()
	u, errOut := testUI(t)
	return New(u, strings.NewReader(stdin), Options{}), errOut
}

func TestChooseLineMode(t *testing.T) {
	p, errOut := lineMode(t, "9\n3\n4\n")
	i, err := p.Choose("Which sandbox?", sandboxes(), 1)
	if err != nil || i != 3 {
		t.Fatalf("choose by number: %d, %v", i, err)
	}
	out := errOut.String()
	for _, want := range []string{"? Which sandbox?", "    1) my-project-1  running · claude", "    2) my-project-2  stopped · claude  (default)", "    3) old-3         paused; unpause it first", "  choice [2]: ", "enter a number between 1 and 4", "3 cannot be chosen: paused; unpause it first"} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in:\n%s", want, out)
		}
	}
	p, _ = lineMode(t, "\n")
	if i, err := p.Choose("q", sandboxes(), 1); err != nil || i != 1 {
		t.Fatalf("empty answer takes the default: %d, %v", i, err)
	}
	p, _ = lineMode(t, "")
	if _, err := p.Choose("q", sandboxes(), -1); ops.CategoryOf(err) != ops.CategoryInvalidInput {
		t.Fatalf("no answer: %v", err)
	}
}

func TestSelectLabelsLineMode(t *testing.T) {
	p, _ := lineMode(t, "2\n")
	if i, err := p.Select("Interface", []string{"eth0", "wg0"}, -1); err != nil || i != 1 {
		t.Fatalf("select: %d, %v", i, err)
	}
}

func TestChooseManyLineMode(t *testing.T) {
	opts := sandboxes()
	opts[1].Selected = true
	p, errOut := lineMode(t, "1, 4\n")
	got, err := p.ChooseMany("Profiles", opts)
	if err != nil || len(got) != 2 || got[0] != 0 || got[1] != 3 {
		t.Fatalf("numbers: %v, %v", got, err)
	}
	if !strings.Contains(errOut.String(), "    2) [x] my-project-2") || !strings.Contains(errOut.String(), "  choices (numbers, all, none) [2]: ") {
		t.Fatalf("numbered list with the preselection:\n%s", errOut.String())
	}
	p, _ = lineMode(t, "\n")
	if got, err := p.ChooseMany("Profiles", opts); err != nil || len(got) != 1 || got[0] != 1 {
		t.Fatalf("enter keeps the preselection: %v, %v", got, err)
	}
	p, _ = lineMode(t, "all\n")
	if got, err := p.ChooseMany("Profiles", opts); err != nil || len(got) != 3 {
		t.Fatalf("all skips the disabled option: %v, %v", got, err)
	}
	p, _ = lineMode(t, "none\n")
	if got, err := p.ChooseMany("Profiles", opts); err != nil || len(got) != 0 {
		t.Fatalf("none: %v, %v", got, err)
	}
	p, errOut = lineMode(t, "3\n1\n")
	if got, err := p.ChooseMany("Profiles", opts); err != nil || len(got) != 1 || got[0] != 0 {
		t.Fatalf("disabled then valid: %v, %v", got, err)
	}
	if !strings.Contains(errOut.String(), "3 cannot be chosen") {
		t.Fatalf("reason shown:\n%s", errOut.String())
	}
}

func TestConfirmAndInput(t *testing.T) {
	p, errOut := lineMode(t, "maybe\nn\nname\n\n")
	ok, err := p.Confirm("Go?", true)
	if err != nil || ok {
		t.Fatalf("confirm: %v, %v", ok, err)
	}
	if !strings.Contains(errOut.String(), "please answer yes or no") || !strings.Contains(errOut.String(), "? Go? [Y/n]") {
		t.Fatalf("confirm output:\n%s", errOut.String())
	}
	if v, err := p.Input("Name", "def"); err != nil || v != "name" {
		t.Fatalf("input: %q, %v", v, err)
	}
	if v, err := p.Input("Name", "def"); err != nil || v != "def" {
		t.Fatalf("input default: %q, %v", v, err)
	}
	if _, err := p.Confirm("Again?", false); ops.CategoryOf(err) != ops.CategoryInvalidInput {
		t.Fatalf("no answer left: %v", err)
	}
}

func TestEmptyOptionsIsADefect(t *testing.T) {
	p, _ := lineMode(t, "")
	if _, err := p.Choose("q", nil, -1); ops.CategoryOf(err) != ops.CategoryInternal {
		t.Fatalf("empty options: %v", err)
	}
}

// Without a controlling terminal the credential prompt names the way to
// hand the credential over instead. The run of this test may well have a
// terminal, so the path is pointed at one that cannot be opened.
func TestReadSecretTTYWithoutTerminal(t *testing.T) {
	old := ttyPath
	ttyPath = filepath.Join(t.TempDir(), "no-tty")
	t.Cleanup(func() { ttyPath = old })
	_, err := ReadSecretTTY("credential: ")
	oe, ok := ops.As(err)
	if !ok || oe.Category != ops.CategoryPrecondition || !strings.Contains(oe.Remediation, "--secret-stdin") {
		t.Fatalf("no terminal: %v", err)
	}
}
