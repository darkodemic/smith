package doctor

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/darkodemic/smith/internal/backend"
	"github.com/darkodemic/smith/internal/backend/docker"
	"github.com/darkodemic/smith/internal/hostfacts"
	"github.com/darkodemic/smith/internal/imagelock"
	"github.com/darkodemic/smith/internal/images"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/paths"
)

// newCheckIDs are the rows ADR-0017 added; an Arch tarball host gets none of
// them unless the condition they report is present.
var newCheckIDs = []string{"distribution", "image-helpers", "docker-engine", "firewalld", "apparmor-userns"}

func TestArchTarballReportGainsNoRowsFromTheDistributionChecks(t *testing.T) {
	f := facts(t)
	f.OS = hostfacts.OSRelease{ID: "arch", PrettyName: "Arch Linux"}
	in := Inputs{Facts: f, Lock: lock(t), StateErr: ops.New(ops.CategoryNotFound, "setup-state not found"),
		Sysctl: func(string) (string, error) {
			return "", &fs.PathError{Op: "open", Path: "/proc/sys/x", Err: fs.ErrNotExist}
		},
		UnitActive: func(unit string) hostfacts.TriState {
			if unit != "firewalld.service" {
				t.Fatalf("unexpected unit %s", unit)
			}
			return hostfacts.No
		}}
	r := Run(context.Background(), in)
	for _, id := range newCheckIDs {
		if c := byID(r, id); c.Status != "MISSING" {
			t.Errorf("%s must not appear on an Arch tarball host: %+v", id, c)
		}
	}
	// Nil hooks change nothing either: the rows are skipped, not warned.
	in.Sysctl, in.UnitActive = nil, nil
	r = Run(context.Background(), in)
	for _, id := range newCheckIDs {
		if c := byID(r, id); c.Status != "MISSING" {
			t.Errorf("%s must not appear with nil hooks on Arch: %+v", id, c)
		}
	}
}

func TestDistributionCheckNamesSLESOnly(t *testing.T) {
	f := facts(t)
	f.Family, f.OS = hostfacts.FamilySUSE, hostfacts.OSRelease{ID: "sles", VersionID: "15.6", PrettyName: "SUSE Linux Enterprise Server 15 SP6"}
	c := byID(Run(context.Background(), Inputs{Facts: f}), "distribution")
	if c.Status != StatusFail || !strings.Contains(c.Detail, "s390x") || !strings.Contains(c.Detail, "SUSE Linux Enterprise Server") || !strings.Contains(c.Remediation, "ADR-0017 D7") {
		t.Fatalf("SLES = %+v", c)
	}
	f.OS = hostfacts.OSRelease{ID: "opensuse-tumbleweed", IDLike: []string{"opensuse", "suse"}}
	if c := byID(Run(context.Background(), Inputs{Facts: f}), "distribution"); c.Status != "MISSING" {
		t.Fatalf("openSUSE must get no distribution row: %+v", c)
	}
}

func TestDockerEngineCheck(t *testing.T) {
	f := facts(t)
	f.Accounts["smith-runtime"] = hostfacts.Account{Name: "smith-runtime", Exists: true, UID: 956, GID: 956}
	probe := func(server, api string) ProberFunc {
		return func(context.Context) (backend.Capabilities, error) {
			return backend.Capabilities{Backend: "docker-rootless", Rootless: true, DaemonUID: 956, CgroupVersion: 2, CgroupDriver: "systemd", ServerVersion: server, APIVersion: api}, nil
		}
	}
	run := func(fam hostfacts.Family, p Prober) Check {
		f.Family = fam
		return byID(Run(context.Background(), Inputs{Facts: f, Prober: p}), "docker-engine")
	}

	// No successful probe, no row: the backend row already says why.
	if c := run(hostfacts.FamilyArch, nil); c.Status != "MISSING" {
		t.Fatalf("without a prober = %+v", c)
	}
	failing := ProberFunc(func(context.Context) (backend.Capabilities, error) {
		return backend.Capabilities{}, errors.New("refused")
	})
	if c := run(hostfacts.FamilyArch, failing); c.Status != "MISSING" {
		t.Fatalf("failed probe = %+v", c)
	}

	// The tested engine and a newer one pass.
	if c := run(hostfacts.FamilyArch, probe(docker.TestedEngineVersion, docker.TestedAPIVersion)); c.Status != StatusPass || !strings.Contains(c.Detail, "at or above the tested "+docker.TestedEngineVersion) {
		t.Fatalf("tested engine = %+v", c)
	}
	if c := run(hostfacts.FamilyArch, probe("29.8.1", docker.TestedAPIVersion)); c.Status != StatusPass {
		t.Fatalf("newer engine = %+v", c)
	}

	// openSUSE's 29.4.0_ce: older than tested, a warning that names the
	// openSUSE package and its source.
	c := run(hostfacts.FamilySUSE, probe("29.4.0_ce", "1.48"))
	if c.Status != StatusWarn || !strings.Contains(c.Detail, "29.4.0_ce") || !strings.Contains(c.Detail, "older than the tested "+docker.TestedEngineVersion) {
		t.Fatalf("openSUSE engine = %+v", c)
	}
	if !strings.Contains(c.Remediation, "docker-rootless-extras") || !strings.Contains(c.Remediation, "openSUSE OSS") {
		t.Fatalf("remediation must name the family's package and source: %q", c.Remediation)
	}
	// The same engine on the RHEL family points at Docker's repository.
	if c := run(hostfacts.FamilyRHEL, probe("28.3.0", "1.51")); c.Status != StatusWarn || !strings.Contains(c.Remediation, "docker-ce-rootless-extras") || !strings.Contains(c.Remediation, "download.docker.com/linux/rhel") {
		t.Fatalf("rhel remediation = %+v", c)
	}
	// An engine at the tested version but a negotiated API below the tested
	// one is still older than tested.
	if c := run(hostfacts.FamilyFedora, probe(docker.TestedEngineVersion, "1.50")); c.Status != StatusWarn || !strings.Contains(c.Remediation, "moby-engine") {
		t.Fatalf("older api = %+v", c)
	}

	// Below the backend's minimum API is a failure.
	if c := run(hostfacts.FamilyDebian, probe("24.0.7", "1.43")); c.Status != StatusFail || !strings.Contains(c.Detail, "below "+docker.MinAPIVersion) || !strings.Contains(c.Remediation, "docker-ce") {
		t.Fatalf("api below minimum = %+v", c)
	}

	// An unparsable engine version is a warning, never a pass.
	if c := run(hostfacts.FamilyArch, probe("dev", docker.TestedAPIVersion)); c.Status != StatusWarn || !strings.Contains(c.Detail, `"dev"`) {
		t.Fatalf("unparsable version = %+v", c)
	}
	// Unknown family: the remediation still asks for the upgrade, without a source.
	if c := run(hostfacts.FamilyUnknown, probe("25.0.0", "1.44")); c.Status != StatusWarn || !strings.HasPrefix(c.Remediation, "upgrade the Docker engine to "+docker.TestedEngineVersion) || strings.Contains(c.Remediation, " from ") {
		t.Fatalf("unknown family = %+v", c)
	}
}

func TestNumericPrefix(t *testing.T) {
	for in, want := range map[string]string{
		"29.4.0_ce": "29.4.0", "29.7.2": "29.7.2", "v29.7.2": "29.7.2", "29.7.2-1.fc44": "29.7.2",
		"1.51": "1.51", "dev": "", "": "", "29.": "29", " 28.3.0 ": "28.3.0",
	} {
		if got := numericPrefix(in); got != want {
			t.Errorf("numericPrefix(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestFirewalldRowIsInformationalAndOnlyWhenActive(t *testing.T) {
	f := facts(t)
	for _, state := range []hostfacts.TriState{hostfacts.No, hostfacts.Unknown} {
		r := Run(context.Background(), Inputs{Facts: f, UnitActive: func(string) hostfacts.TriState { return state }})
		if c := byID(r, "firewalld"); c.Status != "MISSING" {
			t.Fatalf("firewalld %s = %+v", state, c)
		}
	}
	f.Family = hostfacts.FamilyFedora
	asked := ""
	r := Run(context.Background(), Inputs{Facts: f, UnitActive: func(unit string) hostfacts.TriState { asked = unit; return hostfacts.Yes }})
	c := byID(r, "firewalld")
	if asked != "firewalld.service" || c.Status != StatusPass || !strings.Contains(c.Detail, "inet smith_egress") || !strings.Contains(c.Detail, "not been verified") || c.Remediation != "" {
		t.Fatalf("firewalld active = %+v (asked %q)", c, asked)
	}
	if r.Failed() && byID(r, "firewalld").Status == StatusFail {
		t.Fatal("firewalld is never a failure")
	}
}

func TestAppArmorUsernsCheck(t *testing.T) {
	ubuntu := func(version string) *hostfacts.Facts {
		f := facts(t)
		f.Family = hostfacts.FamilyDebian
		f.OS = hostfacts.OSRelease{ID: "ubuntu", IDLike: []string{"debian"}, VersionID: version}
		f.Tools["rootlesskit"] = hostfacts.Tool{Name: "rootlesskit", Present: true, Path: "/usr/bin/rootlesskit", Version: "2.3.1"}
		return f
	}
	sysctl := func(value string, err error) func(string) (string, error) {
		return func(name string) (string, error) {
			if name != "kernel.apparmor_restrict_unprivileged_userns" {
				t.Fatalf("unexpected sysctl %s", name)
			}
			return value, err
		}
	}
	const id = "apparmor-userns"

	// Not Ubuntu 24.04 or later: no row.
	if c := byID(Run(context.Background(), Inputs{Facts: ubuntu("22.04"), Sysctl: sysctl("1", nil)}), id); c.Status != "MISSING" {
		t.Fatalf("ubuntu 22.04 = %+v", c)
	}
	deb := ubuntu("13")
	deb.OS = hostfacts.OSRelease{ID: "debian", VersionID: "13"}
	if c := byID(Run(context.Background(), Inputs{Facts: deb, Sysctl: sysctl("1", nil)}), id); c.Status != "MISSING" {
		t.Fatalf("debian = %+v", c)
	}

	// Ubuntu 24.04 without the hook: unverified, never a pass.
	if c := byID(Run(context.Background(), Inputs{Facts: ubuntu("24.04")}), id); c.Status != StatusWarn || !strings.Contains(c.Detail, "not inspected") {
		t.Fatalf("nil hook = %+v", c)
	}
	// No knob in this kernel: nothing restricts.
	notExist := &fs.PathError{Op: "open", Path: "/proc/sys/kernel/apparmor_restrict_unprivileged_userns", Err: fs.ErrNotExist}
	if c := byID(Run(context.Background(), Inputs{Facts: ubuntu("24.04"), Sysctl: sysctl("", notExist)}), id); c.Status != StatusPass || !strings.Contains(c.Detail, "no kernel.apparmor_restrict_unprivileged_userns") {
		t.Fatalf("absent knob = %+v", c)
	}
	if c := byID(Run(context.Background(), Inputs{Facts: ubuntu("24.04"), Sysctl: sysctl("", errors.New("permission denied"))}), id); c.Status != StatusWarn || !strings.Contains(c.Detail, "permission denied") {
		t.Fatalf("unreadable knob = %+v", c)
	}
	if c := byID(Run(context.Background(), Inputs{Facts: ubuntu("24.04"), Sysctl: sysctl("0", nil)}), id); c.Status != StatusPass || !strings.Contains(c.Detail, "=0") {
		t.Fatalf("restriction off = %+v", c)
	}

	// Restriction on: the covered path passes, on 24.04 and on 26.04.
	for _, v := range []string{"24.04", "26.04"} {
		if c := byID(Run(context.Background(), Inputs{Facts: ubuntu(v), Sysctl: sysctl("1", nil)}), id); c.Status != StatusPass || !strings.Contains(c.Detail, "/usr/bin/rootlesskit") {
			t.Fatalf("ubuntu %s covered = %+v", v, c)
		}
	}
	alias := ubuntu("24.04")
	alias.Tools["rootlesskit"] = hostfacts.Tool{Name: "rootlesskit", Present: true, Path: "/bin/rootlesskit"}
	if c := byID(Run(context.Background(), Inputs{Facts: alias, Sysctl: sysctl("1", nil)}), id); c.Status != StatusPass {
		t.Fatalf("/bin alias of /usr/bin = %+v", c)
	}
	// A rootlesskit elsewhere (get.docker.com/rootless puts it in ~/bin) fails
	// with the exact remediation.
	elsewhere := ubuntu("24.04")
	elsewhere.Tools["rootlesskit"] = hostfacts.Tool{Name: "rootlesskit", Present: true, Path: "/home/smith-runtime/bin/rootlesskit"}
	c := byID(Run(context.Background(), Inputs{Facts: elsewhere, Sysctl: sysctl("1", nil)}), id)
	if c.Status != StatusFail || !strings.Contains(c.Detail, "/home/smith-runtime/bin/rootlesskit") {
		t.Fatalf("uncovered path = %+v", c)
	}
	if c.Remediation != "install rootlesskit from the distribution or Docker's package so it lives at /usr/bin/rootlesskit; a rootlesskit elsewhere is blocked by AppArmor" {
		t.Fatalf("remediation = %q", c.Remediation)
	}
	missing := ubuntu("24.04")
	delete(missing.Tools, "rootlesskit")
	if c := byID(Run(context.Background(), Inputs{Facts: missing, Sysctl: sysctl("1", nil)}), id); c.Status != StatusFail || !strings.Contains(c.Detail, "not installed") || !strings.Contains(c.Remediation, "/usr/bin/rootlesskit") {
		t.Fatalf("missing rootlesskit = %+v", c)
	}
}

// helpersLock builds a lock whose components.smith-helpers.binaries pins the
// given files by their real hashes; pins maps a helper name to the hash to
// record, "" meaning "hash the file at dir/name".
func helpersLock(t *testing.T, dir string, pins map[string]string) *imagelock.Lock {
	t.Helper()
	var b strings.Builder
	b.WriteString("schema_version: 1\ncomponents:\n  smith-helpers:\n    version: v0.2.0\n    binaries:\n")
	names := make([]string, 0, len(pins))
	for n := range pins {
		names = append(names, n)
	}
	for _, n := range names {
		sum := pins[n]
		if sum == "" {
			var err error
			if sum, err = images.SHA256File(filepath.Join(dir, n)); err != nil {
				t.Fatal(err)
			}
		}
		b.WriteString("      " + n + ": " + sum + "\n")
	}
	l, err := imagelock.Parse([]byte(b.String()))
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func TestImageHelpersCheck(t *testing.T) {
	// Tarball mode: setup owns nothing under libexec/image, no row.
	if c := byID(Run(context.Background(), Inputs{Facts: facts(t), Lock: lock(t)}), "image-helpers"); c.Status != "MISSING" {
		t.Fatalf("tarball mode = %+v", c)
	}

	usePackagePaths(t)
	paths.Libexecdir = t.TempDir()
	dir := filepath.Join(paths.Libexecdir, "image")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{"smith-session-init": "init\n", "smith-connect": "connect\n", "smith-fake-agent": "fake\n", "smith-git-credential": "git\n"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	run := func(l *imagelock.Lock) Check {
		return byID(Run(context.Background(), Inputs{Facts: facts(t), Lock: l, FileExists: func(string) bool { return true }}), "image-helpers")
	}

	if c := run(nil); c.Status != StatusWarn || !strings.Contains(c.Detail, "no image lock") || !strings.Contains(c.Remediation, "/usr/share/smith/images") {
		t.Fatalf("no lock = %+v", c)
	}
	// The repository lock today: PIN_REQUIRED, a warning that says what it
	// means for the image build, never a pass.
	pending, err := imagelock.Parse([]byte("schema_version: 1\ncomponents:\n  smith-helpers:\n    version: PIN_REQUIRED\n"))
	if err != nil {
		t.Fatal(err)
	}
	if c := run(pending); c.Status != StatusWarn || !strings.Contains(c.Detail, "not pinned yet") || !strings.Contains(c.Remediation, "--allow-unpinned-helpers") {
		t.Fatalf("PIN_REQUIRED = %+v", c)
	}
	partial, err := imagelock.Parse([]byte("schema_version: 1\ncomponents:\n  smith-helpers:\n    version: v0.2.0\n    binaries:\n      smith-connect: PIN_REQUIRED\n"))
	if err != nil {
		t.Fatal(err)
	}
	if c := run(partial); c.Status != StatusWarn {
		t.Fatalf("one PIN_REQUIRED binary = %+v", c)
	}
	noBinaries, err := imagelock.Parse([]byte("schema_version: 1\ncomponents:\n  smith-helpers:\n    version: v0.2.0\n"))
	if err != nil {
		t.Fatal(err)
	}
	if c := run(noBinaries); c.Status != StatusWarn || !strings.Contains(c.Detail, "pins no helper binaries") {
		t.Fatalf("no binaries = %+v", c)
	}

	all := map[string]string{"smith-session-init": "", "smith-connect": "", "smith-fake-agent": "", "smith-git-credential": ""}
	if c := run(helpersLock(t, dir, all)); c.Status != StatusPass || !strings.Contains(c.Detail, "4 helpers under "+dir) || !strings.Contains(c.Detail, "smith-connect, smith-fake-agent, smith-git-credential, smith-session-init") {
		t.Fatalf("all match = %+v", c)
	}
	// Case of the hex does not matter.
	upper := map[string]string{}
	for n := range all {
		sum, err := images.SHA256File(filepath.Join(dir, n))
		if err != nil {
			t.Fatal(err)
		}
		upper[n] = strings.ToUpper(sum)
	}
	if c := run(helpersLock(t, dir, upper)); c.Status != StatusPass {
		t.Fatalf("uppercase pins = %+v", c)
	}

	mismatch := map[string]string{"smith-session-init": "", "smith-connect": strings.Repeat("ab", 32), "smith-fake-agent": "", "smith-git-credential": ""}
	c := run(helpersLock(t, dir, mismatch))
	if c.Status != StatusFail || !strings.Contains(c.Detail, filepath.Join(dir, "smith-connect")+" has sha256") || strings.Contains(c.Detail, "smith-session-init") {
		t.Fatalf("mismatch must name only the differing helper: %+v", c)
	}
	if !strings.Contains(c.Remediation, "reinstall the smith-host package") {
		t.Fatalf("remediation = %q", c.Remediation)
	}
	// A pinned helper the package did not install is named as missing.
	if err := os.Remove(filepath.Join(dir, "smith-fake-agent")); err != nil {
		t.Fatal(err)
	}
	c = run(helpersLock(t, dir, map[string]string{"smith-session-init": "", "smith-connect": "", "smith-fake-agent": strings.Repeat("cd", 32), "smith-git-credential": ""}))
	if c.Status != StatusFail || !strings.Contains(c.Detail, filepath.Join(dir, "smith-fake-agent")+" is missing") || strings.Contains(c.Detail, "smith-connect") {
		t.Fatalf("missing helper = %+v", c)
	}
	// The row sits right after the install row.
	r := Run(context.Background(), Inputs{Facts: facts(t), Lock: helpersLock(t, dir, map[string]string{"smith-session-init": ""}), FileExists: func(string) bool { return true }})
	for i, ch := range r.Checks {
		if ch.ID == "image-helpers" && r.Checks[i-1].ID != "install" {
			t.Fatalf("image-helpers must follow install, got %s before it", r.Checks[i-1].ID)
		}
	}
}
