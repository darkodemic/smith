package ui

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"

	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/redact"
)

// A child smith started by another smith (the root step of `smith install`
// under sudo) does not render its output: with Options.Events set, every
// element becomes one JSON line, an Event, on that writer, and the parent
// plays the lines through its own UI (ADR-0020, amendment of 2026-10-26).
// The child's steps then look like the parent's own: colored, animated,
// timed, and filtered by the parent's -q and -v rather than the child's.
// Text the child writes past the UI (stdout results, stderr written
// directly) is forwarded line by line too, so the stream holds nothing but
// events; a line the parent cannot decode is what some grandchild printed
// and is shown behind the gutter.

// The event kinds. Each one names the UI element it stands for.
const (
	eventHeader      = "header"
	eventSection     = "section"
	eventStep        = "step"
	eventDetail      = "detail"
	eventInstruction = "instruction"
	eventNext        = "next"
	eventError       = "error"
	eventQuestion    = "question"
	eventAnswered    = "answered"
	eventGap         = "gap"
	eventStop        = "stop"
	eventBegin       = "begin"
	eventUpdate      = "update"
	eventStatus      = "status"
	eventProgress    = "progress"
	eventEnd         = "end"
	eventDiscard     = "discard"
	eventChild       = "child"
	eventOut         = "out"
)

// EventPrefix starts every event line: Kind is the first field of Event,
// and encoding/json keeps the field order. A reader that buffers lines
// can tell an event from other text by it before the line is complete.
const EventPrefix = `{"e":"`

// Event is one element of the human output as a child smith sends it.
type Event struct {
	Kind string `json:"e"`
	// Text is the element's text: a step, a detail, a header's command,
	// the text of a task, one line a grandchild printed.
	Text string `json:"text,omitempty"`
	// Context is the context of a header or section.
	Context string `json:"context,omitempty"`
	// Status is the outcome of a step or of an ended task.
	Status string `json:"status,omitempty"`
	// Aside is the right-aligned remark of a step or detail.
	Aside string `json:"aside,omitempty"`
	// Target is the target of an instruction.
	Target string `json:"target,omitempty"`
	// Hint is the choice of a question.
	Hint string `json:"hint,omitempty"`
	// Verbose marks a detail that shows only with -v.
	Verbose bool `json:"verbose,omitempty"`
	// Items are the commands of a Next block.
	Items []NextItem `json:"items,omitempty"`
	// Done and Total are the progress of a task; Detail says what is
	// counted.
	Done   int64  `json:"done,omitempty"`
	Total  int64  `json:"total,omitempty"`
	Detail string `json:"detail,omitempty"`
	// Error is the error of an error event.
	Error *EventError `json:"error,omitempty"`
}

// EventError is a structured error as an event carries it: the fields the
// error block shows, with the cause already reduced to the line the block
// would show, so that the event stays short whatever the cause was.
type EventError struct {
	Category    string `json:"category"`
	Code        string `json:"code,omitempty"`
	Message     string `json:"message"`
	Remediation string `json:"remediation,omitempty"`
	OperationID string `json:"operation_id,omitempty"`
	Cause       string `json:"cause,omitempty"`
}

// statusNames are the Status values on the wire.
var statusNames = map[Status]string{OK: "ok", Failed: "failed", Warning: "warning", Skipped: "skipped", Pointer: "pointer"}

// String names a status the way events carry it.
func (s Status) String() string {
	if name, ok := statusNames[s]; ok {
		return name
	}
	return "ok"
}

// parseStatus reads a status name; an unknown name is OK, so that an event
// from a newer smith still ends its step.
func parseStatus(name string) Status {
	for s, n := range statusNames {
		if n == name {
			return s
		}
	}
	return OK
}

// emitLocked writes one event line. The caller holds u.mu. Text written
// past the UI that has no end yet goes out first, so that it stays ahead
// of the element that follows it.
func (u *UI) emitLocked(ev Event) {
	if ev.Kind != eventChild && ev.Kind != eventOut {
		u.flushForwardedLocked()
	}
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(ev); err != nil {
		return
	}
	_, _ = u.events.Write(b.Bytes())
}

// emit writes one event line.
func (u *UI) emit(ev Event) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.emitLocked(ev)
}

// forwardLocked turns text written past the UI into events, one per
// line: stdout results become out events, stderr text child events. A
// line that is not complete yet waits for its end, or for Stop.
func (u *UI) forwardLocked(s *stream, p []byte) (int, error) {
	s.part = append(s.part, p...)
	for {
		i := bytes.IndexByte(s.part, '\n')
		if i < 0 {
			return len(p), nil
		}
		u.forwardLineLocked(s, string(s.part[:i]))
		s.part = s.part[i+1:]
	}
}

func (u *UI) forwardLineLocked(s *stream, line string) {
	kind := eventChild
	if !s.isErr {
		kind = eventOut
	}
	u.emitLocked(Event{Kind: kind, Text: redact.Terminal(strings.TrimRight(line, "\r"))})
}

// flushForwardedLocked sends the unfinished line of each stream.
func (u *UI) flushForwardedLocked() {
	for _, s := range []*stream{u.out, u.err} {
		if len(s.part) > 0 {
			u.forwardLineLocked(s, string(s.part))
			s.part = nil
		}
	}
}

// Player renders the events of a child smith through this UI, keeping the
// task the child has running so that its end event finds it.
type Player struct {
	u    *UI
	task *Task
	// Child shows one line a grandchild printed, or text the child wrote to
	// stderr past its UI; nil means UI.Child.
	Child func(text string)
	// Failing runs before a failed step, a failed end or an error renders,
	// so that child lines held back can be shown first, in their order.
	Failing func()
	// Errored says the child sent an error: it explained its failure
	// itself.
	Errored bool
}

// Player returns a player of child events for this UI.
func (u *UI) Player() *Player { return &Player{u: u} }

// Play renders one line the child printed when it is an event, and
// reports whether it was one. Any other line is the caller's to show.
func (p *Player) Play(line string) bool {
	if !strings.HasPrefix(line, EventPrefix) {
		return false
	}
	var ev Event
	if err := json.Unmarshal([]byte(line), &ev); err != nil {
		return false
	}
	u := p.u
	if p.Failing != nil && (ev.Kind == eventError || (ev.Kind == eventStep || ev.Kind == eventEnd) && parseStatus(ev.Status) == Failed) {
		p.Failing()
	}
	switch ev.Kind {
	case eventHeader:
		u.Header(ev.Text, ev.Context)
	case eventSection:
		u.Section(ev.Text, ev.Context)
	case eventStep:
		u.Step(parseStatus(ev.Status), ev.Text, ev.Aside)
	case eventDetail:
		if ev.Verbose {
			u.Verbosef("%s", ev.Text)
		} else {
			u.Detail(ev.Text, ev.Aside)
		}
	case eventInstruction:
		u.Instruction(ev.Text, ev.Target)
	case eventNext:
		u.Next(ev.Items...)
	case eventError:
		if ev.Error == nil {
			return false
		}
		p.Errored = true
		u.Error(ev.Error.toError())
	case eventQuestion:
		u.Question(ev.Text, ev.Hint)
	case eventAnswered:
		u.Answered()
	case eventGap:
		u.Gap()
	case eventStop:
		p.task = nil
		u.Stop()
	case eventBegin:
		p.task = u.Begin(ev.Text)
	case eventUpdate:
		if p.task != nil {
			p.task.Update(ev.Text)
		}
	case eventStatus:
		if p.task != nil {
			p.task.Status(ev.Text)
		}
	case eventProgress:
		if p.task != nil {
			p.task.Progress(ev.Done, ev.Total, ev.Detail)
		}
	case eventEnd:
		if t := p.task; t != nil {
			p.task = nil
			t.end(parseStatus(ev.Status), ev.Text)
		}
	case eventDiscard:
		if t := p.task; t != nil {
			p.task = nil
			t.Discard()
		}
	case eventChild:
		if p.Child != nil {
			p.Child(ev.Text)
		} else {
			u.Child(ev.Text)
		}
	case eventOut:
		_, _ = u.out.Write([]byte(ev.Text + "\n"))
	default:
		return false
	}
	return true
}

// toError rebuilds the structured error an error event stands for.
func (e *EventError) toError() error {
	var err *ops.Error
	if e.Cause != "" {
		err = ops.Wrap(ops.Category(e.Category), errors.New(e.Cause), e.Message)
	} else {
		err = ops.New(ops.Category(e.Category), e.Message)
	}
	return err.WithCode(e.Code).WithRemediation(e.Remediation).WithOperation(e.OperationID)
}
