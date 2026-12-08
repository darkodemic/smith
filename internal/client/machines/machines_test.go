package machines_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/darkodemic/smith/internal/client"
	"github.com/darkodemic/smith/internal/client/machines"
	"github.com/darkodemic/smith/internal/controlapi"
	"github.com/darkodemic/smith/internal/daemontest"
	"github.com/darkodemic/smith/internal/hcmachines"
	"github.com/darkodemic/smith/internal/herdrmachines"
	"github.com/darkodemic/smith/internal/imagerefresh"
	"github.com/darkodemic/smith/internal/sandbox"
)

// TestLabelsMatchTheImage holds the label names this package reads to the
// ones the image build writes; the client does not link that package.
func TestLabelsMatchTheImage(t *testing.T) {
	if machines.HerdrComponentLabel != imagerefresh.LabelComponentPrefix+"herdr" ||
		machines.HerdrCoreComponentLabel != imagerefresh.LabelComponentPrefix+"herdr-core" {
		t.Fatalf("labels %q and %q do not match the prefix %q", machines.HerdrComponentLabel, machines.HerdrCoreComponentLabel, imagerefresh.LabelComponentPrefix)
	}
}

// TestRuntimeStateMatchesTheDaemon holds the one runtime state this package
// compares against to the daemon's word for it. If they drifted, every
// machine would look like its sandbox did not run and be disabled.
func TestRuntimeStateMatchesTheDaemon(t *testing.T) {
	if machines.RuntimeRunning != string(sandbox.RuntimeRunning) {
		t.Fatalf("running is %q here and %q in the daemon", machines.RuntimeRunning, sandbox.RuntimeRunning)
	}
}

// TestImportsNoDaemon: the sync is client code. It links Unix-only helper
// packages, which is why it is not in internal/client itself, but never
// the daemon, the store, what runs inside a sandbox, or a terminal UI.
func TestImportsNoDaemon(t *testing.T) {
	out, err := exec.Command("go", "list", "-deps", "-f", "{{.ImportPath}}", ".").CombinedOutput()
	if err != nil {
		t.Fatalf("go list: %v\n%s", err, out)
	}
	const module = "github.com/darkodemic/smith"
	// The interface package internal/backend is fine (configuration types
	// refer to it); an implementation under it is not.
	exact := []string{"/internal/daemon", "/internal/sessioninit", "/internal/store", "/internal/sandbox", "/internal/cliout"}
	under := []string{"/internal/daemon/", "/internal/backend/", "/internal/cliout/", "/cmd/"}
	for _, pkg := range strings.Fields(string(out)) {
		rel, ok := strings.CutPrefix(pkg, module)
		if !ok {
			continue
		}
		bad := false
		for _, e := range exact {
			bad = bad || rel == e
		}
		for _, u := range under {
			bad = bad || strings.HasPrefix(rel, u)
		}
		if bad {
			t.Errorf("internal/client/machines links %s, which is not client code", pkg)
		}
	}
}

func noHC() (hcmachines.CLI, string, bool) { return hcmachines.CLI{}, "", false }

// TestSyncFollowsTheLifecycle runs the sync the way a front end does after
// its actions: a started sandbox becomes a machine, a stopped one is
// disabled, a purged one is removed, and the managed ssh_config follows.
func TestSyncFollowsTheLifecycle(t *testing.T) {
	h := daemontest.Start(t)
	herdr := h.NewFakeHerdr(t)
	env := machines.Env{Herdr: herdr.CLI, HC: noHC}
	ctx := context.Background()
	s, err := client.Open(ctx, client.Target{ConfigPath: h.ConfigPath})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	call := func(scope, method string, params any) {
		t.Helper()
		if err := s.Scoped(scope).Call(ctx, method, params, nil, nil, time.Minute); err != nil {
			t.Fatalf("%s: %v", method, err)
		}
	}
	sync := func() *machines.Report {
		t.Helper()
		rep, err := env.Sync(ctx, s, nil, machines.AutoAddTimeout)
		if err != nil {
			t.Fatal(err)
		}
		if len(rep.Failed) > 0 || len(rep.Problems) > 0 {
			t.Fatalf("sync failed: %+v %+v", rep.Failed, rep.Problems)
		}
		return rep
	}
	call("create", controlapi.MethodSandboxCreate, map[string]any{"name": "app", "adapter": "fake"})
	if rep := sync(); len(rep.Applied) != 0 || herdr.State() != "" {
		t.Fatalf("a sandbox that does not run is no machine: %+v %q", rep.Applied, herdr.State())
	}
	call("start", controlapi.MethodSandboxStart, controlapi.StartParams{Name: "app"})
	if rep := sync(); len(rep.Applied) != 1 || rep.Machines != 1 || herdr.State() != "smith-app=app:enabled" {
		t.Fatalf("after start: %+v %q", rep.Applied, herdr.State())
	}
	conf, err := os.ReadFile(filepath.Join(h.Home, ".ssh", "smith.conf"))
	if err != nil || !strings.Contains(string(conf), "Host smith-app\n") {
		t.Fatalf("managed ssh_config after start: %v\n%s", err, conf)
	}
	if rep := sync(); len(rep.Applied) != 0 {
		t.Fatalf("a second sync changes nothing: %+v", rep.Applied)
	}
	call("stop", controlapi.MethodSandboxStop, controlapi.NameParams{Name: "app"})
	if sync(); herdr.State() != "smith-app=app:disabled" {
		t.Fatalf("after stop: %q", herdr.State())
	}
	conf, _ = os.ReadFile(filepath.Join(h.Home, ".ssh", "smith.conf"))
	if strings.Contains(string(conf), "Host smith-app\n") {
		t.Fatalf("the alias of a stopped sandbox stays in the managed ssh_config:\n%s", conf)
	}
	plan, err := client.PurgePlan(ctx, s, "app")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.Destroy(ctx, s.Scoped("purge"), "app", true, plan.SandboxID, nil); err != nil {
		t.Fatal(err)
	}
	if sync(); herdr.State() != "" {
		t.Fatalf("after the purge: %q", herdr.State())
	}
}

// TestSyncRefusesWithoutAClient pins the refusal a front end shows as "not
// set up on this device" rather than as a failure of its action.
func TestSyncRefusesWithoutAClient(t *testing.T) {
	h := daemontest.Start(t)
	env := machines.Env{Herdr: func() (herdrmachines.CLI, string, bool) { return herdrmachines.CLI{}, "", false }, HC: noHC}
	if os.Geteuid() == 0 {
		t.Skip("the sync refuses root first")
	}
	if _, err := env.Prepare(context.Background(), nil, machines.AutoAddTimeout); err == nil || !strings.Contains(err.Error(), "herdr is not installed") {
		t.Fatalf("prepare without a client = %v", err)
	}
	_ = h
}
