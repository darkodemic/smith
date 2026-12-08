package backend

import "testing"

func TestNormalizeProfileResolvesAliasesAndRejectsUnknownNames(t *testing.T) {
	cases := []struct {
		in   string
		want Profile
		ok   bool
	}{
		{"", "", true},
		{"container-interactive", ProfileInteractive, true},
		{"container-headless", ProfileHeadless, true},
		{"vm-isolated", ProfileVMIsolated, true},
		{"vm", ProfileVMIsolated, true},
		{"VM", "VM", false},
		{"firecracker", "firecracker", false},
	}
	for _, c := range cases {
		got, ok := NormalizeProfile(c.in)
		if got != c.want || ok != c.ok {
			t.Errorf("NormalizeProfile(%q) = %q, %v; want %q, %v", c.in, got, ok, c.want, c.ok)
		}
	}
}

func TestProfileInteractiveAndBackend(t *testing.T) {
	if !ProfileInteractive.Interactive() || !ProfileVMIsolated.Interactive() || ProfileHeadless.Interactive() {
		t.Fatal("the interactive container and the VM need SSH access material, the headless container does not")
	}
	if ProfileInteractive.Backend() != BackendDocker || ProfileHeadless.Backend() != BackendDocker || ProfileVMIsolated.Backend() != BackendQEMU {
		t.Fatal("container profiles run on the container backend, vm-isolated on the QEMU backend")
	}
}
