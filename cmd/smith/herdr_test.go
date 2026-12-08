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

	"github.com/darkodemic/smith/internal/backend"
	"github.com/darkodemic/smith/internal/backend/fake"
	"github.com/darkodemic/smith/internal/herdrmachines"
	"github.com/darkodemic/smith/internal/sandbox"
	"github.com/darkodemic/smith/internal/store"
)

// fakeHerdr is an in-memory Herdr catalog behind the `herdr machine`
// commands the sync runs. Like Herdr 0.9.5 it saves a second profile when
// the same target is added twice. An add checks that the target resolves
// through the managed ssh_config, the way Herdr resolves it.
type fakeHerdr struct {
	t        *testing.T
	home     string
	version  string
	next     int
	profiles []herdrmachines.Profile
	calls    []string
	// addBudgets is the time each add had left when it started.
	addBudgets []time.Duration
	// addErr, when set, is what every add fails with.
	addErr error
	// addHangs makes every add wait for its deadline, as one does while
	// the SSH agent waits for an approval.
	addHangs bool
}

func installFakeHerdr(t *testing.T, h *cliHarness, version string, seed ...herdrmachines.Profile) *fakeHerdr {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("the Herdr machines belong to the operator's account; the sync refuses root")
	}
	f := &fakeHerdr{t: t, home: h.home, version: version, profiles: seed}
	old := herdrMachinesCLI
	herdrMachinesCLI = func() (herdrmachines.CLI, string, bool) {
		return herdrmachines.CLI{Path: "herdr", Run: f.run}, f.version, true
	}
	t.Cleanup(func() { herdrMachinesCLI = old })
	return f
}

func (f *fakeHerdr) run(ctx context.Context, argv []string) ([]byte, error) {
	f.calls = append(f.calls, strings.Join(argv[1:], " "))
	args := argv[2:]
	switch args[0] {
	case "list":
		return json.Marshal(f.profiles)
	case "add":
		if deadline, ok := ctx.Deadline(); ok {
			f.addBudgets = append(f.addBudgets, time.Until(deadline))
		}
		if f.addErr != nil {
			return nil, f.addErr
		}
		if f.addHangs {
			<-ctx.Done()
			return nil, errors.New("herdr machine add did not finish within 15s")
		}
		target, label := args[1], args[3]
		conf, _ := os.ReadFile(filepath.Join(f.home, ".ssh", "smith.conf"))
		if !strings.Contains(string(conf), "Host "+target+"\n") {
			return nil, errors.New("ssh: Could not resolve hostname " + target)
		}
		f.next++
		f.profiles = append(f.profiles, herdrmachines.Profile{ID: fmt.Sprintf("id%d", f.next), Label: label, Target: target, Session: args[5], Enabled: true})
		return nil, nil
	case "enable", "disable", "remove":
		for i, p := range f.profiles {
			if p.ID != args[1] {
				continue
			}
			switch args[0] {
			case "enable":
				f.profiles[i].Enabled = true
			case "disable":
				f.profiles[i].Enabled = false
			case "remove":
				f.profiles = append(f.profiles[:i], f.profiles[i+1:]...)
			}
			return nil, nil
		}
		return nil, errors.New("machine profile " + args[1] + " was not found")
	}
	return nil, errors.New("unexpected herdr call " + strings.Join(argv, " "))
}

// state is "target:enabled|disabled" of every profile, sorted.
func (f *fakeHerdr) state() string {
	var out []string
	for _, p := range f.profiles {
		s := "disabled"
		if p.Enabled {
			s = "enabled"
		}
		out = append(out, p.Target+"="+p.Label+":"+s)
	}
	sort.Strings(out)
	return strings.Join(out, " ")
}

func (f *fakeHerdr) want(want string) {
	f.t.Helper()
	if got := f.state(); got != want {
		f.t.Fatalf("herdr catalog = %q, want %q\ncalls: %v", got, want, f.calls)
	}
}

func includeManagedConfig(t *testing.T, h *cliHarness) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(h.home, ".ssh", "config"), []byte("Include ~/.ssh/smith.conf\n\nHost *\n    ServerAliveInterval 30\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestHerdrMachinesFollowTheLifecycle(t *testing.T) {
	h := newCLIHarness(t)
	includeManagedConfig(t, h)
	workbox := herdrmachines.Profile{ID: "mine", Label: "workbox", Target: "workbox", Session: "default", Enabled: true}
	// The operator's own machine for another session of the sandbox is not
	// Smith's: it is neither a duplicate nor removed with the sandbox.
	other := herdrmachines.Profile{ID: "other", Label: "app/old", Target: "smith-app", Session: "old", Enabled: true}
	f := installFakeHerdr(t, h, "0.0.0-test", workbox, other)

	out := h.mustRunAll("create", "app", "--agent", "fake", "--start")
	if !strings.Contains(out, "added app to Herdr") {
		t.Fatalf("create --start output:\n%s", out)
	}
	f.want("smith-app=app/old:enabled smith-app=app:enabled workbox=workbox:enabled")
	if got := f.profiles[2].Session; got != "default" {
		t.Fatalf("session = %q", got)
	}

	h.mustRun("stop", "app")
	f.want("smith-app=app/old:enabled smith-app=app:disabled workbox=workbox:enabled")
	h.mustRun("resume", "app")
	f.want("smith-app=app/old:enabled smith-app=app:enabled workbox=workbox:enabled")
	h.mustRun("pause", "app")
	f.want("smith-app=app/old:enabled smith-app=app:disabled workbox=workbox:enabled")
	h.mustRun("unpause", "app")
	f.want("smith-app=app/old:enabled smith-app=app:enabled workbox=workbox:enabled")

	// The agent's own stop leaves the runtime and its machine alone.
	calls := len(f.calls)
	h.mustRun("agent", "stop", "app")
	if len(f.calls) != calls {
		t.Fatalf("agent stop called herdr: %v", f.calls[calls:])
	}

	// destroy without --purge keeps the sandbox, so the machine stays,
	// disabled; the purge removes it.
	h.mustRun("stop", "app")
	h.mustRun("destroy", "app")
	f.want("smith-app=app/old:enabled smith-app=app:disabled workbox=workbox:enabled")
	h.mustRun("start", "app")
	f.want("smith-app=app/old:enabled smith-app=app:enabled workbox=workbox:enabled")
	h.mustRun("stop", "app")
	h.mustRun("destroy", "app", "--purge", "--yes")
	f.want("smith-app=app/old:enabled workbox=workbox:enabled")
}

func TestHerdrSyncHealsTheCatalog(t *testing.T) {
	h := newCLIHarness(t)
	includeManagedConfig(t, h)
	h.mustRun("create", "app", "--agent", "fake", "--start")
	h.mustRun("create", "idle", "--agent", "fake")
	// Left behind by a device that missed the changes: a duplicate, a
	// machine of a deleted sandbox, and an enabled one that never ran.
	f := installFakeHerdr(t, h, "0.0.0-test",
		herdrmachines.Profile{ID: "a1", Label: "app", Session: "default", Target: "smith-app", Enabled: false},
		herdrmachines.Profile{ID: "a2", Label: "app", Session: "default", Target: "smith-app", Enabled: true},
		herdrmachines.Profile{ID: "old", Label: "old-1", Session: "default", Target: "smith-old-1", Enabled: true},
		herdrmachines.Profile{ID: "idle", Label: "idle", Session: "default", Target: "smith-idle", Enabled: true},
	)
	out := h.mustRunAll("herdr", "sync")
	// The enabled duplicate is the one kept, so app needs no enable.
	for _, want := range []string{"removed old-1 from Herdr", "removed a duplicate Herdr machine of app", "disabled idle in Herdr"} {
		if !strings.Contains(out, want) {
			t.Fatalf("sync output lacks %q:\n%s", want, out)
		}
	}
	f.want("smith-app=app:enabled smith-idle=idle:disabled")

	var rep herdrSyncReport
	h.runJSON(&rep, "herdr", "sync")
	if len(rep.Applied) != 0 || rep.Machines != 2 || rep.Herdr != "0.0.0-test" {
		t.Fatalf("second sync = %+v", rep)
	}
	if out := h.mustRunAll("herdr", "sync"); !strings.Contains(out, "Herdr is in step: 2 sandbox machines") {
		t.Fatalf("in-step output:\n%s", out)
	}
}

func TestHerdrSyncSkipsAnotherVersion(t *testing.T) {
	h := newCLIHarness(t)
	includeManagedConfig(t, h)
	f := installFakeHerdr(t, h, "0.9.9")
	h.mustRun("create", "app", "--agent", "fake", "--start")
	f.want("")
	out := h.mustRunAll("herdr", "sync")
	if !strings.Contains(out, "app not added") || !strings.Contains(out, "0.9.9") || !strings.Contains(out, "0.0.0-test") {
		t.Fatalf("sync output:\n%s", out)
	}
	var rep herdrSyncReport
	h.runJSON(&rep, "herdr", "sync")
	if len(rep.Skipped) != 1 || rep.Skipped[0].Sandbox != "app" {
		t.Fatalf("report = %+v", rep)
	}
	f.version = "0.0.0-test"
	h.mustRun("herdr", "sync")
	f.want("smith-app=app:enabled")
}

func TestHerdrOffAndOn(t *testing.T) {
	h := newCLIHarness(t)
	includeManagedConfig(t, h)
	workbox := herdrmachines.Profile{ID: "mine", Label: "workbox", Target: "workbox", Enabled: true}
	f := installFakeHerdr(t, h, "0.0.0-test", workbox)
	h.mustRun("create", "app", "--agent", "fake", "--start")
	f.want("smith-app=app:enabled workbox=workbox:enabled")

	out := h.mustRunAll("herdr", "off")
	if !strings.Contains(out, "removed app from Herdr") {
		t.Fatalf("off output:\n%s", out)
	}
	f.want("workbox=workbox:enabled")
	if herdrSyncOn() {
		t.Fatal("the switch is still on")
	}
	h.mustRun("stop", "app")
	h.mustRun("resume", "app")
	f.want("workbox=workbox:enabled")
	if _, errOut, code := h.run("herdr", "sync"); code == 0 || !strings.Contains(errOut, "off on this device") {
		t.Fatalf("sync while off: %d %s", code, errOut)
	}

	h.mustRun("herdr", "on")
	f.want("smith-app=app:enabled workbox=workbox:enabled")
}

func TestHerdrSyncNeedsTheInclude(t *testing.T) {
	h := newCLIHarness(t)
	f := installFakeHerdr(t, h, "0.0.0-test")
	// The lifecycle command succeeds; the sync only says why with -v.
	out := h.mustRunAll("-v", "create", "app", "--agent", "fake", "--start")
	if !strings.Contains(out, "does not include ~/.ssh/smith.conf") {
		t.Fatalf("verbose output:\n%s", out)
	}
	f.want("")
	_, errOut, code := h.run("herdr", "sync")
	if code == 0 || !strings.Contains(errOut, "does not include ~/.ssh/smith.conf") || !strings.Contains(errOut, "smith install --client") {
		t.Fatalf("sync without Include: %d %s", code, errOut)
	}
}

func TestHerdrFailureIsANote(t *testing.T) {
	h := newCLIHarness(t)
	includeManagedConfig(t, h)
	f := installFakeHerdr(t, h, "0.0.0-test")
	h.mustRun("create", "app", "--agent", "fake", "--start")
	f.want("smith-app=app:enabled")
	run := f.run
	herdrMachinesCLI = func() (herdrmachines.CLI, string, bool) {
		return herdrmachines.CLI{Path: "herdr", Run: func(ctx context.Context, argv []string) ([]byte, error) {
			if argv[2] == "disable" {
				return nil, errors.New("machine profile changed-behind-our-back was not found")
			}
			return run(ctx, argv)
		}}, f.version, true
	}
	out := h.mustRunAll("stop", "app")
	if !strings.Contains(out, "could not disable app") || !strings.Contains(out, "smith herdr sync") {
		t.Fatalf("stop output:\n%s", out)
	}
	if _, _, code := h.run("herdr", "sync"); code == 0 {
		t.Fatal("an asked-for sync with a failed change exited 0")
	}
}

func TestHerdrUninstallClientRemovesMachines(t *testing.T) {
	h := newCLIHarness(t)
	includeManagedConfig(t, h)
	workbox := herdrmachines.Profile{ID: "mine", Label: "workbox", Target: "workbox", Enabled: true}
	f := installFakeHerdr(t, h, "0.0.0-test", workbox,
		herdrmachines.Profile{ID: "s1", Label: "app", Session: "default", Target: "smith-app", Enabled: false},
		herdrmachines.Profile{ID: "o1", Label: "app/old", Session: "old", Target: "smith-app", Enabled: true})
	if err := setHerdrSync(true); err != nil {
		t.Fatal(err)
	}
	out := h.mustRunAll("uninstall", "--client", "--non-interactive")
	if !strings.Contains(out, "removed app from Herdr") {
		t.Fatalf("uninstall output:\n%s", out)
	}
	f.want("smith-app=app/old:enabled workbox=workbox:enabled")
	if p, _ := herdrSwitchPath(); fileExists(p) {
		t.Fatalf("switch file %s left behind", p)
	}
}

// TestHerdrSyncDropsTheAliasOfAStoppedSandbox: the sync writes the managed
// ssh_config again when it still names a sandbox that no longer runs, so a
// stop does not leave the alias of a closed port behind.
func TestHerdrSyncDropsTheAliasOfAStoppedSandbox(t *testing.T) {
	h := newCLIHarness(t)
	includeManagedConfig(t, h)
	installFakeHerdr(t, h, "0.0.0-test")
	h.mustRun("create", "app", "--agent", "fake", "--start")
	h.mustRun("create", "web", "--agent", "fake", "--start")
	aliases := func() string {
		conf, _ := os.ReadFile(filepath.Join(h.home, ".ssh", "smith.conf"))
		return string(conf)
	}
	if conf := aliases(); !strings.Contains(conf, "Host smith-app\n") || !strings.Contains(conf, "Host smith-web\n") {
		t.Fatalf("aliases of two running sandboxes:\n%s", conf)
	}
	h.mustRun("stop", "app")
	if conf := aliases(); strings.Contains(conf, "Host smith-app\n") || !strings.Contains(conf, "Host smith-web\n") {
		t.Fatalf("aliases after the stop of app:\n%s", conf)
	}
}

// TestHerdrSyncKeepsTheOperatorsSSHChoices: a command that writes the
// managed ssh_config with its own flags keeps them; the sync does not
// write the file again with the defaults.
func TestHerdrSyncKeepsTheOperatorsSSHChoices(t *testing.T) {
	h := newCLIHarness(t)
	includeManagedConfig(t, h)
	h.mustRun("create", "app", "--agent", "fake", "--start")
	f := installFakeHerdr(t, h, "0.0.0-test")
	key := filepath.Join(h.home, ".ssh", "id_work")
	h.mustRun("ssh-config", "--identity", key)
	f.want("smith-app=app:enabled")
	conf, _ := os.ReadFile(filepath.Join(h.home, ".ssh", "smith.conf"))
	if !strings.Contains(string(conf), "id_work") {
		t.Fatalf("the sync rewrote the operator's identity:\n%s", conf)
	}

	// Another prefix is not what Herdr resolves: nothing is added, and the
	// aliases stay as written.
	h.mustRun("herdr", "off")
	h.mustRun("herdr", "on")
	h.mustRun("stop", "app")
	h.mustRun("resume", "app")
	f.profiles = nil
	out := h.mustRunAll("-v", "ssh-config", "--alias-prefix", "devbox-")
	if !strings.Contains(out, "another --config-file or --alias-prefix") {
		t.Fatalf("ssh-config output:\n%s", out)
	}
	f.want("")
	conf, _ = os.ReadFile(filepath.Join(h.home, ".ssh", "smith.conf"))
	if !strings.Contains(string(conf), "Host devbox-app") {
		t.Fatalf("the operator's prefix was replaced:\n%s", conf)
	}
}

func TestHerdrVersionPrefersTheImageLabel(t *testing.T) {
	info := &sandbox.SandboxInfo{Runtime: &backend.RuntimeStatus{Labels: map[string]string{herdrComponentLabel: "0.9.6"}},
		Terminal: &store.TerminalBinding{Version: "0.9.5"}}
	if v := herdrVersionOf(info); v != "0.9.6" {
		t.Fatalf("version = %q, want the image's 0.9.6", v)
	}
	info.Runtime = nil
	if v := herdrVersionOf(info); v != "0.9.5" {
		t.Fatalf("version = %q, want the recorded 0.9.5", v)
	}
	if v := herdrVersionOf(&sandbox.SandboxInfo{}); v != "" {
		t.Fatalf("version = %q, want none", v)
	}
}

func TestHerdrRetryNamesTheRightCommand(t *testing.T) {
	h := newCLIHarness(t)
	includeManagedConfig(t, h)
	f := installFakeHerdr(t, h, "0.0.0-test", herdrmachines.Profile{ID: "s1", Label: "app", Session: "default", Target: "smith-app", Enabled: true})
	run := f.run
	herdrMachinesCLI = func() (herdrmachines.CLI, string, bool) {
		return herdrmachines.CLI{Path: "herdr", Run: func(ctx context.Context, argv []string) ([]byte, error) {
			if argv[2] == "remove" {
				return nil, errors.New("catalog is locked")
			}
			return run(ctx, argv)
		}}, f.version, true
	}
	_, errOut, code := h.run("herdr", "off")
	if code == 0 || !strings.Contains(errOut, "`smith herdr off` tries again") || strings.Contains(errOut, "smith herdr sync") {
		t.Fatalf("off: %d\n%s", code, errOut)
	}
}

// TestHerdrInstallClientReportsWithoutAsking: the client step says whether
// the sandboxes show up in Herdr and asks nothing; `smith herdr off` is the
// switch (ADR-0028 D5, amended).
func TestHerdrInstallClientReportsWithoutAsking(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("the client step runs as the operator")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("SMITH_REMOTES", filepath.Join(home, ".config", "smith", "remotes.yaml"))
	sshDir := filepath.Join(home, ".ssh")
	if err := os.MkdirAll(sshDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sshDir, "id_ed25519_smith.pub"), []byte("ssh-ed25519 AAAA test\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	old := herdrMachinesCLI
	herdrMachinesCLI = func() (herdrmachines.CLI, string, bool) {
		return herdrmachines.CLI{Path: "herdr", Run: func(context.Context, []string) ([]byte, error) { return []byte("[]"), nil }}, "0.9.5", true
	}
	t.Cleanup(func() { herdrMachinesCLI = old })
	install := func(args ...string) string {
		t.Helper()
		var out, errOut bytes.Buffer
		// No answers on stdin: a question would fail the step.
		code := runWithStdin(append([]string{"install", "--client"}, args...), strings.NewReader(""), &out, &errOut)
		seen := out.String() + errOut.String()
		if code != 0 || strings.Contains(seen, "Herdr sidebar?") {
			t.Fatalf("install --client %v: exit %d\n%s", args, code, seen)
		}
		return seen
	}
	if seen := install("--no-ssh-config"); !strings.Contains(seen, "show up as Herdr machines once ~/.ssh/config has the Include line") {
		t.Fatalf("without the Include:\n%s", seen)
	}
	if seen := install(); !strings.Contains(seen, "sandboxes show up as Herdr machines; `smith herdr off` stops that") {
		t.Fatalf("default:\n%s", seen)
	}
	if err := setHerdrSync(false); err != nil {
		t.Fatal(err)
	}
	if seen := install(); !strings.Contains(seen, "sandboxes stay out of Herdr on this device") {
		t.Fatalf("switched off:\n%s", seen)
	}
}

// TestInspectWarnsAboutAShadowingHerdr: a Herdr in the sandbox user's
// ~/.local/bin shadows the image's binary; an explicit `smith inspect`
// says so (T-0009 step 8), and no other call looks inside the sandbox.
func TestInspectWarnsAboutAShadowingHerdr(t *testing.T) {
	h := newCLIHarness(t)
	h.mustRun("create", "app", "--agent", "fake", "--start")
	if out := h.mustRunAll("inspect", "app"); strings.Contains(out, ".local/bin/herdr") {
		t.Fatalf("a warning without a shadowing Herdr:\n%s", out)
	}
	var tested []string
	h.be.Handle("/bin/sh", func(_ context.Context, _ *fake.Runtime, cmd backend.Command) (backend.ExecResult, error) {
		if len(cmd.Argv) == 5 && strings.HasPrefix(cmd.Argv[2], "test -f") {
			// The file is tested, never run.
			tested = append(tested, cmd.Argv[4])
			return backend.ExecResult{}, nil
		}
		return backend.ExecResult{}, nil
	})
	out := h.mustRunAll("inspect", "app")
	if !strings.Contains(out, "/home/dev/.local/bin/herdr comes before the image's /usr/local/bin/herdr") {
		t.Fatalf("inspect output:\n%s", out)
	}
	if len(tested) != 1 || tested[0] != "/home/dev/.local/bin/herdr" {
		t.Fatalf("tested = %v", tested)
	}
	var info sandbox.SandboxInfo
	h.runJSON(&info, "inspect", "app")
	if len(info.Warnings) != 1 {
		t.Fatalf("warnings = %v", info.Warnings)
	}
	// Lifecycle results and the CLI's own inspect calls do not look.
	tested = nil
	var paused sandbox.SandboxInfo
	h.runJSON(&paused, "pause", "app")
	if len(paused.Warnings) != 0 || len(tested) != 0 {
		t.Fatalf("a lifecycle result looked inside the sandbox: %v %v", paused.Warnings, tested)
	}
	// A paused runtime cannot be checked.
	if out := h.mustRunAll("inspect", "app"); strings.Contains(out, ".local/bin/herdr") || len(tested) != 0 {
		t.Fatalf("a paused sandbox was checked: %v\n%s", tested, out)
	}
}

// TestHerdrAddTimeoutAfterOtherCommands: the add that follows another
// command gets 15 s, so an SSH agent waiting for an approval cannot hold
// that command for a minute; `smith herdr sync` keeps the minute, and a
// failed add points at the agent (T-0013).
func TestHerdrAddTimeoutAfterOtherCommands(t *testing.T) {
	h := newCLIHarness(t)
	includeManagedConfig(t, h)
	f := installFakeHerdr(t, h, "0.0.0-test")
	f.addErr = errors.New("herdr machine add did not finish within 15s")
	out := h.mustRunAll("create", "app", "--agent", "fake", "--start")
	if len(f.addBudgets) != 1 || f.addBudgets[0] > autoAddTimeout || f.addBudgets[0] < autoAddTimeout-5*time.Second {
		t.Fatalf("add budget after create = %v, want about %s", f.addBudgets, autoAddTimeout)
	}
	if !strings.Contains(out, "could not add app") || !strings.Contains(out, "if your SSH agent asks before it signs, approve the key in ~/.ssh/smith.conf") {
		t.Fatalf("create output:\n%s", out)
	}
	if _, errOut, code := h.run("herdr", "sync"); code == 0 || !strings.Contains(errOut, "approve the key in ~/.ssh/smith.conf") {
		t.Fatalf("sync with a failing add: %d\n%s", code, errOut)
	}
	if b := f.addBudgets[len(f.addBudgets)-1]; b < 50*time.Second {
		t.Fatalf("add budget of herdr sync = %s, want about a minute", b)
	}
	f.addErr = nil
	h.mustRun("herdr", "sync")
	f.want("smith-app=app:enabled")
}

// TestHerdrAddsShareOneDeadline: with several sandboxes to add and an SSH
// agent that does not sign, the sync after another command waits its
// limit once, not once per sandbox; the adds it did not reach are named
// (T-0013).
func TestHerdrAddsShareOneDeadline(t *testing.T) {
	h := newCLIHarness(t)
	includeManagedConfig(t, h)
	h.mustRun("create", "one", "--agent", "fake", "--start")
	h.mustRun("create", "two", "--agent", "fake", "--start")
	f := installFakeHerdr(t, h, "0.0.0-test")
	f.addHangs = true
	old := autoAddTimeout
	autoAddTimeout = 300 * time.Millisecond
	t.Cleanup(func() { autoAddTimeout = old })
	start := time.Now()
	out := h.mustRunAll("ssh-config")
	if d := time.Since(start); d > 3*time.Second {
		t.Fatalf("ssh-config took %s", d)
	}
	if len(f.addBudgets) != 1 {
		t.Fatalf("adds tried = %d, want only the first one", len(f.addBudgets))
	}
	if !strings.Contains(out, "could not add one") || !strings.Contains(out, "could not add two: not tried: an earlier add of this sync did not finish within 300ms") {
		t.Fatalf("ssh-config output:\n%s", out)
	}
	// An asked-for sync gives every add its own minute.
	f.addHangs = false
	h.mustRun("herdr", "sync")
	f.want("smith-one=one:enabled smith-two=two:enabled")
}

// The operator's own machine under a sandbox alias name is never Smith's
// once this device keeps a record (ADR-0028 D2, amendment of 2026-10-24):
// the first sync adopts what the alias rule owned and says so; a machine
// saved afterwards is left alone and named, and only recorded machines go
// with `herdr off`.
func TestHerdrSyncLeavesTheOperatorsAliasAlone(t *testing.T) {
	h := newCLIHarness(t)
	includeManagedConfig(t, h)
	f := installFakeHerdr(t, h, "0.0.0-test",
		herdrmachines.Profile{ID: "s1", Label: "app", Session: "default", Target: "smith-app", Enabled: false})
	h.mustRun("create", "app", "--agent", "fake")
	out := h.mustRunAll("herdr", "sync")
	if !strings.Contains(out, "taken over: app") {
		t.Fatalf("the first sync must adopt the alias-owned machine:\n%s", out)
	}
	rec, exists, err := herdrmachines.LoadRecord(herdrRecordPath())
	if err != nil || !exists || !rec.Has("s1") || !rec.Profiles["s1"].Adopted {
		t.Fatalf("record = %+v %v %v", rec, exists, err)
	}
	// Saved by the operator after the record exists: the alias name, the
	// default session, and not Smith's.
	f.profiles = append(f.profiles, herdrmachines.Profile{ID: "mine", Label: "my app box", Target: "smith-app", Session: "default", Enabled: true})
	out = h.mustRunAll("herdr", "sync")
	if !strings.Contains(out, "my app box (smith-app) looks like a sandbox machine but Smith did not add it") {
		t.Fatalf("the operator's machine must be named and left alone:\n%s", out)
	}
	f.want("smith-app=app:disabled smith-app=my app box:enabled")
	h.mustRun("start", "app")
	f.want("smith-app=app:enabled smith-app=my app box:enabled")
	h.mustRun("stop", "app")
	h.mustRun("destroy", "app", "--purge", "--yes")
	f.want("smith-app=my app box:enabled")
	rec, _, _ = herdrmachines.LoadRecord(herdrRecordPath())
	if rec.Has("s1") {
		t.Fatalf("a removed machine stayed in the record: %+v", rec.Profiles)
	}
	// A machine Smith adds is recorded under the id Herdr gave it.
	h.mustRun("create", "two", "--agent", "fake", "--start")
	f.want("smith-app=my app box:enabled smith-two=two:enabled")
	rec, _, _ = herdrmachines.LoadRecord(herdrRecordPath())
	if len(rec.Profiles) != 1 || rec.Profiles["id1"].Target != "smith-two" {
		t.Fatalf("record after an add = %+v", rec.Profiles)
	}
	h.mustRun("herdr", "off")
	f.want("smith-app=my app box:enabled")
}

// TestHerdrCoreSandboxThroughTheCLI (ADR-0038 D3, D8): --terminal on create,
// the project default, what inspect and project show print, and that a
// herdr-core sandbox is not a machine of the Herdr TUI client.
func TestHerdrCoreSandboxThroughTheCLI(t *testing.T) {
	h := newCLIHarness(t)
	includeManagedConfig(t, h)
	f := installFakeHerdr(t, h, "0.0.0-test")

	// The test image carries no herdr-core yet.
	if _, errOut, code := h.run("create", "core", "--agent", "fake", "--terminal", "herdr-core"); code == 0 || !strings.Contains(errOut, "does not carry herdr-core") {
		t.Fatalf("create on an image without herdr-core: exit %d\n%s", code, errOut)
	}
	h.be.SetImageLabels("smith-runtime:test", map[string]string{"smith.component.herdr-core": "0.1.21", "smith.component.herdr": "0.0.0-test"})
	if _, errOut, code := h.run("create", "bad", "--agent", "fake", "--terminal", "tmux"); code == 0 || !strings.Contains(errOut, "unknown terminal") {
		t.Fatalf("unknown terminal: exit %d\n%s", code, errOut)
	}

	h.mustRun("create", "core", "--agent", "fake", "--terminal", "herdr-core", "--start")
	h.mustRun("create", "tui", "--agent", "fake", "--start")
	// Only the Herdr TUI sandbox became a machine.
	f.want("smith-tui=tui:enabled")
	if out := h.mustRunAll("inspect", "core"); !strings.Contains(out, "herdr-core") {
		t.Fatalf("inspect of the herdr-core sandbox:\n%s", out)
	}
	if out := h.mustRunAll("inspect", "tui"); !strings.Contains(out, "herdr-tui") || strings.Contains(out, "herdr-core") {
		t.Fatalf("inspect of the Herdr TUI sandbox:\n%s", out)
	}

	// The project's default applies to its new sandboxes, and a flag wins.
	h.mustRun("project", "add", "demo")
	h.mustRun("project", "set", "demo", "--agent", "fake", "--terminal", "herdr-core")
	if out := h.mustRunAll("project", "show", "demo"); !strings.Contains(out, "terminal herdr-core") {
		t.Fatalf("project show:\n%s", out)
	}
	h.mustRun("create", "--project", "demo")
	h.mustRun("create", "--project", "demo", "--terminal", "herdr-tui")
	for name, want := range map[string]string{"demo-1": "herdr-core", "demo-2": "herdr-tui"} {
		var info sandbox.SandboxInfo
		h.runJSON(&info, "inspect", name)
		if info.TerminalProvider != want {
			t.Fatalf("%s runs %q, want %q", name, info.TerminalProvider, want)
		}
	}
	if _, errOut, code := h.run("project", "set", "demo", "--terminal", "tmux"); code == 0 || !strings.Contains(errOut, "must be herdr-tui or herdr-core") {
		t.Fatalf("bad project terminal: exit %d\n%s", code, errOut)
	}
	h.mustRun("project", "set", "demo", "--unset", "terminal")
	if out := h.mustRunAll("project", "show", "demo"); strings.Contains(out, "terminal herdr-core") {
		t.Fatalf("project show after --unset terminal:\n%s", out)
	}
}
