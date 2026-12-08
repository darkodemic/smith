package ui

import (
	"bytes"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/darkodemic/smith/internal/ops"
)

// fakeClock advances only when told to.
type fakeClock struct{ t time.Time }

func (c *fakeClock) now() time.Time { return c.t }

type env map[string]string

func (e env) get(k string) string { return e[k] }

// newTest builds a UI over buffers. tty marks both buffers as terminals of
// the given width.
func newTest(o Options, tty bool, width int, e env) (*UI, *bytes.Buffer, *bytes.Buffer, *fakeClock) {
	var out, errBuf bytes.Buffer
	clock := &fakeClock{t: time.Date(2026, 10, 10, 12, 0, 0, 0, time.UTC)}
	o.Getenv = e.get
	o.IsTerminal = func(io.Writer) bool { return tty }
	o.TermWidth = func(io.Writer) int { return width }
	o.Now = clock.now
	o.Tick = -1
	return New(&out, &errBuf, o), &out, &errBuf, clock
}

var utf8Env = env{"LANG": "en_US.UTF-8"}

// aligned is a line with a remark ending at column 72.
func aligned(text, aside string) string {
	return text + strings.Repeat(" ", 72-Width(text)-Width(aside)) + aside
}

func TestPlainOutputHasNoEscapesAndKeepsTheLayout(t *testing.T) {
	u, _, errBuf, clock := newTest(Options{}, false, 0, utf8Env)
	u.Header("smith up", "project test-repo (binding ~/Projects/test-repo)")
	u.Step(OK, "sandbox test-repo-2 created")
	task := u.Begin("starting runtime")
	clock.t = clock.t.Add(8 * time.Second)
	task.Done("runtime started, SSH ready")
	u.Detail("test-repo   main · 3 uncommitted", "1s")
	u.Note(".env looks like a credential and stays local (answered no)")
	u.Next(NextItem{"smith attach 2", "back to this sandbox later"}, NextItem{"smith fetch 2", "bring the agent's commits home"})

	got := errBuf.String()
	if strings.Contains(got, "\x1b") {
		t.Fatalf("escape sequences without a terminal:\n%q", got)
	}
	want := "smith up · project test-repo (binding ~/Projects/test-repo)\n" +
		"\n" +
		"  ✓ sandbox test-repo-2 created\n" +
		aligned("  ✓ runtime started, SSH ready", "8s") + "\n" +
		aligned("      test-repo   main · 3 uncommitted", "1s") + "\n" +
		"  ! .env looks like a credential and stays local (answered no)\n" +
		"\n" +
		"Next\n" +
		"  smith attach 2    back to this sandbox later\n" +
		"  smith fetch 2     bring the agent's commits home\n"
	if got != want {
		t.Fatalf("layout:\n%s\nwant:\n%s", got, want)
	}
}

func TestAsciiFallbackWithoutAUTF8Locale(t *testing.T) {
	u, _, errBuf, _ := newTest(Options{}, false, 0, env{"LANG": "C"})
	u.Step(OK, "done")
	u.Step(Failed, "broke")
	u.Info("nothing to transfer")
	got := errBuf.String()
	for _, want := range []string{"  ok done\n", "  x  broke\n", "  -  nothing to transfer\n"} {
		if !strings.Contains(got, want) {
			t.Fatalf("missing %q in\n%s", want, got)
		}
	}
}

func TestColorRules(t *testing.T) {
	cases := []struct {
		name string
		mode ColorMode
		tty  bool
		env  env
		want bool
	}{
		{"terminal", ColorAuto, true, env{}, true},
		{"pipe", ColorAuto, false, env{}, false},
		{"NO_COLOR", ColorAuto, true, env{"NO_COLOR": "1"}, false},
		{"CLICOLOR_FORCE on a pipe", ColorAuto, false, env{"CLICOLOR_FORCE": "1"}, true},
		{"CLICOLOR_FORCE=0", ColorAuto, false, env{"CLICOLOR_FORCE": "0"}, false},
		{"NO_COLOR beats CLICOLOR_FORCE", ColorAuto, false, env{"NO_COLOR": "1", "CLICOLOR_FORCE": "1"}, false},
		{"dumb terminal", ColorAuto, true, env{"TERM": "dumb"}, false},
		{"always beats NO_COLOR", ColorAlways, false, env{"NO_COLOR": "1"}, true},
		{"never on a terminal", ColorNever, true, env{}, false},
	}
	for _, c := range cases {
		if got := useColor(c.mode, c.tty, c.env.get); got != c.want {
			t.Errorf("%s: color %v, want %v", c.name, got, c.want)
		}
	}
}

func TestParseColorMode(t *testing.T) {
	for _, s := range []string{"auto", "ALWAYS", " never ", ""} {
		if _, err := ParseColorMode(s); err != nil {
			t.Errorf("%q: %v", s, err)
		}
	}
	if _, err := ParseColorMode("rainbow"); ops.CategoryOf(err) != ops.CategoryInvalidInput {
		t.Fatalf("rainbow: %v", err)
	}
}

func TestErrorShowsFixAndOperationAndTheCategoryOnlyWhenVerbose(t *testing.T) {
	e := ops.New(ops.CategoryPrecondition, "scratch-1 holds commits your local checkouts do not have: app: main").
		WithRemediation("smith fetch scratch-1, then purge again; or add --discard-unfetched").WithOperation("2f6c1e0a")
	u, _, errBuf, _ := newTest(Options{}, false, 0, utf8Env)
	u.Error(e)
	want := "✗ error  scratch-1 holds commits your local checkouts do not have: app: main\n" +
		"  fix    smith fetch scratch-1, then purge again; or add --discard-unfetched\n" +
		"  op     2f6c1e0a\n"
	if errBuf.String() != want {
		t.Fatalf("error:\n%s\nwant:\n%s", errBuf.String(), want)
	}
	u, _, errBuf, _ = newTest(Options{Verbose: true}, false, 0, utf8Env)
	u.Error(e)
	if !strings.Contains(errBuf.String(), "  kind   precondition_failed\n") {
		t.Fatalf("verbose error lacks the category:\n%s", errBuf.String())
	}
}

func TestErrorShowsTheCauseItWraps(t *testing.T) {
	git := errors.New("git add --update -- :/: error: pathspec ':/' did not match any file(s) known to git\nhint: use git add\n")
	e := ops.Wrap(ops.CategoryBackend, git, "cannot record the uncommitted changes of /home/d/app").WithRemediation("fix the cause")
	u, _, errBuf, _ := newTest(Options{}, false, 0, utf8Env)
	u.Error(e)
	want := "✗ error  cannot record the uncommitted changes of /home/d/app\n" +
		"  cause  git add --update -- :/: error: pathspec ':/' did not match any file(s) known to git\n" +
		"  fix    fix the cause\n"
	if errBuf.String() != want {
		t.Fatalf("error:\n%s\nwant:\n%s", errBuf.String(), want)
	}

	// A structured cause contributes its message; a cause that only
	// repeats the message adds no line; a token in a cause is masked.
	inner := ops.Wrap(ops.CategoryBackend, errors.New("exit status 128"), "git push failed")
	u, _, errBuf, _ = newTest(Options{}, false, 0, utf8Env)
	u.Error(ops.Wrap(ops.CategoryBackend, inner, "transfer failed"))
	if !strings.Contains(errBuf.String(), "  cause  git push failed: exit status 128\n") {
		t.Fatalf("nested cause:\n%s", errBuf.String())
	}
	plain := errors.New("unknown flag: --nope")
	u, _, errBuf, _ = newTest(Options{}, false, 0, utf8Env)
	u.Error(ops.Wrap(ops.CategoryInvalidInput, plain, plain.Error()))
	if strings.Contains(errBuf.String(), "cause") {
		t.Fatalf("a repeated cause must not show:\n%s", errBuf.String())
	}
	u, _, errBuf, _ = newTest(Options{}, false, 0, utf8Env)
	u.Error(ops.Wrap(ops.CategoryBackend, errors.New("auth failed for sk-ant-oat01-abcdefghijklmnopqrstuvwxyz0123456789"), "login failed"))
	if strings.Contains(errBuf.String(), "abcdefghijklmnop") {
		t.Fatalf("a token in the cause passed through:\n%s", errBuf.String())
	}
}

func TestErrorSanitizesUntrustedText(t *testing.T) {
	u, _, errBuf, _ := newTest(Options{}, false, 0, utf8Env)
	u.Error(errors.New("bad \x1b[31mred\x1b[0m name"))
	if strings.Contains(errBuf.String(), "\x1b") {
		t.Fatalf("escape sequence passed through: %q", errBuf.String())
	}
}

func TestWrapUsesAHangingIndentOnATerminal(t *testing.T) {
	u, _, errBuf, _ := newTest(Options{Color: ColorNever}, true, 40, utf8Env)
	u.Step(Warning, "these untracked files look like credentials and stay local: .env, id_rsa")
	lines := strings.Split(strings.TrimRight(errBuf.String(), "\n"), "\n")
	if len(lines) < 2 {
		t.Fatalf("not wrapped: %q", errBuf.String())
	}
	for _, l := range lines[1:] {
		if !strings.HasPrefix(l, "    ") || strings.HasPrefix(l, "     ") {
			t.Fatalf("continuation %q is not indented under the text", l)
		}
	}
	for _, l := range lines {
		if Width(l) > 40 {
			t.Fatalf("line %q is wider than the terminal", l)
		}
	}
}

func TestQuietKeepsNotesErrorsAndResults(t *testing.T) {
	u, out, errBuf, _ := newTest(Options{Quiet: true}, false, 0, utf8Env)
	u.Header("smith up", "project p")
	u.Step(OK, "created")
	u.Begin("starting").Done("started")
	u.Detail("detail")
	u.Next(NextItem{"smith attach 1", ""})
	u.Note("stays local")
	_, _ = io.WriteString(u.Stdout(), "result\n")
	if got := errBuf.String(); got != "  ! stays local\n" {
		t.Fatalf("quiet stderr: %q", got)
	}
	if out.String() != "result\n" {
		t.Fatalf("stdout: %q", out.String())
	}
	// A step that fails is shown under -q: a bulk command's per-sandbox
	// failures would otherwise vanish behind the summary count.
	u.Begin("stopping x").Fail("stopping x failed: volume busy")
	if got := errBuf.String(); !strings.Contains(got, "stopping x failed: volume busy") {
		t.Fatalf("quiet hides a failed step: %q", got)
	}
}

func TestVerboseStatusBecomesADetail(t *testing.T) {
	u, _, errBuf, _ := newTest(Options{Verbose: true}, false, 0, utf8Env)
	task := u.Begin("starting runtime")
	task.Status("starting: provisioning runtime")
	task.Done("")
	want := "      starting: provisioning runtime\n  ✓ starting runtime\n"
	if errBuf.String() != want {
		t.Fatalf("verbose: %q, want %q", errBuf.String(), want)
	}
}

func TestLiveLineIsClearedAroundOtherOutputAndReplacedByTheStep(t *testing.T) {
	u, out, errBuf, clock := newTest(Options{Color: ColorNever}, true, 80, utf8Env)
	task := u.Begin("starting runtime")
	if got := errBuf.String(); got != "\r  ⠋ starting runtime" {
		t.Fatalf("first frame: %q", got)
	}
	clock.t = clock.t.Add(3 * time.Second)
	_, _ = io.WriteString(u.Stdout(), "a result line\n")
	if out.String() != "a result line\n" {
		t.Fatalf("stdout: %q", out.String())
	}
	if !strings.HasSuffix(errBuf.String(), "\r\x1b[2K\r  ⠋ starting runtime  3s") {
		t.Fatalf("not cleared and redrawn around stdout: %q", errBuf.String())
	}
	task.Progress(84, 142, "84/142 files")
	if !strings.Contains(errBuf.String(), " 59%  84/142 files  3s") {
		t.Fatalf("progress: %q", errBuf.String())
	}
	clock.t = clock.t.Add(5 * time.Second)
	task.Done("runtime started")
	if !strings.HasSuffix(errBuf.String(), "\r\x1b[2K  ✓ runtime started") || strings.HasSuffix(errBuf.String(), "\n") {
		// The final line carries the elapsed time; check it separately.
		if !strings.Contains(errBuf.String(), "\r\x1b[2K  ✓ runtime started") {
			t.Fatalf("final line: %q", errBuf.String())
		}
	}
	if !strings.HasSuffix(errBuf.String(), "8s\n") {
		t.Fatalf("final line lacks the elapsed time: %q", errBuf.String())
	}
}

func TestPromptHoldsTheLiveLine(t *testing.T) {
	u, _, errBuf, _ := newTest(Options{Color: ColorNever, InputEchoed: true}, true, 80, utf8Env)
	task := u.Begin("transferring")
	u.Question("Transfer .env too?", "y/N")
	before := errBuf.String()
	task.Update("still transferring")
	if errBuf.String() != before {
		t.Fatalf("drawn over a prompt: %q", errBuf.String()[len(before):])
	}
	if !strings.HasSuffix(before, "? Transfer .env too? [y/N] ") {
		t.Fatalf("prompt: %q", before)
	}
	u.Answered()
	if !strings.HasSuffix(errBuf.String(), "\r  ⠋ still transferring") {
		t.Fatalf("not redrawn after the answer: %q", errBuf.String())
	}
}

func TestLiveLineNeverWraps(t *testing.T) {
	u, _, _, clock := newTest(Options{Color: ColorNever}, true, 30, utf8Env)
	task := u.Begin(strings.Repeat("long text ", 10))
	clock.t = clock.t.Add(75 * time.Second)
	task.Progress(1, 2, "1/2 files")
	if w := Width(u.liveLine(task)); w > 29 {
		t.Fatalf("live line is %d columns on a 30-column terminal: %q", w, u.liveLine(task))
	}
}

func TestErrorEndsTheRunningTaskAsFailed(t *testing.T) {
	u, _, errBuf, _ := newTest(Options{}, false, 0, utf8Env)
	u.Begin("transferring test-repo")
	u.Error(ops.New(ops.CategoryBackend, "push failed"))
	want := "  ✗ transferring test-repo\n\n✗ error  push failed\n"
	if errBuf.String() != want {
		t.Fatalf("got %q, want %q", errBuf.String(), want)
	}
}

func TestColoredTableKeepsItsAlignment(t *testing.T) {
	var b bytes.Buffer
	st := Style{Color: true, Unicode: true}
	Table(&b, st, []string{"NAME", "STATE"}, [][]string{{"app-1", "running"}, {"app-10", "stopped"}}, func(_, col int, cell string) string {
		if col == 1 && cell == "running" {
			return st.Green(cell)
		}
		return cell
	})
	lines := strings.Split(StripSGR(b.String()), "\n")
	if lines[0] != "NAME    STATE" || lines[1] != "app-1   running" || lines[2] != "app-10  stopped" {
		t.Fatalf("table:\n%s", StripSGR(b.String()))
	}
}

func TestElapsedAndBytes(t *testing.T) {
	for d, want := range map[time.Duration]string{
		500 * time.Millisecond: "", 8 * time.Second: "8s", 65 * time.Second: "1m05s", 2*time.Hour + 3*time.Minute: "2h03m",
	} {
		if got := Elapsed(d); got != want {
			t.Errorf("Elapsed(%v) = %q, want %q", d, got, want)
		}
	}
	for n, want := range map[int64]string{512: "512 B", 3174: "3.1 KiB", 2 << 30: "2.0 GiB"} {
		if got := Bytes(n); got != want {
			t.Errorf("Bytes(%d) = %q, want %q", n, got, want)
		}
	}
}

func TestStripSGRAndWidth(t *testing.T) {
	st := Style{Color: true, Unicode: true}
	s := st.Green("✓") + " " + st.Dim("done")
	if StripSGR(s) != "✓ done" || Width(s) != 6 {
		t.Fatalf("strip %q width %d", StripSGR(s), Width(s))
	}
}

func TestTickerRedrawsWithoutRaces(t *testing.T) {
	var out, errBuf syncBuffer
	u := New(&out, &errBuf, Options{Getenv: utf8Env.get, IsTerminal: func(io.Writer) bool { return true },
		TermWidth: func(io.Writer) int { return 80 }, Tick: time.Millisecond})
	task := u.Begin("working")
	deadline := time.Now().Add(2 * time.Second)
	for !strings.Contains(errBuf.String(), "⠙") && time.Now().Before(deadline) {
		task.Update("working")
		time.Sleep(time.Millisecond)
	}
	task.Done("worked")
	u.Stop()
	if !strings.Contains(errBuf.String(), "⠙") {
		t.Fatalf("the spinner never advanced: %q", errBuf.String())
	}
}

// syncBuffer is a bytes.Buffer safe for the ticker goroutine.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func TestInternalErrorsSayIt(t *testing.T) {
	u, _, errBuf, _ := newTest(Options{}, false, 0, utf8Env)
	u.Error(errors.New("unexpected state"))
	if !strings.HasPrefix(errBuf.String(), "✗ internal error  unexpected state\n") {
		t.Fatalf("internal error: %q", errBuf.String())
	}
}

func TestSectionIsSeparatedByOneEmptyLine(t *testing.T) {
	u, _, errBuf, _ := newTest(Options{}, false, 0, utf8Env)
	u.Step(OK, "first")
	u.Section("Host", "root step, through sudo")
	u.Step(OK, "applied")
	want := "  ✓ first\n\nHost · root step, through sudo\n  ✓ applied\n"
	if errBuf.String() != want {
		t.Fatalf("got %q, want %q", errBuf.String(), want)
	}
}

func TestAnswersThatAreNotEchoedEndThePromptLine(t *testing.T) {
	u, _, errBuf, _ := newTest(Options{}, false, 0, utf8Env)
	u.Question("Project name", "tool")
	u.Answered()
	u.Step(OK, "registered project tool")
	if want := "? Project name [tool] \n  ✓ registered project tool\n"; errBuf.String() != want {
		t.Fatalf("got %q, want %q", errBuf.String(), want)
	}
}

func TestInstructionShowsEvenWhenQuiet(t *testing.T) {
	u, _, errBuf, _ := newTest(Options{Quiet: true}, false, 0, utf8Env)
	u.Instruction("open this URL and create the token", "https://example.invalid/new?a=1")
	want := "  → open this URL and create the token\n    https://example.invalid/new?a=1\n"
	if errBuf.String() != want {
		t.Fatalf("got %q, want %q", errBuf.String(), want)
	}
}

func TestNextDoesNotAlignToAVeryLongCommand(t *testing.T) {
	u, _, errBuf, _ := newTest(Options{}, false, 0, utf8Env)
	long := "sudo /usr/local/bin/smith install --apply --approved 6d4d1e0a9b8c7d6e5f4a3b2c1d0e9f8a7b6c5d4e3f2a1b0c9d8e7f6a5b4c3d2e"
	u.Next(NextItem{"smith up", "start working"}, NextItem{long, "apply the plan"})
	want := "Next\n  smith up    start working\n  " + long + "    apply the plan\n"
	if errBuf.String() != want {
		t.Fatalf("got %q, want %q", errBuf.String(), want)
	}
}
