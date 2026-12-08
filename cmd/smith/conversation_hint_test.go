package main

import (
	"strings"
	"testing"

	"github.com/darkodemic/smith/internal/controlapi"
	"github.com/darkodemic/smith/internal/sandbox"
	"github.com/darkodemic/smith/internal/store"
)

// An agent stopped before its first turn left no conversation: its next
// start begins one, and neither the hint after the stop nor `smith inspect`
// may say otherwise.
func TestStopHintAndInspectForAnAgentWithoutAConversation(t *testing.T) {
	none := &sandbox.SandboxInfo{Agent: &store.AgentBinding{}}
	known := &sandbox.SandboxInfo{Agent: &store.AgentBinding{NativeSessionID: "c-1"}}
	for _, method := range []string{controlapi.MethodSandboxStop, controlapi.MethodAgentStop} {
		next := lifecycleVerbs(method).next
		if got := next("app", none); len(got) != 1 || !strings.Contains(got[0].What, "a new conversation") || strings.Contains(got[0].What, "same conversation") {
			t.Fatalf("%s without a conversation: %+v", method, got)
		}
		for _, info := range []*sandbox.SandboxInfo{known, nil, {}} {
			if got := next("app", info); len(got) != 1 || !strings.HasSuffix(got[0].What, "same conversation") {
				t.Fatalf("%s with %+v: %+v", method, info, got)
			}
		}
	}
	if got := conversationLine(none.Agent); !strings.HasPrefix(got, "none yet") {
		t.Fatalf("conversation line without a conversation = %q", got)
	}
	if got := conversationLine(known.Agent); got != "c-1" {
		t.Fatalf("conversation line = %q", got)
	}
}
