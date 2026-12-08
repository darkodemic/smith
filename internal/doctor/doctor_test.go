package doctor

import (
	"context"
	"errors"
	"io/fs"
	"net"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/darkodemic/smith/internal/network/nft"

	"github.com/darkodemic/smith/internal/backend"
	"github.com/darkodemic/smith/internal/config"
	"github.com/darkodemic/smith/internal/hostfacts"
	"github.com/darkodemic/smith/internal/imagelock"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/setup"
)

func cidr(t *testing.T, s string) *net.IPNet {
	t.Helper()
	ip, n, err := net.ParseCIDR(s)
	if err != nil {
		t.Fatal(err)
	}
	n.IP = ip
	return n
}

func facts(t *testing.T) *hostfacts.Facts {
	t.Helper()
	f := &hostfacts.Facts{
		Family:      hostfacts.FamilyArch,
		MachineID:   "0123456789abcdef0123456789abcdef",
		Cgroup:      hostfacts.Cgroup{V2: true, DefaultDelegated: []string{"pids", "memory", "cpu"}, SliceControllers: map[int][]string{}},
		CurrentUser: hostfacts.Account{Name: "alice", Exists: true, UID: 1000, GID: 1000},
		Accounts:    map[string]hostfacts.Account{"alice": {Name: "alice", Exists: true, UID: 1000, GID: 1000}},
		SSHD:        hostfacts.SSHD{ServiceName: "sshd.service", Active: hostfacts.No, Enabled: hostfacts.No, ConfigIncludesDropIns: hostfacts.Yes, DropInPath: "/etc/ssh/sshd_config.d/10-smith.conf", Port: 22},
		Tools:       map[string]hostfacts.Tool{},
		Linger:      map[string]hostfacts.TriState{},
		UserManager: map[string]hostfacts.TriState{},
		AppArmor:    hostfacts.AppArmorDisabled,
		Interfaces:  []hostfacts.Interface{{Name: "eno2", Up: true, Class: hostfacts.ClassLAN, Addrs: []*net.IPNet{cidr(t, "192.168.1.10/24")}}},
	}
	for _, tl := range RequiredTools {
		f.Tools[tl] = hostfacts.Tool{Name: tl, Present: true, Version: "1.0"}
	}
	f.Tools["slirp4netns"] = hostfacts.Tool{Name: "slirp4netns", Present: true, Version: "1.3.5"}
	f.Tools["herdr"] = hostfacts.Tool{Name: "herdr", Present: true, Version: "0.8.2"}
	for _, n := range hostfacts.SmithAccounts {
		f.Accounts[n] = hostfacts.Account{Name: n}
	}
	return f
}

func lock(t *testing.T) *imagelock.Lock {
	t.Helper()
	l, err := imagelock.Parse([]byte("schema_version: 1\ncomponents:\n  herdr:\n    version: \"0.8.2\"\n  claude-code:\n    version: PIN_REQUIRED\n  codex-cli:\n    version: \"1.0\"\n"))
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func byID(r Report, id string) Check {
	for _, c := range r.Checks {
		if c.ID == id {
			return c
		}
	}
	return Check{ID: id, Status: "MISSING"}
}

func TestFreshHostReport(t *testing.T) {
	f := facts(t)
	r := Run(context.Background(), Inputs{Facts: f, Lock: lock(t), StateErr: ops.New(ops.CategoryNotFound, "setup-state not found"), DiskUsage: func(string) (hostfacts.DiskUsage, error) {
		return hostfacts.DiskUsage{Free: 100 << 30, Total: 200 << 30}, nil
	}})
	if !r.Failed() {
		t.Fatal("missing runtime account must fail")
	}
	expect := map[string]Status{
		"config":              StatusWarn,
		"runtime-account":     StatusFail,
		"backend":             StatusUnsupported,
		"cgroup":              StatusPass,
		"tools":               StatusPass,
		"netdriver":           StatusPass,
		"sshd":                StatusPass,
		"sshd-dropin":         StatusPass,
		"nft":                 StatusWarn,
		"setup-state":         StatusWarn,
		"herdr":               StatusPass,
		"adapters":            StatusWarn,
		"apparmor":            StatusUnsupported,
		"interfaces":          StatusPass,
		"disk:/var/lib/smith": StatusPass,
	}
	for id, want := range expect {
		if got := byID(r, id); got.Status != want {
			t.Errorf("%s = %s (%s), want %s", id, got.Status, got.Detail, want)
		}
	}
	if byID(r, "runtime-account").Remediation == "" {
		t.Fatal("failing checks need a remediation")
	}
	s := r.Summary()
	if s[StatusFail] != 1 {
		t.Fatalf("summary = %v", s)
	}
}

func TestBackendProbeOutcomes(t *testing.T) {
	f := facts(t)
	f.Accounts["smith-runtime"] = hostfacts.Account{Name: "smith-runtime", Exists: true, UID: 956, GID: 956}
	good := ProberFunc(func(context.Context) (backend.Capabilities, error) {
		return backend.Capabilities{Backend: "docker", Rootless: true, DaemonUID: 956, CgroupVersion: 2, CgroupDriver: "systemd", ServerVersion: "29.7.2"}, nil
	})
	if c := byID(Run(context.Background(), Inputs{Facts: f, Prober: good}), "backend"); c.Status != StatusPass {
		t.Fatalf("good probe = %+v", c)
	}
	rootful := ProberFunc(func(context.Context) (backend.Capabilities, error) {
		return backend.Capabilities{Backend: "docker", Rootless: false, CgroupVersion: 2, CgroupDriver: "systemd"}, nil
	})
	if c := byID(Run(context.Background(), Inputs{Facts: f, Prober: rootful}), "backend"); c.Status != StatusFail {
		t.Fatalf("rootful probe = %+v", c)
	}
	wrongUID := ProberFunc(func(context.Context) (backend.Capabilities, error) {
		return backend.Capabilities{Backend: "docker", Rootless: true, DaemonUID: 1000, CgroupVersion: 2, CgroupDriver: "systemd"}, nil
	})
	if c := byID(Run(context.Background(), Inputs{Facts: f, Prober: wrongUID}), "backend-uid"); c.Status != StatusFail {
		t.Fatalf("wrong uid = %+v", c)
	}
	failing := ProberFunc(func(context.Context) (backend.Capabilities, error) {
		return backend.Capabilities{}, errors.New("connection refused")
	})
	if c := byID(Run(context.Background(), Inputs{Facts: f, Prober: failing}), "backend"); c.Status != StatusFail || !strings.Contains(c.Detail, "refused") {
		t.Fatalf("failing probe = %+v", c)
	}
}

func TestSSHDDropInSanity(t *testing.T) {
	f := facts(t)
	st := &setup.State{Version: 1, HostID: setup.HostID(f.MachineID), RemoteAccess: true, Accounts: map[string]setup.AccountIDs{}, UpdatedAt: time.Now()}
	f.SSHD.Active = hostfacts.Yes
	f.SSHD.SmithDropInPresent, f.SSHD.SmithDropInReadable = true, true
	f.SSHD.SmithDropIn = "AllowUsers smith-gateway smith-operator alice\n"
	r := Run(context.Background(), Inputs{Facts: f, State: st})
	if c := byID(r, "sshd-dropin"); c.Status != StatusFail || !strings.Contains(c.Detail, `"alice"`) {
		t.Fatalf("operator in AllowUsers must fail: %+v", c)
	}
	f.SSHD.SmithDropIn = "AllowUsers smith-gateway smith-operator\nPasswordAuthentication no\nMatch User smith-gateway\n    MaxSessions 0\n"
	if c := byID(Run(context.Background(), Inputs{Facts: f, State: st}), "sshd-dropin"); c.Status != StatusPass {
		t.Fatalf("clean drop-in = %+v", c)
	}
	f.SSHD.SmithDropIn = "PasswordAuthentication yes\n"
	if c := byID(Run(context.Background(), Inputs{Facts: f, State: st}), "sshd-dropin"); c.Status != StatusFail {
		t.Fatalf("password auth must fail: %+v", c)
	}
	f.SSHD.SmithDropInReadable = false
	if c := byID(Run(context.Background(), Inputs{Facts: f, State: st}), "sshd-dropin"); c.Status != StatusWarn {
		t.Fatalf("unreadable drop-in must warn, not pass: %+v", c)
	}
	f.SSHD.SmithDropInPresent = false
	f.SSHD.Active = hostfacts.No
	r = Run(context.Background(), Inputs{Facts: f, State: st})
	if byID(r, "sshd").Status != StatusFail || byID(r, "sshd-dropin").Status != StatusFail {
		t.Fatalf("remote access without sshd must fail: %+v %+v", byID(r, "sshd"), byID(r, "sshd-dropin"))
	}
}

func TestDriftAndInterfaceChecks(t *testing.T) {
	f := facts(t)
	f.Accounts["smith-runtime"] = hostfacts.Account{Name: "smith-runtime", Exists: true, UID: 956, GID: 956}
	f.SubUID = []hostfacts.SubIDRange{{Owner: "smith-runtime", Start: 165536, Count: 65536}}
	f.SubGID = f.SubUID
	f.Linger["smith-runtime"] = hostfacts.Yes
	st := &setup.State{Version: 1, HostID: setup.HostID(f.MachineID), Accounts: map[string]setup.AccountIDs{"smith-runtime": {UID: 956, GID: 956}},
		SubUID: setup.IDRange{Start: 165536, Count: 65536}, SubGID: setup.IDRange{Start: 165536, Count: 65536},
		Interface: &setup.InterfaceRecord{Name: "eno2", Family: "ipv4", Prefix: "192.168.1.10/24"}, UpdatedAt: time.Now()}
	r := Run(context.Background(), Inputs{Facts: f, State: st})
	if byID(r, "setup-state").Status != StatusPass || byID(r, "gateway-interface").Status != StatusPass || byID(r, "linger").Status != StatusPass || byID(r, "subids").Status != StatusPass {
		t.Fatalf("clean state should pass: %+v", r.Checks)
	}
	f.Accounts["smith-runtime"] = hostfacts.Account{Name: "smith-runtime", Exists: true, UID: 957, GID: 956}
	r = Run(context.Background(), Inputs{Facts: f, State: st})
	if c := byID(r, "setup-state"); c.Status != StatusFail || !strings.Contains(c.Detail, "uid 957") {
		t.Fatalf("uid drift must fail: %+v", c)
	}
	f.Interfaces = nil
	if c := byID(Run(context.Background(), Inputs{Facts: f, State: st}), "gateway-interface"); c.Status != StatusFail {
		t.Fatalf("missing interface must fail: %+v", c)
	}
}

func TestToolsDiskHerdrAndAppArmor(t *testing.T) {
	f := facts(t)
	delete(f.Tools, "nft")
	f.Tools["herdr"] = hostfacts.Tool{Name: "herdr", Present: true, Version: "0.7.0"}
	f.AppArmor = hostfacts.AppArmorEnabled
	r := Run(context.Background(), Inputs{Facts: f, Lock: lock(t), Config: config.Default(), DiskUsage: func(p string) (hostfacts.DiskUsage, error) {
		return hostfacts.DiskUsage{Free: 1 << 30, Total: 50 << 30}, nil
	}})
	if c := byID(r, "tools"); c.Status != StatusFail || !strings.Contains(c.Detail, "nft") {
		t.Fatalf("missing nft must fail tools: %+v", c)
	}
	if c := byID(r, "disk:/var/lib/smith"); c.Status != StatusFail {
		t.Fatalf("1 GiB free must fail: %+v", c)
	}
	if c := byID(r, "herdr"); c.Status != StatusFail || !strings.Contains(c.Detail, "0.7.0") {
		t.Fatalf("mismatched herdr must fail: %+v", c)
	}
	if c := byID(r, "apparmor"); c.Status != StatusWarn {
		t.Fatalf("enabled apparmor must warn about rootless: %+v", c)
	}
	if c := byID(r, "config"); c.Status != StatusPass {
		t.Fatalf("config provided must pass: %+v", c)
	}
	// From Herdr 0.9.0 a different client still attaches natively (ADR-0027 D1).
	newer := lock(t)
	h := newer.Components["herdr"]
	h.Version = "0.9.3"
	newer.Components["herdr"] = h
	f.Tools["herdr"] = hostfacts.Tool{Name: "herdr", Present: true, Version: "0.9.5"}
	if c := byID(Run(context.Background(), Inputs{Facts: f, Lock: newer}), "herdr"); c.Status != StatusPass || !strings.Contains(c.Detail, "0.9.3") {
		t.Fatalf("a compatible herdr must pass: %+v", c)
	}
	delete(f.Tools, "herdr")
	if c := byID(Run(context.Background(), Inputs{Facts: f, Lock: lock(t)}), "herdr"); c.Status != StatusWarn {
		t.Fatalf("missing herdr must only warn: %+v", c)
	}
	warnDisk := Run(context.Background(), Inputs{Facts: f, DiskUsage: func(string) (hostfacts.DiskUsage, error) {
		return hostfacts.DiskUsage{Free: 5 << 30, Total: 50 << 30}, nil
	}})
	if c := byID(warnDisk, "disk:/var/lib/smith"); c.Status != StatusWarn {
		t.Fatalf("5 GiB free must warn: %+v", c)
	}
	missingDir := Run(context.Background(), Inputs{Facts: f, DiskUsage: func(p string) (hostfacts.DiskUsage, error) {
		if p == "/var/lib" {
			return hostfacts.DiskUsage{Free: 50 << 30, Total: 100 << 30}, nil
		}
		return hostfacts.DiskUsage{}, errors.New("no such file")
	}})
	if c := byID(missingDir, "disk:/var/lib/smith"); c.Status != StatusPass {
		t.Fatalf("nearest parent must be measured: %+v", c)
	}
}

func TestConfigErrorAndCgroupFailures(t *testing.T) {
	f := facts(t)
	f.Cgroup = hostfacts.Cgroup{V2: false}
	r := Run(context.Background(), Inputs{Facts: f, ConfigErr: errors.New("bad yaml")})
	if byID(r, "config").Status != StatusFail || byID(r, "cgroup").Status != StatusFail {
		t.Fatalf("checks = %+v", r.Checks)
	}
	f.Cgroup = hostfacts.Cgroup{V2: true, DefaultDelegated: []string{"pids", "memory"}, SliceControllers: map[int][]string{}}
	if c := byID(Run(context.Background(), Inputs{Facts: f}), "cgroup"); c.Status != StatusFail || !strings.Contains(c.Detail, "cpu") {
		t.Fatalf("missing cpu delegation must fail: %+v", c)
	}
}

// TestRelayLauncherCheck covers what an operator needs to know before
// trusting that a daemon restart keeps live connections: whether each relay
// gets its own transient unit (ADR-0008) or runs as a child of smithd.
func TestRelayLauncherCheck(t *testing.T) {
	cfg := config.Default()
	runtime := cfg.Runtime.Account

	// Before setup there is no runtime account at all.
	f := facts(t)
	r := Run(context.Background(), Inputs{Facts: f, Config: cfg, Lock: lock(t)})
	if c := byID(r, "relay-launcher"); c.Status != StatusWarn || !strings.Contains(c.Detail, "does not exist") {
		t.Fatalf("no account = %+v", c)
	}

	// The production shape: an active user manager with lingering.
	f = facts(t)
	f.Accounts[runtime] = hostfacts.Account{Name: runtime, Exists: true, UID: 956}
	f.UserManager[runtime] = hostfacts.Yes
	f.Linger[runtime] = hostfacts.Yes
	r = Run(context.Background(), Inputs{Facts: f, Config: cfg, Lock: lock(t)})
	if c := byID(r, "relay-launcher"); c.Status != StatusPass || !strings.Contains(c.Detail, "transient user units") {
		t.Fatalf("production = %+v", c)
	}

	// A manager without lingering dies with the account's last sandbox and
	// takes every relay with it, so that is a failure, not a warning.
	f.Linger[runtime] = hostfacts.No
	r = Run(context.Background(), Inputs{Facts: f, Config: cfg, Lock: lock(t)})
	c := byID(r, "relay-launcher")
	if c.Status != StatusFail || !strings.Contains(c.Remediation, "enable-linger") {
		t.Fatalf("no lingering = %+v", c)
	}

	// No manager: relays still work, as children of smithd, and the check
	// says exactly that instead of pretending everything is fine.
	f.UserManager[runtime] = hostfacts.No
	f.Linger[runtime] = hostfacts.Yes
	r = Run(context.Background(), Inputs{Facts: f, Config: cfg, Lock: lock(t)})
	if c := byID(r, "relay-launcher"); c.Status != StatusWarn || !strings.Contains(c.Detail, "detached children") {
		t.Fatalf("no manager = %+v", c)
	}

	f.UserManager[runtime] = hostfacts.Unknown
	r = Run(context.Background(), Inputs{Facts: f, Config: cfg, Lock: lock(t)})
	if c := byID(r, "relay-launcher"); c.Status != StatusWarn || !strings.Contains(c.Detail, "cannot tell") {
		t.Fatalf("unknown = %+v", c)
	}
}

// TestBackendCheckOnAProductionHost covers what an operator sees after
// `smith install --apply`. The runtime account's docker socket lives under
// /run/user/<uid>, which is 0700, so no other account can even stat it.
// Reporting that as a failure made `smith doctor` exit non-zero on a healthy
// host and told the operator to start a daemon that was already running.
func TestBackendCheckOnAProductionHost(t *testing.T) {
	// A host as it stands after a successful apply, so that "no failing
	// check" means the whole report and not just this one.
	f := facts(t)
	f.Accounts["smith-runtime"] = hostfacts.Account{Name: "smith-runtime", Exists: true, UID: 956, GID: 956}
	f.SubUID = append(f.SubUID, hostfacts.SubIDRange{Owner: "smith-runtime", Start: 165536, Count: 65536})
	f.SubGID = append(f.SubGID, hostfacts.SubIDRange{Owner: "smith-runtime", Start: 165536, Count: 65536})
	denied := ProberFunc(func(context.Context) (backend.Capabilities, error) {
		return backend.Capabilities{}, ops.Wrap(ops.CategoryPrecondition,
			&fs.PathError{Op: "stat", Path: "/run/user/956/docker.sock", Err: fs.ErrPermission},
			"docker socket not accessible: /run/user/956/docker.sock")
	})

	// No daemon to ask: a warning that says why, not a failure.
	r := Run(context.Background(), Inputs{Facts: f, Prober: denied})
	c := byID(r, "backend")
	if c.Status != StatusWarn {
		t.Fatalf("private socket = %+v", c)
	}
	if !strings.Contains(c.Detail, "private to smith-runtime") || !strings.Contains(c.Remediation, "smith info") {
		t.Fatalf("the warning must explain itself: %+v", c)
	}
	if r.Failed() {
		t.Fatal("a healthy production host must not fail the report")
	}

	// The daemon owns that socket and probed it at start, so its answer is
	// the operator's view, marked as such.
	daemon := ProberFunc(func(context.Context) (backend.Capabilities, error) {
		return backend.Capabilities{Backend: "docker-rootless", ServerVersion: "29.7.2", APIVersion: "1.51",
			Rootless: true, DaemonUID: 956, CgroupVersion: 2, CgroupDriver: "systemd", StorageDriver: "overlayfs"}, nil
	})
	c = byID(Run(context.Background(), Inputs{Facts: f, Prober: denied, DaemonProber: daemon}), "backend")
	if c.Status != StatusPass || !strings.Contains(c.Detail, "reported by smithd") {
		t.Fatalf("daemon-reported probe = %+v", c)
	}

	// A daemon that cannot be reached either falls back to the warning.
	unreachable := ProberFunc(func(context.Context) (backend.Capabilities, error) {
		return backend.Capabilities{}, errors.New("smithd is not reachable")
	})
	if c := byID(Run(context.Background(), Inputs{Facts: f, Prober: denied, DaemonProber: unreachable}), "backend"); c.Status != StatusWarn {
		t.Fatalf("unreachable daemon = %+v", c)
	}

	// A socket that is genuinely broken is still a failure.
	missing := ProberFunc(func(context.Context) (backend.Capabilities, error) {
		return backend.Capabilities{}, ops.New(ops.CategoryPrecondition, "docker socket not accessible: no such file")
	})
	if c := byID(Run(context.Background(), Inputs{Facts: f, Prober: missing}), "backend"); c.Status != StatusFail {
		t.Fatalf("missing socket = %+v", c)
	}

	// In a development install the runtime account is the current user, so
	// a permission error on our own socket is a real fault.
	dev := facts(t)
	dev.Accounts["smith-runtime"] = hostfacts.Account{Name: "smith-runtime", Exists: true, UID: 1000, GID: 1000}
	if c := byID(Run(context.Background(), Inputs{Facts: dev, Prober: denied}), "backend"); c.Status != StatusFail {
		t.Fatalf("own socket denied = %+v", c)
	}
}

// TestAggregateLimitsAreVerifiedAgainstSystemd replaces a check that always
// warned "verification needs setup-state and a running daemon" and told the
// operator to run an apply they had already run. The effective slice
// properties are readable by any account, so they can be compared.
func TestAggregateLimitsAreVerifiedAgainstSystemd(t *testing.T) {
	f := facts(t)
	f.Accounts["smith-runtime"] = hostfacts.Account{Name: "smith-runtime", Exists: true, UID: 956, GID: 956}
	f.Cgroup.SliceControllers = map[int][]string{956: {"cpu", "memory", "pids"}}
	cfg := config.Default()
	cfg.Runtime.RequireVerifiedLimits = true
	applied := map[string]string{
		"CPUWeight": strconv.Itoa(cfg.Resources.Aggregate.CPUWeight),
		"MemoryMax": strconv.FormatInt(int64(cfg.Resources.Aggregate.MemoryMax), 10),
		"TasksMax":  strconv.Itoa(cfg.Resources.Aggregate.PidsMax),
	}
	in := Inputs{Facts: f, Config: cfg, SliceProperties: func(slice string) (map[string]string, error) {
		if slice != "user-956.slice" {
			t.Fatalf("slice = %q", slice)
		}
		return applied, nil
	}}
	c := byID(Run(context.Background(), in), "limits")
	if c.Status != StatusPass || !strings.Contains(c.Detail, "user-956.slice applies") {
		t.Fatalf("matching limits = %+v", c)
	}

	// A host whose slice says something else is a real finding: the
	// configuration promises a bound that is not applied.
	drifted := map[string]string{"CPUWeight": "100", "MemoryMax": applied["MemoryMax"], "TasksMax": applied["TasksMax"]}
	in.SliceProperties = func(string) (map[string]string, error) { return drifted, nil }
	c = byID(Run(context.Background(), in), "limits")
	if c.Status != StatusFail || !strings.Contains(c.Detail, "CPUWeight is 100") {
		t.Fatalf("drifted limits = %+v", c)
	}

	// Unreadable or absent properties are a warning, never a false PASS.
	in.SliceProperties = func(string) (map[string]string, error) { return nil, errors.New("no such unit") }
	if c := byID(Run(context.Background(), in), "limits"); c.Status != StatusWarn {
		t.Fatalf("unreadable = %+v", c)
	}
	in.SliceProperties = func(string) (map[string]string, error) { return map[string]string{"CPUWeight": "50"}, nil }
	if c := byID(Run(context.Background(), in), "limits"); c.Status != StatusWarn || !strings.Contains(c.Detail, "does not report") {
		t.Fatalf("partial properties = %+v", c)
	}
	in.SliceProperties = nil
	if c := byID(Run(context.Background(), in), "limits"); c.Status != StatusWarn {
		t.Fatalf("no reader = %+v", c)
	}
}

// TestSandboxEgressCheck covers what an operator can actually verify about
// the egress path (ADR-0009): whether sandboxes are given the proxy at all,
// and whether the token directory belongs to the proxy's group with the
// setgid bit, which is what lets smithd write tokens a different account
// can read.
func TestSandboxEgressCheck(t *testing.T) {
	f := facts(t)
	cfg := config.Default()
	dir := "/run/smith/egress-tokens"
	good := func(string) (DirOwner, error) {
		return DirOwner{IsDir: true, Mode: fs.ModeDir | fs.ModeSetgid | 0o750, UID: 956, GID: 952}, nil
	}
	gid := func(name string) (uint32, error) {
		if name != "smith-egress" {
			return 0, errors.New("unknown group")
		}
		return 952, nil
	}

	// Off, with no setup-state: a development daemon, where there is no
	// proxy to point at. Nothing is wrong.
	c := byID(Run(context.Background(), Inputs{Facts: f, Config: cfg, DirOwner: good, LookupGroupID: gid}), "egress-sandbox")
	if c.Status != StatusPass || !strings.Contains(c.Detail, "expected without") {
		t.Fatalf("development = %+v", c)
	}

	// Off on an installed host: restricted-egress then means no network at
	// all, which the operator needs to be told.
	state := &setup.State{Version: 1}
	c = byID(Run(context.Background(), Inputs{Facts: f, Config: cfg, State: state, DirOwner: good, LookupGroupID: gid}), "egress-sandbox")
	if c.Status != StatusWarn || !strings.Contains(c.Detail, "no outbound network at all") || !strings.Contains(c.Remediation, "sandbox_proxy: true") {
		t.Fatalf("installed but off = %+v", c)
	}

	// On and correct.
	on := config.Default()
	on.Egress.SandboxProxy = true
	in := Inputs{Facts: f, Config: on, State: state, DirOwner: good, LookupGroupID: gid}
	c = byID(Run(context.Background(), in), "egress-sandbox")
	if c.Status != StatusPass || !strings.Contains(c.Detail, dir) {
		t.Fatalf("on = %+v", c)
	}

	// The setgid bit missing is the failure that would make every request
	// of every sandbox be denied, with nothing in the sandbox to show why.
	in.DirOwner = func(string) (DirOwner, error) {
		return DirOwner{IsDir: true, Mode: fs.ModeDir | 0o750, UID: 956, GID: 952}, nil
	}
	c = byID(Run(context.Background(), in), "egress-sandbox")
	if c.Status != StatusFail || !strings.Contains(c.Detail, "setgid") {
		t.Fatalf("no setgid = %+v", c)
	}

	// The wrong group, world-readable, and a missing directory.
	in.DirOwner = func(string) (DirOwner, error) {
		return DirOwner{IsDir: true, Mode: fs.ModeDir | fs.ModeSetgid | 0o755, UID: 956, GID: 1000}, nil
	}
	c = byID(Run(context.Background(), in), "egress-sandbox")
	if c.Status != StatusFail || !strings.Contains(c.Detail, "expected smith-egress") || !strings.Contains(c.Detail, "others") {
		t.Fatalf("wrong group and mode = %+v", c)
	}
	in.DirOwner = func(string) (DirOwner, error) { return DirOwner{}, errors.New("no such file or directory") }
	c = byID(Run(context.Background(), in), "egress-sandbox")
	if c.Status != StatusFail || !strings.Contains(c.Remediation, "ExecStartPre") {
		t.Fatalf("missing directory = %+v", c)
	}

	// Without a way to stat it the check says so rather than claiming pass.
	in.DirOwner = nil
	if c := byID(Run(context.Background(), in), "egress-sandbox"); c.Status != StatusWarn {
		t.Fatalf("no stat = %+v", c)
	}
}

// TestConfigurationWarnsOnPreRenameKeys: the old spellings still work, and
// doctor is where the operator learns to update the file (ADR-0015).
func TestConfigurationWarnsOnPreRenameKeys(t *testing.T) {
	cfg, err := config.Parse(strings.NewReader("schema_version: 1\negress:\n  session_proxy: true\n"))
	if err != nil {
		t.Fatal(err)
	}
	f := facts(t)
	rep := Run(context.Background(), Inputs{Facts: f, Config: cfg})
	for _, c := range rep.Checks {
		if c.ID != "config" {
			continue
		}
		if c.Status != StatusWarn || !strings.Contains(c.Detail, "session_proxy") {
			t.Fatalf("config check = %+v", c)
		}
		return
	}
	t.Fatal("no config check in the report")
}

// TestConfigurationWarnsOnObsoleteKeys: keys ADR-0034 dropped still parse,
// and doctor asks for them to go.
func TestConfigurationWarnsOnObsoleteKeys(t *testing.T) {
	cfg, err := config.Parse(strings.NewReader("schema_version: 1\nterminal:\n  pane_history: false\n"))
	if err != nil {
		t.Fatal(err)
	}
	c := byID(Run(context.Background(), Inputs{Facts: facts(t), Config: cfg}), "config")
	if c.Status != StatusWarn || !strings.Contains(c.Detail, "terminal.pane_history") || !strings.Contains(c.Remediation, "delete") {
		t.Fatalf("config check = %+v", c)
	}
}

// TestConfigurationDefaultsRow: the file is compared key by key with what
// this version would write (ADR-0034 D5); a difference is information, so
// the row passes either way and names each key with both values.
func TestConfigurationDefaultsRow(t *testing.T) {
	baseline := setup.InstalledConfig("/etc/smith/config.yaml", true)
	run := func(cfg *config.Config) Check {
		return byID(Run(context.Background(), Inputs{Facts: facts(t), Config: cfg, ConfigBaseline: baseline}), "config-defaults")
	}
	same := *baseline
	if c := run(&same); c.Status != StatusPass || !strings.Contains(c.Detail, "every value matches") {
		t.Fatalf("same configuration = %+v", c)
	}
	changed := *baseline
	changed.Egress.Mode = "public"
	c := run(&changed)
	if c.Status != StatusPass || !strings.Contains(c.Detail, "1 value differs") || !strings.Contains(c.Detail, "egress.mode: public (default allowlist)") {
		t.Fatalf("changed configuration = %+v", c)
	}
	if c := byID(Run(context.Background(), Inputs{Facts: facts(t), Config: &changed}), "config-defaults"); c.Status != "MISSING" {
		t.Fatalf("without a baseline the row is left out: %+v", c)
	}
}

func TestHerdrMachines(t *testing.T) {
	f := facts(t)
	run := func(h *HerdrMachines) Check {
		return byID(Run(context.Background(), Inputs{Facts: f, HerdrMachines: h}), "herdr-machines")
	}
	if c := run(nil); c.Status != "MISSING" {
		t.Fatalf("no input must leave the row out: %+v", c)
	}
	if c := run(&HerdrMachines{}); c.Status != StatusPass || !strings.Contains(c.Detail, "off on this device") {
		t.Fatalf("off: %+v", c)
	}
	if c := run(&HerdrMachines{On: true, Machines: 2}); c.Status != StatusPass || !strings.Contains(c.Detail, "2 sandboxes") {
		t.Fatalf("on: %+v", c)
	}
	if c := run(&HerdrMachines{On: true, Machines: 1}); !strings.Contains(c.Detail, "1 sandbox saved as a Herdr machine") {
		t.Fatalf("one machine: %+v", c)
	}
	c := run(&HerdrMachines{On: true, Problem: "~/.ssh/config does not include ~/.ssh/smith.conf", Remediation: "run `smith install --client`"})
	if c.Status != StatusWarn || !strings.Contains(c.Detail, "smith.conf") || c.Remediation != "run `smith install --client`" {
		t.Fatalf("problem: %+v", c)
	}
}

func TestHerdrCoreMachines(t *testing.T) {
	f := facts(t)
	run := func(h *HerdrCoreMachines) Check {
		return byID(Run(context.Background(), Inputs{Facts: f, HerdrCoreMachines: h}), "herdr-core-machines")
	}
	if c := run(nil); c.Status != "MISSING" {
		t.Fatalf("no input must leave the row out: %+v", c)
	}
	if c := run(&HerdrCoreMachines{Version: "0.1.21"}); c.Status != StatusPass || !strings.Contains(c.Detail, "off on this device") {
		t.Fatalf("off: %+v", c)
	}
	if c := run(&HerdrCoreMachines{Version: "0.1.21", On: true, Machines: 2}); c.Status != StatusPass || c.Detail != "on, hc 0.1.21; 2 sandboxes are machines of the local hc" {
		t.Fatalf("on: %+v", c)
	}
	if c := run(&HerdrCoreMachines{Version: "0.1.21", On: true, Machines: 1}); !strings.Contains(c.Detail, "1 sandbox is a machine of the local hc") {
		t.Fatalf("one machine: %+v", c)
	}
	if c := run(&HerdrCoreMachines{Version: "0.1.21", On: true, Machines: 1, Declined: 2}); c.Status != StatusWarn || !strings.Contains(c.Detail, "hc refused to add 2") || !strings.Contains(c.Remediation, "smith herdr sync") {
		t.Fatalf("declined: %+v", c)
	}
	c := run(&HerdrCoreMachines{On: true, Problem: "~/.ssh/config does not include ~/.ssh/smith.conf", Remediation: "run `smith install --client`"})
	if c.Status != StatusWarn || !strings.Contains(c.Detail, "smith.conf") || c.Remediation != "run `smith install --client`" {
		t.Fatalf("problem: %+v", c)
	}
}

// Review finding D7: an installed host whose Smith units are down must fail
// the doctor, and root verifies the live egress table instead of warning
// that it cannot.
func TestDoctorReportsTheSmithUnitsAndTheLiveEgressTable(t *testing.T) {
	f := facts(t)
	f.Accounts["smith-runtime"] = hostfacts.Account{Name: "smith-runtime", Exists: true, UID: 956, GID: 956}
	st := &setup.State{Version: 1, Accounts: map[string]setup.AccountIDs{"smith-runtime": {UID: 956, GID: 956}}, Groups: map[string]int{"smith-control": 951}}
	down := map[string]hostfacts.TriState{"smithd.service": hostfacts.No, "smith-egress.service": hostfacts.Yes, "smith-nft.service": hostfacts.Unknown}
	r := Run(context.Background(), Inputs{Facts: f, State: st, UnitActive: func(u string) hostfacts.TriState { return down[u] }})
	if c := byID(r, "unit:smithd"); c.Status != StatusFail || !strings.Contains(c.Remediation, "systemctl status smithd.service") {
		t.Fatalf("inactive smithd = %+v", c)
	}
	if c := byID(r, "unit:smith-egress"); c.Status != StatusPass {
		t.Fatalf("active egress = %+v", c)
	}
	if c := byID(r, "unit:smith-nft"); c.Status != StatusWarn {
		t.Fatalf("unknown nft unit = %+v", c)
	}
	// Without a state (development host) the rows stay out.
	r = Run(context.Background(), Inputs{Facts: f, UnitActive: func(string) hostfacts.TriState { return hostfacts.No }})
	if c := byID(r, "unit:smithd"); c.Status != "MISSING" {
		t.Fatalf("no unit rows without an install: %+v", c)
	}
	// As root with a listing, the table is verified.
	f.CurrentUser = hostfacts.Account{Name: "root", Exists: true, UID: 0}
	cfg := config.Default()
	ruleset := setup.RenderEgressRuleset(956, cfg.Egress.ProxyPort, nft.RelayPool{Low: cfg.Access.HostPortPool[0], High: cfg.Access.HostPortPool[1], ControlGID: 951, ControlGroup: "smith-control"})
	r = Run(context.Background(), Inputs{Facts: f, Config: cfg, State: st, NFTList: func(context.Context) (string, error) { return ruleset, nil }})
	if c := byID(r, "nft"); c.Status != StatusPass {
		t.Fatalf("a matching live table must pass: %+v", c)
	}
	r = Run(context.Background(), Inputs{Facts: f, Config: cfg, State: st, NFTList: func(context.Context) (string, error) { return "", errors.New("No such file or directory") }})
	if c := byID(r, "nft"); c.Status != StatusFail || !strings.Contains(c.Remediation, "smith-nft.service") {
		t.Fatalf("a missing table must fail: %+v", c)
	}
	r = Run(context.Background(), Inputs{Facts: f, Config: cfg, State: st, NFTList: func(context.Context) (string, error) { return strings.ReplaceAll(ruleset, "956", "1000"), nil }})
	if c := byID(r, "nft"); c.Status != StatusFail || !strings.Contains(c.Detail, "drifted") {
		t.Fatalf("a table keyed on another uid must fail: %+v", c)
	}
	// machinectl is no longer required (setup uses systemd-run --machine).
	for _, tl := range RequiredTools {
		if tl == "machinectl" {
			t.Fatal("machinectl must not be a required tool")
		}
	}
}

// The legacy instance label (T-0019): a count from the daemon becomes a
// warning with the numbers, zero passes, and no daemon answer leaves the
// row out.
func TestLegacyInstanceLabelRow(t *testing.T) {
	f := facts(t)
	counts := func(n LegacyInstance) func(context.Context) (LegacyInstance, error) {
		return func(context.Context) (LegacyInstance, error) { return n, nil }
	}
	r := Run(context.Background(), Inputs{Facts: f, LegacyInstance: counts(LegacyInstance{Supported: true, Containers: 2, Volumes: 4})})
	if c := byID(r, "legacy-instance"); c.Status != StatusWarn || !strings.Contains(c.Detail, "2 containers and 4 volumes") || !strings.Contains(c.Detail, "no longer lists") || !strings.Contains(c.Remediation, "T-0019") {
		t.Fatalf("legacy resources must warn with the counts: %+v", c)
	}
	if c := byID(Run(context.Background(), Inputs{Facts: f, LegacyInstance: counts(LegacyInstance{Supported: true})}), "legacy-instance"); c.Status != StatusPass {
		t.Fatalf("no legacy resource must pass: %+v", c)
	}
	for name, in := range map[string]Inputs{
		"no prober":   {Facts: f},
		"unsupported": {Facts: f, LegacyInstance: counts(LegacyInstance{Containers: 3})},
		"no answer": {Facts: f, LegacyInstance: func(context.Context) (LegacyInstance, error) {
			return LegacyInstance{}, errors.New("daemon down")
		}},
	} {
		if c := byID(Run(context.Background(), in), "legacy-instance"); c.Status != "MISSING" {
			t.Fatalf("%s must leave the row out: %+v", name, c)
		}
	}
}

// The managed settings of the image (T-0025): the label the full build
// recorded against the repository's copy, in three states, and the deep
// listing of /etc/claude-code, which passes only when the recipe's file is
// alone there. No daemon answer leaves the rows out.
func TestImageManagedSettingsRows(t *testing.T) {
	f := facts(t)
	answer := func(m ManagedSettings) func(context.Context) (ManagedSettings, error) {
		return func(context.Context) (ManagedSettings, error) { return m, nil }
	}
	const repo = "sha256:" + "ab12cd34ef56ab12cd34ef56ab12cd34ef56ab12cd34ef56ab12cd34ef56ab12"
	r := Run(context.Background(), Inputs{Facts: f, ManagedSettings: answer(ManagedSettings{Supported: true, Image: "smith-runtime:v1", Label: repo, Expected: repo})})
	if c := byID(r, "managed-settings"); c.Status != StatusPass || !strings.Contains(c.Detail, "is the repository's (sha256:ab12cd34ef56)") {
		t.Fatalf("matching digests must pass: %+v", c)
	}
	if c := byID(r, "managed-drop-ins"); c.Status != "MISSING" {
		t.Fatalf("without the deep check the drop-ins row stays out: %+v", c)
	}
	r = Run(context.Background(), Inputs{Facts: f, ManagedSettings: answer(ManagedSettings{Supported: true, Image: "smith-runtime:v1", Label: "sha256:0000000000000000ff", Expected: repo})})
	if c := byID(r, "managed-settings"); c.Status != StatusFail || !strings.Contains(c.Detail, "sha256:000000000000") || !strings.Contains(c.Detail, "sha256:ab12cd34ef56") || !strings.Contains(c.Remediation, "smith install") {
		t.Fatalf("a different file must fail with both digests: %+v", c)
	}
	r = Run(context.Background(), Inputs{Facts: f, ManagedSettings: answer(ManagedSettings{Supported: true, Image: "smith-runtime:v1", Expected: repo})})
	if c := byID(r, "managed-settings"); c.Status != StatusWarn || !strings.Contains(c.Detail, "no managed-settings label") || !strings.Contains(c.Remediation, "T-0025") {
		t.Fatalf("a build without the label must warn: %+v", c)
	}
	deep := ManagedSettings{Supported: true, Image: "smith-runtime:v1", Label: repo, Expected: repo, Deep: true, Files: []string{ManagedSettingsPath}}
	if c := byID(Run(context.Background(), Inputs{Facts: f, ManagedSettings: answer(deep)}), "managed-drop-ins"); c.Status != StatusPass || !strings.Contains(c.Detail, "no managed-settings.d drop-in") {
		t.Fatalf("the recipe's file alone must pass the deep check: %+v", c)
	}
	deep.Files = []string{ManagedSettingsPath, "/etc/claude-code/managed-settings.d/50-test.json", "/etc/claude-code/managed-mcp.json"}
	if c := byID(Run(context.Background(), Inputs{Facts: f, ManagedSettings: answer(deep)}), "managed-drop-ins"); c.Status != StatusFail || !strings.Contains(c.Detail, "managed-settings.d/50-test.json, /etc/claude-code/managed-mcp.json") {
		t.Fatalf("a drop-in or a managed MCP file must fail: %+v", c)
	}
	for name, in := range map[string]Inputs{
		"no daemon":   {Facts: f},
		"unsupported": {Facts: f, ManagedSettings: answer(ManagedSettings{Label: repo})},
		"no answer": {Facts: f, ManagedSettings: func(context.Context) (ManagedSettings, error) {
			return ManagedSettings{}, errors.New("daemon down")
		}},
	} {
		if c := byID(Run(context.Background(), in), "managed-settings"); c.Status != "MISSING" {
			t.Fatalf("%s must leave the row out: %+v", name, c)
		}
	}
}
