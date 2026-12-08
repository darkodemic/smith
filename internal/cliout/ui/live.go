package ui

import (
	"fmt"
	"strings"
	"time"
)

// Spinner frames: braille dots on UTF-8 terminals, the classic bar
// otherwise. Each frame is one column wide, so redrawing never shifts the
// line (ADR-0020 section 7).
var (
	unicodeFrames = []string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}
	asciiFrames   = []string{"|", "/", "-", `\`}
)

// barWidth is the number of cells of a progress bar.
const barWidth = 20

// Task is a step that takes a while. On a terminal it is one animated line
// with a spinner, its current text, an optional progress bar and the
// elapsed time; when it ends, that line becomes the step's final line.
// Elsewhere only the final line is printed.
type Task struct {
	ui      *UI
	text    string
	detail  string
	started time.Time
	// done and total drive the progress bar; total zero means no bar.
	done, total int64
	ended       bool
}

// Begin starts a task. A task that is still running is ended first, as if
// it had finished.
func (u *UI) Begin(text string) *Task {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.task != nil {
		u.endTaskLocked(OK, "")
	}
	t := &Task{ui: u, text: clean(text), started: u.now()}
	u.task = t
	if u.events != nil {
		u.emitLocked(Event{Kind: eventBegin, Text: t.text})
		return t
	}
	if u.live {
		u.startTickerLocked()
		u.drawLocked()
	}
	return t
}

// Update replaces the text of the running line.
func (t *Task) Update(text string) {
	u := t.ui
	u.mu.Lock()
	defer u.mu.Unlock()
	if t.ended {
		return
	}
	t.text = clean(text)
	if u.events != nil {
		u.emitLocked(Event{Kind: eventUpdate, Text: t.text})
		return
	}
	u.redrawLocked(t)
}

// Status sets a dim remark after the text, such as the daemon's latest
// stage; an empty string removes it. With -v every remark is also kept as a
// detail line.
func (t *Task) Status(text string) {
	u := t.ui
	u.mu.Lock()
	defer u.mu.Unlock()
	if t.ended {
		return
	}
	t.detail = clean(text)
	if u.events != nil {
		u.emitLocked(Event{Kind: eventStatus, Text: t.detail})
		return
	}
	if u.verbose && t.detail != "" {
		u.detailLocked(t.detail, "")
	}
	u.redrawLocked(t)
}

// Status sets the remark of the running task, if there is one; with -v the
// remark is printed as a detail line in any case. The daemon's progress
// messages arrive here.
func (u *UI) Status(text string) {
	u.mu.Lock()
	t := u.task
	u.mu.Unlock()
	if t != nil {
		t.Status(text)
		return
	}
	u.Verbosef("%s", text)
}

// Progress sets the progress bar; detail says what is counted, for example
// "84/142 files".
func (t *Task) Progress(done, total int64, detail string) {
	u := t.ui
	u.mu.Lock()
	defer u.mu.Unlock()
	if t.ended {
		return
	}
	t.done, t.total, t.detail = done, total, clean(detail)
	if u.events != nil {
		u.emitLocked(Event{Kind: eventProgress, Done: done, Total: total, Detail: t.detail})
		return
	}
	u.redrawLocked(t)
}

// Done ends the task successfully; text replaces the running text when it
// is not empty.
func (t *Task) Done(text string) { t.end(OK, text) }

// Fail ends the task as failed.
func (t *Task) Fail(text string) { t.end(Failed, text) }

// Warn ends the task with a warning.
func (t *Task) Warn(text string) { t.end(Warning, text) }

// Skip ends the task as not applicable.
func (t *Task) Skip(text string) { t.end(Skipped, text) }

// Discard ends the task without a final line, for a step whose result is
// printed in its own form right after.
func (t *Task) Discard() {
	u := t.ui
	u.mu.Lock()
	defer u.mu.Unlock()
	if t.ended {
		return
	}
	t.ended = true
	if u.task == t {
		u.task = nil
		if u.events != nil {
			u.emitLocked(Event{Kind: eventDiscard})
			return
		}
		u.clearLocked()
		u.stopTickerLocked()
	}
}

// End finishes the task by the outcome of err: Done with ok when err is nil,
// Fail with the running text otherwise. It returns err, so a call can end
// with `return task.End(err, "...")`.
func (t *Task) End(err error, ok string) error {
	if err != nil {
		t.Fail("")
		return err
	}
	t.Done(ok)
	return nil
}

func (t *Task) end(s Status, text string) {
	u := t.ui
	u.mu.Lock()
	defer u.mu.Unlock()
	if t.ended {
		return
	}
	if text != "" {
		t.text = clean(text)
	}
	if u.task == t {
		u.endTaskLocked(s, "")
		return
	}
	t.ended = true
}

// endTaskLocked replaces the running line by the final one. With -q only
// failures and warnings leave a line.
func (u *UI) endTaskLocked(s Status, text string) {
	t := u.task
	if t == nil {
		return
	}
	if text != "" {
		t.text = text
	}
	t.ended = true
	u.task = nil
	if u.events != nil {
		u.emitLocked(Event{Kind: eventEnd, Status: s.String(), Text: t.text})
		return
	}
	u.clearLocked()
	u.stopTickerLocked()
	// Quiet hides the routine lines, never what went wrong: a failed step
	// and its reason are the one thing a bulk command under -q must show.
	if u.quiet && s != Warning && s != Failed {
		return
	}
	u.stepLocked(s, t.text, Elapsed(u.now().Sub(t.started)))
}

func (u *UI) redrawLocked(t *Task) {
	if u.task != t || !u.live {
		return
	}
	u.clearLocked()
	u.drawLocked()
}

// clearLocked removes the animated line from the terminal.
func (u *UI) clearLocked() {
	if !u.drawn {
		return
	}
	_, _ = u.err.w.Write([]byte("\r\x1b[2K"))
	u.drawn = false
}

// drawLocked paints the animated line unless a prompt holds the cursor.
func (u *UI) drawLocked() {
	t := u.task
	if t == nil || !u.live || u.lineOpen || u.drawn {
		return
	}
	_, _ = u.err.w.Write([]byte("\r" + u.liveLine(t)))
	u.drawn = true
}

// liveLine renders the running line, cut to the terminal width so that it
// never wraps (a wrapped line cannot be redrawn in place). When room is
// short, the detail goes first, then the bar; the text is cut last.
func (u *UI) liveLine(t *Task) string {
	st := u.errStyle
	frames := asciiFrames
	if st.Unicode {
		frames = unicodeFrames
	}
	frame := frames[u.frame%len(frames)]
	width := u.width
	if width <= 0 {
		width = 80
	}
	room := width - 1 - 4 // "  " + frame + " "
	tail := ""
	if elapsed := Elapsed(u.now().Sub(t.started)); elapsed != "" && room-len(elapsed)-2 >= 8 {
		tail = "  " + st.Dim(elapsed)
		room -= 2 + len(elapsed)
	}
	text := t.text
	minText := min(Width(text), 16)
	bar := ""
	if t.total > 0 {
		b := "  " + st.bar(t.done, t.total) + fmt.Sprintf("  %3d%%", percent(t.done, t.total))
		if room-Width(b) >= minText {
			bar = b
			room -= Width(b)
		}
	}
	detail := ""
	if t.detail != "" {
		if left := room - Width(text) - 2; left >= 8 {
			detail = "  " + st.Dim(truncate(t.detail, left, st.Unicode))
			room -= 2 + min(Width(t.detail), left)
		}
	}
	text = truncate(text, max(room, 1), st.Unicode)
	return "  " + st.Cyan(frame) + " " + text + bar + detail + tail
}

func percent(done, total int64) int {
	if total <= 0 {
		return 0
	}
	p := int(done * 100 / total)
	return max(0, min(p, 100))
}

// bar renders a progress bar of barWidth cells: a colored line where color
// is on, blocks on a UTF-8 terminal without color, hashes otherwise.
func (s Style) bar(done, total int64) string {
	filled := barWidth * percent(done, total) / 100
	rest := barWidth - filled
	switch {
	case s.Color && s.Unicode:
		return s.Cyan(strings.Repeat("━", filled)) + s.Dim(strings.Repeat("━", rest))
	case s.Unicode:
		return strings.Repeat("█", filled) + strings.Repeat("░", rest)
	case s.Color:
		return s.Cyan(strings.Repeat("#", filled)) + s.Dim(strings.Repeat("-", rest))
	}
	return "[" + strings.Repeat("#", filled) + strings.Repeat("-", rest) + "]"
}

// startTickerLocked starts the refresh of the animated line.
func (u *UI) startTickerLocked() {
	if u.stopTick != nil || u.tick < 0 {
		return
	}
	stop := make(chan struct{})
	u.stopTick = stop
	go func() {
		ticker := time.NewTicker(u.tick)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
				u.mu.Lock()
				u.frame++
				if u.task != nil {
					u.clearLocked()
					u.drawLocked()
				}
				u.mu.Unlock()
			}
		}
	}()
}

func (u *UI) stopTickerLocked() {
	if u.stopTick != nil {
		close(u.stopTick)
		u.stopTick = nil
	}
}
