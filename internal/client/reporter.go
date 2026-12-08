package client

import "github.com/darkodemic/smith/internal/control"

// Status is the outcome of a step, with the names the UI event stream
// carries (ADR-0020 §9).
type Status string

// Step outcomes.
const (
	StatusOK      Status = "ok"
	StatusFailed  Status = "failed"
	StatusWarning Status = "warning"
	StatusSkipped Status = "skipped"
)

// Reporter receives what a flow has to say while it runs. The CLI renders
// it with its terminal UI; the desktop application forwards it to the
// window. A flow never writes to a stream itself.
//
// The set is the part of the UI event stream a flow needs: a running step
// with its latest status, a step that already has its outcome, a note and a
// detail. Headers, tables, questions and the closing "next" block belong to
// the front end.
type Reporter interface {
	// Begin starts a step that takes a while. The flow ends it through the
	// returned Task; a second Begin before that ends the first one as done.
	Begin(text string) Task
	// Step records a step whose outcome is already known.
	Step(status Status, text string)
	// Note is a remark the person should read.
	Note(text string)
	// Detail is a secondary line: shown under the last step, or only when
	// more output was asked for.
	Detail(text string)
}

// Task is a running step.
type Task interface {
	// Status replaces the latest progress line of the step, for example a
	// progress message of the daemon.
	Status(text string)
	// End finishes the step. An empty text keeps the text the step began
	// with.
	End(status Status, text string)
}

// Discard is the Reporter of a caller that shows nothing.
var Discard Reporter = discard{}

type discard struct{}

func (discard) Begin(string) Task   { return discardTask{} }
func (discard) Step(Status, string) {}
func (discard) Note(string)         {}
func (discard) Detail(string)       {}

type discardTask struct{}

func (discardTask) Status(string)      {}
func (discardTask) End(Status, string) {}

// EndTask finishes t by the outcome of err: done with ok when err is nil,
// failed with the step's own text otherwise. It returns err, so a flow can
// end a step with `return EndTask(t, err, "...")`.
func EndTask(t Task, err error, ok string) error {
	if err != nil {
		t.End(StatusFailed, "")
		return err
	}
	t.End(StatusOK, ok)
	return nil
}

// ProgressTo hands the daemon's progress messages of one call to a running
// step: "stage: message", the way the CLI has always shown them.
func ProgressTo(t Task) func(control.Progress) {
	return func(p control.Progress) {
		msg := p.Stage
		if p.Message != "" {
			msg += ": " + p.Message
		}
		t.Status(msg)
	}
}
