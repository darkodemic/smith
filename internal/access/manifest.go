package access

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/darkodemic/smith/internal/ops"
)

// ManifestVersion is the manifest schema version.
const ManifestVersion = 1

// DefaultMaxManifestBytes bounds the manifest the helper will read.
const DefaultMaxManifestBytes = 1 << 20

// SandboxGrant allows one device key to reach one sandbox endpoint.
type SandboxGrant struct {
	SandboxID string `json:"sandbox_id"`
	Port      int    `json:"port"`
}

// Entry scopes. An empty scope means EntryScopeSandbox.
const (
	// EntryScopeSandbox keys reach sandbox endpoints through the gateway
	// account, one permitopen per grant.
	EntryScopeSandbox = "sandbox"
	// entryScopeSandboxLegacy is the pre-rename spelling (ADR-0015). A
	// sandbox that was already running when the binaries were replaced still
	// has a manifest with the old value, and refusing it would break SSH to
	// a live sandbox until it is restarted. Accepted on read, never written.
	entryScopeSandboxLegacy = "session"
	// EntryScopeRemoteControl keys authenticate to the operator account,
	// whose forced command is the control relay. They carry no grants and
	// give no sandbox access (A37).
	EntryScopeRemoteControl = "remote-control"
)

// Entry is one device key with its scope and grants.
type Entry struct {
	DeviceID    string         `json:"device_id"`
	Device      string         `json:"device"`
	KeyType     string         `json:"key_type"`
	KeyBase64   string         `json:"key_base64"`
	Fingerprint string         `json:"fingerprint"`
	Scope       string         `json:"scope,omitempty"`
	Grants      []SandboxGrant `json:"grants"`
}

// IsRemoteControl reports whether the entry is an operator key.
func (e Entry) IsRemoteControl() bool { return e.Scope == EntryScopeRemoteControl }

// IsSandbox reports whether the entry grants sandbox endpoints, accepting the
// pre-rename spelling of the scope as well as an empty one.
func (e Entry) IsSandbox() bool {
	return e.Scope == "" || e.Scope == EntryScopeSandbox || e.Scope == entryScopeSandboxLegacy
}

// Manifest is what smithd publishes for the gateway helper. It contains
// public keys, scopes and exact loopback ports and nothing else.
type Manifest struct {
	Version        int       `json:"version"`
	Generation     uint64    `json:"generation"`
	HostUUID       string    `json:"host_uuid"`
	GatewayAccount string    `json:"gateway_account"`
	AllowedHost    string    `json:"allowed_host"`
	GeneratedAt    time.Time `json:"generated_at"`
	Entries        []Entry   `json:"entries"`
}

// Policy is the root-owned constraint set the helper enforces regardless of
// manifest content.
type Policy struct {
	GatewayAccount string `json:"gateway_account"`
	// OperatorAccount is the smith-operator account behind the control
	// relay. Empty disables operator lines entirely.
	OperatorAccount string `json:"operator_account,omitempty"`
	AllowedHost     string `json:"allowed_host"`
	PortPool        [2]int `json:"port_pool"`
	MaxBytes        int64  `json:"max_manifest_bytes"`
	ManifestPath    string `json:"manifest_path"`
	// ControlCommand is the absolute path of smith-control-stdio. When set,
	// every operator key line carries command="..." as well as restrict:
	// the sshd ForceCommand in the Match block is one lock on the operator
	// account, the key option is a second one that holds even if a later
	// drop-in or a template regression loses the Match line.
	ControlCommand string `json:"control_command,omitempty"`
}

// Validate checks the policy itself.
func (p Policy) Validate() error {
	if p.GatewayAccount == "" || p.ManifestPath == "" || !filepath.IsAbs(p.ManifestPath) {
		return ops.New(ops.CategoryInvalidInput, "policy needs gateway_account and an absolute manifest_path")
	}
	if p.AllowedHost != "127.0.0.1" {
		return ops.New(ops.CategoryPolicy, "policy allowed_host must be 127.0.0.1")
	}
	if p.PortPool[0] < 1024 || p.PortPool[1] > 65535 || p.PortPool[0] >= p.PortPool[1] {
		return ops.New(ops.CategoryInvalidInput, "policy port_pool must satisfy 1024 <= low < high <= 65535")
	}
	if p.MaxBytes <= 0 {
		return ops.New(ops.CategoryInvalidInput, "policy max_manifest_bytes must be positive")
	}
	if p.ControlCommand != "" && (!filepath.IsAbs(p.ControlCommand) || strings.ContainsAny(p.ControlCommand, "\"'\\ \t\r\n")) {
		return ops.New(ops.CategoryInvalidInput, "policy control_command must be an absolute path without quotes or whitespace")
	}
	return nil
}

// Validate checks the manifest against the policy. Every violation is a
// policy error: the helper emits no keys for an invalid manifest.
func (m *Manifest) Validate(p Policy) error {
	var problems []string
	add := func(format string, args ...any) { problems = append(problems, fmt.Sprintf(format, args...)) }
	if m.Version != ManifestVersion {
		add("version %d is not supported", m.Version)
	}
	if !ValidUUID(m.HostUUID) {
		add("host_uuid is not a UUID")
	}
	if m.GatewayAccount != p.GatewayAccount {
		add("gateway_account %q does not match policy %q", m.GatewayAccount, p.GatewayAccount)
	}
	if m.AllowedHost != p.AllowedHost {
		add("allowed_host %q does not match policy %q", m.AllowedHost, p.AllowedHost)
	}
	seenKeys := map[string]bool{}
	for i, e := range m.Entries {
		if !ValidDeviceName(e.Device) {
			add("entry %d: device name %q is invalid", i, e.Device)
		}
		key, err := ParseDeviceKey(e.KeyType + " " + e.KeyBase64)
		if err != nil {
			add("entry %d: %v", i, err)
			continue
		}
		if key.Fingerprint != e.Fingerprint {
			add("entry %d: fingerprint does not match key", i)
		}
		if seenKeys[key.KeyOnly()] {
			add("entry %d: duplicate key", i)
		}
		seenKeys[key.KeyOnly()] = true
		switch e.Scope {
		case "", EntryScopeSandbox, entryScopeSandboxLegacy:
		case EntryScopeRemoteControl:
			if len(e.Grants) > 0 {
				add("entry %d: remote-control key must not carry sandbox grants", i)
			}
		default:
			add("entry %d: scope %q is unknown", i, e.Scope)
		}
		seenSandboxes := map[string]bool{}
		for _, g := range e.Grants {
			if !ValidUUID(g.SandboxID) {
				add("entry %d: grant sandbox id is not a UUID", i)
			}
			if g.Port < p.PortPool[0] || g.Port > p.PortPool[1] {
				add("entry %d: port %d is outside the policy pool [%d, %d]", i, g.Port, p.PortPool[0], p.PortPool[1])
			}
			if seenSandboxes[g.SandboxID] {
				add("entry %d: duplicate grant for sandbox %s", i, g.SandboxID)
			}
			seenSandboxes[g.SandboxID] = true
		}
	}
	if len(problems) > 0 {
		return ops.New(ops.CategoryPolicy, "access manifest rejected: "+strings.Join(problems, "; "))
	}
	return nil
}

// WriteManifest publishes the manifest atomically with mode 0644 so the
// unprivileged helper account can read it.
func WriteManifest(path string, m *Manifest) error {
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return ops.Wrap(ops.CategoryInternal, err, "manifest encoding failed")
	}
	return writeFileAtomic(path, append(data, '\n'), 0o644)
}

// ReadManifest loads and size-checks a manifest; validation is separate so
// callers can report both parse and policy failures precisely.
func ReadManifest(path string, maxBytes int64) (*Manifest, error) {
	f, err := os.Open(filepath.Clean(path))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, ops.New(ops.CategoryNotFound, "access manifest not found: "+path)
		}
		return nil, ops.Wrap(ops.CategoryBackend, err, "cannot open access manifest")
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return nil, ops.Wrap(ops.CategoryBackend, err, "cannot stat access manifest")
	}
	if info.Size() > maxBytes {
		return nil, ops.Newf(ops.CategoryPolicy, "access manifest is %d bytes; limit is %d", info.Size(), maxBytes)
	}
	var m Manifest
	dec := json.NewDecoder(f)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&m); err != nil {
		return nil, ops.Wrap(ops.CategoryInvalidInput, err, "access manifest does not parse")
	}
	return &m, nil
}

// GatewayLines renders the authorized_keys lines for one presented key. The
// options are generated here, never taken from input: restrict disables
// everything, port-forwarding re-enables only TCP forwarding, and permitopen
// pins the exact loopback destinations of the granted sandboxes.
func GatewayLines(m *Manifest, p Policy, keyType, keyBase64 string) ([]string, error) {
	if err := p.Validate(); err != nil {
		return nil, err
	}
	if err := m.Validate(p); err != nil {
		return nil, err
	}
	presented, err := ParseDeviceKey(keyType + " " + keyBase64)
	if err != nil {
		return nil, err
	}
	var lines []string
	for _, e := range m.Entries {
		if e.KeyType != presented.Type || e.KeyBase64 != presented.Base64 || e.IsRemoteControl() {
			continue
		}
		if len(e.Grants) == 0 {
			continue
		}
		ports := make([]int, 0, len(e.Grants))
		for _, g := range e.Grants {
			ports = append(ports, g.Port)
		}
		sort.Ints(ports)
		opts := []string{"restrict", "port-forwarding"}
		for _, port := range ports {
			opts = append(opts, fmt.Sprintf(`permitopen="%s:%d"`, p.AllowedHost, port))
		}
		lines = append(lines, strings.Join(opts, ",")+" "+e.KeyType+" "+e.KeyBase64+" "+e.Device)
	}
	return lines, nil
}

// OperatorLines renders the authorized_keys lines for the operator account:
// only keys with the remote-control scope, each fully restricted. The
// forced command comes from sshd_config, not from here, so a manifest can
// never widen what the account may run. Without an operator account in the
// policy nothing is returned.
func OperatorLines(m *Manifest, p Policy, keyType, keyBase64 string) ([]string, error) {
	if err := p.Validate(); err != nil {
		return nil, err
	}
	if err := m.Validate(p); err != nil {
		return nil, err
	}
	if p.OperatorAccount == "" {
		return nil, nil
	}
	presented, err := ParseDeviceKey(keyType + " " + keyBase64)
	if err != nil {
		return nil, err
	}
	var lines []string
	for _, e := range m.Entries {
		if e.KeyType != presented.Type || e.KeyBase64 != presented.Base64 || !e.IsRemoteControl() {
			continue
		}
		options := "restrict"
		if p.ControlCommand != "" {
			options = "command=\"" + p.ControlCommand + "\",restrict"
		}
		lines = append(lines, options+" "+e.KeyType+" "+e.KeyBase64+" "+e.Device)
	}
	return lines, nil
}

// SandboxAuthorizedKeys renders the managed authorized_keys content for one
// sandbox: every key granted to it, without forwarding of agents or X11, and
// no user rc files. Login itself is governed by the sandbox sshd_config.
func SandboxAuthorizedKeys(m *Manifest, sandboxID string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# managed by smithd; generation %d\n", m.Generation)
	for _, e := range m.Entries {
		if e.IsRemoteControl() {
			continue
		}
		for _, g := range e.Grants {
			if g.SandboxID != sandboxID {
				continue
			}
			b.WriteString("no-agent-forwarding,no-X11-forwarding,no-user-rc ")
			b.WriteString(e.KeyType)
			b.WriteString(" ")
			b.WriteString(e.KeyBase64)
			b.WriteString(" ")
			b.WriteString(e.Device)
			b.WriteString("\n")
		}
	}
	return b.String()
}
