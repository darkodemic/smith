package uuidx

import "testing"

func TestValidAcceptsOnlyTheCanonicalForm(t *testing.T) {
	const id = "7c468a1f-c944-587d-9d2f-f88f5e263271"
	if !Valid(id) {
		t.Fatalf("%s must be valid", id)
	}
	// Every one of these is a legal UUID for a lenient parser and an illegal
	// Smith identifier, because it would not round trip as a path segment.
	for _, bad := range []string{
		"",
		"7C468A1F-C944-587D-9D2F-F88F5E263271",
		"{7c468a1f-c944-587d-9d2f-f88f5e263271}",
		"urn:uuid:7c468a1f-c944-587d-9d2f-f88f5e263271",
		"7c468a1fc944587d9d2ff88f5e263271",
		"7c468a1f-c944-587d-9d2f-f88f5e263271 ",
		"7c468a1f-c944-587d-9d2f-f88f5e26327",
		"../7c468a1f-c944-587d-9d2f-f88f5e263271",
	} {
		if Valid(bad) {
			t.Errorf("%q must be rejected", bad)
		}
	}
}
