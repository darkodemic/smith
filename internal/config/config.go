// Package config loads and validates the operator configuration described in
// the handover (chapter 23.2). Unknown fields are errors, defaults are applied
// before decoding, and validation enforces the security invariants: a field
// that would weaken isolation cannot be enabled through configuration.
package config

import (
	"bytes"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/darkodemic/smith/internal/ops"
)

// SchemaVersion is the only supported configuration schema version. It
// versions the parser contract, not the handover document: it starts at 1
// for the first release and moves only on a breaking change to the file
// format, with a migration. The handover's own revision number (v2.1) is
// unrelated.
const SchemaVersion = 1

// Config is the root of the operator configuration.
type Config struct {
	SchemaVersion   int             `yaml:"schema_version"`
	Runtime         Runtime         `yaml:"runtime"`
	Backends        Backends        `yaml:"backends"`
	SandboxDefaults SandboxDefaults `yaml:"sandbox_defaults"`

	// legacyKeys records pre-rename key spellings seen while parsing.
	legacyKeys []string `yaml:"-"`
	// obsoleteKeys records keys this version no longer has, seen while
	// parsing.
	obsoleteKeys  []string      `yaml:"-"`
	Terminal      Terminal      `yaml:"terminal"`
	Access        Access        `yaml:"access"`
	RemoteControl RemoteControl `yaml:"remote_control"`
	Resources     Resources     `yaml:"resources"`
	Security      Security      `yaml:"security"`
	Egress        Egress        `yaml:"egress"`
	Auth          Auth          `yaml:"auth"`
	ImageRefresh  ImageRefresh  `yaml:"image_refresh"`
}

// ImageRefresh configures the daily refresh of the runtime image (ADR-0027
// D3, D4): smithd resolves newer releases of the components the image lock
// lets move, verifies them and rebuilds the image. The lock carries each
// component's default policy and its floor; Components may only choose
// within what the lock allows (ADR-0027 D2.1), which the refresher checks
// against the lock, since this package does not read it.
type ImageRefresh struct {
	// Enabled turns the daily run on; `smith image refresh` works either way.
	Enabled bool `yaml:"enabled"`
	// Window is the local time span the daily run starts in, "HH:MM-HH:MM";
	// a span that wraps midnight is allowed.
	Window string `yaml:"window"`
	// Components overrides the lock's policy per component name.
	Components map[string]ImageRefreshComponent `yaml:"components,omitempty"`
}

// ImageRefreshComponent is the operator's choice for one component; an
// empty field keeps the lock's value.
type ImageRefreshComponent struct {
	// Follow is "latest" or "none" (stay on the lock's pin).
	Follow string `yaml:"follow,omitempty"`
	// Channel picks an upstream release channel where the component has one
	// (Claude Code: "stable" or "latest").
	Channel string `yaml:"channel,omitempty"`
	// MinAge is how old a release must be before it is taken, as a Go
	// duration such as "48h".
	MinAge string `yaml:"min_age,omitempty"`
}

// Auth configures the credential store of auth profiles (ADR-0011). The
// registry of profiles and grants lives in SQLite and is managed through the
// CLI, not through this file, so an alias-only import can never rebind a
// grant.
type Auth struct {
	// SecretStore is the backend: "file" (0700 directory under the state
	// dir, access control not encryption) or "memory" (tests only).
	SecretStore string `yaml:"secret_store"`
	// SecretDir overrides the file backend directory; empty means
	// <state_dir>/secrets.
	SecretDir string `yaml:"secret_dir,omitempty"`
	// GitForge tunes git-forge profiles (ADR-0015 Decision 2).
	GitForge GitForgeAuth `yaml:"git_forge"`
}

// GitForgeAuth configures the defaults of `smith auth add --type git-forge`.
type GitForgeAuth struct {
	// AllowWorkflows is the default of --allow-workflows: whether a new
	// GitHub token is requested with the Workflows permission (write),
	// which lets a push change .github/workflows. The permission is baked
	// into the token when it is created, so this only shapes the template
	// URL and the recorded permissions of new profiles; a project that
	// needs it declares so with `smith project add --requires-workflows`,
	// and `project auth allow` then refuses a profile created without it.
	// Off by default (operator decision of 9 September 2026). GitLab has no
	// equivalent scope, so the value has no effect on GitLab profiles.
	AllowWorkflows bool `yaml:"allow_workflows"`
}

// Runtime describes the trusted host side: the daemon account, its control
// socket and the rootless Docker endpoint it is allowed to use.
type Runtime struct {
	Backend               string `yaml:"backend"`
	Account               string `yaml:"account"`
	ControlEndpoint       string `yaml:"control_endpoint"`
	DockerEndpoint        string `yaml:"docker_endpoint"`
	StateDir              string `yaml:"state_dir"`
	RequireRootless       bool   `yaml:"require_rootless"`
	RequireVerifiedLimits bool   `yaml:"require_verified_limits"`
	ImageLock             string `yaml:"image_lock"`
}

// Backends switches on the backends beyond the container one and holds
// their host settings (ADR-0037 D8). The container backend is always
// present; it is configured under runtime.
type Backends struct {
	QEMU QEMUBackend `yaml:"qemu"`
}

// QEMUBackend configures the VM backend that runs the vm-isolated profile
// (ADR-0037): the host binaries it starts under the runtime account, the
// vCPU count a sandbox gets unless it asks otherwise, the ceiling of the thin
// docker.qcow2 disk and the margin added to the guest memory for the VMM in
// the unit's MemoryMax (plan P5).
type QEMUBackend struct {
	Enabled     bool   `yaml:"enabled"`
	Binary      string `yaml:"binary"`
	Virtiofsd   string `yaml:"virtiofsd"`
	Passt       string `yaml:"passt"`
	DefaultCPUs int    `yaml:"default_cpus"`
	// DefaultMemory is the guest RAM of a VM sandbox created without
	// --memory-max. A guest's RAM is allocated to it, not a ceiling as a
	// container's limit is, and it has no balloon to give page cache back,
	// so the container default (resources.sandbox_defaults.memory_max)
	// is not a sensible guest size; that value stays the upper bound.
	DefaultMemory ByteSize `yaml:"default_memory"`
	DockerDiskMax ByteSize `yaml:"docker_disk_max"`
	MemoryMargin  ByteSize `yaml:"memory_margin"`
}

// SandboxDefaults are applied to new sandboxes unless overridden per sandbox.
type SandboxDefaults struct {
	Profile       string `yaml:"profile"`
	Image         string `yaml:"image"`
	Workspace     string `yaml:"workspace"`
	Home          string `yaml:"home"`
	User          string `yaml:"user"`
	WorkspaceMode string `yaml:"workspace_mode"`
	CacheScope    string `yaml:"cache_scope"`
	Network       string `yaml:"network"`
	// Egress is the default egress mode of a new restricted-egress sandbox,
	// "allowlist" or "public"; it cannot exceed egress.mode.
	Egress           string `yaml:"egress,omitempty"`
	AutoStop         bool   `yaml:"auto_stop"`
	ResumeOnHostBoot bool   `yaml:"resume_on_host_boot"`
	// AgentModel is the model each agent adapter starts with when a
	// sandbox names none (`smith create --model`): adapter name to model
	// identifier, for example `claude: claude-opus-5-5`. Empty means the
	// adapter's own default. The value is passed to the agent verbatim, so
	// it must be a plain token; Smith does not know which models a plan
	// offers.
	AgentModel map[string]string `yaml:"agent_model,omitempty"`
}

// The identifiers of the terminal providers, the values of
// terminal.provider (ADR-0038). They are the Name of
// internal/terminal/herdrtui and of internal/terminal/herdrcore, repeated
// here because this package imports no provider.
const (
	TerminalHerdrTUI  = "herdr-tui"
	TerminalHerdrCore = "herdr-core"
)

// TerminalProviders lists the providers a sandbox can run, the default
// first.
func TerminalProviders() []string { return []string{TerminalHerdrTUI, TerminalHerdrCore} }

// IsTerminalProvider reports whether name is one of TerminalProviders.
func IsTerminalProvider(name string) bool {
	return name == TerminalHerdrTUI || name == TerminalHerdrCore
}

// legacyTerminalHerdr is what the Herdr TUI provider was called before
// ADR-0038 D2; a configuration that still says it is read as TerminalHerdrTUI.
const legacyTerminalHerdr = "herdr"

// Terminal configures the interactive terminal provider.
type Terminal struct {
	// Provider is the terminal server new interactive sandboxes get unless
	// their project or the create request names another (ADR-0038 D3). A
	// sandbox keeps the one it was created with.
	Provider        string `yaml:"provider"`
	ColdResumeOwner string `yaml:"cold_resume_owner"`
}

// Access configures SSH access to sandboxes.
type Access struct {
	Transport        string `yaml:"transport"`
	HostBind         string `yaml:"host_bind"`
	HostPortPool     []int  `yaml:"host_port_pool"`
	GatewayAccount   string `yaml:"gateway_account"`
	PublicExposure   bool   `yaml:"public_exposure"`
	ForwardAgent     bool   `yaml:"forward_agent"`
	IdentityScope    string `yaml:"identity_scope"`
	VerifyHostKeys   bool   `yaml:"verify_host_keys"`
	IngressMechanism string `yaml:"ingress_mechanism"`
}

// RemoteControl configures the operator control channel over SSH.
type RemoteControl struct {
	Transport      string `yaml:"transport"`
	Account        string `yaml:"account"`
	RequestLiteral string `yaml:"request_literal"`
}

// Resources holds aggregate and per-sandbox resource limits.
type Resources struct {
	Aggregate       AggregateResources `yaml:"aggregate"`
	SandboxDefaults SandboxResources   `yaml:"sandbox_defaults"`
}

// AggregateResources bound the whole runtime slice.
type AggregateResources struct {
	CPUWeight  int      `yaml:"cpu_weight"`
	MemoryHigh ByteSize `yaml:"memory_high"`
	MemoryMax  ByteSize `yaml:"memory_max"`
	PidsMax    int      `yaml:"pids_max"`
}

// SandboxResources bound one sandbox including its services. CPUQuota is nil
// when no hard CPU quota applies, which is the default.
type SandboxResources struct {
	CPUQuota  *float64 `yaml:"cpu_quota"`
	MemoryMax ByteSize `yaml:"memory_max"`
	PidsMax   int      `yaml:"pids_max"`
}

// Security lists isolation switches that must stay off. They exist in the
// schema so that an attempt to enable them is an explicit, visible error.
type Security struct {
	RuntimeSocketInGuest bool `yaml:"runtime_socket_in_guest"`
	ArbitraryHostMounts  bool `yaml:"arbitrary_host_mounts"`
	HostNamespaces       bool `yaml:"host_namespaces"`
	Privileged           bool `yaml:"privileged"`
}

// Egress configures the CONNECT-only proxy (ADR-0006) and its allowlist.
type Egress struct {
	ProxyAccount string `yaml:"proxy_account"`
	ProxyPort    int    `yaml:"proxy_port"`
	Allowlist    string `yaml:"allowlist"`
	// SandboxProxy publishes a per-sandbox token and the HTTP_PROXY
	// environment into every restricted-egress sandbox (ADR-0009). It
	// belongs to an install where smith-egress actually runs and the
	// nftables rule is applied; `smith install` writes it as true. The
	// default is false, so a development daemon without the proxy does not
	// point sandboxes at an address nothing answers on.
	SandboxProxy bool `yaml:"sandbox_proxy"`
	// Gateway is the address a sandbox uses to reach the host loopback
	// proxy. Empty means the RootlessKit default for both the pasta and the
	// slirp4netns driver.
	Gateway string `yaml:"gateway,omitempty"`
	// Mode is the ceiling for what a sandbox may reach through the proxy:
	// "allowlist" (the default; empty means the same) admits only the
	// allowlist; "public" lets a
	// sandbox be created with `--egress public`, which admits any host that
	// resolves to public addresses on PublicPorts. Private, loopback,
	// link-local and metadata addresses stay denied in either mode. This is
	// operator policy in the root-owned configuration; a sandbox can only
	// tighten it, never exceed it.
	Mode string `yaml:"mode,omitempty"`
	// PublicPorts are the destination ports the public mode admits. Empty
	// means 443 only.
	PublicPorts []int `yaml:"public_ports,omitempty"`
}

// PublicPortsOrDefault returns the ports the public mode admits.
func (e Egress) PublicPortsOrDefault() []int {
	if len(e.PublicPorts) == 0 {
		return []int{443}
	}
	return append([]int(nil), e.PublicPorts...)
}

// Default returns the reference configuration for a 64 GiB workstation. The
// numbers are the handover's starting profile, not measured optima.
//
// `smith install` writes every value of this configuration into the file
// explicitly (ADR-0034), so a change here reaches a fresh host only; an
// existing host keeps its file and `smith doctor` lists the difference.
// Where an empty value means the same as a word, the word is the default, so
// the written file says what it means.
func Default() *Config {
	return &Config{
		SchemaVersion: SchemaVersion,
		Runtime: Runtime{
			Backend:               "docker-rootless",
			Account:               "smith-runtime",
			ControlEndpoint:       "unix:///run/smith/control.sock",
			StateDir:              "/var/lib/smith",
			RequireRootless:       true,
			RequireVerifiedLimits: true,
			ImageLock:             "images/versions.lock.yaml",
		},
		Backends: Backends{QEMU: QEMUBackend{ //nolint:gosec // G101: passt is the user-mode network tool, not a credential
			Enabled:       false,
			Binary:        "/usr/bin/qemu-system-x86_64",
			Virtiofsd:     "/usr/lib/virtiofsd",
			Passt:         "/usr/bin/passt",
			DefaultCPUs:   4,
			DefaultMemory: 8 << 30,
			DockerDiskMax: 64 << 30,
			MemoryMargin:  512 << 20,
		}},
		SandboxDefaults: SandboxDefaults{
			Profile:       "container-interactive",
			Image:         "smith-runtime:ubuntu-26.04-v1",
			Workspace:     "/workspace",
			Home:          "/home/dev",
			User:          "dev",
			WorkspaceMode: "independent-clone",
			CacheScope:    "sandbox",
			Network:       "restricted-egress",
			Egress:        "allowlist",
			// Codex accepts an explicit model on every plan that offers it
			// (learn.chatgpt.com/docs/models, checked 2026-10-29). Claude has
			// no default: its model names depend on the route, a
			// subscription login or a gateway with its own names.
			AgentModel: map[string]string{"codex": "gpt-6.1-sol"},
		},
		Terminal: Terminal{
			Provider:        TerminalHerdrTUI,
			ColdResumeOwner: "smith",
		},
		Access: Access{
			Transport:        "openssh",
			HostBind:         "127.0.0.1",
			HostPortPool:     []int{22100, 22999},
			GatewayAccount:   "smith-gateway",
			IdentityScope:    "sandbox-uuid",
			VerifyHostKeys:   true,
			IngressMechanism: "exec-relay",
		},
		RemoteControl: RemoteControl{
			Transport:      "ssh-stdio",
			Account:        "smith-operator",
			RequestLiteral: "smith-rpc",
		},
		Resources: Resources{
			Aggregate: AggregateResources{
				CPUWeight:  50,
				MemoryHigh: 40 * GiB,
				MemoryMax:  48 * GiB,
				PidsMax:    8192,
			},
			SandboxDefaults: SandboxResources{
				MemoryMax: 40 * GiB,
				PidsMax:   2048,
			},
		},
		Egress: Egress{
			ProxyAccount: "smith-egress",
			ProxyPort:    3128,
			Allowlist:    "/etc/smith/egress-allowlist.yaml",
			Mode:         "allowlist",
			PublicPorts:  []int{443},
		},
		// SandboxProxy stays false in the defaults on purpose; see the field.
		Auth: Auth{SecretStore: "file"},
		// On by default: for most operators an image that follows the
		// releases is better than one that waits for the next Smith release
		// (ADR-0027 D4, operator decision 2026-10-20).
		ImageRefresh: ImageRefresh{Enabled: true, Window: "02:00-05:00"},
	}
}

// Load reads, decodes and validates a configuration file. Relative paths in
// the file are resolved against the file's directory.
func Load(path string) (*Config, error) {
	data, err := os.ReadFile(filepath.Clean(path))
	if err != nil {
		return nil, ops.Wrap(ops.CategoryNotFound, err, "configuration file not readable: "+path).
			WithRemediation("run `smith install` or pass --config with an existing file")
	}
	cfg, err := Parse(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	base := filepath.Dir(path)
	if cfg.Runtime.ImageLock != "" && !filepath.IsAbs(cfg.Runtime.ImageLock) {
		cfg.Runtime.ImageLock = filepath.Join(base, cfg.Runtime.ImageLock)
	}
	return cfg, nil
}

// Parse decodes YAML on top of the defaults and validates the result.
// legacyKeys are the pre-ADR-0015 spellings of keys the sandbox rename
// touched. An operator's configuration is a file on the host that setup never
// rewrites, so refusing it outright would leave the daemon in a restart loop
// on upgrade (finding #54). The old spelling is accepted, translated, and
// reported through LegacyKeysUsed so doctor can ask for the edit.
var legacyKeys = map[string]string{
	"session_defaults": "sandbox_defaults",
	"session_proxy":    "sandbox_proxy",
}

// obsoleteKeys are keys an earlier version had and this one dropped because
// nothing read them (ADR-0034 D3), by the section that held them. They are
// accepted and ignored for the same reason legacy spellings are: refusing
// them would leave smithd in a restart loop on upgrade.
var obsoleteKeys = map[string][]string{
	"terminal": {"pane_history", "remote_version_mismatch"},
	"access":   {"sandbox_listen_port", "session_listen_port"},
}

// LegacyKeysUsed lists the pre-rename key spellings found in the file this
// configuration was parsed from, in the order they appear.
func (c *Config) LegacyKeysUsed() []string { return c.legacyKeys }

// ObsoleteKeysUsed lists, as section.key, the dropped keys found in the file
// this configuration was parsed from.
func (c *Config) ObsoleteKeysUsed() []string { return c.obsoleteKeys }

// hasKey reports whether a parsed document has the mapping key at path.
func hasKey(doc *yaml.Node, path ...string) bool {
	n := doc
	if n.Kind == yaml.DocumentNode && len(n.Content) == 1 {
		n = n.Content[0]
	}
	for _, key := range path {
		if n.Kind != yaml.MappingNode {
			return false
		}
		var next *yaml.Node
		for i := 0; i+1 < len(n.Content); i += 2 {
			if k := n.Content[i]; k.Kind == yaml.ScalarNode && k.Value == key {
				next = n.Content[i+1]
			}
		}
		if next == nil {
			return false
		}
		n = next
	}
	return true
}

// dropObsoleteKeys removes the obsolete keys from the top-level sections of a
// parsed document and records each one it removes.
func dropObsoleteKeys(doc *yaml.Node, found *[]string) {
	root := doc
	if root.Kind == yaml.DocumentNode && len(root.Content) == 1 {
		root = root.Content[0]
	}
	if root.Kind != yaml.MappingNode {
		return
	}
	for i := 0; i+1 < len(root.Content); i += 2 {
		section, body := root.Content[i], root.Content[i+1]
		drop := obsoleteKeys[section.Value]
		if section.Kind != yaml.ScalarNode || len(drop) == 0 || body.Kind != yaml.MappingNode {
			continue
		}
		for j := 0; j+1 < len(body.Content); {
			k := body.Content[j]
			if k.Kind == yaml.ScalarNode && slices.Contains(drop, k.Value) {
				*found = append(*found, section.Value+"."+k.Value)
				body.Content = append(body.Content[:j], body.Content[j+2:]...)
				continue
			}
			j += 2
		}
	}
}

// translateLegacyKeys rewrites the old key spellings in a YAML node tree.
// Only mapping keys are touched, so a value that happens to read
// "session_defaults" is left alone.
//
// A file may carry both spellings of one key: an operator who adds a new
// option under `sandbox_defaults` while the block written by setup still
// says `session_defaults` (finding #88). Renaming blindly would hand the YAML
// decoder two identical keys and a "mapping key already defined" error. When
// both exist and both are mappings, the legacy block is merged into the new
// one and the new spelling wins for a key present in both; otherwise the new
// spelling wins outright and the legacy entry is dropped. The legacy spelling
// is still reported so that doctor asks for the edit.
func translateLegacyKeys(n *yaml.Node, found *[]string) {
	if n.Kind != yaml.MappingNode {
		for _, c := range n.Content {
			translateLegacyKeys(c, found)
		}
		return
	}
	indexOf := func(key string) int {
		for i := 0; i+1 < len(n.Content); i += 2 {
			if k := n.Content[i]; k.Kind == yaml.ScalarNode && k.Value == key {
				return i
			}
		}
		return -1
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		k := n.Content[i]
		if k.Kind != yaml.ScalarNode {
			continue
		}
		to, legacy := legacyKeys[k.Value]
		if !legacy {
			continue
		}
		*found = append(*found, k.Value)
		if j := indexOf(to); j >= 0 {
			mergeLegacyInto(n.Content[j+1], n.Content[i+1])
			n.Content = append(n.Content[:i], n.Content[i+2:]...)
			i -= 2
			continue
		}
		k.Value = to
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		translateLegacyKeys(n.Content[i+1], found)
	}
}

// mergeLegacyInto adds the entries of a legacy mapping that the new mapping
// does not define. Anything that is not a pair of mappings is left to the new
// value alone.
func mergeLegacyInto(current, legacy *yaml.Node) {
	if current.Kind != yaml.MappingNode || legacy.Kind != yaml.MappingNode {
		return
	}
	for i := 0; i+1 < len(legacy.Content); i += 2 {
		k := legacy.Content[i]
		if k.Kind != yaml.ScalarNode {
			continue
		}
		present := false
		for j := 0; j+1 < len(current.Content); j += 2 {
			if c := current.Content[j]; c.Kind == yaml.ScalarNode && c.Value == k.Value {
				present = true
				break
			}
		}
		if !present {
			current.Content = append(current.Content, k, legacy.Content[i+1])
		}
	}
}

func Parse(r io.Reader) (*Config, error) {
	cfg := Default()
	var doc yaml.Node
	if err := yaml.NewDecoder(r).Decode(&doc); err != nil {
		if err == io.EOF {
			return nil, ops.New(ops.CategoryInvalidInput, "configuration is empty")
		}
		return nil, ops.Wrap(ops.CategoryInvalidInput, err, "configuration does not parse: "+err.Error()).
			WithRemediation("fix the YAML syntax")
	}
	var legacy, obsolete []string
	translateLegacyKeys(&doc, &legacy)
	dropObsoleteKeys(&doc, &obsolete)
	cfg.legacyKeys = legacy
	cfg.obsoleteKeys = obsolete
	// The decoder fills a map that already holds entries instead of
	// replacing it, so a default map entry would survive a file that lists
	// the map without it. A map the file names replaces the default whole.
	if hasKey(&doc, "sandbox_defaults", "agent_model") {
		cfg.SandboxDefaults.AgentModel = nil
	}
	if hasKey(&doc, "image_refresh", "components") {
		cfg.ImageRefresh.Components = nil
	}
	// Re-serialise the translated tree so the strict decoder still runs:
	// KnownFields is a decoder option and has no equivalent on a node.
	translated, err := yaml.Marshal(&doc)
	if err != nil {
		return nil, ops.Wrap(ops.CategoryInternal, err, "configuration cannot be re-encoded after key translation")
	}
	dec := yaml.NewDecoder(bytes.NewReader(translated))
	dec.KnownFields(true)
	if err := dec.Decode(cfg); err != nil {
		if err == io.EOF {
			return nil, ops.New(ops.CategoryInvalidInput, "configuration is empty")
		}
		remedy := "fix the YAML syntax or remove the unknown field"
		if strings.Contains(err.Error(), "not found in type") {
			// The usual cause is a configuration written for a newer smith
			// than the binary reading it: on an upgrade the file is edited
			// before `smith install --apply` installs the new daemon, and the
			// old one then refuses to start on a field it does not know.
			remedy = "remove the unknown field, or install the version that knows it: a field a newer smith added makes an older daemon refuse to start, so `sudo smith install --apply` comes before the configuration is edited"
		}
		return nil, ops.Wrap(ops.CategoryInvalidInput, err, "configuration does not parse: "+err.Error()).
			WithRemediation(remedy)
	}
	// Two enum values were spelled with the old word as well. They live in
	// the operator's file, so they are translated rather than refused.
	if cfg.SandboxDefaults.CacheScope == "session" {
		cfg.SandboxDefaults.CacheScope = "sandbox"
		cfg.legacyKeys = append(cfg.legacyKeys, "cache_scope: session")
	}
	if cfg.Access.IdentityScope == "session-uuid" {
		cfg.Access.IdentityScope = "sandbox-uuid"
		cfg.legacyKeys = append(cfg.legacyKeys, "identity_scope: session-uuid")
	}
	// The Herdr TUI provider was named after the vendor while it was the
	// only one (ADR-0038 D2).
	if cfg.Terminal.Provider == legacyTerminalHerdr {
		cfg.Terminal.Provider = TerminalHerdrTUI
		cfg.legacyKeys = append(cfg.legacyKeys, "provider: "+legacyTerminalHerdr)
	}
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	return cfg, nil
}

var (
	unixNameRE = regexp.MustCompile(`^[a-z_][a-z0-9_-]{0,31}$`)
	literalRE  = regexp.MustCompile(`^[a-z][a-z0-9-]{2,31}$`)
)

// Validate checks every field and returns one error listing all problems.
func (c *Config) Validate() error {
	var problems []string
	add := func(format string, args ...any) {
		problems = append(problems, fmt.Sprintf(format, args...))
	}
	oneOf := func(field, value string, allowed ...string) {
		for _, a := range allowed {
			if value == a {
				return
			}
		}
		add("%s must be one of %s, got %q", field, strings.Join(allowed, "|"), value)
	}
	oneOf("auth.secret_store", c.Auth.SecretStore, "file", "memory")
	if _, _, err := ParseWindow(c.ImageRefresh.Window); err != nil {
		add("image_refresh.window: %v", err)
	}
	for _, name := range sortedKeys(c.ImageRefresh.Components) {
		comp := c.ImageRefresh.Components[name]
		field := "image_refresh.components." + name
		if comp.Follow != "" {
			oneOf(field+".follow", comp.Follow, "latest", "none")
		}
		if comp.Channel != "" {
			oneOf(field+".channel", comp.Channel, "stable", "latest")
		}
		if comp.MinAge != "" {
			if d, err := time.ParseDuration(comp.MinAge); err != nil || d < 0 {
				add("%s.min_age must be a duration of 0 or more such as 48h, got %q", field, comp.MinAge)
			}
		}
	}
	if c.Auth.SecretDir != "" && !filepath.IsAbs(c.Auth.SecretDir) {
		add("auth.secret_dir must be an absolute path")
	}
	absPath := func(field, value string) {
		if !filepath.IsAbs(value) {
			add("%s must be an absolute path, got %q", field, value)
		}
	}
	unixName := func(field, value string) {
		if !unixNameRE.MatchString(value) {
			add("%s must be a valid unix account name, got %q", field, value)
		}
	}

	if c.SchemaVersion != SchemaVersion {
		add("schema_version must be %d, got %d", SchemaVersion, c.SchemaVersion)
	}

	oneOf("runtime.backend", c.Runtime.Backend, "docker-rootless")
	unixName("runtime.account", c.Runtime.Account)
	if !strings.HasPrefix(c.Runtime.ControlEndpoint, "unix:///") {
		add("runtime.control_endpoint must be a unix:// absolute socket path, got %q", c.Runtime.ControlEndpoint)
	}
	if c.Runtime.DockerEndpoint != "" && !strings.HasPrefix(c.Runtime.DockerEndpoint, "unix:///") {
		add("runtime.docker_endpoint must be empty or a unix:// absolute socket path, got %q", c.Runtime.DockerEndpoint)
	}
	absPath("runtime.state_dir", c.Runtime.StateDir)
	if !c.Runtime.RequireRootless {
		add("runtime.require_rootless must be true: a rootful backend is not supported")
	}
	if c.Runtime.ImageLock == "" {
		add("runtime.image_lock must point to the image lock file")
	}

	oneOf("sandbox_defaults.profile", c.SandboxDefaults.Profile, "container-interactive", "container-headless", "vm-isolated", "vm")
	if q := c.Backends.QEMU; q.Enabled {
		absPath("backends.qemu.binary", q.Binary)
		absPath("backends.qemu.virtiofsd", q.Virtiofsd)
		absPath("backends.qemu.passt", q.Passt)
		if q.DefaultCPUs < 1 {
			add("backends.qemu.default_cpus must be at least 1, got %d", q.DefaultCPUs)
		}
		if q.DefaultMemory < 1<<30 {
			add("backends.qemu.default_memory must be at least 1GiB, got %s", q.DefaultMemory)
		}
		if q.DockerDiskMax <= 0 {
			add("backends.qemu.docker_disk_max must be a positive size, got %s", q.DockerDiskMax)
		}
		if q.MemoryMargin <= 0 {
			add("backends.qemu.memory_margin must be a positive size, got %s", q.MemoryMargin)
		}
	}
	if c.SandboxDefaults.Image == "" {
		add("sandbox_defaults.image must not be empty")
	}
	absPath("sandbox_defaults.workspace", c.SandboxDefaults.Workspace)
	absPath("sandbox_defaults.home", c.SandboxDefaults.Home)
	unixName("sandbox_defaults.user", c.SandboxDefaults.User)
	oneOf("sandbox_defaults.workspace_mode", c.SandboxDefaults.WorkspaceMode, "independent-clone")
	if c.SandboxDefaults.Egress != "" {
		oneOf("sandbox_defaults.egress", c.SandboxDefaults.Egress, "allowlist", "public")
	}
	if c.Egress.Mode != "" {
		oneOf("egress.mode", c.Egress.Mode, "allowlist", "public")
	}
	if c.SandboxDefaults.Egress == "public" && c.Egress.Mode != "public" {
		add("sandbox_defaults.egress is public but egress.mode is not: the default cannot exceed the ceiling")
	}
	for _, port := range c.Egress.PublicPorts {
		if port < 1 || port > 65535 {
			add("egress.public_ports contains %d, which is not a port", port)
		}
	}
	// "session" is the pre-rename spelling of the same value and is still
	// accepted; normalizeLegacyValues rewrites it before validation.
	oneOf("sandbox_defaults.cache_scope", c.SandboxDefaults.CacheScope, "sandbox")
	oneOf("sandbox_defaults.network", c.SandboxDefaults.Network, "restricted-egress", "no-egress")
	for adapter, model := range c.SandboxDefaults.AgentModel {
		if !IsModelToken(model) {
			add("sandbox_defaults.agent_model.%s must be a model identifier of letters, digits, '-', '.' or '_' (at most 64 characters)", adapter)
		}
		if !IsModelToken(adapter) {
			add("sandbox_defaults.agent_model has an invalid adapter name %s", adapter)
		}
	}
	if c.SandboxDefaults.AutoStop {
		add("sandbox_defaults.auto_stop must be false: idle detection cannot decide that an agent is safe to stop")
	}
	if c.SandboxDefaults.ResumeOnHostBoot {
		add("sandbox_defaults.resume_on_host_boot must be false: sandboxes resume only on explicit request")
	}

	oneOf("terminal.provider", c.Terminal.Provider, TerminalProviders()...)
	oneOf("terminal.cold_resume_owner", c.Terminal.ColdResumeOwner, "smith")

	oneOf("access.transport", c.Access.Transport, "openssh")
	if c.Access.HostBind != "127.0.0.1" {
		add("access.host_bind must be 127.0.0.1: sandbox endpoints are never exposed on other addresses, got %q", c.Access.HostBind)
	}
	if len(c.Access.HostPortPool) != 2 {
		add("access.host_port_pool must be [low, high], got %v", c.Access.HostPortPool)
	} else {
		lo, hi := c.Access.HostPortPool[0], c.Access.HostPortPool[1]
		if lo < 1024 || hi > 65535 || lo >= hi {
			add("access.host_port_pool must satisfy 1024 <= low < high <= 65535, got [%d, %d]", lo, hi)
		}
	}
	unixName("access.gateway_account", c.Access.GatewayAccount)
	if c.Access.PublicExposure {
		add("access.public_exposure must be false")
	}
	if c.Access.ForwardAgent {
		add("access.forward_agent must be false")
	}
	oneOf("access.identity_scope", c.Access.IdentityScope, "sandbox-uuid")
	if !c.Access.VerifyHostKeys {
		add("access.verify_host_keys must be true: host key checking cannot be disabled")
	}
	oneOf("access.ingress_mechanism", c.Access.IngressMechanism, "exec-relay")

	oneOf("remote_control.transport", c.RemoteControl.Transport, "ssh-stdio")
	unixName("remote_control.account", c.RemoteControl.Account)
	if !literalRE.MatchString(c.RemoteControl.RequestLiteral) {
		add("remote_control.request_literal must match %s, got %q", literalRE.String(), c.RemoteControl.RequestLiteral)
	}

	agg := c.Resources.Aggregate
	if agg.CPUWeight < 1 || agg.CPUWeight > 10000 {
		add("resources.aggregate.cpu_weight must be within 1..10000, got %d", agg.CPUWeight)
	}
	if agg.MemoryHigh <= 0 || agg.MemoryMax <= 0 {
		add("resources.aggregate.memory_high and memory_max must be positive")
	} else if agg.MemoryHigh >= agg.MemoryMax {
		add("resources.aggregate.memory_high (%s) must be below memory_max (%s)", agg.MemoryHigh, agg.MemoryMax)
	}
	if agg.PidsMax < 1 {
		add("resources.aggregate.pids_max must be positive, got %d", agg.PidsMax)
	}
	sess := c.Resources.SandboxDefaults
	if sess.CPUQuota != nil && *sess.CPUQuota <= 0 {
		add("resources.sandbox_defaults.cpu_quota must be null or positive, got %v", *sess.CPUQuota)
	}
	if sess.MemoryMax <= 0 {
		add("resources.sandbox_defaults.memory_max must be positive")
	} else if agg.MemoryMax > 0 && sess.MemoryMax > agg.MemoryMax {
		add("resources.sandbox_defaults.memory_max (%s) must not exceed aggregate memory_max (%s)", sess.MemoryMax, agg.MemoryMax)
	}
	if sess.PidsMax < 1 {
		add("resources.sandbox_defaults.pids_max must be positive, got %d", sess.PidsMax)
	} else if agg.PidsMax > 0 && sess.PidsMax > agg.PidsMax {
		add("resources.sandbox_defaults.pids_max (%d) must not exceed aggregate pids_max (%d)", sess.PidsMax, agg.PidsMax)
	}

	if c.Security.RuntimeSocketInGuest {
		add("security.runtime_socket_in_guest must be false")
	}
	if c.Security.ArbitraryHostMounts {
		add("security.arbitrary_host_mounts must be false")
	}
	if c.Security.HostNamespaces {
		add("security.host_namespaces must be false")
	}
	if c.Security.Privileged {
		add("security.privileged must be false")
	}

	unixName("egress.proxy_account", c.Egress.ProxyAccount)
	if c.Egress.ProxyPort < 1024 || c.Egress.ProxyPort > 65535 {
		add("egress.proxy_port must be within 1024..65535, got %d", c.Egress.ProxyPort)
	}
	absPath("egress.allowlist", c.Egress.Allowlist)
	if c.Egress.ProxyAccount == c.Runtime.Account {
		add("egress.proxy_account must differ from runtime.account: the firewall rule keys on the runtime UID")
	}
	if g := c.Egress.Gateway; g != "" {
		// A sandbox addresses the proxy by IP: the gateway is what
		// RootlessKit maps the host to, and a name would have to be
		// resolved inside a namespace whose DNS the proxy itself gates.
		if ip := net.ParseIP(g); ip == nil {
			add("egress.gateway must be an IP address, got %q", g)
		} else if ip.IsUnspecified() {
			add("egress.gateway must not be the unspecified address")
		}
	}

	if len(problems) == 0 {
		return nil
	}
	return ops.New(ops.CategoryInvalidInput, "configuration is invalid:\n  - "+strings.Join(problems, "\n  - ")).
		WithRemediation("fix the listed fields; policy fields cannot be relaxed through configuration")
}

// IsModelToken reports whether s can travel to an agent as a model identifier:
// letters, digits, '-', '.' and '_', at most 64 characters. Adapters pass the
// value on the command line, so nothing else is accepted.
func IsModelToken(s string) bool {
	if s == "" || len(s) > 64 {
		return false
	}
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '.', r == '_':
		default:
			return false
		}
	}
	return true
}
