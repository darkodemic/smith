package doctor

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/darkodemic/smith/internal/config"
	"github.com/darkodemic/smith/internal/hostfacts"
)

// vmInputs is a host with the VM backend enabled where everything is in
// place; the tests take pieces away.
func vmInputs(t *testing.T) (Inputs, map[string]bool) {
	t.Helper()
	f := facts(t)
	f.Kernel = "7.2.14-arch1-1"
	f.Accounts["smith-runtime"] = hostfacts.Account{Name: "smith-runtime", Exists: true, UID: 956, GID: 956}
	f.GroupMembers = map[string][]string{"kvm": {"smith-runtime"}}
	for _, tl := range []string{"qemu-system-x86_64", "qemu-img", "mkisofs"} {
		f.Tools[tl] = hostfacts.Tool{Name: tl, Present: true, Version: "11.1.3"}
	}
	cfg := config.Default()
	cfg.Backends.QEMU.Enabled = true
	present := map[string]bool{
		cfg.Backends.QEMU.Binary: true, cfg.Backends.QEMU.Virtiofsd: true, cfg.Backends.QEMU.Passt: true,
		"/dev/kvm": true, "/dev/vhost-vsock": true, "/lib/modules/7.2.14-arch1-1": true,
	}
	in := Inputs{Facts: f, Config: cfg, Lock: lock(t), FileExists: func(p string) bool { return present[p] },
		DirOwner: func(string) (DirOwner, error) { return DirOwner{Mode: os.FileMode(0o660)}, nil },
		DaemonBackends: func(context.Context) ([]BackendInfo, error) {
			return []BackendInfo{{Name: "docker-rootless", ServerVersion: "29.7.2"}, {Name: "qemu", ServerVersion: "QEMU emulator version 11.1.3"}}, nil
		},
		ImageStatus: func(_ context.Context, ref string) (ImageStatus, error) {
			return ImageStatus{Present: true, Digest: "sha256:0967893351234567"}, nil
		},
	}
	return in, present
}

func TestVMRowsAppearOnlyWithTheBackendEnabled(t *testing.T) {
	in, _ := vmInputs(t)
	r := Run(context.Background(), in)
	for _, id := range []string{"vm-tools", "vm-devices", "vm-kvm-group", "vm-backend", "vm-image"} {
		if c := byID(r, id); c.Status != StatusPass {
			t.Errorf("%s = %s (%s)", id, c.Status, c.Detail)
		}
	}
	if c := byID(r, "vm-image"); !strings.Contains(c.Detail, "smith-runtime-vm") && !strings.Contains(c.Detail, "096789335123") {
		t.Errorf("vm-image detail = %s", c.Detail)
	}
	in.Config.Backends.QEMU.Enabled = false
	r = Run(context.Background(), in)
	if c := byID(r, "vm-tools"); c.Status != "MISSING" {
		t.Fatalf("no VM rows while the backend is off, got %+v", c)
	}
}

func TestVMDevicesExplainAKernelUpdatedSinceBoot(t *testing.T) {
	in, present := vmInputs(t)
	present["/dev/vhost-vsock"] = false
	present["/lib/modules/7.2.14-arch1-1"] = false
	c := byID(Run(context.Background(), in), "vm-devices")
	if c.Status != StatusFail || !strings.Contains(c.Detail, "no modules under /lib/modules/7.2.14-arch1-1") || !strings.Contains(c.Remediation, "reboot") {
		t.Fatalf("vm-devices = %+v", c)
	}
	present["/lib/modules/7.2.14-arch1-1"] = true
	c = byID(Run(context.Background(), in), "vm-devices")
	if c.Status != StatusFail || !strings.Contains(c.Remediation, "modprobe vhost_vsock") {
		t.Fatalf("vm-devices with modules on disk = %+v", c)
	}
	// Without the device the group row cannot fall back on world access.
	if g := byID(Run(context.Background(), in), "vm-kvm-group"); g.Status != StatusPass {
		t.Fatalf("a member passes regardless of the devices: %+v", g)
	}
}

func TestVMKvmGroupWarnsOnWorldOpenDevices(t *testing.T) {
	in, _ := vmInputs(t)
	in.Facts.GroupMembers = map[string][]string{}
	if c := byID(Run(context.Background(), in), "vm-kvm-group"); c.Status != StatusFail || !strings.Contains(c.Remediation, "usermod -aG kvm smith-runtime") {
		t.Fatalf("not a member, 0660 devices = %+v", c)
	}
	in.DirOwner = func(string) (DirOwner, error) { return DirOwner{Mode: os.FileMode(0o666)}, nil }
	if c := byID(Run(context.Background(), in), "vm-kvm-group"); c.Status != StatusWarn {
		t.Fatalf("not a member, 0666 devices = %+v", c)
	}
}

func TestVMToolsNameTheMissingProgramsAndPackages(t *testing.T) {
	in, present := vmInputs(t)
	present[in.Config.Backends.QEMU.Virtiofsd] = false
	delete(in.Facts.Tools, "mkisofs")
	c := byID(Run(context.Background(), in), "vm-tools")
	if c.Status != StatusFail || !strings.Contains(c.Detail, "virtiofsd") || !strings.Contains(c.Detail, "ISO writer") || !strings.Contains(c.Remediation, "qemu-base") {
		t.Fatalf("vm-tools = %+v", c)
	}
}

func TestVMBackendRowFollowsTheDaemon(t *testing.T) {
	in, _ := vmInputs(t)
	in.DaemonBackends = func(context.Context) ([]BackendInfo, error) {
		return []BackendInfo{{Name: "docker-rootless"}}, nil
	}
	if c := byID(Run(context.Background(), in), "vm-backend"); c.Status != StatusFail || !strings.Contains(c.Remediation, "restart smithd") {
		t.Fatalf("daemon without qemu = %+v", c)
	}
	in.DaemonBackends = func(context.Context) ([]BackendInfo, error) { return nil, errors.New("connection refused") }
	if c := byID(Run(context.Background(), in), "vm-backend"); c.Status != StatusWarn {
		t.Fatalf("daemon down, unit state unknown = %+v", c)
	}
	in.UnitActive = func(string) hostfacts.TriState { return hostfacts.No }
	if c := byID(Run(context.Background(), in), "vm-backend"); c.Status != StatusFail || !strings.Contains(c.Detail, "not active") {
		t.Fatalf("daemon down, unit inactive = %+v", c)
	}
	in.DaemonBackends = nil
	if c := byID(Run(context.Background(), in), "vm-backend"); c.Status != StatusUnsupported {
		t.Fatalf("not wired = %+v", c)
	}
}

func TestVMImageRowAsksTheDaemon(t *testing.T) {
	in, _ := vmInputs(t)
	in.ImageStatus = func(context.Context, string) (ImageStatus, error) { return ImageStatus{}, nil }
	if c := byID(Run(context.Background(), in), "vm-image"); c.Status != StatusFail || !strings.Contains(c.Remediation, "smith install --only image") {
		t.Fatalf("absent image = %+v", c)
	}
	in.ImageStatus = func(context.Context, string) (ImageStatus, error) { return ImageStatus{}, errors.New("down") }
	if c := byID(Run(context.Background(), in), "vm-image"); c.Status != StatusWarn {
		t.Fatalf("daemon down = %+v", c)
	}
	in.Lock = nil
	if c := byID(Run(context.Background(), in), "vm-image"); c.Status != StatusWarn || !strings.Contains(c.Detail, "no image lock") {
		t.Fatalf("no lock = %+v", c)
	}
}

func TestVMImageRowWarnsAboutAnImageOlderThanThisBuild(t *testing.T) {
	// On the reference host a smithd newer than the stored guest image left the guest
	// booting for two minutes while this row said PASS (13 November 2026).
	in, _ := vmInputs(t)
	in.ImageStatus = func(context.Context, string) (ImageStatus, error) {
		return ImageStatus{Present: true, Digest: "sha256:" + strings.Repeat("a", 64), Inputs: "sha256:" + strings.Repeat("1", 64)}, nil
	}
	in.BuildInputs = func(_ context.Context, recipe string) (string, error) {
		if recipe != "vm" {
			t.Fatalf("recipe = %q", recipe)
		}
		return "sha256:" + strings.Repeat("2", 64), nil
	}
	c := byID(Run(context.Background(), in), "vm-image")
	if c.Status != StatusWarn || !strings.Contains(c.Detail, "other inputs") || !strings.Contains(c.Remediation, "smith install --only image") {
		t.Fatalf("stale image = %+v", c)
	}
	in.BuildInputs = func(context.Context, string) (string, error) { return "sha256:" + strings.Repeat("1", 64), nil }
	if c := byID(Run(context.Background(), in), "vm-image"); c.Status != StatusPass || !strings.Contains(c.Detail, "matches this build") {
		t.Fatalf("current image = %+v", c)
	}
	// No builder at hand: nothing is compared and the row says so.
	in.BuildInputs = func(context.Context, string) (string, error) {
		return "", errors.New("smith-imagebuild is not next to smith\nsecond line")
	}
	if c := byID(Run(context.Background(), in), "vm-image"); c.Status != StatusPass || !strings.Contains(c.Detail, "not compared") || strings.Contains(c.Detail, "second line") {
		t.Fatalf("no builder = %+v", c)
	}
	// A daemon that reports no inputs (an older one) is not a finding.
	in.ImageStatus = func(context.Context, string) (ImageStatus, error) {
		return ImageStatus{Present: true, Digest: "sha256:" + strings.Repeat("a", 64)}, nil
	}
	if c := byID(Run(context.Background(), in), "vm-image"); c.Status != StatusPass {
		t.Fatalf("no inputs reported = %+v", c)
	}
}

func TestVMToolsGenerationRowFollowsTheRefreshStatus(t *testing.T) {
	in, _ := vmInputs(t)
	in.RefreshStatus = func(context.Context) (RefreshStatus, error) {
		return RefreshStatus{Enabled: true, ToolsGeneration: "20261107T030405Z"}, nil
	}
	if c := byID(Run(context.Background(), in), "vm-tools-generation"); c.Status != StatusPass || !strings.Contains(c.Detail, "20261107T030405Z") {
		t.Fatalf("with a generation = %+v", c)
	}
	in.RefreshStatus = func(context.Context) (RefreshStatus, error) {
		return RefreshStatus{Enabled: true, ToolsError: "no tools generation under /var/lib/smith/tools"}, nil
	}
	if c := byID(Run(context.Background(), in), "vm-tools-generation"); c.Status != StatusFail || !strings.Contains(c.Remediation, "smith image refresh") {
		t.Fatalf("without a generation = %+v", c)
	}
	in.RefreshStatus = func(context.Context) (RefreshStatus, error) { return RefreshStatus{}, errors.New("down") }
	if c := byID(Run(context.Background(), in), "vm-tools-generation"); c.Status != "MISSING" {
		t.Fatalf("daemon down adds no row: %+v", c)
	}
	in.RefreshStatus = nil
	if c := byID(Run(context.Background(), in), "vm-tools-generation"); c.Status != "MISSING" {
		t.Fatalf("not wired adds no row: %+v", c)
	}
}
