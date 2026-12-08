package sandbox

import (
	"encoding/json"

	"github.com/darkodemic/smith/internal/store"
)

// LaunchNotes are facts of a launch the operator should see in `smith
// inspect` without reading the daemon's log, recorded in the agent
// binding's launch config next to StartModel.
type LaunchNotes struct {
	// Managed are the managed files of the image whose presence the
	// adapter noted (agent.ManagedGuard, T-0026), path to note.
	Managed map[string]string `json:"managed_notes,omitempty"`
}

// record adds the notes to a launch config document and returns it.
func (n LaunchNotes) record(doc map[string]any) map[string]any {
	if len(n.Managed) > 0 {
		doc["managed_notes"] = n.Managed
	}
	return doc
}

// RecordedLaunchNotes reads the notes of the last launch from a binding's
// launch config; zero when none were recorded.
func RecordedLaunchNotes(binding *store.AgentBinding) LaunchNotes {
	var n LaunchNotes
	if binding == nil || len(binding.LaunchConfig) == 0 {
		return n
	}
	_ = json.Unmarshal(binding.LaunchConfig, &n)
	return n
}
