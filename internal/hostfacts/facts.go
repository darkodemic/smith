// Package hostfacts inspects the host without privileges. Setup and doctor
// both consume its Facts; nothing here changes the host. Every external
// probe runs with argv and a timeout, and an absent tool or unreadable file
// is recorded as unknown rather than failing the whole collection.
package hostfacts

import (
	"net"
	"strings"
	"time"
)

// Family groups distributions by package manager, path conventions and,
// since ADR-0017 D10, by where the Docker engine comes from. Fedora and the
// RHEL family share package names but not the Docker source (Fedora ships
// moby-engine, RHEL and its rebuilds take docker-ce from Docker's
// repository), so they are two families.
type Family string

// Known distribution families.
const (
	FamilyArch   Family = "arch"
	FamilyDebian Family = "debian"
	// FamilyFedora is Fedora proper and its derivatives (Nobara).
	FamilyFedora Family = "fedora"
	// FamilyRHEL is RHEL, CentOS Stream, Rocky and AlmaLinux. Until ADR-0017
	// these were part of FamilyFedora; the family string is recorded in the
	// setup-state, and a state written as "fedora" on such a host resolves
	// to the same paths, so no migration is needed.
	FamilyRHEL Family = "rhel"
	// FamilySUSE is openSUSE Tumbleweed, Leap and SLES. SLES is detected but
	// not supported (ADR-0017 D7); see UnsupportedReason.
	FamilySUSE    Family = "suse"
	FamilyUnknown Family = "unknown"
)

// OSRelease is the parsed /etc/os-release.
type OSRelease struct {
	ID         string
	IDLike     []string
	VersionID  string
	PrettyName string
}

// Account describes one host account. Exists is false when the lookup
// failed, in which case the other fields are zero.
type Account struct {
	Name   string
	Exists bool
	UID    int
	GID    int
	Home   string
	Shell  string
	// Comment is the GECOS field. Setup stamps every account it creates with
	// SetupCommentPrefix, which is how an account is recognised as Smith's
	// own when no setup-state survived (an interrupted apply).
	Comment string
}

// SetupCommentPrefix is the GECOS prefix `smith install` gives the accounts it
// creates ("Smith runtime", ...).
const SetupCommentPrefix = "Smith "

// CreatedBySetup reports whether the account carries the setup GECOS stamp.
func (a Account) CreatedBySetup() bool {
	return a.Exists && strings.HasPrefix(a.Comment, SetupCommentPrefix)
}

// SubIDRange is one line of /etc/subuid or /etc/subgid.
type SubIDRange struct {
	Owner string
	Start int
	Count int
}

// End returns the last ID in the range.
func (r SubIDRange) End() int { return r.Start + r.Count - 1 }

// Tool is an executable that setup or doctor cares about.
type Tool struct {
	Name    string
	Present bool
	Path    string
	Version string
}

// TriState is used where a fact can be genuinely unknown.
type TriState string

// TriState values.
const (
	Yes     TriState = "yes"
	No      TriState = "no"
	Unknown TriState = "unknown"
)

// Cgroup describes the cgroup hierarchy.
type Cgroup struct {
	V2 bool
	// DefaultDelegated lists the controllers user@.service delegates to
	// every user slice, taken from its Delegate= setting.
	DefaultDelegated []string
	// SliceControllers maps a UID to the controllers visible on its slice,
	// for slices that currently exist.
	SliceControllers map[int][]string
}

// SSHD describes the host OpenSSH server.
type SSHD struct {
	// ServiceName is the unit that exists on this host: sshd.service on
	// Arch, Fedora, the RHEL family and openSUSE, ssh.service on Debian and
	// Ubuntu.
	ServiceName string
	Active      TriState
	Enabled     TriState
	// ConfigIncludesDropIns is true when sshd_config carries an Include of
	// the sshd_config.d directory.
	ConfigIncludesDropIns TriState
	// DropInPath is where Smith writes its drop-in.
	DropInPath string
	// SocketUnit names the ssh.socket or sshd.socket unit when the host
	// starts sshd on demand (Ubuntu 22.10 and later do), and
	// SocketActivated is then true. Such a host has sshd in use although
	// the service unit reads inactive until the first connection, so Active
	// is Yes for it: setup must not treat it as a host without sshd and
	// restrict logins to the Smith accounts.
	SocketUnit      string
	SocketActivated bool
	// SmithDropIn is the content of the Smith drop-in when present and
	// readable; SmithDropInPresent tells the two cases apart.
	SmithDropInPresent  bool
	SmithDropInReadable bool
	SmithDropIn         string
	// OtherDropIns lists drop-in files that neither Smith nor the
	// distribution shipped; they indicate operator customization.
	OtherDropIns []string
	// SmithFenced is true when sshd_config carries a block between
	// SmithFenceBegin and SmithFenceEnd, that is, an edit made by setup that
	// uninstall may remove.
	SmithFenced bool
	Port        int
	// ConfigContent is sshd_config when it was readable; setup needs it to
	// prepend an Include directive on hosts that lack one. ConfigPath is
	// the file it came from: /etc/ssh/sshd_config, or the vendor copy
	// /usr/etc/ssh/sshd_config that openSUSE ships when the administrator
	// has not created one under /etc.
	ConfigContent string
	ConfigPath    string
}

// InterfaceClass is the coarse role of an interface for setup decisions.
type InterfaceClass string

// Interface classes. Container interfaces and public interfaces are never
// proposed as the private network.
const (
	ClassLoopback  InterfaceClass = "loopback"
	ClassVPN       InterfaceClass = "vpn"
	ClassLAN       InterfaceClass = "lan"
	ClassPublic    InterfaceClass = "public"
	ClassContainer InterfaceClass = "container"
	ClassUnknown   InterfaceClass = "unknown"
)

// Interface is a network interface with its addresses and class.
type Interface struct {
	Name  string
	Up    bool
	Addrs []*net.IPNet
	Class InterfaceClass
}

// SSHSession is the current SSH connection as sshd describes it in
// SSH_CONNECTION: the client address and the server address it reached.
type SSHSession struct {
	ClientIP net.IP
	ServerIP net.IP
}

// DiskUsage is the free and total space of a filesystem.
type DiskUsage struct {
	Path  string
	Free  uint64
	Total uint64
}

// AppArmorState reports the LSM module state.
type AppArmorState string

// AppArmor states.
const (
	AppArmorEnabled     AppArmorState = "enabled"
	AppArmorDisabled    AppArmorState = "disabled"
	AppArmorUnavailable AppArmorState = "unavailable"
)

// Facts is the complete host inspection result.
type Facts struct {
	CollectedAt    time.Time
	OS             OSRelease
	Family         Family
	Kernel         string
	Arch           string
	SystemdVersion string
	MachineID      string
	Cgroup         Cgroup
	CurrentUser    Account
	Accounts       map[string]Account
	UsedUIDs       []int
	UsedGIDs       []int
	Groups         map[string]int
	// GroupMembers lists the explicit members of every group in
	// /etc/group (the fourth field), by group name. A primary group is not
	// listed here. Setup and doctor read it for the kvm membership of the
	// runtime account (ADR-0037 D1).
	GroupMembers map[string][]string
	SubUID       []SubIDRange
	SubGID       []SubIDRange
	Linger       map[string]TriState
	// UserManager says whether user@<uid>.service is active for an
	// account. smithd needs the runtime account's user manager to run
	// each relay as a transient unit (ADR-0008); without it relays fall
	// back to detached processes inside the daemon's own unit.
	UserManager map[string]TriState
	SSHD        SSHD
	// SSHSession is the SSH connection the collecting process runs in, from
	// SSH_CONNECTION, or nil at a console. The planner uses it to warn when
	// the interface chosen for remote access is not the one the operator
	// is connected through right now.
	SSHSession *SSHSession
	Tools      map[string]Tool
	Interfaces []Interface
	AppArmor   AppArmorState
	// LoginDefs carries SYS_UID_MIN and friends for UID allocation.
	LoginDefs map[string]int
	// Warnings lists probes that returned unknown, for diagnostics.
	Warnings []string
}

// Tool names collected by default.
var DefaultTools = []string{
	"docker", "dockerd", "rootlesskit", "slirp4netns", "pasta", "fuse-overlayfs",
	"newuidmap", "newgidmap", "nft", "sshd", "herdr", "machinectl", "loginctl", "systemctl",
	// The VM backend's programs (ADR-0037 D1); virtiofsd is not on PATH and
	// is looked up by its configured path instead.
	"qemu-system-x86_64", "qemu-img", "mkisofs", "genisoimage", "xorrisofs",
}

// SmithAccounts are the host accounts setup creates.
var SmithAccounts = []string{"smith-runtime", "smith-gateway", "smith-operator", "smith-access", "smith-egress"}

// Fence markers around every edit setup makes to a file it does not own
// (today only /etc/ssh/sshd_config). Uninstall removes exactly the lines
// between them, and the markers themselves, and nothing else in the file.
const (
	SmithFenceBegin = "# BEGIN smith"
	SmithFenceEnd   = "# END smith"
)
