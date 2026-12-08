package main

import (
	"path/filepath"
	"testing"

	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/remote"
)

func TestPinHostUUIDRecordsOnceAndRefusesAnotherWorkstation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "remotes.yaml")
	reg := &remote.Registry{SchemaVersion: remote.SchemaVersion, Remotes: map[string]remote.Remote{}}
	if err := reg.Add("home", remote.Remote{GatewayHost: "ws.example", OperatorUser: "smith-operator", OperatorIdentity: "~/.ssh/id", KnownHostsFile: "~/.ssh/kh"}); err != nil {
		t.Fatal(err)
	}
	if err := reg.Save(path); err != nil {
		t.Fatal(err)
	}
	uuid := "77777777-7777-4777-8777-777777777777"
	if pinned, err := pinHostUUID(path, "home", ""); err != nil || pinned {
		t.Fatalf("empty uuid is ignored: %v %v", pinned, err)
	}
	if pinned, err := pinHostUUID(path, "home", uuid); err != nil || !pinned {
		t.Fatalf("first pin: %v %v", pinned, err)
	}
	loaded, err := remote.Load(path)
	if err != nil || loaded.Remotes["home"].HostUUID != uuid {
		t.Fatalf("pinned registry = %+v %v", loaded, err)
	}
	if pinned, err := pinHostUUID(path, "home", uuid); err != nil || pinned {
		t.Fatalf("same uuid again is no new pin: %v %v", pinned, err)
	}
	pinned, err := pinHostUUID(path, "home", "88888888-8888-4888-8888-888888888888")
	if ops.CategoryOf(err) != ops.CategoryPrecondition || pinned {
		t.Fatalf("another workstation must be refused: %v %v", pinned, err)
	}
	if _, err := pinHostUUID(path, "nope", uuid); err == nil {
		t.Fatal("unknown remote must fail")
	}
}
