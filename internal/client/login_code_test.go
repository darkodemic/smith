package client

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// readsOneCode is a `claude` that reads one code and ends at once, as a
// login does that takes the code and finishes.
const readsOneCode = "#!/bin/sh\nread code || exit 3\n"

// endsAtOnce is a `claude` that ends without reading anything.
const endsAtOnce = "#!/bin/sh\nexit 0\n"

func standIn(t *testing.T, script string) func(string) (string, error) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "claude")
	if err := os.WriteFile(path, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())
	return func(string) (string, error) { return path, nil }
}

// TestACodeReadBeforeTheCommandEndedIsSent replays the order that failed
// in CI: the command reads the code and ends before the writer reports
// the write. The code was taken, so sending it is no error.
func TestACodeReadBeforeTheCommandEndedIsSent(t *testing.T) {
	l, err := StartAgentLogin(LoginRequest{Kind: KindClaudeSubscription}, standIn(t, readsOneCode))
	if err != nil {
		t.Fatal(err)
	}
	defer l.Cancel()
	afterCodeWrite = func() { <-l.exited }
	t.Cleanup(func() { afterCodeWrite = func() {} })
	if err := l.SendCode("the-code"); err != nil {
		t.Fatalf("a code the command read = %v", err)
	}
}

// TestACodeForACommandThatEndedIsRefused: a command that ended without
// reading does not take a code.
func TestACodeForACommandThatEndedIsRefused(t *testing.T) {
	l, err := StartAgentLogin(LoginRequest{Kind: KindClaudeSubscription}, standIn(t, endsAtOnce))
	if err != nil {
		t.Fatal(err)
	}
	defer l.Cancel()
	select {
	case <-l.exited:
	case <-time.After(5 * time.Second):
		t.Fatal("the stand-in did not end")
	}
	if err := l.SendCode("the-code"); err == nil {
		t.Fatal("a code was sent to a command that had ended")
	}
}
