package main

import (
	"bytes"
	"strings"

	"github.com/darkodemic/smith/internal/cliout/ui"
	"github.com/darkodemic/smith/internal/redact"
)

// tailBuffer keeps the last max bytes written to it, enough to recognise
// why a build failed without holding its whole log.
type tailBuffer struct {
	max int
	buf []byte
}

func (t *tailBuffer) Write(p []byte) (int, error) {
	t.buf = append(t.buf, p...)
	if len(t.buf) > t.max {
		t.buf = append([]byte(nil), t.buf[len(t.buf)-t.max:]...)
	}
	return len(p), nil
}

func (t *tailBuffer) String() string { return string(t.buf) }

// childOutput shows what a child process prints under the step it belongs
// to (ADR-0020 section 7): line by line, sanitized, dim and behind a
// gutter. With -q the lines are only kept, and Close replays the last of
// them when the child failed, so that the cause the error points at is on
// screen.
//
// A child smith started with --ui-events (the root step under sudo) sends
// its elements as events instead. The writer made for it plays them
// through the UI, so that its steps, notes and errors look like this
// command's own, and only the lines that are no event (sudo's, a package
// manager's) go behind the gutter. Every other child (smith-imagebuild,
// the Herdr installer) gets no player: a line of theirs that looks like an
// event is text like any other, and cannot pose as a step of smith.
type childOutput struct {
	u      *ui.UI
	player *ui.Player
	quiet  bool
	part   []byte
	last   []string
}

// childReplayLines is how much of a failed child's output -q still shows.
const childReplayLines = 20

// childLineMax ends a line a child never ends (a progress counter), so the
// buffer does not grow without bound.
const childLineMax = 4 << 10

// childEventMax is the room an event line gets instead: a read from the
// pipe can end anywhere inside it, and an error event carries its cause.
const childEventMax = 64 << 10

// childWriter returns the writer for the output of one child process that
// is not smith.
func (a *app) childWriter() *childOutput {
	u := a.out()
	return newChildOutput(u, u.Quiet(), false)
}

// eventChildWriter returns the writer for a child smith started with
// --ui-events.
func (a *app) eventChildWriter() *childOutput {
	u := a.out()
	return newChildOutput(u, u.Quiet(), true)
}

// newChildOutput builds the writer over u; quiet holds the gutter lines
// back until the child fails, events plays the lines that are events.
func newChildOutput(u *ui.UI, quiet, events bool) *childOutput {
	c := &childOutput{u: u, quiet: quiet}
	if events {
		c.player = u.Player()
		c.player.Child = c.show
		c.player.Failing = c.flush
	}
	return c
}

func (c *childOutput) Write(p []byte) (int, error) {
	c.part = append(c.part, p...)
	for {
		i := bytes.IndexByte(c.part, '\n')
		if i < 0 {
			break
		}
		c.line(c.part[:i])
		c.part = c.part[i+1:]
	}
	if len(c.part) > c.lineMax() {
		c.line(c.part)
		c.part = nil
	}
	return len(p), nil
}

// lineMax is how long the unfinished line may grow before it is ended by
// force; an event line gets more room.
func (c *childOutput) lineMax() int {
	if c.player != nil && bytes.HasPrefix(c.part, []byte(ui.EventPrefix)) {
		return childEventMax
	}
	return childLineMax
}

// line shows one line the way a terminal would: of a line redrawn with
// carriage returns, only the last state is kept. An event line is played
// instead.
func (c *childOutput) line(b []byte) {
	s := strings.TrimRight(string(b), "\r")
	if i := strings.LastIndexByte(s, '\r'); i >= 0 {
		s = s[i+1:]
	}
	if c.player != nil && c.player.Play(s) {
		return
	}
	c.show(strings.TrimRight(redact.Terminal(s), " \t"))
}

// show prints one gutter line, or keeps it for a replay under -q.
func (c *childOutput) show(s string) {
	c.last = append(c.last, s)
	if len(c.last) > childReplayLines {
		c.last = c.last[1:]
	}
	if !c.quiet {
		c.u.Child(s)
	}
}

// flush shows what -q held back. It runs before a failure of the child
// renders, so that what led to the failure stays above it, and at Close
// when the child failed.
func (c *childOutput) flush() {
	if !c.quiet {
		return
	}
	for _, s := range c.last {
		c.u.Child(s)
	}
	c.last = nil
}

// errored reports that the child explained its failure itself, with an
// error of its own.
func (c *childOutput) errored() bool { return c.player != nil && c.player.Errored }

// Close shows a last line the child did not end and, with -q, replays the
// end of the output of a child that failed.
func (c *childOutput) Close(failed bool) {
	if len(c.part) > 0 {
		c.line(c.part)
		c.part = nil
	}
	if failed {
		c.flush()
	}
}
