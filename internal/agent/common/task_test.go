package common

import (
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/darkodemic/smith/internal/agent"
)

func TestTaskPromptFitsArgvOrPointsAtTheFile(t *testing.T) {
	s := agent.Spec{Task: "Fix the flaky test.\nIt lives in \"pkg/x\".\n", TaskPath: "/home/dev/.smith/task.md"}
	if got := TaskPrompt(s); got != s.Task {
		t.Fatalf("short task travels verbatim: %q", got)
	}
	if got := TaskPrompt(agent.Spec{}); got != "" {
		t.Fatalf("no task, no prompt: %q", got)
	}
	s.Task = "-rf everything"
	if got := TaskPrompt(s); got != " -rf everything" {
		t.Fatalf("dash-prefixed task = %q", got)
	}
	s.Task = strings.Repeat("t", MaxInlineTaskBytes+1)
	if got := TaskPrompt(s); !strings.Contains(got, s.TaskPath) || len(got) > 200 {
		t.Fatalf("long task must point at the file: %q", got)
	}
	// The size that counts is the JSON one: a task of angle brackets is six
	// times its length in the launch document.
	s.Task = strings.Repeat("<", MaxInlineTaskBytes/4)
	if got := TaskPrompt(s); !strings.Contains(got, s.TaskPath) {
		t.Fatalf("a task that fits raw but not encoded must point at the file: %d bytes", len(got))
	}
	s.TaskPath = ""
	s.Task = strings.Repeat("t", MaxInlineTaskBytes+1)
	if got := TaskPrompt(s); EncodedLen(got) > MaxInlineTaskBytes || len(got) < MaxInlineTaskBytes-8 {
		t.Fatalf("long task without a file is truncated to the encoded size: %d", len(got))
	}
	s.Task = strings.Repeat("ž<", MaxInlineTaskBytes)
	if got := TaskPrompt(s); EncodedLen(got) > MaxInlineTaskBytes || !utf8.ValidString(got) {
		t.Fatalf("truncation keeps the text valid and within the encoded size: %d", EncodedLen(got))
	}
}

func TestPromptArg(t *testing.T) {
	if PromptArg("continue") != "continue" || PromptArg("--help") != " --help" || PromptArg("") != "" {
		t.Fatal("PromptArg")
	}
}
