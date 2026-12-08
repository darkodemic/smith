// Package doctor turns host facts, configuration, the image lock, the
// setup-state and a backend probe into a list of checks with PASS, WARN,
// FAIL or UNSUPPORTED status. It never guesses: a control that cannot be
// verified from the operator's account is reported as such, not as PASS.
package doctor

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/darkodemic/smith/internal/backend"
	"github.com/darkodemic/smith/internal/config"
	"github.com/darkodemic/smith/internal/hostfacts"
	"github.com/darkodemic/smith/internal/imagelock"
	"github.com/darkodemic/smith/internal/network/nft"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/paths"
	"github.com/darkodemic/smith/internal/setup"
	"github.com/darkodemic/smith/internal/version"
)

// Status of one check.
type Status string

// Statuses. WARN never fails the run; FAIL does; UNSUPPORTED documents a
// control that does not exist on this host.
const (
	StatusPass        Status = "PASS"
	StatusWarn        Status = "WARN"
	StatusFail        Status = "FAIL"
	StatusUnsupported Status = "UNSUPPORTED"
)

// Check is one diagnostic result.
type Check struct {
	ID          string `json:"id"`
	Title       string `json:"title"`
	Status      Status `json:"status"`
	Detail      string `json:"detail"`
	Remediation string `json:"remediation,omitempty"`
}

// Prober reports backend capabilities. The docker backend implements it;
// until it is wired the CLI passes nil and the check is UNSUPPORTED.
type Prober interface {
	Probe(ctx context.Context) (backend.Capabilities, error)
}

// ProberFunc adapts a function to Prober.
type ProberFunc func(ctx context.Context) (backend.Capabilities, error)

// Probe implements Prober.
func (f ProberFunc) Probe(ctx context.Context) (backend.Capabilities, error) { return f(ctx) }

// Inputs is everything Run looks at. Missing inputs produce checks, not
// panics: a nil Config means "configuration missing".
type Inputs struct {
	Facts     *hostfacts.Facts
	Config    *config.Config
	ConfigErr error
	// ConfigBaseline is what a fresh install of this version would have
	// written to the configuration file; the configuration is compared
	// with it key by key (ADR-0034 D5). Nil skips the comparison.
	ConfigBaseline *config.Config
	Lock           *imagelock.Lock
	LockErr        error
	State          *setup.State
	StateErr       error
	Prober         Prober
	// DaemonProber is the running daemon's own view of the backend, asked
	// over the control socket. In a production install the runtime
	// account's docker socket is private to that account, so the operator
	// can never probe it directly; the daemon can, and does at every start.
	DaemonProber Prober
	// SliceProperties reads the effective resource properties of a systemd
	// slice, which any account may read. Nil leaves the aggregate limits
	// unverified.
	SliceProperties func(slice string) (map[string]string, error)
	DiskUsage       func(path string) (hostfacts.DiskUsage, error)
	Operator        string
	// DirOwner reports the mode, owner and group of a directory. The egress
	// token directory is the one piece of the proxy path an operator can
	// inspect: /run/smith is traversable, so a stat succeeds even
	// though the directory itself is not listable. Nil skips that check.
	DirOwner func(path string) (DirOwner, error)
	// LookupGroupID resolves a group name to its GID; nil means os/user.
	LookupGroupID func(name string) (uint32, error)
	// FileExists reports whether a path exists. The package-mode install
	// check uses it for the package's binaries and for a stale tarball
	// daemon. Nil leaves that check unverified.
	FileExists func(path string) bool
	// HashFile returns the SHA-256 of a file, for the comparison of the
	// installed binaries with the checksums the setup manifest recorded.
	// Nil leaves that check unverified.
	HashFile func(path string) (string, error)
	// BinaryVersion runs an installed daemon with --version and returns what
	// it printed. In package mode doctor compares it with the running smith,
	// because the package manager, not setup, put both on the host. Nil
	// leaves the comparison unverified.
	BinaryVersion func(ctx context.Context, path string) (string, error)
	// ImageBuilder probes the operator's own rootless Docker daemon, where
	// runtime images are built (ADR-0017 D5). The error carries an ops
	// category: precondition means no daemon answers at the endpoint,
	// anything else means one answers but is not acceptable. Nil skips
	// the check.
	ImageBuilder func(ctx context.Context) (BuilderDaemon, error)
	// Sysctl reads a kernel parameter (hostfacts.Sysctl). The Ubuntu
	// AppArmor check reads kernel.apparmor_restrict_unprivileged_userns
	// through it; an error wrapping fs.ErrNotExist means the kernel has no
	// such knob. Nil leaves that check unverified.
	Sysctl func(name string) (string, error)
	// UnitActive reports whether a system unit is active
	// (hostfacts.Collector.UnitActive). The firewalld row appears only when
	// it says Yes, and the Smith unit rows need it; nil skips those rows.
	UnitActive func(unit string) hostfacts.TriState
	// NFTList prints the live smith_egress table (`nft list table inet
	// smith_egress`), which needs CAP_NET_ADMIN; the CLI wires it only
	// when doctor runs as root. Nil leaves enforcement unverified.
	NFTList func(ctx context.Context) (string, error)
	// DaemonBackends lists the backends the running daemon probed at its
	// start (system.info); nil leaves the VM backend row unsupported.
	DaemonBackends func(ctx context.Context) ([]BackendInfo, error)
	// ImageStatus asks the running daemon whether an image reference is
	// present (image.status); the VM backend's guest image row uses it.
	ImageStatus func(ctx context.Context, ref string) (ImageStatus, error)
	// BuildInputs returns the inputs digest an image build of the recipe
	// would have with this installation (smith-imagebuild --print-inputs);
	// nil where no builder is at hand. It is how the guest image row tells
	// a stored image that predates this build.
	BuildInputs func(ctx context.Context, recipe string) (string, error)
	// RefreshStatus asks the running daemon about the image refresh
	// (ADR-0027 D4). Nil, or an error (the daemon is down), leaves the
	// image-refresh row out: the backend checks already report the daemon.
	RefreshStatus func(ctx context.Context) (RefreshStatus, error)
	// LegacyInstance asks the running daemon how many containers and
	// volumes still carry the instance label from before it passed its host
	// uuid to the backend (T-0019). Nil, or a daemon that does not answer,
	// leaves the row out.
	LegacyInstance func(ctx context.Context) (LegacyInstance, error)
	// ManagedSettings asks the running daemon about Claude Code's managed
	// settings file in the configured image (T-0025): the digest the full
	// build recorded, and with the deep check the files under
	// /etc/claude-code. Nil, or a daemon that does not answer, leaves the
	// rows out.
	ManagedSettings func(ctx context.Context) (ManagedSettings, error)
	// HerdrMachines is the Herdr machine sync of the operator's account on
	// this device (ADR-0028); nil leaves the row out.
	HerdrMachines *HerdrMachines
	// HerdrCoreMachines is the same for the operator's hc; nil without a
	// local herdr-core.
	HerdrCoreMachines *HerdrCoreMachines
	// Now is the clock of time-dependent checks; nil means time.Now.
	Now func() time.Time
}

// HerdrMachines is what the Herdr machines check reads.
type HerdrMachines struct {
	// On is the device's choice: `smith herdr on` or `off`.
	On bool
	// Problem says why the sync cannot run, with its remediation; empty
	// when it can.
	Problem, Remediation string
	// Machines counts the sandboxes saved as Herdr machines.
	Machines int
}

// HerdrCoreMachines is what the herdr-core machines check reads: the
// herdr-core half of the machine sync (ADR-0038 D8).
type HerdrCoreMachines struct {
	// Version is the local herdr-core.
	Version string
	// On is the device's choice, the same switch as for the Herdr machines.
	On bool
	// Problem says why the sync cannot run, with its remediation.
	Problem, Remediation string
	// Machines counts the sandboxes this device recorded as machines of the
	// local hc, and Declined the adds hc refused for a lasting reason.
	Machines, Declined int
}

// LegacyInstance is what the legacy-label check reads from the daemon.
type LegacyInstance struct {
	Supported  bool
	Containers int
	Volumes    int
}

// ManagedSettings is what the managed-settings checks read: the image, the
// digest its full build recorded for managed-settings.json (Label, empty on
// a build from before the label), the digest of the repository's copy the
// CLI carries (Expected), and, when the deep check ran, the regular files
// under /etc/claude-code and its drop-in directory.
type ManagedSettings struct {
	Supported bool
	Image     string
	ImageID   string
	Label     string
	Expected  string
	Deep      bool
	Files     []string
}

// RefreshStatus is what the image-refresh check reads from the daemon.
type RefreshStatus struct {
	Enabled     bool
	LastAttempt time.Time
	LastSuccess time.Time
	NextRun     time.Time
	LastResult  string
	LastError   string
	// PolicyError and ImageError say why the daemon has no policy or cannot
	// read the image.
	PolicyError string
	ImageError  string
	// ToolsGeneration names the VM backend's current tools generation
	// (ADR-0037 D7), ToolsError why there is none; both empty while the
	// backend is off.
	ToolsGeneration string
	ToolsError      string
}

// DirOwner is what the egress check needs to know about a directory.
type DirOwner struct {
	IsDir bool
	Mode  fs.FileMode
	UID   uint32
	GID   uint32
}

// Report is the ordered list of checks.
type Report struct {
	Checks []Check `json:"checks"`
}

// Failed reports whether any check failed.
func (r Report) Failed() bool {
	for _, c := range r.Checks {
		if c.Status == StatusFail {
			return true
		}
	}
	return false
}

// Summary counts statuses.
func (r Report) Summary() map[Status]int {
	out := map[Status]int{}
	for _, c := range r.Checks {
		out[c.Status]++
	}
	return out
}

const (
	gib          = uint64(1) << 30
	diskWarnFree = 10 * gib
	diskFailFree = 2 * gib
)

// RequiredTools must be present for the runtime to work.
// machinectl is not among them: setup runs commands in the runtime
// account's user manager through systemd-run --machine, which needs
// systemd-stdio-bridge from the base systemd package, and machinectl lives
// in a separate package on Debian, Ubuntu, Fedora and RHEL.
var RequiredTools = []string{"docker", "dockerd", "rootlesskit", "newuidmap", "newgidmap", "nft", "sshd", "loginctl"}

// SmithUnits are the system units an install leaves running.
var SmithUnits = []string{"smithd.service", "smith-egress.service", "smith-nft.service"}

// Run evaluates every check.
func Run(ctx context.Context, in Inputs) Report {
	r := &runner{in: in}
	r.configuration()
	r.install(ctx)
	r.imageHelpers()
	r.distribution()
	r.identity()
	r.backend(ctx)
	r.dockerEngine()
	r.imageBuilder(ctx)
	r.cgroups()
	r.storage()
	r.tools()
	r.networkDriver()
	r.sshd()
	r.nftables(ctx)
	r.firewalld()
	r.state()
	r.installedBinaries()
	r.legacyInstance(ctx)
	r.managedSettings(ctx)
	r.units()
	r.herdr()
	r.herdrMachines()
	r.herdrCoreMachines()
	r.relayLauncher()
	r.sandboxEgress()
	r.adapters()
	r.imageRefresh(ctx)
	r.vm(ctx)
	r.apparmor()
	r.apparmorUserns()
	r.interfaces()
	return Report{Checks: r.checks}
}

type runner struct {
	in     Inputs
	checks []Check
	// caps is what the backend check probed, for the checks after it that
	// need the daemon's versions; nil when the probe did not succeed.
	caps *backend.Capabilities
}

// legacyInstance reports the containers and volumes that still carry the
// instance label from before the daemon passed its host uuid to the
// backend. Since 2026-10-25 the backend no longer lists them (T-0019), so
// such a resource is invisible to Smith and the operator removes it by
// hand. Images are not scoped to an instance and are not counted.
func (r *runner) legacyInstance(ctx context.Context) {
	if r.in.LegacyInstance == nil {
		return
	}
	n, err := r.in.LegacyInstance(ctx)
	if err != nil || !n.Supported {
		return
	}
	if n.Containers+n.Volumes == 0 {
		r.add("legacy-instance", "Legacy instance label", StatusPass, "no container or volume carries smith.instance=unset", "")
		return
	}
	r.add("legacy-instance", "Legacy instance label", StatusWarn,
		fmt.Sprintf("%d containers and %d volumes still carry smith.instance=unset from before 2026-10-24; Smith no longer lists them", n.Containers, n.Volumes),
		"remove them with the runtime account's docker (`docker -H unix:///run/user/<uid>/docker.sock ps -a --filter label=smith.instance=unset`, the same for `volume ls`) (T-0019)")
}

// ManagedSettingsPath is where the interactive recipe puts Claude Code's
// managed settings file; the deep check expects nothing else under its
// directory.
const ManagedSettingsPath = "/etc/claude-code/managed-settings.json"

// managedSettings is Claude Code's managed settings file in the configured
// image (T-0025). The file stands above every settings source in a sandbox,
// the launch's snapshot included, so it is part of the trust boundary: the
// full build labels the image with the file's digest, and the row compares
// that label with the repository's copy the CLI carries. A build from
// before the label is a warning, a different file a failure. The deep
// check, on request, lists /etc/claude-code in a throwaway container: a
// drop-in or a managed MCP file there is a failure, since Smith ships
// neither.
func (r *runner) managedSettings(ctx context.Context) {
	if r.in.ManagedSettings == nil {
		return
	}
	m, err := r.in.ManagedSettings(ctx)
	if err != nil || !m.Supported {
		return
	}
	switch {
	case m.Label == "":
		r.add("managed-settings", "Image managed settings", StatusWarn,
			fmt.Sprintf("%s carries no managed-settings label (a full build from before 2026-10-25); whether its %s is the repository's cannot be told", m.Image, ManagedSettingsPath),
			"rebuild the image from the repository with `smith install`, which labels it with the file's digest (T-0025)")
	case m.Label != m.Expected:
		r.add("managed-settings", "Image managed settings", StatusFail,
			fmt.Sprintf("%s in %s is %s, the repository's file is %s", ManagedSettingsPath, m.Image, short(m.Label), short(m.Expected)),
			"the file stands above every settings source of every agent; rebuild the image from the repository with `smith install` (T-0025)")
	default:
		r.add("managed-settings", "Image managed settings", StatusPass, fmt.Sprintf("%s in %s is the repository's (%s)", ManagedSettingsPath, m.Image, short(m.Label)), "")
	}
	if !m.Deep {
		return
	}
	var extra []string
	for _, f := range m.Files {
		if f != ManagedSettingsPath {
			extra = append(extra, f)
		}
	}
	if len(extra) == 0 {
		r.add("managed-drop-ins", "Image managed drop-ins", StatusPass, "no managed-settings.d drop-in and no managed-mcp.json in "+m.Image, "")
		return
	}
	r.add("managed-drop-ins", "Image managed drop-ins", StatusFail,
		fmt.Sprintf("%s carries managed files Smith does not ship: %s", m.Image, strings.Join(extra, ", ")),
		"they apply above every settings source of every agent; rebuild the image from the repository with `smith install`, or remove them from the image (T-0025)")
}

// short abbreviates a sha256 digest for a row.
func short(digest string) string {
	if h, ok := strings.CutPrefix(digest, "sha256:"); ok && len(h) > 12 {
		return "sha256:" + h[:12]
	}
	return digest
}

func (r *runner) add(id, title string, status Status, detail, remediation string) {
	r.checks = append(r.checks, Check{ID: id, Title: title, Status: status, Detail: detail, Remediation: remediation})
}

func (r *runner) cfg() *config.Config {
	if r.in.Config != nil {
		return r.in.Config
	}
	return config.Default()
}

// configDefaults lists the keys whose value differs from what this version
// would write. A difference is the operator's choice or a default that moved
// since the file was written; either way it is information, not a fault.
func (r *runner) configDefaults() {
	diffs := config.Diff(r.in.Config, r.in.ConfigBaseline)
	if len(diffs) == 0 {
		r.add("config-defaults", "Configuration defaults", StatusPass, "every value matches the defaults of this version", "")
		return
	}
	parts := make([]string, len(diffs))
	for i, d := range diffs {
		parts[i] = fmt.Sprintf("%s: %s (default %s)", d.Key, d.Have, d.Want)
	}
	count := fmt.Sprintf("%d values differ", len(diffs))
	if len(diffs) == 1 {
		count = "1 value differs"
	}
	r.add("config-defaults", "Configuration defaults", StatusPass,
		count+" from the defaults of this version: "+strings.Join(parts, "; "),
		"")
}

func (r *runner) configuration() {
	switch {
	case r.in.Config != nil && len(r.in.Config.LegacyKeysUsed()) > 0:
		// Accepted, but the spelling is on its way out: say so once here
		// rather than let it rot silently in the operator's file.
		keys := strings.Join(r.in.Config.LegacyKeysUsed(), ", ")
		r.add("config", "Configuration", StatusWarn, "configuration validates but uses spellings an earlier version had: "+keys,
			"write the current spelling in the configuration file: session_ becomes sandbox_ (ADR-0015), `terminal.provider: herdr` becomes `herdr-tui` (ADR-0038); the old spellings are accepted for now")
	case r.in.Config != nil && len(r.in.Config.ObsoleteKeysUsed()) > 0:
		keys := strings.Join(r.in.Config.ObsoleteKeysUsed(), ", ")
		r.add("config", "Configuration", StatusWarn, "configuration validates but carries keys this version dropped because nothing read them: "+keys,
			"delete them from the configuration file (ADR-0034); they are ignored for now")
	case r.in.Config != nil:
		r.add("config", "Configuration", StatusPass, "configuration loads and validates", "")
	case r.in.ConfigErr != nil:
		r.add("config", "Configuration", StatusFail, r.in.ConfigErr.Error(), "fix the configuration or run `smith install` to write the default one")
	default:
		r.add("config", "Configuration", StatusWarn, "no configuration file; using built-in defaults", "run `smith install`")
	}
	if r.in.Config != nil && r.in.ConfigBaseline != nil {
		r.configDefaults()
	}
	switch {
	case r.in.Lock != nil:
		if pending := r.in.Lock.Pending(); len(pending) > 0 {
			r.add("lock", "Image lock", StatusWarn, fmt.Sprintf("%d unresolved pins (%s)", len(pending), strings.Join(pending, ", ")), "resolve PIN_REQUIRED entries before building the image")
		} else {
			r.add("lock", "Image lock", StatusPass, "every component is pinned", "")
		}
	case r.in.LockErr != nil:
		r.add("lock", "Image lock", StatusFail, r.in.LockErr.Error(), "restore images/versions.lock.yaml")
	default:
		r.add("lock", "Image lock", StatusWarn, "image lock not provided", "pass --lock or set runtime.image_lock")
	}
}

// install checks a package install (ADR-0017 D2): every binary the package
// is supposed to ship is there, the daemons come from the same build as the
// smith running this check, and no tarball install is left behind under
// /usr/local. In tarball mode setup owns the binaries and records them in the
// manifest, so nothing is checked here and the report is unchanged.
func (r *runner) install(ctx context.Context) {
	if !paths.Package() {
		return
	}
	const id, title = "install", "Package install"
	if r.in.FileExists == nil {
		r.add(id, title, StatusWarn, "package install; the installed binaries were not inspected", "")
		return
	}
	dests := setup.BinaryDests()
	names := make([]string, 0, len(dests))
	for name := range dests {
		names = append(names, name)
	}
	sort.Strings(names)
	var missing []string
	for _, name := range names {
		if !r.in.FileExists(filepath.Join(dests[name], name)) {
			missing = append(missing, filepath.Join(dests[name], name))
		}
	}
	if len(missing) > 0 {
		r.add(id, title, StatusFail, "binaries missing from the package layout: "+strings.Join(missing, ", "),
			"reinstall the Smith package; `smith install` installs no binaries in a package build")
		return
	}
	if r.in.FileExists(setup.TarballDaemonPath) {
		r.add(id, title, StatusFail, "two installations: this smith comes from a package, and a tarball install is still present at "+setup.TarballDaemonPath,
			"remove the tarball install with the build that made it: sudo "+filepath.Join(filepath.Dir(setup.TarballDaemonPath), "smith")+" uninstall; two daemons on two paths would race for the same sockets and state")
		return
	}
	if r.in.BinaryVersion == nil {
		r.add(id, title, StatusWarn, fmt.Sprintf("%d binaries present under %s and %s; their versions were not compared with this smith", len(names), paths.Bindir, paths.Libexecdir), "")
		return
	}
	var mismatched []string
	for _, name := range []string{"smithd", "smith-egress"} {
		path := filepath.Join(dests[name], name)
		out, err := r.in.BinaryVersion(ctx, path)
		if err != nil {
			mismatched = append(mismatched, fmt.Sprintf("%s did not report a version (%v)", path, err))
			continue
		}
		got := parseDaemonVersion(out)
		if got != version.Version {
			mismatched = append(mismatched, fmt.Sprintf("%s is %s", path, got))
		}
	}
	if len(mismatched) > 0 {
		r.add(id, title, StatusFail, fmt.Sprintf("this smith is %s but %s", version.Version, strings.Join(mismatched, "; ")),
			"upgrade the package so smith and smithd come from the same build")
		return
	}
	r.add(id, title, StatusPass, fmt.Sprintf("%d binaries under %s and %s; smithd and smith-egress report %s like this smith", len(names), paths.Bindir, paths.Libexecdir, version.Version), "")
}

// parseDaemonVersion extracts the version from what a daemon prints for
// --version: "<name> <version> (<commit>, <date>)". Anything unexpected is
// returned trimmed, so the message shows what the daemon actually said.
func parseDaemonVersion(out string) string {
	line := strings.TrimSpace(out)
	if i := strings.IndexByte(line, '\n'); i >= 0 {
		line = strings.TrimSpace(line[:i])
	}
	fields := strings.Fields(line)
	if len(fields) >= 2 && strings.HasPrefix(fields[0], "smith") {
		return fields[1]
	}
	if line == "" {
		return "(no output)"
	}
	return line
}

func (r *runner) identity() {
	f := r.in.Facts
	cfg := r.cfg()
	op := r.in.Operator
	if op == "" {
		op = f.CurrentUser.Name
	}
	if f.CurrentUser.UID == 0 {
		r.add("operator", "Operator identity", StatusWarn, "running as root; normal sandbox operations never need root", "run smith as your own account; only `smith install --apply` needs sudo")
	} else {
		r.add("operator", "Operator identity", StatusPass, fmt.Sprintf("%s (uid %d)", op, f.CurrentUser.UID), "")
	}
	rt := f.Account(cfg.Runtime.Account)
	switch {
	case !rt.Exists:
		r.add("runtime-account", "Runtime account", StatusFail, fmt.Sprintf("account %s does not exist", cfg.Runtime.Account), "run `smith install` and apply the plan")
	case rt.UID == f.CurrentUser.UID:
		r.add("runtime-account", "Runtime account", StatusWarn, fmt.Sprintf("runtime account %s is the operator account (development mode)", cfg.Runtime.Account), "production uses a dedicated account created by `smith install`")
	default:
		r.add("runtime-account", "Runtime account", StatusPass, fmt.Sprintf("%s (uid %d, gid %d)", rt.Name, rt.UID, rt.GID), "")
	}
	for _, name := range []string{cfg.Access.GatewayAccount, cfg.RemoteControl.Account, "smith-access", cfg.Egress.ProxyAccount} {
		if !f.Account(name).Exists {
			r.add("account-"+name, "Account "+name, StatusWarn, "missing; remote access and egress enforcement are not set up", "run `smith install` with remote access")
		} else {
			r.add("account-"+name, "Account "+name, StatusPass, fmt.Sprintf("uid %d", f.Account(name).UID), "")
		}
	}
	if rt.Exists {
		ok := false
		for _, s := range f.SubUID {
			if s.Owner == rt.Name {
				ok = true
			}
		}
		if ok {
			r.add("subids", "Subordinate IDs", StatusPass, fmt.Sprintf("/etc/subuid grants a range to %s", rt.Name), "")
		} else {
			r.add("subids", "Subordinate IDs", StatusFail, fmt.Sprintf("/etc/subuid has no range for %s; rootless Docker cannot map users", rt.Name), "run `smith install` or add the range with usermod --add-subuids")
		}
		if st, ok := f.Linger[rt.Name]; ok && rt.UID != f.CurrentUser.UID {
			switch st {
			case hostfacts.Yes:
				r.add("linger", "Runtime lingering", StatusPass, "user manager survives without a login session", "")
			case hostfacts.No:
				r.add("linger", "Runtime lingering", StatusFail, "lingering disabled; rootless dockerd stops when no login session exists", "loginctl enable-linger "+rt.Name)
			default:
				r.add("linger", "Runtime lingering", StatusWarn, "lingering state unknown", "check loginctl show-user "+rt.Name)
			}
		}
	}
}

func (r *runner) backend(ctx context.Context) {
	cfg := r.cfg()
	if r.in.Prober == nil {
		r.add("backend", "Rootless Docker backend", StatusUnsupported, "backend probe not wired into this build", "")
		return
	}
	via := ""
	caps, err := r.in.Prober.Probe(ctx)
	if err != nil && r.in.DaemonProber != nil {
		// The socket may be unreachable only because it belongs to another
		// account. The daemon that owns it probed it at start, so ask it.
		if dcaps, derr := r.in.DaemonProber.Probe(ctx); derr == nil {
			caps, err, via = dcaps, nil, " (reported by smithd)"
		}
	}
	if err != nil {
		if r.privateRuntimeSocket(err) {
			if r.in.UnitActive != nil && r.in.UnitActive("smithd.service") == hostfacts.No {
				r.add("backend", "Rootless Docker backend", StatusFail,
					"the runtime account's docker socket is private to "+cfg.Runtime.Account+" and smithd.service, which would probe it, is not active",
					"`systemctl status smithd.service` shows why the daemon is down; `sudo systemctl restart smithd.service` starts it")
				return
			}
			// Not a fault: /run/user/<uid> is 0700, so no other account can
			// even stat the socket. Calling this a failure would make
			// `smith doctor` exit non-zero on every healthy production host
			// and tell the operator to start a daemon that is running.
			r.add("backend", "Rootless Docker backend", StatusWarn,
				"the runtime account's docker socket is private to "+cfg.Runtime.Account+", so this account cannot probe it; smithd probes it at every start",
				"ask the daemon instead: `smith info` (a new login is needed once, for the "+controlGroup+" group), or run doctor as "+cfg.Runtime.Account)
			return
		}
		r.add("backend", "Rootless Docker backend", StatusFail, err.Error(), "start the rootless daemon for "+cfg.Runtime.Account+" or fix runtime.docker_endpoint")
		return
	}
	r.caps = &caps
	detail := fmt.Sprintf("%s %s api %s, rootless=%v, daemon uid %d, cgroup v%d/%s, storage %s%s", caps.Backend, caps.ServerVersion, caps.APIVersion, caps.Rootless, caps.DaemonUID, caps.CgroupVersion, caps.CgroupDriver, caps.StorageDriver, via)
	switch {
	case !caps.Rootless:
		r.add("backend", "Rootless Docker backend", StatusFail, "daemon is not rootless: "+detail, "point runtime.docker_endpoint at the rootless daemon; the rootful daemon is never used")
	case caps.CgroupVersion != 2 || caps.CgroupDriver != "systemd":
		r.add("backend", "Rootless Docker backend", StatusFail, "cgroup v2 with the systemd driver is required: "+detail, "configure the rootless daemon with the systemd cgroup driver")
	default:
		r.add("backend", "Rootless Docker backend", StatusPass, detail, "")
	}
	if rt := r.in.Facts.Account(cfg.Runtime.Account); rt.Exists && caps.DaemonUID != 0 && caps.DaemonUID != rt.UID {
		r.add("backend-uid", "Backend daemon identity", StatusFail, fmt.Sprintf("daemon runs as uid %d, runtime account is uid %d", caps.DaemonUID, rt.UID), "use the daemon started by the runtime account")
	}
}

func (r *runner) cgroups() {
	f := r.in.Facts
	cfg := r.cfg()
	if !f.Cgroup.V2 {
		r.add("cgroup", "cgroup v2", StatusFail, "unified cgroup hierarchy not mounted", "boot with cgroup v2 (systemd.unified_cgroup_hierarchy=1)")
		return
	}
	uid := f.CurrentUser.UID
	if rt := f.Account(cfg.Runtime.Account); rt.Exists {
		uid = rt.UID
	}
	ok, missing := f.SliceHasControllers(uid, "cpu", "memory", "pids")
	if ok {
		src := "slice"
		if len(f.Cgroup.SliceControllers[uid]) == 0 {
			src = "user@.service default delegation"
		}
		r.add("cgroup", "cgroup v2 delegation", StatusPass, fmt.Sprintf("cpu, memory and pids delegated to user-%d.slice (%s)", uid, src), "")
	} else {
		r.add("cgroup", "cgroup v2 delegation", StatusFail, fmt.Sprintf("controllers missing on user-%d.slice: %s", uid, strings.Join(missing, ", ")), "add a user@.service drop-in with Delegate=cpu memory pids and reboot or restart the user manager")
	}
	if r.in.Config != nil && cfg.Runtime.RequireVerifiedLimits {
		r.aggregateLimits(uid)
	}
}

// aggregateLimits compares what the configuration declares with what systemd
// actually applies to the runtime account's slice. The effective properties
// are readable by any account, so this is a real verification rather than a
// restatement of the configuration.
func (r *runner) aggregateLimits(uid int) {
	cfg := r.cfg()
	slice := fmt.Sprintf("user-%d.slice", uid)
	if r.in.SliceProperties == nil {
		r.add("limits", "Aggregate limits", StatusWarn, "declared in configuration; the applied slice properties were not read", "")
		return
	}
	props, err := r.in.SliceProperties(slice)
	if err != nil {
		r.add("limits", "Aggregate limits", StatusWarn, "cannot read the properties of "+slice+": "+err.Error(),
			"check `systemctl show "+slice+" -p MemoryMax -p CPUWeight -p TasksMax`")
		return
	}
	want := map[string]string{
		"CPUWeight": strconv.Itoa(cfg.Resources.Aggregate.CPUWeight),
		"MemoryMax": strconv.FormatInt(int64(cfg.Resources.Aggregate.MemoryMax), 10),
		"TasksMax":  strconv.Itoa(cfg.Resources.Aggregate.PidsMax),
	}
	var wrong, missing []string
	for _, name := range []string{"CPUWeight", "MemoryMax", "TasksMax"} {
		got, ok := props[name]
		switch {
		case !ok || got == "":
			missing = append(missing, name)
		case got != want[name]:
			wrong = append(wrong, fmt.Sprintf("%s is %s, configuration declares %s", name, got, want[name]))
		}
	}
	switch {
	case len(wrong) > 0:
		r.add("limits", "Aggregate limits", StatusFail, slice+": "+strings.Join(wrong, "; "),
			"run `smith install --apply` to rewrite the slice drop-in, or align the configuration with the host")
	case len(missing) > 0:
		r.add("limits", "Aggregate limits", StatusWarn, slice+" does not report "+strings.Join(missing, ", "),
			"check `systemctl show "+slice+"`")
	default:
		r.add("limits", "Aggregate limits", StatusPass,
			fmt.Sprintf("%s applies CPUWeight=%s, MemoryMax=%s, TasksMax=%s as configured", slice, props["CPUWeight"], props["MemoryMax"], props["TasksMax"]), "")
	}
}

// privateRuntimeSocket reports whether a probe failed only because the
// runtime account's socket is not visible to whoever is running doctor.
func (r *runner) privateRuntimeSocket(err error) bool {
	if !errors.Is(err, fs.ErrPermission) {
		return false
	}
	rt := r.in.Facts.Account(r.cfg().Runtime.Account)
	return rt.Exists && rt.UID != r.in.Facts.CurrentUser.UID
}

// controlGroup is the group that may talk to the control socket. It is not
// configurable: setup creates it and smithd's unit runs with it as the
// primary group.
const controlGroup = "smith-control"

func (r *runner) storage() {
	if r.in.DiskUsage == nil {
		return
	}
	cfg := r.cfg()
	paths := []string{cfg.Runtime.StateDir}
	if rt := r.in.Facts.Account(cfg.Runtime.Account); rt.Exists && rt.Home != "" {
		paths = append(paths, rt.Home)
	}
	for _, p := range paths {
		du, err := nearestUsage(r.in.DiskUsage, p)
		if err != nil {
			r.add("disk:"+p, "Free space "+p, StatusWarn, "not measurable: "+err.Error(), "create the directory or check permissions")
			continue
		}
		detail := fmt.Sprintf("%.1f GiB free of %.1f GiB", float64(du.Free)/float64(gib), float64(du.Total)/float64(gib))
		switch {
		case du.Free < diskFailFree:
			r.add("disk:"+p, "Free space "+p, StatusFail, detail, "free disk space; image builds and sandbox volumes will fail")
		case du.Free < diskWarnFree:
			r.add("disk:"+p, "Free space "+p, StatusWarn, detail, "consider freeing space before creating sandboxes")
		default:
			r.add("disk:"+p, "Free space "+p, StatusPass, detail, "")
		}
	}
}

func (r *runner) tools() {
	f := r.in.Facts
	var missing, present []string
	for _, t := range RequiredTools {
		tool := f.Tools[t]
		if !tool.Present {
			missing = append(missing, t)
			continue
		}
		if tool.Version != "" {
			present = append(present, t+" "+tool.Version)
		} else {
			present = append(present, t)
		}
	}
	if len(missing) > 0 {
		r.add("tools", "Required host tools", StatusFail, "missing: "+strings.Join(missing, ", "), "install them from the distribution repositories (`smith install --plan` lists the packages)")
	} else {
		r.add("tools", "Required host tools", StatusPass, strings.Join(present, ", "), "")
	}
}

func (r *runner) networkDriver() {
	f := r.in.Facts
	s, p := f.Tools["slirp4netns"], f.Tools["pasta"]
	switch {
	case s.Present && p.Present:
		r.add("netdriver", "Rootless network drivers", StatusPass, fmt.Sprintf("slirp4netns %s and pasta %s", s.Version, p.Version), "")
	case s.Present || p.Present:
		r.add("netdriver", "Rootless network drivers", StatusPass, "one user-mode network driver present", "")
	default:
		r.add("netdriver", "Rootless network drivers", StatusFail, "neither slirp4netns nor pasta is installed", "install slirp4netns or passt")
	}
}

func (r *runner) sshd() {
	f := r.in.Facts
	s := f.SSHD
	op := r.in.Operator
	if op == "" {
		op = f.CurrentUser.Name
	}
	remote := r.in.State != nil && r.in.State.RemoteAccess
	switch {
	case s.Active == hostfacts.Yes && s.SocketActivated:
		r.add("sshd", "Host sshd", StatusPass, s.SocketUnit+" active (sshd starts on demand)", "")
	case s.Active == hostfacts.Yes:
		r.add("sshd", "Host sshd", StatusPass, s.ServiceName+" active", "")
	case s.Active == hostfacts.No && remote:
		r.add("sshd", "Host sshd", StatusFail, s.ServiceName+" inactive but remote access is configured", "systemctl enable --now "+s.ServiceName)
	case s.Active == hostfacts.No:
		r.add("sshd", "Host sshd", StatusPass, s.ServiceName+" inactive; remote access not configured, nothing is exposed", "")
	default:
		r.add("sshd", "Host sshd", StatusWarn, "state unknown", "check systemctl status sshd")
	}
	switch {
	case !s.SmithDropInPresent && remote:
		r.add("sshd-dropin", "Smith sshd drop-in", StatusFail, s.DropInPath+" missing although remote access was set up", "re-run `smith install --apply`")
	case !s.SmithDropInPresent:
		r.add("sshd-dropin", "Smith sshd drop-in", StatusPass, "absent (remote access not configured)", "")
	case !s.SmithDropInReadable:
		r.add("sshd-dropin", "Smith sshd drop-in", StatusWarn, s.DropInPath+" present but not readable from this account; AllowUsers sanity not verifiable", "run doctor with sudo to inspect it")
	default:
		if problem := dropInProblem(s.SmithDropIn, op); problem != "" {
			r.add("sshd-dropin", "Smith sshd drop-in", StatusFail, problem, "regenerate the drop-in with `smith install`")
		} else {
			r.add("sshd-dropin", "Smith sshd drop-in", StatusPass, "restricts logins to the Smith accounts", "")
		}
	}
	if s.SmithDropInPresent && s.ConfigIncludesDropIns == hostfacts.No {
		r.add("sshd-include", "sshd_config Include", StatusFail, "sshd_config does not include sshd_config.d; the Smith drop-in is inert", "add `Include /etc/ssh/sshd_config.d/*.conf` before the first Match block")
	}
}

// dropInProblem inspects a Smith drop-in for lines that would open the
// operator's login.
func dropInProblem(content, operator string) string {
	for _, line := range strings.Split(content, "\n") {
		fields := strings.Fields(strings.TrimSpace(line))
		if len(fields) < 2 {
			continue
		}
		switch strings.ToLower(fields[0]) {
		case "allowusers":
			for _, u := range fields[1:] {
				if u == operator || u == "*" {
					return fmt.Sprintf("AllowUsers includes %q; the Smith drop-in must only admit smith-gateway and smith-operator", u)
				}
				if !strings.HasPrefix(u, "smith-") {
					return fmt.Sprintf("AllowUsers includes non-Smith account %q", u)
				}
			}
		case "passwordauthentication":
			if strings.EqualFold(fields[1], "yes") {
				return "PasswordAuthentication yes appears in the Smith drop-in"
			}
		case "permitrootlogin":
			if !strings.EqualFold(fields[1], "no") {
				return "PermitRootLogin other than no appears in the Smith drop-in"
			}
		}
	}
	return ""
}

func (r *runner) nftables(ctx context.Context) {
	f := r.in.Facts
	if !f.Tools["nft"].Present {
		r.add("nft", "nftables egress rule", StatusFail, "nft is not installed", "install nftables")
		return
	}
	if r.in.State == nil {
		r.add("nft", "nftables egress rule", StatusWarn, "setup not applied; egress enforcement is not active", "run `smith install --apply`")
		return
	}
	// Reading the live ruleset needs CAP_NET_ADMIN; from the operator's
	// account the table cannot be inspected, and a rule that cannot be seen
	// is never reported as enforced. The unit row below still says whether
	// smith-nft.service loaded it.
	if f.CurrentUser.UID != 0 || r.in.NFTList == nil {
		r.add("nft", "nftables egress rule", StatusWarn, "cannot read the ruleset without privileges; enforcement unverified from this account", "run `sudo smith doctor`, which verifies the live table")
		return
	}
	ruleset, err := r.in.NFTList(ctx)
	if err != nil {
		r.add("nft", "nftables egress rule", StatusFail, "the smith_egress table is not loaded: "+strings.TrimSpace(err.Error()),
			"`systemctl restart smith-nft.service` loads it; `nft -c -f /etc/smith/nft/smith.nft` shows a syntax problem")
		return
	}
	cfg := r.cfg()
	uid := r.in.State.Accounts[cfg.Runtime.Account].UID
	relays := nft.RelayPool{}
	if len(cfg.Access.HostPortPool) == 2 {
		relays = nft.RelayPool{Low: cfg.Access.HostPortPool[0], High: cfg.Access.HostPortPool[1],
			ControlGID: r.in.State.Groups["smith-control"], ControlGroup: "smith-control"}
	}
	if err := nft.Verify(ruleset, uid, cfg.Runtime.Account, cfg.Egress.ProxyPort, relays); err != nil {
		r.add("nft", "nftables egress rule", StatusFail, "the live smith_egress table drifted from the configuration: "+err.Error(),
			"re-run `smith install`; the plan rewrites and reloads the ruleset")
		return
	}
	r.add("nft", "nftables egress rule", StatusPass, fmt.Sprintf("smith_egress enforces uid %d through port %d", uid, cfg.Egress.ProxyPort), "")
}

// units reports whether the Smith system units are running on an installed
// host. A unit that an install enabled and that is inactive now is a
// failure, not a warning: an inactive smith-nft.service means no egress
// boundary, an inactive smith-egress.service means no egress at all.
func (r *runner) units() {
	if r.in.State == nil || r.in.UnitActive == nil {
		return
	}
	for _, unit := range SmithUnits {
		id := "unit:" + strings.TrimSuffix(unit, ".service")
		switch r.in.UnitActive(unit) {
		case hostfacts.Yes:
			r.add(id, "Unit "+unit, StatusPass, "active", "")
		case hostfacts.No:
			r.add(id, "Unit "+unit, StatusFail, "installed but not active", "`systemctl status "+unit+"` shows why; `sudo systemctl restart "+unit+"` starts it")
		default:
			r.add(id, "Unit "+unit, StatusWarn, "state unknown", "run `systemctl status "+unit+"`")
		}
	}
}

// installedBinaries compares the binaries setup installed (tarball mode)
// with the checksums its manifest recorded: a file that differs was replaced
// outside `smith install --apply`, or by a build whose state write failed,
// and the daemon then runs something the setup state does not describe.
func (r *runner) installedBinaries() {
	if r.in.State == nil || r.in.State.Installed == nil || r.in.HashFile == nil || len(r.in.State.Installed.Binaries) == 0 {
		return
	}
	var differ, missing []string
	for _, b := range r.in.State.Installed.Binaries {
		if b.SHA256 == "" {
			continue
		}
		sum, err := r.in.HashFile(b.Path)
		switch {
		case err != nil:
			missing = append(missing, b.Path)
		case sum != b.SHA256:
			differ = append(differ, b.Path)
		}
	}
	switch {
	case len(missing) > 0:
		r.add("installed-binaries", "Installed binaries", StatusFail, "missing: "+strings.Join(missing, ", "),
			"run `smith install` and apply the plan again; the setup manifest names files that are gone")
	case len(differ) > 0:
		r.add("installed-binaries", "Installed binaries", StatusWarn, "differ from the setup manifest: "+strings.Join(differ, ", "),
			"a binary was replaced outside `smith install --apply`; run `smith install` so that the manifest and the files agree")
	default:
		r.add("installed-binaries", "Installed binaries", StatusPass, fmt.Sprintf("%d files match the setup manifest", len(r.in.State.Installed.Binaries)), "")
	}
}

func (r *runner) state() {
	switch {
	case r.in.State != nil && r.in.State.Partial:
		r.add("setup-state", "Setup-state", StatusFail, fmt.Sprintf("setup was applied only partially; it stopped at step %s", r.in.State.FailedStep),
			"fix the cause named in the apply output, then run `smith install` and `sudo smith install --apply --approved <hash>` again; `smith uninstall` removes what was installed")
	case r.in.State != nil:
		problems := setup.Drift(r.in.State, r.in.Facts)
		var fails, warns []string
		for _, p := range problems {
			if p.Severity == setup.SeverityFail {
				fails = append(fails, p.Detail)
			} else {
				warns = append(warns, p.Detail)
			}
		}
		switch {
		case len(fails) > 0:
			r.add("setup-state", "Setup-state drift", StatusFail, strings.Join(fails, "; "), "the recorded identities no longer match the host; nftables rules, volume ownership and authorization would target the wrong UID. Re-run `smith install` and review the plan")
		case len(warns) > 0:
			r.add("setup-state", "Setup-state drift", StatusWarn, strings.Join(warns, "; "), "check the interface configuration")
		default:
			r.add("setup-state", "Setup-state drift", StatusPass, fmt.Sprintf("host, accounts, subordinate ranges and interface match the state recorded %s", r.in.State.UpdatedAt.Format("2006-01-02")), "")
		}
	case r.in.StateErr != nil && ops.CategoryOf(r.in.StateErr) == ops.CategoryNotFound:
		r.add("setup-state", "Setup-state", StatusWarn, "setup has not been applied on this host", "run `smith install`")
	case r.in.StateErr != nil:
		r.add("setup-state", "Setup-state", StatusFail, r.in.StateErr.Error(), "restore or regenerate the setup-state")
	default:
		r.add("setup-state", "Setup-state", StatusWarn, "setup-state not loaded", "run `smith install`")
	}
}

// relayLauncher reports how smithd will start each sandbox's ingress relay
// (ADR-0008). With the runtime account's systemd user manager available,
// every relay is a transient unit of its own, which is what makes a daemon
// restart harmless and gives each relay its own limits. Without it the
// relay is a detached child of smithd, which still works but shares the
// daemon's cgroup and limits.
func (r *runner) relayLauncher() {
	f := r.in.Facts
	account := r.cfg().Runtime.Account
	acc := f.Account(account)
	if !acc.Exists {
		r.add("relay-launcher", "Relay launcher", StatusWarn, "runtime account "+account+" does not exist yet",
			"run `smith install --apply` to create it")
		return
	}
	linger, manager := f.Linger[account], f.UserManager[account]
	switch {
	case manager == hostfacts.Yes && linger == hostfacts.Yes:
		r.add("relay-launcher", "Relay launcher", StatusPass,
			"transient user units: user@"+strconv.Itoa(acc.UID)+".service is active and lingering for "+account, "")
	case manager == hostfacts.Yes && linger != hostfacts.Yes:
		// Without lingering the manager dies with the last sandbox of that
		// account, taking every relay with it.
		r.add("relay-launcher", "Relay launcher", StatusFail,
			"user@"+strconv.Itoa(acc.UID)+".service is active but lingering is "+string(linger)+" for "+account+"; the manager and every relay stop when its last sandbox ends",
			"run `loginctl enable-linger "+account+"` (or re-run `smith install --apply`)")
	case manager == hostfacts.Unknown:
		r.add("relay-launcher", "Relay launcher", StatusWarn,
			"cannot tell whether user@"+strconv.Itoa(acc.UID)+".service is active; relays fall back to detached processes if it is not",
			"check `systemctl is-active user@"+strconv.Itoa(acc.UID)+".service`")
	default:
		r.add("relay-launcher", "Relay launcher", StatusWarn,
			"user@"+strconv.Itoa(acc.UID)+".service is not active, so relays run as detached children of smithd and share its cgroup and limits",
			"start it with `systemctl start user@"+strconv.Itoa(acc.UID)+".service` and enable lingering for "+account)
	}
}

// sandboxEgress reports whether a restricted-egress sandbox can reach the
// outside world at all (ADR-0009). Two things have to hold: the
// configuration must publish the proxy to sandboxes, and the token directory
// must belong to the proxy's group with the setgid bit, because smithd
// writes the tokens as the runtime account and smith-egress reads them.
//
// It does not prove reachability: whether the sandbox's packets arrive is
// decided by the rootless network driver and the nftables rule, and the
// test for that is A11, run from inside a sandbox.
func (r *runner) sandboxEgress() {
	cfg := r.cfg()
	if r.in.Config == nil {
		return
	}
	if !cfg.Egress.SandboxProxy {
		// In a production install this is the difference between a working
		// sandbox and one with no way out, so it is worth a warning even
		// though nothing is broken.
		status, detail := StatusWarn, "egress.sandbox_proxy is off, so restricted-egress sandboxes get no proxy variables"
		if r.in.State == nil {
			// No setup-state: a daemon run from a build tree, where there
			// is no proxy to point at.
			status = StatusPass
			detail = "egress.sandbox_proxy is off; sandboxes get no proxy variables, which is expected without `smith install --apply`"
		} else {
			detail += "; with the nftables rule applied they have no outbound network at all"
		}
		r.add("egress-sandbox", "Sandbox egress", status, detail,
			"install the current version first with `sudo smith install --apply`, then add `sandbox_proxy: true` under `egress:` and restart smithd; an older daemon refuses to start on a field it does not know")
		return
	}
	dir := filepath.Join(filepath.Dir(strings.TrimPrefix(cfg.Runtime.ControlEndpoint, "unix://")), "egress-tokens")
	if r.in.DirOwner == nil {
		r.add("egress-sandbox", "Sandbox egress", StatusWarn, "the egress token directory "+dir+" was not inspected", "")
		return
	}
	info, err := r.in.DirOwner(dir)
	if err != nil {
		r.add("egress-sandbox", "Sandbox egress", StatusFail, dir+" is not there: "+err.Error(),
			"smithd's unit creates it at every start (/run is a tmpfs); check `systemctl status smithd` and re-run `smith install --apply` if the unit lacks the ExecStartPre line")
		return
	}
	var problems []string
	if !info.IsDir {
		problems = append(problems, "not a directory")
	}
	if info.Mode&fs.ModeSetgid == 0 {
		problems = append(problems, "the setgid bit is missing, so token files would carry smithd's own group and the proxy could not read them")
	}
	if perm := info.Mode.Perm(); perm&0o007 != 0 {
		problems = append(problems, fmt.Sprintf("mode %04o is readable or traversable by others", perm))
	}
	if r.in.LookupGroupID != nil {
		if gid, err := r.in.LookupGroupID(cfg.Egress.ProxyAccount); err != nil {
			problems = append(problems, "group "+cfg.Egress.ProxyAccount+" does not exist")
		} else if gid != info.GID {
			problems = append(problems, fmt.Sprintf("group is gid %d, expected %s (gid %d)", info.GID, cfg.Egress.ProxyAccount, gid))
		}
	}
	if len(problems) > 0 {
		r.add("egress-sandbox", "Sandbox egress", StatusFail, dir+": "+strings.Join(problems, "; "),
			"re-run `smith install --apply`; smithd's unit hands the directory to the proxy group as root before the daemon starts")
		return
	}
	r.add("egress-sandbox", "Sandbox egress", StatusPass,
		fmt.Sprintf("sandboxes get a per-sandbox proxy token; %s is setgid %s, mode %04o", dir, cfg.Egress.ProxyAccount, info.Mode.Perm()),
		"")
}

func (r *runner) herdr() {
	t := r.in.Facts.Tools["herdr"]
	lockVersion := ""
	if r.in.Lock != nil {
		if h, ok := r.in.Lock.Components["herdr"]; ok {
			lockVersion = h.Version
		}
	}
	switch {
	case !t.Present:
		r.add("herdr", "Herdr client", StatusWarn, "not installed on the host; `smith attach` falls back to `ssh -tt`", "install Herdr (`smith install --herdr=yes`) for the native remote client")
	case lockVersion == "":
		r.add("herdr", "Herdr client", StatusWarn, "installed "+t.Version+" but the image lock does not pin Herdr", "pin Herdr in images/versions.lock.yaml")
	default:
		switch rel := setup.CompareVersion(t.Version, lockVersion); {
		case rel == setup.VersionEqual:
			r.add("herdr", "Herdr client", StatusPass, "version "+t.Version+" matches the image pin", "")
		case rel == setup.VersionUnknown:
			r.add("herdr", "Herdr client", StatusWarn, fmt.Sprintf("version %q could not be compared with the pin %s", t.Version, lockVersion), "check `herdr --version`")
		case setup.HerdrRemoteCompatible(t.Version, lockVersion):
			r.add("herdr", "Herdr client", StatusPass, fmt.Sprintf("version %s attaches natively to the image's %s (Herdr %s or newer on both sides)", t.Version, lockVersion, setup.HerdrRemoteFloor), "")
		default:
			r.add("herdr", "Herdr client", StatusFail, fmt.Sprintf("installed %s cannot attach natively to the image's %s: different versions need Herdr %s or newer on both sides; `smith attach` falls back to `ssh -tt`", t.Version, lockVersion, setup.HerdrRemoteFloor), "update the client (`herdr update`), or move the image pin to Herdr "+setup.HerdrRemoteFloor+" or newer and rebuild the image")
		}
	}
}

func (r *runner) herdrMachines() {
	h := r.in.HerdrMachines
	switch {
	case h == nil:
	case !h.On:
		r.add("herdr-machines", "Herdr machines", StatusPass, "off on this device; the sandboxes are not saved as Herdr machines", "")
	case h.Problem != "":
		r.add("herdr-machines", "Herdr machines", StatusWarn, "on, but the sandboxes cannot be saved as Herdr machines: "+h.Problem, h.Remediation)
	case h.Machines == 1:
		r.add("herdr-machines", "Herdr machines", StatusPass, "on; 1 sandbox saved as a Herdr machine", "")
	default:
		r.add("herdr-machines", "Herdr machines", StatusPass, fmt.Sprintf("on; %d sandboxes saved as Herdr machines", h.Machines), "")
	}
}

func (r *runner) herdrCoreMachines() {
	const id, title = "herdr-core-machines", "herdr-core machines"
	h := r.in.HerdrCoreMachines
	if h == nil {
		return
	}
	saved := fmt.Sprintf("%d sandboxes are machines of the local hc", h.Machines)
	if h.Machines == 1 {
		saved = "1 sandbox is a machine of the local hc"
	}
	switch {
	case !h.On:
		r.add(id, title, StatusPass, "off on this device; the sandboxes are not added as machines of the local hc "+h.Version, "")
	case h.Problem != "":
		r.add(id, title, StatusWarn, "on, but the sandboxes cannot be added as machines of the local hc: "+h.Problem, h.Remediation)
	case h.Declined > 0:
		r.add(id, title, StatusWarn, fmt.Sprintf("on, hc %s; %s, and hc refused to add %d", h.Version, saved, h.Declined),
			"`smith herdr sync` tries those again and says why")
	default:
		r.add(id, title, StatusPass, fmt.Sprintf("on, hc %s; %s", h.Version, saved), "")
	}
}

func (r *runner) adapters() {
	if r.in.Lock == nil {
		return
	}
	var pending []string
	for _, name := range []string{"claude-code", "codex-cli"} {
		if err := r.in.Lock.VerifyPrefix("components." + name); err != nil {
			pending = append(pending, name)
		}
	}
	sort.Strings(pending)
	if len(pending) > 0 {
		r.add("adapters", "Agent adapters in image lock", StatusWarn, "not pinned yet: "+strings.Join(pending, ", "), "pin versions and checksums in P3")
	} else {
		r.add("adapters", "Agent adapters in image lock", StatusPass, "claude-code and codex-cli pinned", "")
	}
}

func (r *runner) apparmor() {
	switch r.in.Facts.AppArmor {
	case hostfacts.AppArmorEnabled:
		r.add("apparmor", "AppArmor", StatusWarn, "module enabled; rootless Docker does not apply the docker-default profile, so no container profile is assumed", "treat AppArmor as a host-level control only")
	default:
		r.add("apparmor", "AppArmor", StatusUnsupported, "module disabled or absent; no docker-default profile exists on this host", "")
	}
}

func (r *runner) interfaces() {
	f := r.in.Facts
	var parts []string
	for _, i := range f.Interfaces {
		if i.Class == hostfacts.ClassContainer || i.Class == hostfacts.ClassLoopback {
			continue
		}
		state := "down"
		if i.Up {
			state = "up"
		}
		addr := "-"
		if p := i.PrimaryPrefix(); p != nil {
			addr = p.String()
		}
		parts = append(parts, fmt.Sprintf("%s %s %s %s", i.Name, i.Class, state, addr))
	}
	if len(parts) == 0 {
		r.add("interfaces", "Network interfaces", StatusWarn, "no non-container interfaces found", "")
	} else {
		r.add("interfaces", "Network interfaces", StatusPass, strings.Join(parts, "; "), "")
	}
	if r.in.State != nil && r.in.State.Interface != nil {
		if _, ok := f.Interface(r.in.State.Interface.Name); ok {
			r.add("gateway-interface", "Gateway interface", StatusPass, r.in.State.Interface.Name+" present", "")
		} else {
			r.add("gateway-interface", "Gateway interface", StatusFail, r.in.State.Interface.Name+" chosen at setup is gone", "re-run `smith install` and choose the current private interface")
		}
	}
}

// nearestUsage measures the filesystem of path or, when path does not exist
// yet, of its closest existing ancestor.
func nearestUsage(measure func(string) (hostfacts.DiskUsage, error), path string) (hostfacts.DiskUsage, error) {
	var lastErr error
	for p := path; ; p = parentDir(p) {
		du, err := measure(p)
		if err == nil {
			du.Path = path
			return du, nil
		}
		lastErr = err
		if p == "/" || p == "." || p == "" {
			return hostfacts.DiskUsage{Path: path}, lastErr
		}
	}
}

func parentDir(p string) string {
	if i := strings.LastIndex(strings.TrimRight(p, "/"), "/"); i > 0 {
		return p[:i]
	}
	return "/"
}
