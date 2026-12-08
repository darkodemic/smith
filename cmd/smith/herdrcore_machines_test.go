package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/darkodemic/smith/internal/hcmachines"
	"github.com/darkodemic/smith/internal/herdrmachines"
)

// fakeHC is an in-memory herdr-core client behind the `hc machine` commands
// the sync runs. Like herdr-core 0.1.21 it knows a machine by the id of the
// core at the other end, refuses a second add of the same core and a name
// that is taken, and removes by name. An add checks that the target
// resolves through the managed ssh_config, the way ssh resolves it.
type fakeHC struct {
	t        *testing.T
	home     string
	version  string
	machines []hcmachines.Machine
	calls    []string
	// generation counts the sandboxes that lived behind a target: one
	// created again has another core, and so another id.
	generation map[string]int
	// addErr, when set, is what every add fails with.
	addErr error
}

func installFakeHC(t *testing.T, h *cliHarness, seed ...hcmachines.Machine) *fakeHC {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("the hc machines belong to the operator's account; the sync refuses root")
	}
	f := &fakeHC{t: t, home: h.home, version: "0.1.21", machines: seed, generation: map[string]int{}}
	old := herdrCoreCLI
	herdrCoreCLI = func() (hcmachines.CLI, string, bool) {
		return hcmachines.CLI{Path: "/opt/hc/bin/hc", Run: f.run}, f.version, true
	}
	t.Cleanup(func() { herdrCoreCLI = old })
	return f
}

func (f *fakeHC) run(_ context.Context, argv []string) ([]byte, error) {
	f.calls = append(f.calls, strings.Join(argv[1:], " "))
	args := argv[2:]
	switch args[0] {
	case "ls":
		return json.Marshal(map[string]any{"machines": f.machines})
	case "add":
		if f.addErr != nil {
			return nil, f.addErr
		}
		target, name := args[1], args[3]
		conf, _ := os.ReadFile(filepath.Join(f.home, ".ssh", "smith.conf"))
		if !strings.Contains(string(conf), "Host "+target+"\n") {
			return nil, errors.New("ssh: Could not resolve hostname " + target)
		}
		id := fmt.Sprintf("core-%s-%d", target, f.generation[target])
		for _, m := range f.machines {
			switch {
			case m.ID == id:
				return nil, &hcmachines.Error{Kind: "already_added", Message: "that core is already added as " + m.Name, Hint: "rename it: hc machine rename " + m.Name + " <name>"}
			case m.Name == name:
				return nil, &hcmachines.Error{Kind: "name_taken", Message: `"` + name + `" is already a machine here`, Hint: "pick another with --name"}
			}
		}
		m := hcmachines.Machine{ID: id, Name: name, Target: target, Session: "default", Version: "0.1.21"}
		f.machines = append(f.machines, m)
		return json.Marshal(m)
	case "rm":
		for i, m := range f.machines {
			if m.Name == args[1] {
				f.machines = append(f.machines[:i], f.machines[i+1:]...)
				return []byte(`{"removed":"` + args[1] + `"}`), nil
			}
		}
		return nil, &hcmachines.Error{Kind: "machine_unknown", Message: `unknown machine "` + args[1] + `"`}
	}
	return nil, errors.New("unexpected hc call " + strings.Join(argv, " "))
}

// state is "target=name" of every machine, sorted.
func (f *fakeHC) state() string {
	var out []string
	for _, m := range f.machines {
		out = append(out, m.Target+"="+m.Name)
	}
	sort.Strings(out)
	return strings.Join(out, " ")
}

func (f *fakeHC) want(want string) {
	f.t.Helper()
	if got := f.state(); got != want {
		f.t.Fatalf("hc machines = %q, want %q\ncalls: %v", got, want, f.calls)
	}
}

// count is how many calls so far started with prefix.
func (f *fakeHC) count(prefix string) int {
	n := 0
	for _, c := range f.calls {
		if strings.HasPrefix(c, prefix) {
			n++
		}
	}
	return n
}

// herdrCoreImage makes the harness's test image carry herdr-core.
func herdrCoreImage(h *cliHarness) {
	h.be.SetImageLabels("smith-runtime:test", map[string]string{"smith.component.herdr-core": "0.1.21", "smith.component.herdr": "0.0.0-test"})
}

func createHerdrCore(h *cliHarness, name string, more ...string) string {
	h.t.Helper()
	return h.mustRunAll(append([]string{"create", name, "--agent", "fake", "--terminal", "herdr-core"}, more...)...)
}

// TestHerdrCoreMachinesFollowTheLifecycle (ADR-0038 D8): a herdr-core
// sandbox is a machine of the local hc from its first start to its purge,
// and nothing is done to the machine in between.
func TestHerdrCoreMachinesFollowTheLifecycle(t *testing.T) {
	h := newCLIHarness(t)
	includeManagedConfig(t, h)
	herdrCoreImage(h)
	workbox := hcmachines.Machine{ID: "mine", Name: "workbox", Target: "workbox", Session: "default"}
	f := installFakeHC(t, h, workbox)

	// Created but not started: nothing to add yet.
	createHerdrCore(h, "app")
	f.want("workbox=workbox")
	if out := h.mustRunAll("start", "app"); !strings.Contains(out, "added app to hc") {
		t.Fatalf("start output:\n%s", out)
	}
	f.want("smith-app=app workbox=workbox")
	if n := f.count("machine add smith-app --name app --json"); n != 1 {
		t.Fatalf("adds = %d: %v", n, f.calls)
	}

	// A stop and a start change nothing: herdr-core shows the machine as
	// unreachable and reconnects by itself.
	for _, cmd := range [][]string{{"stop", "app"}, {"resume", "app"}, {"pause", "app"}, {"unpause", "app"}} {
		h.mustRun(cmd...)
		f.want("smith-app=app workbox=workbox")
	}
	if adds, removes := f.count("machine add"), f.count("machine rm"); adds != 1 || removes != 0 {
		t.Fatalf("a stop or a start changed the machines: %v", f.calls)
	}
	// The agent's own stop does not even look.
	calls := len(f.calls)
	h.mustRun("agent", "stop", "app")
	if len(f.calls) != calls {
		t.Fatalf("agent stop called hc: %v", f.calls[calls:])
	}

	// destroy without --purge keeps the sandbox and so its machine; the
	// purge removes it, and with it the record.
	h.mustRun("stop", "app")
	h.mustRun("destroy", "app")
	f.want("smith-app=app workbox=workbox")
	h.mustRun("start", "app")
	h.mustRun("stop", "app")
	if out := h.mustRunAll("destroy", "app", "--purge", "--yes"); !strings.Contains(out, "removed app from hc") {
		t.Fatalf("purge output:\n%s", out)
	}
	f.want("workbox=workbox")
	if fileExists(herdrCoreRecordPath()) {
		t.Fatalf("the record %s stays although it holds nothing", herdrCoreRecordPath())
	}

	// With nothing of Smith's left, the sync no longer calls hc at all: any
	// call would start the operator's core.
	calls = len(f.calls)
	h.mustRun("create", "tui", "--agent", "fake", "--start")
	h.mustRun("herdr", "sync")
	if len(f.calls) != calls {
		t.Fatalf("hc called without a herdr-core sandbox: %v", f.calls[calls:])
	}
}

// TestHerdrSyncCoversBothClients: one command and one switch for the Herdr
// TUI machines and the hc machines.
func TestHerdrSyncCoversBothClients(t *testing.T) {
	h := newCLIHarness(t)
	includeManagedConfig(t, h)
	herdrCoreImage(h)
	tui := installFakeHerdr(t, h, "0.0.0-test")
	core := installFakeHC(t, h)

	createHerdrCore(h, "core", "--start")
	h.mustRun("create", "tui", "--agent", "fake", "--start")
	tui.want("smith-tui=tui:enabled")
	core.want("smith-core=core")

	out := h.mustRunAll("herdr", "sync")
	for _, want := range []string{"Herdr is in step: 1 sandbox machine", "hc is in step: 1 sandbox machine"} {
		if !strings.Contains(out, want) {
			t.Fatalf("herdr sync output lacks %q:\n%s", want, out)
		}
	}
	var rep herdrSyncReport
	h.runJSON(&rep, "herdr", "sync")
	if rep.Herdr != "0.0.0-test" || rep.Machines != 1 || rep.Core == nil || rep.Core.HC != "0.1.21" || rep.Core.Machines != 1 || len(rep.Problems) != 0 {
		t.Fatalf("report = %+v, core %+v", rep, rep.Core)
	}

	out = h.mustRunAll("herdr", "off")
	if !strings.Contains(out, "removed tui from Herdr") || !strings.Contains(out, "removed core from hc") {
		t.Fatalf("herdr off output:\n%s", out)
	}
	tui.want("")
	core.want("")
	// Off: a lifecycle command adds nothing.
	h.mustRun("stop", "core")
	h.mustRun("start", "core")
	core.want("")
	out = h.mustRunAll("herdr", "on")
	if !strings.Contains(out, "added tui to Herdr") || !strings.Contains(out, "added core to hc") {
		t.Fatalf("herdr on output:\n%s", out)
	}
	tui.want("smith-tui=tui:enabled")
	core.want("smith-core=core")
}

// TestHerdrSyncWithOneClient: a client that is not installed leaves its
// half out, and the asked-for sync says which running sandboxes that hides.
func TestHerdrSyncWithOneClient(t *testing.T) {
	h := newCLIHarness(t)
	includeManagedConfig(t, h)
	herdrCoreImage(h)
	core := installFakeHC(t, h)

	h.mustRun("create", "tui", "--agent", "fake", "--start")
	if out := createHerdrCore(h, "core", "--start"); strings.Contains(out, "herdr is not installed") {
		t.Fatalf("a lifecycle command repeats the missing client:\n%s", out)
	}
	core.want("smith-core=core")
	out := h.mustRunAll("herdr", "sync")
	if !strings.Contains(out, "1 running Herdr TUI sandbox is not shown on this device: herdr is not installed here") || !strings.Contains(out, "hc is in step") ||
		strings.Contains(out, "Herdr is in step") {
		t.Fatalf("herdr sync with hc only:\n%s", out)
	}

	// The other way round: herdr only.
	herdrCoreCLI = func() (hcmachines.CLI, string, bool) { return hcmachines.CLI{}, "", false }
	installFakeHerdr(t, h, "0.0.0-test")
	out = h.mustRunAll("herdr", "sync")
	if !strings.Contains(out, "1 running herdr-core sandbox is not shown on this device: hc is not installed here") || !strings.Contains(out, "added tui to Herdr") {
		t.Fatalf("herdr sync with herdr only:\n%s", out)
	}

	// Neither: nothing to sync with.
	herdrMachinesCLI = func() (herdrmachines.CLI, string, bool) { return herdrmachines.CLI{}, "", false }
	h.mustFail("herdr is not installed on this device", "herdr", "sync")
}

// TestHerdrCoreSyncLeavesTheOperatorsMachinesAlone: a machine the operator
// added at a sandbox alias counts as the sandbox's, is named, and is never
// removed.
func TestHerdrCoreSyncLeavesTheOperatorsMachinesAlone(t *testing.T) {
	h := newCLIHarness(t)
	includeManagedConfig(t, h)
	herdrCoreImage(h)
	f := installFakeHC(t, h, hcmachines.Machine{ID: "by-hand", Name: "my-app", Target: "smith-app", Session: "default"})

	createHerdrCore(h, "app", "--start")
	f.want("smith-app=my-app")
	if n := f.count("machine add"); n != 0 {
		t.Fatalf("a second machine was added: %v", f.calls)
	}
	if out := h.mustRunAll("herdr", "sync"); !strings.Contains(out, "hc: my-app (smith-app) is a sandbox's machine that Smith did not add; left alone") {
		t.Fatalf("herdr sync output:\n%s", out)
	}
	h.mustRun("stop", "app")
	h.mustRun("destroy", "app", "--purge", "--yes")
	h.mustRun("herdr", "off")
	f.want("smith-app=my-app")
}

// TestHerdrCoreRefusedAddIsNotRepeated: an add hc refuses for a lasting
// reason is a note once; the sync after other commands leaves it, and
// `smith herdr sync` tries again.
func TestHerdrCoreRefusedAddIsNotRepeated(t *testing.T) {
	h := newCLIHarness(t)
	includeManagedConfig(t, h)
	herdrCoreImage(h)
	// The operator already has a machine called app, somewhere else.
	f := installFakeHC(t, h, hcmachines.Machine{ID: "other", Name: "app", Target: "workbox", Session: "default"})

	out := createHerdrCore(h, "app", "--start")
	if !strings.Contains(out, `hc: could not add app: "app" is already a machine here (pick another with --name)`) {
		t.Fatalf("create output:\n%s", out)
	}
	h.mustRun("stop", "app")
	if out := h.mustRunAll("start", "app"); strings.Contains(out, "could not add") {
		t.Fatalf("the refused add is repeated after another command:\n%s", out)
	}
	if n := f.count("machine add"); n != 1 {
		t.Fatalf("adds = %d, want the one that was refused: %v", n, f.calls)
	}
	if _, errOut, code := h.run("herdr", "sync"); code == 0 || !strings.Contains(errOut, "is already a machine here") {
		t.Fatalf("herdr sync must try again and fail: exit %d\n%s", code, errOut)
	}
	if n := f.count("machine add"); n != 2 {
		t.Fatalf("adds = %d after herdr sync: %v", n, f.calls)
	}

	// The operator renames their machine; the next asked-for sync adds the
	// sandbox and forgets the refusal.
	f.machines[0].Name = "workbox"
	if out := h.mustRunAll("herdr", "sync"); !strings.Contains(out, "added app to hc") {
		t.Fatalf("herdr sync after the rename:\n%s", out)
	}
	f.want("smith-app=app workbox=workbox")
	rec, _, err := loadHerdrCoreRecord()
	if err != nil || len(rec.Declined) != 0 || len(rec.Machines) != 1 {
		t.Fatalf("record = %+v, %v", rec, err)
	}

	// A failure that may pass (the connection) is tried again every time.
	f.machines = f.machines[:1]
	f.addErr = errors.New("ssh: connect to host 127.0.0.1 port 2222: Connection refused")
	h.mustRun("stop", "app")
	h.mustRunAll("start", "app")
	h.mustRunAll("pause", "app")
	h.mustRunAll("unpause", "app")
	if n := f.count("machine add"); n < 5 {
		t.Fatalf("adds = %d: a passing failure must be tried again: %v", n, f.calls)
	}
}

// TestHerdrCoreSandboxCreatedAgain: a sandbox purged without this device
// noticing and created again under its name has another core; its old
// machine is replaced.
func TestHerdrCoreSandboxCreatedAgain(t *testing.T) {
	h := newCLIHarness(t)
	includeManagedConfig(t, h)
	herdrCoreImage(h)
	f := installFakeHC(t, h)

	createHerdrCore(h, "app", "--start")
	f.want("smith-app=app")
	first := f.machines[0].ID
	// As if another device purged and created it: the switch is off here
	// meanwhile, without the removal `smith herdr off` does.
	if err := setHerdrSync(false); err != nil {
		t.Fatal(err)
	}
	h.mustRun("stop", "app")
	h.mustRun("destroy", "app", "--purge", "--yes")
	f.generation["smith-app"]++
	createHerdrCore(h, "app", "--start")
	if err := setHerdrSync(true); err != nil {
		t.Fatal(err)
	}
	out := h.mustRunAll("herdr", "sync")
	if !strings.Contains(out, "removed app from hc: its sandbox was created again") || !strings.Contains(out, "added app to hc") {
		t.Fatalf("herdr sync output:\n%s", out)
	}
	f.want("smith-app=app")
	if f.machines[0].ID == first {
		t.Fatal("the machine still points at the first core")
	}

	// The operator removed Smith's machine by hand: the next sync adds it
	// again, as it does for a Herdr TUI machine.
	f.machines = nil
	h.mustRun("herdr", "sync")
	f.want("smith-app=app")
}

// TestHerdrCoreNativeAttach: --native hands the terminal to the local hc,
// through the machine of the sandbox; without it the attach stays on SSH.
func TestHerdrCoreNativeAttach(t *testing.T) {
	h := newCLIHarness(t)
	includeManagedConfig(t, h)
	herdrCoreImage(h)
	f := installFakeHC(t, h)
	// attach checks the device key before it connects.
	writeDeviceKey(t, filepath.Join(h.home, ".ssh"), "id_ed25519_smith")
	createHerdrCore(h, "app", "--start")

	_, errOut, argv, err := h.execIn("", "attach", "app", "--native")
	if err != nil || len(argv) != 1 || strings.Join(argv[0], " ") != "/opt/hc/bin/hc attach app/primary" {
		t.Fatalf("native attach: %v, argv %v\n%s", err, argv, errOut)
	}
	// The operator renamed the machine: the attach goes by its alias.
	f.machines[0].Name = "renamed"
	if _, _, argv, err = h.execIn("", "attach", "app", "--native"); err != nil || strings.Join(argv[0], " ") != "/opt/hc/bin/hc attach renamed/primary" {
		t.Fatalf("native attach after a rename: %v, argv %v", err, argv)
	}
	_, _, argv, err = h.execIn("", "attach", "app")
	if err != nil || len(argv) != 1 || !strings.HasSuffix(strings.Join(argv[0], " "), "-tt -- smith-app /usr/local/bin/herdr-core attach primary") {
		t.Fatalf("default attach: %v, argv %v", err, argv)
	}

	// Without the agent there is no terminal to attach to natively.
	h.mustRun("agent", "stop", "app")
	if _, _, argv, err = h.execIn("", "attach", "app", "--native"); err == nil || len(argv) != 0 || !strings.Contains(err.Error(), "the agent of app is not running") {
		t.Fatalf("native attach without an agent: %v, argv %v", err, argv)
	}
	h.mustRun("agent", "resume", "app")

	// Not a machine here: the attach adds nothing by itself.
	h.mustRun("herdr", "off")
	if _, _, argv, err = h.execIn("", "attach", "app", "--native"); err == nil || len(argv) != 0 || !strings.Contains(err.Error(), "app is not a machine of the local hc") {
		t.Fatalf("native attach without the machine: %v, argv %v", err, argv)
	}
	herdrCoreCLI = func() (hcmachines.CLI, string, bool) { return hcmachines.CLI{}, "", false }
	if _, _, _, err = h.execIn("", "attach", "app", "--native"); err == nil || !strings.Contains(err.Error(), "hc (herdr-core) is not installed on this device") {
		t.Fatalf("native attach without hc: %v", err)
	}
}

// TestHerdrCoreUninstallClientRemovesMachines: the client uninstall takes
// Smith's hc machines with it and leaves the operator's.
func TestHerdrCoreUninstallClientRemovesMachines(t *testing.T) {
	h := newCLIHarness(t)
	includeManagedConfig(t, h)
	f := installFakeHC(t, h,
		hcmachines.Machine{ID: "mine", Name: "workbox", Target: "workbox", Session: "default"},
		hcmachines.Machine{ID: "c1", Name: "app", Target: "smith-app", Session: "default"},
		hcmachines.Machine{ID: "by-hand", Name: "web", Target: "smith-web", Session: "default"})
	rec, path, err := loadHerdrCoreRecord()
	if err != nil {
		t.Fatal(err)
	}
	rec.Add(f.machines[1], "sb1", time.Now())
	if err := saveHerdrCoreRecord(rec, path); err != nil {
		t.Fatal(err)
	}
	out := h.mustRunAll("uninstall", "--client", "--non-interactive")
	if !strings.Contains(out, "removed app from hc") {
		t.Fatalf("uninstall output:\n%s", out)
	}
	f.want("smith-web=web workbox=workbox")
	if fileExists(path) {
		t.Fatalf("record %s left behind", path)
	}
}

// TestHerdrCoreInstallClientReport: the client step names the clients the
// sandboxes show up in.
func TestHerdrCoreInstallClientReport(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("the client step runs as the operator")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("SMITH_REMOTES", filepath.Join(home, ".config", "smith", "remotes.yaml"))
	if err := os.MkdirAll(filepath.Join(home, ".ssh"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".ssh", "id_ed25519_smith.pub"), []byte("ssh-ed25519 AAAA test\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	oldCore, oldTUI := herdrCoreCLI, herdrMachinesCLI
	t.Cleanup(func() { herdrCoreCLI, herdrMachinesCLI = oldCore, oldTUI })
	calls := 0
	herdrCoreCLI = func() (hcmachines.CLI, string, bool) {
		return hcmachines.CLI{Path: "hc", Run: func(context.Context, []string) ([]byte, error) { calls++; return []byte(`{"machines":[]}`), nil }}, "0.1.21", true
	}
	install := func() string {
		t.Helper()
		var out, errOut bytes.Buffer
		if code := runWithStdin([]string{"install", "--client"}, strings.NewReader(""), &out, &errOut); code != 0 {
			t.Fatalf("install --client: exit %d\n%s%s", code, out.String(), errOut.String())
		}
		return out.String() + errOut.String()
	}
	if seen := install(); !strings.Contains(seen, "sandboxes show up as hc machines; `smith herdr off` stops that") {
		t.Fatalf("hc only:\n%s", seen)
	}
	herdrMachinesCLI = func() (herdrmachines.CLI, string, bool) {
		return herdrmachines.CLI{Path: "herdr", Run: func(context.Context, []string) ([]byte, error) { return []byte("[]"), nil }}, "0.9.5", true
	}
	if seen := install(); !strings.Contains(seen, "sandboxes show up as Herdr and hc machines; `smith herdr off` stops that") {
		t.Fatalf("both clients:\n%s", seen)
	}
	// The report asks hc for nothing: a call would start the operator's core.
	if calls != 0 {
		t.Fatalf("install --client called hc %d times", calls)
	}
}

// TestHerdrCoreDoctor: the doctor row reads the record and never calls hc.
func TestHerdrCoreDoctor(t *testing.T) {
	h := newCLIHarness(t)
	if herdrCoreDoctor() != nil {
		t.Fatal("without a local hc there is no row")
	}
	f := installFakeHC(t, h)
	if d := herdrCoreDoctor(); d == nil || !d.On || d.Problem == "" {
		t.Fatalf("without the Include: %+v", d)
	}
	includeManagedConfig(t, h)
	rec, path, err := loadHerdrCoreRecord()
	if err != nil {
		t.Fatal(err)
	}
	rec.Add(hcmachines.Machine{ID: "c1", Name: "app", Target: "smith-app"}, "sb1", time.Now())
	rec.Decline("smith-web", hcmachines.Declined{Sandbox: "sb2", Reason: "name taken", At: time.Now()})
	if err := saveHerdrCoreRecord(rec, path); err != nil {
		t.Fatal(err)
	}
	d := herdrCoreDoctor()
	if d == nil || !d.On || d.Version != "0.1.21" || d.Machines != 1 || d.Declined != 1 || d.Problem != "" {
		t.Fatalf("doctor input = %+v", d)
	}
	if err := setHerdrSync(false); err != nil {
		t.Fatal(err)
	}
	if d := herdrCoreDoctor(); d == nil || d.On {
		t.Fatalf("switched off: %+v", d)
	}
	if len(f.calls) != 0 {
		t.Fatalf("doctor called hc: %v", f.calls)
	}
}
