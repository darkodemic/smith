package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/darkodemic/smith/internal/ops"
)

const testID = "6ba7b810-9dad-11d1-80b4-00c04fd430c8"

func TestRunThenResumeContinuesIdentityAndSequence(t *testing.T) {
	root := t.TempDir()
	var out bytes.Buffer
	if err := runAgent(context.Background(), runOptions{stateDir: root, sandboxID: testID, interval: 5 * time.Millisecond, maxTicks: 3}, &out); err != nil {
		t.Fatalf("first run: %v", err)
	}
	if !strings.Contains(out.String(), "resume=false") {
		t.Fatalf("banner = %q", out.String())
	}
	st, _ := newState(root, testID)
	m1, seq1, err := st.load()
	if err != nil || seq1 != 4 {
		t.Fatalf("after first run: seq=%d err=%v", seq1, err)
	}
	if err := runAgent(context.Background(), runOptions{stateDir: root, sandboxID: testID, interval: 5 * time.Millisecond, maxTicks: 2}, &out); ops.CategoryOf(err) != ops.CategoryConflict {
		t.Fatalf("second start without --resume must be a conflict, got %v", err)
	}
	out.Reset()
	if err := runAgent(context.Background(), runOptions{stateDir: root, sandboxID: testID, resume: true, interval: 5 * time.Millisecond, maxTicks: 2}, &out); err != nil {
		t.Fatalf("resume: %v", err)
	}
	m2, seq2, err := st.load()
	if err != nil || seq2 != 7 {
		t.Fatalf("after resume: seq=%d err=%v", seq2, err)
	}
	if m1.Identity != m2.Identity || m1.CreatedAt != m2.CreatedAt || m2.Identity != identityFor(testID) {
		t.Fatalf("identity changed across resume: %+v vs %+v", m1, m2)
	}
	if !strings.Contains(out.String(), "resume=true") || !strings.Contains(out.String(), "seq=5") {
		t.Fatalf("resume banner = %q", out.String())
	}
	data, _ := os.ReadFile(st.transcriptPath())
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) != 7 || !strings.Contains(lines[0], `"event":"start"`) || !strings.Contains(lines[4], `"event":"resume"`) {
		t.Fatalf("transcript = %v", lines)
	}
}

func TestStopFlagEndsRunCooperatively(t *testing.T) {
	root := t.TempDir()
	st, _ := newState(root, testID)
	done := make(chan error, 1)
	go func() {
		done <- runAgent(context.Background(), runOptions{stateDir: root, sandboxID: testID, interval: 5 * time.Millisecond}, &bytes.Buffer{})
	}()
	// The agent clears a stop flag left from an earlier run after it
	// writes its state and before it writes its PID, so a stop requested
	// in between is lost: wait for the PID, which says the run loop is
	// next.
	deadline := time.Now().Add(5 * time.Second)
	for st.readPID() == 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if err := cmdStop([]string{"--state-dir", root, "--session-id", testID}); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("run ended with %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("agent did not honour the stop flag")
	}
	if st.stopRequested() {
		t.Fatal("stop flag must be consumed")
	}
	data, _ := os.ReadFile(st.transcriptPath())
	if !strings.Contains(string(data), `"event":"stop"`) {
		t.Fatalf("transcript lacks stop event: %s", data)
	}
	if _, _, err := st.load(); err != nil {
		t.Fatalf("state after stop must validate: %v", err)
	}
}

func TestSignalStopsRun(t *testing.T) {
	root := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- runAgent(ctx, runOptions{stateDir: root, sandboxID: testID, interval: 5 * time.Millisecond}, &bytes.Buffer{})
	}()
	time.Sleep(30 * time.Millisecond)
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("run ended with %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("agent ignored context cancellation")
	}
	st, _ := newState(root, testID)
	if _, _, err := st.load(); err != nil {
		t.Fatalf("state after signal must validate: %v", err)
	}
}

func TestValidateDetectsMissingAndCorruptState(t *testing.T) {
	root := t.TempDir()
	var out, errOut bytes.Buffer
	if code := run(context.Background(), []string{"validate", "--state-dir", root, "--session-id", testID}, &out, &errOut); code != ops.CategoryPrecondition.ExitCode() {
		t.Fatalf("missing state exit = %d, stderr %q", code, errOut.String())
	}
	if !strings.Contains(errOut.String(), "missing") {
		t.Fatalf("stderr = %q", errOut.String())
	}
	if err := runAgent(context.Background(), runOptions{stateDir: root, sandboxID: testID, interval: 5 * time.Millisecond, maxTicks: 2}, &out); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	errOut.Reset()
	if code := run(context.Background(), []string{"validate", "--state-dir", root, "--session-id", testID}, &out, &errOut); code != 0 {
		t.Fatalf("valid state exit = %d, stderr %q", code, errOut.String())
	}
	st, _ := newState(root, testID)
	if err := os.WriteFile(st.counterPath(), []byte("42"), 0o600); err != nil {
		t.Fatal(err)
	}
	errOut.Reset()
	if code := run(context.Background(), []string{"validate", "--state-dir", root, "--session-id", testID}, &out, &errOut); code != ops.CategoryPrecondition.ExitCode() {
		t.Fatalf("counter mismatch exit = %d", code)
	}
	if !strings.Contains(errOut.String(), "counter says 42") {
		t.Fatalf("stderr = %q", errOut.String())
	}
	if err := os.WriteFile(st.transcriptPath(), []byte("{not json\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if code := run(context.Background(), []string{"validate", "--state-dir", root, "--session-id", testID}, &out, &errOut); code != ops.CategoryPrecondition.ExitCode() {
		t.Fatalf("corrupt transcript exit = %d", code)
	}
	if err := os.WriteFile(st.metaPath(), []byte(`{"version":1,"sandbox_id":"other","identity":"x"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if code := run(context.Background(), []string{"validate", "--state-dir", root, "--session-id", testID}, &out, &errOut); code != ops.CategoryPrecondition.ExitCode() {
		t.Fatalf("foreign meta exit = %d", code)
	}
	if err := runAgent(context.Background(), runOptions{stateDir: root, sandboxID: testID, resume: true, interval: 5 * time.Millisecond, maxTicks: 1}, &out); ops.CategoryOf(err) != ops.CategoryPrecondition {
		t.Fatalf("resume over corrupt state must fail with precondition_failed, got %v", err)
	}
}

func TestStatusReportsJSON(t *testing.T) {
	root := t.TempDir()
	var out, errOut bytes.Buffer
	if err := runAgent(context.Background(), runOptions{stateDir: root, sandboxID: testID, interval: 5 * time.Millisecond, maxTicks: 2}, &out); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if code := run(context.Background(), []string{"status", "--state-dir", root, "--session-id", testID}, &out, &errOut); code != 0 {
		t.Fatalf("status exit %d: %s", code, errOut.String())
	}
	var st statusOutput
	if err := json.Unmarshal(out.Bytes(), &st); err != nil {
		t.Fatal(err)
	}
	if st.SandboxID != testID || st.Seq != 3 || !st.Valid || st.Identity != identityFor(testID) || st.PID != 0 {
		t.Fatalf("status = %+v", st)
	}
}

func TestInvalidArguments(t *testing.T) {
	var out, errOut bytes.Buffer
	if code := run(context.Background(), nil, &out, &errOut); code != ops.CategoryInvalidInput.ExitCode() {
		t.Fatalf("no args exit %d", code)
	}
	if code := run(context.Background(), []string{"frob"}, &out, &errOut); code != ops.CategoryInvalidInput.ExitCode() {
		t.Fatalf("unknown subcommand exit %d", code)
	}
	if code := run(context.Background(), []string{"validate", "--state-dir", "/tmp/x", "--session-id", "not-a-uuid"}, &out, &errOut); code != ops.CategoryInvalidInput.ExitCode() {
		t.Fatalf("bad uuid exit %d", code)
	}
	if code := run(context.Background(), []string{"validate", "--state-dir", "../escape", "--session-id", testID}, &out, &errOut); code != ops.CategoryInvalidInput.ExitCode() {
		t.Fatalf("dotdot exit %d", code)
	}
	out.Reset()
	if code := run(context.Background(), []string{"version"}, &out, &errOut); code != 0 || !strings.HasPrefix(out.String(), "smith-fake-agent "+Version) {
		t.Fatalf("version = %d %q", code, out.String())
	}
	if _, err := os.Stat(filepath.Join(t.TempDir(), "unused")); err == nil {
		t.Fatal("unexpected file")
	}
}

// TestRunRecordsTheHandedOverTask: the task file named by --task-file is
// copied into the conversation state so a test can assert delivery.
func TestRunRecordsTheHandedOverTask(t *testing.T) {
	root := t.TempDir()
	taskFile := filepath.Join(t.TempDir(), "task.md")
	if err := os.WriteFile(taskFile, []byte("hello task\nsecond line\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := runAgent(context.Background(), runOptions{stateDir: root, sandboxID: testID, interval: 5 * time.Millisecond, maxTicks: 1, taskFile: taskFile}, &out); err != nil {
		t.Fatalf("run: %v", err)
	}
	st, _ := newState(root, testID)
	data, err := os.ReadFile(st.taskPath())
	if err != nil || string(data) != "hello task\nsecond line\n" {
		t.Fatalf("recorded task = %q %v", data, err)
	}
	if err := runAgent(context.Background(), runOptions{stateDir: root, sandboxID: testID, resume: true, interval: 5 * time.Millisecond, maxTicks: 1}, &out); err != nil {
		t.Fatalf("resume: %v", err)
	}
	if data, _ = os.ReadFile(st.taskPath()); string(data) != "hello task\nsecond line\n" {
		t.Fatal("a resume must keep the recorded task")
	}
	if err := runAgent(context.Background(), runOptions{stateDir: t.TempDir(), sandboxID: testID, interval: 5 * time.Millisecond, maxTicks: 1, taskFile: filepath.Join(root, "missing")}, &out); ops.CategoryOf(err) != ops.CategoryPrecondition {
		t.Fatalf("missing task file = %v", err)
	}
}
