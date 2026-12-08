package setup

import (
	"fmt"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/darkodemic/smith/internal/config"
	"github.com/darkodemic/smith/internal/hostfacts"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/paths"
)

// Plan kinds. The zero value is an install plan so that plans recorded before
// the field existed keep their meaning.
const (
	PlanInstall   = ""
	PlanUninstall = "uninstall"
)

// UninstallAnswers are the operator's choices for an uninstall. They are part
// of the plan, so the approved hash covers the data decision.
type UninstallAnswers struct {
	// PurgeData deletes sandbox data as the last step: the rootless Docker
	// data root of the runtime account (every volume and image), the state
	// directory (registry, identities, secret store, configuration
	// revisions, backups) and the configuration directory.
	PurgeData bool `json:"purge_data"`
}

// UninstallInputs is everything BuildUninstall needs.
type UninstallInputs struct {
	Config    *config.Config
	Facts     *hostfacts.Facts
	State     *State
	StatePath string
	Answers   UninstallAnswers
	Operator  string
}

// uninstallBackup is where the state file is copied before it is removed, so
// that the uninstall report stays verifiable after the fact. The name is
// fixed: a timestamp would change the plan hash between review and apply.
const uninstallBackup = "/var/lib/smith-uninstall-state.json"

// BuildUninstall renders the plan that removes what setup installed. It is
// pure: no filesystem or network access. Every step is idempotent and
// tolerant of parts that are already gone, and the steps carry explicit
// dependencies that fix their order (ADR-0014).
func BuildUninstall(in UninstallInputs) (*Plan, error) {
	if in.Facts == nil || in.State == nil {
		return nil, ops.New(ops.CategoryInvalidInput, "uninstall needs host facts and the setup-state")
	}
	f, st := in.Facts, in.State
	cfg := in.Config
	if cfg == nil {
		cfg = config.Default()
	}
	if in.StatePath == "" {
		in.StatePath = DefaultStatePath
	}
	p := &Plan{Version: 1, Kind: PlanUninstall, HostID: st.HostID, Family: st.Family, Uninstall: &in.Answers,
		Allocation: IDAllocation{Accounts: st.Accounts, Groups: st.Groups, SubUID: st.SubUID, SubGID: st.SubGID}}
	note := func(format string, args ...any) { p.Notes = append(p.Notes, fmt.Sprintf(format, args...)) }
	block := func(format string, args ...any) { p.Blockers = append(p.Blockers, fmt.Sprintf(format, args...)) }

	if f.MachineID != "" && HostID(f.MachineID) != st.HostID {
		block("the setup-state belongs to another host (machine-id differs); refusing to remove anything based on it")
	}
	if st.Partial {
		note("the setup-state is partial: the install stopped at step %s, and only what it recorded is removed", st.FailedStep)
	}
	m := st.Installed
	if m == nil {
		block("the setup-state carries no install manifest (it predates ADR-0014); re-run `sudo smith install --apply` once to record one, or follow docs/runbooks/recovery-and-lifecycle.md section 5 by hand")
		return p, nil
	}
	// The manifest drives rm -rf, userdel and checksum-guarded removals as
	// root. Every path and name in it must be one this setup could have
	// written; anything else means the file was tampered with or written by
	// another program, and nothing is removed on its say-so.
	if problems := validateManifest(m, cfg, st); len(problems) > 0 {
		for _, problem := range problems {
			block("the install manifest in the setup-state is not one setup could have written (%s); refusing to remove anything based on it", problem)
		}
		return p, nil
	}
	// The manifest, not this build's paths, decides what is removed: it
	// records the files the applying build wrote. A manifest without a mode
	// was written by a tarball install.
	installedMode := m.Mode
	if installedMode == "" {
		installedMode = paths.ModeTarball
	}
	p.Mode = installedMode
	if installedMode != paths.Mode {
		note("the setup-state was written by a %s install and this is a %s build; the manifest decides what is removed, and files a package owns are never touched", installedMode, paths.Mode)
	}
	packageInstall := installedMode == paths.ModePackage
	runtime := m.RuntimeAccount
	if runtime == "" {
		runtime = cfg.Runtime.Account
	}
	runtimeUID := m.RuntimeUID
	if ids, ok := st.Accounts[runtime]; ok {
		runtimeUID = ids.UID
	}
	runtimeExists := f.Account(runtime).Exists
	if runtimeExists && f.Account(runtime).UID != runtimeUID {
		block("account %s has uid %d but setup recorded %d; this is not the account setup created", runtime, f.Account(runtime).UID, runtimeUID)
	}
	fam := PathsFor(hostfacts.Family(st.Family))
	envPath := "PATH=" + fam.RootlessBin + ":/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"
	dockerHost := fmt.Sprintf("DOCKER_HOST=unix:///run/user/%d/docker.sock", runtimeUID)
	shellAs := func(argv ...string) []string {
		return append(append(asUser(runtime, envPath), dockerHost), argv...)
	}
	stateDir := m.StateDir
	if stateDir == "" {
		stateDir = cfg.Runtime.StateDir
	}
	configDir := m.ConfigDir
	if configDir == "" {
		configDir = "/etc/smith"
	}
	runtimeHome := m.RuntimeHome
	if runtimeHome == "" {
		runtimeHome = "/var/lib/" + runtime
	}

	// 1. Sandboxes: nothing new may start, and running containers stop while
	//    the runtime daemon is still there to stop them cleanly.
	sandboxes := Step{ID: "sandboxes", Title: "Stop the daemon and every running sandbox", RequiresRoot: true,
		Description: "smithd is stopped first so that no operation starts while the host is being taken apart; then every container of the runtime account's Docker is stopped with a 30 second grace period. Sandbox data is not touched here."}
	sandboxes.Commands = append(sandboxes.Commands, ifUnitExists("smithd.service", "systemctl", "stop", "smithd.service"))
	if runtimeExists && m.VMBackend {
		// VM runtimes first: an ACPI power-off through each QMP socket,
		// then the transient units of the account's smith-vm.slice
		// (ADR-0014 amendment of 2026-10-30, ADR-0037 D6).
		sandboxes.Commands = append(sandboxes.Commands, []string{PrimStopRuntimeVMs, runtime, itoa(runtimeUID)})
	}
	if runtimeExists && m.RootlessDockerInstall {
		sandboxes.Commands = append(sandboxes.Commands, []string{PrimStopRuntimeContainers, runtime, itoa(runtimeUID)})
	}
	p.Steps = append(p.Steps, sandboxes)

	// 2. Services.
	units := m.Units
	if len(units) == 0 {
		// smith-ingress@.service is no longer installed, but hosts set up
		// before that change still carry it, so a manifest-less uninstall
		// keeps removing it.
		units = []string{"smithd.service", "smith-egress.service", "smith-nft.service", "smith-ingress@.service"}
	}
	services := Step{ID: "services", Title: "Disable and stop the Smith services", RequiresRoot: true, DependsOn: []string{"sandboxes"},
		Description: "Every Smith system unit is disabled and stopped, including running ingress relay instances. A unit that is already gone is skipped."}
	services.Commands = append(services.Commands, []string{PrimStopUnits, "smith-ingress@*"})
	for _, u := range units {
		if strings.HasSuffix(u, "@.service") {
			continue
		}
		services.Commands = append(services.Commands, ifUnitExists(u, "systemctl", "disable", "--now", u))
	}
	p.Steps = append(p.Steps, services)

	// 3. nftables.
	nft := Step{ID: "nftables", Title: "Remove the Smith nftables tables", RequiresRoot: true, DependsOn: []string{"services"},
		Description: "Deletes the smith_egress and smith_ssh tables when they are loaded and removes the ruleset file if it is still the one setup wrote."}
	for _, table := range []string{"smith_egress", "smith_ssh"} {
		nft.Commands = append(nft.Commands, []string{PrimIfNftTable, table, "--", "nft", "delete", "table", "inet", table})
	}
	if mf, ok := m.file(filepath.Join(configDir, "nft", "smith.nft")); ok {
		nft.Commands = append(nft.Commands, guardedRm(mf))
	}
	p.Steps = append(p.Steps, nft)

	// 4. Host sshd, only if setup configured it.
	if m.SSHDDropIn != "" || len(m.SharedFileEdits) > 0 || m.SSHDEnabledBySetup {
		svc := m.SSHDService
		if svc == "" {
			svc = f.SSHD.ServiceName
		}
		ssh := Step{ID: "sshd", Title: "Remove the Smith sshd configuration", RequiresRoot: true, DependsOn: []string{"services"}}
		desc := []string{"Removes the Smith drop-in."}
		if m.SSHDDropIn != "" {
			if mf, ok := m.file(m.SSHDDropIn); ok {
				ssh.Commands = append(ssh.Commands, guardedRm(mf))
			} else {
				ssh.Commands = append(ssh.Commands, []string{"rm", "-f", "--", m.SSHDDropIn})
			}
		}
		for _, shared := range m.SharedFileEdits {
			if shared != "/etc/ssh/sshd_config" {
				note("shared file %s was edited by setup but uninstall knows no procedure for it; review it by hand", shared)
				continue
			}
			switch {
			case f.SSHD.SmithFenced:
				stripped, ok := StripFenced(f.SSHD.ConfigContent)
				if !ok {
					block("/etc/ssh/sshd_config carries a begin marker without an end marker; refusing to edit it. Remove the smith block by hand")
					continue
				}
				ssh.Files = append(ssh.Files, FileChange{Path: "/etc/ssh/sshd_config", Mode: 0o644, Owner: "root", Group: "root", Content: stripped})
				desc = append(desc, "Strips the fenced smith block from sshd_config and nothing else in that file.")
			default:
				note("setup recorded an edit of /etc/ssh/sshd_config but the file carries no smith fence now; it is left untouched")
			}
		}
		ssh.Commands = append(ssh.Commands, []string{"sshd", "-t"})
		switch {
		case m.SSHDEnabledBySetup:
			ssh.Commands = append(ssh.Commands, ifUnitExists(svc, "systemctl", "disable", "--now", svc))
			desc = append(desc, "sshd was enabled by setup on a host where it was not running, so it is disabled and stopped again; your own account never depended on it.")
		case f.SSHD.Active == hostfacts.Yes:
			ssh.Commands = append(ssh.Commands, []string{"systemctl", "reload", svc})
			desc = append(desc, "sshd was already running before setup, so it is only reloaded; the operator's access is not touched.")
		}
		ssh.Description = strings.Join(desc, " ")
		p.Steps = append(p.Steps, ssh)
	}

	// 5. Rootless Docker of the runtime account, while the account exists.
	if runtimeExists && m.RootlessDockerInstall {
		setuptool := filepath.Join(fam.RootlessBin, "dockerd-rootless-setuptool.sh")
		docker := Step{ID: "rootless-docker", Title: "Uninstall rootless Docker of the runtime account", RequiresRoot: true, DependsOn: []string{"services"},
			Description: fmt.Sprintf("Runs Docker's own dockerd-rootless-setuptool.sh uninstall inside a login session of %s. The data root under %s (images and every sandbox volume) is left in place; the purge step removes it only when data deletion was chosen.", runtime, runtimeHome)}
		// The setup tool stops and disables the user docker.service itself,
		// inside the account's user manager. A re-run after an uninstall
		// that got past this step has no manager any more (the
		// runtime-processes and linger steps end it) and nothing left to
		// disable, so the tool runs only while the manager is active
		// (T-0031).
		manager := fmt.Sprintf("user@%d.service", runtimeUID)
		docker.Commands = append(docker.Commands, append([]string{PrimIfExists, setuptool, "--", PrimIfActive, manager, "--"}, shellAs(setuptool, "uninstall")...))
		proxyConf := filepath.Join(runtimeHome, ".config", "systemd", "user", "docker.service.d", "10-smith-proxy.conf")
		if mf, ok := m.file(proxyConf); ok {
			docker.Commands = append(docker.Commands, guardedRm(mf))
		}
		p.Steps = append(p.Steps, docker)
	}

	// 6. Remaining processes of the runtime account: detached relays and
	//    the user manager.
	if runtimeExists {
		procs := Step{ID: "runtime-processes", Title: "Terminate the runtime account's remaining processes", RequiresRoot: true,
			DependsOn:   dependsIf(m.RootlessDockerInstall, "rootless-docker", "services"),
			Description: "Ingress relays run detached under the runtime account; they and the account's systemd user manager are terminated so that nothing holds a port or the data root."}
		procs.Commands = [][]string{
			{PrimTerminateUser, runtime},
			{PrimPkillUser, runtime},
			{"systemctl", "stop", fmt.Sprintf("user@%d.service", runtimeUID)},
		}
		p.Steps = append(p.Steps, procs)
	}

	// 7. systemd units, the host drop-ins and the slice drop-in. Every file
	//    the systemd-units step wrote is in the manifest under that step:
	//    the static units in tarball mode, the host drop-ins in both modes,
	//    the slice limits. Each goes under the checksum guard, and each
	//    <unit>.d directory setup created is removed once it is empty. A
	//    file under the package's unit directory is never removed, whatever
	//    the manifest says: it is the package manager's (ADR-0017 D1).
	unitStep := Step{ID: "systemd-units", Title: "Remove the Smith systemd units and aggregate limits", RequiresRoot: true, DependsOn: []string{"services"},
		Description: "Unit files, host drop-ins and the user slice drop-in are removed while their content is still what setup wrote; a file changed since then is kept and reported."}
	if packageInstall {
		unitStep.Title = "Remove the Smith host drop-ins and aggregate limits"
		unitStep.Description = fmt.Sprintf("This is a package install: the unit files under %s belong to the package and stay until the package is removed. The host drop-ins and the user slice drop-in setup wrote are removed while their content is still what setup wrote.", paths.Unitdir)
	}
	unitDir := filepath.Clean(paths.Unitdir) + "/"
	slicePath := fmt.Sprintf("/etc/systemd/system/user-%d.slice.d/50-smith-limits.conf", runtimeUID)
	var dropInDirs []string
	for _, mf := range m.Files {
		if mf.Step != "systemd-units" || mf.Path == slicePath {
			continue
		}
		if packageInstall && strings.HasPrefix(mf.Path, unitDir) {
			note("%s is recorded in the manifest but lies in the package's unit directory; it is left to the package manager", mf.Path)
			continue
		}
		unitStep.Commands = append(unitStep.Commands, guardedRm(mf))
		if dir := filepath.Dir(mf.Path); strings.HasSuffix(dir, ".d") {
			dropInDirs = append(dropInDirs, dir)
		}
	}
	for _, dir := range dropInDirs {
		unitStep.Commands = append(unitStep.Commands, rmdirIfEmpty(dir))
	}
	if mf, ok := m.file(slicePath); ok {
		unitStep.Commands = append(unitStep.Commands, guardedRm(mf), rmdirIfEmpty(filepath.Dir(slicePath)))
	}
	unitStep.Commands = append(unitStep.Commands, []string{"systemctl", "daemon-reload"})
	p.Steps = append(p.Steps, unitStep)

	// 8. Linger and subordinate ids.
	if runtimeExists && m.LingerEnabled {
		p.Steps = append(p.Steps, Step{ID: "linger", Title: "Disable lingering for the runtime account", RequiresRoot: true,
			DependsOn: []string{"runtime-processes"}, Commands: [][]string{{"loginctl", "disable-linger", runtime}},
			Description: "Lingering was enabled by setup so that rootless dockerd could run without a login; it is switched off again."})
	}
	if runtimeExists && m.SubIDsAdded && hasSubRange(f.SubUID, runtime, st.SubUID) {
		subRange := fmt.Sprintf("%d-%d", st.SubUID.Start, st.SubUID.End())
		subGRange := fmt.Sprintf("%d-%d", st.SubGID.Start, st.SubGID.End())
		p.Steps = append(p.Steps, Step{ID: "subids", Title: "Release the subordinate UID/GID ranges", RequiresRoot: true,
			DependsOn:   dependsIf(m.LingerEnabled, "linger", "runtime-processes"),
			Commands:    [][]string{{"usermod", "--del-subuids", subRange, "--del-subgids", subGRange, runtime}},
			Description: fmt.Sprintf("Removes the ranges %s (uid) and %s (gid) setup granted %s from /etc/subuid and /etc/subgid.", subRange, subGRange, runtime)})
	}

	// 9. Configuration directory: generated files go, editable ones stay
	//    unless data is purged.
	dirs := Step{ID: "directories", Title: "Remove the generated configuration files", RequiresRoot: true,
		DependsOn: dependsIf(runtimeExists && m.RootlessDockerInstall, "rootless-docker", "services")}
	var kept []string
	for _, mf := range m.Files {
		if !strings.HasPrefix(mf.Path, configDir+"/") {
			continue
		}
		if mf.Editable {
			kept = append(kept, mf.Path)
			continue
		}
		if mf.Path == filepath.Join(configDir, "nft", "smith.nft") || mf.Path == m.SSHDDropIn {
			continue // handled by their own steps
		}
		dirs.Commands = append(dirs.Commands, guardedRm(mf))
	}
	dirs.Commands = append(dirs.Commands, rmdirIfEmpty(filepath.Join(configDir, "nft")), rmdirIfEmpty(filepath.Join(configDir, "images")))
	if !in.Answers.PurgeData {
		dirs.Commands = append(dirs.Commands, rmdirIfEmpty(configDir))
		if len(kept) > 0 {
			dirs.Description = fmt.Sprintf("Generated policy files are removed. The operator-editable files %s are kept for a later reinstall; choose data deletion to remove them. The state directory %s (registry, identities, secret store) is kept for the same reason.", strings.Join(kept, ", "), stateDir)
		} else {
			dirs.Description = fmt.Sprintf("Generated policy files are removed. The state directory %s is kept; choose data deletion to remove it.", stateDir)
		}
	} else {
		dirs.Description = "Generated policy files are removed here; the configuration and state directories are deleted by the purge step at the end."
	}
	p.Steps = append(p.Steps, dirs)

	// 10. Accounts and groups setup created. The runtime account holds the
	//     data, so without a purge it stays.
	acct := Step{ID: "accounts", Title: "Remove the accounts and the control group setup created", RequiresRoot: true,
		DependsOn: []string{"directories", "systemd-units"}}
	if m.SSHDDropIn != "" || len(m.SharedFileEdits) > 0 || m.SSHDEnabledBySetup {
		acct.DependsOn = append(acct.DependsOn, "sshd") // the drop-in names these accounts
	}
	if runtimeExists && m.SubIDsAdded && hasSubRange(f.SubUID, runtime, st.SubUID) {
		acct.DependsOn = append(acct.DependsOn, "subids")
	}
	var acctDesc []string
	if m.OperatorInGroup != "" && m.Groups[m.OperatorInGroup] == "reused" {
		// A control group that existed before setup stays, but the members
		// setup added leave it. They leave before any account is deleted:
		// userdel drops the memberships of the account it removes, and a
		// gpasswd -d after that fails for a member that is gone (T-0030).
		for _, member := range []string{m.Operator, cfg.RemoteControl.Account} {
			if member != "" {
				acct.Commands = append(acct.Commands, ifMember(member, m.OperatorInGroup, "gpasswd", "-d", member, m.OperatorInGroup))
			}
		}
	}
	// Memberships setup added to groups it did not create (kvm for the VM
	// backend) end here, while the account still exists; a membership
	// userdel already dropped is skipped by the guard (T-0030).
	for _, group := range m.RuntimeInGroups {
		acct.Commands = append(acct.Commands, ifMember(runtime, group, "gpasswd", "-d", runtime, group))
	}
	for _, name := range sortedKeysOf(m.Accounts) {
		if !m.created(name) {
			acctDesc = append(acctDesc, fmt.Sprintf("%s existed before setup and is kept.", name))
			continue
		}
		if name == runtime {
			if in.Answers.PurgeData {
				continue // removed with its home by the purge step
			}
			acctDesc = append(acctDesc, fmt.Sprintf("%s is kept because its home %s holds every sandbox volume and image; choose data deletion to remove it.", name, runtimeHome))
			continue
		}
		want, ok := st.Accounts[name]
		if ok && f.Account(name).Exists && f.Account(name).UID != want.UID {
			note("account %s has uid %d but setup recorded %d; it is not deleted", name, f.Account(name).UID, want.UID)
			continue
		}
		acct.Commands = append(acct.Commands, ifAccountExists(name, "userdel", name), ifGroupExists(name, "groupdel", name))
	}
	if m.OperatorRelayHome != "" {
		acct.Commands = append(acct.Commands, rmdirIfEmpty(m.OperatorRelayHome))
	}
	for _, g := range sortedKeysOf(m.Groups) {
		if m.Groups[g] != "created" {
			continue
		}
		if _, isAccountGroup := m.Accounts[g]; isAccountGroup {
			continue
		}
		acct.Commands = append(acct.Commands, ifGroupExists(g, "groupdel", g))
	}
	acct.Description = strings.Join(append([]string{"Only accounts and groups this setup created are deleted, and only while their uid still matches the setup-state. /var/empty is shared with other services and is never removed."}, acctDesc...), " ")
	p.Steps = append(p.Steps, acct)

	// 11. Binaries and downloaded artifacts, guarded by checksum.
	bins := Step{ID: "binaries", Title: "Remove the Smith binaries", RequiresRoot: true, DependsOn: []string{"systemd-units"},
		Description: "Each binary is removed only while its checksum matches what setup installed; a replaced file is kept and reported. Distribution packages are host dependencies and are never removed."}
	if packageInstall {
		bins.Title = "Remove the downloaded artifacts"
		bins.Description = "This is a package install: the Smith binaries belong to the package and are removed with it, not here. Artifacts setup downloaded itself (the rootless Docker helper scripts) are removed only while their checksum matches what setup installed."
	}
	if m.SSHDDropIn != "" {
		bins.DependsOn = append(bins.DependsOn, "sshd")
	}
	if runtimeExists && m.RootlessDockerInstall {
		bins.DependsOn = append(bins.DependsOn, "rootless-docker") // the setup tool is one of the downloads
	}
	for _, b := range append(append([]ManifestFile{}, m.Binaries...), m.Downloads...) {
		if b.SHA256 == "" {
			note("no checksum was recorded for %s; it is kept, remove it by hand if it is Smith's", b.Path)
			continue
		}
		bins.Commands = append(bins.Commands, guardedRm(b))
	}
	// Links to files setup does not own are removed before the directories
	// that hold them, so an empty download directory can still be removed.
	for _, l := range m.Symlinks {
		bins.Commands = append(bins.Commands, []string{PrimRmIfSymlink, l.Path, l.Target})
	}
	// Only directories setup created for its downloads are removed; the
	// system's own binary directories, whichever the build uses, stay.
	seenDirs := map[string]bool{}
	for _, d := range m.Downloads {
		if dir := filepath.Dir(d.Path); !seenDirs[dir] && dir != "/usr/bin" && dir != paths.Bindir && dir != paths.Libexecdir {
			seenDirs[dir] = true
			bins.Commands = append(bins.Commands, rmdirIfEmpty(dir))
		}
	}
	if len(m.Packages) > 0 {
		note("distribution packages installed by setup and kept as host dependencies: %s", strings.Join(m.Packages, ", "))
	}
	p.Steps = append(p.Steps, bins)

	// 11a. Shell completion scripts of a tarball install, guarded by checksum
	// like every other file. Their directory and its parent go when empty:
	// below the data root they exist for these scripts only, and setup
	// usually created them.
	var compFiles []ManifestFile
	for _, mf := range m.Files {
		if mf.Step == "completions" {
			compFiles = append(compFiles, mf)
		}
	}
	if len(compFiles) > 0 {
		comp := Step{ID: "completions", Title: "Remove the shell completion scripts", RequiresRoot: true,
			Description: "Each completion script is removed while its content is still what setup wrote; a changed one is kept and reported. The directory holding it, and that directory's parent, are removed when empty."}
		for _, mf := range compFiles {
			comp.Commands = append(comp.Commands, guardedRm(mf))
		}
		for _, mf := range compFiles {
			dir := filepath.Dir(mf.Path)
			comp.Commands = append(comp.Commands, rmdirIfEmpty(dir), rmdirIfEmpty(filepath.Dir(dir)))
		}
		p.Steps = append(p.Steps, comp)
	}

	// 12. The state file: copied aside, then removed.
	stateDesc := fmt.Sprintf("The setup-state is copied to %s so the uninstall stays verifiable, then removed. Until this step it is the source of truth for everything above.", uninstallBackup)
	if m.VMBackend && !in.Answers.PurgeData {
		stateDesc += fmt.Sprintf(" The VM backend's data stays with the runtime account: the sandbox shares and Docker disks under %s/sandboxes, the guest images under %s/images/vm and the tools generations under %s/tools, which are far larger than named volumes; `smith uninstall --purge-data` removes them, `du -sh` on those directories shows their size.", stateDir, stateDir, stateDir)
	}
	stateStep := Step{ID: "state", Title: "Retire the setup-state", RequiresRoot: true,
		DependsOn:   []string{"accounts", "binaries", "nftables"},
		Description: stateDesc,
		Commands: [][]string{
			{PrimCopyIfExists, in.StatePath, uninstallBackup},
			{"rm", "-f", "--", in.StatePath},
		}}
	if m.SSHDDropIn != "" || len(m.SharedFileEdits) > 0 || m.SSHDEnabledBySetup {
		stateStep.DependsOn = append(stateStep.DependsOn, "sshd")
	}
	p.Steps = append(p.Steps, stateStep)

	// 13. Purge, last and only when chosen.
	if in.Answers.PurgeData {
		purge := Step{ID: "purge", Title: "Delete sandbox data, the runtime account and the configuration", RequiresRoot: true, DependsOn: []string{"state"},
			Description: fmt.Sprintf("Deletes every sandbox volume and image (%s), the registry, identities, secret store, configuration revisions and backups (%s), the configuration directory (%s) and the runtime account itself. There is no undo; export what you need with `smith export` first.", runtimeHome, stateDir, configDir)}
		if runtimeExists && m.created(runtime) {
			purge.Commands = append(purge.Commands, ifAccountExists(runtime, "userdel", "-r", runtime), ifGroupExists(runtime, "groupdel", runtime))
		} else if runtimeExists {
			note("account %s existed before setup and is kept; its data root %s/.local/share/docker is removed", runtime, runtimeHome)
			purge.Commands = append(purge.Commands, []string{"rm", "-rf", "--", filepath.Join(runtimeHome, ".local", "share", "docker")})
		}
		purge.Commands = append(purge.Commands,
			[]string{"rm", "-rf", "--", stateDir},
			[]string{"rm", "-rf", "--", configDir},
			[]string{"rm", "-rf", "--", "/run/smith"},
			// The egress audit log (the directories step makes it).
			[]string{"rm", "-rf", "--", AuditLogDir})
		if m.OperatorRelayHome != "" {
			purge.Commands = append(purge.Commands, []string{"rm", "-rf", "--", m.OperatorRelayHome})
		}
		p.Steps = append(p.Steps, purge)
	} else {
		note("sandbox data is kept: %s (volumes and images), %s (registry, identities, secret store, and under images/ the refresh download cache, which can hold up to about a gigabyte) and %s (egress audit log); run the uninstall again with data deletion to remove them", runtimeHome, stateDir, AuditLogDir)
	}

	// 14. Operator files, as the operator.
	p.Steps = append(p.Steps, Step{ID: "client", Title: "Remove the operator's client files", RequiresRoot: false,
		DependsOn:   []string{"state"},
		Description: "Runs as the operator, not as root: `smith uninstall --client` removes ~/.ssh/smith.conf, ~/.ssh/smith_known_hosts, the remotes registry and the bash or fish completion script `smith install --client` wrote, and with data deletion the ~/.ssh/id_ed25519_smith key. From ~/.ssh/config and .zshrc it strips only the fenced block install --client added; a line you wrote yourself is mentioned and kept. Client devices registered with `smith remote add` are out of reach and are listed for manual cleanup."})

	ordered, err := orderSteps(p.Steps)
	if err != nil {
		return nil, err
	}
	p.Steps = ordered
	return p, nil
}

// dependsIf returns the first dependency when cond holds and the fallback
// otherwise, so a step can depend on an optional predecessor.
func dependsIf(cond bool, dep, fallback string) []string {
	if cond {
		return []string{dep}
	}
	return []string{fallback}
}

// guardedRm removes a file only while its checksum is the one recorded at
// install time. A file the operator changed since then is kept and named in
// the output, never silently deleted.
func guardedRm(f ManifestFile) []string { return []string{PrimRmIfSHA256, f.Path, f.SHA256} }

// rmdirIfEmpty removes a directory setup created once nothing is left in it.
func rmdirIfEmpty(dir string) []string { return []string{PrimRmdirIfEmpty, dir} }

// ifUnitExists runs argv only when the unit is known to systemd.
func ifUnitExists(unit string, argv ...string) []string {
	return append([]string{PrimIfUnit, unit, "--"}, argv...)
}

// ifAccountExists runs argv only when the account exists.
func ifAccountExists(name string, argv ...string) []string {
	return append([]string{PrimIfAccount, name, "--"}, argv...)
}

// ifGroupExists runs argv only when the group exists.
func ifGroupExists(name string, argv ...string) []string {
	return append([]string{PrimIfGroup, name, "--"}, argv...)
}

// ifMember runs argv only while account is a member of group.
func ifMember(account, group string, argv ...string) []string {
	return append([]string{PrimIfMember, account, group, "--"}, argv...)
}

// orderSteps sorts steps so that every step follows the ones it depends on.
// Ties keep the declaration order, so the result is deterministic and the
// plan hash is stable. An unknown dependency or a cycle is an error rather
// than a silently reordered plan.
func orderSteps(steps []Step) ([]Step, error) {
	index := map[string]int{}
	for i, s := range steps {
		if _, dup := index[s.ID]; dup {
			return nil, ops.Newf(ops.CategoryInternal, "plan step %q is declared twice", s.ID)
		}
		index[s.ID] = i
	}
	indegree := make([]int, len(steps))
	dependents := make([][]int, len(steps))
	for i, s := range steps {
		for _, d := range s.DependsOn {
			j, ok := index[d]
			if !ok {
				return nil, ops.Newf(ops.CategoryInternal, "plan step %q depends on unknown step %q", s.ID, d)
			}
			indegree[i]++
			dependents[j] = append(dependents[j], i)
		}
	}
	var out []Step
	done := make([]bool, len(steps))
	for len(out) < len(steps) {
		next := -1
		for i := range steps {
			if !done[i] && indegree[i] == 0 {
				next = i
				break
			}
		}
		if next < 0 {
			return nil, ops.New(ops.CategoryInternal, "plan steps form a dependency cycle")
		}
		done[next] = true
		out = append(out, steps[next])
		for _, d := range dependents[next] {
			indegree[d]--
		}
	}
	return out, nil
}

// Name shapes the manifest validator accepts.
var (
	manifestNameRE    = regexp.MustCompile(`^[a-z_][a-z0-9_-]{0,31}$`)
	manifestUnitRE    = regexp.MustCompile(`^smith[a-z0-9-]*(@)?\.service$`)
	manifestPackageRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+-]*$`)
	manifestSSHDRE    = regexp.MustCompile(`^(sshd|ssh)\.service$`)
)

// validateManifest checks that every path and name the manifest carries is
// one setup itself could have recorded: paths are absolute, clean and under
// a directory setup installs into; accounts, groups and units carry Smith
// names. The returned problems are human-readable and empty when the
// manifest is sound. The state file lived in the runtime account's own
// directory on hosts installed before October 2026, where that account could
// rewrite it, and the manifest decides what root deletes.
func validateManifest(m *Manifest, cfg *config.Config, st *State) []string {
	var problems []string
	problem := func(format string, args ...any) { problems = append(problems, fmt.Sprintf(format, args...)) }

	accounts := map[string]bool{"smith-access": true}
	for _, a := range hostfacts.SmithAccounts {
		accounts[a] = true
	}
	for _, a := range []string{cfg.Runtime.Account, cfg.Access.GatewayAccount, cfg.RemoteControl.Account, cfg.Egress.ProxyAccount} {
		if a != "" {
			accounts[a] = true
		}
	}
	groups := map[string]bool{"smith-control": true}
	for a := range accounts {
		groups[a] = true
	}
	fam := PathsFor(hostfacts.Family(st.Family))
	roots := []string{
		"/etc/smith", "/etc/systemd/system", "/etc/systemd/user", "/etc/ssh",
		"/usr/local/bin", "/usr/local/libexec", "/usr/local/share", "/usr/local/lib",
		"/usr/lib/smith", "/usr/share/smith", "/usr/share/bash-completion", "/usr/share/zsh", "/usr/share/fish",
		"/var/lib/smith", filepath.Dir(DefaultStatePath), "/run/smith",
		paths.Bindir, paths.Libexecdir, paths.Datadir, paths.Unitdir, paths.Sharedir(), fam.RootlessBin,
	}
	for a := range accounts {
		roots = append(roots, "/var/lib/"+a)
	}
	under := func(path string) bool {
		if !filepath.IsAbs(path) || filepath.Clean(path) != path {
			return false
		}
		for _, root := range roots {
			if root == "" || root == "/" {
				continue
			}
			if path == root || strings.HasPrefix(path, root+"/") {
				return true
			}
		}
		return false
	}
	checkPath := func(what, path string) {
		if path == "" {
			return
		}
		if !under(path) {
			problem("%s %q is outside the directories setup installs into", what, path)
		}
	}
	for _, f := range m.Files {
		checkPath("file", f.Path)
	}
	for _, f := range m.Binaries {
		checkPath("binary", f.Path)
	}
	for _, f := range m.Downloads {
		checkPath("download", f.Path)
	}
	for _, l := range m.Symlinks {
		checkPath("symlink", l.Path)
	}
	for _, e := range m.SharedFileEdits {
		if e != "/etc/ssh/sshd_config" {
			problem("shared file edit %q is not the sshd configuration", e)
		}
	}
	for name := range m.Accounts {
		if !accounts[name] {
			problem("account %q is not a Smith account", name)
		}
	}
	for name := range m.Groups {
		if !groups[name] {
			problem("group %q is not a Smith group", name)
		}
	}
	if m.OperatorInGroup != "" && m.OperatorInGroup != "smith-control" {
		problem("operator group %q is not smith-control", m.OperatorInGroup)
	}
	if m.Operator != "" && !manifestNameRE.MatchString(m.Operator) {
		problem("operator %q is not an account name", m.Operator)
	}
	for _, u := range m.Units {
		if !manifestUnitRE.MatchString(u) {
			problem("unit %q is not a Smith unit", u)
		}
	}
	for _, pkg := range m.Packages {
		if !manifestPackageRE.MatchString(pkg) {
			problem("package %q is not a package name", pkg)
		}
	}
	if m.SSHDService != "" && !manifestSSHDRE.MatchString(m.SSHDService) {
		problem("sshd unit %q is not sshd.service or ssh.service", m.SSHDService)
	}
	if m.SSHDDropIn != "" && !strings.HasPrefix(m.SSHDDropIn, "/etc/ssh/sshd_config.d/") {
		problem("sshd drop-in %q is not under /etc/ssh/sshd_config.d", m.SSHDDropIn)
	}
	if m.RuntimeAccount != "" && !accounts[m.RuntimeAccount] {
		problem("runtime account %q is not a Smith account", m.RuntimeAccount)
	}
	runtime := m.RuntimeAccount
	if runtime == "" {
		runtime = cfg.Runtime.Account
	}
	if m.RuntimeHome != "" && m.RuntimeHome != "/var/lib/"+runtime {
		problem("runtime home %q is not /var/lib/%s", m.RuntimeHome, runtime)
	}
	if m.StateDir != "" && m.StateDir != cfg.Runtime.StateDir && m.StateDir != "/var/lib/smith" {
		problem("state directory %q is neither the configured one nor /var/lib/smith", m.StateDir)
	}
	if m.ConfigDir != "" && m.ConfigDir != "/etc/smith" {
		problem("configuration directory %q is not /etc/smith", m.ConfigDir)
	}
	if m.ConfigPath != "" && !strings.HasPrefix(m.ConfigPath, "/etc/smith/") {
		problem("configuration path %q is not under /etc/smith", m.ConfigPath)
	}
	if m.OperatorRelayHome != "" {
		relay := strings.TrimPrefix(m.OperatorRelayHome, "/var/lib/")
		if relay == m.OperatorRelayHome || !accounts[relay] || relay == runtime {
			problem("operator relay home %q is not the home of a Smith relay account", m.OperatorRelayHome)
		}
	}
	return problems
}
