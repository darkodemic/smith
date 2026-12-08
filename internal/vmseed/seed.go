// Package vmseed is the contract between smithd and the guest of the VM
// backend (ADR-0037 plan P3): the session document the host writes into the
// sandbox's seed directory, shared read-only into the guest, which
// smith-session-init reads at boot to mount the shares, prepare sshd and
// start the session services. It carries no secrets: keys travel in their
// own files of the seed and identity shares.
package vmseed

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// Files of the seed directory.
const (
	// SessionFile is the session document.
	SessionFile = "session.json"
	// ControlAuthorizedKeys holds the public key of the per-runtime control
	// channel; the guest sshd accepts root logins with it only (plan P1).
	ControlAuthorizedKeys = "control_authorized_keys"
	// GuestMount is where the guest mounts the seed share.
	GuestMount = "/run/smith-seed"
	// SSHPort is the guest sshd port on the guest loopback; the vsock bridge
	// of smith-session-init listens on the same number.
	SSHPort = 2222
	// VsockPort is the vsock port of the bridge in the guest.
	VsockPort = 2222
)

// Tags of the virtiofs shares every guest image mounts from its fstab
// (images/vm/user-data.tmpl); the dynamic ones come from Session.Mounts.
const (
	TagWorkspace = "workspace"
	TagHome      = "home"
	TagTools     = "tools"
	TagSeed      = "seed"
)

// Session is the per-run session document.
type Session struct {
	SchemaVersion int    `json:"schema_version"`
	SandboxID     string `json:"sandbox_id"`
	RunID         string `json:"run_id"`
	Name          string `json:"name"`
	// User, UID, GID, Home and Workspace describe the sandbox account, as
	// the container supervisor configuration does.
	User      string `json:"user"`
	UID       uint32 `json:"uid"`
	GID       uint32 `json:"gid"`
	Home      string `json:"home"`
	Workspace string `json:"workspace"`
	// Env is the runtime-wide environment: SMITH_SANDBOX_ID and the proxy
	// variables (ADR-0009), never a secret.
	Env map[string]string `json:"env,omitempty"`
	// Mounts are the virtiofs shares beyond the fstab ones, in mount order.
	Mounts []Mount `json:"mounts,omitempty"`
	// DockerDisk is the serial of the virtio block device that holds
	// /var/lib/docker; the guest formats it on first use and mounts it
	// before dockerd starts.
	DockerDisk string `json:"docker_disk,omitempty"`
	// StopGraceSeconds bounds the service shutdown, as in the container.
	StopGraceSeconds int `json:"stop_grace_seconds,omitempty"`
	// Terminal names the terminal server the guest supervisor runs when
	// it is not the default one (ADR-0038 D9); empty means Herdr TUI, so a
	// document for the default reads the same as before the field existed.
	// The host writes another name only for a guest image that knows it.
	Terminal string `json:"terminal,omitempty"`
}

// Mount is one virtiofs share the guest mounts at boot.
type Mount struct {
	Tag      string `json:"tag"`
	Path     string `json:"path"`
	ReadOnly bool   `json:"read_only,omitempty"`
}

// SchemaVersion of the session document.
const SchemaVersion = 1

var tagRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,35}$`)

// Validate checks the invariants the guest relies on.
func (s Session) Validate() error {
	var problems []string
	add := func(f string, a ...any) { problems = append(problems, fmt.Sprintf(f, a...)) }
	if s.SchemaVersion != SchemaVersion {
		add("schema_version must be %d", SchemaVersion)
	}
	if s.SandboxID == "" || s.RunID == "" {
		add("sandbox_id and run_id are required")
	}
	if s.User == "" || s.UID == 0 {
		add("user and a non-zero uid are required")
	}
	if !filepath.IsAbs(s.Home) || !filepath.IsAbs(s.Workspace) {
		add("home and workspace must be absolute paths")
	}
	seen := map[string]bool{}
	for _, m := range s.Mounts {
		if !tagRE.MatchString(m.Tag) || seen[m.Tag] {
			add("mount tag %q must be unique, lowercase and at most 36 characters", m.Tag)
		}
		seen[m.Tag] = true
		if !filepath.IsAbs(m.Path) || m.Path != filepath.Clean(m.Path) {
			add("mount path %q must be an absolute clean path", m.Path)
		}
	}
	for k, v := range s.Env {
		if k == "" || strings.ContainsAny(k, "= \t\n") || strings.ContainsAny(v, "\x00\n") {
			add("env entry %q is invalid", k)
		}
	}
	if len(problems) > 0 {
		return errors.New("session document: " + strings.Join(problems, "; "))
	}
	return nil
}

// Write stores the session document in dir.
func (s Session) Write(dir string) error {
	if err := s.Validate(); err != nil {
		return err
	}
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	tmp := filepath.Join(dir, SessionFile+".tmp")
	if err := os.WriteFile(tmp, append(data, '\n'), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(dir, SessionFile))
}

// Load reads and validates the session document from dir.
func Load(dir string) (Session, error) {
	data, err := os.ReadFile(filepath.Join(dir, SessionFile))
	if err != nil {
		return Session{}, err
	}
	var s Session
	if err := json.Unmarshal(data, &s); err != nil {
		return Session{}, fmt.Errorf("session document does not parse: %w", err)
	}
	if err := s.Validate(); err != nil {
		return Session{}, err
	}
	return s, nil
}
