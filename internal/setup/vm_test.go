package setup

import (
	"context"
	"strings"
	"testing"

	"github.com/darkodemic/smith/internal/config"
	"github.com/darkodemic/smith/internal/hostfacts"
)

// vmPlan builds an install plan with the VM backend enabled (ADR-0037,
// slice 4).
func vmPlan(t *testing.T, f *hostfacts.Facts) *Plan {
	t.Helper()
	cfg := config.Default()
	cfg.Backends.QEMU.Enabled = true
	p, err := Build(Inputs{Config: cfg, Lock: testLock(t), Facts: f, Answers: remoteAnswers(), Operator: "alice", DistDir: "/opt/dist", DistFiles: allBinaries, Completions: testCompletions})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	return p
}

func joinedCommands(s Step) string {
	var lines []string
	for _, c := range s.Commands {
		lines = append(lines, strings.Join(c, " "))
	}
	return strings.Join(lines, "\n")
}

func TestVMBackendAddsPackagesGroupAndDirectoriesOnlyWhenEnabled(t *testing.T) {
	off := buildPlan(t, refHostFacts(t), remoteAnswers())
	for _, s := range []string{"packages", "accounts", "directories"} {
		if c := joinedCommands(findStep(t, off, s)); strings.Contains(c, "qemu") || strings.Contains(c, "kvm") || strings.Contains(c, "images/vm") || strings.Contains(c, "/tools") {
			t.Fatalf("a plan without the VM backend must not plan its parts in %s:\n%s", s, c)
		}
	}
	if m := off.State.Installed; m.VMBackend || len(m.RuntimeInGroups) != 0 {
		t.Fatalf("manifest without the VM backend = %+v", m)
	}
	// The per-sandbox directory is there for both backends.
	if !strings.Contains(joinedCommands(findStep(t, off, "directories")), PrimInstallDir+" /var/lib/smith/sandboxes 0750 smith-runtime smith-runtime") {
		t.Fatal("the sandboxes directory is created for every install")
	}

	on := vmPlan(t, refHostFacts(t))
	pkgs := joinedCommands(findStep(t, on, "packages"))
	for _, want := range []string{"qemu-base", "qemu-img", "virtiofsd", "cdrtools"} {
		if !strings.Contains(pkgs, want) {
			t.Fatalf("packages step lacks %s:\n%s", want, pkgs)
		}
	}
	if strings.Count(pkgs, " passt") != 1 {
		t.Fatalf("passt must be listed once:\n%s", pkgs)
	}
	accounts := joinedCommands(findStep(t, on, "accounts"))
	if !strings.Contains(accounts, PrimIfGroup+" kvm -- usermod -aG kvm smith-runtime") {
		t.Fatalf("accounts step must add the runtime account to kvm behind the group guard:\n%s", accounts)
	}
	dirs := joinedCommands(findStep(t, on, "directories"))
	for _, want := range []string{
		PrimInstallDir + " /var/lib/smith/images 0750 smith-runtime smith-control",
		PrimInstallDir + " /var/lib/smith/images/vm 0750 smith-runtime smith-control",
		PrimInstallDir + " /var/lib/smith/tools 0755 smith-runtime smith-runtime",
	} {
		if !strings.Contains(dirs, want) {
			t.Fatalf("directories step lacks %q:\n%s", want, dirs)
		}
	}
	m := on.State.Installed
	if !m.VMBackend || strings.Join(m.RuntimeInGroups, ",") != "kvm" {
		t.Fatalf("manifest = vm %v groups %v", m.VMBackend, m.RuntimeInGroups)
	}
	var noted bool
	for _, n := range on.Notes {
		noted = noted || strings.Contains(n, "group kvm does not exist yet")
	}
	if !noted {
		t.Fatalf("a host without the kvm group gets a note; notes = %v", on.Notes)
	}
	if off.Hash() == on.Hash() {
		t.Fatal("enabling the VM backend changes the plan")
	}
}

func TestVMBackendDropInAllowsVsockOnlyWhenEnabled(t *testing.T) {
	// smithd dials the guests' control channel over AF_VSOCK from its own
	// process; the static unit's RestrictAddressFamilies= has no AF_VSOCK,
	// and the host drop-in extends the list only when the backend is on.
	// The devices stay behind PrivateDevices=yes: the probe opens them in
	// the user manager instead (T2 on the reference host, 13 November 2026).
	off, err := HostDropIn("smithd.service", HostValues{RuntimeUID: 4711, ProxyPort: 3130})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(off, "AF_VSOCK") {
		t.Fatalf("a drop-in without the VM backend must not widen the address families:\n%s", off)
	}
	on, err := HostDropIn("smithd.service", HostValues{RuntimeUID: 4711, ProxyPort: 3130, VMBackend: true})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(on, "\nRestrictAddressFamilies=AF_VSOCK\n") {
		t.Fatalf("the drop-in with the VM backend must add AF_VSOCK:\n%s", on)
	}
	for _, forbidden := range []string{"PrivateDevices", "DeviceAllow", "DevicePolicy"} {
		if strings.Contains(directives(on), forbidden+"=") {
			t.Fatalf("the drop-in must not open devices to the daemon (%s):\n%s", forbidden, on)
		}
	}
	plan := vmPlan(t, refHostFacts(t))
	var found bool
	for _, f := range findStep(t, plan, "systemd-units").Files {
		if f.Path == HostDropInPath("smithd.service") {
			found = true
			if !strings.Contains(f.Content, "RestrictAddressFamilies=AF_VSOCK") {
				t.Fatalf("the planned smithd drop-in lacks AF_VSOCK:\n%s", f.Content)
			}
		}
	}
	if !found {
		t.Fatal("the plan writes no smithd drop-in")
	}
}

func TestVMBackendUninstallLeavesKvmAndPowersOffTheGuests(t *testing.T) {
	install := vmPlan(t, refHostFacts(t))
	st := install.State
	for i := range st.Installed.Binaries {
		st.Installed.Binaries[i].SHA256 = "aaaa"
	}
	un, err := BuildUninstall(UninstallInputs{Config: config.Default(), Facts: installedFacts(t, install), State: &st, Answers: UninstallAnswers{}})
	if err != nil {
		t.Fatal(err)
	}
	sandboxes := joinedCommands(findStep(t, un, "sandboxes"))
	if !strings.Contains(sandboxes, PrimStopRuntimeVMs+" smith-runtime ") {
		t.Fatalf("the sandboxes step powers off the VM runtimes:\n%s", sandboxes)
	}
	if strings.Index(sandboxes, PrimStopRuntimeVMs) > strings.Index(sandboxes, PrimStopRuntimeContainers) {
		t.Fatalf("VM runtimes stop before the containers:\n%s", sandboxes)
	}
	accounts := findStep(t, un, "accounts")
	joined := joinedCommands(accounts)
	if !strings.Contains(joined, PrimIfMember+" smith-runtime kvm -- gpasswd -d smith-runtime kvm") {
		t.Fatalf("the accounts step removes the kvm membership behind the member guard:\n%s", joined)
	}
	state := findStep(t, un, "state")
	if !strings.Contains(state.Description, "images/vm") || !strings.Contains(state.Description, "--purge-data") {
		t.Fatalf("the state step names the VM data that stays: %s", state.Description)
	}
	// Without the VM backend in the manifest none of it is planned.
	plain := uninstallPlan(t, false)
	if c := joinedCommands(findStep(t, plain, "sandboxes")); strings.Contains(c, PrimStopRuntimeVMs) {
		t.Fatalf("no VM power-off without the VM backend:\n%s", c)
	}
}

func TestVMPackagesPerFamilyAndWithPackages(t *testing.T) {
	for _, f := range []hostfacts.Family{hostfacts.FamilyArch, hostfacts.FamilyDebian, hostfacts.FamilyFedora, hostfacts.FamilySUSE, hostfacts.FamilyRHEL} {
		pkgs, notes, err := VMPackages(f)
		if err != nil || len(pkgs) < 4 || len(notes) == 0 {
			t.Fatalf("%s: %v %v %v", f, pkgs, notes, err)
		}
		set, err := Dependencies(f, testLock(t))
		if err != nil {
			t.Fatal(err)
		}
		with := set.WithPackages(pkgs)
		last := with.Install[len(with.Install)-1]
		for _, p := range pkgs {
			if !containsString(with.Packages, p) || !containsString(last, p) {
				t.Fatalf("%s: %s missing from the set %v / %v", f, p, with.Packages, last)
			}
		}
		if len(set.Install[len(set.Install)-1]) == len(last) {
			t.Fatalf("%s: the install command did not grow", f)
		}
		if count(with.Packages, "passt") != 1 {
			t.Fatalf("%s: passt listed %d times", f, count(with.Packages, "passt"))
		}
	}
	if _, _, err := VMPackages(hostfacts.Family("plan9")); err == nil {
		t.Fatal("an unknown family is refused")
	}
}

func containsString(list []string, s string) bool { return count(list, s) > 0 }

func count(list []string, s string) int {
	n := 0
	for _, x := range list {
		if x == s {
			n++
		}
	}
	return n
}

func TestStopRuntimeVMsPrimitive(t *testing.T) {
	ctx := context.Background()
	var out strings.Builder
	// No units: nothing to stop, nothing run as the account afterwards.
	a, runs := primApplier(map[string]string{}, nil)
	if err := a.primitive(ctx, []string{PrimStopRuntimeVMs, "smith-runtime", "997"}, &out); err != nil {
		t.Fatal(err)
	}
	if len(*runs) != 1 || !strings.Contains(out.String(), "no VM runtimes") {
		t.Fatalf("runs = %v out = %s", *runs, out.String())
	}
	// Units present: the slice is stopped as the account. The QMP sockets
	// are looked for under /run/user/997, which does not exist here, so
	// the power-off request is skipped and the stop follows at once.
	out.Reset()
	a, runs = primApplier(nil, nil)
	a.Run = func(_ context.Context, argv []string) (string, error) {
		*runs = append(*runs, argv)
		if strings.HasSuffix(strings.Join(argv, " "), "list-units --plain --no-legend smith-vm-*.service") {
			return "smith-vm-abc-run1.service loaded active running Smith VM\nsmith-vm-abc-run1-net.service loaded active running passt\n", nil
		}
		return "", nil
	}
	if err := a.primitive(ctx, []string{PrimStopRuntimeVMs, "smith-runtime", "997"}, &out); err != nil {
		t.Fatal(err)
	}
	last := strings.Join((*runs)[len(*runs)-1], " ")
	if !strings.HasPrefix(last, "systemd-run --machine=smith-runtime@.host --user --pipe --wait --collect --quiet /usr/bin/env") || !strings.HasSuffix(last, "systemctl --user stop smith-vm.slice") {
		t.Fatalf("stop argv = %s", last)
	}
	// A user manager that does not answer is not an error.
	out.Reset()
	a, _ = primApplier(nil, map[string]bool{strings.Join(append(asUser("smith-runtime", "PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"), "systemctl", "--user", "list-units", "--plain", "--no-legend", "smith-vm-*.service"), " "): true})
	if err := a.primitive(ctx, []string{PrimStopRuntimeVMs, "smith-runtime", "997"}, &out); err != nil || !strings.Contains(out.String(), "does not answer") {
		t.Fatalf("err = %v out = %s", err, out.String())
	}
}
