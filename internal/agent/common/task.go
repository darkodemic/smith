package common

import (
	"encoding/json"
	"strings"
	"unicode/utf8"

	"github.com/darkodemic/smith/internal/agent"
)

// MaxInlineTaskBytes bounds the task text that travels verbatim as the
// initial prompt argument, measured as JSON, which is how it sits in the
// staged launch document (a `<` is six bytes there, a newline two). Above
// it the prompt points at the task file: the whole document is bounded
// (sessioninit.MaxLaunchBytes, 64 KiB) and shares that room with the
// environment and the settings snapshot, and the kernel bounds one argv
// string at 128 KiB, so a long task cannot ride in argv at all, and the
// file is where the sandbox service put the full text.
const MaxInlineTaskBytes = 16 << 10

// EncodedLen is the size of text inside the launch document.
func EncodedLen(text string) int {
	b, err := json.Marshal(text)
	if err != nil {
		return len(text) * 6
	}
	return len(b)
}

// TruncateEncoded cuts text, on a rune boundary, so that it encodes to at
// most max bytes.
func TruncateEncoded(text string, max int) string {
	lo, hi := 0, len(text)
	for lo < hi {
		mid := (lo + hi + 1) / 2
		for mid < len(text) && !utf8.RuneStart(text[mid]) {
			mid++
		}
		if mid > hi {
			mid = hi
		}
		if EncodedLen(text[:mid]) <= max {
			lo = mid
		} else {
			hi = mid - 1
			for hi > lo && !utf8.RuneStart(text[hi]) {
				hi--
			}
		}
	}
	return text[:lo]
}

// TaskPrompt renders the initial prompt for a task (ADR-0015 Decision 3):
// the text itself when it fits in argv, otherwise a short pointer at the
// task file. The result is safe as a positional argument (PromptArg). Both
// real adapters start a new conversation with it; the text goes through the
// root-staged launch document and exec, never through a shell line, so
// newlines and quotes need no escaping.
func TaskPrompt(spec agent.Spec) string {
	if spec.Task == "" {
		return ""
	}
	text := spec.Task
	if EncodedLen(text) > MaxInlineTaskBytes {
		if spec.TaskPath == "" {
			text = TruncateEncoded(text, MaxInlineTaskBytes)
		} else {
			text = "Your task is in the file " + spec.TaskPath + ". Read it in full and carry it out."
		}
	}
	return PromptArg(text)
}

// PromptArg makes a prompt safe as a CLI positional argument: a text that
// starts with a dash gets a leading space so the CLI cannot read it as a
// flag; a prompt is whitespace-insensitive at its start.
func PromptArg(prompt string) string {
	if strings.HasPrefix(prompt, "-") {
		return " " + prompt
	}
	return prompt
}
