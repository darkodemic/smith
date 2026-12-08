package setup

import (
	"context"
	"net"
	"os"
	"os/user"
	"path/filepath"
	"strings"
	"testing"

	"github.com/darkodemic/smith/internal/config"
	"github.com/darkodemic/smith/internal/hostfacts"
	"github.com/darkodemic/smith/internal/network/egress"
	"github.com/darkodemic/smith/internal/ops"
)

// The findings of the October 2026 review (docs/plans-and-decisions/
// 2026-10-22-code-review.md, D1 to D6, D8, D16): root must never act by
// path below a directory the runtime account owns, the setup-state must
// not be trusted from such a directory, and the sshd restriction must not
// cut the operator's own session.

func TestSSHRestrictionAdmitsEstablishedFlowsFirst(t *testing.T) {
	rs := renderSSHRestriction("wg0", 22)
	est := strings.Index(rs, "ct state established,related accept")
	drop := strings.Index(rs, "tcp dport 22 counter drop")
	if est < 0 || drop < 0 || est > drop {
		t.Fatalf("established flows must be accepted before the drop:\n%s", rs)
	}
}

func TestPlanWarnsWhenTheSessionIsNotOnTheChosenInterface(t *testing.T) {
	f := refHostFacts(t)
	// The session came in over an address no interface of the host has
	// (a VPN that is not in the fixture), while eno2 is the chosen one.
	f.SSHSession = &hostfacts.SSHSession{ClientIP: parseIP(t, "10.8.0.50"), ServerIP: parseIP(t, "10.8.0.1")}
	p := buildPlan(t, f, remoteAnswers())
	notes := strings.Join(p.Notes, "\n")
	if !strings.Contains(notes, "10.8.0.1") || !strings.Contains(notes, "this session stays up") {
		t.Fatalf("the plan must warn about the session's interface: %v", p.Notes)
	}
	// A session on the chosen interface (eno2 has 192.168.1.10) needs none.
	f.SSHSession = &hostfacts.SSHSession{ClientIP: parseIP(t, "192.168.1.50"), ServerIP: parseIP(t, "192.168.1.10")}
	p = buildPlan(t, f, remoteAnswers())
	if strings.Contains(strings.Join(p.Notes, "\n"), "this session stays up") {
		t.Fatalf("a session on the chosen interface needs no warning: %v", p.Notes)
	}
}

func TestSocketActivatedSSHDCountsAsConfigured(t *testing.T) {
	f := refHostFacts(t)
	f.SSHD.Active, f.SSHD.SocketActivated, f.SSHD.SocketUnit, f.SSHD.ServiceName = hostfacts.Yes, true, "ssh.socket", "ssh.service"
	p := buildPlan(t, f, remoteAnswers())
	ssh := findStep(t, p, "sshd")
	for _, fc := range ssh.Files {
		if strings.HasSuffix(fc.Path, "10-smith.conf") && strings.Contains(fc.Content, "AllowUsers") {
			t.Fatalf("a socket-activated sshd is in use; the drop-in must not restrict logins globally:\n%s", fc.Content)
		}
	}
	cmds := commandsText(ssh)
	if !strings.Contains(cmds, "systemctl reload-or-try-restart ssh.service") || strings.Contains(cmds, "enable --now") {
		t.Fatalf("socket-activated sshd is reloaded if running and never enabled as a service:\n%s", cmds)
	}
	if !strings.Contains(ssh.Description, "socket-activated") {
		t.Fatalf("the step must say why: %s", ssh.Description)
	}
}

func TestDownloadsAlreadyInstalledAreNotFetchedAgain(t *testing.T) {
	p := buildPlan(t, refHostFacts(t), remoteAnswers())
	var step *Step
	for i := range p.Steps {
		if len(p.Steps[i].Downloads) > 0 {
			step = &p.Steps[i]
		}
	}
	if step == nil {
		t.Skip("no downloads in this plan")
	}
	d := step.Downloads[0]
	d.Installed = map[string]string{}
	for _, target := range downloadTargets(d) {
		d.Installed[target] = "cafe"
	}
	a := &Applier{HashFile: func(string) (string, error) { return "cafe", nil }}
	if !a.downloadPresent(d) {
		t.Fatal("files present with the recorded checksum must skip the download")
	}
	a.HashFile = func(string) (string, error) { return "0000", nil }
	if a.downloadPresent(d) {
		t.Fatal("a changed file must be downloaded again")
	}
	if a.downloadPresent(Download{Dest: d.Dest}) {
		t.Fatal("without a recorded checksum the download must run")
	}
	// A re-plan on an installed host carries the previous checksums.
	prev := &State{Version: 1, Installed: &Manifest{}}
	for _, target := range downloadTargets(step.Downloads[0]) {
		prev.Installed.Downloads = append(prev.Installed.Downloads, ManifestFile{Path: target, SHA256: "beef"})
	}
	again, err := Build(Inputs{Config: config.Default(), Lock: testLock(t), Facts: refHostFacts(t), Answers: remoteAnswers(), Previous: prev, Operator: "alice", DistDir: "/opt/dist", DistFiles: allBinaries, Completions: testCompletions})
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, s := range again.Steps {
		for _, dl := range s.Downloads {
			for _, sum := range dl.Installed {
				found = found || sum == "beef"
			}
		}
	}
	if !found {
		t.Fatal("the plan must carry the previously recorded download checksums")
	}
}

func TestInstallDirPrimitiveParsesItsArguments(t *testing.T) {
	var got []string
	a := &Applier{InstallDir: func(path string, mode uint32, owner, group string) error {
		got = append(got, path, strings.ToUpper(strings.TrimLeft(strings.ToLower(octal(mode)), "0")), owner, group)
		return nil
	}}
	var out strings.Builder
	if err := a.primitive(context.Background(), []string{PrimInstallDir, "/var/lib/smith", "0751", "smith-runtime", "smith-control"}, &out); err != nil {
		t.Fatal(err)
	}
	if strings.Join(got, " ") != "/var/lib/smith 751 smith-runtime smith-control" {
		t.Fatalf("arguments reached the installer wrong: %v", got)
	}
	if err := a.primitive(context.Background(), []string{PrimInstallDir, "/x", "0x1", "a", "b"}, &out); err == nil {
		t.Fatal("a non-octal mode must be refused")
	}
}

func octal(mode uint32) string {
	const digits = "01234567"
	if mode == 0 {
		return "0"
	}
	var b []byte
	for mode > 0 {
		b = append([]byte{digits[mode&7]}, b...)
		mode >>= 3
	}
	return string(b)
}

func TestWriteFileChangeRefusesALinkPlantedBelowAnAccountDirectory(t *testing.T) {
	// The real writer, on a temp tree: a link in a directory the test user
	// owns (not root) is the planted-link case.
	root := t.TempDir()
	elsewhere := t.TempDir()
	home := filepath.Join(root, "smith-runtime")
	if err := os.MkdirAll(filepath.Join(home, ".config", "systemd", "user"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(elsewhere, filepath.Join(home, ".config", "systemd", "user", "docker.service.d")); err != nil {
		t.Fatal(err)
	}
	me, err := user.Current()
	if err != nil {
		t.Skip(err)
	}
	grp, err := user.LookupGroupId(me.Gid)
	if err != nil {
		t.Skip(err)
	}
	fc := FileChange{Path: filepath.Join(home, ".config", "systemd", "user", "docker.service.d", "10-smith-proxy.conf"), Mode: 0o644, Owner: me.Username, Group: grp.Name, Content: "x"}
	if err := writeFileChange(fc); err == nil {
		t.Fatal("writing through a planted link must fail")
	}
	if entries, _ := os.ReadDir(elsewhere); len(entries) != 0 {
		t.Fatalf("the link target received the file: %v", entries)
	}
	// Without the link the same write succeeds and creates the parents.
	if err := os.Remove(filepath.Join(home, ".config", "systemd", "user", "docker.service.d")); err != nil {
		t.Fatal(err)
	}
	if err := writeFileChange(fc); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(fc.Path); string(got) != "x" {
		t.Fatalf("content = %q", got)
	}
}

func TestLoadStateRefusesWhatAnotherAccountCouldHaveWritten(t *testing.T) {
	dir := t.TempDir()
	good := filepath.Join(dir, "setup-state.json")
	st := &State{Version: 1, HostID: "h"}
	if err := st.Save(good); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadState(good); err != nil {
		t.Fatalf("a sound state loads: %v", err)
	}
	link := filepath.Join(dir, "link.json")
	if err := os.Symlink(good, link); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadState(link); ops.CategoryOf(err) != ops.CategoryPrecondition || !strings.Contains(err.Error(), "symbolic link") {
		t.Fatalf("a link must be refused: %v", err)
	}
	loose := filepath.Join(dir, "loose.json")
	if err := st.Save(loose); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(loose, 0o666); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadState(loose); ops.CategoryOf(err) != ops.CategoryPrecondition || !strings.Contains(err.Error(), "writable by group or others") {
		t.Fatalf("a group- or world-writable state must be refused: %v", err)
	}
	if _, err := LoadState(filepath.Join(dir, "none.json")); ops.CategoryOf(err) != ops.CategoryNotFound {
		t.Fatalf("missing = %v", err)
	}
}

func TestUninstallRefusesAManifestWithForeignPathsOrNames(t *testing.T) {
	p := buildPlan(t, refHostFacts(t), remoteAnswers())
	base := func() *State {
		st := p.State
		cp := *st.Installed
		cp.Accounts, cp.Groups = map[string]string{}, map[string]string{}
		for k, v := range st.Installed.Accounts {
			cp.Accounts[k] = v
		}
		for k, v := range st.Installed.Groups {
			cp.Groups[k] = v
		}
		cp.Files = append([]ManifestFile(nil), st.Installed.Files...)
		cp.Binaries = append([]ManifestFile(nil), st.Installed.Binaries...)
		cp.Downloads = append([]ManifestFile(nil), st.Installed.Downloads...)
		cp.Units = append([]string(nil), st.Installed.Units...)
		cp.SharedFileEdits = append([]string(nil), st.Installed.SharedFileEdits...)
		st.Installed = &cp
		return &st
	}
	cases := map[string]func(m *Manifest){
		"relative path": func(m *Manifest) { m.Files = append(m.Files, ManifestFile{Path: "etc/passwd"}) },
		"foreign file": func(m *Manifest) {
			m.Files = append(m.Files, ManifestFile{Path: "/etc/sudoers.d/operator", SHA256: "x"})
		},
		"foreign binary":   func(m *Manifest) { m.Binaries = append(m.Binaries, ManifestFile{Path: "/usr/bin/sudo"}) },
		"foreign download": func(m *Manifest) { m.Downloads = append(m.Downloads, ManifestFile{Path: "/boot/vmlinuz-linux"}) },
		"foreign account":  func(m *Manifest) { m.Accounts["alice"] = "created" },
		"foreign group":    func(m *Manifest) { m.Groups["wheel"] = "created" },
		"foreign unit":     func(m *Manifest) { m.Units = append(m.Units, "sshd.service") },
		"operator home":    func(m *Manifest) { m.OperatorRelayHome = "/home/alice" },
		"state dir":        func(m *Manifest) { m.StateDir = "/srv" },
		"runtime home":     func(m *Manifest) { m.RuntimeHome = "/home" },
		"config dir":       func(m *Manifest) { m.ConfigDir = "/etc" },
		"shared edit":      func(m *Manifest) { m.SharedFileEdits = append(m.SharedFileEdits, "/etc/passwd") },
		"sshd drop-in":     func(m *Manifest) { m.SSHDDropIn = "/etc/ssh/sshd_config" },
	}
	for name, mutate := range cases {
		st := base()
		mutate(st.Installed)
		un, err := BuildUninstall(UninstallInputs{Config: config.Default(), Facts: installedFacts(t, p), State: st})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if len(un.Blockers) == 0 || !strings.Contains(strings.Join(un.Blockers, "\n"), "not one setup could have written") {
			t.Fatalf("%s: a tampered manifest must block the uninstall: %v", name, un.Blockers)
		}
		for _, s := range un.Steps {
			if strings.Contains(commandsText(s), "rm -rf") || strings.Contains(commandsText(s), "userdel") {
				t.Fatalf("%s: a blocked uninstall must plan no removal:\n%s", name, commandsText(s))
			}
		}
	}
	// The genuine manifest passes.
	un, err := BuildUninstall(UninstallInputs{Config: config.Default(), Facts: installedFacts(t, p), State: base()})
	if err != nil {
		t.Fatal(err)
	}
	for _, b := range un.Blockers {
		if strings.Contains(b, "not one setup could have written") {
			t.Fatalf("the manifest setup wrote must validate: %v", un.Blockers)
		}
	}
}

func TestPurgeRemovesTheAuditLogDirectory(t *testing.T) {
	p := buildPlan(t, refHostFacts(t), remoteAnswers())
	un, err := BuildUninstall(UninstallInputs{Config: config.Default(), Facts: installedFacts(t, p), State: &p.State, Answers: UninstallAnswers{PurgeData: true}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(commandsText(findStep(t, un, "purge")), "rm -rf -- /var/log/smith") {
		t.Fatalf("purge must remove the egress audit log directory:\n%s", commandsText(findStep(t, un, "purge")))
	}
}

func TestUnitsFailClosedWithoutTheEgressTable(t *testing.T) {
	for _, unit := range []string{"smithd.service", "smith-egress.service"} {
		text, err := StaticUnit(unit)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(text, "Requires=smith-nft.service") || !strings.Contains(text, "smith-nft.service") {
			t.Fatalf("%s must require the table unit:\n%s", unit, text)
		}
	}
	nftUnit, err := StaticUnit("smith-nft.service")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(nftUnit, "PartOf=nftables.service") {
		t.Fatalf("smith-nft.service must follow a restart of the distribution's nftables unit:\n%s", nftUnit)
	}
}

func parseIP(t *testing.T, s string) net.IP {
	t.Helper()
	ip := net.ParseIP(s)
	if ip == nil {
		t.Fatalf("bad ip %q", s)
	}
	return ip
}

// The egress proxy re-reads the host's addresses with net.Interfaces, which
// opens a netlink socket; a unit that forbids AF_NETLINK leaves the proxy
// with only its fixed deny ranges, silently (found on the reference host 2026-10-24).
func TestEgressUnitAllowsNetlinkForTheHostNetworkRead(t *testing.T) {
	text, err := StaticUnit("smith-egress.service")
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(text, "\n") {
		if !strings.HasPrefix(line, "RestrictAddressFamilies=") {
			continue
		}
		if !strings.Contains(line, "AF_NETLINK") {
			t.Fatalf("smith-egress.service must allow AF_NETLINK for net.Interfaces: %s", line)
		}
		return
	}
	t.Fatalf("smith-egress.service carries no RestrictAddressFamilies line:\n%s", text)
}

// TestAuditLogIsReadableByTheControlGroup covers what `smith egress log`
// needs from the host (ADR-0006, amendment of 23 November 2026): the plan
// makes the log directory as the proxy account with the control group and
// the setgid bit, and the proxy's unit neither takes the directory back
// (LogsDirectory= would chown it to the proxy's own group at every start)
// nor masks the group's read bit. The unit and the daemon must also agree
// on where the log is.
func TestAuditLogIsReadableByTheControlGroup(t *testing.T) {
	p := buildPlan(t, refHostFacts(t), remoteAnswers())
	want := "@install-dir " + AuditLogDir + " 2750 smith-egress smith-control"
	if dirs := commandsText(findStep(t, p, "directories")); !strings.Contains(dirs, want) {
		t.Fatalf("the directories step must make the audit log directory (%s):\n%s", want, dirs)
	}
	text, err := StaticUnit("smith-egress.service")
	if err != nil {
		t.Fatal(err)
	}
	var settings []string
	for _, line := range strings.Split(text, "\n") {
		if !strings.HasPrefix(line, "#") {
			settings = append(settings, line)
		}
	}
	unit := strings.Join(settings, "\n")
	for _, must := range []string{"UMask=0027", "ReadWritePaths=-" + AuditLogDir, "-audit " + egress.DefaultAuditPath} {
		if !strings.Contains(unit, must) {
			t.Fatalf("smith-egress.service lacks %q:\n%s", must, unit)
		}
	}
	if strings.Contains(unit, "LogsDirectory") {
		t.Fatalf("smith-egress.service must leave the log directory to the plan:\n%s", unit)
	}
}
