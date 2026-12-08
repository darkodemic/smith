package sandbox

import (
	"testing"

	"github.com/darkodemic/smith/internal/ops"
)

func TestRuntimeMachineTable(t *testing.T) {
	cases := []struct {
		from RuntimeState
		ev   Event
		to   RuntimeState
		ok   bool
	}{
		{RuntimeNew, EvProvision, RuntimeProvisioning, true},
		{RuntimeProvisioning, EvProvisioned, RuntimeStopped, true},
		{RuntimeProvisioning, EvFail, RuntimeFailed, true},
		{RuntimeStopped, EvStart, RuntimeStarting, true},
		{RuntimeStarting, EvStarted, RuntimeRunning, true},
		{RuntimeRunning, EvPause, RuntimePausing, true},
		{RuntimePausing, EvPaused, RuntimePaused, true},
		{RuntimePaused, EvUnpause, RuntimeRunning, true},
		{RuntimePaused, EvStop, RuntimeStopping, true},
		{RuntimeRunning, EvStop, RuntimeStopping, true},
		{RuntimeStopping, EvStopped, RuntimeStopped, true},
		{RuntimeFailed, EvRecover, RuntimeStopped, true},
		{RuntimeFailed, EvStart, RuntimeStarting, true},
		{RuntimeStopped, EvArchive, RuntimeArchived, true},
		{RuntimeArchived, EvUnarchive, RuntimeStopped, true},
		{RuntimeStopped, EvDelete, RuntimeDeleted, true},
		{RuntimeRunning, EvStart, "", false},
		{RuntimeRunning, EvDelete, "", false},
		{RuntimeStopped, EvStop, "", false},
		{RuntimeDeleted, EvStart, "", false},
		{RuntimeStopped, EvPause, "", false},
	}
	for _, c := range cases {
		got, err := RuntimeMachine.Transition(c.from, c.ev)
		if c.ok {
			if err != nil || got != c.to {
				t.Errorf("%s --%s--> got %s, %v; want %s", c.from, c.ev, got, err, c.to)
			}
			continue
		}
		if err == nil || ops.CategoryOf(err) != ops.CategoryConflict {
			t.Errorf("%s --%s--> expected conflict, got %s, %v", c.from, c.ev, got, err)
		}
	}
	if _, err := RuntimeMachine.Transition(RuntimeState("BOGUS"), EvStart); ops.CategoryOf(err) != ops.CategoryInternal {
		t.Fatalf("unknown state must be internal error, got %v", err)
	}
	if !RuntimeMachine.Known(RuntimeRunning) || RuntimeMachine.Known("SUSPENDED") {
		t.Fatal("SUSPENDED must not be a container runtime state")
	}
}

// The events the lifecycle writes through (T-0017): a launch failure from a
// fresh binding, a stop the agent refused, every start provisioning the
// access again, a lockdown of a binding that never got provisioned.
func TestAgentAndAccessMachinesCoverTheLifecycleWrites(t *testing.T) {
	for _, c := range []struct {
		from AgentState
		ev   Event
		to   AgentState
	}{
		{AgentNone, EvFail, AgentFailed}, {AgentStopped, EvFail, AgentFailed}, {AgentStopping, EvAbort, AgentRunning},
		{AgentStarting, EvStopped, AgentStopped}, {AgentFailed, EvStop, AgentStopping},
	} {
		if got, err := AgentMachine.Transition(c.from, c.ev); err != nil || got != c.to {
			t.Fatalf("agent %s --%s--> %s: got %s, %v", c.from, c.ev, c.to, got, err)
		}
	}
	for _, c := range []struct {
		from AccessState
		ev   Event
		to   AccessState
	}{
		{AccessReady, EvProvision, AccessProvisioning}, {AccessDisabled, EvProvision, AccessProvisioning}, {AccessNone, EvDisable, AccessDisabled},
	} {
		if got, err := AccessMachine.Transition(c.from, c.ev); err != nil || got != c.to {
			t.Fatalf("access %s --%s--> %s: got %s, %v", c.from, c.ev, c.to, got, err)
		}
	}
	if AgentMachine.Can(AgentNone, EvStopped) {
		t.Fatal("nothing to stop on a fresh binding")
	}
}

func TestAgentAndAccessMachines(t *testing.T) {
	if got, err := AgentMachine.Transition(AgentNone, EvStart); err != nil || got != AgentStarting {
		t.Fatalf("agent start: %s %v", got, err)
	}
	if got, err := AgentMachine.Transition(AgentRunning, EvStop); err != nil || got != AgentStopping {
		t.Fatalf("agent stop: %s %v", got, err)
	}
	if got, err := AgentMachine.Transition(AgentStopped, EvStart); err != nil || got != AgentStarting {
		t.Fatalf("agent restart keeps identity: %s %v", got, err)
	}
	if AgentMachine.Can(AgentNone, EvStop) {
		t.Fatal("stopping an agent that never started must be illegal")
	}
	if got, err := AccessMachine.Transition(AccessNone, EvProvision); err != nil || got != AccessProvisioning {
		t.Fatalf("access provision: %s %v", got, err)
	}
	if got, err := AccessMachine.Transition(AccessReady, EvDisable); err != nil || got != AccessDisabled {
		t.Fatalf("access disable: %s %v", got, err)
	}
	if AccessMachine.Can(AccessNone, EvEnable) {
		t.Fatal("disable from none must be illegal")
	}
}
