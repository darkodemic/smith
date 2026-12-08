// Package qemu is the VM backend of ADR-0037: a sandbox is a QEMU/KVM
// guest booted from the guest image the vmimage store holds, with its
// persistent directories shared through virtiofs, its network through
// passt and its control channel through vsock. Every process of a runtime
// is a transient systemd unit in the sandbox's slice of the runtime
// account's user manager, so that the aggregate limits apply and a daemon
// restart leaves running guests alone.
package qemu

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"errors"
	"fmt"
	"log/slog"
	"math/big"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/darkodemic/smith/internal/backend"
	"github.com/darkodemic/smith/internal/config"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/vmimage"
	"github.com/darkodemic/smith/internal/vmseed"
)

// Guest network constants (ADR-0037 D4, ADR-0009): passt gives the guest
// a fixed private address, and the gateway address maps to the host
// loopback, where smith-egress listens. They mirror the RootlessKit
// convention so that the proxy URL smithd writes is the same for both
// backends. The guest gets no resolver: the host's nftables rule drops
// every packet of the runtime account that is not for the proxy or a
// relay, DNS included (handover A11), so a forwarded resolver would only
// make every lookup wait for a timeout; names are resolved by the proxy.
const (
	GuestAddress = "10.0.2.100"
	GuestNetmask = "24"
	GuestGateway = "10.0.2.2"
)

// Options configure the backend.
type Options struct {
	StateDir string
	Config   config.QEMUBackend
	Images   vmimage.Store
	// User is the sandbox account inside the guest ("dev").
	User string
	// ToolsDir is the host directory shared read-only as /opt/smith-tools
	// (the tools generation, ADR-0037 D7); it may be empty until a refresh
	// fills it.
	ToolsDir string
	Logger   *slog.Logger
	// Exec runs a host program and returns its combined output; nil runs
	// it. Tests inject a recorder.
	Exec func(ctx context.Context, name string, args ...string) (string, error)
	// Systemd drives the user manager; nil uses the real one.
	Systemd *systemd
	// DefaultMemoryMiB is the guest memory of a sandbox without a limit.
	DefaultMemoryMiB int
	// SocketRoot is the short directory the runs' unix sockets live in;
	// empty means XDG_RUNTIME_DIR/smith-vm or /tmp/smith-vm-<uid>.
	SocketRoot string
	// HostUID and HostGID are the ids the share daemons run with: the
	// runtime account's uid and primary gid from the account database,
	// which is what the user manager gives its units. Zero means the
	// current account's entry. They are not the daemon's effective ids:
	// smithd.service sets Group=smith-control, and a virtiofsd under
	// --sandbox namespace can only assign its own ids, so a guest id
	// translated to any other host gid fails every create with EINVAL
	// (T2 on the reference host, 13 November 2026).
	HostUID, HostGID int
}

// Backend implements backend.Backend and the optional capabilities a VM
// sandbox needs.
type Backend struct {
	stateDir   string
	cfg        config.QEMUBackend
	images     vmimage.Store
	user       string
	toolsDir   string
	log        *slog.Logger
	execFn     func(ctx context.Context, name string, args ...string) (string, error)
	sd         systemd
	memMiB     int
	probed     bool
	version    string
	socketRoot string
	// uid and gid are the host ids the shares translate the guest's dev
	// account to (Options.HostUID, HostGID).
	uid, gid string
}

// New returns a backend; nothing is probed until Probe.
func New(o Options) (*Backend, error) {
	if o.StateDir == "" || !filepath.IsAbs(o.StateDir) {
		return nil, ops.New(ops.CategoryInvalidInput, "the QEMU backend needs an absolute state directory")
	}
	if o.Images.Dir == "" {
		o.Images.Dir = filepath.Join(o.StateDir, "images", "vm")
	}
	if o.User == "" {
		o.User = "dev"
	}
	if o.ToolsDir == "" {
		o.ToolsDir = filepath.Join(o.StateDir, "tools", "current")
	}
	if o.Logger == nil {
		o.Logger = slog.Default()
	}
	if o.DefaultMemoryMiB <= 0 {
		o.DefaultMemoryMiB = 4096
	}
	if o.SocketRoot == "" {
		if xdg := os.Getenv("XDG_RUNTIME_DIR"); xdg != "" {
			o.SocketRoot = filepath.Join(xdg, "smith-vm")
		} else {
			o.SocketRoot = filepath.Join(os.TempDir(), "smith-vm-"+strconv.Itoa(os.Getuid()))
		}
	}
	if o.HostUID == 0 && o.HostGID == 0 {
		me, err := user.Current()
		if err != nil {
			return nil, ops.Wrap(ops.CategoryInternal, err, "cannot read the runtime account's entry")
		}
		if o.HostUID, err = strconv.Atoi(me.Uid); err != nil {
			return nil, ops.Wrap(ops.CategoryInternal, err, "cannot parse the runtime account's uid "+me.Uid)
		}
		if o.HostGID, err = strconv.Atoi(me.Gid); err != nil {
			return nil, ops.Wrap(ops.CategoryInternal, err, "cannot parse the runtime account's gid "+me.Gid)
		}
	}
	b := &Backend{stateDir: o.StateDir, cfg: o.Config, images: o.Images, user: o.User, toolsDir: o.ToolsDir, log: o.Logger, execFn: o.Exec, memMiB: o.DefaultMemoryMiB, socketRoot: o.SocketRoot,
		uid: strconv.Itoa(o.HostUID), gid: strconv.Itoa(o.HostGID)}
	if o.Systemd != nil {
		b.sd = *o.Systemd
	}
	return b, nil
}

func (b *Backend) exec(ctx context.Context, name string, args ...string) (string, error) {
	if b.execFn != nil {
		return b.execFn(ctx, name, args...)
	}
	out, err := exec.CommandContext(ctx, name, args...).CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

// qemuImg is qemu-img next to the QEMU binary, or on PATH.
func (b *Backend) qemuImg() string {
	if p := filepath.Join(filepath.Dir(b.cfg.Binary), "qemu-img"); fileExists(p) {
		return p
	}
	return "qemu-img"
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

// deviceProbe is the shell command the device check runs inside the user
// manager: it opens both devices read-write, as QEMU will, and fails with
// the shell's own message when one of them cannot be opened.
const deviceProbe = "exec 3<>/dev/kvm 4<>/dev/vhost-vsock"

// Probe implements backend.Backend: the host programs, the devices the
// runtime account must open and its user manager.
//
// The devices are opened in a transient unit of the user manager, not in
// this process: smithd.service runs with PrivateDevices=yes, so its own
// /dev has neither of them, while the guests run as units of the user
// manager, where the devices are visible and the account's kvm membership
// counts. The check therefore happens exactly where QEMU will open them.
func (b *Backend) Probe(ctx context.Context) (backend.Capabilities, error) {
	for _, p := range []string{b.cfg.Binary, b.cfg.Virtiofsd, b.cfg.Passt} {
		if !fileExists(p) {
			return backend.Capabilities{}, ops.New(ops.CategoryPrecondition, "VM backend program missing: "+p).
				WithRemediation("install the QEMU, virtiofsd and passt packages (ADR-0037 D1) or correct backends.qemu in the configuration")
		}
	}
	if out, err := b.sd.ctl(ctx, "is-system-running"); err != nil {
		state := lastLine(out)
		if state != "degraded" && state != "starting" {
			return backend.Capabilities{}, ops.New(ops.CategoryPrecondition, "the runtime account's systemd user manager is not running ("+state+")").
				WithRemediation("enable lingering for the runtime account (`loginctl enable-linger`)")
		}
	}
	if out, err := b.sd.run(ctx, b.sd.systemdRun(), "--user", "--wait", "--pipe", "--quiet", "--collect", "--", "/bin/sh", "-c", deviceProbe); err != nil {
		return backend.Capabilities{}, ops.Wrap(ops.CategoryPrecondition, err, "the runtime account cannot open /dev/kvm and /dev/vhost-vsock from its user manager: "+lastLine(out)).
			WithRemediation("load the kvm and vhost_vsock modules (a kernel updated since boot needs a reboot) and make the runtime account a member of the kvm group (smith install does that when backends.qemu.enabled is true)")
	}
	if b.version == "" {
		out, err := b.exec(ctx, b.cfg.Binary, "--version")
		if err == nil {
			b.version = strings.TrimSpace(strings.Split(out, "\n")[0])
		}
	}
	b.probed = true
	return backend.Capabilities{Backend: backend.BackendQEMU, ServerVersion: b.version, Rootless: true, DaemonUID: os.Getuid(),
		CgroupVersion: 2, CgroupDriver: "systemd", StorageDriver: "qcow2", SupportsPause: true}, nil
}

// ResolveImage implements backend.Backend: the digest of a stored guest
// image, by tag or digest. It never downloads.
func (b *Backend) ResolveImage(ctx context.Context, ref string) (string, error) {
	im, err := b.images.Resolve(ctx, ref)
	if err != nil {
		return "", err
	}
	return im.Manifest.Digest, nil
}

var envKeyRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// validateSpec checks a spec for the volume calls, which the daemon makes
// at create, before any run exists; Provision checks the run id on top.
func (b *Backend) validateSpec(spec backend.SandboxSpec) error {
	if spec.Profile != backend.ProfileVMIsolated {
		return ops.Newf(ops.CategoryPolicy, "the QEMU backend runs only the %s profile, not %s", backend.ProfileVMIsolated, spec.Profile)
	}
	if !sandboxIDRE.MatchString(spec.SandboxID) {
		return ops.New(ops.CategoryInvalidInput, "a sandbox id is required")
	}
	if spec.RunID != "" && strings.ContainsAny(spec.RunID, "/\\ \t\n") {
		return ops.New(ops.CategoryInvalidInput, "the run id must be a plain name")
	}
	if !filepath.IsAbs(spec.Workspace) || !filepath.IsAbs(spec.Home) {
		return ops.New(ops.CategoryInvalidInput, "workspace and home must be absolute guest paths")
	}
	for _, v := range spec.Volumes {
		if _, err := volumeRole(spec, v.MountPath); err != nil {
			return err
		}
	}
	for _, m := range spec.Mounts {
		if !filepath.IsAbs(m.HostPath) || !strings.HasPrefix(filepath.Clean(m.HostPath)+"/", filepath.Clean(b.stateDir)+"/") {
			return ops.Newf(ops.CategoryPolicy, "mount %q must be under the state directory", m.HostPath)
		}
		if !filepath.IsAbs(m.ContainerPath) {
			return ops.Newf(ops.CategoryInvalidInput, "mount path %q must be absolute", m.ContainerPath)
		}
	}
	for k, v := range spec.Env {
		if !envKeyRE.MatchString(k) || strings.ContainsAny(v, "\x00\n") {
			return ops.Newf(ops.CategoryInvalidInput, "environment entry %q is not valid", k)
		}
	}
	return nil
}

// Provision implements backend.Backend: the run directory with the
// overlay disk, the control key, the seed document and the record of the
// shares and the CID. Nothing runs yet.
func (b *Backend) Provision(ctx context.Context, spec backend.SandboxSpec) (backend.RuntimeRef, error) {
	if err := b.validateSpec(spec); err != nil {
		return backend.RuntimeRef{}, err
	}
	im, err := b.images.Resolve(ctx, spec.Image)
	if err != nil {
		return backend.RuntimeRef{}, err
	}
	if _, err := b.readRun(spec.SandboxID, spec.RunID); err == nil {
		return backend.RuntimeRef{}, ops.New(ops.CategoryConflict, "a runtime for run "+spec.RunID+" already exists").
			WithRemediation("reconcile the registry before provisioning again")
	}
	run := b.runDir(spec.SandboxID, spec.RunID)
	if err := os.MkdirAll(run, 0o700); err != nil {
		return backend.RuntimeRef{}, ops.Wrap(ops.CategoryBackend, err, "cannot create the run directory")
	}
	fail := func(err error) (backend.RuntimeRef, error) {
		_ = os.RemoveAll(run)
		return backend.RuntimeRef{}, err
	}
	overlay := filepath.Join(run, overlayFile)
	if out, err := b.exec(ctx, b.qemuImg(), "create", "-q", "-f", "qcow2", "-b", im.Rootfs(), "-F", "qcow2", overlay); err != nil {
		return fail(ops.Wrap(ops.CategoryBackend, err, "cannot create the overlay disk: "+out))
	}
	// The control key of this run (plan P1): private next to the overlay,
	// public in the seed share for the guest sshd.
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return fail(ops.Wrap(ops.CategoryInternal, err, "cannot generate the control key"))
	}
	block, err := ssh.MarshalPrivateKey(priv, "smith control channel "+spec.RunID)
	if err != nil {
		return fail(ops.Wrap(ops.CategoryInternal, err, "cannot encode the control key"))
	}
	if err := os.WriteFile(filepath.Join(run, controlKeyFile), pem.EncodeToMemory(block), 0o600); err != nil {
		return fail(ops.Wrap(ops.CategoryBackend, err, "cannot write the control key"))
	}
	sshPub, err := ssh.NewPublicKey(pub)
	if err != nil {
		return fail(ops.Wrap(ops.CategoryInternal, err, "cannot encode the control public key"))
	}
	seed := b.seedDir(spec.SandboxID)
	if err := os.MkdirAll(seed, 0o755); err != nil {
		return fail(ops.Wrap(ops.CategoryBackend, err, "cannot create the seed directory"))
	}
	authorized := string(ssh.MarshalAuthorizedKey(sshPub))
	if err := os.WriteFile(filepath.Join(seed, vmseed.ControlAuthorizedKeys), []byte(authorized), 0o644); err != nil {
		return fail(ops.Wrap(ops.CategoryBackend, err, "cannot write the control public key"))
	}
	// Shares: the volumes, the tools generation, the seed, and every mount
	// of the spec (identity, access, agent setup).
	shares := []share{}
	for _, v := range spec.Volumes {
		dir, err := b.volumeDir(spec, v)
		if err != nil {
			return fail(err)
		}
		role, _ := volumeRole(spec, v.MountPath)
		s := share{Tag: role, HostPath: dir}
		if role == "cache" {
			s.GuestPath = v.MountPath
		}
		shares = append(shares, s)
	}
	tools, err := b.toolsShare()
	if err != nil {
		return fail(err)
	}
	shares = append(shares, share{Tag: vmseed.TagTools, HostPath: tools, ReadOnly: true}, share{Tag: vmseed.TagSeed, HostPath: seed, ReadOnly: true})
	var mounts []vmseed.Mount
	for _, m := range spec.Mounts {
		tag := shareTag(m.ContainerPath)
		guestPath := m.ContainerPath
		if guestPath == "/run/smith-identity" {
			// The guest copies the identity to root-owned files; through
			// the share's id translation the sandbox user would own them.
			guestPath = "/run/smith-identity-src"
		}
		shares = append(shares, share{Tag: tag, HostPath: m.HostPath, GuestPath: guestPath, ReadOnly: true})
		mounts = append(mounts, vmseed.Mount{Tag: tag, Path: guestPath, ReadOnly: true})
	}
	for _, s := range shares {
		if s.GuestPath != "" && s.Tag == "cache" {
			mounts = append(mounts, vmseed.Mount{Tag: s.Tag, Path: s.GuestPath})
		}
	}
	session := vmseed.Session{SchemaVersion: vmseed.SchemaVersion, SandboxID: spec.SandboxID, RunID: spec.RunID, Name: spec.Name,
		User: b.user, UID: 1000, GID: 1000, Home: spec.Home, Workspace: spec.Workspace, Env: spec.Env, Mounts: mounts,
		DockerDisk: dockerDiskSerial}
	if spec.Terminal != config.TerminalHerdrTUI {
		// Only a terminal other than the default is named, so the document
		// of a Herdr TUI guest stays what an older guest image expects.
		if err := b.supportsTerminal(im.Manifest, tools, spec.Terminal); err != nil {
			return fail(err)
		}
		session.Terminal = spec.Terminal
	}
	if err := session.Write(seed); err != nil {
		return fail(ops.Wrap(ops.CategoryBackend, err, "cannot write the session document"))
	}
	cid, err := b.allocateCID()
	if err != nil {
		return fail(err)
	}
	mem := b.memMiB
	if spec.Limits.MemoryMax > 0 {
		mem = int(spec.Limits.MemoryMax >> 20)
	}
	cpus := b.cfg.DefaultCPUs
	if cpus <= 0 {
		cpus = 4
	}
	sockets := b.sockDir(spec.SandboxID, spec.RunID)
	if err := os.MkdirAll(sockets, 0o700); err != nil {
		return fail(ops.Wrap(ops.CategoryBackend, err, "cannot create the socket directory "+sockets))
	}
	info := runInfo{SandboxID: spec.SandboxID, RunID: spec.RunID, Name: spec.Name, CID: cid, Image: im.Manifest.Digest,
		MemoryMiB: mem, CPUs: cpus, Network: string(spec.Network), Shares: shares, Created: time.Now().UTC(), SocketDir: sockets}
	if err := b.writeRun(info); err != nil {
		return fail(err)
	}
	return backend.RuntimeRef{ID: "vm-" + spec.RunID, SandboxID: spec.SandboxID, RunID: spec.RunID, Backend: backend.BackendQEMU}, nil
}

// toolsShare is the directory a new run shares as its tools generation
// (ADR-0037 D7): the generation the `current` link of the tools directory
// names, resolved now, so that the run keeps that generation for its whole
// life while a refresh moves the link under it; without any generation
// yet, an empty placeholder directory, so that the guest's mount succeeds
// and the links in its PATH simply dangle.
func (b *Backend) toolsShare() (string, error) {
	if resolved, err := filepath.EvalSymlinks(b.toolsDir); err == nil {
		if st, err := os.Stat(resolved); err == nil && st.IsDir() {
			return resolved, nil
		}
	}
	none := filepath.Join(filepath.Dir(b.toolsDir), ".none")
	if err := os.MkdirAll(none, 0o755); err != nil {
		return "", ops.Wrap(ops.CategoryBackend, err, "cannot create the empty tools directory")
	}
	return none, nil
}

// SupportsTerminal implements backend.TerminalSupporter: a terminal other
// than Herdr TUI needs a guest image that knows it and a tools generation
// that carries its executable (ADR-0038 D9).
func (b *Backend) SupportsTerminal(ctx context.Context, image, terminal string) error {
	if terminal == "" || terminal == config.TerminalHerdrTUI {
		return nil
	}
	im, err := b.images.Resolve(ctx, image)
	if err != nil {
		return err
	}
	tools, err := b.toolsShare()
	if err != nil {
		return err
	}
	return b.supportsTerminal(im.Manifest, tools, terminal)
}

// supportsTerminal is SupportsTerminal for a resolved image and the tools
// directory a run would share. The executable is named like the terminal
// (herdr-core).
func (b *Backend) supportsTerminal(m vmimage.Manifest, tools, terminal string) error {
	if terminal == "" || terminal == config.TerminalHerdrTUI {
		return nil
	}
	if !m.RunsTerminal(terminal) {
		return ops.Newf(ops.CategoryPrecondition, "the guest image %s cannot run %s, the terminal of this sandbox: it was built before guest images carried it", m.Tag, terminal).
			WithRemediation("`smith install` builds the guest image again, and an existing sandbox moves to it with `smith upgrade NAME`; until then a VM sandbox is created with --terminal " + config.TerminalHerdrTUI)
	}
	if st, err := os.Stat(filepath.Join(tools, terminal)); err != nil || st.IsDir() {
		return ops.Newf(ops.CategoryPrecondition, "the tools generation of the VM backend does not carry %s, the terminal of this sandbox", terminal).
			WithRemediation("`smith image refresh` builds a tools generation with it, and `smith image status` shows what the current one carries; until then a VM sandbox is created with --terminal " + config.TerminalHerdrTUI)
	}
	return nil
}

// ToolsInUse reports the tools generation directories the recorded runs
// share, by their base name, so that a prune keeps them.
func (b *Backend) ToolsInUse() map[string]bool {
	out := map[string]bool{}
	for _, info := range b.allRuns() {
		for _, s := range info.Shares {
			if s.Tag == vmseed.TagTools {
				out[filepath.Base(s.HostPath)] = true
			}
		}
	}
	return out
}

// allocateCID picks a guest CID no other recorded run uses.
func (b *Backend) allocateCID() (uint32, error) {
	used := map[uint32]bool{}
	for _, info := range b.allRuns() {
		used[info.CID] = true
	}
	for i := 0; i < 1000; i++ {
		n, err := rand.Int(rand.Reader, big.NewInt(60000))
		if err != nil {
			return 0, ops.Wrap(ops.CategoryInternal, err, "cannot pick a CID")
		}
		cid := uint32(n.Int64()) + 100 //nolint:gosec // G115: bounded by 60100
		if !used[cid] {
			return cid, nil
		}
	}
	return 0, ops.New(ops.CategoryInternal, "no free guest CID")
}

// allRuns reads every run record under the state directory.
func (b *Backend) allRuns() []runInfo {
	var out []runInfo
	sandboxes, err := os.ReadDir(filepath.Join(b.stateDir, "sandboxes"))
	if err != nil {
		return nil
	}
	for _, sb := range sandboxes {
		runs, err := os.ReadDir(filepath.Join(b.vmDir(sb.Name()), runsDirName))
		if err != nil {
			continue
		}
		for _, r := range runs {
			if info, err := b.readRun(sb.Name(), r.Name()); err == nil {
				out = append(out, info)
			}
		}
	}
	return out
}

// Start implements backend.Backend: the slice limits, one virtiofsd unit
// per share, the passt unit unless the sandbox has no egress, then QEMU.
func (b *Backend) Start(ctx context.Context, ref backend.RuntimeRef) error {
	info, err := b.readRun(ref.SandboxID, ref.RunID)
	if err != nil {
		return err
	}
	run := b.runDir(ref.SandboxID, ref.RunID)
	slice := sliceName(ref.SandboxID)
	margin := int64(b.cfg.MemoryMargin)
	if margin <= 0 {
		margin = 512 << 20
	}
	if err := b.sd.setSliceLimits(ctx, slice, int64(info.MemoryMiB)<<20+margin, 4096); err != nil {
		return err
	}
	uid, gid := b.uid, b.gid
	var sockets []string
	if err := os.MkdirAll(info.SocketDir, 0o700); err != nil {
		return ops.Wrap(ops.CategoryBackend, err, "cannot create the socket directory "+info.SocketDir)
	}
	for _, s := range info.Shares {
		sock := filepath.Join(info.SocketDir, "fs-"+s.Tag+".sock")
		_ = os.Remove(sock)
		argv := []string{b.cfg.Virtiofsd, "--socket-path", sock, "--shared-dir", s.HostPath, "--sandbox", "namespace", "--cache", "auto",
			"--translate-uid", "map:1000:" + uid + ":1", "--translate-uid", "squash-guest:0:" + uid + ":1000", "--translate-uid", "squash-guest:1001:" + uid + ":64535",
			"--translate-gid", "map:1000:" + gid + ":1", "--translate-gid", "squash-guest:0:" + gid + ":1000", "--translate-gid", "squash-guest:1001:" + gid + ":64535"}
		if s.ReadOnly {
			argv = append(argv, "--readonly")
		}
		if err := b.sd.start(ctx, unitSpec{Unit: unitName(ref.SandboxID, ref.RunID, "fs-"+s.Tag), Slice: slice,
			Description: "Smith VM share " + s.Tag + " of sandbox " + ref.SandboxID, LogPath: filepath.Join(run, "fs-"+s.Tag+".log"), Argv: argv}); err != nil {
			_ = b.sd.stopSlice(ctx, slice)
			return err
		}
		sockets = append(sockets, sock)
	}
	netArgs := []string{}
	if info.Network != string(backend.NetworkNoEgress) {
		sock := filepath.Join(info.SocketDir, passtSocket)
		_ = os.Remove(sock)
		argv := []string{b.cfg.Passt, "--foreground", "--quiet", "--socket", sock, "--address", GuestAddress, "--netmask", GuestNetmask,
			"--gateway", GuestGateway, "--dns", "none", "--map-host-loopback", GuestGateway, "--log-file", filepath.Join(run, "passt.log")}
		if err := b.sd.start(ctx, unitSpec{Unit: unitName(ref.SandboxID, ref.RunID, "net"), Slice: slice,
			Description: "Smith VM network of sandbox " + ref.SandboxID, LogPath: filepath.Join(run, "net.log"), Argv: argv}); err != nil {
			_ = b.sd.stopSlice(ctx, slice)
			return err
		}
		sockets = append(sockets, sock)
		netArgs = []string{"-netdev", "stream,id=net0,addr.type=unix,addr.path=" + sock, "-device", "virtio-net-pci,netdev=net0"}
	}
	if err := waitSockets(ctx, sockets, 15*time.Second); err != nil {
		_ = b.sd.stopSlice(ctx, slice)
		return err
	}
	mem := strconv.Itoa(info.MemoryMiB) + "M"
	argv := []string{b.cfg.Binary, "-name", "guest=smith-" + ref.SandboxID + ",debug-threads=off",
		"-machine", "q35,accel=kvm,memory-backend=mem", "-cpu", "host", "-smp", strconv.Itoa(info.CPUs), "-m", mem,
		"-object", "memory-backend-memfd,id=mem,size=" + mem + ",share=on",
		// The root disk carries bootindex=0: SeaBIOS otherwise boots from the
		// first virtio-blk device on the bus only, and the Docker disk, an
		// explicit device, sits before an implicit "if=virtio" root disk.
		"-drive", "file=" + filepath.Join(run, overlayFile) + ",if=none,id=root,format=qcow2,cache=none,discard=unmap",
		"-device", "virtio-blk-pci,drive=root,bootindex=0",
		"-drive", "file=" + filepath.Join(b.vmDir(ref.SandboxID), dockerDiskFile) + ",if=none,id=dockerdisk,format=qcow2,cache=none,discard=unmap",
		"-device", "virtio-blk-pci,drive=dockerdisk,serial=" + dockerDiskSerial,
		"-device", "vhost-vsock-pci,guest-cid=" + strconv.FormatUint(uint64(info.CID), 10),
		"-qmp", "unix:" + filepath.Join(info.SocketDir, qmpSocket) + ",server,nowait",
		"-display", "none", "-serial", "file:" + filepath.Join(run, serialLog)}
	argv = append(argv, netArgs...)
	for i, s := range info.Shares {
		id := "fs" + strconv.Itoa(i)
		argv = append(argv, "-chardev", "socket,id="+id+",path="+filepath.Join(info.SocketDir, "fs-"+s.Tag+".sock"), "-device", "vhost-user-fs-pci,chardev="+id+",tag="+s.Tag)
	}
	if err := b.sd.start(ctx, unitSpec{Unit: unitName(ref.SandboxID, ref.RunID, ""), Slice: slice,
		Description: "Smith VM of sandbox " + ref.SandboxID, LogPath: filepath.Join(run, "qemu.log"), WorkingDir: run, Argv: argv}); err != nil {
		_ = b.sd.stopSlice(ctx, slice)
		return err
	}
	now := time.Now().UTC()
	info.Started = &now
	return b.writeRun(info)
}

func waitSockets(ctx context.Context, paths []string, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for _, p := range paths {
		for {
			if st, err := os.Stat(p); err == nil && st.Mode()&os.ModeSocket != 0 {
				break
			}
			if time.Now().After(deadline) {
				return ops.New(ops.CategoryTimeout, "helper socket did not appear: "+p)
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(100 * time.Millisecond):
			}
		}
	}
	return nil
}

// Inspect implements backend.Backend.
func (b *Backend) Inspect(ctx context.Context, ref backend.RuntimeRef) (backend.RuntimeStatus, error) {
	info, err := b.readRun(ref.SandboxID, ref.RunID)
	if ops.CategoryOf(err) == ops.CategoryNotFound {
		return backend.RuntimeStatus{State: backend.RuntimeMissing}, nil
	}
	if err != nil {
		return backend.RuntimeStatus{}, err
	}
	labels := b.vmLabels(info)
	if info.Started == nil {
		return backend.RuntimeStatus{State: backend.RuntimeCreated, Labels: labels}, nil
	}
	st, err := b.sd.show(ctx, unitName(ref.SandboxID, ref.RunID, ""))
	if err != nil {
		return backend.RuntimeStatus{}, err
	}
	status := backend.RuntimeStatus{PID: st.MainPID, StartedAt: *info.Started, Labels: labels}
	switch st.Active {
	case "active", "activating":
		c, err := qmpDial(ctx, filepath.Join(info.SocketDir, qmpSocket))
		if err != nil {
			status.State = backend.RuntimeCreated
			return status, nil
		}
		defer func() { _ = c.Close() }()
		switch s, _ := c.status(); s {
		case "running":
			status.State = backend.RuntimeRunning
		case "paused":
			status.State = backend.RuntimePaused
		default:
			status.State = backend.RuntimeCreated
		}
		return status, nil
	case "failed":
		status.State = backend.RuntimeDead
		status.ExitCode = st.ExitCode
		return status, nil
	default:
		status.State = backend.RuntimeExited
		status.ExitCode = st.ExitCode
		return status, nil
	}
}

func (b *Backend) qmp(ctx context.Context, ref backend.RuntimeRef) (*qmpClient, error) {
	info, err := b.readRun(ref.SandboxID, ref.RunID)
	if err != nil {
		return nil, err
	}
	return qmpDial(ctx, filepath.Join(info.SocketDir, qmpSocket))
}

// Stop implements backend.Backend: an ACPI power-off request, the grace
// period, then the slice is stopped, which kills whatever is left.
func (b *Backend) Stop(ctx context.Context, ref backend.RuntimeRef, mode backend.StopMode) error {
	slice := sliceName(ref.SandboxID)
	if !mode.Force {
		if c, err := b.qmp(ctx, ref); err == nil {
			_, _ = c.execute("system_powerdown")
			_ = c.Close()
			grace := mode.GracePeriod
			if grace <= 0 {
				grace = 30 * time.Second
			}
			if _, err := b.sd.waitInactive(ctx, unitName(ref.SandboxID, ref.RunID, ""), grace); err != nil && !errors.Is(err, context.Canceled) {
				b.log.Warn("waiting for the guest to power off", "sandbox", ref.SandboxID, "error", err.Error())
			}
		}
	}
	return b.sd.stopSlice(ctx, slice)
}

// Pause implements backend.Pauser.
func (b *Backend) Pause(ctx context.Context, ref backend.RuntimeRef) error {
	c, err := b.qmp(ctx, ref)
	if err != nil {
		return err
	}
	defer func() { _ = c.Close() }()
	_, err = c.execute("stop")
	return err
}

// Unpause implements backend.Pauser.
func (b *Backend) Unpause(ctx context.Context, ref backend.RuntimeRef) error {
	c, err := b.qmp(ctx, ref)
	if err != nil {
		return err
	}
	defer func() { _ = c.Close() }()
	_, err = c.execute("cont")
	return err
}

// DestroyRuntime implements backend.Backend: the units, if any, and the
// run directory; never the shares, the seed or the Docker disk.
func (b *Backend) DestroyRuntime(ctx context.Context, ref backend.RuntimeRef) error {
	if _, err := b.readRun(ref.SandboxID, ref.RunID); ops.CategoryOf(err) == ops.CategoryNotFound {
		return nil
	}
	if err := b.sd.stopSlice(ctx, sliceName(ref.SandboxID)); err != nil {
		return err
	}
	if info, err := b.readRun(ref.SandboxID, ref.RunID); err == nil && info.SocketDir != "" {
		_ = os.RemoveAll(info.SocketDir)
	}
	if err := os.RemoveAll(b.runDir(ref.SandboxID, ref.RunID)); err != nil {
		return ops.Wrap(ops.CategoryBackend, err, "cannot remove the run directory")
	}
	return nil
}

// ListRuntimes implements backend.Backend: every recorded run.
func (b *Backend) ListRuntimes(ctx context.Context) ([]backend.RuntimeRef, error) {
	var out []backend.RuntimeRef
	for _, info := range b.allRuns() {
		out = append(out, backend.RuntimeRef{ID: "vm-" + info.RunID, SandboxID: info.SandboxID, RunID: info.RunID, Backend: backend.BackendQEMU})
	}
	return out, nil
}

// Executor implements backend.Backend.
func (b *Backend) Executor(ref backend.RuntimeRef) backend.Executor { return &executor{b: b, ref: ref} }

// VsockCID returns the guest CID of a runtime, for the ingress relay.
func (b *Backend) VsockCID(ctx context.Context, ref backend.RuntimeRef) (uint32, error) {
	info, err := b.readRun(ref.SandboxID, ref.RunID)
	if err != nil {
		return 0, err
	}
	return info.CID, nil
}

// RuntimeStats implements backend.RuntimeStatsReader from the cgroup of
// the sandbox slice, which holds QEMU, passt and virtiofsd together.
func (b *Backend) RuntimeStats(ctx context.Context, ref backend.RuntimeRef) (backend.RuntimeStats, error) {
	st, err := b.sd.show(ctx, unitName(ref.SandboxID, ref.RunID, ""))
	if err != nil {
		return backend.RuntimeStats{}, err
	}
	if st.MainPID == 0 {
		return backend.RuntimeStats{}, ops.New(ops.CategoryPrecondition, "the runtime is not running")
	}
	cg := cgroupPath(st.MainPID)
	if cg == "" {
		return backend.RuntimeStats{}, ops.New(ops.CategoryBackend, "cannot read the cgroup of the runtime")
	}
	sliceDir := filepath.Join("/sys/fs/cgroup", filepath.Dir(cg))
	read := func(name string) int64 {
		data, err := os.ReadFile(filepath.Join(sliceDir, name))
		if err != nil {
			return 0
		}
		v := strings.TrimSpace(string(data))
		if v == "max" {
			return 0
		}
		n, _ := strconv.ParseInt(v, 10, 64)
		return n
	}
	return backend.RuntimeStats{MemoryBytes: read("memory.current"), MemoryLimit: read("memory.max"), Pids: read("pids.current"), PidsLimit: read("pids.max")}, nil
}

// RuntimeLogs implements backend.RuntimeLogReader: the guest console as
// stdout and QEMU's own log as stderr, each bounded to limit bytes.
func (b *Backend) RuntimeLogs(ctx context.Context, ref backend.RuntimeRef, limit int64) ([]byte, []byte, error) {
	run := b.runDir(ref.SandboxID, ref.RunID)
	return tailFile(filepath.Join(run, serialLog), limit), tailFile(filepath.Join(run, "qemu.log"), limit), nil
}

func tailFile(path string, limit int64) []byte {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	if limit > 0 && int64(len(data)) > limit {
		data = data[int64(len(data))-limit:]
	}
	return data
}

// String names the backend in logs.
func (b *Backend) String() string { return fmt.Sprintf("qemu(%s)", b.stateDir) }

// Compile-time checks.
var (
	_ backend.Backend            = (*Backend)(nil)
	_ backend.Pauser             = (*Backend)(nil)
	_ backend.RuntimeStatsReader = (*Backend)(nil)
	_ backend.RuntimeLogReader   = (*Backend)(nil)
	_ backend.VolumeFileAccess   = (*Backend)(nil)
	_ backend.VolumeArchiver     = (*Backend)(nil)
	_ backend.VolumeInitializer  = (*Backend)(nil)
	_ backend.ResourceLister     = (*Backend)(nil)
)
