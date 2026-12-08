package setup

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/darkodemic/smith/internal/config"
	"github.com/darkodemic/smith/internal/hostfacts"
	"github.com/darkodemic/smith/internal/imagelock"
	"github.com/darkodemic/smith/internal/ops"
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

// refHostFacts mirrors the reference workstation before setup.
func refHostFacts(t *testing.T) *hostfacts.Facts {
	t.Helper()
	f := &hostfacts.Facts{
		OS:             hostfacts.OSRelease{ID: "arch"},
		Family:         hostfacts.FamilyArch,
		Kernel:         "7.2.2-arch1-1",
		SystemdVersion: "261",
		MachineID:      "0123456789abcdef0123456789abcdef",
		Cgroup:         hostfacts.Cgroup{V2: true, DefaultDelegated: []string{"pids", "memory", "cpu"}, SliceControllers: map[int][]string{1000: {"cpu", "memory", "pids"}}},
		CurrentUser:    hostfacts.Account{Name: "alice", Exists: true, UID: 1000, GID: 1000, Home: "/home/alice"},
		Accounts:       map[string]hostfacts.Account{"alice": {Name: "alice", Exists: true, UID: 1000, GID: 1000, Home: "/home/alice"}},
		UsedUIDs:       []int{0, 1000, 998, 999},
		UsedGIDs:       []int{0, 963, 998, 999},
		Groups:         map[string]int{"root": 0, "docker": 963, "wheel": 998},
		SubUID:         []hostfacts.SubIDRange{{Owner: "alice", Start: 100000, Count: 65536}},
		SubGID:         []hostfacts.SubIDRange{{Owner: "alice", Start: 100000, Count: 65536}},
		Linger:         map[string]hostfacts.TriState{"alice": hostfacts.No},
		SSHD: hostfacts.SSHD{ServiceName: "sshd.service", Active: hostfacts.No, Enabled: hostfacts.No, ConfigIncludesDropIns: hostfacts.Yes,
			DropInPath: "/etc/ssh/sshd_config.d/10-smith.conf", Port: 22, ConfigContent: "Include /etc/ssh/sshd_config.d/*.conf\n"},
		Tools: map[string]hostfacts.Tool{
			"docker": {Name: "docker", Present: true, Version: "29.7.2"}, "nft": {Name: "nft", Present: true, Version: "1.1.7"},
			"herdr": {Name: "herdr", Present: true, Version: "0.8.2"},
		},
		Interfaces: []hostfacts.Interface{
			{Name: "docker0", Class: hostfacts.ClassContainer, Addrs: []*net.IPNet{cidr(t, "172.17.0.1/16")}},
			{Name: "eno1", Class: hostfacts.ClassUnknown},
			{Name: "eno2", Up: true, Class: hostfacts.ClassLAN, Addrs: []*net.IPNet{cidr(t, "192.168.1.10/24")}},
			{Name: "lo", Up: true, Class: hostfacts.ClassLoopback, Addrs: []*net.IPNet{cidr(t, "127.0.0.1/8")}},
		},
		AppArmor:  hostfacts.AppArmorDisabled,
		LoginDefs: map[string]int{"SYS_UID_MIN": 500, "SYS_UID_MAX": 999},
	}
	for _, n := range hostfacts.SmithAccounts {
		f.Accounts[n] = hostfacts.Account{Name: n}
	}
	return f
}

func testLock(t *testing.T) *imagelock.Lock {
	t.Helper()
	lock, err := imagelock.Parse([]byte(`schema_version: 1
image:
  name: smith-runtime
  tag: t
  base: {image: ubuntu:26.04, digest: sha256:abc}
components:
  herdr:
    version: "0.8.2"
    protocol: 20
host_components:
  docker-rootless-extras:
    version: 29.7.2
    url: https://download.docker.com/linux/static/stable/x86_64/docker-rootless-extras-29.7.2.tgz
    sha256: 15a5cb81f2c5cf15ea21427f2e8241eac0deb2221175f993b5e76926e705ec6a
`))
	if err != nil {
		t.Fatal(err)
	}
	return lock
}

var allBinaries = []string{"smith", "smithd", "smith-authorized-keys", "smith-control-stdio", "smith-egress", "smith-ingress"}

func remoteAnswers() Answers {
	return Answers{RemoteAccess: true, Interface: "eno2", GatewayHost: "devbox.local", Adapters: []string{"claude", "codex"}}
}

func buildPlan(t *testing.T, f *hostfacts.Facts, a Answers) *Plan {
	t.Helper()
	p, err := Build(Inputs{Config: config.Default(), Lock: testLock(t), Facts: f, Answers: a, Operator: "alice", DistDir: "/opt/dist", DistFiles: allBinaries, Completions: testCompletions})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	return p
}

func stepIDs(p *Plan) []string {
	var ids []string
	for _, s := range p.Steps {
		ids = append(ids, s.ID)
	}
	return ids
}

func findStep(t *testing.T, p *Plan, id string) Step {
	t.Helper()
	for _, s := range p.Steps {
		if s.ID == id {
			return s
		}
	}
	t.Fatalf("step %s missing in %v", id, stepIDs(p))
	return Step{}
}

func TestDependenciesPerFamily(t *testing.T) {
	arch, err := Dependencies(hostfacts.FamilyArch, testLock(t))
	if err != nil || arch.Manager != "pacman" || len(arch.Downloads) != 1 || arch.Downloads[0].SHA256 == "" {
		t.Fatalf("arch = %+v err=%v", arch, err)
	}
	if _, err := Dependencies(hostfacts.FamilyArch, nil); ops.CategoryOf(err) != ops.CategoryPrecondition {
		t.Fatalf("arch without lock must be precondition_failed, got %v", err)
	}
	// The four package-only families (ADR-0017 D10): package manager,
	// install argv, the seven prerequisites by their name in that
	// distribution, and the Docker packages from the family's source.
	cases := []struct {
		family  hostfacts.Family
		manager string
		argv    string
		want    []string
		absent  []string
		note    string
	}{
		{hostfacts.FamilyDebian, "apt", "apt-get install -y",
			[]string{"uidmap", "dbus-user-session", "slirp4netns", "passt", "fuse-overlayfs", "openssh-server", "nftables", "docker-ce", "docker-ce-cli", "containerd.io", "docker-ce-rootless-extras"},
			[]string{"rootlesskit", "dbus-user-sandbox", "docker.io"}, "download.docker.com"},
		{hostfacts.FamilyFedora, "dnf", "dnf install -y",
			[]string{"shadow-utils", "slirp4netns", "passt", "fuse-overlayfs", "openssh-server", "nftables", "moby-engine", "moby-engine-rootless-extras"},
			[]string{"docker-ce", "containerd.io", "rootlesskit"}, "official Fedora repositories"},
		{hostfacts.FamilySUSE, "zypper", "zypper --non-interactive install",
			[]string{"shadow", "slirp4netns", "passt", "fuse-overlayfs", "openssh-server", "nftables", "docker", "docker-rootless-extras"},
			[]string{"docker-ce", "shadow-utils", "rootlesskit"}, "official openSUSE OSS repository"},
		{hostfacts.FamilyRHEL, "dnf", "dnf install -y",
			[]string{"shadow-utils", "slirp4netns", "passt", "fuse-overlayfs", "openssh-server", "nftables", "docker-ce", "docker-ce-cli", "containerd.io", "docker-ce-rootless-extras"},
			[]string{"moby-engine", "rootlesskit"}, "rhel or centos"},
	}
	for _, c := range cases {
		set, err := Dependencies(c.family, nil)
		if err != nil || set.Manager != c.manager || len(set.Downloads) != 0 {
			t.Fatalf("%s = %+v err=%v", c.family, set, err)
		}
		if got := strings.Join(set.Packages, " "); got != strings.Join(c.want, " ") {
			t.Errorf("%s packages = %q, want %q", c.family, got, strings.Join(c.want, " "))
		}
		last := strings.Join(set.Install[len(set.Install)-1], " ")
		if !strings.HasPrefix(last, c.argv+" "+c.want[0]) || !strings.HasSuffix(last, c.want[len(c.want)-1]) {
			t.Errorf("%s install = %q", c.family, last)
		}
		joined := strings.Join(set.Packages, " ") + " "
		for _, a := range c.absent {
			if strings.Contains(joined, a+" ") {
				t.Errorf("%s must not install %s", c.family, a)
			}
		}
		if notes := strings.Join(set.Notes, "\n"); !strings.Contains(notes, c.note) {
			t.Errorf("%s notes must name the Docker source (%q):\n%s", c.family, c.note, notes)
		}
		src, ok := DockerSourceFor(c.family)
		if !ok || !strings.Contains(joined, src.Packages[0]+" ") {
			t.Errorf("%s DockerSourceFor = %+v ok=%v", c.family, src, ok)
		}
	}
	// The RHEL family says what the review could not verify about it.
	rhel, _ := Dependencies(hostfacts.FamilyRHEL, nil)
	if notes := strings.Join(rhel.Notes, "\n"); !strings.Contains(notes, "not verified") || !strings.Contains(notes, "EPEL") {
		t.Fatalf("rhel notes = %s", notes)
	}
	if _, err := Dependencies(hostfacts.FamilyUnknown, nil); ops.CategoryOf(err) != ops.CategoryUnsupported {
		t.Fatalf("unknown family must be unsupported, got %v", err)
	}
	if _, ok := DockerSourceFor(hostfacts.FamilyUnknown); ok {
		t.Fatal("an unknown family has no Docker source")
	}
}

// TestHostDependenciesRefusesSLES: SLES is detected as the SUSE family (same
// paths and package manager) but is out of scope (ADR-0017 D7), so the plan
// must refuse it with the reason rather than hand it openSUSE's package set.
func TestHostDependenciesRefusesSLES(t *testing.T) {
	f := refHostFacts(t)
	f.Family, f.OS = hostfacts.FamilySUSE, hostfacts.OSRelease{ID: "sles", VersionID: "15.6"}
	_, err := HostDependencies(f, nil)
	if ops.CategoryOf(err) != ops.CategoryUnsupported || !strings.Contains(err.Error(), "s390x") || !strings.Contains(err.Error(), "sles") {
		t.Fatalf("SLES must be unsupported with the reason, got %v", err)
	}
	if _, err := Build(Inputs{Facts: f, Config: config.Default(), Answers: remoteAnswers(), Lock: testLock(t), Operator: "alice", DistDir: "/opt/dist", DistFiles: allBinaries}); ops.CategoryOf(err) != ops.CategoryUnsupported {
		t.Fatalf("Build on SLES = %v", err)
	}
	f.OS = hostfacts.OSRelease{ID: "opensuse-leap", IDLike: []string{"suse", "opensuse"}, VersionID: "16.0"}
	set, err := HostDependencies(f, nil)
	if err != nil || set.Manager != "zypper" {
		t.Fatalf("openSUSE Leap = %+v err=%v", set, err)
	}
	if _, err := HostDependencies(nil, nil); ops.CategoryOf(err) != ops.CategoryInvalidInput {
		t.Fatalf("nil facts = %v", err)
	}
}

func TestAllocateIDsAvoidsUsedAndReusesExisting(t *testing.T) {
	f := refHostFacts(t)
	alloc, err := AllocateIDs(f, hostfacts.SmithAccounts, []string{"smith-control"})
	if err != nil {
		t.Fatal(err)
	}
	seen := map[int]bool{}
	for name, ids := range alloc.Accounts {
		if ids.UID != ids.GID || ids.UID < 500 || ids.UID > 997 || seen[ids.UID] {
			t.Fatalf("%s got %+v", name, ids)
		}
		seen[ids.UID] = true
	}
	if seen[alloc.Groups["smith-control"]] || alloc.Groups["smith-control"] == 963 {
		t.Fatalf("control group id collides: %+v", alloc)
	}
	if alloc.SubUID.Start != 165536 || alloc.SubUID.Count != SubIDCount {
		t.Fatalf("subuid = %+v", alloc.SubUID)
	}
	f.Accounts["smith-runtime"] = hostfacts.Account{Name: "smith-runtime", Exists: true, UID: 4242, GID: 4243}
	alloc, err = AllocateIDs(f, hostfacts.SmithAccounts, nil)
	if err != nil || alloc.Accounts["smith-runtime"].UID != 4242 || alloc.Accounts["smith-runtime"].GID != 4243 {
		t.Fatalf("existing account must keep ids: %+v err=%v", alloc.Accounts["smith-runtime"], err)
	}
	f.LoginDefs = map[string]int{"SYS_UID_MIN": 998, "SYS_UID_MAX": 999}
	if _, err := AllocateIDs(f, hostfacts.SmithAccounts, nil); ops.CategoryOf(err) != ops.CategoryPrecondition {
		t.Fatalf("exhausted range must fail, got %v", err)
	}
}

func TestAllocateSubRangeSkipsOverlaps(t *testing.T) {
	r := allocateSubRange([]hostfacts.SubIDRange{{Owner: "a", Start: 100000, Count: 65536}, {Owner: "b", Start: 165536, Count: 1000}})
	if r.Start != 166536 {
		t.Fatalf("range = %+v", r)
	}
	r = allocateSubRange(nil)
	if r.Start != 100000 {
		t.Fatalf("range = %+v", r)
	}
	r = allocateSubRange([]hostfacts.SubIDRange{{Owner: "far", Start: 500000, Count: 65536}})
	if r.Start != 100000 {
		t.Fatalf("gap before existing range should be used: %+v", r)
	}
}

func TestPlanWithRemoteAccessOnArch(t *testing.T) {
	p := buildPlan(t, refHostFacts(t), remoteAnswers())
	want := []string{"packages", "binaries", "completions", "accounts", "subids", "linger", "directories", "rootless-docker", "systemd-units", "nftables", "sshd", "services", "client", "state"}
	if strings.Join(stepIDs(p), ",") != strings.Join(want, ",") {
		t.Fatalf("steps = %v", stepIDs(p))
	}
	ssh := findStep(t, p, "sshd")
	dropin := ssh.Files[len(ssh.Files)-1].Content
	if !strings.Contains(dropin, "AllowUsers smith-gateway smith-operator") {
		t.Fatalf("inactive sshd without operator config must get AllowUsers:\n%s", dropin)
	}
	if !strings.Contains(dropin, "MaxSessions 0") || !strings.Contains(dropin, "ForceCommand /usr/local/libexec/smith-control-stdio") || strings.Contains(dropin, "AllowUsers alice") {
		t.Fatalf("drop-in content wrong:\n%s", dropin)
	}
	nft := findStep(t, p, "nftables").Files[0].Content
	if !strings.Contains(nft, `iifname "eno2" tcp dport 22 accept`) || !strings.Contains(nft, "smith_ssh") {
		t.Fatalf("ssh restriction missing:\n%s", nft)
	}
	acc := findStep(t, p, "accounts")
	joined := ""
	for _, c := range acc.Commands {
		joined += strings.Join(c, " ") + "\n"
	}
	if !strings.Contains(joined, "--password * ") || !strings.Contains(joined, "--shell /bin/sh smith-operator") || !strings.Contains(joined, "--shell /usr/bin/nologin smith-gateway") {
		t.Fatalf("account commands:\n%s", joined)
	}
	for _, s := range p.Steps {
		for _, c := range s.Commands {
			for _, arg := range c {
				if strings.ContainsAny(arg, "|;&") && !strings.HasPrefix(arg, "PATH=") {
					t.Fatalf("shell metacharacters in argv %v", c)
				}
			}
		}
		if s.ID != "herdr-client" && !s.RequiresRoot && s.ID != "state" && len(s.Commands)+len(s.Files) > 0 {
			t.Fatalf("step %s changes the host without root", s.ID)
		}
	}
	if len(p.Blockers) != 0 {
		t.Fatalf("blockers = %v (none expected once the ruleset renderer is wired)", p.Blockers)
	}
	if p.State.Interface == nil || p.State.Interface.Prefix != "192.168.1.10/24" || p.State.GatewayHost != "devbox.local" || !p.State.RemoteAccess {
		t.Fatalf("state = %+v", p.State)
	}
	if p.State.Components["docker-rootless-extras"].SHA256 == "" || p.State.Components["herdr"].Version != "0.8.2" {
		t.Fatalf("state components = %+v", p.State.Components)
	}
}

func TestPlanWithoutRemoteAccessHasNoSSHStep(t *testing.T) {
	p := buildPlan(t, refHostFacts(t), Answers{Adapters: []string{"claude"}})
	for _, id := range stepIDs(p) {
		if id == "sshd" {
			t.Fatal("sshd step must not exist without remote access")
		}
	}
	nft := findStep(t, p, "nftables").Files[0].Content
	if strings.Contains(nft, "smith_ssh") {
		t.Fatal("ssh restriction table must not exist without remote access")
	}
	found := false
	for _, n := range p.Notes {
		if strings.Contains(n, "remote access disabled") {
			found = true
		}
	}
	if !found || p.State.RemoteAccess || p.State.Interface != nil {
		t.Fatalf("notes=%v state=%+v", p.Notes, p.State)
	}
}

func TestPlanOnActiveSSHDOnlyAddsMatchBlocks(t *testing.T) {
	f := refHostFacts(t)
	f.SSHD.Active = hostfacts.Yes
	p := buildPlan(t, f, remoteAnswers())
	ssh := findStep(t, p, "sshd")
	dropin := ssh.Files[len(ssh.Files)-1].Content
	if strings.Contains(dropin, "AllowUsers") || !strings.Contains(dropin, "Match User smith-gateway") {
		t.Fatalf("active sshd must only get Match blocks:\n%s", dropin)
	}
	last := ssh.Commands[len(ssh.Commands)-1]
	if strings.Join(last, " ") != "systemctl reload sshd.service" {
		t.Fatalf("active sshd should be reloaded, got %v", last)
	}
	f2 := refHostFacts(t)
	f2.SSHD.OtherDropIns = []string{"50-mine.conf"}
	p2 := buildPlan(t, f2, remoteAnswers())
	if strings.Contains(findStep(t, p2, "sshd").Files[0].Content, "AllowUsers") {
		t.Fatal("operator drop-ins must suppress AllowUsers")
	}
}

func TestPlanPrependsIncludeWhenMissing(t *testing.T) {
	f := refHostFacts(t)
	f.SSHD.ConfigIncludesDropIns = hostfacts.No
	f.SSHD.ConfigContent = "Port 22\nMatch User foo\n    X11Forwarding no\n"
	p := buildPlan(t, f, remoteAnswers())
	ssh := findStep(t, p, "sshd")
	got := ssh.Files[0].Content
	// The Include is prepended inside fence markers so that uninstall can
	// remove exactly this block (ADR-0014); the original content follows
	// untouched.
	if ssh.Files[0].Path != "/etc/ssh/sshd_config" || !strings.HasPrefix(got, hostfacts.SmithFenceBegin) ||
		!strings.Contains(got, "\nInclude /etc/ssh/sshd_config.d/*.conf\n"+hostfacts.SmithFenceEnd+"\nPort 22\n") {
		t.Fatalf("sshd_config rewrite = %+v", ssh.Files[0])
	}
	stripped, ok := StripFenced(got)
	if !ok || stripped != f.SSHD.ConfigContent {
		t.Fatalf("stripping the fence must give back the original: ok=%v %q", ok, stripped)
	}
	if m := p.State.Installed; m == nil || len(m.SharedFileEdits) != 1 || m.SharedFileEdits[0] != "/etc/ssh/sshd_config" {
		t.Fatalf("the manifest must record the shared file edit: %+v", p.State.Installed)
	}
}

func TestPlanOnDebian(t *testing.T) {
	f := refHostFacts(t)
	f.Family = hostfacts.FamilyDebian
	f.SSHD.ServiceName = "ssh.service"
	p := buildPlan(t, f, remoteAnswers())
	pkg := findStep(t, p, "packages")
	if len(pkg.Downloads) != 0 || pkg.Commands[0][0] != "apt-get" {
		t.Fatalf("debian packages = %+v", pkg)
	}
	acc := findStep(t, p, "accounts")
	joined := ""
	for _, c := range acc.Commands {
		joined += strings.Join(c, " ") + "\n"
	}
	if !strings.Contains(joined, "/usr/sbin/nologin") {
		t.Fatalf("debian nologin path:\n%s", joined)
	}
	// The command index is not the point; that the setuptool runs from the
	// distribution path, as the runtime account, is.
	dockerCmds := ""
	for _, c := range findStep(t, p, "rootless-docker").Commands {
		dockerCmds += strings.Join(c, " ") + "\n"
	}
	if !strings.Contains(dockerCmds, "/usr/bin/dockerd-rootless-setuptool.sh install --force") {
		t.Fatalf("debian setuptool path:\n%s", dockerCmds)
	}
	// Debian's docker-ce-rootless-extras puts the scripts in /usr/bin,
	// where the client already is, so no link is needed or made.
	pkgCmds := ""
	for _, c := range findStep(t, p, "packages").Commands {
		pkgCmds += strings.Join(c, " ") + "\n"
	}
	if strings.Contains(pkgCmds, "ln -sfn") || len(p.State.Installed.Symlinks) != 0 {
		t.Fatalf("debian needs no docker link:\n%s\n%+v", pkgCmds, p.State.Installed.Symlinks)
	}
	sshCmds := findStep(t, p, "sshd").Commands
	if !strings.Contains(strings.Join(sshCmds[len(sshCmds)-1], " "), "ssh.service") {
		t.Fatalf("debian sshd unit: %v", sshCmds)
	}
}

func TestPlanHashIsStableAndSensitive(t *testing.T) {
	p1 := buildPlan(t, refHostFacts(t), remoteAnswers())
	p2 := buildPlan(t, refHostFacts(t), remoteAnswers())
	if p1.Hash() == "" || p1.Hash() != p2.Hash() {
		t.Fatalf("hash unstable: %s vs %s", p1.Hash(), p2.Hash())
	}
	a := remoteAnswers()
	a.GatewayHost = "other.local"
	if buildPlan(t, refHostFacts(t), a).Hash() == p1.Hash() {
		t.Fatal("hash must change with answers")
	}
}

func TestBuildRejectsBadAnswersAndBlocksMissingBinaries(t *testing.T) {
	f := refHostFacts(t)
	cases := []Answers{
		{RemoteAccess: true},
		{RemoteAccess: true, Interface: "docker0", GatewayHost: "x"},
		{RemoteAccess: true, Interface: "nope", GatewayHost: "x"},
		{RemoteAccess: true, Interface: "eno2", GatewayHost: "bad host!"},
		{Adapters: []string{"gpt"}},
	}
	for i, a := range cases {
		if _, err := Build(Inputs{Config: config.Default(), Lock: testLock(t), Facts: f, Answers: a}); ops.CategoryOf(err) != ops.CategoryInvalidInput {
			t.Errorf("case %d: expected invalid_input, got %v", i, err)
		}
	}
	p, err := Build(Inputs{Config: config.Default(), Lock: testLock(t), Facts: f, Answers: Answers{}, DistDir: "/opt/dist", DistFiles: []string{"smith"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Blockers) < 5 {
		t.Fatalf("missing binaries must block: %v", p.Blockers)
	}
	p2, err := Build(Inputs{Config: config.Default(), Lock: testLock(t), Facts: f, Answers: Answers{}, ConfigExists: true, DistDir: "/opt/dist", DistFiles: allBinaries})
	if err != nil {
		t.Fatal(err)
	}
	for _, fc := range findStep(t, p2, "directories").Files {
		if strings.HasSuffix(fc.Path, "config.yaml") {
			t.Fatal("existing configuration must not be rewritten")
		}
	}
}

func TestRenderedConfigRoundTrips(t *testing.T) {
	p := buildPlan(t, refHostFacts(t), Answers{})
	for _, fc := range findStep(t, p, "directories").Files {
		if strings.HasSuffix(fc.Path, "config.yaml") {
			if _, err := config.Parse(strings.NewReader(fc.Content)); err != nil {
				t.Fatalf("rendered config must parse: %v\n%s", err, fc.Content)
			}
			return
		}
	}
	t.Fatal("config file not planned")
}

type fakeApply struct {
	euid    int
	runs    [][]string
	files   []FileChange
	dls     []Download
	state   *State
	failOn  string
	removed []string
	copied  [][2]string
	// existing is what the host already holds at a path; a planned write
	// of the same content is then no change.
	existing map[string]string
	dirs     []string
}

func (f *fakeApply) applier() *Applier {
	return &Applier{
		Euid: func() int { return f.euid },
		Run: func(ctx context.Context, argv []string) (string, error) {
			f.runs = append(f.runs, argv)
			if f.failOn != "" && strings.Join(argv, " ") == f.failOn {
				return "boom", errors.New("exit 1")
			}
			if len(argv) >= 2 && argv[0] == "systemctl" && argv[1] == "is-active" {
				return "active\n", nil
			}
			return "ok\n", nil
		},
		Sleep:     func(time.Duration) {},
		WriteFile: func(fc FileChange) error { f.files = append(f.files, fc); return nil },
		InstallDir: func(path string, mode uint32, owner, group string) error {
			f.dirs = append(f.dirs, fmt.Sprintf("%s %o %s:%s", path, mode, owner, group))
			return nil
		},
		ReadFile: func(p string) ([]byte, error) {
			if c, ok := f.existing[p]; ok {
				return []byte(c), nil
			}
			return nil, os.ErrNotExist
		},
		Download:         func(ctx context.Context, d Download) error { f.dls = append(f.dls, d); return nil },
		WriteState:       func(st *State, path string) error { f.state = st; return nil },
		HashFile:         func(string) (string, error) { return "aaaa", nil },
		FileExists:       func(string) bool { return true },
		ReadLink:         func(string) (string, error) { return "/usr/local/bin/smithd (deleted)", nil },
		RemoveFile:       func(p string) error { f.removed = append(f.removed, p); return nil },
		RemoveDirIfEmpty: func(string) error { return nil },
		CopyFile:         func(src, dst string) error { f.copied = append(f.copied, [2]string{src, dst}); return nil },
		StatePath:        "/tmp/state.json",
		Now:              func() time.Time { return time.Date(2026, 9, 6, 0, 0, 0, 0, time.UTC) },
	}
}

func TestApplyRefusesWithoutRootOrWrongHash(t *testing.T) {
	p := buildPlan(t, refHostFacts(t), Answers{})
	p.Blockers = nil
	fa := &fakeApply{euid: 1000}
	if _, err := fa.applier().Apply(context.Background(), p, p.Hash()); ops.CategoryOf(err) != ops.CategoryUnauthorized {
		t.Fatalf("non-root must be unauthorized, got %v", err)
	}
	fa.euid = 0
	if _, err := fa.applier().Apply(context.Background(), p, "deadbeef"); ops.CategoryOf(err) != ops.CategoryPrecondition {
		t.Fatalf("wrong hash must be precondition_failed, got %v", err)
	}
	if _, err := fa.applier().Apply(context.Background(), p, ""); ops.CategoryOf(err) != ops.CategoryPrecondition {
		t.Fatalf("empty hash must be precondition_failed, got %v", err)
	}
	if len(fa.runs) != 0 || len(fa.files) != 0 {
		t.Fatal("nothing may run before the checks pass")
	}
	p.Blockers = []string{"placeholder"}
	if _, err := fa.applier().Apply(context.Background(), p, p.Hash()); ops.CategoryOf(err) != ops.CategoryPrecondition {
		t.Fatalf("blockers must refuse apply, got %v", err)
	}
}

func TestApplyRunsPlanAndWritesState(t *testing.T) {
	p := buildPlan(t, refHostFacts(t), remoteAnswers())
	p.Blockers = nil
	p.Steps = append(p.Steps[:len(p.Steps)-1], Step{ID: "herdr-client", RequiresRoot: false}, p.Steps[len(p.Steps)-1])
	fa := &fakeApply{euid: 0}
	rep, err := fa.applier().Apply(context.Background(), p, p.Hash())
	if err != nil || !rep.Completed {
		t.Fatalf("Apply: %v report=%+v", err, rep)
	}
	if len(fa.dls) != 1 || len(fa.files) == 0 || len(fa.runs) == 0 || fa.state == nil {
		t.Fatalf("side effects: dls=%d files=%d runs=%d state=%v", len(fa.dls), len(fa.files), len(fa.runs), fa.state)
	}
	if fa.state.PlanHash != p.Hash() || fa.state.CreatedAt.IsZero() || fa.state.Accounts["smith-runtime"].UID == 0 {
		t.Fatalf("state = %+v", fa.state)
	}
	deferred := false
	for _, r := range rep.Results {
		if r.ID == "herdr-client" && r.Status == "deferred" {
			deferred = true
		}
	}
	if !deferred {
		t.Fatalf("operator step must be deferred: %+v", rep.Results)
	}
}

func TestApplyStopsAtFirstFailureAndListsRollback(t *testing.T) {
	p := buildPlan(t, refHostFacts(t), Answers{})
	p.Blockers = nil
	fa := &fakeApply{euid: 0, failOn: "loginctl enable-linger smith-runtime"}
	rep, err := fa.applier().Apply(context.Background(), p, p.Hash())
	if ops.CategoryOf(err) != ops.CategoryBackend || rep.Completed {
		t.Fatalf("expected backend failure, got %v completed=%v", err, rep.Completed)
	}
	// A failed apply records a partial state naming the failed step, so that
	// a re-run repairs and an uninstall removes exactly what was done.
	if fa.state == nil || !fa.state.Partial || fa.state.FailedStep != "linger" {
		t.Fatalf("a failed apply must record a partial state: %+v", fa.state)
	}
	if fa.state.Installed == nil || fa.state.Installed.LingerEnabled || fa.state.Installed.Accounts["smith-runtime"] != "created" {
		t.Fatalf("the partial manifest must cover completed steps only: %+v", fa.state.Installed)
	}
	if len(rep.Rollback) == 0 || rep.Results[len(rep.Results)-1].Status != "failed" {
		t.Fatalf("report = %+v", rep)
	}
	for _, r := range rep.Results {
		if r.ID == "directories" {
			t.Fatal("steps after the failure must not run")
		}
	}
}

func TestStateRoundTripAndDrift(t *testing.T) {
	f := refHostFacts(t)
	p := buildPlan(t, f, remoteAnswers())
	st := p.State
	st.CreatedAt = time.Now().UTC()
	st.UpdatedAt = st.CreatedAt
	path := filepath.Join(t.TempDir(), "state.json")
	if err := st.Save(path); err != nil {
		t.Fatal(err)
	}
	loaded, err := LoadState(path)
	if err != nil || loaded.HostID != st.HostID || loaded.Accounts["smith-runtime"] != st.Accounts["smith-runtime"] {
		t.Fatalf("round trip: %v %+v", err, loaded)
	}
	if _, err := LoadState(filepath.Join(t.TempDir(), "missing.json")); ops.CategoryOf(err) != ops.CategoryNotFound {
		t.Fatalf("missing state = %v", err)
	}
	bad := filepath.Join(t.TempDir(), "bad.json")
	_ = os.WriteFile(bad, []byte("{"), 0o600)
	if _, err := LoadState(bad); ops.CategoryOf(err) != ops.CategoryPrecondition {
		t.Fatalf("corrupt state = %v", err)
	}

	// Live facts matching the state: accounts exist with the planned IDs.
	live := refHostFacts(t)
	for name, ids := range st.Accounts {
		live.Accounts[name] = hostfacts.Account{Name: name, Exists: true, UID: ids.UID, GID: ids.GID}
	}
	live.SubUID = append(live.SubUID, hostfacts.SubIDRange{Owner: "smith-runtime", Start: st.SubUID.Start, Count: st.SubUID.Count})
	live.SubGID = append(live.SubGID, hostfacts.SubIDRange{Owner: "smith-runtime", Start: st.SubGID.Start, Count: st.SubGID.Count})
	if problems := Drift(loaded, live); len(problems) != 0 {
		t.Fatalf("no drift expected, got %+v", problems)
	}

	changed := *live
	changed.Accounts = map[string]hostfacts.Account{}
	for k, v := range live.Accounts {
		changed.Accounts[k] = v
	}
	rt := changed.Accounts["smith-runtime"]
	rt.UID = 4444
	changed.Accounts["smith-runtime"] = rt
	delete(changed.Accounts, "smith-egress")
	changed.SubUID = live.SubUID[:1]
	changed.Interfaces = []hostfacts.Interface{{Name: "eno2", Up: false, Class: hostfacts.ClassLAN, Addrs: []*net.IPNet{cidr(t, "10.9.8.7/24")}}}
	problems := Drift(loaded, &changed)
	codes := map[string]Severity{}
	for _, p := range problems {
		codes[p.Code] = p.Severity
	}
	for _, want := range []string{"uid_changed", "account_missing", "subuid_changed"} {
		if codes[want] != SeverityFail {
			t.Errorf("expected FAIL %s, got %v", want, problems)
		}
	}
	if codes["interface_prefix"] != SeverityWarn || codes["interface_down"] != SeverityWarn {
		t.Errorf("interface problems should warn: %v", problems)
	}
	other := *live
	other.MachineID = "ffffffffffffffffffffffffffffffff"
	if pr := Drift(loaded, &other); len(pr) == 0 || pr[0].Code != "host_id" {
		t.Fatalf("host id drift = %v", pr)
	}
	gone := *live
	gone.Interfaces = nil
	if pr := Drift(loaded, &gone); len(pr) != 1 || pr[0].Code != "interface_missing" || pr[0].Severity != SeverityFail {
		t.Fatalf("interface missing = %v", pr)
	}
}

func TestHerdrInstallerFlow(t *testing.T) {
	script := "#!/bin/sh\necho installing\n"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/missing" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(script))
	}))
	defer srv.Close()
	file, err := DownloadInstaller(context.Background(), srv.Client(), srv.URL+"/install.sh", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if file.Size != int64(len(script)) || len(file.SHA256) != 64 {
		t.Fatalf("installer = %+v", file)
	}
	if info, err := os.Stat(file.Path); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("installer file mode: %v %v", info, err)
	}
	if _, err := DownloadInstaller(context.Background(), srv.Client(), srv.URL+"/missing", t.TempDir()); ops.CategoryOf(err) != ops.CategoryBackend {
		t.Fatalf("404 must be backend failure, got %v", err)
	}
	if _, err := RunInstaller(context.Background(), file.Path, "/tmp/x", func() int { return 0 }, nil); ops.CategoryOf(err) != ops.CategoryUnauthorized {
		t.Fatalf("root must be refused, got %v", err)
	}
	var gotArgv, gotEnv []string
	out, err := RunInstaller(context.Background(), file.Path, "/home/u/.local/bin", func() int { return 1000 }, func(ctx context.Context, argv, env []string) (string, error) {
		gotArgv, gotEnv = argv, env
		return "done", nil
	})
	if err != nil || out != "done" || gotArgv[0] != "sh" || gotArgv[1] != file.Path {
		t.Fatalf("run: %v %v %v", err, out, gotArgv)
	}
	if !strings.Contains(strings.Join(gotEnv, " "), "HERDR_INSTALL_DIR=/home/u/.local/bin") {
		t.Fatalf("env = %v", gotEnv)
	}
	if _, err := RunInstaller(context.Background(), "relative.sh", "", func() int { return 1000 }, nil); ops.CategoryOf(err) != ops.CategoryInvalidInput {
		t.Fatalf("relative path must be rejected, got %v", err)
	}
}

func TestCompareVersion(t *testing.T) {
	cases := map[[2]string]VersionRelation{
		{"0.8.2", "0.8.2"}:     VersionEqual,
		{"v0.8.2", "0.8.2"}:    VersionEqual,
		{"0.8.1", "0.8.2"}:     VersionOlder,
		{"0.9.0", "0.8.2"}:     VersionNewer,
		{"0.8", "0.8.0"}:       VersionEqual,
		{"", "0.8.2"}:          VersionUnknown,
		{"garbage", "0.8.2"}:   VersionUnknown,
		{"1.2.3-rc1", "1.2.3"}: VersionEqual,
	}
	for in, want := range cases {
		if got := CompareVersion(in[0], in[1]); got != want {
			t.Errorf("CompareVersion(%q, %q) = %s, want %s", in[0], in[1], got, want)
		}
	}
}

// TestHerdrRemoteCompatible pins ADR-0027 D1: from Herdr 0.9.0 (endpoint
// generation 1) a client attaches to a server of another version, while
// older releases still need the same version on both sides.
func TestHerdrRemoteCompatible(t *testing.T) {
	cases := map[[2]string]bool{
		{"0.9.5", "0.9.5"}: true,
		{"0.9.5", "0.9.3"}: true, // newer client, older sandbox image
		{"0.9.3", "0.9.5"}: true,
		{"0.9.0", "0.9.5"}: true,
		{"1.2.0", "0.9.5"}: true,
		{"0.8.2", "0.8.2"}: true,
		{"0.8.2", "0.9.5"}: false,
		{"0.9.5", "0.8.2"}: false, // a sandbox on an image from before 0.9
		{"0.8.1", "0.8.2"}: false,
		{"", "0.9.5"}:      false,
		{"0.9.5", "junk"}:  false,
	}
	for in, want := range cases {
		if got := HerdrRemoteCompatible(in[0], in[1]); got != want {
			t.Errorf("HerdrRemoteCompatible(%q, %q) = %v, want %v", in[0], in[1], got, want)
		}
	}
}

func TestDownloadToVerifiesAndUnpacks(t *testing.T) {
	// A tarball with the two rootless scripts under a prefix directory.
	tarball := buildTarGz(t, map[string]string{"docker-rootless-extras/dockerd-rootless.sh": "#!/bin/sh\n", "docker-rootless-extras/dockerd-rootless-setuptool.sh": "#!/bin/sh\n", "docker-rootless-extras/rootlesskit": "ELF"})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write(tarball) }))
	defer srv.Close()
	dest := t.TempDir()
	d := Download{URL: srv.URL, SHA256: sha256Hex(tarball), Dest: dest, Mode: 0o755, Unpack: &UnpackSpec{Members: []string{"docker-rootless-extras/dockerd-rootless.sh", "docker-rootless-extras/dockerd-rootless-setuptool.sh"}, Strip: 1}}
	if err := DownloadTo(context.Background(), srv.Client(), d); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"dockerd-rootless.sh", "dockerd-rootless-setuptool.sh"} {
		info, err := os.Stat(filepath.Join(dest, n))
		if err != nil || info.Mode().Perm() != 0o755 {
			t.Fatalf("%s: %v %v", n, info, err)
		}
	}
	if _, err := os.Stat(filepath.Join(dest, "rootlesskit")); err == nil {
		t.Fatal("unrequested member must not be extracted")
	}
	d.SHA256 = strings.Repeat("0", 64)
	if err := DownloadTo(context.Background(), srv.Client(), d); err == nil || !strings.Contains(err.Error(), "sha256 mismatch") {
		t.Fatalf("checksum mismatch must fail, got %v", err)
	}
}

func TestUnifiedDiff(t *testing.T) {
	lines := UnifiedDiff("a\nb\nc\n", "a\nB\nc\nd\n", 3)
	joined := strings.Join(lines, "\n")
	if !strings.HasPrefix(joined, "@@ -1,3 +1,4 @@") || !strings.Contains(joined, "-b\n+B") || !strings.Contains(joined, "+d") {
		t.Fatalf("diff = %q", joined)
	}
	if got := UnifiedDiff("same\n", "same\n", 3); len(got) != 0 {
		t.Fatalf("identical texts must produce no hunks: %v", got)
	}
	if got := UnifiedDiff("", "new\n", 3); len(got) != 2 || got[0] != "@@ -0,0 +1,1 @@" {
		t.Fatalf("new file diff = %v", got)
	}
}

func TestRenderersDoNotPanic(t *testing.T) {
	p := buildPlan(t, refHostFacts(t), remoteAnswers())
	var text, diff, js strings.Builder
	WriteText(&text, p)
	WriteDiff(&diff, p, func(string) ([]byte, error) { return nil, errors.New("nope") })
	if err := WriteJSON(&js, p); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text.String(), "plan hash: "+p.Hash()) {
		t.Fatalf("text = %s", text.String())
	}
	if !strings.Contains(diff.String(), "+++ b/etc/ssh/sshd_config.d/10-smith.conf") {
		t.Fatalf("diff = %s", diff.String())
	}
	if shellQuote([]string{"a b", "c'd", "plain"}) != `'a b' 'c'\''d' plain` {
		t.Fatalf("shellQuote = %s", shellQuote([]string{"a b", "c'd", "plain"}))
	}
}

type scriptedPrompter struct {
	confirms []bool
	selects  []int
	inputs   []string
}

func (s *scriptedPrompter) Confirm(string, bool) (bool, error) {
	v := s.confirms[0]
	s.confirms = s.confirms[1:]
	return v, nil
}

func (s *scriptedPrompter) Select(_ string, options []string, def int) (int, error) {
	v := s.selects[0]
	s.selects = s.selects[1:]
	if v == -1 {
		return def, nil
	}
	return v, nil
}

func (s *scriptedPrompter) Input(_ string, def string) (string, error) {
	v := s.inputs[0]
	s.inputs = s.inputs[1:]
	if v == "" {
		return def, nil
	}
	return v, nil
}

func TestAskAndInterfaceChoices(t *testing.T) {
	f := refHostFacts(t)
	choices, def := InterfaceChoices(f)
	if len(choices) != 1 || choices[0].Name != "eno2" || def != -1 {
		t.Fatalf("choices = %v def=%d (a lone LAN interface is never a silent default)", choices, def)
	}
	f.Interfaces = append(f.Interfaces, hostfacts.Interface{Name: "wg0", Up: true, Class: hostfacts.ClassVPN, Addrs: []*net.IPNet{cidr(t, "10.8.0.2/24")}})
	choices, def = InterfaceChoices(f)
	if len(choices) != 2 || choices[def].Name != "wg0" {
		t.Fatalf("single VPN must be the default: %v def=%d", choices, def)
	}
	p := &scriptedPrompter{confirms: []bool{true, false}, selects: []int{-1, 1}, inputs: []string{"devbox.example"}}
	a, err := Ask(p, f, nil, Answers{})
	if err != nil || !a.RemoteAccess || a.Interface != "wg0" || a.GatewayHost != "devbox.example" || a.InstallHerdr || strings.Join(a.Adapters, ",") != "claude" {
		t.Fatalf("answers = %+v err=%v", a, err)
	}
	p = &scriptedPrompter{confirms: []bool{false, false}, selects: []int{0}}
	a, err = Ask(p, f, nil, Answers{})
	if err != nil || a.RemoteAccess || len(a.Adapters) != 2 {
		t.Fatalf("local answers = %+v err=%v", a, err)
	}
	if _, err := ParseAdapters("claude,gpt"); ops.CategoryOf(err) != ops.CategoryInvalidInput {
		t.Fatalf("unknown adapter must fail: %v", err)
	}
	if ad, _ := ParseAdapters(""); strings.Join(ad, ",") != "claude,codex" {
		t.Fatalf("default adapters = %v", ad)
	}
}

// examplePackagingHost are the host values the example drop-ins under
// packaging/systemd/ are rendered with; they are an illustration of the file
// setup writes, not a host's configuration.
var examplePackagingHost = HostValues{RuntimeUID: 990, ProxyPort: config.Default().Egress.ProxyPort}

// TestPackagingCopiesMatchEmbeddedTemplates keeps the review copies under
// packaging/ in sync with what the embedded templates render. The unit
// copies are the static units as a package ships them (package-mode paths),
// each next to an example host drop-in; the remaining copies are verbatim
// templates. Run with SMITH_UPDATE_PACKAGING=1 to rewrite the copies from
// the templates instead of comparing.
func TestPackagingCopiesMatchEmbeddedTemplates(t *testing.T) {
	usePackagePaths(t)
	expected := map[string]string{}
	for _, unit := range SystemUnits {
		static, err := StaticUnit(unit)
		if err != nil {
			t.Fatal(err)
		}
		expected["../../packaging/systemd/"+unit] = static
		dropin, err := HostDropIn(unit, examplePackagingHost)
		if err != nil {
			t.Fatal(err)
		}
		if dropin != "" {
			expected["../../packaging/systemd/"+unit+".d/"+HostDropInName] = dropin
		}
	}
	for tmpl, copyPath := range map[string]string{
		"sshd-10-smith.conf":     "../../packaging/sshd/10-smith.conf.tmpl",
		"user-slice-limits.conf": "../../packaging/systemd/user-slice-limits.conf.tmpl",
		"dockerd-proxy.conf":     "../../packaging/systemd/dockerd-proxy.conf",
	} {
		raw, err := templateFS.ReadFile("templates/" + tmpl)
		if err != nil {
			t.Fatal(err)
		}
		expected[copyPath] = string(raw)
	}
	update := os.Getenv("SMITH_UPDATE_PACKAGING") == "1"
	for copyPath, want := range expected {
		if update {
			if err := os.MkdirAll(filepath.Dir(copyPath), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(copyPath, []byte(want), 0o644); err != nil {
				t.Fatal(err)
			}
			continue
		}
		got, err := os.ReadFile(copyPath)
		if err != nil {
			t.Fatalf("packaging copy missing: %v (run with SMITH_UPDATE_PACKAGING=1 to write it)", err)
		}
		if string(got) != want {
			t.Errorf("%s differs from what the template renders (run with SMITH_UPDATE_PACKAGING=1 to refresh it)", copyPath)
		}
	}
	// A package never ships a unit with a tarball path or a host value
	// (comments may explain where the drop-in puts them).
	for _, unit := range SystemUnits {
		content := directives(expected["../../packaging/systemd/"+unit])
		if strings.Contains(content, "/usr/local") || strings.Contains(content, "{{") || strings.Contains(content, "user@") || strings.Contains(content, "/run/user/") {
			t.Errorf("packaging copy of %s carries a tarball path or a host value:\n%s", unit, content)
		}
	}
}

// TestSmithdUnitKeepsRelaysAliveAcrossARestart pins the systemd semantics
// ADR-0001 depends on. The per-sandbox relays are children of smithd until
// ADR-0008 gives them their own units, so with systemd's default
// KillMode=control-group every `systemctl restart smithd`, every crash
// restart and every re-apply that replaces the binary would SIGTERM all of
// them and drop every live SSH, VS Code and Herdr connection.
func TestSmithdUnitKeepsRelaysAliveAcrossARestart(t *testing.T) {
	unit, err := templateFS.ReadFile("templates/smithd.service")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(unit), "\nKillMode=process\n") {
		t.Fatalf("smithd.service must set KillMode=process:\n%s", unit)
	}
}

// TestPlanDoesNotInstallTheIngressTemplateUnit records that the template unit
// is not installed: its ExecStart passes flags smith-ingress does not accept
// and a static unit cannot know the container ID, so installing it only
// misleads an operator reading `systemctl status`.
func TestPlanDoesNotInstallTheIngressTemplateUnit(t *testing.T) {
	p := buildPlan(t, refHostFacts(t), remoteAnswers())
	for _, s := range p.Steps {
		for _, f := range s.Files {
			if strings.Contains(f.Path, "smith-ingress@") {
				t.Fatalf("step %s installs %s", s.ID, f.Path)
			}
		}
	}
	if len(p.State.Installed.Units) == 0 {
		t.Fatal("the manifest must still record the units that are installed")
	}
	for _, u := range p.State.Installed.Units {
		if strings.HasSuffix(u, "@.service") {
			t.Fatalf("units = %v", p.State.Installed.Units)
		}
	}
}

// TestPlanPrintsTheApplyCommandWithThisBinary is the fix for a real trap: a
// bare `sudo smith` resolves through sudo's secure_path to /usr/local/bin,
// which during an upgrade is the previous build. That build derives the plan
// differently, so its hash never matches the one just reviewed and the apply
// is refused with what looks like a host change.
func TestPlanPrintsTheApplyCommandWithThisBinary(t *testing.T) {
	p := buildPlan(t, refHostFacts(t), remoteAnswers())
	var out strings.Builder
	WriteText(&out, p)
	self := SelfCommand()
	if !filepath.IsAbs(self) {
		t.Fatalf("the command must be an absolute path: %q", self)
	}
	want := "sudo " + self + " install --apply --approved " + p.Hash()
	if !strings.Contains(out.String(), want) {
		t.Fatalf("plan output is missing %q", want)
	}
	if strings.Contains(out.String(), "sudo smith install") {
		t.Fatal("a bare `sudo smith` must not be suggested")
	}
}

// TestPackagesStepLinksTheDockerClientForTheSetuptool covers the failure the
// first real apply hit at the rootless-docker step. Docker's
// dockerd-rootless-setuptool.sh derives BIN from the directory it finds
// dockerd-rootless.sh in and then runs `$BIN/docker version`, because the
// official static release ships the client beside the scripts. On Arch the
// scripts come from that tarball into their own directory while the client
// comes from the distribution, so without a link the tool ended in exit 127
// after dockerd was already running.
func TestPackagesStepLinksTheDockerClientForTheSetuptool(t *testing.T) {
	p := buildPlan(t, refHostFacts(t), remoteAnswers())
	pkg := findStep(t, p, "packages")
	link := "/usr/local/libexec/docker-rootless/docker"

	require, ln := -1, -1
	for i, c := range pkg.Commands {
		switch {
		case len(c) == 2 && c[0] == PrimRequireExists && c[1] == "/usr/bin/docker":
			require = i
		case strings.Join(c, " ") == "ln -sfn /usr/bin/docker "+link:
			ln = i
		}
	}
	if require < 0 || ln < 0 {
		t.Fatalf("packages step must check the client and link it: %v", pkg.Commands)
	}
	// The check comes first, so a client somewhere else fails here with the
	// path in the message instead of inside Docker's tool.
	if require > ln {
		t.Fatalf("the check must precede the link: %d > %d", require, ln)
	}
	// The link is in the same directory the scripts are unpacked into, which
	// is what makes the setuptool find it.
	if len(pkg.Downloads) != 1 || pkg.Downloads[0].Dest != filepath.Dir(link) {
		t.Fatalf("download destination = %+v", pkg.Downloads)
	}
	// Recorded for uninstall, as a link rather than a checksummed file: the
	// target belongs to the distribution and its content changes.
	m := p.State.Installed
	if len(m.Symlinks) != 1 || m.Symlinks[0].Path != link || m.Symlinks[0].Target != "/usr/bin/docker" || m.Symlinks[0].Step != "packages" {
		t.Fatalf("manifest symlinks = %+v", m.Symlinks)
	}
	for _, f := range append(append([]ManifestFile{}, m.Files...), append(m.Downloads, m.Binaries...)...) {
		if f.Path == link {
			t.Fatalf("a link must not be recorded as a file: %+v", f)
		}
	}
	if !strings.Contains(strings.Join(p.Notes, "\n"), link) {
		t.Fatalf("the notes must explain the link: %v", p.Notes)
	}
	// Rolling back the step removes the link it made.
	var rolled bool
	for _, c := range pkg.Rollback {
		if strings.Join(c, " ") == PrimRmIfSymlink+" "+link+" /usr/bin/docker" {
			rolled = true
		}
	}
	if !rolled {
		t.Fatalf("packages rollback = %v", pkg.Rollback)
	}
}

// TestUninstallRemovesTheDockerLinkBeforeItsDirectory keeps the order that
// makes the download directory removable.
func TestUninstallRemovesTheDockerLinkBeforeItsDirectory(t *testing.T) {
	p := buildPlan(t, refHostFacts(t), remoteAnswers())
	st := &State{Installed: p.State.Installed}
	up, err := BuildUninstall(UninstallInputs{Config: config.Default(), Facts: refHostFacts(t), State: st,
		StatePath: DefaultStatePath, Answers: UninstallAnswers{}, Operator: "alice"})
	if err != nil {
		t.Fatal(err)
	}
	link := "/usr/local/libexec/docker-rootless/docker"
	dir := filepath.Dir(link)
	var rmLink, rmDir = -1, -1
	for _, s := range up.Steps {
		for i, c := range s.Commands {
			switch strings.Join(c, " ") {
			case PrimRmIfSymlink + " " + link + " /usr/bin/docker":
				rmLink = i
			case PrimRmdirIfEmpty + " " + dir:
				rmDir = i
			}
		}
	}
	if rmLink < 0 || rmDir < 0 {
		t.Fatalf("uninstall must remove the link and the directory: %+v", up.Steps)
	}
	if rmLink > rmDir {
		t.Fatalf("the link must go before its directory: %d > %d", rmLink, rmDir)
	}
}

// TestNftablesStepAdmitsTheRelayPoolForTheDaemon pins the fix for the first
// real sandbox start on the reference host: smithd runs as the runtime UID and reaches
// each sandbox's relay at 127.0.0.1:<port> for the host key handshake, and
// the egress rule dropped exactly those SYNs. The pool comes from the same
// configuration the access manager allocates ports from.
func TestNftablesStepAdmitsTheRelayPoolForTheDaemon(t *testing.T) {
	p := buildPlan(t, refHostFacts(t), remoteAnswers())
	step := findStep(t, p, "nftables")
	var ruleset string
	for _, f := range step.Files {
		if f.Path == "/etc/smith/nft/smith.nft" {
			ruleset = f.Content
		}
	}
	if ruleset == "" {
		t.Fatalf("no ruleset in the nftables step: %+v", step.Files)
	}
	pool := config.Default().Access.HostPortPool
	want := fmt.Sprintf("ip daddr 127.0.0.1 tcp dport %d-%d accept", pool[0], pool[1])
	if !strings.Contains(ruleset, want) {
		t.Fatalf("ruleset must admit the relay pool for the runtime uid:\n%s", ruleset)
	}
	// The pool line is keyed on the runtime UID and on the control group's
	// gid: the rootless network driver shares the uid, and without the gid
	// sandboxes could reach every relay through the gateway address.
	uid := p.Allocation.Accounts["smith-runtime"].UID
	gid := p.Allocation.Groups["smith-control"]
	if gid == 0 {
		t.Fatal("the allocation must carry the control group gid")
	}
	if !strings.Contains(ruleset, fmt.Sprintf("meta skuid %d meta skgid %d %s", uid, gid, want)) {
		t.Fatalf("pool line is not keyed on uid %d and gid %d:\n%s", uid, gid, ruleset)
	}
	// The proxy accept stays uid-only: that is the line sandbox traffic
	// (gid of the runtime account) must pass.
	if !strings.Contains(ruleset, fmt.Sprintf("meta skuid %d ip daddr 127.0.0.1 tcp dport %d accept", uid, config.Default().Egress.ProxyPort)) {
		t.Fatalf("proxy line must not be gid-keyed:\n%s", ruleset)
	}
}

// TestRootlessDaemonEnvironmentOpensThePathToTheProxy pins the host side of
// ADR-0009. A sandbox's own 127.0.0.1 is its namespace's loopback, so the
// proxy is only reachable when the rootless daemon keeps host loopback
// mapped, and pasta needs a non-detached netns with Docker 29.7 (spike 8).
// Getting any of the three wrong leaves a restricted-egress sandbox with no
// way out, which looks like a proxy fault rather than a driver setting.
func TestRootlessDaemonEnvironmentOpensThePathToTheProxy(t *testing.T) {
	p := buildPlan(t, refHostFacts(t), remoteAnswers())
	step := findStep(t, p, "rootless-docker")
	var dropIn string
	for _, f := range step.Files {
		if strings.HasSuffix(f.Path, "10-smith-proxy.conf") {
			dropIn = f.Content
		}
	}
	if dropIn == "" {
		t.Fatalf("no dockerd drop-in in the step: %+v", step.Files)
	}
	for _, want := range []string{
		"Environment=DOCKERD_ROOTLESS_ROOTLESSKIT_NET=pasta",
		"Environment=DOCKERD_ROOTLESS_ROOTLESSKIT_DETACH_NETNS=false",
		"Environment=DOCKERD_ROOTLESS_ROOTLESSKIT_DISABLE_HOST_LOOPBACK=false",
	} {
		if !strings.Contains(dropIn, want) {
			t.Fatalf("the drop-in is missing %q:\n%s", want, dropIn)
		}
	}
	// The proxy port in the drop-in follows the configuration.
	if !strings.Contains(dropIn, fmt.Sprintf("http://127.0.0.1:%d", config.Default().Egress.ProxyPort)) {
		t.Fatalf("proxy port not rendered:\n%s", dropIn)
	}
}

// TestSmithdUnitHandsTheTokenDirectoryToTheProxyGroup covers the one step
// that cannot be done by smithd itself: the token directory must carry the
// proxy's group, and only root can give it away. The setgid bit is what
// then puts every token file smithd writes into that group without smithd
// being a member of it.
func TestSmithdUnitHandsTheTokenDirectoryToTheProxyGroup(t *testing.T) {
	text, err := StaticUnit("smithd.service")
	if err != nil {
		t.Fatal(err)
	}
	// The directory is made by smithd's own preflight, on file descriptors,
	// never by `install -d`: the runtime account owns /run/smith, and
	// `install -d` on a link it planted there would hand the link's target
	// to that account at the next daemon start.
	line := "ExecStartPre=+/usr/local/bin/smithd --preflight --config /etc/smith/config.yaml"
	if !strings.Contains(text, line) {
		t.Fatalf("smithd.service must run the root preflight:\n%s", text)
	}
	if strings.Contains(text, "ExecStartPre=+/usr/bin/install") {
		t.Fatalf("smithd.service must not create directories with install -d:\n%s", text)
	}
	for _, want := range []string{"Requires=smith-nft.service", "After=network.target smith-nft.service"} {
		if !strings.Contains(text, want) {
			t.Fatalf("smithd.service must fail closed without the egress table (%s):\n%s", want, text)
		}
	}
	// The "+" prefix is what makes it run as root; without it the command
	// would run as the runtime account and could not change the group.
	if !strings.Contains(text, "ExecStartPre=+") {
		t.Fatal("the ExecStartPre must be privileged")
	}
	// It has to precede the daemon, which is what an ExecStartPre is, and
	// the directory has to be inside the runtime directory the unit owns.
	// The static unit is rendered with the tarball paths here.
	if !strings.Contains(text, "ExecStart=/usr/local/bin/smithd ") {
		t.Fatalf("the static unit must name the build's binary directory:\n%s", text)
	}
	if strings.Index(text, "ExecStartPre=") > strings.Index(text, "ExecStart=/usr/local/bin/smithd") {
		t.Fatal("ExecStartPre must come before ExecStart")
	}
}

// TestRenderedConfigTurnsTheSandboxProxyOn: the switch is false by default
// so a daemon run from a build tree does not point sandboxes at an address
// nothing answers on, and true in the configuration setup writes, where
// smith-egress runs and the nftables rule is applied.
func TestRenderedConfigTurnsTheSandboxProxyOn(t *testing.T) {
	if config.Default().Egress.SandboxProxy {
		t.Fatal("the default must stay false")
	}
	p := buildPlan(t, refHostFacts(t), remoteAnswers())
	step := findStep(t, p, "directories")
	var cfg string
	for _, f := range step.Files {
		if f.Path == "/etc/smith/config.yaml" {
			cfg = f.Content
		}
	}
	if cfg == "" {
		t.Fatalf("no configuration in the step: %+v", step.Files)
	}
	if !strings.Contains(cfg, "sandbox_proxy: true") {
		t.Fatalf("the written configuration must enable the sandbox proxy:\n%s", cfg)
	}
}

// TestReApplyDoesNotRestartRootlessDockerWhenNothingChanged pins the fix for
// the sandboxes that died on every apply on the reference host: the rootless-docker step
// restarted docker.service unconditionally, and a dockerd restart stops every
// container. The restart is now guarded on the drop-in having been written by
// this apply, so a first apply restarts and a re-apply with the same content
// leaves the sandboxes running.
func TestReApplyDoesNotRestartRootlessDockerWhenNothingChanged(t *testing.T) {
	p := buildPlan(t, refHostFacts(t), remoteAnswers())
	step := findStep(t, p, "rootless-docker")
	var dropIn FileChange
	for _, f := range step.Files {
		if strings.HasSuffix(f.Path, "10-smith-proxy.conf") {
			dropIn = f
		}
	}
	if dropIn.Path == "" {
		t.Fatal("no drop-in in the step")
	}
	var guard []string
	for _, c := range step.Commands {
		if len(c) > 3 && c[0] == PrimIfWritten && c[1] == dropIn.Path && c[2] == "--" {
			guard = c
		}
	}
	if guard == nil || !strings.Contains(strings.Join(guard, " "), "systemctl --user restart docker.service") {
		t.Fatalf("the docker restart must be guarded on the drop-in: %v", step.Commands)
	}
	for _, c := range step.Commands {
		if c[0] != PrimIfWritten && strings.Contains(strings.Join(c, " "), "restart docker.service") {
			t.Fatalf("an unguarded docker restart remains: %v", c)
		}
	}

	restarted := func(runs [][]string) bool {
		for _, r := range runs {
			if strings.Contains(strings.Join(r, " "), "systemctl --user restart docker.service") {
				return true
			}
		}
		return false
	}
	// First apply: the drop-in is absent, so it is written and dockerd
	// restarts to read it.
	fresh := &fakeApply{}
	if _, err := fresh.applier().Apply(context.Background(), p, p.Hash()); err != nil {
		t.Fatalf("first apply: %v", err)
	}
	if !restarted(fresh.runs) {
		t.Fatal("the first apply must restart dockerd to pick up the drop-in")
	}
	// Re-apply with the drop-in already holding this content: no restart,
	// and the step still reports the file rather than pretending to write.
	again := &fakeApply{existing: map[string]string{dropIn.Path: dropIn.Content}}
	rep, err := again.applier().Apply(context.Background(), p, p.Hash())
	if err != nil {
		t.Fatalf("re-apply: %v", err)
	}
	if restarted(again.runs) {
		t.Fatal("a re-apply that did not change the drop-in must not restart dockerd")
	}
	for _, f := range again.files {
		if f.Path == dropIn.Path {
			t.Fatal("an unchanged file must not be rewritten")
		}
	}
	var out string
	for _, sr := range rep.Results {
		if sr.ID == "rootless-docker" {
			out = sr.Output
		}
	}
	if !strings.Contains(out, "unchanged "+dropIn.Path) || !strings.Contains(out, "was not changed by this apply") {
		t.Fatalf("the step output must say why nothing restarted:\n%s", out)
	}
	// A drop-in with different content is a change again.
	changed := &fakeApply{existing: map[string]string{dropIn.Path: "# older\n"}}
	if _, err := changed.applier().Apply(context.Background(), p, p.Hash()); err != nil {
		t.Fatalf("changed apply: %v", err)
	}
	if !restarted(changed.runs) {
		t.Fatal("a changed drop-in must restart dockerd")
	}
}

// TestEgressUnitIsFullyRendered: the egress unit is the one unit that uses
// @MARKER@ substitution instead of template syntax, so a marker setup forgot
// to render would reach systemd verbatim. It also pins that the plain HTTP
// switch is gone: the port is the decision (ADR-0006 addendum), and a unit
// that still carried -plain-http would mean the binary and the unit disagree.
func TestEgressUnitIsFullyRendered(t *testing.T) {
	unrendered := regexp.MustCompile(`@[A-Z_]+@|\{\{`)
	cfg := config.Default()
	cfg.Egress.ProxyPort = 3129
	p, err := Build(Inputs{Config: cfg, Lock: testLock(t), Facts: refHostFacts(t), Answers: remoteAnswers(), Operator: "alice", DistDir: "/opt/dist", DistFiles: allBinaries})
	if err != nil {
		t.Fatal(err)
	}
	var static, dropin string
	for _, f := range findStep(t, p, "systemd-units").Files {
		// Systemd's own @system-service syscall groups are lower-case; a
		// setup marker is upper-case between two @, a template hole is {{.
		if unrendered.MatchString(f.Content) {
			t.Fatalf("%s must be fully rendered:\n%s", f.Path, f.Content)
		}
		switch f.Path {
		case "/etc/systemd/system/smith-egress.service":
			static = f.Content
		case "/etc/systemd/system/smith-egress.service.d/" + HostDropInName:
			dropin = f.Content
		}
	}
	if static == "" || dropin == "" {
		t.Fatal("the plan must carry the static egress unit and its host drop-in")
	}
	if strings.Contains(static, "plain-http") {
		t.Fatalf("the egress unit must carry no plain HTTP switch:\n%s", static)
	}
	// The static ExecStart is complete on its own: it expands a variable the
	// unit itself defaults, and the drop-in only sets the host's value.
	if !strings.Contains(static, "-listen ${SMITH_EGRESS_LISTEN} ") || !strings.Contains(static, "\nEnvironment=SMITH_EGRESS_LISTEN=127.0.0.1:"+itoa(config.Default().Egress.ProxyPort)+"\n") {
		t.Fatalf("the static egress unit must expand SMITH_EGRESS_LISTEN and default it:\n%s", static)
	}
	if strings.Contains(static, "3129") {
		t.Fatalf("the static unit must not carry the host's port:\n%s", static)
	}
	if !strings.Contains(dropin, "\nEnvironment=SMITH_EGRESS_LISTEN=127.0.0.1:3129\n") || strings.Contains(directives(dropin), "ExecStart") {
		t.Fatalf("the drop-in must carry the configured port and nothing but additive settings:\n%s", dropin)
	}
}
