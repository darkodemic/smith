package hostfacts

import (
	"context"
	"errors"
	"net"
	"os"
	"os/user"
	"strings"
	"testing"
	"time"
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

func TestParseOSReleaseAndFamily(t *testing.T) {
	arch := ParseOSRelease("NAME=\"Arch Linux\"\nPRETTY_NAME=\"Arch Linux\"\nID=arch\nBUILD_ID=rolling\n")
	if arch.ID != "arch" || FamilyOf(arch) != FamilyArch {
		t.Fatalf("arch = %+v family=%s", arch, FamilyOf(arch))
	}
	ubuntu := ParseOSRelease("ID=ubuntu\nID_LIKE=debian\nVERSION_ID=\"26.04\"\n")
	if FamilyOf(ubuntu) != FamilyDebian || ubuntu.VersionID != "26.04" {
		t.Fatalf("ubuntu = %+v", ubuntu)
	}
	// The RHEL family is told apart from Fedora by its own ID even though
	// ID_LIKE ends in fedora: Docker comes from a different source there
	// (ADR-0017 D10).
	for in, want := range map[string]Family{
		"ID=\"rocky\"\nID_LIKE=\"rhel centos fedora\"\n":                           FamilyRHEL,
		"ID=\"almalinux\"\nID_LIKE=\"rhel centos fedora\"\n":                       FamilyRHEL,
		"ID=\"centos\"\nID_LIKE=\"rhel fedora\"\nVERSION_ID=\"10\"\n":              FamilyRHEL,
		"ID=\"rhel\"\nID_LIKE=\"fedora\"\nVERSION_ID=\"9.4\"\n":                    FamilyRHEL,
		"ID=fedora\nVERSION_ID=44\n":                                               FamilyFedora,
		"ID=nobara\nID_LIKE=\"fedora\"\n":                                          FamilyFedora,
		"ID=\"opensuse-tumbleweed\"\nID_LIKE=\"opensuse suse\"\n":                  FamilySUSE,
		"ID=\"opensuse-leap\"\nID_LIKE=\"suse opensuse\"\nVERSION_ID=\"16.0\"\n":   FamilySUSE,
		"ID=\"opensuse-microos\"\nID_LIKE=\"suse opensuse opensuse-tumbleweed\"\n": FamilySUSE,
		"ID=\"sles\"\nVERSION_ID=\"15.6\"\n":                                       FamilySUSE,
		"ID=somefork\nID_LIKE=\"suse\"\n":                                          FamilySUSE,
		"ID=gentoo\n":                                                              FamilyUnknown,
	} {
		if got := FamilyOf(ParseOSRelease(in)); got != want {
			t.Errorf("FamilyOf(%q) = %s, want %s", in, got, want)
		}
	}
}

func TestUnsupportedReasonNamesSLESOnly(t *testing.T) {
	sles := ParseOSRelease("ID=\"sles\"\nVERSION_ID=\"15.6\"\n")
	if r := UnsupportedReason(sles); !strings.Contains(r, "SLES") || !strings.Contains(r, "s390x") {
		t.Fatalf("SLES reason = %q", r)
	}
	for _, in := range []string{"ID=\"opensuse-leap\"\nID_LIKE=\"suse opensuse\"\n", "ID=\"opensuse-tumbleweed\"\n", "ID=arch\n", "ID=gentoo\n"} {
		if r := UnsupportedReason(ParseOSRelease(in)); r != "" {
			t.Errorf("UnsupportedReason(%q) = %q, want none", in, r)
		}
	}
}

func TestIsUbuntuAtLeast(t *testing.T) {
	for in, want := range map[string]bool{
		"ID=ubuntu\nVERSION_ID=\"24.04\"\n":                 true,
		"ID=ubuntu\nVERSION_ID=\"26.04\"\n":                 true,
		"ID=ubuntu\nVERSION_ID=\"25.10\"\n":                 true,
		"ID=ubuntu\nVERSION_ID=\"22.04\"\n":                 false,
		"ID=ubuntu\n":                                       false,
		"ID=linuxmint\nID_LIKE=ubuntu\nVERSION_ID=\"22\"\n": false,
		"ID=debian\nVERSION_ID=\"13\"\n":                    false,
	} {
		if got := IsUbuntuAtLeast(ParseOSRelease(in), "24.04"); got != want {
			t.Errorf("IsUbuntuAtLeast(%q, 24.04) = %v, want %v", in, got, want)
		}
	}
}

func TestReadSysctl(t *testing.T) {
	files := map[string]string{"/proc/sys/kernel/apparmor_restrict_unprivileged_userns": "1\n"}
	read := func(p string) ([]byte, error) {
		if v, ok := files[p]; ok {
			return []byte(v), nil
		}
		return nil, &os.PathError{Op: "open", Path: p, Err: os.ErrNotExist}
	}
	if v, err := ReadSysctl(read, "kernel.apparmor_restrict_unprivileged_userns"); err != nil || v != "1" {
		t.Fatalf("value = %q err=%v", v, err)
	}
	if _, err := ReadSysctl(read, "kernel.unprivileged_userns_clone"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("an absent knob must be reported as not existing, got %v", err)
	}
	for _, bad := range []string{"", "kernel/../etc", "a b"} {
		if _, err := ReadSysctl(read, bad); err == nil || errors.Is(err, os.ErrNotExist) {
			t.Errorf("ReadSysctl(%q) must refuse the name, got %v", bad, err)
		}
	}
}

func TestParseSubIDsSkipsMalformed(t *testing.T) {
	got := ParseSubIDs("alice:100000:65536\nbroken\nbad:x:1\nsvc:200000:65536\n# comment\n")
	if len(got) != 2 || got[0].Owner != "alice" || got[0].End() != 165535 || got[1].Start != 200000 {
		t.Fatalf("ParseSubIDs = %+v", got)
	}
}

func TestParsePasswdAndLoginDefs(t *testing.T) {
	ids := ParsePasswdIDs("root:x:0:0:root:/root:/bin/bash\nalice:x:1000:1000::/home/alice:/usr/bin/zsh\nbad\n")
	if len(ids) != 2 || ids[1] != 1000 {
		t.Fatalf("ids = %v", ids)
	}
	defs := ParseLoginDefs("# comment\nSYS_UID_MIN\t500\nSYS_UID_MAX 999\nMAIL_DIR /var/spool/mail\n")
	if defs["SYS_UID_MIN"] != 500 || defs["SYS_UID_MAX"] != 999 || len(defs) != 2 {
		t.Fatalf("defs = %v", defs)
	}
	groups := ParseGroups("root:x:0:\ndocker:x:963:alice\n")
	if groups["docker"] != 963 {
		t.Fatalf("groups = %v", groups)
	}
}

func TestParseVersion(t *testing.T) {
	cases := map[string]string{
		"Docker version 29.7.2, build a7dcaa6fdb":                 "29.7.2",
		"rootlesskit version 3.1.0":                               "3.1.0",
		"herdr 0.8.2":                                             "0.8.2",
		"nftables v1.1.7 (Commodore Bullmoose #8)":                "1.1.7",
		"pasta 2026_07_28.f8df3f1":                                "2026_07_28.f8df3f1",
		"fuse-overlayfs: version 1.18\nfusermount3 version: 3.18": "1.18",
		"no version here":                                         "",
	}
	for in, want := range cases {
		if got := ParseVersion(in); got != want {
			t.Errorf("ParseVersion(%q) = %q, want %q", in, got, want)
		}
	}
	if got := ParseSystemdVersion("systemd 261 (261.2-1-arch)\n+PAM"); got != "261" {
		t.Fatalf("systemd version = %q", got)
	}
	if got := ParseDelegate("Delegate=pids memory cpu"); strings.Join(got, ",") != "pids,memory,cpu" {
		t.Fatalf("delegate = %v", got)
	}
	if got := ParseDelegate("Delegate=yes"); len(got) != 5 {
		t.Fatalf("delegate yes = %v", got)
	}
	if got := ParseDelegate("Delegate=no"); got != nil {
		t.Fatalf("delegate no = %v", got)
	}
}

func TestClassify(t *testing.T) {
	cases := []struct {
		name     string
		loopback bool
		addrs    []string
		want     InterfaceClass
	}{
		{"lo", true, []string{"127.0.0.1/8"}, ClassLoopback},
		{"wg0", false, []string{"10.8.0.2/24"}, ClassVPN},
		{"tailscale0", false, []string{"100.101.102.103/32"}, ClassVPN},
		{"eth9", false, []string{"100.64.1.2/10"}, ClassVPN},
		{"eno2", false, []string{"192.168.1.10/24", "fe80::1/64"}, ClassLAN},
		{"eno1", false, nil, ClassUnknown},
		{"eth0", false, []string{"203.0.113.5/24"}, ClassPublic},
		{"eth1", false, []string{"192.168.0.2/24", "203.0.113.5/24"}, ClassPublic},
		{"docker0", false, []string{"172.17.0.1/16"}, ClassContainer},
		{"br-4173591c4d55", false, []string{"172.18.0.1/16"}, ClassContainer},
		{"veth1234", false, nil, ClassContainer},
		{"enp0", false, []string{"fd00::5/64"}, ClassLAN},
		{"tun0", false, nil, ClassVPN},
	}
	for _, c := range cases {
		var addrs []*net.IPNet
		for _, a := range c.addrs {
			addrs = append(addrs, cidr(t, a))
		}
		if got := Classify(c.name, c.loopback, addrs); got != c.want {
			t.Errorf("Classify(%s) = %s, want %s", c.name, got, c.want)
		}
	}
	lan := Interface{Name: "eno2", Class: ClassLAN, Addrs: []*net.IPNet{cidr(t, "fe80::1/64"), cidr(t, "192.168.1.10/24")}}
	if p := lan.PrimaryPrefix(); p == nil || p.IP.String() != "192.168.1.10" {
		t.Fatalf("PrimaryPrefix = %v", p)
	}
	if !lan.Selectable() || (Interface{Class: ClassPublic}).Selectable() || (Interface{Class: ClassContainer}).Selectable() {
		t.Fatal("selectable classes wrong")
	}
}

// fixtureCollector returns a collector that answers from maps instead of
// touching the host.
func fixtureCollector(files map[string]string, dirs map[string][]string, runs map[string]string, users map[string]*user.User, tools map[string]string, ifaces []NetInterface) *Collector {
	return &Collector{
		ReadFile: func(p string) ([]byte, error) {
			if v, ok := files[p]; ok {
				return []byte(v), nil
			}
			return nil, errors.New("no such file")
		},
		ReadDir: func(p string) ([]string, error) {
			if v, ok := dirs[p]; ok {
				return v, nil
			}
			return nil, errors.New("no such dir")
		},
		Stat: func(p string) (bool, error) {
			_, okf := files[p]
			_, okd := dirs[p]
			return okf || okd, nil
		},
		LookupUser: func(name string) (*user.User, error) {
			if u, ok := users[name]; ok {
				return u, nil
			}
			return nil, user.UnknownUserError(name)
		},
		CurrentUser: func() (*user.User, error) { return users["alice"], nil },
		LookPath: func(name string) (string, error) {
			if p, ok := tools[name]; ok {
				return p, nil
			}
			return "", errors.New("not found")
		},
		Run: func(ctx context.Context, argv ...string) (string, error) {
			key := strings.Join(argv, " ")
			if out, ok := runs[key]; ok {
				if strings.HasPrefix(out, "ERR:") {
					return strings.TrimPrefix(out, "ERR:"), errors.New("exit 1")
				}
				return out, nil
			}
			return "", errors.New("command not stubbed: " + key)
		},
		Interfaces: func() ([]NetInterface, error) { return ifaces, nil },
		Uname:      func() (string, string, error) { return "7.2.2-arch1-1", "x86_64", nil },
		Now:        func() time.Time { return time.Date(2026, 9, 5, 12, 0, 0, 0, time.UTC) },
		Timeout:    time.Second,
	}
}

// RefHostFixture mirrors the reference workstation before setup.
func RefHostFixture(t *testing.T) *Collector {
	t.Helper()
	files := map[string]string{
		"/etc/os-release":                   "NAME=\"Arch Linux\"\nID=arch\nPRETTY_NAME=\"Arch Linux\"\n",
		"/etc/machine-id":                   "0123456789abcdef0123456789abcdef\n",
		"/etc/login.defs":                   "SYS_UID_MIN 500\nSYS_UID_MAX 999\nSYS_GID_MIN 500\nSYS_GID_MAX 999\n",
		"/etc/passwd":                       "root:x:0:0::/root:/bin/bash\nalice:x:1000:1000::/home/alice:/usr/bin/zsh\nsystemd-network:x:998:998::/:/usr/bin/nologin\ndocker-dummy:x:999:999::/:/usr/bin/nologin\n",
		"/etc/group":                        "root:x:0:\ndocker:x:963:alice\nwheel:x:998:alice\nsomething:x:999:\n",
		"/etc/subuid":                       "alice:100000:65536\n",
		"/etc/subgid":                       "alice:100000:65536\n",
		"/sys/fs/cgroup/cgroup.controllers": "cpuset cpu io memory pids\n",
		"/sys/fs/cgroup/user.slice/user-1000.slice/cgroup.controllers": "cpu memory pids\n",
		"/etc/ssh/sshd_config":                    "Include /etc/ssh/sshd_config.d/*.conf\n#Port 22\nAuthorizedKeysFile .ssh/authorized_keys\n",
		"/sys/module/apparmor/parameters/enabled": "N\n",
	}
	dirs := map[string][]string{
		"/etc/ssh/sshd_config.d": {"20-systemd-userdb.conf", "99-archlinux.conf"},
	}
	runs := map[string]string{
		"systemctl cat user@.service":            "# /usr/lib/systemd/system/user@.service\n[Service]\nDelegate=pids memory cpu\n",
		"systemctl --version":                    "systemd 261 (261.2-1-arch)\n",
		"systemctl is-active sshd.service":       "ERR:inactive\n",
		"systemctl is-enabled sshd.service":      "ERR:disabled\n",
		"loginctl show-user alice -p Linger":     "Linger=no\n",
		"/usr/bin/docker --version":              "Docker version 29.7.2, build a7dcaa6fdb\n",
		"/usr/bin/rootlesskit --version":         "rootlesskit version 3.1.0\n",
		"/usr/bin/slirp4netns --version":         "slirp4netns version 1.3.5\n",
		"/usr/bin/pasta --version":               "pasta 2026_07_28.f8df3f1\n",
		"/usr/bin/fuse-overlayfs --version":      "fuse-overlayfs: version 1.18\n",
		"/usr/bin/nft --version":                 "nftables v1.1.7 (Commodore Bullmoose #8)\n",
		"/home/alice/.local/bin/herdr --version": "herdr 0.8.2\n",
	}
	users := map[string]*user.User{
		"alice": {Uid: "1000", Gid: "1000", Username: "alice", HomeDir: "/home/alice"},
	}
	tools := map[string]string{
		"docker": "/usr/bin/docker", "rootlesskit": "/usr/bin/rootlesskit", "slirp4netns": "/usr/bin/slirp4netns",
		"pasta": "/usr/bin/pasta", "fuse-overlayfs": "/usr/bin/fuse-overlayfs", "newuidmap": "/usr/bin/newuidmap",
		"newgidmap": "/usr/bin/newgidmap", "nft": "/usr/bin/nft", "sshd": "/usr/bin/sshd", "herdr": "/home/alice/.local/bin/herdr",
		"machinectl": "/usr/bin/machinectl", "loginctl": "/usr/bin/loginctl", "systemctl": "/usr/bin/systemctl", "dockerd": "/usr/bin/dockerd",
	}
	ifaces := []NetInterface{
		{Name: "lo", Loopback: true, Up: true, Addrs: []*net.IPNet{cidr(t, "127.0.0.1/8")}},
		{Name: "eno2", Up: true, Addrs: []*net.IPNet{cidr(t, "192.168.1.10/24"), cidr(t, "fe80::1/64")}},
		{Name: "eno1", Up: false},
		{Name: "docker0", Up: false, Addrs: []*net.IPNet{cidr(t, "172.17.0.1/16")}},
		{Name: "br-4173591c4d55", Up: false, Addrs: []*net.IPNet{cidr(t, "172.18.0.1/16")}},
	}
	return fixtureCollector(files, dirs, runs, users, tools, ifaces)
}

func TestCollectRefHostFixture(t *testing.T) {
	f, err := RefHostFixture(t).Collect(context.Background(), Options{})
	if err != nil {
		t.Fatal(err)
	}
	if f.Family != FamilyArch || f.Kernel != "7.2.2-arch1-1" || f.SystemdVersion != "261" || f.MachineID != "0123456789abcdef0123456789abcdef" {
		t.Fatalf("basic facts = %+v", f)
	}
	if !f.Cgroup.V2 || strings.Join(f.Cgroup.DefaultDelegated, ",") != "pids,memory,cpu" {
		t.Fatalf("cgroup = %+v", f.Cgroup)
	}
	if ok, missing := f.SliceHasControllers(1000, "cpu", "memory", "pids"); !ok {
		t.Fatalf("slice controllers missing %v", missing)
	}
	if ok, _ := f.SliceHasControllers(4242, "cpu", "memory", "pids"); !ok {
		t.Fatal("default delegation should satisfy a not-yet-existing slice")
	}
	if !f.CurrentUser.Exists || f.CurrentUser.UID != 1000 {
		t.Fatalf("current user = %+v", f.CurrentUser)
	}
	if f.Account("smith-runtime").Exists {
		t.Fatal("smith-runtime must not exist in the fixture")
	}
	if len(f.SubUID) != 1 || f.SubUID[0].Owner != "alice" {
		t.Fatalf("subuid = %+v", f.SubUID)
	}
	if f.Linger["alice"] != No {
		t.Fatalf("linger = %v", f.Linger)
	}
	if f.SSHD.Active != No || f.SSHD.Enabled != No || f.SSHD.ServiceName != "sshd.service" || f.SSHD.ConfigIncludesDropIns != Yes || len(f.SSHD.OtherDropIns) != 0 || f.SSHD.SmithDropInPresent || f.SSHD.ConfigPath != "/etc/ssh/sshd_config" {
		t.Fatalf("sshd = %+v", f.SSHD)
	}
	if f.Tools["docker"].Version != "29.7.2" || f.Tools["herdr"].Version != "0.8.2" || !f.Tools["newuidmap"].Present || f.Tools["newuidmap"].Version != "" {
		t.Fatalf("tools = %+v", f.Tools)
	}
	if f.AppArmor != AppArmorDisabled {
		t.Fatalf("apparmor = %s", f.AppArmor)
	}
	sel := f.SelectableInterfaces()
	if len(sel) != 1 || sel[0].Name != "eno2" || sel[0].Class != ClassLAN {
		t.Fatalf("selectable = %+v", sel)
	}
	if len(f.UsedUIDs) != 4 || f.Groups["docker"] != 963 {
		t.Fatalf("ids = %v groups=%v", f.UsedUIDs, f.Groups)
	}
}

func TestCollectToleratesMissingProbes(t *testing.T) {
	c := fixtureCollector(map[string]string{}, map[string][]string{}, map[string]string{}, map[string]*user.User{
		"alice": {Uid: "1000", Gid: "1000", Username: "alice", HomeDir: "/home/alice"},
	}, map[string]string{}, nil)
	f, err := c.Collect(context.Background(), Options{})
	if err != nil {
		t.Fatalf("Collect must not fail on missing probes: %v", err)
	}
	if f.Family != FamilyUnknown || f.SSHD.Active != Unknown || f.AppArmor != AppArmorUnavailable || f.Tools["docker"].Present {
		t.Fatalf("facts = %+v", f)
	}
	if len(f.Warnings) == 0 {
		t.Fatal("expected warnings for missing probes")
	}
}

func TestCollectDetectsSmithDropInAndOperatorDropIns(t *testing.T) {
	c := RefHostFixture(t)
	base := c.ReadDir
	c.ReadDir = func(p string) ([]string, error) {
		if p == "/etc/ssh/sshd_config.d" {
			return []string{"10-smith.conf", "50-mine.conf", "99-archlinux.conf", "README"}, nil
		}
		return base(p)
	}
	baseRead := c.ReadFile
	c.ReadFile = func(p string) ([]byte, error) {
		if p == "/etc/ssh/sshd_config.d/10-smith.conf" {
			return nil, errors.New("permission denied")
		}
		return baseRead(p)
	}
	f, err := c.Collect(context.Background(), Options{})
	if err != nil {
		t.Fatal(err)
	}
	if !f.SSHD.SmithDropInPresent || f.SSHD.SmithDropInReadable || strings.Join(f.SSHD.OtherDropIns, ",") != "50-mine.conf" {
		t.Fatalf("sshd = %+v", f.SSHD)
	}
}

func TestCollectDetectsTheSmithFenceInSSHDConfig(t *testing.T) {
	c := RefHostFixture(t)
	f, err := c.Collect(context.Background(), Options{})
	if err != nil {
		t.Fatal(err)
	}
	if f.SSHD.SmithFenced {
		t.Fatal("the pristine sshd_config carries no fence")
	}
	baseRead := c.ReadFile
	c.ReadFile = func(p string) ([]byte, error) {
		if p == "/etc/ssh/sshd_config" {
			return []byte(SmithFenceBegin + " (managed by `smith install`)\nInclude /etc/ssh/sshd_config.d/*.conf\n" + SmithFenceEnd + "\n#Port 22\n"), nil
		}
		return baseRead(p)
	}
	f, err = c.Collect(context.Background(), Options{})
	if err != nil {
		t.Fatal(err)
	}
	if !f.SSHD.SmithFenced || f.SSHD.ConfigIncludesDropIns != Yes {
		t.Fatalf("fenced include not detected: %+v", f.SSHD)
	}
}

// TestCollectReadsTheVendorSSHDConfigWhenEtcHasNone covers openSUSE
// Tumbleweed and Leap 16, whose openssh package installs sshd_config under
// /usr/etc and leaves /etc/ssh/sshd_config.d to the administrator: the Include
// state comes from the vendor file, and the fact records which file was read.
func TestCollectReadsTheVendorSSHDConfigWhenEtcHasNone(t *testing.T) {
	c := RefHostFixture(t)
	baseRead := c.ReadFile
	c.ReadFile = func(p string) ([]byte, error) {
		switch p {
		case "/etc/ssh/sshd_config":
			return nil, errors.New("no such file")
		case "/usr/etc/ssh/sshd_config":
			return []byte("Port 2222\n#Include /etc/ssh/sshd_config.d/*.conf\n"), nil
		}
		return baseRead(p)
	}
	f, err := c.Collect(context.Background(), Options{})
	if err != nil {
		t.Fatal(err)
	}
	if f.SSHD.ConfigPath != "/usr/etc/ssh/sshd_config" || f.SSHD.ConfigIncludesDropIns != No || f.SSHD.Port != 2222 {
		t.Fatalf("sshd = %+v", f.SSHD)
	}
	// Neither file readable: the state stays unknown and nothing is guessed.
	c.ReadFile = func(p string) ([]byte, error) {
		if strings.HasSuffix(p, "/ssh/sshd_config") {
			return nil, errors.New("permission denied")
		}
		return baseRead(p)
	}
	f, err = c.Collect(context.Background(), Options{})
	if err != nil {
		t.Fatal(err)
	}
	if f.SSHD.ConfigPath != "" || f.SSHD.ConfigIncludesDropIns != Unknown || f.SSHD.ConfigContent != "" {
		t.Fatalf("unreadable sshd_config = %+v", f.SSHD)
	}
}

func TestUnitActiveStates(t *testing.T) {
	c := RefHostFixture(t)
	baseRun := c.Run
	c.Run = func(ctx context.Context, argv ...string) (string, error) {
		switch strings.Join(argv, " ") {
		case "systemctl is-active firewalld.service":
			return "active\n", nil
		case "systemctl is-active nftables.service":
			return "inactive\n", errors.New("exit 3")
		case "systemctl is-active nothing.service":
			return "", errors.New("systemctl: not found")
		}
		return baseRun(ctx, argv...)
	}
	ctx := context.Background()
	if got := c.UnitActive(ctx, "firewalld.service"); got != Yes {
		t.Fatalf("firewalld = %s", got)
	}
	if got := c.UnitActive(ctx, "nftables.service"); got != No {
		t.Fatalf("nftables = %s", got)
	}
	if got := c.UnitActive(ctx, "nothing.service"); got != Unknown {
		t.Fatalf("missing systemctl = %s", got)
	}
}

func TestAccountOfKeepsTheGECOSComment(t *testing.T) {
	a := accountOf(&user.User{Username: "smith-runtime", Uid: "956", Gid: "956", HomeDir: "/var/lib/smith-runtime", Name: SetupCommentPrefix + "runtime"})
	if a.Comment != "Smith runtime" || !a.CreatedBySetup() {
		t.Fatalf("account = %+v", a)
	}
	if (Account{Name: "x", Exists: true, Comment: "Someone"}).CreatedBySetup() || (Account{Name: "y", Comment: SetupCommentPrefix + "z"}).CreatedBySetup() {
		t.Fatal("only an existing account with the stamp counts")
	}
}

// A socket-activated sshd (ssh.socket, Ubuntu 22.10 and later) has an
// inactive service unit until the first connection; it still counts as sshd
// being configured, or setup would lock the operator out with AllowUsers.
func TestCollectTreatsASocketActivatedSSHDAsInUse(t *testing.T) {
	c := RefHostFixture(t)
	inner := c.Run
	c.Run = func(ctx context.Context, argv ...string) (string, error) {
		switch strings.Join(argv, " ") {
		case "systemctl is-active sshd.service", "systemctl is-active ssh.service":
			return "inactive\n", errors.New("exit 3")
		case "systemctl is-enabled ssh.service":
			return "disabled\n", errors.New("exit 1")
		case "systemctl is-active ssh.socket":
			return "active\n", nil
		case "systemctl is-enabled ssh.socket":
			return "enabled\n", nil
		}
		return inner(ctx, argv...)
	}
	f, err := c.Collect(context.Background(), Options{})
	if err != nil {
		t.Fatal(err)
	}
	if f.SSHD.Active != Yes || !f.SSHD.SocketActivated || f.SSHD.SocketUnit != "ssh.socket" {
		t.Fatalf("socket-activated sshd must read as active: %+v", f.SSHD)
	}
}

func TestCollectReadsTheSSHSession(t *testing.T) {
	c := RefHostFixture(t)
	c.Getenv = func(name string) string {
		if name == "SSH_CONNECTION" {
			return "192.168.1.50 50000 192.168.1.10 22"
		}
		return ""
	}
	f, err := c.Collect(context.Background(), Options{})
	if err != nil {
		t.Fatal(err)
	}
	if f.SSHSession == nil || f.SSHSession.ServerIP.String() != "192.168.1.10" || f.SSHSession.ClientIP.String() != "192.168.1.50" {
		t.Fatalf("session = %+v", f.SSHSession)
	}
	c.Getenv = func(string) string { return "garbage" }
	f, _ = c.Collect(context.Background(), Options{})
	if f.SSHSession != nil {
		t.Fatalf("a malformed SSH_CONNECTION must be ignored: %+v", f.SSHSession)
	}
}

// doctor under sudo: root's PATH has no ~/.local/bin of the operator, where
// the operator-side installer puts herdr (found on the reference host 2026-10-24).
func TestToolsFallBackToTheOperatorsLocalBin(t *testing.T) {
	c := fixtureCollector(
		map[string]string{"/home/alice/.local/bin/herdr": "binary"},
		map[string][]string{},
		map[string]string{"/home/alice/.local/bin/herdr --version": "herdr 0.9.5\n"},
		map[string]*user.User{"alice": {Uid: "1000", Gid: "1000", Username: "alice", HomeDir: "/home/alice"}},
		map[string]string{}, nil)
	without, err := c.Collect(context.Background(), Options{Tools: []string{"herdr"}})
	if err != nil {
		t.Fatal(err)
	}
	if without.Tools["herdr"].Present {
		t.Fatalf("herdr must be absent without an operator home: %+v", without.Tools["herdr"])
	}
	with, err := c.Collect(context.Background(), Options{Tools: []string{"herdr"}, OperatorHome: "/home/alice"})
	if err != nil {
		t.Fatal(err)
	}
	if h := with.Tools["herdr"]; !h.Present || h.Path != "/home/alice/.local/bin/herdr" || h.Version != "0.9.5" {
		t.Fatalf("herdr = %+v", h)
	}
}
