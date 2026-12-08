package doctor

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/darkodemic/smith/internal/backend"
	"github.com/darkodemic/smith/internal/hostfacts"
	"github.com/darkodemic/smith/internal/images"
	"github.com/darkodemic/smith/internal/setup"
)

// The VM backend rows (ADR-0037 D1, plan slice 4) appear only while
// backends.qemu.enabled is true: a host without the backend has nothing to
// verify. The rows follow the backend's own Probe (internal/backend/qemu):
// the programs, the devices and the group that opens them, the daemon's
// view of the backend, and the guest image in the daemon's store.

// BackendInfo is one backend the running daemon reports (system.info).
type BackendInfo struct {
	Name          string
	ServerVersion string
}

// ImageStatus is what the daemon says about one image reference.
type ImageStatus struct {
	Present bool
	Digest  string
	// Inputs is the digest of the inputs the stored image was built from
	// (the image's manifest); empty when the daemon does not report it.
	Inputs string
}

// vmISOWriters are the programs smith-imagebuild accepts for the guest
// image's seed and context ISOs, any one of them.
var vmISOWriters = []string{"mkisofs", "genisoimage", "xorrisofs"}

func (r *runner) vm(ctx context.Context) {
	cfg := r.cfg()
	q := cfg.Backends.QEMU
	if !q.Enabled {
		return
	}
	f := r.in.Facts
	r.vmTools()
	devicesOpen := r.vmDevices()
	// The kvm group: the devices are root:kvm on every supported
	// distribution; Arch's udev rule makes them 0666, so there the
	// membership is belt and braces, elsewhere it is the only way in.
	if f.IsMember(cfg.Runtime.Account, "kvm") {
		r.add("vm-kvm-group", "VM backend: kvm group", StatusPass, cfg.Runtime.Account+" is a member of kvm", "")
	} else if devicesOpen {
		r.add("vm-kvm-group", "VM backend: kvm group", StatusWarn, cfg.Runtime.Account+" is not a member of kvm; /dev/kvm and /dev/vhost-vsock are world accessible on this host, so the backend works until a udev rule changes that",
			"`sudo usermod -aG kvm "+cfg.Runtime.Account+"` or `smith install --reapply`")
	} else {
		r.add("vm-kvm-group", "VM backend: kvm group", StatusFail, cfg.Runtime.Account+" is not a member of kvm and cannot open /dev/kvm",
			"`sudo usermod -aG kvm "+cfg.Runtime.Account+"` (the kvm group arrives with the QEMU package), then `sudo systemctl restart smithd.service`")
	}
	r.vmBackend(ctx)
	r.vmImage(ctx)
	r.vmToolsGeneration(ctx)
}

// vmToolsGeneration checks that a tools generation exists for the guests:
// Claude Code, Codex and Herdr live on the host, not in the guest image
// (ADR-0037 D7), and the daily refresh makes the generation.
func (r *runner) vmToolsGeneration(ctx context.Context) {
	if r.in.RefreshStatus == nil {
		return
	}
	st, err := r.in.RefreshStatus(ctx)
	switch {
	case err != nil:
		return // the image-refresh row already says the daemon is down
	case st.ToolsGeneration != "":
		r.add("vm-tools-generation", "VM backend: tools generation", StatusPass, st.ToolsGeneration+" is current; VM sandboxes get it at their next start", "")
	default:
		detail := "no tools generation yet: VM sandboxes have no Claude Code, Codex or Herdr"
		if st.ToolsError != "" {
			detail = st.ToolsError
		}
		r.add("vm-tools-generation", "VM backend: tools generation", StatusFail, detail, "`smith image refresh` downloads and verifies the components into the first generation (the daily refresh does it by itself when enabled)")
	}
}

// vmTools checks the programs the backend starts, by the configured paths
// for the three it names and on PATH for qemu-img and the ISO writer.
func (r *runner) vmTools() {
	cfg := r.cfg()
	q := cfg.Backends.QEMU
	f := r.in.Facts
	var missing, present []string
	for _, p := range []string{q.Binary, q.Virtiofsd, q.Passt} {
		if r.in.FileExists != nil && !r.in.FileExists(p) {
			missing = append(missing, p)
		} else {
			present = append(present, filepath.Base(p))
		}
	}
	if t := f.Tools["qemu-system-x86_64"]; t.Present && t.Version != "" {
		present = append(present, "qemu "+t.Version)
	}
	if t := f.Tools["qemu-img"]; t.Present {
		present = append(present, "qemu-img")
	} else {
		missing = append(missing, "qemu-img")
	}
	iso := ""
	for _, w := range vmISOWriters {
		if f.Tools[w].Present {
			iso = w
			break
		}
	}
	if iso == "" {
		missing = append(missing, "an ISO writer ("+strings.Join(vmISOWriters, ", ")+")")
	} else {
		present = append(present, iso)
	}
	if len(missing) > 0 {
		remedy := "`smith install --reapply` installs the VM backend's packages"
		if pkgs, _, err := setup.VMPackages(f.Family); err == nil {
			remedy += " (" + strings.Join(pkgs, ", ") + ")"
		}
		r.add("vm-tools", "VM backend: host programs", StatusFail, "missing: "+strings.Join(missing, ", "), remedy+"; a different path goes into backends.qemu of the configuration")
		return
	}
	r.add("vm-tools", "VM backend: host programs", StatusPass, strings.Join(present, ", "), "")
}

// vmDevices checks /dev/kvm and /dev/vhost-vsock and reports whether both
// are open to everyone (Arch's udev rule), which the group row reads.
func (r *runner) vmDevices() bool {
	f := r.in.Facts
	if r.in.FileExists == nil {
		r.add("vm-devices", "VM backend: devices", StatusWarn, "/dev/kvm and /dev/vhost-vsock were not checked", "")
		return false
	}
	var missing []string
	worldOpen := true
	for _, dev := range []string{"/dev/kvm", "/dev/vhost-vsock"} {
		if !r.in.FileExists(dev) {
			missing = append(missing, dev)
			worldOpen = false
			continue
		}
		if r.in.DirOwner == nil {
			worldOpen = false
			continue
		}
		st, err := r.in.DirOwner(dev)
		if err != nil || st.Mode.Perm()&0o006 != 0o006 {
			worldOpen = false
		}
	}
	if len(missing) == 0 {
		r.add("vm-devices", "VM backend: devices", StatusPass, "/dev/kvm and /dev/vhost-vsock present", "")
		return worldOpen
	}
	modules := filepath.Join("/lib/modules", f.Kernel)
	switch {
	case f.Kernel != "" && !r.in.FileExists(modules):
		// The kernel package was updated under the running kernel: its
		// modules are gone from disk, so a module not yet loaded
		// (vhost_vsock loads on first use) cannot load any more. This is
		// what blocked the first VM test on the reference workstation.
		r.add("vm-devices", "VM backend: devices", StatusFail, fmt.Sprintf("missing: %s; the running kernel %s has no modules under %s, so vhost_vsock cannot load", strings.Join(missing, ", "), f.Kernel, modules),
			"the kernel was updated since boot: reboot into the installed kernel")
	case strings.Contains(strings.Join(missing, ","), "/dev/kvm"):
		r.add("vm-devices", "VM backend: devices", StatusFail, "missing: "+strings.Join(missing, ", "),
			"enable virtualization in the firmware and load the kvm module (`modprobe kvm_amd` or `kvm_intel`); a guest VM or a container host without nested virtualization has no /dev/kvm")
	default:
		r.add("vm-devices", "VM backend: devices", StatusFail, "missing: "+strings.Join(missing, ", "),
			"`sudo modprobe vhost_vsock` loads the module; it loads by itself the first time a QEMU opens the device")
	}
	return false
}

// vmBackend is the daemon's own view of the backend: it probed it at start
// as the runtime account, which the operator cannot do.
func (r *runner) vmBackend(ctx context.Context) {
	if r.in.DaemonBackends == nil {
		r.add("vm-backend", "VM backend: smithd", StatusUnsupported, "the daemon's backend list is not wired into this build", "")
		return
	}
	list, err := r.in.DaemonBackends(ctx)
	if err != nil {
		if r.in.UnitActive != nil && r.in.UnitActive("smithd.service") == hostfacts.No {
			r.add("vm-backend", "VM backend: smithd", StatusFail, "smithd.service is not active; it probes the VM backend as the runtime account at every start",
				"`systemctl status smithd.service` shows why it is down (a failing VM backend probe is one cause); `sudo systemctl restart smithd.service`")
			return
		}
		r.add("vm-backend", "VM backend: smithd", StatusWarn, "smithd does not answer, so its view of the VM backend is unknown: "+err.Error(), "ask again once the daemon is up: `smith info`")
		return
	}
	for _, b := range list {
		if b.Name == backend.BackendQEMU {
			r.add("vm-backend", "VM backend: smithd", StatusPass, "probed by smithd as the runtime account: "+strings.TrimSpace(b.ServerVersion), "")
			return
		}
	}
	r.add("vm-backend", "VM backend: smithd", StatusFail, "smithd runs without the VM backend although backends.qemu.enabled is true",
		"the daemon started before the configuration changed, or it is older than this smith: `sudo systemctl restart smithd.service`")
}

// vmImage checks that the guest image the lock names is in the daemon's
// guest image store.
func (r *runner) vmImage(ctx context.Context) {
	if r.in.Lock == nil {
		r.add("vm-image", "VM backend: guest image", StatusWarn, "no image lock, so the guest image tag is unknown", "")
		return
	}
	ref := images.DefaultTag(r.in.Lock, images.RecipeVM)
	if r.in.ImageStatus == nil {
		r.add("vm-image", "VM backend: guest image", StatusUnsupported, ref+": the image store is not wired into this build", "")
		return
	}
	st, err := r.in.ImageStatus(ctx, ref)
	switch {
	case err != nil:
		r.add("vm-image", "VM backend: guest image", StatusWarn, ref+": smithd does not answer: "+err.Error(), "ask again once the daemon is up")
	case !st.Present:
		r.add("vm-image", "VM backend: guest image", StatusFail, ref+" is not in the guest image store; VM sandboxes cannot be created",
			"`smith install --only image` builds it (a QEMU build boot of the pinned Ubuntu cloud image, minutes) and imports it; or `smith image import --vm DIR` with a build from `task image-vm`")
	default:
		r.vmImageCurrent(ctx, ref, st)
	}
}

// vmImageCurrent compares the stored guest image with what this build
// would make. The daemon and the guest image are two halves of one
// contract (session unit, session-init, network): on the reference
// workstation a daemon newer than the image left the guest booting for
// two minutes and every start timed out, while this row said PASS
// (13 November 2026). A build that cannot be asked leaves the row PASS
// and says that nothing was compared.
func (r *runner) vmImageCurrent(ctx context.Context, ref string, st ImageStatus) {
	detail := ref + " " + shortDigest(st.Digest)
	if r.in.BuildInputs == nil || st.Inputs == "" {
		r.add("vm-image", "VM backend: guest image", StatusPass, detail, "")
		return
	}
	want, err := r.in.BuildInputs(ctx, images.RecipeVM)
	switch {
	case err != nil:
		r.add("vm-image", "VM backend: guest image", StatusPass, detail+"; not compared with this build ("+firstLine(err.Error())+")", "")
	case want != st.Inputs:
		r.add("vm-image", "VM backend: guest image", StatusWarn,
			detail+" was built from other inputs than this build makes ("+shortDigest(st.Inputs)+" instead of "+shortDigest(want)+"); new VM sandboxes still boot from it and may not match this smithd",
			"`smith install --only image` rebuilds and imports it (add `--allow-unpinned-helpers` in a development tree); recreate or `smith upgrade` the VM sandboxes that pin the old one")
	default:
		r.add("vm-image", "VM backend: guest image", StatusPass, detail+", matches this build", "")
	}
}

func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}

func shortDigest(d string) string {
	d = strings.TrimPrefix(d, "sha256:")
	if len(d) > 12 {
		return d[:12]
	}
	return d
}
