//go:build linux

// These tests run the services against a daemon in this process
// (internal/daemontest), and the daemon is Linux code.

package services

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/darkodemic/smith/internal/client"
	"github.com/darkodemic/smith/internal/controlapi"
	"github.com/darkodemic/smith/internal/daemontest"
)

// recorder collects the events a Core emits.
type recorder struct {
	mu    sync.Mutex
	fleet []FleetSnapshot
	ch    chan FleetSnapshot
}

func newRecorder() *recorder { return &recorder{ch: make(chan FleetSnapshot, 256)} }

func (r *recorder) emit(name string, data any) {
	if name != EventFleet {
		return
	}
	snap := data.(FleetSnapshot)
	r.mu.Lock()
	r.fleet = append(r.fleet, snap)
	r.mu.Unlock()
	select {
	case r.ch <- snap:
	default:
	}
}

// wait returns the first snapshot from now on that ok accepts.
func (r *recorder) wait(t *testing.T, what string, ok func(FleetSnapshot) bool) FleetSnapshot {
	t.Helper()
	deadline := time.After(10 * time.Second)
	for {
		select {
		case snap := <-r.ch:
			if ok(snap) {
				return snap
			}
		case <-deadline:
			t.Fatalf("no snapshot with %s", what)
		}
	}
}

func startCore(t *testing.T, h *daemontest.Harness) (*Core, *recorder) {
	t.Helper()
	rec := newRecorder()
	core := NewCore(Options{ConfigPath: h.ConfigPath, Emit: rec.emit, PollEvery: 20 * time.Millisecond, PollUnreachable: 40 * time.Millisecond})
	core.Start(context.Background())
	t.Cleanup(core.Stop)
	return core, rec
}

func createSandbox(t *testing.T, h *daemontest.Harness, name string) {
	t.Helper()
	s, err := client.Open(context.Background(), client.Target{ConfigPath: h.ConfigPath})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.Call(context.Background(), controlapi.MethodSandboxCreate, map[string]any{"name": name, "adapter": "fake"}, nil, nil, time.Minute); err != nil {
		t.Fatal(err)
	}
}

// TestThePollerPushesTheFleet covers DSK01 on the Go side: the fleet of the
// local daemon arrives as snapshots without the window asking.
func TestThePollerPushesTheFleet(t *testing.T) {
	h := daemontest.Start(t)
	_, rec := startCore(t, h)
	first := rec.wait(t, "a reachable daemon", func(s FleetSnapshot) bool { return s.Target.Reachable })
	if first.Target.Kind != "local" || first.Target.DaemonVersion == "" || first.Stale || len(first.Sandboxes) != 0 {
		t.Fatalf("first snapshot = %+v", first)
	}
	createSandbox(t, h, "demo")
	// sandbox.create records the row as NEW and moves it through
	// PROVISIONING to STOPPED, and the poller can take a snapshot in
	// between: wait for the row to settle, not for its first appearance.
	snap := rec.wait(t, "the new sandbox stopped", func(s FleetSnapshot) bool {
		return len(s.Sandboxes) == 1 && s.Sandboxes[0].Runtime == "STOPPED"
	})
	if row := snap.Sandboxes[0]; row.Name != "demo" || row.Adapter != "fake" || row.Runtime != "STOPPED" || row.Usage != nil {
		t.Fatalf("row = %+v", row)
	}
	if snap.Seq <= first.Seq || snap.TakenAt.IsZero() {
		t.Fatalf("snapshot order: %d then %d", first.Seq, snap.Seq)
	}
}

// TestAStoppedDaemonLeavesStaleRows covers DSK03 on the Go side: when
// smithd goes away the last rows stay, marked as stale, with the reason.
func TestAStoppedDaemonLeavesStaleRows(t *testing.T) {
	h := daemontest.Start(t)
	createSandbox(t, h, "demo")
	_, rec := startCore(t, h)
	rec.wait(t, "the sandbox", func(s FleetSnapshot) bool { return s.Target.Reachable && len(s.Sandboxes) == 1 })
	h.Stop()
	snap := rec.wait(t, "an unreachable daemon", func(s FleetSnapshot) bool { return !s.Target.Reachable })
	if !snap.Stale || len(snap.Sandboxes) != 1 || snap.Target.Problem == nil || snap.Target.Problem.Message == "" {
		t.Fatalf("snapshot after the stop = %+v (problem %+v)", snap, snap.Target.Problem)
	}
}

// TestAHiddenWindowIsNotPolledFor pins the pause: no snapshot is taken
// while the window is hidden, and showing it polls at once.
func TestAHiddenWindowIsNotPolledFor(t *testing.T) {
	h := daemontest.Start(t)
	core, rec := startCore(t, h)
	rec.wait(t, "a first snapshot", func(s FleetSnapshot) bool { return s.Target.Reachable })
	core.SetVisible(false)
	time.Sleep(100 * time.Millisecond)
	before := core.Snapshot().Seq
	time.Sleep(200 * time.Millisecond)
	if after := core.Snapshot().Seq; after != before {
		t.Fatalf("polled while hidden: %d then %d", before, after)
	}
	core.SetVisible(true)
	rec.wait(t, "a snapshot after showing", func(s FleetSnapshot) bool { return s.Seq > before })
}

func TestInspectLogsAndHost(t *testing.T) {
	h := daemontest.Start(t)
	createSandbox(t, h, "demo")
	core, rec := startCore(t, h)
	rec.wait(t, "a first snapshot", func(s FleetSnapshot) bool { return s.Target.Reachable })
	fleet, host := NewFleet(core), NewHost(core, nil)

	d, err := fleet.Inspect("demo")
	if err != nil {
		t.Fatal(err)
	}
	if d.Name != "demo" || d.ImageRef != daemontest.Image || d.Agent == nil || d.Agent.Adapter != "fake" || len(d.Volumes) == 0 || d.Repos == nil || d.Warnings == nil {
		t.Fatalf("details = %+v", d)
	}
	_, err = fleet.Inspect("nope")
	var e *Error
	if !asError(err, &e) || e.Problem.Category != "not_found" {
		t.Fatalf("inspect of a missing sandbox = %v", err)
	}
	if _, err := fleet.Logs("demo"); !asError(err, &e) || e.Problem.Category != "precondition_failed" || e.Problem.Remediation == "" {
		t.Fatalf("logs of a sandbox that never ran = %v", err)
	}
	info, err := host.Info()
	if err != nil {
		t.Fatal(err)
	}
	if info.Version == "" || len(info.Backends) == 0 || info.ConfigPath != h.ConfigPath || info.Target.Kind != "local" || (info.Image == nil && info.ImageProblem == nil) {
		t.Fatalf("host info = %+v", info)
	}
}

func asError(err error, target **Error) bool {
	e, ok := err.(*Error)
	if ok {
		*target = e
	}
	return ok
}

// TestADeviceWithoutADaemonSaysItIsAClient covers the half of DSK17 and
// DSK18 that needs no Mac and no Windows machine: there the application
// does not wait for a local daemon that cannot exist, it says what the
// device is and where to go.
func TestADeviceWithoutADaemonSaysItIsAClient(t *testing.T) {
	h := daemontest.Start(t)
	setHostOS("darwin")
	t.Cleanup(func() { setHostOS("linux") })
	c := NewCore(Options{ConfigPath: h.ConfigPath})
	snap := c.poll(context.Background())
	if p := snap.Target.Problem; snap.Target.Reachable || !snap.Target.ClientOnly || p == nil || p.Category != "unsupported" || !strings.Contains(p.Remediation, "Remotes") {
		t.Fatalf("the target on a Mac without a remote = %+v", snap.Target)
	}
	// No call of a screen dials the local daemon either.
	if _, err := NewProjects(c, nil).List(); err == nil || problem(t, err).Category != "unsupported" {
		t.Fatalf("a screen call on a Mac without a remote = %v", err)
	}
	// On Linux the flag is never set, whatever the daemon answers.
	setHostOS("linux")
	if snap := c.poll(context.Background()); snap.Target.ClientOnly || !snap.Target.Reachable {
		t.Fatalf("the target on Linux = %+v", snap.Target)
	}
	if len(snap.Sandboxes) != 0 {
		t.Fatalf("rows of a daemon that was not asked: %+v", snap.Sandboxes)
	}
}

// TestRowsDoNotSurviveATargetChange: when the person moves to another
// daemon and that one does not answer, the rows of the previous one must
// not stay on the screen under the new name.
func TestRowsDoNotSurviveATargetChange(t *testing.T) {
	h := daemontest.Start(t)
	createSandbox(t, h, "demo")
	_, rec := startCore(t, h)
	rec.wait(t, "the local sandbox", func(s FleetSnapshot) bool { return s.Target.Reachable && len(s.Sandboxes) == 1 })

	// A registered remote whose ssh fails at once, chosen for this device.
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "ssh"), []byte("#!/bin/sh\nexit 255\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	registry := "schema_version: 1\ncurrent: devbox\nremotes:\n  devbox:\n    gateway_host: devbox.invalid\n    operator_user: smith-operator\n" +
		"    operator_identity: ~/.ssh/id_ed25519_smith_admin\n    known_hosts_file: ~/.ssh/smith_known_hosts\n"
	if err := os.MkdirAll(filepath.Dir(os.Getenv("SMITH_REMOTES")), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(os.Getenv("SMITH_REMOTES"), []byte(registry), 0o600); err != nil {
		t.Fatal(err)
	}
	snap := rec.wait(t, "the remote as the target", func(s FleetSnapshot) bool { return s.Target.Name == "devbox" })
	if snap.Target.Kind != "remote" || snap.Target.Reachable || len(snap.Sandboxes) != 0 || snap.Stale || !snap.TakenAt.IsZero() {
		t.Fatalf("snapshot after the move to an unreachable remote = %+v", snap)
	}
	if snap.Target.Problem == nil {
		t.Fatal("an unreachable remote has no reason")
	}
}
