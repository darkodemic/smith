//go:build integration

package integration

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/darkodemic/smith/internal/controlapi"
	"github.com/darkodemic/smith/internal/imagerefresh"
	"github.com/darkodemic/smith/internal/sandbox"
	"github.com/darkodemic/smith/internal/toolsgen"
)

// fakeTool writes a stand-in executable for a tools generation.
func fakeTool(t *testing.T, dir, component, version string) *imagerefresh.Release {
	t.Helper()
	p := filepath.Join(dir, component+"-"+version)
	if err := os.WriteFile(p, []byte("#!/bin/sh\necho fake "+component+" "+version+"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	return &imagerefresh.Release{Component: component, Version: version, Binary: p, BinarySHA256: "fake-" + component + "-" + version, Verified: "test"}
}

func toolsGeneration(t *testing.T, state, src, version string) toolsgen.Result {
	t.Helper()
	rels := map[string]*imagerefresh.Release{
		imagerefresh.ClaudeCode: fakeTool(t, src, imagerefresh.ClaudeCode, version),
		imagerefresh.CodexCLI:   fakeTool(t, src, imagerefresh.CodexCLI, version),
		imagerefresh.Herdr:      fakeTool(t, src, imagerefresh.Herdr, version),
	}
	res, err := toolsgen.Build(filepath.Join(state, "tools"), rels, time.Now())
	if err != nil || !res.Built {
		t.Fatalf("tools generation: %+v, %v", res, err)
	}
	return res
}

// TestIntegrationVMToolsGenerationFollowsRestart is the T1 VM branch of
// ADR-0037 D7: a guest sees the current tools generation through
// /opt/smith-tools and the image's /usr/local/bin links, keeps it while it
// runs, and gets the next generation at its next start.
func TestIntegrationVMToolsGenerationFollowsRestart(t *testing.T) {
	h := newHarnessWith(t, harnessOptions{vm: true})
	src := t.TempDir()
	first := toolsGeneration(t, h.state, src, "1.0")

	var created sandbox.SandboxInfo
	h.mustCall(controlapi.MethodSandboxCreate, sandbox.CreateRequest{Name: "vm-tools", Adapter: "fake"}, &created)
	var started sandbox.SandboxInfo
	h.mustCall(controlapi.MethodSandboxStart, controlapi.StartParams{Name: "vm-tools", NoAgent: true}, &started)
	out, code := h.exec(started, "sh", "-c", "claude --version && codex --version && herdr --version && readlink /usr/local/bin/claude && cat /opt/smith-tools/manifest.json")
	if code != 0 || !strings.Contains(out, "fake claude-code 1.0") || !strings.Contains(out, "fake herdr 1.0") || !strings.Contains(out, "/opt/smith-tools/claude") || !strings.Contains(out, `"generation": "`+first.Generation+`"`) {
		t.Fatalf("first generation in the guest = %d %q", code, out)
	}
	// A new generation while the guest runs: the guest keeps its own.
	second := toolsGeneration(t, h.state, src, "2.0")
	if out, _ := h.exec(started, "claude", "--version"); !strings.Contains(out, "1.0") {
		t.Fatalf("a running guest must keep its generation, got %q", out)
	}
	// The generation in use survives a prune; after the restart the guest
	// has the new one and the old one is no longer in use.
	removed, err := toolsgen.Prune(filepath.Join(h.state, "tools"), 0, func(g string) bool { return h.vm.ToolsInUse()[g] })
	if err != nil || len(removed) != 0 {
		t.Fatalf("prune with a live guest removed %v, %v", removed, err)
	}
	h.mustCall(controlapi.MethodSandboxStop, controlapi.NameParams{Name: "vm-tools"}, &sandbox.SandboxInfo{})
	var again sandbox.SandboxInfo
	h.mustCall(controlapi.MethodSandboxStart, controlapi.StartParams{Name: "vm-tools", NoAgent: true}, &again)
	if out, _ := h.exec(again, "sh", "-c", "claude --version && cat /opt/smith-tools/manifest.json"); !strings.Contains(out, "fake claude-code 2.0") || !strings.Contains(out, `"generation": "`+second.Generation+`"`) {
		t.Fatalf("after restart = %q", out)
	}
	removed, err = toolsgen.Prune(filepath.Join(h.state, "tools"), 0, func(g string) bool { return h.vm.ToolsInUse()[g] })
	if err != nil || len(removed) != 1 || removed[0] != first.Generation {
		t.Fatalf("prune after restart removed %v, %v", removed, err)
	}
}
