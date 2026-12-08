package hostfacts

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

// NetInterface is the subset of net.Interface the collector needs, so tests
// can supply fixtures.
type NetInterface struct {
	Name     string
	Loopback bool
	Up       bool
	Addrs    []*net.IPNet
}

// Collector gathers Facts. Every probe is a function field so that tests can
// replace the host with fixtures; Default wires the real host.
type Collector struct {
	ReadFile    func(path string) ([]byte, error)
	ReadDir     func(path string) ([]string, error)
	Stat        func(path string) (bool, error)
	LookupUser  func(name string) (*user.User, error)
	CurrentUser func() (*user.User, error)
	LookPath    func(name string) (string, error)
	Run         func(ctx context.Context, argv ...string) (stdout string, err error)
	Interfaces  func() ([]NetInterface, error)
	Uname       func() (kernel, arch string, err error)
	// Getenv reads the collecting process's environment; nil reads none.
	Getenv  func(name string) string
	Now     func() time.Time
	Timeout time.Duration
}

// Default returns a collector bound to the real host.
func Default() *Collector {
	return &Collector{
		ReadFile: func(p string) ([]byte, error) { return os.ReadFile(filepath.Clean(p)) },
		ReadDir: func(p string) ([]string, error) {
			entries, err := os.ReadDir(p)
			if err != nil {
				return nil, err
			}
			names := make([]string, 0, len(entries))
			for _, e := range entries {
				names = append(names, e.Name())
			}
			return names, nil
		},
		Stat: func(p string) (bool, error) {
			_, err := os.Stat(p)
			if err == nil {
				return true, nil
			}
			if errors.Is(err, os.ErrNotExist) {
				return false, nil
			}
			return false, err
		},
		LookupUser:  user.Lookup,
		CurrentUser: user.Current,
		LookPath:    exec.LookPath,
		Run:         runCommand,
		Interfaces:  realInterfaces,
		Uname:       realUname,
		Getenv:      os.Getenv,
		Now:         time.Now,
		Timeout:     5 * time.Second,
	}
}

func runCommand(ctx context.Context, argv ...string) (string, error) {
	if len(argv) == 0 {
		return "", errors.New("empty argv")
	}
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Env = []string{"PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin", "LC_ALL=C"}
	var out, errb bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errb
	err := cmd.Run()
	if err != nil {
		return out.String() + errb.String(), err
	}
	return out.String() + errb.String(), nil
}

func realInterfaces() ([]NetInterface, error) {
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil, err
	}
	out := make([]NetInterface, 0, len(ifaces))
	for _, ifc := range ifaces {
		ni := NetInterface{
			Name:     ifc.Name,
			Loopback: ifc.Flags&net.FlagLoopback != 0,
			Up:       ifc.Flags&net.FlagUp != 0,
		}
		addrs, err := ifc.Addrs()
		if err == nil {
			for _, a := range addrs {
				if n, ok := a.(*net.IPNet); ok {
					ni.Addrs = append(ni.Addrs, n)
				}
			}
		}
		out = append(out, ni)
	}
	return out, nil
}

func realUname() (string, string, error) {
	var u unix.Utsname
	if err := unix.Uname(&u); err != nil {
		return "", runtime.GOARCH, err
	}
	return unix.ByteSliceToString(u.Release[:]), unix.ByteSliceToString(u.Machine[:]), nil
}

// DiskUsageOf reports free and total bytes of the filesystem holding path.
func DiskUsageOf(path string) (DiskUsage, error) {
	var st unix.Statfs_t
	if err := unix.Statfs(path, &st); err != nil {
		return DiskUsage{Path: path}, err
	}
	bsize := uint64(st.Bsize) //nolint:gosec // G115: the value is bounded before the conversion
	return DiskUsage{Path: path, Free: st.Bavail * bsize, Total: st.Blocks * bsize}, nil
}

// Options narrows what Collect looks at.
type Options struct {
	// Accounts to look up; SmithAccounts plus the operator are always added.
	Accounts []string
	// SliceUIDs are UIDs whose user slice controllers should be read.
	SliceUIDs []int
	// Tools to locate; DefaultTools when empty.
	Tools []string
	// OperatorHome is the operator's home directory when the collector runs
	// as another account (doctor under sudo). A tool missing from PATH is
	// also looked for in its ~/.local/bin, where the operator-side installer
	// puts herdr.
	OperatorHome string
}

// Collect inspects the host. It never returns an error for a missing tool or
// unreadable file; those become Warnings and unknown values. Only a failure
// to determine the current user is fatal.
func (c *Collector) Collect(ctx context.Context, opts Options) (*Facts, error) {
	f := &Facts{
		CollectedAt:  c.Now(),
		Accounts:     map[string]Account{},
		Groups:       map[string]int{},
		GroupMembers: map[string][]string{},
		Linger:       map[string]TriState{},
		UserManager:  map[string]TriState{},
		Tools:        map[string]Tool{},
		LoginDefs:    map[string]int{},
		Cgroup:       Cgroup{SliceControllers: map[int][]string{}},
		AppArmor:     AppArmorUnavailable,
	}
	warn := func(format string, args ...any) {
		f.Warnings = append(f.Warnings, fmt.Sprintf(format, args...))
	}

	cur, err := c.CurrentUser()
	if err != nil {
		return nil, fmt.Errorf("current user: %w", err)
	}
	f.CurrentUser = accountOf(cur)

	if data, err := c.ReadFile("/etc/os-release"); err == nil {
		f.OS = ParseOSRelease(string(data))
	} else {
		warn("os-release unreadable: %v", err)
	}
	f.Family = FamilyOf(f.OS)

	if k, a, err := c.Uname(); err == nil {
		f.Kernel, f.Arch = k, a
	} else {
		warn("uname: %v", err)
	}

	if data, err := c.ReadFile("/etc/machine-id"); err == nil {
		f.MachineID = strings.TrimSpace(string(data))
	} else {
		warn("machine-id unreadable: %v", err)
	}

	if data, err := c.ReadFile("/etc/login.defs"); err == nil {
		f.LoginDefs = ParseLoginDefs(string(data))
	}

	if data, err := c.ReadFile("/etc/passwd"); err == nil {
		f.UsedUIDs = ParsePasswdIDs(string(data))
	} else {
		warn("passwd unreadable: %v", err)
	}
	if data, err := c.ReadFile("/etc/group"); err == nil {
		f.UsedGIDs = ParsePasswdIDs(string(data))
		f.Groups = ParseGroups(string(data))
		f.GroupMembers = ParseGroupMembers(string(data))
	} else {
		warn("group unreadable: %v", err)
	}
	if data, err := c.ReadFile("/etc/subuid"); err == nil {
		f.SubUID = ParseSubIDs(string(data))
	}
	if data, err := c.ReadFile("/etc/subgid"); err == nil {
		f.SubGID = ParseSubIDs(string(data))
	}

	names := append([]string{}, SmithAccounts...)
	names = append(names, opts.Accounts...)
	names = append(names, f.CurrentUser.Name)
	for _, n := range uniq(names) {
		u, err := c.LookupUser(n)
		if err != nil {
			f.Accounts[n] = Account{Name: n}
			continue
		}
		f.Accounts[n] = accountOf(u)
	}

	c.collectCgroup(ctx, f, opts.SliceUIDs, warn)
	c.collectSystemd(ctx, f, warn)
	c.collectLinger(ctx, f, names)
	c.collectTools(ctx, f, opts.Tools, opts.OperatorHome)
	c.collectSSHD(ctx, f, warn)
	c.collectSSHSession(f)
	c.collectInterfaces(f, warn)
	c.collectAppArmor(f)
	return f, nil
}

func accountOf(u *user.User) Account {
	uid, _ := strconv.Atoi(u.Uid)
	gid, _ := strconv.Atoi(u.Gid)
	return Account{Name: u.Username, Exists: true, UID: uid, GID: gid, Home: u.HomeDir, Shell: shellOf(u.Username), Comment: u.Name}
}

// shellOf reads the login shell from /etc/passwd; os/user does not expose it.
func shellOf(name string) string {
	data, err := os.ReadFile("/etc/passwd")
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(data), "\n") {
		parts := strings.Split(line, ":")
		if len(parts) == 7 && parts[0] == name {
			return parts[6]
		}
	}
	return ""
}

func uniq(in []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, s := range in {
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	return out
}

func (c *Collector) run(ctx context.Context, argv ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, c.Timeout)
	defer cancel()
	return c.Run(ctx, argv...)
}

func (c *Collector) collectCgroup(ctx context.Context, f *Facts, uids []int, warn func(string, ...any)) {
	if ok, _ := c.Stat("/sys/fs/cgroup/cgroup.controllers"); ok {
		f.Cgroup.V2 = true
	}
	uids = append(uids, f.CurrentUser.UID)
	for name, acc := range f.Accounts {
		if acc.Exists && name != f.CurrentUser.Name {
			uids = append(uids, acc.UID)
		}
	}
	for _, uid := range uids {
		path := fmt.Sprintf("/sys/fs/cgroup/user.slice/user-%d.slice/cgroup.controllers", uid)
		if data, err := c.ReadFile(path); err == nil {
			f.Cgroup.SliceControllers[uid] = strings.Fields(string(data))
		}
	}
	if out, err := c.run(ctx, "systemctl", "cat", "user@.service"); err == nil {
		for _, line := range strings.Split(out, "\n") {
			line = strings.TrimSpace(line)
			if strings.HasPrefix(line, "Delegate=") {
				f.Cgroup.DefaultDelegated = ParseDelegate(line)
			}
		}
	} else {
		warn("systemctl cat user@.service: %v", err)
	}
}

func (c *Collector) collectSystemd(ctx context.Context, f *Facts, warn func(string, ...any)) {
	if out, err := c.run(ctx, "systemctl", "--version"); err == nil {
		f.SystemdVersion = ParseSystemdVersion(out)
	} else {
		warn("systemctl --version: %v", err)
	}
}

func (c *Collector) collectLinger(ctx context.Context, f *Facts, names []string) {
	for _, n := range uniq(names) {
		acc, ok := f.Accounts[n]
		if !ok || !acc.Exists {
			continue
		}
		f.UserManager[n] = c.userManagerState(ctx, acc.UID)
		if ok, _ := c.Stat("/var/lib/systemd/linger/" + n); ok {
			f.Linger[n] = Yes
			continue
		}
		out, err := c.run(ctx, "loginctl", "show-user", n, "-p", "Linger")
		switch {
		case err == nil && strings.Contains(out, "Linger=yes"):
			f.Linger[n] = Yes
		case err == nil && strings.Contains(out, "Linger=no"):
			f.Linger[n] = No
		case strings.Contains(out, "not logged in or lingering"):
			f.Linger[n] = No
		default:
			f.Linger[n] = Unknown
		}
	}
}

// userManagerState reports whether user@<uid>.service is active. The
// operator cannot look inside /run/user/<uid>, which is 0700, so the unit
// state is the only thing observable from outside the account.
func (c *Collector) userManagerState(ctx context.Context, uid int) TriState {
	return c.UnitActive(ctx, "user@"+strconv.Itoa(uid)+".service")
}

// UnitActive reports whether a system unit is active, from `systemctl
// is-active`, which any account may run. Doctor uses it for units whose
// mere presence changes the advice (firewalld.service). A systemctl that is
// missing or does not answer yields Unknown, never No.
func (c *Collector) UnitActive(ctx context.Context, unit string) TriState {
	out, err := c.run(ctx, "systemctl", "is-active", unit)
	switch state := strings.TrimSpace(out); {
	case state == "active":
		return Yes
	case state == "inactive" || state == "failed" || state == "deactivating":
		return No
	case err == nil && state != "":
		return No
	default:
		return Unknown
	}
}

func (c *Collector) collectTools(ctx context.Context, f *Facts, tools []string, operatorHome string) {
	if len(tools) == 0 {
		tools = DefaultTools
	}
	for _, t := range tools {
		path, err := c.LookPath(t)
		if err != nil && operatorHome != "" {
			// Root's PATH has no ~/.local/bin of the operator.
			candidate := filepath.Join(operatorHome, ".local", "bin", t)
			if ok, serr := c.Stat(candidate); serr == nil && ok {
				path, err = candidate, nil
			}
		}
		if err != nil {
			f.Tools[t] = Tool{Name: t}
			continue
		}
		tool := Tool{Name: t, Present: true, Path: path}
		switch t {
		case "newuidmap", "newgidmap", "machinectl", "loginctl", "sshd":
			// No stable --version output; presence is the fact.
		case "systemctl":
			tool.Version = f.SystemdVersion
		default:
			if out, err := c.run(ctx, path, "--version"); err == nil || out != "" {
				tool.Version = ParseVersion(out)
			}
		}
		f.Tools[t] = tool
	}
}

func (c *Collector) collectSSHD(ctx context.Context, f *Facts, warn func(string, ...any)) {
	s := SSHD{Active: Unknown, Enabled: Unknown, ConfigIncludesDropIns: Unknown, Port: 22, DropInPath: "/etc/ssh/sshd_config.d/10-smith.conf"}
	for _, unit := range []string{"sshd.service", "ssh.service"} {
		out, err := c.run(ctx, "systemctl", "is-active", unit)
		state := strings.TrimSpace(out)
		if state == "" {
			continue
		}
		if err != nil && state != "inactive" && state != "failed" && state != "activating" && state != "deactivating" {
			// "inactive" exits non-zero; anything else is unknown for this unit.
			continue
		}
		s.ServiceName = unit
		if state == "active" {
			s.Active = Yes
		} else {
			s.Active = No
		}
		if en, err := c.run(ctx, "systemctl", "is-enabled", unit); err == nil || strings.TrimSpace(en) != "" {
			switch strings.TrimSpace(en) {
			case "enabled", "enabled-runtime", "static", "indirect", "alias":
				s.Enabled = Yes
			case "disabled":
				s.Enabled = No
			}
		}
		break
	}
	// A socket-activated sshd (ssh.socket on Ubuntu 22.10 and later) is in
	// use while its service reads inactive until the first connection. An
	// active or enabled socket therefore counts as sshd being configured
	// on this host: setup must not restrict logins to the Smith accounts
	// as if sshd were unused, which would lock the operator out.
	for _, socket := range []string{"ssh.socket", "sshd.socket"} {
		active, aerr := c.run(ctx, "systemctl", "is-active", socket)
		enabled, eerr := c.run(ctx, "systemctl", "is-enabled", socket)
		isActive := aerr == nil && strings.TrimSpace(active) == "active"
		isEnabled := eerr == nil && strings.TrimSpace(enabled) == "enabled"
		if !isActive && !isEnabled {
			continue
		}
		s.SocketUnit, s.SocketActivated = socket, true
		s.Active, s.Enabled = Yes, Yes
		if s.ServiceName == "" {
			s.ServiceName = strings.TrimSuffix(socket, ".socket") + ".service"
		}
		break
	}
	if s.ServiceName == "" {
		s.ServiceName = "sshd.service"
		warn("host sshd unit state unknown")
	}
	for _, path := range sshdConfigPaths {
		data, err := c.ReadFile(path)
		if err != nil {
			continue
		}
		s.ConfigPath = path
		s.ConfigContent = string(data)
		s.ConfigIncludesDropIns = No
		s.SmithFenced = strings.Contains(s.ConfigContent, SmithFenceBegin)
		for _, line := range strings.Split(string(data), "\n") {
			trim := strings.TrimSpace(line)
			fields := strings.Fields(trim)
			if len(fields) >= 2 && strings.EqualFold(fields[0], "Include") && strings.Contains(fields[1], "sshd_config.d") {
				s.ConfigIncludesDropIns = Yes
			}
			if len(fields) == 2 && strings.EqualFold(fields[0], "Port") {
				if p, err := strconv.Atoi(fields[1]); err == nil {
					s.Port = p
				}
			}
		}
		break
	}
	if names, err := c.ReadDir("/etc/ssh/sshd_config.d"); err == nil {
		for _, n := range names {
			switch {
			case n == filepath.Base(s.DropInPath):
				s.SmithDropInPresent = true
				if data, err := c.ReadFile(s.DropInPath); err == nil {
					s.SmithDropInReadable = true
					s.SmithDropIn = string(data)
				}
			case IsDistroDropIn(n), !strings.HasSuffix(n, ".conf"):
			default:
				s.OtherDropIns = append(s.OtherDropIns, n)
			}
		}
	}
	sort.Strings(s.OtherDropIns)
	f.SSHD = s
}

// sshdConfigPaths are the places sshd_config lives, in the order sshd itself
// looks: the administrator's file under /etc, then the vendor copy under
// /usr/etc that openSUSE Tumbleweed and Leap 16 install (their openssh
// package puts sshd_config in %_distconfdir and leaves /etc/ssh/sshd_config.d
// for the administrator). The second is read only when the first is absent
// or unreadable, which is exactly when sshd would fall back to it.
var sshdConfigPaths = []string{"/etc/ssh/sshd_config", "/usr/etc/ssh/sshd_config"}

// Sysctl reads a kernel parameter such as
// kernel.apparmor_restrict_unprivileged_userns from /proc/sys, which any
// account may read. A parameter this kernel does not expose returns an error
// that wraps fs.ErrNotExist, so callers can tell "absent" from "unreadable".
func Sysctl(name string) (string, error) {
	return ReadSysctl(func(p string) ([]byte, error) { return os.ReadFile(filepath.Clean(p)) }, name)
}

// ReadSysctl is Sysctl over an injectable reader, for tests.
func ReadSysctl(readFile func(path string) ([]byte, error), name string) (string, error) {
	if name == "" || strings.ContainsAny(name, "/ \t\n") || strings.Contains(name, "..") {
		return "", fmt.Errorf("invalid sysctl name %q", name)
	}
	data, err := readFile("/proc/sys/" + strings.ReplaceAll(name, ".", "/"))
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(data)), nil
}

func (c *Collector) collectInterfaces(f *Facts, warn func(string, ...any)) {
	ifaces, err := c.Interfaces()
	if err != nil {
		warn("interfaces: %v", err)
		return
	}
	for _, ni := range ifaces {
		f.Interfaces = append(f.Interfaces, Interface{
			Name:  ni.Name,
			Up:    ni.Up,
			Addrs: ni.Addrs,
			Class: Classify(ni.Name, ni.Loopback, ni.Addrs),
		})
	}
	sort.Slice(f.Interfaces, func(i, j int) bool { return f.Interfaces[i].Name < f.Interfaces[j].Name })
}

func (c *Collector) collectAppArmor(f *Facts) {
	data, err := c.ReadFile("/sys/module/apparmor/parameters/enabled")
	if err != nil {
		f.AppArmor = AppArmorUnavailable
		return
	}
	if strings.TrimSpace(string(data)) == "Y" {
		f.AppArmor = AppArmorEnabled
	} else {
		f.AppArmor = AppArmorDisabled
	}
}

// Account returns the account record for name, or a non-existent record.
func (f *Facts) Account(name string) Account {
	if a, ok := f.Accounts[name]; ok {
		return a
	}
	return Account{Name: name}
}

// Interface returns the interface with the given name.
// collectSSHSession reads SSH_CONNECTION ("client port server port").
func (c *Collector) collectSSHSession(f *Facts) {
	if c.Getenv == nil {
		return
	}
	fields := strings.Fields(c.Getenv("SSH_CONNECTION"))
	if len(fields) != 4 {
		return
	}
	client, server := net.ParseIP(fields[0]), net.ParseIP(fields[2])
	if client == nil || server == nil {
		return
	}
	f.SSHSession = &SSHSession{ClientIP: client, ServerIP: server}
}

func (f *Facts) Interface(name string) (Interface, bool) {
	for _, i := range f.Interfaces {
		if i.Name == name {
			return i, true
		}
	}
	return Interface{}, false
}

// SelectableInterfaces returns interfaces that may be offered as the private
// network, VPN candidates first.
func (f *Facts) SelectableInterfaces() []Interface {
	var vpn, lan []Interface
	for _, i := range f.Interfaces {
		switch i.Class {
		case ClassVPN:
			vpn = append(vpn, i)
		case ClassLAN:
			lan = append(lan, i)
		}
	}
	return append(vpn, lan...)
}

// SliceHasControllers reports whether the runtime slice for uid, or the
// default delegation when the slice does not exist yet, includes every
// controller in want.
func (f *Facts) SliceHasControllers(uid int, want ...string) (bool, []string) {
	have := f.Cgroup.SliceControllers[uid]
	if len(have) == 0 {
		have = f.Cgroup.DefaultDelegated
	}
	set := map[string]bool{}
	for _, h := range have {
		set[h] = true
	}
	var missing []string
	for _, w := range want {
		if !set[w] {
			missing = append(missing, w)
		}
	}
	return len(missing) == 0, missing
}
