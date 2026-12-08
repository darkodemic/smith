//go:build integration

package integration

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/darkodemic/smith/internal/agentsetup"
	"github.com/darkodemic/smith/internal/agentsetup/collect"
	"github.com/darkodemic/smith/internal/controlapi"
	"github.com/darkodemic/smith/internal/sandbox"
)

// publishSetup collects a manifest over a fixture home and publishes it
// through the control channel the way `smith setup push` does.
func publishSetup(t *testing.T, h *harness, home string, m *agentsetup.Manifest) string {
	t.Helper()
	res, err := collect.Collect(m, collect.Options{Home: home})
	if err != nil {
		t.Fatalf("collect: %v", err)
	}
	revJSON, err := json.Marshal(res.Revision)
	if err != nil {
		t.Fatal(err)
	}
	params := controlapi.SetupPublishParams{Origin: "client-integration-test", Mode: m.Mode, Revision: revJSON}
	var begin agentsetup.BeginResult
	h.mustCall(controlapi.MethodSetupPublishBegin, params, &begin)
	var pieces []controlapi.SetupBlobPiece
	for _, sum := range begin.Missing {
		data, err := collect.ReadBlob(res.Blobs[sum], sum)
		if err != nil {
			t.Fatal(err)
		}
		pieces = append(pieces, controlapi.SetupBlobPiece{SHA256: sum, Size: int64(len(data)), Data: data})
	}
	if len(pieces) > 0 {
		var progress []agentsetup.BlobProgress
		h.mustCall(controlapi.MethodSetupBlobPut, controlapi.SetupBlobParams{Pieces: pieces}, &progress)
	}
	var commit agentsetup.CommitResult
	h.mustCall(controlapi.MethodSetupPublishCommit, params, &commit)
	return commit.RevisionID
}

// TestIntegrationM14cSetupMountAndHomeLinks drives ADR-0025 D4 against the
// real runtime: a published setup appears read-only at /opt/smith/setup, its
// include entries are linked under the sandbox home, and a new revision is
// visible in the running sandbox without a restart.
func TestIntegrationM14cSetupMountAndHomeLinks(t *testing.T) {
	h := newHarness(t)
	home := t.TempDir()
	writeFixture(t, home, ".agents/AGENTS.md", "rules v1\n")
	writeFixture(t, home, ".agents/skills/demo/SKILL.md", "---\nname: demo\n---\n")
	m := &agentsetup.Manifest{SchemaVersion: 1, Kind: agentsetup.KindSetup, Name: "personal", Mode: agentsetup.ModeSync, Include: []string{"~/.agents"}}
	if err := m.Validate(); err != nil {
		t.Fatal(err)
	}
	rev1 := publishSetup(t, h, home, m)

	var created, started sandbox.SandboxInfo
	h.mustCall(controlapi.MethodSandboxCreate, sandbox.CreateRequest{Name: "m14c-demo", Adapter: "fake", Setup: "personal"}, &created)
	if created.Setup == nil || created.Setup.Setup != "personal" || created.Setup.Source != sandbox.SetupFromFlag {
		t.Fatalf("setup after create = %+v", created.Setup)
	}
	h.mustCall(controlapi.MethodSandboxStart, controlapi.StartParams{Name: "m14c-demo"}, &started)
	if started.Setup == nil || started.Setup.Applied != rev1 {
		t.Fatalf("setup after start = %+v", started.Setup)
	}
	if out, code := h.exec(started, "/bin/cat", agentsetup.MountPath+"/home/.agents/AGENTS.md"); code != 0 || out != "rules v1" {
		t.Fatalf("mounted file = %d %q", code, out)
	}
	if out, code := h.exec(started, "/bin/sh", "-c", "readlink /home/dev/.agents && cat /home/dev/.agents/skills/demo/SKILL.md"); code != 0 ||
		!strings.HasPrefix(out, agentsetup.MountPath+"/home/.agents\n") || !strings.Contains(out, "name: demo") {
		t.Fatalf("home link = %d %q", code, out)
	}
	if _, code := h.exec(started, "/bin/sh", "-c", "echo x > "+agentsetup.MountPath+"/home/.agents/AGENTS.md"); code == 0 {
		t.Fatal("the sandbox could write into its setup")
	}

	// A new revision reaches the running sandbox without a restart.
	if err := os.WriteFile(filepath.Join(home, ".agents", "AGENTS.md"), []byte("rules v2\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	writeFixture(t, home, ".agents/skills/second/SKILL.md", "---\nname: second\n---\n")
	publishSetup(t, h, home, m)
	if out, code := h.exec(started, "/bin/sh", "-c", "cat /home/dev/.agents/AGENTS.md /home/dev/.agents/skills/second/SKILL.md"); code != 0 ||
		!strings.Contains(out, "rules v2") || !strings.Contains(out, "name: second") {
		t.Fatalf("after a new revision = %d %q", code, out)
	}

	// A sandbox with its own ~/.agents keeps it and reports the conflict.
	var other, otherStarted sandbox.SandboxInfo
	h.mustCall(controlapi.MethodSandboxCreate, sandbox.CreateRequest{Name: "m14c-own", Adapter: "fake"}, &other)
	h.mustCall(controlapi.MethodSandboxStart, controlapi.StartParams{Name: "m14c-own", NoAgent: true}, &otherStarted)
	if out, code := h.exec(otherStarted, "/bin/sh", "-c", "mkdir -p /home/dev/.agents && echo mine > /home/dev/.agents/AGENTS.md"); code != 0 {
		t.Fatalf("own file: %d %s", code, out)
	}
	var bound sandbox.SetupInfo
	h.mustCall(controlapi.MethodSetupBind, controlapi.SetupBindParams{Sandbox: "m14c-own", Setup: "personal"}, &bound)
	var stopped, restarted sandbox.SandboxInfo
	h.mustCall(controlapi.MethodSandboxStop, controlapi.NameParams{Name: "m14c-own"}, &stopped)
	h.mustCall(controlapi.MethodSandboxStart, controlapi.StartParams{Name: "m14c-own", NoAgent: true}, &restarted)
	if out, _ := h.exec(restarted, "/bin/cat", "/home/dev/.agents/AGENTS.md"); out != "mine" {
		t.Fatalf("the sandbox's own file was replaced: %q", out)
	}
	if restarted.Setup == nil || strings.Join(restarted.Setup.HomeConflicts, ",") != ".agents" {
		t.Fatalf("conflict not reported: %+v", restarted.Setup)
	}
	if out, code := h.exec(restarted, "/bin/cat", agentsetup.MountPath+"/home/.agents/AGENTS.md"); code != 0 || out != "rules v2" {
		t.Fatalf("mount of the rebound sandbox = %d %q", code, out)
	}
}

// writeFixture writes one file of a synthetic home directory.
func writeFixture(t *testing.T, root, rel, content string) {
	t.Helper()
	p := filepath.Join(root, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}
