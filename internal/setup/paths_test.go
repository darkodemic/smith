package setup

import (
	"context"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/darkodemic/smith/internal/config"
	"github.com/darkodemic/smith/internal/hostfacts"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/paths"
)

// usePackagePaths switches the build's install paths to the package layout
// for one test and restores the tarball defaults afterwards. The setup tests
// never run in parallel, so mutating the package variables is safe.
func usePackagePaths(t *testing.T) {
	t.Helper()
	saved := [6]string{paths.Bindir, paths.Libexecdir, paths.Datadir, paths.Unitdir, paths.Sysconfdir, paths.Mode}
	paths.Bindir, paths.Libexecdir, paths.Datadir = "/usr/bin", "/usr/lib/smith", "/usr/share/smith"
	paths.Unitdir, paths.Sysconfdir, paths.Mode = "/usr/lib/systemd/system", "/etc", paths.ModePackage
	t.Cleanup(func() {
		paths.Bindir, paths.Libexecdir, paths.Datadir, paths.Unitdir, paths.Sysconfdir, paths.Mode = saved[0], saved[1], saved[2], saved[3], saved[4], saved[5]
	})
	if err := paths.Validate(); err != nil {
		t.Fatal(err)
	}
}

// packageInputs are the inputs of a package-mode plan on a host where the
// package put every static unit in place and no tarball install exists.
func packageInputs(t *testing.T, f *hostfacts.Facts, a Answers) Inputs {
	t.Helper()
	return Inputs{Config: config.Default(), Lock: testLock(t), Facts: f, Answers: a, Operator: "alice", UnitFiles: SystemUnits, Completions: testCompletions}
}

// directives returns the non-comment, non-blank lines of a unit file, so
// that a check for a host value is not fooled by a comment explaining where
// that value comes from.
func directives(content string) string {
	var out []string
	for _, line := range strings.Split(content, "\n") {
		if t := strings.TrimSpace(line); t != "" && !strings.HasPrefix(t, "#") {
			out = append(out, line)
		}
	}
	return strings.Join(out, "\n") + "\n"
}

func filePaths(s Step) []string {
	var out []string
	for _, f := range s.Files {
		out = append(out, f.Path)
	}
	return out
}

func containsStep(p *Plan, id string) bool {
	for _, s := range p.Steps {
		if s.ID == id {
			return true
		}
	}
	return false
}

func TestPackageModePlanOwnsNoBinariesAndNoPackages(t *testing.T) {
	tarball := buildPlan(t, refHostFacts(t), remoteAnswers())
	usePackagePaths(t)
	p, err := Build(packageInputs(t, refHostFacts(t), remoteAnswers()))
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Blockers) != 0 {
		t.Fatalf("blockers = %v", p.Blockers)
	}
	// Arch still gets the rootless helper scripts, which no distribution
	// package provides, but under a step of its own that installs nothing
	// from the repositories.
	want := []string{"rootless-scripts", "accounts", "subids", "linger", "directories", "rootless-docker", "systemd-units", "nftables", "sshd", "services", "client", "state"}
	if strings.Join(stepIDs(p), ",") != strings.Join(want, ",") {
		t.Fatalf("steps = %v", stepIDs(p))
	}
	scripts := findStep(t, p, "rootless-scripts")
	if len(scripts.Downloads) != 1 || strings.Contains(commandsText(scripts), "pacman") {
		t.Fatalf("the rootless-scripts step carries the download and no package install:\n%+v\n%s", scripts.Downloads, commandsText(scripts))
	}
	if scripts.Downloads[0].Dest != "/usr/local/libexec/docker-rootless" {
		t.Fatalf("the helper scripts stay in the administrator's /usr/local in package mode, got %s", scripts.Downloads[0].Dest)
	}
	m := p.State.Installed
	if m.Mode != paths.ModePackage || p.Mode != paths.ModePackage {
		t.Fatalf("mode: manifest %q plan %q", m.Mode, p.Mode)
	}
	if len(m.Binaries) != 0 || len(m.Packages) != 0 {
		t.Fatalf("package mode must record no binaries and no packages: %v %v", m.Binaries, m.Packages)
	}
	if len(m.Downloads) != 2 || m.Downloads[0].Step != "rootless-scripts" {
		t.Fatalf("downloads = %+v", m.Downloads)
	}
	if p.Hash() == tarball.Hash() {
		t.Fatal("a package-mode plan must hash differently from the tarball plan for the same host")
	}
	if changed := ChangedSections(tarball.Sections(), p.Sections()); len(changed) == 0 || changed[0] != "mode" {
		t.Fatalf("the mode must be the first named difference, got %v", changed)
	}
	var out strings.Builder
	WriteText(&out, p)
	if !strings.Contains(out.String(), "install mode: package") {
		t.Fatalf("the plan text must name the mode:\n%s", out.String())
	}
	joined := strings.Join(p.Notes, "\n")
	if !strings.Contains(joined, "installs no distribution packages") || !strings.Contains(joined, "rootlesskit") {
		t.Fatalf("the plan must say which packages the package declares instead: %s", joined)
	}
	// The sshd drop-in names the package's libexec.
	ssh := findStep(t, p, "sshd")
	if !strings.Contains(ssh.Files[len(ssh.Files)-1].Content, "ForceCommand /usr/lib/smith/smith-control-stdio") {
		t.Fatalf("sshd drop-in must use the package libexec:\n%s", ssh.Files[len(ssh.Files)-1].Content)
	}
}

func TestPackageModeOnDebianHasNoPackagesStepAtAll(t *testing.T) {
	usePackagePaths(t)
	f := refHostFacts(t)
	f.Family, f.OS.ID = hostfacts.FamilyDebian, "ubuntu"
	f.SSHD.ServiceName = "ssh.service"
	p, err := Build(packageInputs(t, f, Answers{Adapters: []string{"claude"}}))
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"packages", "binaries", "rootless-scripts"} {
		if containsStep(p, id) {
			t.Fatalf("step %s must not exist on a Debian package install: %v", id, stepIDs(p))
		}
	}
	if len(p.Blockers) != 0 {
		t.Fatalf("blockers = %v", p.Blockers)
	}
}

func TestTarballModeStillOwnsBinariesAndPackages(t *testing.T) {
	p := buildPlan(t, refHostFacts(t), remoteAnswers())
	if p.Mode != paths.ModeTarball || p.State.Installed.Mode != paths.ModeTarball {
		t.Fatalf("mode = %q / %q", p.Mode, p.State.Installed.Mode)
	}
	for _, id := range []string{"packages", "binaries"} {
		if !containsStep(p, id) {
			t.Fatalf("tarball mode must keep step %s: %v", id, stepIDs(p))
		}
	}
	bins := findStep(t, p, "binaries")
	if !strings.Contains(bins.Description, "/usr/local/bin") || !strings.Contains(bins.Description, "/usr/local/libexec") {
		t.Fatalf("the binaries step must name its real destinations: %s", bins.Description)
	}
	if !strings.Contains(commandsText(bins), "/opt/dist/smith-ingress /usr/local/libexec/smith-ingress") {
		t.Fatalf("binaries go to the tarball layout:\n%s", commandsText(bins))
	}
	var out strings.Builder
	WriteText(&out, p)
	if !strings.Contains(out.String(), "install mode: tarball") {
		t.Fatalf("the plan text must name the mode:\n%s", out.String())
	}
}

func TestPackageModeBlocksOnMissingUnitsAndAStaleTarballInstall(t *testing.T) {
	usePackagePaths(t)
	in := packageInputs(t, refHostFacts(t), remoteAnswers())
	in.UnitFiles = []string{"smithd.service"}
	in.TarballDaemonPresent = true
	p, err := Build(in)
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(p.Blockers, "\n")
	for _, want := range []string{
		"/usr/lib/systemd/system/smith-egress.service is missing",
		"/usr/lib/systemd/system/smith-nft.service is missing",
		"tarball install is still present at /usr/local/bin/smithd",
		"sudo /usr/local/bin/smith uninstall",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("blockers lack %q:\n%s", want, joined)
		}
	}
	if strings.Contains(joined, "smithd.service is missing") {
		t.Fatalf("the unit that is present must not be reported:\n%s", joined)
	}
	// The blockers make Apply refuse as a precondition, even as root with
	// the right hash.
	fa := &fakeApply{euid: 0}
	if _, err := fa.applier().Apply(context.Background(), p, p.Hash()); ops.CategoryOf(err) != ops.CategoryPrecondition || !strings.Contains(err.Error(), "tarball install") {
		t.Fatalf("apply with a stale tarball install must be refused as a precondition: %v", err)
	}
	if len(fa.runs) != 0 {
		t.Fatalf("nothing may run when the plan is blocked: %v", fa.runs)
	}
}

// TestStaticUnitsCarryNoHostValueAndDropInsCarryThem is the unit split
// itself (ADR-0017 D1): the static file is the same on every host of a given
// build, the drop-in is where the runtime uid and the proxy port live, and
// between the two there is exactly one ExecStart per service.
func TestStaticUnitsCarryNoHostValueAndDropInsCarryThem(t *testing.T) {
	hv := HostValues{RuntimeUID: 4711, ProxyPort: 3130}
	for _, mode := range []string{paths.ModeTarball, paths.ModePackage} {
		t.Run(mode, func(t *testing.T) {
			if mode == paths.ModePackage {
				usePackagePaths(t)
			}
			for _, unit := range SystemUnits {
				static, err := StaticUnit(unit)
				if err != nil {
					t.Fatal(err)
				}
				for _, hostValue := range []string{"4711", "3130", "user@", "/run/user/", "{{", "@PROXY_PORT@"} {
					if strings.Contains(directives(static), hostValue) {
						t.Errorf("%s (%s) static unit carries %q:\n%s", unit, mode, hostValue, static)
					}
				}
				dropin, err := HostDropIn(unit, hv)
				if err != nil {
					t.Fatal(err)
				}
				execStarts := strings.Count(static, "\nExecStart=") + strings.Count(dropin, "\nExecStart=")
				if execStarts != 1 {
					t.Errorf("%s (%s): %d effective ExecStart lines, want exactly one", unit, mode, execStarts)
				}
				if strings.Contains(directives(dropin), "ExecStart") {
					t.Errorf("%s (%s): the drop-in must only add settings, never reset ExecStart:\n%s", unit, mode, dropin)
				}
				switch unit {
				case "smithd.service":
					if !strings.Contains(static, "ExecStart="+paths.Bindir+"/smithd ") {
						t.Errorf("smithd ExecStart must use Bindir %s:\n%s", paths.Bindir, static)
					}
					for _, want := range []string{"After=user@4711.service", "Wants=user@4711.service", "Environment=XDG_RUNTIME_DIR=/run/user/4711", "Environment=DOCKER_HOST=unix:///run/user/4711/docker.sock", "ReadWritePaths=/run/user/4711", StaticUnitPath(unit)} {
						if !strings.Contains(dropin, want) {
							t.Errorf("smithd drop-in (%s) lacks %q:\n%s", mode, want, dropin)
						}
					}
					if !strings.Contains(static, "\nKillMode=process\n") || !strings.Contains(static, "ExecStartPre=+") {
						t.Errorf("the code's fixes to the unit stay in the static part:\n%s", static)
					}
				case "smith-egress.service":
					if !strings.Contains(static, "ExecStart="+paths.Bindir+"/smith-egress ") {
						t.Errorf("egress ExecStart must use Bindir %s:\n%s", paths.Bindir, static)
					}
					if !strings.Contains(dropin, "Environment=SMITH_EGRESS_LISTEN=127.0.0.1:3130") {
						t.Errorf("egress drop-in must carry the host port:\n%s", dropin)
					}
				case "smith-nft.service":
					if dropin != "" {
						t.Errorf("smith-nft has no host value and needs no drop-in:\n%s", dropin)
					}
				}
			}
		})
	}
}

func TestRenderStaticUnitsForThePackage(t *testing.T) {
	usePackagePaths(t)
	units, err := RenderStaticUnits()
	if err != nil {
		t.Fatal(err)
	}
	if len(units) != len(SystemUnits) {
		t.Fatalf("units = %v", units)
	}
	if !strings.Contains(units["smithd.service"], "ExecStart=/usr/bin/smithd ") || !strings.Contains(units["smith-egress.service"], "ExecStart=/usr/bin/smith-egress ") {
		t.Fatalf("package units must name /usr/bin:\n%s\n%s", units["smithd.service"], units["smith-egress.service"])
	}
	if StaticUnitPath("smithd.service") != "/usr/lib/systemd/system/smithd.service" || HostDropInPath("smithd.service") != "/etc/systemd/system/smithd.service.d/50-smith-host.conf" {
		t.Fatalf("paths: %s %s", StaticUnitPath("smithd.service"), HostDropInPath("smithd.service"))
	}
}

func TestSystemdUnitsStepWritesStaticUnitsOnlyInTarballMode(t *testing.T) {
	tarball := findStep(t, buildPlan(t, refHostFacts(t), remoteAnswers()), "systemd-units")
	wantTarball := []string{
		"/etc/systemd/system/smithd.service",
		"/etc/systemd/system/smithd.service.d/50-smith-host.conf",
		"/etc/systemd/system/smith-egress.service",
		"/etc/systemd/system/smith-egress.service.d/50-smith-host.conf",
		"/etc/systemd/system/smith-nft.service",
	}
	got := strings.Join(filePaths(tarball), ",")
	if !strings.HasPrefix(got, strings.Join(wantTarball, ",")) || !strings.Contains(got, "user-") {
		t.Fatalf("tarball unit files = %v", filePaths(tarball))
	}
	if strings.Contains(commandsText(tarball), PrimRequireExists) {
		t.Fatalf("tarball mode writes the units and need not check for them:\n%s", commandsText(tarball))
	}

	usePackagePaths(t)
	p, err := Build(packageInputs(t, refHostFacts(t), remoteAnswers()))
	if err != nil {
		t.Fatal(err)
	}
	pkg := findStep(t, p, "systemd-units")
	for _, f := range pkg.Files {
		if strings.HasPrefix(f.Path, "/usr/lib/systemd/system/") || strings.HasSuffix(f.Path, ".service") {
			t.Fatalf("package mode must not write a unit file: %s", f.Path)
		}
	}
	got = strings.Join(filePaths(pkg), ",")
	if !strings.HasPrefix(got, "/etc/systemd/system/smithd.service.d/50-smith-host.conf,/etc/systemd/system/smith-egress.service.d/50-smith-host.conf,") {
		t.Fatalf("package unit files = %v", filePaths(pkg))
	}
	text := commandsText(pkg)
	for _, unit := range SystemUnits {
		if !strings.Contains(text, PrimRequireExists+" /usr/lib/systemd/system/"+unit) {
			t.Fatalf("package mode must check the package's unit %s before daemon-reload:\n%s", unit, text)
		}
	}
	if strings.LastIndex(text, PrimRequireExists) > strings.Index(text, "systemctl daemon-reload") {
		t.Fatalf("the existence checks must precede daemon-reload:\n%s", text)
	}
	// The manifest lists the drop-ins as setup's files and the units as
	// enabled, and no static unit as a file.
	m := p.State.Installed
	if strings.Join(m.Units, ",") != "smithd.service,smith-egress.service,smith-nft.service" {
		t.Fatalf("units = %v", m.Units)
	}
	if _, ok := m.file("/etc/systemd/system/smithd.service.d/50-smith-host.conf"); !ok {
		t.Fatal("the drop-in must be a manifest file")
	}
	if _, ok := m.file("/usr/lib/systemd/system/smithd.service"); ok {
		t.Fatal("the package's unit must not be a manifest file")
	}
}

func TestRestartIfReplacedWatchesBinaryUnitAndDropIn(t *testing.T) {
	check := func(t *testing.T, p *Plan, bindir, unitdir string) {
		t.Helper()
		text := commandsText(findStep(t, p, "services"))
		for _, want := range []string{
			PrimRestartIfReplaced + " smithd.service " + bindir + "/smithd " + unitdir + "/smithd.service /etc/systemd/system/smithd.service.d/50-smith-host.conf",
			PrimRestartIfReplaced + " smith-egress.service " + bindir + "/smith-egress " + unitdir + "/smith-egress.service /etc/systemd/system/smith-egress.service.d/50-smith-host.conf",
		} {
			if !strings.Contains(text, want) {
				t.Errorf("services step lacks %q:\n%s", want, text)
			}
		}
	}
	check(t, buildPlan(t, refHostFacts(t), remoteAnswers()), "/usr/local/bin", "/etc/systemd/system")
	usePackagePaths(t)
	p, err := Build(packageInputs(t, refHostFacts(t), remoteAnswers()))
	if err != nil {
		t.Fatal(err)
	}
	check(t, p, "/usr/bin", "/usr/lib/systemd/system")
}

func TestUninstallRemovesDropInsAndTheirDirectoriesInTarballMode(t *testing.T) {
	un := uninstallPlan(t, false)
	units := findStep(t, un, "systemd-units")
	text := commandsText(units)
	for _, want := range []string{
		PrimRmIfSHA256 + " /etc/systemd/system/smithd.service ",
		PrimRmIfSHA256 + " /etc/systemd/system/smithd.service.d/50-smith-host.conf ",
		PrimRmIfSHA256 + " /etc/systemd/system/smith-egress.service.d/50-smith-host.conf ",
		PrimRmIfSHA256 + " /etc/systemd/system/smith-nft.service ",
		PrimRmdirIfEmpty + " /etc/systemd/system/smithd.service.d",
		PrimRmdirIfEmpty + " /etc/systemd/system/smith-egress.service.d",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("uninstall lacks %q:\n%s", want, text)
		}
	}
	// Files go before the directories that hold them.
	if strings.Index(text, PrimRmdirIfEmpty) < strings.LastIndex(text, "50-smith-host.conf "+"") {
		t.Fatalf("drop-ins must be removed before their directories:\n%s", text)
	}
	if un.Mode != paths.ModeTarball {
		t.Fatalf("uninstall plan mode = %q", un.Mode)
	}
}

func TestUninstallInPackageModeNeverTouchesThePackagesFiles(t *testing.T) {
	usePackagePaths(t)
	f := refHostFacts(t)
	install, err := Build(packageInputs(t, f, remoteAnswers()))
	if err != nil {
		t.Fatal(err)
	}
	st := install.State
	un, err := BuildUninstall(UninstallInputs{Config: config.Default(), Facts: installedFacts(t, install), State: &st, Answers: UninstallAnswers{}, Operator: "alice"})
	if err != nil {
		t.Fatal(err)
	}
	if len(un.Blockers) != 0 || un.Mode != paths.ModePackage {
		t.Fatalf("blockers=%v mode=%q", un.Blockers, un.Mode)
	}
	units := findStep(t, un, "systemd-units")
	text := commandsText(units)
	if strings.Contains(text, "/usr/lib/systemd/system") {
		t.Fatalf("a package install's units are never removed:\n%s", text)
	}
	for _, want := range []string{
		PrimRmIfSHA256 + " /etc/systemd/system/smithd.service.d/50-smith-host.conf ",
		PrimRmIfSHA256 + " /etc/systemd/system/smith-egress.service.d/50-smith-host.conf ",
		PrimRmdirIfEmpty + " /etc/systemd/system/smithd.service.d",
		"systemctl daemon-reload",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("uninstall lacks %q:\n%s", want, text)
		}
	}
	if !strings.Contains(units.Description, "belong to the package") {
		t.Fatalf("the step must say why the units stay: %s", units.Description)
	}
	// Services are still disabled: setup enabled them.
	if !strings.Contains(commandsText(findStep(t, un, "services")), "disable --now smithd.service") {
		t.Fatal("package mode uninstall must still disable the services")
	}
	// No binary removal, only the downloaded scripts.
	bins := findStep(t, un, "binaries")
	binText := commandsText(bins)
	if strings.Contains(binText, "/usr/bin/smithd") || strings.Contains(binText, "/usr/lib/smith/") {
		t.Fatalf("package binaries must not be removed:\n%s", binText)
	}
	if !strings.Contains(bins.Description, "belong to the package") {
		t.Fatalf("binaries step description: %s", bins.Description)
	}
	// A manifest that somehow lists a file under the unit directory is
	// still not acted on.
	st.Installed.Files = append(st.Installed.Files, ManifestFile{Path: "/usr/lib/systemd/system/smithd.service", SHA256: "abcd", Step: "systemd-units"})
	un, err = BuildUninstall(UninstallInputs{Config: config.Default(), Facts: installedFacts(t, install), State: &st, Answers: UninstallAnswers{}, Operator: "alice"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(commandsText(findStep(t, un, "systemd-units")), "/usr/lib/systemd/system/smithd.service") {
		t.Fatal("a manifest entry under the package's unit directory must be ignored")
	}
	if !strings.Contains(strings.Join(un.Notes, "\n"), "lies in the package's unit directory") {
		t.Fatalf("the ignored entry must be reported: %v", un.Notes)
	}
}

func TestUninstallReadsTheModeFromTheManifestNotTheBuild(t *testing.T) {
	// A manifest written before the mode existed is a tarball install and
	// its recorded files are removed as before; a package manifest read by a
	// tarball build removes only what that manifest lists.
	un := uninstallPlan(t, false)
	install := buildPlan(t, refHostFacts(t), remoteAnswers())
	st := install.State
	st.Installed.Mode = ""
	un2, err := BuildUninstall(UninstallInputs{Config: config.Default(), Facts: installedFacts(t, install), State: &st, Answers: UninstallAnswers{}, Operator: "alice"})
	if err != nil {
		t.Fatal(err)
	}
	if un2.Mode != paths.ModeTarball || !strings.Contains(commandsText(findStep(t, un2, "systemd-units")), "/etc/systemd/system/smithd.service ") {
		t.Fatalf("a mode-less manifest is a tarball install: mode=%q\n%s", un2.Mode, commandsText(findStep(t, un2, "systemd-units")))
	}
	_ = un
	st.Installed.Mode = paths.ModePackage
	un3, err := BuildUninstall(UninstallInputs{Config: config.Default(), Facts: installedFacts(t, install), State: &st, Answers: UninstallAnswers{}, Operator: "alice"})
	if err != nil {
		t.Fatal(err)
	}
	if un3.Mode != paths.ModePackage || !strings.Contains(strings.Join(un3.Notes, "\n"), "written by a package install and this is a tarball build") {
		t.Fatalf("mode mismatch must be noted: mode=%q notes=%v", un3.Mode, un3.Notes)
	}
}

func TestManifestlessUnitListStillDisablesTheDefaultUnits(t *testing.T) {
	install := buildPlan(t, refHostFacts(t), remoteAnswers())
	st := install.State
	st.Installed.Units = nil
	un, err := BuildUninstall(UninstallInputs{Config: config.Default(), Facts: installedFacts(t, install), State: &st, Answers: UninstallAnswers{}, Operator: "alice"})
	if err != nil {
		t.Fatal(err)
	}
	text := commandsText(findStep(t, un, "services"))
	for _, unit := range SystemUnits {
		if !strings.Contains(text, "disable --now "+unit) {
			t.Fatalf("fallback list must disable %s:\n%s", unit, text)
		}
	}
	if !strings.Contains(text, PrimStopUnits+" smith-ingress@*") {
		t.Fatalf("relay instances must still be stopped:\n%s", text)
	}
}

func TestRestrictToKeepsDownloadsOfTheRootlessScriptsStep(t *testing.T) {
	usePackagePaths(t)
	p, err := Build(packageInputs(t, refHostFacts(t), remoteAnswers()))
	if err != nil {
		t.Fatal(err)
	}
	m := p.State.Installed
	kept := m.restrictTo(map[string]bool{"rootless-scripts": true}, "accounts", false)
	if len(kept.Downloads) != 2 || len(kept.Packages) != 0 {
		t.Fatalf("downloads of a finished rootless-scripts step must be kept: %+v", kept)
	}
	dropped := m.restrictTo(map[string]bool{}, "rootless-scripts", false)
	if len(dropped.Downloads) != 2 {
		t.Fatalf("downloads of the failed step may exist and must be kept: %+v", dropped.Downloads)
	}
	none := m.restrictTo(map[string]bool{}, "accounts", false)
	if len(none.Downloads) != 0 {
		t.Fatalf("downloads of a step that never ran must not be recorded: %+v", none.Downloads)
	}
}

func TestBinaryDestsFollowTheBuildPaths(t *testing.T) {
	d := BinaryDests()
	if d["smithd"] != "/usr/local/bin" || d["smith-ingress"] != "/usr/local/libexec" || len(d) != 6 {
		t.Fatalf("tarball dests = %v", d)
	}
	if PathsFor(hostfacts.FamilyArch).Libexec != "/usr/local/libexec" {
		t.Fatalf("libexec = %s", PathsFor(hostfacts.FamilyArch).Libexec)
	}
	usePackagePaths(t)
	d = BinaryDests()
	if d["smith"] != "/usr/bin" || d["smith-egress"] != "/usr/bin" || d["smith-authorized-keys"] != "/usr/lib/smith" || d["smith-control-stdio"] != "/usr/lib/smith" {
		t.Fatalf("package dests = %v", d)
	}
	if binaryPath("smithd") != filepath.Join("/usr/bin", "smithd") {
		t.Fatalf("binaryPath = %s", binaryPath("smithd"))
	}
	for _, fam := range []hostfacts.Family{hostfacts.FamilyArch, hostfacts.FamilyDebian, hostfacts.FamilyFedora, hostfacts.FamilyRHEL, hostfacts.FamilySUSE} {
		if PathsFor(fam).Libexec != "/usr/lib/smith" {
			t.Fatalf("%s libexec = %s", fam, PathsFor(fam).Libexec)
		}
	}
	// The rootless scripts stay the administrator's, in both modes.
	if PathsFor(hostfacts.FamilyArch).RootlessBin != "/usr/local/libexec/docker-rootless" {
		t.Fatalf("RootlessBin = %s", PathsFor(hostfacts.FamilyArch).RootlessBin)
	}
}

func TestUninstallKeepsTheSystemBinaryDirectoriesInBothModes(t *testing.T) {
	// Downloads under a directory setup created are followed by an rmdir of
	// that directory; the build's own binary directories never are.
	un := uninstallPlan(t, false)
	text := commandsText(findStep(t, un, "binaries"))
	if !strings.Contains(text, PrimRmdirIfEmpty+" /usr/local/libexec/docker-rootless") {
		t.Fatalf("the download directory must be removed once empty:\n%s", text)
	}
	if strings.Contains(text, PrimRmdirIfEmpty+" /usr/local/bin") || strings.Contains(text, PrimRmdirIfEmpty+" /usr/local/libexec\n") {
		t.Fatalf("system directories must never be removed:\n%s", text)
	}
}

// TestUnitDirectoriesMatchDirName: the unit files and the configuration
// defaults spell the host directories out, and paths.DirName names the same
// directories for the code that builds a path from parts (ADR-0040 D2). A
// directory renamed in one place only fails here.
func TestUnitDirectoriesMatchDirName(t *testing.T) {
	units, err := RenderStaticUnits()
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range []string{"RuntimeDirectory=" + paths.DirName + "\n", "StateDirectory=" + paths.DirName + "\n"} {
		if !strings.Contains(units["smithd.service"], line) {
			t.Errorf("smithd.service lacks %q", line)
		}
	}
	// Every Smith directory a unit names under one of the four host roots is
	// the one of the constant; smith-setup and the other smith-* names are
	// siblings with their own prefix check.
	owned := regexp.MustCompile(`(/etc|/var/lib|/run|/var/log)/(smith[a-z-]*)`)
	for name, text := range units {
		for _, m := range owned.FindAllStringSubmatch(text, -1) {
			if m[2] != paths.DirName && !strings.HasPrefix(m[2], paths.DirName+"-") {
				t.Errorf("%s names %s, which is not a %s directory", name, m[0], paths.DirName)
			}
		}
		if !owned.MatchString(text) {
			t.Errorf("%s names no Smith directory at all; the pattern of this test is stale", name)
		}
	}
	def := config.Default()
	if def.Runtime.StateDir != "/var/lib/"+paths.DirName {
		t.Errorf("default state dir = %s", def.Runtime.StateDir)
	}
	if def.Runtime.ControlEndpoint != "unix:///run/"+paths.DirName+"/control.sock" {
		t.Errorf("default control endpoint = %s", def.Runtime.ControlEndpoint)
	}
	if !strings.HasPrefix(def.Egress.Allowlist, "/etc/"+paths.DirName+"/") {
		t.Errorf("default allowlist = %s", def.Egress.Allowlist)
	}
}
