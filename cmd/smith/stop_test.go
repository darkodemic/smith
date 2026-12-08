package main

import (
	"context"
	"strings"
	"testing"

	"github.com/darkodemic/smith/internal/sessioninit"
)

func TestStopNotesAKilledRuntime(t *testing.T) {
	h := newCLIHarness(t)
	h.mustRun("create", "demo", "--agent", "fake")
	h.mustRun("start", "demo")
	refs, err := h.be.ListRuntimes(context.Background())
	if err != nil || len(refs) != 1 {
		t.Fatalf("runtimes = %v %v", refs, err)
	}
	// The daemon's stop reports success after it escalated to SIGKILL, so
	// the kill shows only in the exit code of PID 1.
	h.be.Runtime(refs[0].ID).Status.ExitCode = 137
	killed := h.mustRunAll("stop", "demo")
	for _, want := range []string{"✓ stopped demo", "! the runtime did not stop within the grace period and was killed (exit code 137)", "smith logs demo"} {
		if !strings.Contains(killed, want) {
			t.Fatalf("stop after a kill lacks %q:\n%s", want, killed)
		}
	}
	// A new runtime that exits with 0 stops without a note.
	h.mustRun("start", "demo")
	clean := h.mustRunAll("stop", "demo")
	if !strings.Contains(clean, "✓ stopped demo") || strings.Contains(clean, "was killed") || strings.Contains(clean, "not clean") {
		t.Fatalf("clean stop:\n%s", clean)
	}
}

func TestStopNotesAServiceTheSupervisorKilled(t *testing.T) {
	h := newCLIHarness(t)
	h.mustRun("create", "demo", "--agent", "fake")
	h.mustRun("start", "demo")
	refs, err := h.be.ListRuntimes(context.Background())
	if err != nil || len(refs) != 1 {
		t.Fatalf("runtimes = %v %v", refs, err)
	}
	// A service inside the runtime ignored its stop signal; the supervisor
	// killed it and exited with ExitServiceKilled (T-0029).
	h.be.Runtime(refs[0].ID).Status.ExitCode = sessioninit.ExitServiceKilled
	out := h.mustRunAll("stop", "demo")
	for _, want := range []string{"✓ stopped demo", "! a service inside the runtime ignored the stop signal and the supervisor had to kill it (exit code 3)", "smith logs demo"} {
		if !strings.Contains(out, want) {
			t.Fatalf("stop after a supervisor kill lacks %q:\n%s", want, out)
		}
	}
}
