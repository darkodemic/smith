package setup

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/darkodemic/smith/internal/config"
	"github.com/darkodemic/smith/internal/hostfacts"
	"github.com/darkodemic/smith/internal/ops"
)

func TestFencedRoundTripsAndRefusesHalfFences(t *testing.T) {
	original := "Port 22\nMatch User foo\n    X11Forwarding no\n"
	fenced := Fenced("Include /etc/ssh/sshd_config.d/*.conf") + original
	got, ok := StripFenced(fenced)
	if !ok || got != original {
		t.Fatalf("strip = %q ok=%v", got, ok)
	}
	// Content in front of the fence survives too.
	got, ok = StripFenced("# leading comment\n" + fenced)
	if !ok || got != "# leading comment\n"+original {
		t.Fatalf("strip with prefix = %q ok=%v", got, ok)
	}
	// No fence: unchanged and reported as such.
	if got, ok := StripFenced(original); ok || got != original {
		t.Fatalf("no fence must be a no-op: %q %v", got, ok)
	}
	// A begin marker without an end marker is never guessed at.
	half := hostfacts.SmithFenceBegin + "\nInclude x\n" + original
	if got, ok := StripFenced(half); ok || got != half {
		t.Fatalf("half fence must be left alone: %q %v", got, ok)
	}
}

func TestOrderStepsFollowsDependenciesAndRejectsCycles(t *testing.T) {
	steps := []Step{
		{ID: "c", DependsOn: []string{"b"}},
		{ID: "a"},
		{ID: "b", DependsOn: []string{"a"}},
		{ID: "d", DependsOn: []string{"a"}},
	}
	ordered, err := orderSteps(steps)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, s := range ordered {
		ids = append(ids, s.ID)
	}
	// a first; d and b keep their declaration order among themselves; c
	// after b.
	if got := strings.Join(ids, ","); got != "a,b,c,d" {
		t.Fatalf("order = %s", got)
	}
	if _, err := orderSteps([]Step{{ID: "x", DependsOn: []string{"y"}}, {ID: "y", DependsOn: []string{"x"}}}); err == nil {
		t.Fatal("a cycle must be rejected")
	}
	if _, err := orderSteps([]Step{{ID: "x", DependsOn: []string{"nope"}}}); err == nil {
		t.Fatal("an unknown dependency must be rejected")
	}
	if _, err := orderSteps([]Step{{ID: "x"}, {ID: "x"}}); err == nil {
		t.Fatal("a duplicate id must be rejected")
	}
}

func TestInstallPlanRecordsTheManifest(t *testing.T) {
	f := refHostFacts(t)
	// One account pre-exists, so the manifest must mark it reused.
	f.Accounts["smith-egress"] = hostfacts.Account{Name: "smith-egress", Exists: true, UID: 977, GID: 977}
	f.UsedUIDs = append(f.UsedUIDs, 977)
	f.UsedGIDs = append(f.UsedGIDs, 977)
	p := buildPlan(t, f, remoteAnswers())
	m := p.State.Installed
	if m == nil {
		t.Fatal("the plan must carry a manifest")
	}
	if m.Accounts["smith-runtime"] != "created" || m.Accounts["smith-egress"] != "reused" {
		t.Fatalf("account marks = %v", m.Accounts)
	}
	if m.Groups["smith-control"] != "created" || m.OperatorInGroup != "smith-control" {
		t.Fatalf("group marks = %v operator group %q", m.Groups, m.OperatorInGroup)
	}
	if !m.LingerEnabled || !m.SubIDsAdded || !m.RootlessDockerInstall || !m.SSHDEnabledBySetup {
		t.Fatalf("flags = %+v", m)
	}
	if m.SSHDDropIn != "/etc/ssh/sshd_config.d/10-smith.conf" || m.SSHDService != "sshd.service" {
		t.Fatalf("sshd record = %q %q", m.SSHDDropIn, m.SSHDService)
	}
	// smith-ingress@.service is not installed: it cannot start as written
	// and the relay is launched by smithd (ADR-0008 is still open).
	if strings.Join(m.Units, ",") != "smithd.service,smith-egress.service,smith-nft.service" {
		t.Fatalf("units = %v", m.Units)
	}
	cfgFile, ok := m.file("/etc/smith/config.yaml")
	if !ok || !cfgFile.Editable || cfgFile.SHA256 == "" {
		t.Fatalf("config record = %+v ok=%v", cfgFile, ok)
	}
	if pol, ok := m.file("/etc/smith/access-policy.json"); !ok || pol.Editable {
		t.Fatalf("policy must be a generated, non-editable file: %+v", pol)
	}
	if len(m.Binaries) != len(BinaryDests()) {
		t.Fatalf("binaries = %v", m.Binaries)
	}
	for _, b := range m.Binaries {
		if b.SHA256 != "" {
			t.Fatalf("binary checksums are filled at apply time, not in the plan: %+v", b)
		}
	}
	if len(m.Packages) == 0 {
		t.Fatal("packages must be listed so uninstall can name what it keeps")
	}
}

func TestManifestKeepsCreatedMarksAcrossARerun(t *testing.T) {
	f := refHostFacts(t)
	first := buildPlan(t, f, remoteAnswers())
	// After the first apply every account exists.
	for name, ids := range first.Allocation.Accounts {
		f.Accounts[name] = hostfacts.Account{Name: name, Exists: true, UID: ids.UID, GID: ids.GID}
		f.UsedUIDs = append(f.UsedUIDs, ids.UID)
		f.UsedGIDs = append(f.UsedGIDs, ids.GID)
	}
	f.Groups["smith-control"] = first.Allocation.Groups["smith-control"]
	prev := first.State
	second, err := Build(Inputs{Config: config.Default(), Lock: testLock(t), Facts: f, Answers: remoteAnswers(), DistDir: "/dist", DistFiles: allBinaries, Operator: "alice", Previous: &prev})
	if err != nil {
		t.Fatal(err)
	}
	m := second.State.Installed
	for _, name := range []string{"smith-runtime", "smith-gateway"} {
		if m.Accounts[name] != "created" {
			t.Fatalf("a re-run must keep %s as created, got %q", name, m.Accounts[name])
		}
	}
	if m.Groups["smith-control"] != "created" {
		t.Fatalf("group mark lost on re-run: %v", m.Groups)
	}
}

// installedFacts describes the reference host after a remote-access install: accounts
// exist with the recorded ids, sshd runs, the fence is in sshd_config.
func installedFacts(t *testing.T, p *Plan) *hostfacts.Facts {
	t.Helper()
	f := refHostFacts(t)
	for name, ids := range p.Allocation.Accounts {
		f.Accounts[name] = hostfacts.Account{Name: name, Exists: true, UID: ids.UID, GID: ids.GID, Home: "/var/lib/" + name}
	}
	f.SubUID = append(f.SubUID, hostfacts.SubIDRange{Owner: "smith-runtime", Start: p.Allocation.SubUID.Start, Count: p.Allocation.SubUID.Count})
	f.SubGID = append(f.SubGID, hostfacts.SubIDRange{Owner: "smith-runtime", Start: p.Allocation.SubGID.Start, Count: p.Allocation.SubGID.Count})
	f.SSHD.Active = hostfacts.Yes
	f.SSHD.SmithFenced = true
	f.SSHD.ConfigContent = Fenced("Include /etc/ssh/sshd_config.d/*.conf") + "Port 22\n"
	return f
}

func uninstallPlan(t *testing.T, purge bool) *Plan {
	t.Helper()
	// The sshd_config edit only happens when the Include is missing; force
	// it so the uninstall has a fenced edit to undo.
	f := refHostFacts(t)
	f.SSHD.ConfigIncludesDropIns = hostfacts.No
	f.SSHD.ConfigContent = "Port 22\n"
	install := buildPlan(t, f, remoteAnswers())
	st := install.State
	for i := range st.Installed.Binaries {
		st.Installed.Binaries[i].SHA256 = "aaaa"
	}
	un, err := BuildUninstall(UninstallInputs{Config: config.Default(), Facts: installedFacts(t, install), State: &st,
		StatePath: "/var/lib/smith/setup-state.json", Answers: UninstallAnswers{PurgeData: purge}, Operator: "alice"})
	if err != nil {
		t.Fatal(err)
	}
	return un
}

func commandsText(s Step) string {
	var b strings.Builder
	for _, c := range s.Commands {
		b.WriteString(strings.Join(c, " "))
		b.WriteString("\n")
	}
	return b.String()
}

func TestUninstallPlanWithoutPurgeKeepsDataAndTheRuntimeAccount(t *testing.T) {
	un := uninstallPlan(t, false)
	if un.Kind != PlanUninstall || len(un.Blockers) != 0 {
		t.Fatalf("kind=%q blockers=%v", un.Kind, un.Blockers)
	}
	ids := stepIDs(un)
	pos := map[string]int{}
	for i, id := range ids {
		pos[id] = i
	}
	for _, id := range []string{"sandboxes", "services", "nftables", "sshd", "rootless-docker", "runtime-processes", "systemd-units", "linger", "subids", "directories", "accounts", "binaries", "state", "client"} {
		if _, ok := pos[id]; !ok {
			t.Fatalf("step %s missing from %v", id, ids)
		}
	}
	if _, ok := pos["purge"]; ok {
		t.Fatal("no purge step without the data decision")
	}
	// The graph, not a list, fixes the order.
	for _, edge := range [][2]string{{"sandboxes", "services"}, {"services", "rootless-docker"}, {"rootless-docker", "runtime-processes"},
		{"runtime-processes", "linger"}, {"linger", "subids"}, {"subids", "accounts"}, {"directories", "accounts"}, {"systemd-units", "binaries"},
		{"accounts", "state"}, {"binaries", "state"}, {"sshd", "state"}, {"state", "client"}} {
		if pos[edge[0]] >= pos[edge[1]] {
			t.Fatalf("%s must run before %s: %v", edge[0], edge[1], ids)
		}
	}
	acct := findStep(t, un, "accounts")
	text := commandsText(acct)
	if strings.Contains(text, "userdel smith-runtime") || strings.Contains(text, "userdel -r") {
		t.Fatalf("the runtime account holds the data and must stay without a purge:\n%s", text)
	}
	if !strings.Contains(text, "userdel smith-gateway") || !strings.Contains(text, "groupdel smith-control") {
		t.Fatalf("created accounts and the control group must go:\n%s", text)
	}
	if !strings.Contains(acct.Description, "smith-runtime is kept") {
		t.Fatalf("the plan must say why the runtime account stays: %s", acct.Description)
	}
	dirs := findStep(t, un, "directories")
	if !strings.Contains(dirs.Description, "config.yaml") || strings.Contains(commandsText(dirs), "config.yaml") {
		t.Fatalf("the editable configuration is kept and named, not removed:\n%s\n%s", dirs.Description, commandsText(dirs))
	}
	// Generated files are removed only while their checksum matches.
	if !strings.Contains(commandsText(dirs), "access-policy.json") || !strings.Contains(commandsText(dirs), PrimRmIfSHA256) {
		t.Fatalf("generated files must be removed under a checksum guard:\n%s", commandsText(dirs))
	}
	// sshd: the fenced block is stripped, nothing else.
	ssh := findStep(t, un, "sshd")
	if len(ssh.Files) != 1 || ssh.Files[0].Path != "/etc/ssh/sshd_config" || ssh.Files[0].Content != "Port 22\n" {
		t.Fatalf("sshd_config must be restored to its pre-setup content: %+v", ssh.Files)
	}
	if !strings.Contains(commandsText(ssh), "disable --now sshd.service") {
		t.Fatalf("sshd enabled by setup must be disabled again:\n%s", commandsText(ssh))
	}
	// Binaries go under a checksum guard; packages are only named.
	bins := findStep(t, un, "binaries")
	if !strings.Contains(commandsText(bins), "/usr/local/bin/smithd") || !strings.Contains(commandsText(bins), "aaaa") {
		t.Fatalf("binaries must be removed by recorded checksum:\n%s", commandsText(bins))
	}
	if !strings.Contains(commandsText(bins), PrimRmIfSHA256) {
		t.Fatal("binary removal must be checksum guarded")
	}
	// No plan command goes through a shell.
	for _, s := range un.Steps {
		for _, c := range s.Commands {
			if c[0] == "sh" || c[0] == "bash" {
				t.Fatalf("uninstall step %s runs a shell: %v", s.ID, c)
			}
		}
	}
	joined := strings.Join(un.Notes, "\n")
	if !strings.Contains(joined, "packages installed by setup and kept") || !strings.Contains(joined, "sandbox data is kept") {
		t.Fatalf("notes must name kept packages and kept data: %s", joined)
	}
	// The state file is copied aside before it is removed, and removed last
	// among the root steps.
	state := findStep(t, un, "state")
	if !strings.Contains(commandsText(state), uninstallBackup) || !strings.Contains(commandsText(state), "rm -f -- /var/lib/smith/setup-state.json") {
		t.Fatalf("state step = %s", commandsText(state))
	}
	for _, s := range un.Steps {
		if s.RequiresRoot && s.ID != "state" && pos[s.ID] > pos["state"] {
			t.Fatalf("root step %s runs after state", s.ID)
		}
	}
}

func TestUninstallPlanWithPurgeDeletesDataLast(t *testing.T) {
	un := uninstallPlan(t, true)
	ids := stepIDs(un)
	if ids[len(ids)-1] != "client" || ids[len(ids)-2] != "purge" {
		t.Fatalf("purge must be the last root step: %v", ids)
	}
	purge := findStep(t, un, "purge")
	text := commandsText(purge)
	for _, want := range []string{"userdel -r smith-runtime", "rm -rf -- /var/lib/smith", "rm -rf -- /etc/smith"} {
		if !strings.Contains(text, want) {
			t.Fatalf("purge lacks %q:\n%s", want, text)
		}
	}
	acct := findStep(t, un, "accounts")
	if strings.Contains(commandsText(acct), "smith-runtime") {
		t.Fatalf("the runtime account is removed by purge, not by accounts:\n%s", commandsText(acct))
	}
	if un.Uninstall == nil || !un.Uninstall.PurgeData {
		t.Fatal("the data decision must be part of the plan")
	}
	if a, b := uninstallPlanHash(t, false), uninstallPlanHash(t, true); a == b {
		t.Fatal("the data decision must change the plan hash")
	}
}

func uninstallPlanHash(t *testing.T, purge bool) string {
	t.Helper()
	return uninstallPlan(t, purge).Hash()
}

func TestUninstallNeverDeletesWhatItDidNotCreate(t *testing.T) {
	install := buildPlan(t, refHostFacts(t), remoteAnswers())
	st := install.State
	st.Installed.Accounts["smith-gateway"] = "reused"
	f := installedFacts(t, install)
	// The egress account was replaced by something else with another uid.
	f.Accounts["smith-egress"] = hostfacts.Account{Name: "smith-egress", Exists: true, UID: 4242, GID: 4242}
	un, err := BuildUninstall(UninstallInputs{Config: config.Default(), Facts: f, State: &st, Answers: UninstallAnswers{}})
	if err != nil {
		t.Fatal(err)
	}
	text := commandsText(findStep(t, un, "accounts"))
	if strings.Contains(text, "userdel smith-gateway") {
		t.Fatalf("a reused account must not be deleted:\n%s", text)
	}
	if strings.Contains(text, "userdel smith-egress") {
		t.Fatalf("an account whose uid changed must not be deleted:\n%s", text)
	}
	if !strings.Contains(strings.Join(un.Notes, "\n"), "smith-egress has uid 4242") {
		t.Fatalf("the uid mismatch must be reported: %v", un.Notes)
	}
}

func TestUninstallRefusesForeignOrManifestlessState(t *testing.T) {
	install := buildPlan(t, refHostFacts(t), remoteAnswers())
	st := install.State
	st.Installed = nil
	un, err := BuildUninstall(UninstallInputs{Facts: refHostFacts(t), State: &st})
	if err != nil || len(un.Blockers) == 0 || !strings.Contains(un.Blockers[0], "no install manifest") {
		t.Fatalf("manifestless state must block: err=%v blockers=%v", err, un.Blockers)
	}
	st = install.State
	st.HostID = "someone-else"
	un, err = BuildUninstall(UninstallInputs{Facts: refHostFacts(t), State: &st})
	if err != nil || len(un.Blockers) == 0 || !strings.Contains(un.Blockers[0], "another host") {
		t.Fatalf("foreign state must block: err=%v blockers=%v", err, un.Blockers)
	}
}

func TestUninstallLeavesAnUnfencedSSHDConfigAlone(t *testing.T) {
	f := refHostFacts(t)
	f.SSHD.ConfigIncludesDropIns = hostfacts.No
	f.SSHD.ConfigContent = "Port 22\n"
	install := buildPlan(t, f, remoteAnswers())
	st := install.State
	live := installedFacts(t, install)
	// The operator removed the fence by hand; only the drop-in is left.
	live.SSHD.SmithFenced = false
	live.SSHD.ConfigContent = "Port 22\n"
	un, err := BuildUninstall(UninstallInputs{Config: config.Default(), Facts: live, State: &st})
	if err != nil {
		t.Fatal(err)
	}
	ssh := findStep(t, un, "sshd")
	if len(ssh.Files) != 0 {
		t.Fatalf("sshd_config without a fence must not be rewritten: %+v", ssh.Files)
	}
	if !strings.Contains(strings.Join(un.Notes, "\n"), "no smith fence now") {
		t.Fatalf("the plan must say the file was left alone: %v", un.Notes)
	}
	// A half fence blocks instead of guessing.
	live.SSHD.SmithFenced = true
	live.SSHD.ConfigContent = hostfacts.SmithFenceBegin + "\nInclude x\nPort 22\n"
	un, _ = BuildUninstall(UninstallInputs{Config: config.Default(), Facts: live, State: &st})
	if len(un.Blockers) == 0 || !strings.Contains(un.Blockers[0], "without an end marker") {
		t.Fatalf("a half fence must block: %v", un.Blockers)
	}
}

func TestApplyUninstallRunsStepsAndNeverWritesState(t *testing.T) {
	un := uninstallPlan(t, false)
	fa := &fakeApply{euid: 0}
	rep, err := fa.applier().Apply(context.Background(), un, un.Hash())
	if err != nil || !rep.Completed {
		t.Fatalf("Apply: %v %+v", err, rep)
	}
	if fa.state != nil {
		t.Fatal("an uninstall must not write a setup-state")
	}
	if len(fa.files) != 1 || fa.files[0].Path != "/etc/ssh/sshd_config" {
		t.Fatalf("the only file written is the restored sshd_config: %+v", fa.files)
	}
	var sawStateRm bool
	for _, r := range fa.runs {
		if strings.Join(r, " ") == "rm -f -- /var/lib/smith/setup-state.json" {
			sawStateRm = true
		}
	}
	if !sawStateRm {
		t.Fatal("the state file must be removed by a command, not by WriteState")
	}
	if len(fa.copied) != 1 || fa.copied[0][1] != uninstallBackup {
		t.Fatalf("the state must be copied aside first: %v", fa.copied)
	}
	// The fake reports every file as present with checksum "aaaa": the
	// binaries (recorded with that checksum) are removed, the generated
	// files (other checksums) are kept.
	var removedBinary, removedPolicy bool
	for _, p := range fa.removed {
		if p == "/usr/local/bin/smithd" {
			removedBinary = true
		}
		if p == "/etc/smith/access-policy.json" {
			removedPolicy = true
		}
	}
	if !removedBinary || removedPolicy {
		t.Fatalf("checksum guard misbehaved: removed=%v", fa.removed)
	}
	for _, r := range rep.Results {
		if r.ID == "client" && r.Status != "deferred" {
			t.Fatalf("the operator step is deferred, got %s", r.Status)
		}
	}
	// Non-root is refused with the uninstall remediation.
	fa = &fakeApply{euid: 1000}
	if _, err := fa.applier().Apply(context.Background(), un, un.Hash()); ops.CategoryOf(err) != ops.CategoryUnauthorized || !strings.Contains(err.Error(), "uninstall --apply --approved") {
		t.Fatalf("non-root uninstall: %v", err)
	}
}

func TestApplyInstallCompletesBinaryChecksums(t *testing.T) {
	p := buildPlan(t, refHostFacts(t), remoteAnswers())
	p.Blockers = nil
	fa := &fakeApply{euid: 0}
	ap := fa.applier()
	ap.HashFile = func(path string) (string, error) { return "sum-of-" + path, nil }
	if _, err := ap.Apply(context.Background(), p, p.Hash()); err != nil {
		t.Fatal(err)
	}
	if fa.state == nil || fa.state.Installed == nil {
		t.Fatal("state must carry the manifest")
	}
	for _, b := range fa.state.Installed.Binaries {
		if b.SHA256 != "sum-of-"+b.Path {
			t.Fatalf("binary checksum not completed: %+v", b)
		}
	}
}

func TestAskSkipsHerdrWhenTheInstalledClientMatchesThePin(t *testing.T) {
	f := refHostFacts(t) // herdr 0.8.2 present
	lock := testLock(t)  // pins herdr 0.8.2
	// Only two confirms are consumed: remote access and nothing for herdr.
	p := &scriptedPrompter{confirms: []bool{false}, selects: []int{0}}
	a, err := Ask(p, f, lock, Answers{})
	if err != nil {
		t.Fatal(err)
	}
	if a.InstallHerdr || a.HerdrPinned {
		t.Fatalf("a matching client must not be reinstalled: %+v", a)
	}
	plan := buildPlan(t, f, a)
	if !strings.Contains(strings.Join(plan.Notes, "\n"), "herdr 0.8.2 is already installed") {
		t.Fatalf("the plan must say why the installer step is absent: %v", plan.Notes)
	}
	// A mismatched client is offered the pinned release, not `latest`.
	f.Tools["herdr"] = hostfacts.Tool{Name: "herdr", Present: true, Version: "0.7.0"}
	p = &scriptedPrompter{confirms: []bool{false, true}, selects: []int{0}}
	a, err = Ask(p, f, lock, Answers{})
	if err != nil {
		t.Fatal(err)
	}
	if !a.InstallHerdr || !a.HerdrPinned {
		t.Fatalf("a mismatched client must be replaced by the pinned release: %+v", a)
	}
	// A different client that attaches across versions is left alone
	// (ADR-0027 D1): with the image at 0.9.3, a 0.9.5 client needs nothing.
	newer := testLock(t)
	h := newer.Components["herdr"]
	h.Version = "0.9.3"
	newer.Components["herdr"] = h
	f.Tools["herdr"] = hostfacts.Tool{Name: "herdr", Present: true, Version: "0.9.5"}
	p = &scriptedPrompter{confirms: []bool{false}, selects: []int{0}}
	a, err = Ask(p, f, newer, Answers{})
	if err != nil || a.InstallHerdr || a.HerdrPinned {
		t.Fatalf("a compatible client must not be replaced: %+v %v", a, err)
	}
	// Without a lock the version cannot be compared, so the question is asked
	// and a yes means the installer, not a pinned download.
	p = &scriptedPrompter{confirms: []bool{false, true}, selects: []int{0}}
	a, err = Ask(p, f, nil, Answers{})
	if err != nil || !a.InstallHerdr || a.HerdrPinned {
		t.Fatalf("no lock: %+v %v", a, err)
	}
}

func TestSSHDStepGeneratesHostKeysBeforeTesting(t *testing.T) {
	p := buildPlan(t, refHostFacts(t), remoteAnswers())
	ssh := findStep(t, p, "sshd")
	keygen, test := -1, -1
	for i, c := range ssh.Commands {
		switch strings.Join(c, " ") {
		case "ssh-keygen -A":
			keygen = i
		case "sshd -t":
			test = i
		}
	}
	if keygen < 0 || test < 0 || keygen > test {
		t.Fatalf("ssh-keygen -A must run before sshd -t: %v", ssh.Commands)
	}
}

func TestApplyRecordsAPartialStateWhenAStepFails(t *testing.T) {
	p := buildPlan(t, refHostFacts(t), remoteAnswers())
	p.Blockers = nil
	fa := &fakeApply{euid: 0, failOn: "sshd -t"}
	rep, err := fa.applier().Apply(context.Background(), p, p.Hash())
	if err == nil || rep.Completed {
		t.Fatal("the apply must fail at sshd")
	}
	if fa.state == nil || !fa.state.Partial || fa.state.FailedStep != "sshd" || rep.PartialState == "" {
		t.Fatalf("a failed apply must record a partial state: %+v report=%+v", fa.state, rep)
	}
	m := fa.state.Installed
	if m == nil {
		t.Fatal("partial state must carry the manifest of what was done")
	}
	if m.Accounts["smith-runtime"] != "created" || !m.SubIDsAdded || !m.LingerEnabled || !m.RootlessDockerInstall || len(m.Units) != 3 {
		t.Fatalf("completed steps must be in the manifest: %+v", m)
	}
	// The sshd step wrote its drop-in before sshd -t failed and then put it
	// back (RevertFilesOnFailure): a drop-in sshd rejects must not stay on
	// disk for the next sshd restart to fail on, so it is not recorded
	// either; the enable never ran, so that flag is not.
	if _, ok := m.file("/etc/ssh/sshd_config.d/10-smith.conf"); ok {
		t.Fatalf("a reverted file must not be recorded: %+v", m.Files)
	}
	if !slices.Contains(fa.removed, "/etc/ssh/sshd_config.d/10-smith.conf") {
		t.Fatalf("the drop-in must be removed again when sshd -t fails: %v", fa.removed)
	}
	if m.SSHDEnabledBySetup {
		t.Fatal("a flag of the failed step must not be recorded")
	}
	for _, f := range m.Files {
		if f.Step == "services" || f.Step == "state" {
			t.Fatalf("files of steps that never ran must not be recorded: %+v", f)
		}
	}
	// The remediation points at a re-run, and the failed step's output is in
	// the report for the CLI to show.
	if !strings.Contains(err.Error(), "re-run") {
		t.Fatalf("remediation = %v", err)
	}
	var failed *StepResult
	for i := range rep.Results {
		if rep.Results[i].Status == "failed" {
			failed = &rep.Results[i]
		}
	}
	if failed == nil || !strings.Contains(failed.Output, "sshd -t") {
		t.Fatalf("the failed step must carry its output: %+v", failed)
	}
	// Uninstall from the partial state removes exactly what it recorded.
	f := installedFacts(t, p)
	f.SSHD.Active = hostfacts.No
	un, err := BuildUninstall(UninstallInputs{Config: config.Default(), Facts: f, State: fa.state})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(un.Notes, "\n"), "partial") {
		t.Fatalf("the uninstall plan must say the state is partial: %v", un.Notes)
	}
	// The reverted drop-in left nothing of the sshd step on the host, so the
	// uninstall has no sshd step at all; it must certainly not disable sshd,
	// which the failed apply never enabled.
	for _, st := range un.Steps {
		if st.ID == "sshd" {
			t.Fatalf("nothing of the sshd step was left on the host, yet uninstall plans one:\n%s", commandsText(st))
		}
	}
}

func TestAccountsWithTheSetupStampAreSetupsOwnWithoutAState(t *testing.T) {
	f := refHostFacts(t)
	f.Accounts["smith-runtime"] = hostfacts.Account{Name: "smith-runtime", Exists: true, UID: 956, GID: 956, Comment: hostfacts.SetupCommentPrefix + "runtime"}
	f.Accounts["smith-egress"] = hostfacts.Account{Name: "smith-egress", Exists: true, UID: 952, GID: 952, Comment: "someone else's proxy"}
	f.UsedUIDs = append(f.UsedUIDs, 956, 952)
	f.UsedGIDs = append(f.UsedGIDs, 956, 952)
	p := buildPlan(t, f, remoteAnswers())
	m := p.State.Installed
	if m.Accounts["smith-runtime"] != "created" {
		t.Fatalf("a stamped account is setup's own: %v", m.Accounts)
	}
	if m.Accounts["smith-egress"] != "reused" {
		t.Fatalf("an unstamped account is reused: %v", m.Accounts)
	}
	if !strings.Contains(strings.Join(p.Notes, "\n"), "carries the setup stamp") {
		t.Fatalf("the plan must explain the mark: %v", p.Notes)
	}
}

func TestAccountsAndDirectoriesLetTheHelperAccountsReachTheirFiles(t *testing.T) {
	p := buildPlan(t, refHostFacts(t), remoteAnswers())
	acc := commandsText(findStep(t, p, "accounts"))
	// The relay account opens the 0660 control socket, so it needs the group;
	// its role is still decided by uid in the authorizer.
	if !strings.Contains(acc, "usermod -aG smith-control smith-operator") || !strings.Contains(acc, "usermod -aG smith-control alice") {
		t.Fatalf("both the operator and the relay account must join smith-control:\n%s", acc)
	}
	dirs := commandsText(findStep(t, p, "directories"))
	// smith-access must traverse the state dir to the access manifest, so the
	// parent is 0751; the access dir itself stays group-restricted.
	// The account-owned directories go through @install-dir, never through
	// `install -d`, which would follow a link the account planted there.
	if !strings.Contains(dirs, PrimInstallDir+" /var/lib/smith 0751 smith-runtime smith-control\n") {
		t.Fatalf("state dir must be traversable:\n%s", dirs)
	}
	if !strings.Contains(dirs, PrimInstallDir+" /var/lib/smith/access 0750 smith-runtime smith-access") {
		t.Fatalf("access dir must stay restricted to smith-access:\n%s", dirs)
	}
	if strings.Contains(dirs, "install -d -m 0751 -o smith-runtime") || strings.Contains(dirs, "install -d -m 0700 -o smith-runtime") || strings.Contains(dirs, "install -d -m 0750 -o smith-runtime") {
		t.Fatalf("no account-owned directory may be made with install -d:\n%s", dirs)
	}
	if !strings.Contains(dirs, "install -d -m 0755 -o root -g root /var/lib/smith-setup\n") {
		t.Fatalf("the setup-state directory must be root's own:\n%s", dirs)
	}
	unit := ""
	for _, f := range findStep(t, p, "systemd-units").Files {
		if strings.HasSuffix(f.Path, "/smithd.service") {
			unit = f.Content
		}
	}
	if !strings.Contains(unit, "RuntimeDirectoryMode=0751") || !strings.Contains(unit, "StateDirectoryMode=0751") {
		t.Fatalf("the unit must keep the same traversable modes:\n%s", unit)
	}
}

func TestAsUserCommandsUseSystemdRunAndStepsVerifyTheirResult(t *testing.T) {
	p := buildPlan(t, refHostFacts(t), remoteAnswers())
	docker := findStep(t, p, "rootless-docker")
	// machinectl shell drops the exit status; systemd-run in the user manager
	// propagates it and provides XDG_RUNTIME_DIR and the session bus.
	for _, c := range docker.Commands {
		if strings.HasPrefix(c[0], "@") {
			continue
		}
		if c[0] == "machinectl" {
			t.Fatalf("machinectl must not be used to run as the runtime account: %v", c)
		}
		if c[0] == "systemd-run" && (c[1] != "--machine=smith-runtime@.host" || c[2] != "--user" || !strings.Contains(strings.Join(c, " "), "--wait")) {
			t.Fatalf("systemd-run shape: %v", c)
		}
	}
	last := docker.Commands[len(docker.Commands)-1]
	uid := p.Allocation.Accounts["smith-runtime"].UID
	if last[0] != PrimRequireExists || last[1] != "/run/user/"+itoa(uid)+"/docker.sock" {
		t.Fatalf("the docker step must verify the socket appeared: %v", last)
	}
	services := commandsText(findStep(t, p, "services"))
	if !strings.Contains(services, "reload-or-restart smith-nft.service") || !strings.Contains(services, PrimRequireActive+" smith-nft.service smith-egress.service smithd.service") {
		t.Fatalf("services must reload the rules and verify the units:\n%s", services)
	}
}

func TestSubordinateRangeIsReusedOnRerun(t *testing.T) {
	f := refHostFacts(t)
	f.Accounts["smith-runtime"] = hostfacts.Account{Name: "smith-runtime", Exists: true, UID: 956, GID: 956, Comment: hostfacts.SetupCommentPrefix + "runtime"}
	f.UsedUIDs = append(f.UsedUIDs, 956)
	f.UsedGIDs = append(f.UsedGIDs, 956)
	f.SubUID = append(f.SubUID, hostfacts.SubIDRange{Owner: "smith-runtime", Start: 165536, Count: 65536})
	f.SubGID = append(f.SubGID, hostfacts.SubIDRange{Owner: "smith-runtime", Start: 165536, Count: 65536})
	p := buildPlan(t, f, remoteAnswers())
	if p.Allocation.SubUID.Start != 165536 || p.Allocation.SubGID.Start != 165536 {
		t.Fatalf("an existing range must be reused, got %+v", p.Allocation.SubUID)
	}
	sub := findStep(t, p, "subids")
	if len(sub.Commands) != 0 || !strings.Contains(sub.Description, "already holds") {
		t.Fatalf("no usermod when the range exists: %+v", sub)
	}
	// The stamped account is setup's, so its range is too and uninstall
	// will release it.
	if !p.State.Installed.SubIDsAdded {
		t.Fatal("the range of a setup-created account is setup's to release")
	}
}

func TestPlanHashCoversStepsNotNotesOrDerivedState(t *testing.T) {
	p1 := buildPlan(t, refHostFacts(t), remoteAnswers())
	p2 := buildPlan(t, refHostFacts(t), remoteAnswers())
	p2.Notes = append(p2.Notes, "herdr 0.8.2 is on the operator's PATH but not on root's")
	p2.State.Installed.Accounts["smith-runtime"] = "reused"
	if p1.Hash() != p2.Hash() {
		t.Fatal("notes and derived state must not move the hash between review and apply")
	}
	p2.Steps[0].Commands = append(p2.Steps[0].Commands, []string{"true"})
	if p1.Hash() == p2.Hash() {
		t.Fatal("a changed command must move the hash")
	}
}

func TestGroupLeftBehindByAFailedUseraddIsReused(t *testing.T) {
	f := refHostFacts(t)
	f.Groups["smith-egress"] = 977
	f.UsedGIDs = append(f.UsedGIDs, 977)
	p := buildPlan(t, f, remoteAnswers())
	acc := commandsText(findStep(t, p, "accounts"))
	if strings.Contains(acc, "groupadd --system --gid 977 smith-egress") || strings.Contains(acc, "groupadd --system --gid "+itoa(p.Allocation.Accounts["smith-egress"].UID)+" smith-egress") {
		t.Fatalf("the existing group must not be created again:\n%s", acc)
	}
	if !strings.Contains(acc, "--gid 977 ") || !strings.Contains(acc, " smith-egress\n") {
		t.Fatalf("useradd must use the existing group's gid:\n%s", acc)
	}
	if p.State.Installed.Groups["smith-egress"] != "reused" || p.State.Installed.Accounts["smith-egress"] != "created" {
		t.Fatalf("marks = %v / %v", p.State.Installed.Groups, p.State.Installed.Accounts)
	}
}

// TestUninstallLeavesAReusedControlGroupWithoutSetupsMembers is the first
// dogfooding finding of T-0007 (T-0030): with a control group that existed
// before setup, the accounts step deleted smith-operator and then ran
// gpasswd -d smith-operator smith-control, which fails because userdel had
// already dropped the membership, and the uninstall stopped there. The
// members setup added leave the group before any account is deleted, and
// only while they are members; the group itself stays.
func TestUninstallLeavesAReusedControlGroupWithoutSetupsMembers(t *testing.T) {
	f := refHostFacts(t)
	f.Groups["smith-control"] = 960
	f.UsedGIDs = append(f.UsedGIDs, 960)
	install := buildPlan(t, f, remoteAnswers())
	if install.State.Installed.Groups["smith-control"] != "reused" {
		t.Fatalf("group marks = %v", install.State.Installed.Groups)
	}
	st := install.State
	facts := installedFacts(t, install)
	facts.Groups["smith-control"] = 960
	un, err := BuildUninstall(UninstallInputs{Config: config.Default(), Facts: facts, State: &st,
		StatePath: "/var/lib/smith/setup-state.json", Answers: UninstallAnswers{}, Operator: "alice"})
	if err != nil {
		t.Fatal(err)
	}
	text := commandsText(findStep(t, un, "accounts"))
	del := strings.Index(text, "userdel smith-operator")
	if del < 0 {
		t.Fatalf("the relay account setup created must go:\n%s", text)
	}
	for _, member := range []string{"alice", "smith-operator"} {
		guard := PrimIfMember + " " + member + " smith-control -- gpasswd -d " + member + " smith-control\n"
		at := strings.Index(text, guard)
		if at < 0 {
			t.Fatalf("%s must leave the reused group under a membership guard:\n%s", member, text)
		}
		if at > del {
			t.Fatalf("%s must leave the group before any account is deleted:\n%s", member, text)
		}
	}
	if strings.Contains(text, "groupdel smith-control") {
		t.Fatalf("a group that existed before setup stays:\n%s", text)
	}
}

// TestUninstallRunsTheRootlessDockerToolOnlyInsideALiveUserManager is the
// second dogfooding finding of T-0007 (T-0031): a re-run of the uninstall
// after one that had already ended the runtime account's user manager
// failed in the rootless-docker step with "Transport endpoint is not
// connected", because the setup tool runs through systemd-run --user. The
// tool now runs only while the manager is active, under the tool's own
// existence guard.
func TestUninstallRunsTheRootlessDockerToolOnlyInsideALiveUserManager(t *testing.T) {
	un := uninstallPlan(t, false)
	docker := findStep(t, un, "rootless-docker")
	tool := docker.Commands[0]
	text := strings.Join(tool, " ")
	if tool[0] != PrimIfExists || !strings.HasSuffix(tool[1], "dockerd-rootless-setuptool.sh") {
		t.Fatalf("the tool's own existence stays the outer guard: %s", text)
	}
	if !strings.Contains(text, " -- "+PrimIfActive+" user@") || !strings.Contains(text, ".service -- systemd-run --machine=smith-runtime@.host --user ") {
		t.Fatalf("the tool must run only inside an active user manager:\n%s", text)
	}
	if !strings.HasSuffix(text, " uninstall") {
		t.Fatalf("the guarded argv is the tool's uninstall: %s", text)
	}
}

func TestAllowUsersSurvivesAReapplyAfterSetupEnabledSSHD(t *testing.T) {
	first := buildPlan(t, refHostFacts(t), remoteAnswers())
	if !first.State.Installed.SSHDEnabledBySetup {
		t.Fatal("the first apply on an inactive sshd enables it")
	}
	// Second run: sshd is active now, because the first apply started it.
	f := refHostFacts(t)
	f.SSHD.Active = hostfacts.Yes
	prev := first.State
	second, err := Build(Inputs{Config: config.Default(), Lock: testLock(t), Facts: f, Answers: remoteAnswers(), Operator: "alice", DistDir: "/opt/dist", DistFiles: allBinaries, Previous: &prev})
	if err != nil {
		t.Fatal(err)
	}
	ssh := findStep(t, second, "sshd")
	dropin := ssh.Files[len(ssh.Files)-1].Content
	if !strings.Contains(dropin, "AllowUsers smith-gateway smith-operator") || !strings.Contains(dropin, "PasswordAuthentication no") {
		t.Fatalf("the login restriction must survive the re-apply:\n%s", dropin)
	}
	if !second.State.Installed.SSHDEnabledBySetup {
		t.Fatal("the manifest must keep recording that setup enabled sshd")
	}
	// Without the previous state, an active sshd is treated as the
	// operator's own and left alone: that is the other, older, decision.
	third := buildPlan(t, f, remoteAnswers())
	if strings.Contains(findStep(t, third, "sshd").Files[len(findStep(t, third, "sshd").Files)-1].Content, "AllowUsers") {
		t.Fatal("an already active sshd with no record of setup enabling it is not restricted")
	}
}

func TestRestrictToKeepsDownloadsOfAFailedPackagesStep(t *testing.T) {
	m := &Manifest{Downloads: []ManifestFile{{Path: "/usr/local/libexec/docker-rootless/dockerd-rootless.sh", Step: "packages"}}, Packages: []string{"docker"},
		Accounts: map[string]string{}, Groups: map[string]string{}}
	cp := m.restrictTo(map[string]bool{}, "packages", false)
	if len(cp.Downloads) != 1 {
		t.Fatalf("downloads of the failed packages step were placed before the install command and must be recorded: %+v", cp)
	}
	if len(cp.Packages) != 0 {
		t.Fatal("packages were not installed when the step failed")
	}
	cp = m.restrictTo(map[string]bool{}, "binaries", false)
	if len(cp.Downloads) != 0 {
		t.Fatal("a packages step that never ran left no downloads")
	}
}

func TestSSHRestrictionRulesetIsIdempotent(t *testing.T) {
	rules := renderSSHRestriction("eno2", 22)
	if !strings.HasPrefix(strings.TrimSpace(strings.SplitN(strings.TrimSpace(rules), "\n", 2)[1]), "destroy table inet smith_ssh") {
		t.Fatalf("the ssh table must be destroyed before it is declared, or a reload duplicates its rules:\n%s", rules)
	}
}

func TestRequirePrimitivesFailLoudly(t *testing.T) {
	ctx := context.Background()
	var out strings.Builder
	a, _ := primApplier(nil, nil)
	if err := a.primitive(ctx, []string{PrimRequireExists, "/run/user/956/missing.sock"}, &out); err == nil {
		t.Fatal("a missing required path must fail the step")
	}
	if err := a.primitive(ctx, []string{PrimRequireExists, "/run/user/956/docker.sock"}, &out); err != nil {
		t.Fatal(err)
	}
	a, runs := primApplier(map[string]string{"systemctl is-active smithd.service": "failed\n", "systemctl status --no-pager -n 20 smithd.service": "smithd.service: failed (Result: exit-code)\n"}, nil)
	a.Sleep = func(time.Duration) {}
	err := a.primitive(ctx, []string{PrimRequireActive, "smithd.service"}, &out)
	if err == nil || !strings.Contains(err.Error(), `"failed"`) {
		t.Fatalf("an inactive unit must fail the step: %v", err)
	}
	if !strings.Contains(out.String(), "Result: exit-code") {
		t.Fatalf("the unit status must be shown: %s", out.String())
	}
	if n := strings.Count(joinedRuns(runs), "systemctl is-active smithd.service"); n != 3 {
		t.Fatalf("is-active must be retried three times, got %d", n)
	}
	a, _ = primApplier(map[string]string{"systemctl is-active smithd.service": "active\n"}, nil)
	if err := a.primitive(ctx, []string{PrimRequireActive, "smithd.service"}, &out); err != nil {
		t.Fatal(err)
	}
}
