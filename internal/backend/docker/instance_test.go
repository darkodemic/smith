package docker

import "testing"

// Every container and volume listing asks for this instance's id and
// nothing else: the legacy value of 2026-10-24 is counted for doctor, not
// listed (T-0019).
func TestInstanceLabelsCarryOnlyThisInstance(t *testing.T) {
	const id = "75efb5e7-b35c-5e88-a210-05c0aed1361a"
	got := instanceLabels(id, map[string]string{LabelRole: RoleSandbox})
	if len(got) != 2 || got[LabelInstance] != id || got[LabelRole] != RoleSandbox {
		t.Fatalf("labels = %v", got)
	}
	if got := instanceLabels(id, nil); len(got) != 1 || got[LabelInstance] != id {
		t.Fatalf("labels without extras = %v", got)
	}
}
