package hostid

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/darkodemic/smith/internal/access"
	"github.com/darkodemic/smith/internal/ops"
)

func TestDeriveIsStableAndOpaque(t *testing.T) {
	a := Derive("machine-id:abc")
	if a != Derive("machine-id:abc") || a == Derive("machine-id:abd") {
		t.Fatalf("derive not stable or not distinct: %s", a)
	}
	if !access.ValidUUID(a) {
		t.Fatalf("not a uuid: %s", a)
	}
	if got := FromMachineID(); !access.ValidUUID(got) || got != FromMachineID() {
		t.Fatalf("FromMachineID = %s", got)
	}
}

func TestLoadPinsTheHostUUIDInTheStateDir(t *testing.T) {
	dir := t.TempDir()
	first, err := Load(dir)
	if err != nil || !access.ValidUUID(first) {
		t.Fatalf("Load = %q %v", first, err)
	}
	again, err := Load(dir)
	if err != nil || again != first {
		t.Fatalf("second Load = %q %v", again, err)
	}
	// A recorded value wins over whatever the machine would derive now.
	pinned := "12345678-1234-4123-8123-123456789abc"
	if err := os.WriteFile(filepath.Join(dir, FileName), []byte(pinned+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got, err := Load(dir); err != nil || got != pinned {
		t.Fatalf("Load after pin = %q %v", got, err)
	}
	if err := os.WriteFile(filepath.Join(dir, FileName), []byte("garbage\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(dir); ops.CategoryOf(err) != ops.CategoryPrecondition {
		t.Fatalf("corrupt file must be precondition_failed, got %v", err)
	}
}
