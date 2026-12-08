package main

import (
	"strings"
	"testing"
)

// TestNonInteractiveAsksNothing: the global --non-interactive turns every
// question into the error a missing terminal gives (ADR-0030 D4), while the
// same command on a terminal asks.
func TestNonInteractiveAsksNothing(t *testing.T) {
	h := newCLIHarness(t)
	contextSeams(t, t.TempDir(), true)

	_, errOut, _, err := h.execIn("y\n", "--non-interactive", "up", "--no-attach")
	if err == nil || !strings.Contains(err.Error(), "no project is bound") {
		t.Fatalf("up with --non-interactive = %v", err)
	}
	if strings.Contains(errOut, "?") {
		t.Fatalf("a question was asked under --non-interactive:\n%s", errOut)
	}

	bulkFixture(t, h)
	_, _, _, err = h.execIn("y\n", "--non-interactive", "stop", "--all")
	if err == nil || !strings.Contains(err.Error(), "asking is off") || !strings.Contains(err.Error(), "--yes") {
		t.Fatalf("stop --all with --non-interactive = %v", err)
	}
	if got := h.be.CallCount("Stop"); got != 0 {
		t.Fatalf("a refused confirmation reached the backend: %d stop calls", got)
	}
	// The flag is global: install and uninstall accept it where they had
	// their own.
	for _, cmd := range []string{"install", "uninstall"} {
		if _, errOut, _, err := h.execIn("", cmd, "--non-interactive", "--help"); err != nil || strings.Contains(errOut, "unknown flag") {
			t.Fatalf("%s --non-interactive: %v\n%s", cmd, err, errOut)
		}
	}
}
