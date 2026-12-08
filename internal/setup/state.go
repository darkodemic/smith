package setup

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"sort"
	"syscall"
	"time"

	"github.com/darkodemic/smith/internal/atomicfile"
	"github.com/darkodemic/smith/internal/hostfacts"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/securedir"
)

// DefaultStatePath is where Apply records the resolved host identity. The
// directory is root's own (0755 root:root, created by the directories
// step): the state carries the install manifest that uninstall acts on as
// root (rm -rf, userdel), and the account that owns the runtime state
// directory is the one a sandbox escape would land on, so nothing below a
// directory it owns may hold that record.
const DefaultStatePath = "/var/lib/smith-setup/setup-state.json"

// State is the setup-state file: everything smithd and doctor compare against
// the live host to detect drift (ADR-0002, ADR-0004). It never holds secrets.
type State struct {
	Version      int                        `json:"version"`
	HostID       string                     `json:"host_id"`
	Family       string                     `json:"family"`
	CreatedAt    time.Time                  `json:"created_at"`
	UpdatedAt    time.Time                  `json:"updated_at"`
	Accounts     map[string]AccountIDs      `json:"accounts"`
	Groups       map[string]int             `json:"groups"`
	SubUID       IDRange                    `json:"subuid"`
	SubGID       IDRange                    `json:"subgid"`
	RemoteAccess bool                       `json:"remote_access"`
	Interface    *InterfaceRecord           `json:"interface,omitempty"`
	GatewayHost  string                     `json:"gateway_host,omitempty"`
	EgressPort   int                        `json:"egress_port"`
	Adapters     []string                   `json:"adapters"`
	Components   map[string]ComponentRecord `json:"components"`
	PlanHash     string                     `json:"plan_hash"`
	// Installed is the install manifest (ADR-0014): what this setup put on
	// the host, so that uninstall removes exactly that. A state written
	// before the manifest existed has none, and uninstall then refuses to
	// guess.
	Installed *Manifest `json:"installed,omitempty"`
	// Partial marks a state written by an apply that failed: the manifest
	// covers only the steps that completed (plus files the failed step had
	// already written), FailedStep names where it stopped. Doctor reports
	// it, a re-run of apply repairs it, uninstall removes exactly it.
	Partial    bool   `json:"partial,omitempty"`
	FailedStep string `json:"failed_step,omitempty"`
}

// InterfaceRecord pins the chosen private interface and its prefix.
type InterfaceRecord struct {
	Name   string `json:"name"`
	Family string `json:"family"`
	Prefix string `json:"prefix"`
}

// ComponentRecord is a pinned component version and checksum.
type ComponentRecord struct {
	Version string `json:"version"`
	SHA256  string `json:"sha256,omitempty"`
}

// HostID derives a stable identifier from /etc/machine-id without exposing
// the raw ID.
func HostID(machineID string) string {
	sum := sha256.Sum256([]byte("smith:" + machineID))
	return hex.EncodeToString(sum[:16])
}

// LoadState reads a setup-state file.
func LoadState(path string) (*State, error) {
	return loadStateFile(path)
}

// loadStateFile reads one state file. It refuses what an account other
// than root could have put there: a symbolic link at any component, a file
// owned by another account, or one that group or others may write. A
// replaced file would otherwise decide what uninstall deletes as root.
func loadStateFile(path string) (*State, error) {
	f, err := securedir.Open(path)
	if err != nil {
		switch {
		case errors.Is(err, fs.ErrNotExist):
			return nil, ops.Wrap(ops.CategoryNotFound, err, "setup-state not found: "+path).
				WithRemediation("run `smith install` and apply the plan")
		case errors.Is(err, securedir.ErrSymlink):
			return nil, ops.Wrap(ops.CategoryPrecondition, err, "setup-state at "+path+" is reached through a symbolic link; refusing to trust it").
				WithRemediation("remove the link and re-run `sudo smith install --apply` to record the state again")
		}
		return nil, ops.Wrap(ops.CategoryPrecondition, err, "setup-state not readable: "+path)
	}
	defer func() { _ = f.Close() }()
	fi, err := f.Stat()
	if err != nil {
		return nil, ops.Wrap(ops.CategoryPrecondition, err, "setup-state not readable: "+path)
	}
	if !fi.Mode().IsRegular() {
		return nil, ops.New(ops.CategoryPrecondition, "setup-state at "+path+" is not a regular file; refusing to trust it")
	}
	if sys, ok := fi.Sys().(*syscall.Stat_t); ok && sys.Uid != 0 && int(sys.Uid) != os.Geteuid() {
		return nil, ops.Newf(ops.CategoryPrecondition, "setup-state at %s is owned by uid %d, not by root; refusing to trust it", path, sys.Uid).
			WithRemediation("re-run `sudo smith install --apply` to record the state again")
	}
	if fi.Mode().Perm()&0o022 != 0 {
		return nil, ops.Newf(ops.CategoryPrecondition, "setup-state at %s is writable by group or others (mode %o); refusing to trust it", path, fi.Mode().Perm()).
			WithRemediation("chmod 0644 it, or re-run `sudo smith install --apply` to record the state again")
	}
	data, err := io.ReadAll(io.LimitReader(f, 16<<20))
	if err != nil {
		return nil, ops.Wrap(ops.CategoryPrecondition, err, "setup-state not readable: "+path)
	}
	var s State
	if err := json.Unmarshal(data, &s); err != nil {
		return nil, ops.Wrap(ops.CategoryPrecondition, err, "setup-state is corrupt: "+path).
			WithRemediation("restore it from backup or re-run `smith install --apply`")
	}
	if s.Version != 1 {
		return nil, ops.Newf(ops.CategoryPrecondition, "setup-state version %d is not supported", s.Version)
	}
	return &s, nil
}

// Marshal renders the state as indented JSON with a trailing newline.
func (s *State) Marshal() ([]byte, error) {
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(data, '\n'), nil
}

// Save writes the state atomically.
func (s *State) Save(path string) error {
	data, err := s.Marshal()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	// The setup state is what drift detection compares the host against, so
	// a half-written or stale temporary file here is worse than no file.
	return atomicfile.Write(path, data, 0o644)
}

// Severity of a drift problem.
type Severity string

// Severities. Fail blocks dependent profiles; Warn is reported only.
const (
	SeverityFail Severity = "fail"
	SeverityWarn Severity = "warn"
)

// Problem is one drift finding.
type Problem struct {
	Severity Severity `json:"severity"`
	Code     string   `json:"code"`
	Detail   string   `json:"detail"`
}

// Drift compares the recorded state with live facts. A changed runtime UID,
// a missing account or a changed subordinate range are failures because the
// nftables rule, volume ownership and SO_PEERCRED authorization would target
// the wrong identity.
func Drift(s *State, f *hostfacts.Facts) []Problem {
	var out []Problem
	if s == nil || f == nil {
		return out
	}
	if f.MachineID != "" && HostID(f.MachineID) != s.HostID {
		out = append(out, Problem{SeverityFail, "host_id", "machine-id differs from the one recorded at setup; this state belongs to another host"})
	}
	names := make([]string, 0, len(s.Accounts))
	for n := range s.Accounts {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		want := s.Accounts[n]
		acc := f.Account(n)
		switch {
		case !acc.Exists:
			out = append(out, Problem{SeverityFail, "account_missing", fmt.Sprintf("account %s recorded with uid %d no longer exists", n, want.UID)})
		case acc.UID != want.UID:
			out = append(out, Problem{SeverityFail, "uid_changed", fmt.Sprintf("account %s has uid %d, setup recorded %d", n, acc.UID, want.UID)})
		case acc.GID != want.GID:
			out = append(out, Problem{SeverityFail, "gid_changed", fmt.Sprintf("account %s has gid %d, setup recorded %d", n, acc.GID, want.GID)})
		}
	}
	if rt, ok := s.Accounts["smith-runtime"]; ok {
		if !hasSubRange(f.SubUID, "smith-runtime", s.SubUID) {
			out = append(out, Problem{SeverityFail, "subuid_changed", fmt.Sprintf("/etc/subuid no longer grants smith-runtime (uid %d) the range %d-%d", rt.UID, s.SubUID.Start, s.SubUID.End())})
		}
		if !hasSubRange(f.SubGID, "smith-runtime", s.SubGID) {
			out = append(out, Problem{SeverityFail, "subgid_changed", fmt.Sprintf("/etc/subgid no longer grants smith-runtime the range %d-%d", s.SubGID.Start, s.SubGID.End())})
		}
	}
	if s.Interface != nil {
		ifc, ok := f.Interface(s.Interface.Name)
		switch {
		case !ok:
			out = append(out, Problem{SeverityFail, "interface_missing", fmt.Sprintf("interface %s chosen at setup is gone", s.Interface.Name)})
		default:
			_, want, err := net.ParseCIDR(s.Interface.Prefix)
			if err == nil {
				inside := false
				for _, a := range ifc.Addrs {
					if a != nil && want.Contains(a.IP) {
						inside = true
					}
				}
				if !inside {
					out = append(out, Problem{SeverityWarn, "interface_prefix", fmt.Sprintf("interface %s has no address inside the recorded prefix %s", s.Interface.Name, s.Interface.Prefix)})
				}
			}
			if !ifc.Up {
				out = append(out, Problem{SeverityWarn, "interface_down", fmt.Sprintf("interface %s is down", s.Interface.Name)})
			}
		}
	}
	return out
}

func hasSubRange(ranges []hostfacts.SubIDRange, owner string, want IDRange) bool {
	for _, r := range ranges {
		if r.Owner == owner && r.Start == want.Start && r.Count == want.Count {
			return true
		}
	}
	return false
}
