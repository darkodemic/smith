package setup

import (
	"bytes"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"text/template"

	"github.com/darkodemic/smith/internal/network/nft"

	"gopkg.in/yaml.v3"

	"github.com/darkodemic/smith/internal/config"
	"github.com/darkodemic/smith/internal/hostfacts"
	"github.com/darkodemic/smith/internal/imagelock"
	"github.com/darkodemic/smith/internal/network/egress"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/paths"
)

//go:embed templates/*
var templateFS embed.FS

// AuditLogDir is the directory of the egress audit log. The proxy's unit
// names the file in it, and the directories step makes it.
var AuditLogDir = filepath.Dir(egress.DefaultAuditPath)

// RenderEgressRuleset renders the nftables ruleset for the runtime UID and
// proxy port (ADR-0002). The default is a clearly marked placeholder; the
// network package replaces it at program start. Apply refuses a plan whose
// ruleset still contains the placeholder.
var RenderEgressRuleset = func(uid, port int, relays nft.RelayPool) string {
	ruleset, err := nft.Render(uid, port, relays, nil)
	if err != nil {
		// A rendering failure must block Apply rather than install nothing.
		return fmt.Sprintf("%s smith_egress ruleset for uid %d and proxy port %d could not be rendered: %v\n", PlaceholderMarker, uid, port, err)
	}
	return ruleset
}

// PlaceholderMarker identifies unrendered content that must block Apply.
const PlaceholderMarker = "# PLACEHOLDER:"

// Answers are the operator's choices. They come from flags or prompts.
type Answers struct {
	RemoteAccess bool   `json:"remote_access"`
	Interface    string `json:"interface,omitempty"`
	GatewayHost  string `json:"gateway_host,omitempty"`
	InstallHerdr bool   `json:"install_herdr"`
	// HerdrPinned installs the exact release the image lock pins (checksum
	// verified) instead of running the official installer, which only knows
	// `latest`; it is set when a mismatched client is being replaced.
	HerdrPinned bool     `json:"herdr_pinned,omitempty"`
	Adapters    []string `json:"adapters"`
}

// KnownAdapters are the adapter names setup accepts.
var KnownAdapters = []string{"fake", "claude", "codex"}

var hostnameRE = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9-]{0,62}[A-Za-z0-9])?(\.[A-Za-z0-9]([A-Za-z0-9-]{0,62}[A-Za-z0-9])?)*$`)

// Validate checks the answers against the host facts.
func (a Answers) Validate(f *hostfacts.Facts) error {
	var problems []string
	if a.RemoteAccess {
		if a.Interface == "" {
			problems = append(problems, "remote access requires --interface (the private network interface for the gateway)")
		} else if ifc, ok := f.Interface(a.Interface); !ok {
			problems = append(problems, fmt.Sprintf("interface %q does not exist", a.Interface))
		} else if !ifc.Selectable() {
			problems = append(problems, fmt.Sprintf("interface %q is %s; only VPN or LAN interfaces can carry the gateway", a.Interface, ifc.Class))
		}
		if a.GatewayHost == "" {
			problems = append(problems, "remote access requires --gateway-host (the name or address clients use to reach this host)")
		} else if net.ParseIP(a.GatewayHost) == nil && !hostnameRE.MatchString(a.GatewayHost) {
			problems = append(problems, fmt.Sprintf("gateway host %q is neither a hostname nor an IP address", a.GatewayHost))
		}
	}
	for _, ad := range a.Adapters {
		known := false
		for _, k := range KnownAdapters {
			if ad == k {
				known = true
			}
		}
		if !known {
			problems = append(problems, fmt.Sprintf("adapter %q is not one of %s", ad, strings.Join(KnownAdapters, ", ")))
		}
	}
	if len(problems) == 0 {
		return nil
	}
	return ops.New(ops.CategoryInvalidInput, "setup answers are invalid:\n  - "+strings.Join(problems, "\n  - "))
}

// FileChange is a file the plan writes. Mode is octal permission bits.
type FileChange struct {
	Path    string `json:"path"`
	Mode    uint32 `json:"mode"`
	Owner   string `json:"owner"`
	Group   string `json:"group"`
	Content string `json:"content"`
}

// Step is one ordered unit of the plan.
type Step struct {
	ID           string       `json:"id"`
	Title        string       `json:"title"`
	Description  string       `json:"description"`
	RequiresRoot bool         `json:"requires_root"`
	Commands     [][]string   `json:"commands,omitempty"`
	Files        []FileChange `json:"files,omitempty"`
	Downloads    []Download   `json:"downloads,omitempty"`
	Rollback     [][]string   `json:"rollback,omitempty"`
	// DependsOn names the steps that must complete before this one. The
	// plan is ordered from these edges (orderSteps), so adding a step cannot
	// silently break the order.
	DependsOn []string `json:"depends_on,omitempty"`
	// RevertFilesOnFailure makes the applier put the step's files back to
	// what they held when a command of the same step fails. The sshd step
	// sets it: a drop-in that `sshd -t` rejects must not stay on disk,
	// where the next sshd restart would fail on it.
	RevertFilesOnFailure bool `json:"revert_files_on_failure,omitempty"`
}

// Plan is the reviewable, hashable result of Build.
type Plan struct {
	Version int `json:"version"`
	// Kind is PlanInstall (empty) or PlanUninstall; both hash differently
	// and Apply treats the state step differently.
	Kind string `json:"kind,omitempty"`
	// Mode is the install mode of the build that made the plan (paths.Mode):
	// tarball or package. It is part of the hash, so a plan reviewed with one
	// build cannot be applied by a build of the other kind.
	Mode    string  `json:"mode,omitempty"`
	HostID  string  `json:"host_id"`
	Family  string  `json:"family"`
	Answers Answers `json:"answers"`
	// Uninstall carries the operator's uninstall choices; nil on install.
	Uninstall  *UninstallAnswers `json:"uninstall,omitempty"`
	Allocation IDAllocation      `json:"allocation"`
	Steps      []Step            `json:"steps"`
	// State is the setup-state Apply writes after success; timestamps and
	// the plan hash are filled in at apply time.
	State State `json:"state"`
	// Notes are informational; Blockers prevent Apply.
	Notes    []string `json:"notes,omitempty"`
	Blockers []string `json:"blockers,omitempty"`
}

// Hash is the SHA-256 of the canonical JSON encoding of what the plan will
// do: steps, answers, allocation, host and kind. Notes and the derived
// state are left out, because they may differ between the operator's review
// and the root apply (a tool on the operator's PATH but not root's, a state
// file only one of them can read) without changing a single command. The
// operator approves this value and Apply refuses anything else.
func (p *Plan) Hash() string {
	hashed := *p
	hashed.Notes, hashed.State = nil, State{}
	data, err := json.Marshal(&hashed)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// Copy is one file the plan installs by copying it: the binaries of a
// tarball install.
type Copy struct {
	Src, Dst string
}

// Copies lists the files the binaries step copies with `install -C`. The
// plan names them by path only, so the plan hash does not change when a
// rebuilt binary does; a caller deciding whether the host is up to date must
// compare the files themselves.
func (p *Plan) Copies() []Copy {
	var out []Copy
	for _, st := range p.Steps {
		if st.ID != "binaries" {
			continue
		}
		for _, c := range st.Commands {
			if len(c) < 3 || c[0] != "install" || !slices.Contains(c, "-C") {
				continue
			}
			out = append(out, Copy{Src: c[len(c)-2], Dst: c[len(c)-1]})
		}
	}
	return out
}

// Sections are the per-part hashes of the same content the plan hash covers.
// The hash alone can only say "different"; comparing sections against the
// ones recorded when the plan was reviewed says which part changed, which is
// the difference between a useful message and a guess.
func (p *Plan) Sections() map[string]string {
	sections := map[string]any{
		"steps":      p.Steps,
		"answers":    p.Answers,
		"allocation": p.Allocation,
		"host":       []string{p.HostID, p.Family},
		"kind":       p.Kind,
		"mode":       p.Mode,
	}
	if p.Uninstall != nil {
		sections["uninstall"] = p.Uninstall
	}
	out := make(map[string]string, len(sections))
	for name, value := range sections {
		data, err := json.Marshal(value)
		if err != nil {
			out[name] = ""
			continue
		}
		sum := sha256.Sum256(data)
		out[name] = hex.EncodeToString(sum[:])
	}
	return out
}

// ChangedSections lists, in a stable order, the sections whose hash differs
// from the recorded ones. An empty recorded map yields no names, because
// nothing is known to compare against.
func ChangedSections(recorded, current map[string]string) []string {
	if len(recorded) == 0 {
		return nil
	}
	var changed []string
	for _, name := range []string{"mode", "kind", "host", "answers", "allocation", "steps", "uninstall"} {
		was, is := recorded[name], current[name]
		if was == "" && is == "" {
			continue
		}
		if was != is {
			changed = append(changed, name)
		}
	}
	return changed
}

// Inputs is everything Build needs.
type Inputs struct {
	Config     *config.Config
	Lock       *imagelock.Lock
	Facts      *hostfacts.Facts
	Answers    Answers
	Operator   string
	StatePath  string
	ConfigPath string
	// DistDir holds the smith binaries to install; empty means "not
	// available", which becomes a blocker. Ignored in package mode, where
	// the package installed the binaries.
	DistDir string
	// DistFiles lists binaries present in DistDir; Build does not touch the
	// filesystem itself so tests stay deterministic.
	DistFiles []string
	// UnitFiles lists the static unit files present in paths.Unitdir, by
	// name. Only consulted in package mode, where the package must have put
	// them there; a missing one is a blocker. Same rule as DistFiles: the
	// caller enumerates, Build compares.
	UnitFiles []string
	// TarballDaemonPresent reports that TarballDaemonPath exists. Only
	// consulted in package mode, where it means an earlier tarball install
	// was never removed and applying would leave two daemons on two paths.
	TarballDaemonPresent bool
	// ConfigExists tells Build whether /etc/smith/config.yaml is
	// already present; an existing file is never overwritten.
	ConfigExists bool
	// Previous is the setup-state of an earlier apply on this host, when
	// one exists. Its manifest's "created" marks are carried forward so that
	// a re-run does not turn accounts setup created into "reused" ones.
	Previous *State
	// LockContent is the image lock file verbatim. Setup installs a copy
	// next to the configuration and points runtime.image_lock at it, so
	// doctor and lock verify work on a host without the repository.
	LockContent string
	// Completions are the smith completion scripts by shell (paths.ShellBash
	// and friends), as `smith completion <shell>` prints them; the caller
	// renders them from its command tree. A tarball install writes them
	// under paths.Sharedir; in package mode the package ships them and they
	// are ignored.
	Completions map[string]string
}

// installedLockPath is where setup installs the image lock copy, relative to
// the configuration directory; it matches the default runtime.image_lock.
func installedLockPath(configPath string) string {
	return filepath.Join(filepath.Dir(configPath), "images", "versions.lock.yaml")
}

// restartIfReplaced restarts a unit whose main process no longer runs the
// installed binary, that is, after setup replaced the file underneath it
// (/proc/<pid>/exe then reads "<path> (deleted)"), or one that started
// before a unit file this apply rewrote: a rewritten unit takes effect only
// on a restart, and a daemon that restarted on its own between the binaries
// step and this one already runs the new binary while predating the unit.
// A unit that is not running is left to the enable step; one that is
// current in both respects is not touched, so a re-apply that changed
// nothing restarts nothing. It is a guarded primitive so that the plan
// stays a plain argv (primitives.go).
func restartIfReplaced(unit, binary string, unitFiles ...string) []string {
	return append([]string{PrimRestartIfReplaced, unit, binary}, unitFiles...)
}

// BinaryDests maps every host-side binary to the directory it is installed
// in: the operator-facing commands and the daemons in paths.Bindir, the
// helpers that only sshd and smithd execute in paths.Libexecdir. It is a
// function, not a table, because the directories are decided at build time
// (ADR-0017 D2). In tarball mode setup copies the files there; in package
// mode the package did, and setup and doctor only check them.
func BinaryDests() map[string]string {
	return map[string]string{
		"smith":                 paths.Bindir,
		"smithd":                paths.Bindir,
		"smith-egress":          paths.Bindir,
		"smith-authorized-keys": paths.Libexecdir,
		"smith-control-stdio":   paths.Libexecdir,
		"smith-ingress":         paths.Libexecdir,
	}
}

// binaryPath is the installed location of one host-side binary.
func binaryPath(name string) string {
	return filepath.Join(BinaryDests()[name], name)
}

// Build renders the plan. It is pure: no filesystem or network access.
func Build(in Inputs) (*Plan, error) {
	if in.Facts == nil || in.Config == nil {
		return nil, ops.New(ops.CategoryInvalidInput, "setup needs host facts and configuration")
	}
	if err := in.Answers.Validate(in.Facts); err != nil {
		return nil, err
	}
	f, cfg := in.Facts, in.Config
	fam := PathsFor(f.Family)
	if in.StatePath == "" {
		in.StatePath = DefaultStatePath
	}
	if in.ConfigPath == "" {
		in.ConfigPath = "/etc/smith/config.yaml"
	}
	operator := in.Operator
	if operator == "" {
		operator = f.CurrentUser.Name
	}
	accounts := []string{cfg.Runtime.Account, cfg.Access.GatewayAccount, cfg.RemoteControl.Account, "smith-access", cfg.Egress.ProxyAccount}
	controlGroup := "smith-control"
	alloc, err := AllocateIDs(f, accounts, []string{controlGroup})
	if err != nil {
		return nil, err
	}
	runtimeUID := alloc.Accounts[cfg.Runtime.Account].UID

	p := &Plan{Version: 1, Mode: paths.Mode, HostID: HostID(f.MachineID), Family: string(f.Family), Answers: in.Answers, Allocation: alloc}
	note := func(format string, args ...any) { p.Notes = append(p.Notes, fmt.Sprintf(format, args...)) }
	block := func(format string, args ...any) { p.Blockers = append(p.Blockers, fmt.Sprintf(format, args...)) }

	// The install manifest (ADR-0014) is derived from the plan itself: every
	// file, account, group and flag below is recorded as it is planned, and
	// Apply completes the checksums of copied files before writing it.
	m := &Manifest{Mode: paths.Mode, Accounts: map[string]string{}, Groups: map[string]string{}, Operator: operator,
		RuntimeAccount: cfg.Runtime.Account, RuntimeHome: "/var/lib/" + cfg.Runtime.Account, RuntimeUID: runtimeUID,
		StateDir: cfg.Runtime.StateDir, ConfigDir: filepath.Dir(in.ConfigPath), ConfigPath: in.ConfigPath,
		OperatorRelayHome: "/var/lib/" + cfg.RemoteControl.Account}
	recordFile := func(step string, fc FileChange, editable bool) {
		m.Files = append(m.Files, ManifestFile{Path: fc.Path, SHA256: contentSHA256(fc.Content), Editable: editable, Step: step})
	}

	// 1. Packages. In package mode the distribution packages are the
	// package's declared dependencies and setup does not install them
	// (ADR-0017 D2, review B3); the step then exists only when the family
	// needs the rootless helper scripts that no distribution package
	// provides, and carries just that download.
	deps, err := HostDependencies(f, in.Lock)
	if err != nil {
		return nil, err
	}
	vm := cfg.Backends.QEMU.Enabled
	if vm {
		// The VM backend's packages join the same step (ADR-0037 D1): the
		// system emulator, virtiofsd and an ISO writer for the guest build.
		vmPkgs, vmNotes, err := VMPackages(f.Family)
		if err != nil {
			return nil, err
		}
		deps = deps.WithPackages(vmPkgs)
		deps.Notes = append(deps.Notes, vmNotes...)
		m.VMBackend = true
	}
	pkgStep := Step{ID: "packages", Title: "Install rootless Docker prerequisites", RequiresRoot: true,
		Description: fmt.Sprintf("Installs %s from the distribution repositories with %s.", strings.Join(deps.Packages, ", "), deps.Manager),
		Commands:    deps.Install, Downloads: deps.Downloads}
	if paths.Package() {
		pkgStep = Step{ID: "rootless-scripts", Title: "Download the rootless Docker helper scripts", RequiresRoot: true,
			Downloads: deps.Downloads}
		note("this build was installed by a package, so setup installs no distribution packages; the package declares them as dependencies: %s", strings.Join(deps.Packages, ", "))
	} else {
		m.Packages = append([]string{}, deps.Packages...)
	}
	for i, d := range deps.Downloads {
		for _, target := range downloadTargets(d) {
			m.Downloads = append(m.Downloads, ManifestFile{Path: target, Step: pkgStep.ID})
			// An earlier apply recorded what it installed; a re-apply that
			// finds those files unchanged needs no network.
			if in.Previous != nil && in.Previous.Installed != nil {
				for _, prev := range in.Previous.Installed.Downloads {
					if prev.Path == target && prev.SHA256 != "" {
						if pkgStep.Downloads[i].Installed == nil {
							pkgStep.Downloads[i].Installed = map[string]string{}
						}
						pkgStep.Downloads[i].Installed[target] = prev.SHA256
					}
				}
			}
		}
	}
	if len(deps.Downloads) > 0 {
		pkgStep.Description += " The rootless helper scripts are downloaded from Docker's official static release and verified against the SHA-256 in the image lock before installation."
		// Docker's setuptool derives BIN from the directory it finds
		// dockerd-rootless.sh in and then runs `$BIN/docker version` to
		// verify the install, because the official static release ships the
		// client beside the scripts. Here the scripts live in their own
		// directory and the client comes from the distribution, so the
		// directory gets a link to it; without one the setuptool ends in
		// "No such file or directory" (exit 127) after dockerd is already
		// up. The link is checked first so a client somewhere else fails
		// here, with the path in the message, instead of inside the tool.
		dockerLink := filepath.Join(fam.RootlessBin, "docker")
		pkgStep.Commands = append(pkgStep.Commands,
			[]string{PrimRequireExists, fam.DockerCLI},
			[]string{"ln", "-sfn", fam.DockerCLI, dockerLink})
		pkgStep.Rollback = append(pkgStep.Rollback, []string{PrimRmIfSymlink, dockerLink, fam.DockerCLI})
		m.Symlinks = append(m.Symlinks, ManifestLink{Path: dockerLink, Target: fam.DockerCLI, Step: pkgStep.ID})
		note("the rootless helper scripts get a %s link to the distribution client %s, which is what dockerd-rootless-setuptool.sh verifies the install with", dockerLink, fam.DockerCLI)
	}
	for _, n := range deps.Notes {
		note("%s", n)
	}
	if !paths.Package() || len(deps.Downloads) > 0 {
		pkgStep.Description = strings.TrimSpace(pkgStep.Description)
		p.Steps = append(p.Steps, pkgStep)
	}

	// 2. Smith binaries. In package mode the package owns them: the step is
	// absent, nothing is recorded, and a stale tarball install is a blocker
	// because two daemons on two paths is exactly what the mode exists to
	// prevent.
	if paths.Package() {
		if in.TarballDaemonPresent {
			block("a tarball install is still present at %s; this build was installed by a package and applying would leave two daemons on two paths. Remove the tarball install with the build that made it first: sudo %s uninstall, then apply again", TarballDaemonPath, filepath.Join(filepath.Dir(TarballDaemonPath), "smith"))
		}
	} else {
		binStep := Step{ID: "binaries", Title: "Install Smith binaries", RequiresRoot: true,
			Description: fmt.Sprintf("Copies the smith binaries into %s and %s so that root-owned paths, not the build tree, are what sshd and systemd execute.", paths.Bindir, paths.Libexecdir)}
		if in.DistDir == "" {
			block("no distribution directory with smith binaries was given (--dist)")
		}
		present := map[string]bool{}
		for _, name := range in.DistFiles {
			present[name] = true
		}
		dests := BinaryDests()
		for _, name := range sortedKeys(dests) {
			if !present[name] {
				block("binary %s is missing from %s", name, in.DistDir)
				continue
			}
			dest := filepath.Join(dests[name], name)
			// -C compares first, so an unchanged binary keeps its inode and the
			// running daemon is not restarted for nothing.
			binStep.Commands = append(binStep.Commands, []string{"install", "-C", "-D", "-m", "0755", "-o", "root", "-g", "root", filepath.Join(in.DistDir, name), dest})
			binStep.Rollback = append(binStep.Rollback, []string{"rm", "-f", dest})
			m.Binaries = append(m.Binaries, ManifestFile{Path: dest, Step: "binaries"})
		}
		p.Steps = append(p.Steps, binStep)
	}

	// 2a. Shell completion, tarball mode only: the smith package ships the
	// same scripts under its own data root (ADR-0017 D9). They are plain
	// files with their content in the plan, so the diff shows them and
	// uninstall removes them by checksum.
	if !paths.Package() && len(in.Completions) > 0 {
		compStep := Step{ID: "completions", Title: "Install shell completion for smith", RequiresRoot: true,
			Description: fmt.Sprintf("Writes the completion scripts of smith under %s, where bash (with the bash-completion package), zsh (with compinit) and fish look without any configuration; a new shell picks them up. The scripts ask smith itself for every candidate, so a rebuilt smith completes its new commands and flags without a re-apply.", paths.Sharedir())}
		files := paths.CompletionFiles(paths.Sharedir())
		for _, shell := range sortedKeys(files) {
			script, ok := in.Completions[shell]
			if !ok {
				continue
			}
			fc := FileChange{Path: files[shell], Mode: 0o644, Owner: "root", Group: "root", Content: script}
			compStep.Files = append(compStep.Files, fc)
			compStep.Rollback = append(compStep.Rollback, []string{"rm", "-f", fc.Path})
			recordFile("completions", fc, false)
		}
		p.Steps = append(p.Steps, compStep)
	}

	// 3. Groups and accounts.
	grpStep := Step{ID: "accounts", Title: "Create Smith accounts and the control group", RequiresRoot: true,
		Description: "System accounts without passwords (shadow field '*') and, except for the operator relay account, without a login shell. IDs are fixed now so the plan is exactly what gets created; useradd fails instead of picking another ID if one became taken."}
	if _, exists := f.Groups[controlGroup]; !exists {
		grpStep.Commands = append(grpStep.Commands, []string{"groupadd", "--system", "--gid", itoa(alloc.Groups[controlGroup]), controlGroup})
		grpStep.Rollback = append(grpStep.Rollback, []string{"groupdel", controlGroup})
		m.Groups[controlGroup] = "created"
	} else {
		m.Groups[controlGroup] = "reused"
	}
	grpStep.Commands = append(grpStep.Commands, []string{"usermod", "-aG", controlGroup, operator})
	m.OperatorInGroup = controlGroup
	// The relay account behind `--remote` opens the same 0660 control socket;
	// its role is decided by uid, so group membership only grants the file
	// permission, never operator rights.
	relayInGroup := []string{"usermod", "-aG", controlGroup, cfg.RemoteControl.Account}
	for _, name := range accounts {
		if acc := f.Account(name); acc.Exists {
			if acc.CreatedBySetup() {
				// Left behind by an earlier setup (an interrupted apply, or a
				// state file that is gone): it is Smith's to remove later.
				note("account %s already exists (uid %d) and carries the setup stamp; reusing it as setup's own", name, acc.UID)
				m.Accounts[name], m.Groups[name] = "created", "created"
			} else {
				note("account %s already exists (uid %d); reusing it", name, acc.UID)
				m.Accounts[name] = "reused"
			}
			continue
		}
		m.Accounts[name] = "created"
		ids := alloc.Accounts[name]
		if _, groupExists := f.Groups[name]; groupExists {
			note("group %s already exists (gid %d) without an account, as an interrupted setup leaves it; reusing it", name, ids.GID)
			m.Groups[name] = "reused"
		} else {
			m.Groups[name] = "created"
			grpStep.Commands = append(grpStep.Commands, []string{"groupadd", "--system", "--gid", itoa(ids.GID), name})
		}
		useradd := []string{"useradd", "--system", "--uid", itoa(ids.UID), "--gid", itoa(ids.GID), "--password", "*", "--comment", hostfacts.SetupCommentPrefix + strings.TrimPrefix(name, "smith-")}
		switch name {
		case cfg.Runtime.Account:
			useradd = append(useradd, "--create-home", "--home-dir", "/var/lib/"+name, "--shell", fam.Nologin)
		case cfg.RemoteControl.Account:
			// The forced command runs through the login shell, so nologin
			// would break the relay (handover 18.1). The home is root-owned.
			useradd = append(useradd, "--no-create-home", "--home-dir", "/var/lib/"+name, "--shell", fam.Shell)
		default:
			useradd = append(useradd, "--no-create-home", "--home-dir", "/var/empty", "--shell", fam.Nologin)
		}
		grpStep.Commands = append(grpStep.Commands, append(useradd, name))
		grpStep.Rollback = append(grpStep.Rollback, []string{"userdel", name}, []string{"groupdel", name})
	}
	if vm {
		// /dev/kvm and /dev/vhost-vsock belong to root:kvm on every
		// supported distribution (0666 on Arch by udev, 0660 elsewhere); the
		// runtime account joins kvm so that QEMU can open them (ADR-0037
		// D1, ADR-0004). The group comes with the QEMU package, which the
		// packages step installs before this one, so the membership is
		// guarded rather than planned on the facts collected beforehand;
		// `smith doctor` (row vm-kvm-group) verifies it afterwards.
		grpStep.Commands = append(grpStep.Commands, []string{PrimIfGroup, "kvm", "--", "usermod", "-aG", "kvm", cfg.Runtime.Account})
		m.RuntimeInGroups = append(m.RuntimeInGroups, "kvm")
		if _, exists := f.Groups["kvm"]; !exists {
			note("group kvm does not exist yet; the QEMU package creates it, and %s joins it in the accounts step if it exists by then", cfg.Runtime.Account)
		}
	}
	grpStep.Commands = append(grpStep.Commands, relayInGroup,
		[]string{"install", "-d", "-m", "0755", "-o", "root", "-g", "root", "/var/empty"},
		[]string{"install", "-d", "-m", "0755", "-o", "root", "-g", "root", "/var/lib/" + cfg.RemoteControl.Account},
		[]string{"chmod", "0700", "/var/lib/" + cfg.Runtime.Account},
	)
	p.Steps = append(p.Steps, grpStep)

	// 4. Subordinate IDs.
	subRange := fmt.Sprintf("%d-%d", alloc.SubUID.Start, alloc.SubUID.End())
	subGRange := fmt.Sprintf("%d-%d", alloc.SubGID.Start, alloc.SubGID.End())
	subStep := Step{ID: "subids", Title: "Allocate subordinate UID/GID ranges", RequiresRoot: true,
		Rollback: [][]string{{"usermod", "--del-subuids", subRange, "--del-subgids", subGRange, cfg.Runtime.Account}}}
	if hasSubRange(f.SubUID, cfg.Runtime.Account, alloc.SubUID) && hasSubRange(f.SubGID, cfg.Runtime.Account, alloc.SubGID) {
		subStep.Description = fmt.Sprintf("%s already holds the ranges %s (uid) and %s (gid); nothing is added.", cfg.Runtime.Account, subRange, subGRange)
		// The range belongs to setup when the account does.
		m.SubIDsAdded = m.Accounts[cfg.Runtime.Account] == "created"
	} else {
		subStep.Description = fmt.Sprintf("Grants %s the ranges %s (uid) and %s (gid) for the rootless user namespace; the ranges do not overlap any existing entry in /etc/subuid or /etc/subgid.", cfg.Runtime.Account, subRange, subGRange)
		subStep.Commands = [][]string{{"usermod", "--add-subuids", subRange, "--add-subgids", subGRange, cfg.Runtime.Account}}
		m.SubIDsAdded = true
	}
	p.Steps = append(p.Steps, subStep)

	// 5. Linger.
	p.Steps = append(p.Steps, Step{ID: "linger", Title: "Enable lingering for the runtime account", RequiresRoot: true,
		Description: "Keeps the runtime account's systemd user manager, and with it rootless dockerd, running without a login session.",
		Commands:    [][]string{{"loginctl", "enable-linger", cfg.Runtime.Account}},
		Rollback:    [][]string{{"loginctl", "disable-linger", cfg.Runtime.Account}}})
	m.LingerEnabled = true

	// 6. Directories and configuration files.
	dirStep := Step{ID: "directories", Title: "Create state and configuration directories", RequiresRoot: true,
		Description: "Configuration is root-owned. The state directory belongs to the runtime account, is readable by the control group and only traversable (no listing) by everyone else, because smith-access must reach the access manifest and smith-egress the token directory beneath it; every child directory carries its own restrictive mode. The egress audit log directory belongs to the proxy account and carries the control group with the setgid bit, so the daemon can read what the proxy writes."}
	// The directories the runtime account will own are made by a guarded
	// primitive, not by `install -d`: on a re-apply they exist, the account
	// owns their parent, and `install -d` on a link the account planted
	// there would hand the link's target to that account.
	dirStep.Commands = [][]string{
		{"install", "-d", "-m", "0755", "-o", "root", "-g", "root", "/etc/smith"},
		{"install", "-d", "-m", "0755", "-o", "root", "-g", "root", "/etc/smith/nft"},
		{"install", "-d", "-m", "0755", "-o", "root", "-g", "root", filepath.Dir(DefaultStatePath)},
		{PrimInstallDir, cfg.Runtime.StateDir, "0751", cfg.Runtime.Account, controlGroup},
		{PrimInstallDir, filepath.Join(cfg.Runtime.StateDir, "identities"), "0700", cfg.Runtime.Account, cfg.Runtime.Account},
		{PrimInstallDir, filepath.Join(cfg.Runtime.StateDir, "access"), "0750", cfg.Runtime.Account, "smith-access"},
		// Per-sandbox host directories: the ssh identity and the access
		// binding of every sandbox, and for the VM backend its shares.
		{PrimInstallDir, filepath.Join(cfg.Runtime.StateDir, "sandboxes"), "0750", cfg.Runtime.Account, cfg.Runtime.Account},
		// The egress audit log: the proxy account writes it, and the setgid
		// bit hands every file to the control group, so smithd reads it for
		// `smith egress log` without joining the proxy's group (ADR-0006,
		// amendment of 23 November 2026). The proxy owns the directory and
		// could plant a link in it, hence the guarded primitive here too.
		{PrimInstallDir, AuditLogDir, "2750", cfg.Egress.ProxyAccount, controlGroup},
	}
	if vm {
		// The guest image store and the tools generations of the VM
		// backend (ADR-0037 D2 and D7): written by smithd as the runtime
		// account, readable by the control group so that doctor can look.
		dirStep.Commands = append(dirStep.Commands,
			[]string{PrimInstallDir, filepath.Join(cfg.Runtime.StateDir, "images"), "0750", cfg.Runtime.Account, controlGroup},
			[]string{PrimInstallDir, filepath.Join(cfg.Runtime.StateDir, "images", "vm"), "0750", cfg.Runtime.Account, controlGroup},
			[]string{PrimInstallDir, filepath.Join(cfg.Runtime.StateDir, "tools"), "0755", cfg.Runtime.Account, cfg.Runtime.Account},
		)
	}
	lockPath := installedLockPath(in.ConfigPath)
	if in.LockContent != "" {
		lockFC := FileChange{Path: lockPath, Mode: 0o644, Owner: "root", Group: "root", Content: in.LockContent}
		dirStep.Files = append(dirStep.Files, lockFC)
		recordFile("directories", lockFC, false)
	} else {
		note("no image lock content was given; %s is not installed and runtime.image_lock keeps whatever the configuration says", lockPath)
	}
	if !in.ConfigExists {
		rendered := installedConfig(cfg, lockPath, in.LockContent != "")
		content, err := RenderConfig(rendered, false)
		if err != nil {
			return nil, err
		}
		fc := FileChange{Path: in.ConfigPath, Mode: 0o644, Owner: "root", Group: "root", Content: content}
		dirStep.Files = append(dirStep.Files, fc)
		recordFile("directories", fc, true)
	} else {
		note("%s exists and is left untouched", in.ConfigPath)
	}
	// The reference copy carries this version's defaults whatever the
	// operator's file says, and every run rewrites it (ADR-0034 D4).
	reference, err := RenderConfig(InstalledConfig(in.ConfigPath, in.LockContent != ""), true)
	if err != nil {
		return nil, err
	}
	referenceFC := FileChange{Path: ReferenceConfigPath(in.ConfigPath), Mode: 0o644, Owner: "root", Group: "root", Content: reference}
	dirStep.Files = append(dirStep.Files, referenceFC)
	recordFile("directories", referenceFC, false)
	allow, err := renderTemplate("egress-allowlist.yaml", nil)
	if err != nil {
		return nil, err
	}
	allowFC := FileChange{Path: cfg.Egress.Allowlist, Mode: 0o644, Owner: "root", Group: "root", Content: allow}
	dirStep.Files = append(dirStep.Files, allowFC)
	recordFile("directories", allowFC, true)
	// Root-owned constraint sets for the SSH helpers: the AuthorizedKeysCommand
	// policy (handover 14.2) and the operator relay configuration (14.3).
	policyJSON, err := renderAccessPolicy(cfg, in.Answers.RemoteAccess, fam.Libexec)
	if err != nil {
		return nil, err
	}
	policyFC := FileChange{Path: "/etc/smith/access-policy.json", Mode: 0o644, Owner: "root", Group: "root", Content: policyJSON}
	dirStep.Files = append(dirStep.Files, policyFC)
	recordFile("directories", policyFC, false)
	relayJSON, err := renderControlRelay(cfg)
	if err != nil {
		return nil, err
	}
	relayFC := FileChange{Path: "/etc/smith/control-relay.json", Mode: 0o644, Owner: "root", Group: "root", Content: relayJSON}
	dirStep.Files = append(dirStep.Files, relayFC)
	recordFile("directories", relayFC, false)
	p.Steps = append(p.Steps, dirStep)

	// 7. Rootless Docker for the runtime account.
	setuptool := filepath.Join(fam.RootlessBin, "dockerd-rootless-setuptool.sh")
	envPath := "PATH=" + fam.RootlessBin + ":/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"
	// machinectl shell never propagates the exit status of what it runs, so
	// a failed setuptool would look like success. systemd-run in the
	// account's user manager does propagate it, and gives the command the
	// same XDG_RUNTIME_DIR and session bus.
	shellAs := func(argv ...string) []string {
		return append(asUser(cfg.Runtime.Account, envPath), argv...)
	}
	proxyConf, err := renderTemplate("dockerd-proxy.conf", map[string]any{"ProxyPort": cfg.Egress.ProxyPort})
	if err != nil {
		return nil, err
	}
	dropIn := FileChange{Path: fmt.Sprintf("/var/lib/%s/.config/systemd/user/docker.service.d/10-smith-proxy.conf", cfg.Runtime.Account), Mode: 0o644, Owner: cfg.Runtime.Account, Group: cfg.Runtime.Account, Content: proxyConf}
	dockerStep := Step{ID: "rootless-docker", Title: "Install rootless Docker for the runtime account", RequiresRoot: true,
		Description: fmt.Sprintf("Starts the runtime account's user manager and runs Docker's own dockerd-rootless-setuptool.sh inside that manager through systemd-run, which provides XDG_RUNTIME_DIR and the session bus the tool needs and reports the tool's exit status. --force only skips the abort that fires when a rootful Docker is also running; the rootful daemon is not modified. The daemon socket becomes /run/user/%d/docker.sock and the step fails if it does not appear.", runtimeUID),
		Files:       []FileChange{dropIn},
		Commands: [][]string{
			{"systemctl", "start", fmt.Sprintf("user@%d.service", runtimeUID)},
			// The drop-in above is new to the user manager, and the
			// setuptool inspects docker.service; without a reload first it
			// prints a "unit file changed on disk" warning that reads like
			// a failure in the step output.
			shellAs("systemctl", "--user", "daemon-reload"),
			shellAs(setuptool, "install", "--force"),
			shellAs("systemctl", "--user", "daemon-reload"),
			// Restarting rootless dockerd stops every container of every
			// sandbox. Only a changed drop-in justifies that; the first
			// apply writes it and restarts, a re-apply with the same content
			// leaves the sandboxes running.
			append([]string{PrimIfWritten, dropIn.Path, "--"}, shellAs("systemctl", "--user", "restart", "docker.service")...),
			{PrimRequireExists, fmt.Sprintf("/run/user/%d/docker.sock", runtimeUID)},
		},
		Rollback: [][]string{shellAs(setuptool, "uninstall")}}
	p.Steps = append(p.Steps, dockerStep)
	recordFile("rootless-docker", dockerStep.Files[0], false)
	m.RootlessDockerInstall = true

	// 8. systemd units and the aggregate slice limits. Each unit is a static
	// part plus a host drop-in (ADR-0017 D1): the static part carries what
	// the code decides and is written by setup only in tarball mode, because
	// in package mode the package put it in paths.Unitdir; the drop-in
	// carries the runtime uid and the proxy port and is written in both
	// modes. There is no relay unit to install: smithd starts each relay as
	// a transient unit in the runtime account's user manager (ADR-0008
	// option B), or as a detached process where that manager is missing.
	// Uninstall still stops and removes the smith-ingress@.service template
	// on hosts that got it from an install older than that decision.
	unitStep := Step{ID: "systemd-units", Title: "Install Smith systemd units and aggregate limits", RequiresRoot: true,
		Description: fmt.Sprintf("smithd runs as %s in the system slice (ADR-0003); rootless dockerd and every container stay under user-%d.slice, which receives the aggregate CPU weight, memory and task limits from the configuration.", cfg.Runtime.Account, runtimeUID)}
	if paths.Package() {
		unitStep.Description += fmt.Sprintf(" The unit files themselves belong to the package (%s) and are only checked here; setup writes the host values into %s drop-ins next to them under /etc.", paths.Unitdir, HostDropInName)
		present := map[string]bool{}
		for _, name := range in.UnitFiles {
			present[name] = true
		}
		for _, name := range SystemUnits {
			if !present[name] {
				block("static unit %s is missing; the package should have installed it. Reinstall the package, then plan again", StaticUnitPath(name))
			}
		}
	} else {
		unitStep.Description += fmt.Sprintf(" The unit files are written to %s and the host values into %s drop-ins next to them.", paths.Unitdir, HostDropInName)
	}
	hv := HostValues{RuntimeUID: runtimeUID, ProxyPort: cfg.Egress.ProxyPort, VMBackend: cfg.Backends.QEMU.Enabled}
	for _, name := range SystemUnits {
		staticPath := StaticUnitPath(name)
		if paths.Package() {
			// The plan is built as the operator and applied as root later;
			// a package removed in between must fail the step, not leave a
			// drop-in for a unit that is not there.
			unitStep.Commands = append(unitStep.Commands, []string{PrimRequireExists, staticPath})
		} else {
			content, err := StaticUnit(name)
			if err != nil {
				return nil, err
			}
			unitFC := FileChange{Path: staticPath, Mode: 0o644, Owner: "root", Group: "root", Content: content}
			unitStep.Files = append(unitStep.Files, unitFC)
			unitStep.Rollback = append(unitStep.Rollback, []string{"rm", "-f", staticPath})
			recordFile("systemd-units", unitFC, false)
		}
		dropin, err := HostDropIn(name, hv)
		if err != nil {
			return nil, err
		}
		if dropin != "" {
			dropPath := HostDropInPath(name)
			dropFC := FileChange{Path: dropPath, Mode: 0o644, Owner: "root", Group: "root", Content: dropin}
			unitStep.Files = append(unitStep.Files, dropFC)
			unitStep.Rollback = append(unitStep.Rollback, []string{"rm", "-f", dropPath}, rmdirIfEmpty(filepath.Dir(dropPath)))
			recordFile("systemd-units", dropFC, false)
		}
		m.Units = append(m.Units, name)
	}
	unitStep.Commands = append(unitStep.Commands, []string{"systemctl", "daemon-reload"})
	limits, err := renderTemplate("user-slice-limits.conf", map[string]any{
		"CPUWeight":  cfg.Resources.Aggregate.CPUWeight,
		"MemoryHigh": int64(cfg.Resources.Aggregate.MemoryHigh),
		"MemoryMax":  int64(cfg.Resources.Aggregate.MemoryMax),
		"TasksMax":   cfg.Resources.Aggregate.PidsMax,
	})
	if err != nil {
		return nil, err
	}
	slicePath := fmt.Sprintf("/etc/systemd/system/user-%d.slice.d/50-smith-limits.conf", runtimeUID)
	sliceFC := FileChange{Path: slicePath, Mode: 0o644, Owner: "root", Group: "root", Content: limits}
	unitStep.Files = append(unitStep.Files, sliceFC)
	unitStep.Rollback = append(unitStep.Rollback, []string{"rm", "-f", slicePath}, []string{"systemctl", "daemon-reload"})
	recordFile("systemd-units", sliceFC, false)
	p.Steps = append(p.Steps, unitStep)

	// 9. nftables.
	// The relay pool is admitted on loopback because smithd runs as the
	// runtime UID and reaches each sandbox's relay there (ADR-0002 addendum).
	// Keyed on the control group as well: the rootless network driver runs
	// as the same uid, and a uid-only rule would let sandboxes reach the
	// relays through the gateway address (nft.RelayPool).
	relays := nft.RelayPool{}
	if len(cfg.Access.HostPortPool) == 2 {
		relays = nft.RelayPool{Low: cfg.Access.HostPortPool[0], High: cfg.Access.HostPortPool[1],
			ControlGID: p.Allocation.Groups[controlGroup], ControlGroup: controlGroup}
	}
	ruleset := RenderEgressRuleset(runtimeUID, cfg.Egress.ProxyPort, relays)
	if strings.Contains(ruleset, PlaceholderMarker) {
		block("egress nftables ruleset renderer is not wired in; the plan carries a placeholder")
	}
	var iface *hostfacts.Interface
	if in.Answers.RemoteAccess {
		if ifc, ok := f.Interface(in.Answers.Interface); ok {
			iface = &ifc
			ruleset += renderSSHRestriction(ifc.Name, f.SSHD.Port)
			// The table admits established flows, so the session that runs
			// this plan survives; the next login must come through the
			// chosen interface, which the operator should know before
			// closing this one.
			if f.SSHSession != nil && !interfaceHasAddress(ifc, f.SSHSession.ServerIP) {
				note("your current SSH session reached this host on %s, which is not an address of %s; after the apply, new SSH logins reach it only through %s (this session stays up), so make sure that route works before you log out", f.SSHSession.ServerIP, ifc.Name, ifc.Name)
			}
		}
	}
	p.Steps = append(p.Steps, Step{ID: "nftables", Title: "Install Smith nftables rules", RequiresRoot: true,
		Description: "Writes the smith_egress table keyed on the runtime UID (ADR-0002) and, with remote access, the smith_ssh table that only admits the sshd port on the chosen private interface. The ruleset is syntax-checked here and loaded by smith-nft.service.",
		Files:       []FileChange{{Path: "/etc/smith/nft/smith.nft", Mode: 0o644, Owner: "root", Group: "root", Content: ruleset}},
		Commands:    [][]string{{"nft", "-c", "-f", "/etc/smith/nft/smith.nft"}},
		Rollback:    [][]string{{"nft", "delete", "table", "inet", "smith_egress"}, {"nft", "delete", "table", "inet", "smith_ssh"}}})
	recordFile("nftables", FileChange{Path: "/etc/smith/nft/smith.nft", Content: ruleset}, false)

	// 10. Host sshd, only with remote access.
	if in.Answers.RemoteAccess {
		// The first apply enables sshd, so on a re-apply it is active; the
		// decision to restrict logins to the Smith accounts must not silently
		// disappear because of that. It stays whenever setup itself enabled
		// sshd on this host.
		enabledBySetup := in.Previous != nil && in.Previous.Installed != nil && in.Previous.Installed.SSHDEnabledBySetup
		allowUsers := (f.SSHD.Active != hostfacts.Yes && len(f.SSHD.OtherDropIns) == 0) || enabledBySetup
		dropin, err := renderTemplate("sshd-10-smith.conf", map[string]any{"AllowUsers": allowUsers, "Libexec": fam.Libexec})
		if err != nil {
			return nil, err
		}
		dropinFC := FileChange{Path: f.SSHD.DropInPath, Mode: 0o644, Owner: "root", Group: "root", Content: dropin}
		sshStep := Step{ID: "sshd", Title: "Configure host sshd for the Smith gateway and operator accounts", RequiresRoot: true,
			Files: []FileChange{dropinFC}, RevertFilesOnFailure: true}
		recordFile("sshd", dropinFC, false)
		m.SSHDDropIn, m.SSHDService = f.SSHD.DropInPath, f.SSHD.ServiceName
		switch {
		case allowUsers && enabledBySetup:
			sshStep.Description = "sshd was enabled by an earlier setup on this host, so the drop-in keeps restricting logins to smith-gateway and smith-operator and passwords disabled."
		case allowUsers:
			sshStep.Description = "sshd is not active and carries no operator customization, so the drop-in restricts logins to smith-gateway and smith-operator and disables passwords globally; your own account is not opened."
		default:
			sshStep.Description = "sshd is already configured on this host, so the drop-in only adds the Match blocks for the Smith accounts and never touches AllowUsers or global authentication settings."
		}
		switch f.SSHD.ConfigIncludesDropIns {
		case hostfacts.No:
			// The edit to a file setup does not own is fenced (ADR-0014):
			// uninstall removes exactly the fenced lines and nothing else.
			sshStep.Files = append([]FileChange{{Path: "/etc/ssh/sshd_config", Mode: 0o644, Owner: "root", Group: "root",
				Content: Fenced("Include /etc/ssh/sshd_config.d/*.conf") + f.SSHD.ConfigContent}}, sshStep.Files...)
			sshStep.Description += " sshd_config had no Include of sshd_config.d, so one is prepended inside smith fence markers (it must precede any Match block)."
			m.SharedFileEdits = append(m.SharedFileEdits, "/etc/ssh/sshd_config")
		case hostfacts.Unknown:
			note("sshd_config was not readable; verify it includes sshd_config.d/*.conf before the first Match block")
		}
		// A host where sshd never ran has no host keys yet, and `sshd -t`
		// refuses to run without them ("no hostkeys available"); ssh-keygen
		// -A creates only the missing ones, exactly what the distribution's
		// key generation unit would do on the first start.
		sshStep.Commands = [][]string{
			{"ssh-keygen", "-A"},
			{"sshd", "-t"},
			{"sshd", "-T", "-C", "user=" + cfg.Access.GatewayAccount + ",host=localhost,addr=127.0.0.1"},
		}
		switch {
		case f.SSHD.Active == hostfacts.Yes && f.SSHD.SocketActivated:
			// The service may be inactive right now (sshd starts on demand
			// from the socket); a plain reload of an inactive unit fails,
			// and the next connection starts sshd with the new config.
			sshStep.Commands = append(sshStep.Commands, []string{"systemctl", "reload-or-try-restart", f.SSHD.ServiceName})
			sshStep.Description += " sshd on this host is socket-activated (" + f.SSHD.SocketUnit + "), so the running instance, if any, is reloaded and the next connection starts with the new configuration."
		case f.SSHD.Active == hostfacts.Yes:
			sshStep.Commands = append(sshStep.Commands, []string{"systemctl", "reload", f.SSHD.ServiceName})
		default:
			sshStep.Commands = append(sshStep.Commands, []string{"systemctl", "enable", "--now", f.SSHD.ServiceName})
			sshStep.Rollback = append(sshStep.Rollback, []string{"systemctl", "disable", "--now", f.SSHD.ServiceName})
			m.SSHDEnabledBySetup = true
		}
		if enabledBySetup {
			m.SSHDEnabledBySetup = true
		}
		sshStep.Rollback = append(sshStep.Rollback, []string{"rm", "-f", f.SSHD.DropInPath}, []string{"systemctl", "reload", f.SSHD.ServiceName})
		p.Steps = append(p.Steps, sshStep)
	} else {
		note("remote access disabled: host sshd, gateway and operator accounts' SSH paths are not configured")
	}

	// 11. Services.
	p.Steps = append(p.Steps, Step{ID: "services", Title: "Enable and start Smith services", RequiresRoot: true,
		Description: "Loads the nftables rules, starts the egress proxy and the daemon, and checks that all three are still active a moment later, so a daemon that dies right after start fails the step instead of passing it. On a re-apply the ruleset is reloaded and smithd and smith-egress are restarted only when their binary, their unit file or their host drop-in changed since they started; sandboxes survive a daemon restart.",
		Commands: [][]string{
			{"systemctl", "enable", "--now", "smith-nft.service", "smith-egress.service", "smithd.service"},
			// A re-apply may have changed the ruleset; the tables carry
			// destroy lines, so re-running the loader is idempotent.
			{"systemctl", "reload-or-restart", "smith-nft.service"},
			// The static unit and the host drop-in are passed as well: a
			// rewritten unit file only takes effect on a restart, and the
			// daemon may already run the installed binary while predating
			// the change. A package upgrade rewrites the static unit, a
			// re-apply the drop-in; either one is a reason to restart.
			restartIfReplaced("smithd.service", binaryPath("smithd"), StaticUnitPath("smithd.service"), HostDropInPath("smithd.service")),
			restartIfReplaced("smith-egress.service", binaryPath("smith-egress"), StaticUnitPath("smith-egress.service"), HostDropInPath("smith-egress.service")),
			{PrimRequireActive, "smith-nft.service", "smith-egress.service", "smithd.service"},
		},
		Rollback: [][]string{{"systemctl", "disable", "--now", "smithd.service", "smith-egress.service", "smith-nft.service"}}})

	// 12. Herdr client, as the operator.
	if t, ok := f.Tools["herdr"]; ok && t.Present && !in.Answers.InstallHerdr {
		note("herdr %s is already installed for the operator; the installer step is skipped", t.Version)
	}
	if in.Answers.InstallHerdr {
		p.Steps = append(p.Steps, Step{ID: "herdr-client", Title: "Install the Herdr client for the operator", RequiresRoot: false,
			Description: "Runs as the operator, never as root: setup downloads https://herdr.dev/install.sh to a file, shows its size and SHA-256, lets you read it, and only then executes it from the file with HERDR_INSTALL_DIR set. The installer itself verifies the binary against the release manifest. Afterwards the installed version is compared with the image lock."})
	}

	// 13. Operator's SSH key, as the operator.
	p.Steps = append(p.Steps, Step{ID: "client", Title: "Prepare the operator's SSH key", RequiresRoot: false,
		Description: "Runs as the operator, never as root, right after this plan when `smith install` runs at a terminal, or later as `smith install --only client`: generates ~/.ssh/id_ed25519_smith when it is missing (ssh-keygen asks for a passphrase), adds a fenced Include of the Smith alias file to ~/.ssh/config (--no-ssh-config only prints it), offers to register the key for all sandboxes, and offers shell completion for the login shell when no system-wide script is installed."})

	// 14. State.
	p.Steps = append(p.Steps, Step{ID: "state", Title: "Record setup-state", RequiresRoot: true,
		Description: fmt.Sprintf("Writes %s with the resolved UIDs, subordinate ranges, interface and component versions; smithd and doctor compare the live host against it on every start.", in.StatePath)})

	// State content.
	if in.Previous != nil {
		m.mergePrevious(in.Previous.Installed)
	}
	st := State{Version: 1, HostID: p.HostID, Family: string(f.Family), Accounts: alloc.Accounts, Groups: alloc.Groups, Installed: m,
		SubUID: alloc.SubUID, SubGID: alloc.SubGID, RemoteAccess: in.Answers.RemoteAccess, GatewayHost: in.Answers.GatewayHost,
		EgressPort: cfg.Egress.ProxyPort, Adapters: append([]string{}, in.Answers.Adapters...), Components: map[string]ComponentRecord{}}
	if iface != nil {
		if pfx := iface.PrimaryPrefix(); pfx != nil {
			fam := "ipv4"
			if pfx.IP.To4() == nil {
				fam = "ipv6"
			}
			st.Interface = &InterfaceRecord{Name: iface.Name, Family: fam, Prefix: pfx.String()}
		} else {
			st.Interface = &InterfaceRecord{Name: iface.Name}
		}
	}
	if in.Lock != nil {
		for name, c := range in.Lock.HostComponents {
			st.Components[name] = ComponentRecord{Version: c.Version, SHA256: c.SHA256}
		}
		if h, ok := in.Lock.Components["herdr"]; ok {
			st.Components["herdr"] = ComponentRecord{Version: h.Version}
		}
	}
	p.State = st

	if len(f.SelectableInterfaces()) == 0 && in.Answers.RemoteAccess {
		note("no VPN or LAN candidate interface was detected; the chosen interface was validated by name only")
	}
	return p, nil
}

// interfaceHasAddress reports whether ip is one of the interface's own
// addresses.
func interfaceHasAddress(ifc hostfacts.Interface, ip net.IP) bool {
	for _, a := range ifc.Addrs {
		if a != nil && a.IP != nil && a.IP.Equal(ip) {
			return true
		}
	}
	return false
}

// renderSSHRestriction admits new sshd connections only on the chosen
// interface. Established flows pass whatever interface they arrived on: the
// operator's own session, which carries the apply, must survive the moment
// the table loads, and the restriction is about who may connect from now
// on, not about cutting what is already connected.
func renderSSHRestriction(iface string, port int) string {
	return fmt.Sprintf(`
# Host sshd reachable only on the private interface chosen at setup.
destroy table inet smith_ssh
table inet smith_ssh {
	chain input {
		type filter hook input priority -10; policy accept;
		ct state established,related accept
		iifname "lo" tcp dport %d accept
		iifname %q tcp dport %d accept
		tcp dport %d counter drop
	}
}
`, port, iface, port, port)
}

func renderTemplate(name string, data any) (string, error) {
	raw, err := templateFS.ReadFile("templates/" + name)
	if err != nil {
		return "", ops.Wrap(ops.CategoryInternal, err, "missing embedded template "+name)
	}
	tmpl, err := template.New(name).Option("missingkey=error").Parse(string(raw))
	if err != nil {
		return "", ops.Wrap(ops.CategoryInternal, err, "template "+name+" does not parse")
	}
	var buf bytes.Buffer
	if err := tmpl.Execute(&buf, data); err != nil {
		return "", ops.Wrap(ops.CategoryInternal, err, "template "+name+" failed")
	}
	return buf.String(), nil
}

// installedConfig is cfg as `smith install` writes it to a fresh host: it
// points at the installed lock copy rather than the repository path the
// defaults carry, and turns the sandbox proxy on, because this install has
// smith-egress and the nftables rule (ADR-0009). The default is false for a
// daemon run from a build tree, where no proxy answers.
func installedConfig(cfg *config.Config, lockPath string, lockInstalled bool) *config.Config {
	rendered := *cfg
	if lockInstalled {
		rendered.Runtime.ImageLock = lockPath
	}
	rendered.Egress.SandboxProxy = true
	return &rendered
}

// InstalledConfig is the configuration a fresh install at configPath writes
// with this version's defaults. `smith doctor` compares the operator's file
// with it (ADR-0034 D5).
func InstalledConfig(configPath string, lockInstalled bool) *config.Config {
	return installedConfig(config.Default(), installedLockPath(configPath), lockInstalled)
}

// ReferenceConfigPath is the reference copy next to the configuration.
func ReferenceConfigPath(configPath string) string {
	return filepath.Join(filepath.Dir(configPath), "config.reference.yaml")
}

// RenderConfig writes cfg through the commented template (ADR-0034 D1):
// every value explicitly, except sandbox_defaults.image while it is the
// image the lock builds. reference selects the header of the reference copy.
func RenderConfig(cfg *config.Config, reference bool) (string, error) {
	raw, err := templateFS.ReadFile("templates/config.yaml")
	if err != nil {
		return "", ops.Wrap(ops.CategoryInternal, err, "missing embedded template config.yaml")
	}
	tmpl, err := template.New("config.yaml").Option("missingkey=error").Funcs(template.FuncMap{
		"y":     yamlScalar,
		"ints":  yamlIntList,
		"quota": yamlQuota,
	}).Parse(string(raw))
	if err != nil {
		return "", ops.Wrap(ops.CategoryInternal, err, "template config.yaml does not parse")
	}
	data := struct {
		*config.Config
		Reference   bool
		ImagePinned bool
	}{cfg, reference, cfg.SandboxDefaults.Image != config.Default().SandboxDefaults.Image}
	var buf bytes.Buffer
	if err := tmpl.Execute(&buf, data); err != nil {
		return "", ops.Wrap(ops.CategoryInternal, err, "template config.yaml failed")
	}
	return buf.String(), nil
}

// yamlScalar spells a string as a YAML scalar, quoted only where YAML needs
// it.
func yamlScalar(s string) (string, error) {
	out, err := yaml.Marshal(s)
	return strings.TrimSuffix(string(out), "\n"), err
}

func yamlIntList(v []int) string {
	parts := make([]string, len(v))
	for i, n := range v {
		parts[i] = strconv.Itoa(n)
	}
	return "[" + strings.Join(parts, ", ") + "]"
}

func yamlQuota(q *float64) string {
	if q == nil {
		return "null"
	}
	return strconv.FormatFloat(*q, 'f', -1, 64)
}

func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func itoa(n int) string { return fmt.Sprintf("%d", n) }

// asUser runs argv inside the account's systemd user manager through
// systemd-run: the exit status comes back (machinectl shell drops it), the
// manager provides XDG_RUNTIME_DIR and DBUS_SANDBOX_BUS_ADDRESS, and PATH is
// set explicitly because the manager's default is minimal.
func asUser(account, envPath string) []string {
	return []string{"systemd-run", "--machine=" + account + "@.host", "--user", "--pipe", "--wait", "--collect", "--quiet", "/usr/bin/env", envPath}
}
