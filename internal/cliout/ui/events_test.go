package ui

import (
	"bytes"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/darkodemic/smith/internal/ops"
)

// drive calls every element once, the way a child smith would.
func drive(u *UI) {
	u.Header("smith install", "host, client and image")
	u.Section("Host", "plan, review and the root step through sudo")
	u.Step(OK, "install Smith binaries [binaries]", "2s")
	u.Detail("--apply reads them from there", "1s")
	u.Note("this plan was applied before")
	u.Info("nothing to transfer")
	u.Instruction("open this URL and create the token", "https://example.test/new")
	u.Verbosef("raw %s", "message")
	t := u.Begin("enable and start Smith services [services]")
	t.Update("enable and start Smith services [services], waiting")
	t.Status("smithd.service active")
	t.Progress(3, 4, "3/4 units")
	t.Done("")
	u.Begin("configure host sshd").Fail("")
	u.Begin("prepare the operator's SSH key").Skip("prepare the operator's SSH key, deferred")
	u.Begin("a step whose result prints itself").Discard()
	replaced := u.Begin("replaced by the next step before it ended")
	u.Begin("the next step").Done("")
	// The replaced task ended with the replacement; nothing more comes
	// of it.
	replaced.Discard()
	replaced.Done("too late")
	u.Child("  - components.smith-helpers")
	u.Gap()
	u.Next(NextItem{"smith doctor", "then check the host"}, NextItem{"smith install --only client,image", ""})
	u.Error(ops.Wrap(ops.CategoryBackend, errors.New("exit status 1"), "the root step failed").
		WithCode("STEP_FAILED").WithRemediation("fix the cause shown above").WithOperation("2f6c1e0a"))
	u.Question("Apply this plan now?", "y/N")
	u.Answered()
	u.Begin("still running at the end")
	u.Stop()
}

// play feeds every line of a child's stream to a player of u and returns
// the lines it did not recognise.
func play(u *UI, stream string) []string {
	p := u.Player()
	var other []string
	for _, line := range strings.Split(strings.TrimSuffix(stream, "\n"), "\n") {
		if !p.Play(line) {
			other = append(other, line)
		}
	}
	return other
}

// The elements a child sends as events render through the parent exactly
// as they would have rendered in the child; the stream holds nothing else.
func TestEventsRenderThroughTheParentLikeTheChildsOwnOutput(t *testing.T) {
	for _, verbose := range []bool{false, true} {
		direct, _, want, _ := newTest(Options{Verbose: verbose}, false, 0, utf8Env)
		drive(direct)

		var events bytes.Buffer
		// The child's own -q and -v do not matter: the parent decides.
		child, _, childErr, _ := newTest(Options{Events: &events, Quiet: !verbose, Verbose: !verbose}, false, 0, utf8Env)
		drive(child)
		if childErr.Len() != 0 {
			t.Fatalf("a child in event mode rendered:\n%s", childErr.String())
		}
		for _, line := range strings.Split(strings.TrimSuffix(events.String(), "\n"), "\n") {
			if !strings.HasPrefix(line, EventPrefix) {
				t.Fatalf("not an event: %q", line)
			}
		}

		parent, _, got, _ := newTest(Options{Verbose: verbose}, false, 0, utf8Env)
		if other := play(parent, events.String()); len(other) != 0 {
			t.Fatalf("unplayed lines: %q", other)
		}
		if got.String() != want.String() {
			t.Fatalf("verbose=%v: played output:\n%s\nwant:\n%s\nevents:\n%s", verbose, got, want, events.String())
		}
		if !strings.Contains(want.String(), "  cause  exit status 1\n") || !strings.Contains(want.String(), "  fix    fix the cause shown above\n") ||
			!strings.Contains(want.String(), "  op     2f6c1e0a\n") || strings.Contains(want.String(), "kind") != verbose {
			t.Fatalf("the rendered error lost a part (verbose=%v):\n%s", verbose, want)
		}
		if strings.Contains(want.String(), "raw message") != verbose {
			t.Fatalf("a verbose detail must show only with -v on the parent (verbose=%v):\n%s", verbose, want)
		}
	}
}

// The parent's -q applies to the child's steps, as it does to its own.
func TestEventsFollowTheParentsQuiet(t *testing.T) {
	var events bytes.Buffer
	child, _, _, _ := newTest(Options{Events: &events}, false, 0, utf8Env)
	child.Step(OK, "fine")
	child.Step(Failed, "broke")
	child.Begin("running").Done("")
	parent, _, got, _ := newTest(Options{Quiet: true}, false, 0, utf8Env)
	play(parent, events.String())
	if got.String() != "  ✗ broke\n" {
		t.Fatalf("quiet parent:\n%q", got.String())
	}
}

// The parent times the child's steps itself, from begin to end.
func TestEventsTimeTheStepOnTheParent(t *testing.T) {
	parent, _, got, clock := newTest(Options{}, false, 0, utf8Env)
	p := parent.Player()
	p.Play(`{"e":"begin","text":"enable and start Smith services [services]"}`)
	clock.t = clock.t.Add(6 * time.Second)
	p.Play(`{"e":"end","status":"ok","text":"enable and start Smith services [services]"}`)
	if want := aligned("  ✓ enable and start Smith services [services]", "6s") + "\n"; got.String() != want {
		t.Fatalf("timed step:\n%q\nwant\n%q", got.String(), want)
	}
}

// Text written past the UI reaches the parent as events too: stdout
// results go to the parent's stdout, stderr text behind the gutter; an
// unfinished line is flushed by Stop.
func TestEventsForwardTextWrittenPastTheUI(t *testing.T) {
	var events bytes.Buffer
	child, _, _, _ := newTest(Options{Events: &events}, false, 0, utf8Env)
	_, _ = io.WriteString(child.Stdout(), "a result\nsecond ")
	_, _ = io.WriteString(child.Stdout(), "result\n")
	_, _ = io.WriteString(child.Stderr(), "\x1b[31mpast\x1b[0m the UI\r\nhalf")
	child.Stop()
	parent, out, errBuf, _ := newTest(Options{}, false, 0, utf8Env)
	if other := play(parent, events.String()); len(other) != 0 {
		t.Fatalf("unplayed lines: %q", other)
	}
	if out.String() != "a result\nsecond result\n" {
		t.Fatalf("stdout:\n%q", out.String())
	}
	if errBuf.String() != "    │ past the UI\n    │ half\n" {
		t.Fatalf("stderr:\n%q", errBuf.String())
	}
}

// A line that is no event is left to the caller, and a child line goes
// to the player's own handler when one is set.
func TestPlayerLeavesOtherLinesAndChildLinesToTheCaller(t *testing.T) {
	parent, _, errBuf, _ := newTest(Options{}, false, 0, utf8Env)
	p := parent.Player()
	var kept []string
	p.Child = func(text string) { kept = append(kept, text) }
	for _, line := range []string{"[sudo] a password is required", `{"e":"begin"`, `{"e":"nope","text":"x"}`, "", `{"e":"child","text":"  - helpers"}`} {
		if got, want := p.Play(line), strings.Contains(line, "child"); got != want {
			t.Fatalf("Play(%q) = %v, want %v", line, got, want)
		}
	}
	if len(kept) != 1 || kept[0] != "  - helpers" || errBuf.Len() != 0 {
		t.Fatalf("child lines: %q, rendered %q", kept, errBuf.String())
	}
	parent.Child("  - helpers")
	if errBuf.String() != "    │   - helpers\n" {
		t.Fatalf("Child keeps the indent: %q", errBuf.String())
	}
}

// Before a failure renders, the player lets the caller show what it held
// back, and it records that the child explained itself with an error.
func TestPlayerAnnouncesFailuresAndRecordsTheError(t *testing.T) {
	parent, _, _, _ := newTest(Options{}, false, 0, utf8Env)
	p := parent.Player()
	var log []string
	p.Child = func(text string) { log = append(log, "child "+text) }
	p.Failing = func() { log = append(log, "failing") }
	for _, line := range []string{
		`{"e":"begin","text":"install packages [packages]"}`,
		`{"e":"child","text":"pacman: target not found: nothing"}`,
		`{"e":"step","status":"ok","text":"fine"}`,
		`{"e":"end","status":"failed","text":"install packages [packages]"}`,
		`{"e":"step","status":"failed","text":"broke"}`,
	} {
		p.Play(line)
	}
	if p.Errored {
		t.Fatal("a failed step is not an error of the child")
	}
	p.Play(`{"e":"error","error":{"category":"backend_failure","message":"step packages failed"}}`)
	want := []string{"child pacman: target not found: nothing", "failing", "failing", "failing"}
	if strings.Join(log, "\n") != strings.Join(want, "\n") || !p.Errored {
		t.Fatalf("log %q, errored %v", log, p.Errored)
	}
}

// A long cause reaches the parent as the line the error block shows, so
// an event line stays short whatever the child's command printed.
func TestEventsCarryTheCauseAsItsLine(t *testing.T) {
	var events bytes.Buffer
	child, _, _, _ := newTest(Options{Events: &events}, false, 0, utf8Env)
	long := strings.Repeat("x", 3000)
	child.Error(ops.Wrap(ops.CategoryBackend, errors.New("hint: ignored\n"+long+"\nline two\nline three\nline four"), "step packages failed"))
	if events.Len() > 200 || !strings.Contains(events.String(), `"cause":"line two; line three; line four"`) {
		t.Fatalf("error event:\n%s", events.String())
	}
}

// An error in the child ends its running task on the parent as failed,
// the way the child's own Error would have.
func TestEventsErrorEndsTheRunningTaskOnTheParent(t *testing.T) {
	var events bytes.Buffer
	child, _, _, _ := newTest(Options{Events: &events}, false, 0, utf8Env)
	child.Begin("install Smith binaries [binaries]")
	child.Error(ops.New(ops.CategoryPrecondition, "the approved hash does not match this plan"))
	parent, _, got, _ := newTest(Options{Verbose: true}, false, 0, utf8Env)
	play(parent, events.String())
	want := "  ✗ install Smith binaries [binaries]\n\n" +
		"✗ error  the approved hash does not match this plan\n" +
		"  kind   precondition_failed\n"
	if got.String() != want {
		t.Fatalf("error after a task:\n%s\nwant:\n%s", got, want)
	}
}
