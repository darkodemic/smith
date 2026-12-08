//go:build integration

package integration

import (
	"archive/tar"
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/darkodemic/smith/internal/controlapi"
	"github.com/darkodemic/smith/internal/sandbox"
)

// upgradeTag is the derived image the upgrade test moves a sandbox onto. It
// is the headless test image plus a label, so it is a different digest that
// still behaves exactly like the one the sandbox started on.
const upgradeTag = "smith-runtime-headless:p1test-upgrade"

// buildDerivedImage builds upgradeTag from the headless test image so that
// the upgrade has a real second digest to move to.
func buildDerivedImage(t *testing.T, h *harness) string {
	t.Helper()
	dockerfile := "FROM " + headlessTag + "\nLABEL smith.test.upgrade=\"1\"\n"
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	if err := tw.WriteHeader(&tar.Header{Name: "Dockerfile", Mode: 0o600, Size: int64(len(dockerfile))}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write([]byte(dockerfile)); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := h.be.BuildImage(h.ctx, &buf, upgradeTag, nil, nil); err != nil {
		t.Fatalf("build derived image: %v", err)
	}
	// The build returns the bare image id; the sandbox pins what
	// ResolveImage reports, so the test compares against that form.
	digest, err := h.be.ResolveImage(h.ctx, upgradeTag)
	if err != nil {
		t.Fatalf("resolve derived image: %v", err)
	}
	return digest
}

// TestIntegrationM9UpgradeSmokeResume drives the image upgrade flow against
// the development daemon: the preflight reports without touching anything,
// the apply stops the sandbox, writes a backup export, re-points the sandbox
// at a second image and brings it back on the same conversation with its
// volumes intact. A target image that does not exist is refused before the
// sandbox is stopped.
func TestIntegrationM9UpgradeSmokeResume(t *testing.T) {
	h := newHarness(t)
	var created, started sandbox.SandboxInfo
	h.mustCall(controlapi.MethodSandboxCreate, sandbox.CreateRequest{Name: "m9-upg", Adapter: "fake"}, &created)
	h.mustCall(controlapi.MethodSandboxStart, controlapi.StartParams{Name: "m9-upg"}, &started)
	nativeID := started.Agent.NativeSessionID
	fromDigest := started.Sandbox.ImageDigest
	if fromDigest == "" {
		t.Fatal("the sandbox was started without a pinned digest")
	}
	if out, code := h.exec(started, "/bin/sh", "-c", "printf 'MARKER_WORKSPACE\n' > /workspace/keep.txt"); code != 0 {
		t.Fatalf("seed: %s", out)
	}
	counterBefore := counterOf(t, h, started)

	// A target image that does not exist is refused by the preflight, and
	// the running sandbox is not touched.
	if err := h.call(controlapi.MethodSandboxUpgrade,
		controlapi.UpgradeParams{Name: "m9-upg", Image: "smith-runtime-headless:absent", Apply: true}, &sandbox.UpgradeReport{}); err == nil {
		t.Fatal("an upgrade to a missing image must be refused")
	} else if !strings.Contains(err.Error(), "preflight") {
		t.Fatalf("unexpected refusal: %v", err)
	}
	if got := h.inspect("m9-upg"); got.Sandbox.ObservedRuntimeState != "RUNNING" {
		t.Fatalf("the refused upgrade disturbed the sandbox: %s", got.Sandbox.ObservedRuntimeState)
	}

	toDigest := buildDerivedImage(t, h)
	if toDigest == fromDigest {
		t.Fatalf("the derived image has the same digest as the original: %s", toDigest)
	}

	// The preflight reports and changes nothing.
	var plan sandbox.UpgradeReport
	h.mustCall(controlapi.MethodSandboxUpgrade, controlapi.UpgradeParams{Name: "m9-upg", Image: upgradeTag}, &plan)
	if !plan.Ready || plan.Applied || !plan.Changed {
		t.Fatalf("preflight = %+v", plan)
	}
	if plan.ToDigest != toDigest || plan.ConversationBefore != nativeID {
		t.Fatalf("the preflight resolved the wrong target: %+v", plan)
	}
	if got := h.inspect("m9-upg"); got.Sandbox.ImageDigest != fromDigest {
		t.Fatalf("the preflight re-pinned the sandbox: %s", got.Sandbox.ImageDigest)
	}

	// The apply moves the sandbox and proves that it came back.
	var report sandbox.UpgradeReport
	h.mustCall(controlapi.MethodSandboxUpgrade, controlapi.UpgradeParams{Name: "m9-upg", Image: upgradeTag, Apply: true}, &report)
	if !report.Applied || report.RolledBack || report.Failure != "" {
		t.Fatalf("upgrade = %+v", report)
	}
	if !report.Resumed || report.Conversation != nativeID {
		t.Fatalf("the conversation did not continue: %+v", report)
	}
	for _, want := range []string{"stop", "backup", "repoint", "start", "smoke-resume"} {
		found := false
		for _, st := range report.Steps {
			if st.Name == want && st.Status == sandbox.StepDone {
				found = true
			}
		}
		if !found {
			t.Fatalf("step %s did not finish: %+v", want, report.Steps)
		}
	}

	// The backup is a real archive under the daemon's state directory and it
	// carries the sandbox content.
	if !strings.HasPrefix(report.BackupPath, filepath.Join(h.state, "backups")) {
		t.Fatalf("backup outside the state directory: %s", report.BackupPath)
	}
	data, err := os.ReadFile(report.BackupPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "MARKER_WORKSPACE") {
		t.Fatal("the backup does not carry the sandbox content")
	}

	// The sandbox now runs the new image, on the same volumes, and the agent
	// keeps working.
	after := h.inspect("m9-upg")
	if after.Sandbox.ImageRef != upgradeTag || after.Sandbox.ImageDigest != toDigest {
		t.Fatalf("the sandbox was not re-pinned: %s %s", after.Sandbox.ImageRef, after.Sandbox.ImageDigest)
	}
	if after.Sandbox.ObservedRuntimeState != "RUNNING" {
		t.Fatalf("the sandbox did not come back: %s", after.Sandbox.ObservedRuntimeState)
	}
	if after.Run == nil || after.Run.ID == started.Run.ID {
		t.Fatal("the upgrade did not create a new run")
	}
	if out, code := h.exec(after, "/bin/cat", "/workspace/keep.txt"); code != 0 || !strings.Contains(out, "MARKER_WORKSPACE") {
		t.Fatalf("the workspace did not survive the upgrade: %q (%d)", out, code)
	}
	deadline := time.Now().Add(20 * time.Second)
	for counterOf(t, h, after) <= counterBefore {
		if time.Now().After(deadline) {
			t.Fatal("the agent did not continue counting on the new image")
		}
		time.Sleep(500 * time.Millisecond)
	}
}
