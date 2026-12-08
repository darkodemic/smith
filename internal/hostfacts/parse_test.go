package hostfacts

import (
	"strings"
	"testing"
)

func TestParseGroupMembers(t *testing.T) {
	members := ParseGroupMembers("root:x:0:\nkvm:x:992:smith-runtime,alice\ndocker:x:963:alice\nbroken\n")
	if strings.Join(members["kvm"], ",") != "smith-runtime,alice" || len(members["root"]) != 0 || len(members["docker"]) != 1 {
		t.Fatalf("members = %v", members)
	}
	f := &Facts{GroupMembers: members}
	if !f.IsMember("smith-runtime", "kvm") || f.IsMember("smith-runtime", "docker") || f.IsMember("x", "nogroup") {
		t.Fatal("IsMember")
	}
}
