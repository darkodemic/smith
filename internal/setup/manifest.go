package setup

import (
	"crypto/sha256"
	"encoding/hex"
	"path/filepath"
	"sort"
	"strings"

	"github.com/darkodemic/smith/internal/hostfacts"
)

// Manifest records what an applied plan actually put on the host, so that
// uninstall removes exactly that and never something that was there before
// (ADR-0014). It is derived from the plan at build time and completed with
// file checksums at apply time; the state file carries it.
type Manifest struct {
	// Mode is the install mode of the build that applied the plan
	// (paths.Mode): tarball, where setup installed the binaries and the unit
	// files, or package, where the package did and setup wrote only the host
	// drop-ins. An empty value is a manifest written before the field
	// existed, which was always a tarball install. Uninstall reads it so
	// that a package's files are never touched (ADR-0017 D1).
	Mode string `json:"mode,omitempty"`
	// Files are the files setup wrote, with the SHA-256 of what it wrote.
	// Unit files setup wrote (tarball mode) and the host drop-ins (both
	// modes) are in here under the step systemd-units; in package mode the
	// static units are the package's and are not listed.
	// Editable files (the configuration and the egress allowlist) are the
	// operator's to change, so uninstall keeps them unless data is purged;
	// every other file is removed only while its checksum still matches.
	Files []ManifestFile `json:"files"`
	// Binaries and Downloads are installed by copying, so their checksums
	// are taken from the installed files after the copy.
	Binaries  []ManifestFile `json:"binaries"`
	Downloads []ManifestFile `json:"downloads,omitempty"`
	// Symlinks are links setup created to files it does not own, so their
	// content has no checksum worth recording: uninstall removes a link
	// only while it still points where setup pointed it.
	Symlinks []ManifestLink `json:"symlinks,omitempty"`
	// Accounts and Groups map a name to "created" or "reused". Only what
	// setup created is ever deleted.
	Accounts map[string]string `json:"accounts"`
	Groups   map[string]string `json:"groups"`
	// OperatorInGroup names the group setup added the operator to.
	OperatorInGroup string `json:"operator_in_group,omitempty"`
	// RuntimeInGroups lists the pre-existing groups setup added the runtime
	// account to (kvm for the VM backend, ADR-0037 D1); uninstall removes
	// those memberships through @if-member before any account is deleted.
	RuntimeInGroups []string `json:"runtime_in_groups,omitempty"`
	// VMBackend records that the install was planned with backends.qemu
	// enabled: uninstall then powers off the VM runtimes of the runtime
	// account before the daemon's data is touched (ADR-0014 amendment of
	// 2026-10-30).
	VMBackend bool   `json:"vm_backend,omitempty"`
	Operator  string `json:"operator,omitempty"`
	// SharedFileEdits lists files setup does not own but edited inside
	// fence markers; uninstall strips the fenced block and nothing else.
	SharedFileEdits []string `json:"shared_file_edits,omitempty"`
	// Units are the systemd units setup enabled, by unit name. Which of
	// their files setup wrote is in Files; uninstall disables every unit
	// here and removes only the files recorded there.
	Units []string `json:"units"`
	// Packages were installed from the distribution repositories. They are
	// host dependencies and are never removed; uninstall lists them.
	Packages []string `json:"packages,omitempty"`
	// Flags for steps that have no file to check.
	LingerEnabled         bool   `json:"linger_enabled"`
	SubIDsAdded           bool   `json:"subids_added"`
	RootlessDockerInstall bool   `json:"rootless_docker_installed"`
	SSHDEnabledBySetup    bool   `json:"sshd_enabled_by_setup"`
	SSHDService           string `json:"sshd_service,omitempty"`
	SSHDDropIn            string `json:"sshd_drop_in,omitempty"`
	// RuntimeAccount and RuntimeHome name the account whose home holds the
	// rootless Docker data root, that is, every sandbox volume and image.
	RuntimeAccount string `json:"runtime_account"`
	RuntimeHome    string `json:"runtime_home"`
	RuntimeUID     int    `json:"runtime_uid"`
	StateDir       string `json:"state_dir"`
	ConfigDir      string `json:"config_dir"`
	ConfigPath     string `json:"config_path"`
	// OperatorHome is the root-owned home of the operator relay account.
	OperatorRelayHome string `json:"operator_relay_home,omitempty"`
}

// ManifestFile is one installed file.
// ManifestLink is a symbolic link setup created.
type ManifestLink struct {
	Path   string `json:"path"`
	Target string `json:"target"`
	Step   string `json:"step,omitempty"`
}

type ManifestFile struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256,omitempty"`
	// Editable marks files the operator is expected to change after setup.
	Editable bool `json:"editable,omitempty"`
	// Step is the plan step that installed the file.
	Step string `json:"step,omitempty"`
}

// Fenced wraps body in the fence markers. The result always ends with a
// newline so that it can be prepended to an existing file verbatim.
func Fenced(body string) string {
	body = strings.TrimRight(body, "\n")
	return hostfacts.SmithFenceBegin + " (managed by `smith install`; removed by `smith uninstall`)\n" +
		body + "\n" + hostfacts.SmithFenceEnd + "\n"
}

// StripFenced removes the fenced block from content: the line carrying the
// begin marker, everything up to and including the line carrying the end
// marker, and nothing else. The second result is false when no complete
// fence exists, in which case content is returned unchanged; a begin marker
// without an end marker is deliberately left alone rather than guessed at.
func StripFenced(content string) (string, bool) {
	lines := strings.SplitAfter(content, "\n")
	begin, end := -1, -1
	for i, l := range lines {
		t := strings.TrimSpace(l)
		switch {
		case begin < 0 && strings.HasPrefix(t, hostfacts.SmithFenceBegin):
			begin = i
		case begin >= 0 && end < 0 && strings.HasPrefix(t, hostfacts.SmithFenceEnd):
			end = i
		}
	}
	if begin < 0 || end < 0 || end < begin {
		return content, false
	}
	out := append([]string{}, lines[:begin]...)
	out = append(out, lines[end+1:]...)
	return strings.Join(out, ""), true
}

// contentSHA256 is the checksum manifest files carry for content the plan
// writes verbatim.
func contentSHA256(content string) string {
	sum := sha256.Sum256([]byte(content))
	return hex.EncodeToString(sum[:])
}

// file looks up a manifest file by path.
func (m *Manifest) file(path string) (ManifestFile, bool) {
	for _, f := range m.Files {
		if f.Path == path {
			return f, true
		}
	}
	return ManifestFile{}, false
}

// created reports whether setup created the account.
func (m *Manifest) created(account string) bool {
	return m != nil && m.Accounts[account] == "created"
}

// sortedKeysOf returns map keys in a stable order for rendering and tests.
func sortedKeysOf(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// downloadTargets lists the files a Download leaves on the host: the
// destination itself, or every unpacked member under it.
func downloadTargets(d Download) []string {
	if d.Unpack == nil {
		return []string{d.Dest}
	}
	var out []string
	for _, m := range d.Unpack.Members {
		parts := strings.Split(strings.TrimPrefix(m, "./"), "/")
		if d.Unpack.Strip >= len(parts) {
			continue
		}
		out = append(out, filepath.Join(d.Dest, filepath.Join(parts[d.Unpack.Strip:]...)))
	}
	return out
}

// mergePrevious keeps the "created" marks of an earlier manifest. A re-run of
// setup on an installed host sees every account as existing and would
// otherwise record them all as reused, after which uninstall would refuse
// to delete accounts setup itself created.
func (m *Manifest) mergePrevious(prev *Manifest) {
	if prev == nil {
		return
	}
	for name, mark := range prev.Accounts {
		if mark == "created" {
			if _, ok := m.Accounts[name]; ok {
				m.Accounts[name] = "created"
			}
		}
	}
	for name, mark := range prev.Groups {
		if mark == "created" {
			if _, ok := m.Groups[name]; ok {
				m.Groups[name] = "created"
			}
		}
	}
	if prev.LingerEnabled {
		m.LingerEnabled = true
	}
	if prev.SubIDsAdded {
		m.SubIDsAdded = true
	}
	if prev.SSHDEnabledBySetup {
		m.SSHDEnabledBySetup = true
	}
	if prev.RootlessDockerInstall {
		m.RootlessDockerInstall = true
	}
	for _, e := range prev.SharedFileEdits {
		found := false
		for _, cur := range m.SharedFileEdits {
			if cur == e {
				found = true
			}
		}
		if !found {
			m.SharedFileEdits = append(m.SharedFileEdits, e)
		}
	}
	for _, f := range prev.Files {
		if _, ok := m.file(f.Path); !ok && f.Editable {
			// A configuration setup wrote earlier and left untouched now
			// still belongs to the installation.
			m.Files = append(m.Files, f)
		}
	}
}

// restrictTo returns the part of the manifest that an apply actually put on
// the host when it stopped at failed: everything from completed steps, plus
// the files of the failed step (a step writes its files before it runs its
// commands), unless that step reverted them on failure. Flags of the failed
// step are not carried, because the command that would have made them true
// did not run.
func (m *Manifest) restrictTo(done map[string]bool, failed string, filesReverted bool) *Manifest {
	if m == nil {
		return nil
	}
	cp := *m
	cp.Files = nil
	for _, f := range m.Files {
		if done[f.Step] || (f.Step == failed && !filesReverted) {
			cp.Files = append(cp.Files, f)
		}
	}
	if !done["binaries"] {
		cp.Binaries = nil
	}
	// Downloads run before the commands of their step, so the files may
	// exist when that step failed; the packages exist only when the step
	// that installs them finished. The step carrying the downloads is
	// "packages" in tarball mode and "rootless-scripts" in package mode.
	cp.Downloads = nil
	for _, d := range m.Downloads {
		if done[d.Step] || d.Step == failed {
			cp.Downloads = append(cp.Downloads, d)
		}
	}
	if !done["packages"] {
		cp.Packages = nil
	}
	// A link is made by a command, so it exists only if its step finished.
	cp.Symlinks = nil
	for _, l := range m.Symlinks {
		if done[l.Step] {
			cp.Symlinks = append(cp.Symlinks, l)
		}
	}
	if !done["accounts"] {
		cp.Accounts, cp.Groups, cp.OperatorInGroup = map[string]string{}, map[string]string{}, ""
	}
	cp.SubIDsAdded = m.SubIDsAdded && done["subids"]
	cp.LingerEnabled = m.LingerEnabled && done["linger"]
	cp.RootlessDockerInstall = m.RootlessDockerInstall && done["rootless-docker"]
	cp.Units = nil
	if done["systemd-units"] {
		cp.Units = append([]string(nil), m.Units...)
	}
	if !done["sshd"] {
		cp.SSHDEnabledBySetup = false
		if failed != "sshd" || filesReverted {
			cp.SSHDDropIn, cp.SharedFileEdits = "", nil
		}
	}
	return &cp
}
