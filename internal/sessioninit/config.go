// Package sessioninit implements the in-container service supervisor that
// smith-session-init runs. It starts the sandbox services (sshd for the
// interactive profile, the Herdr server, and for headless runtimes the agent
// itself), drops privileges for every workload process, publishes readiness
// markers and never restarts a dead service on its own: a dead agent must not
// silently become a new conversation, and a dead sshd must not hide the fact
// that recovery is needed.
package sessioninit

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Profile mirrors backend.Profile without importing it, so that the
// in-container binary stays small.
type Profile string

// Supported profiles.
const (
	ProfileInteractive Profile = "container-interactive"
	ProfileHeadless    Profile = "container-headless"
)

// Config is the per-run supervisor configuration. The sandbox service writes
// it into the run's state directory and mounts it read-only; there are no
// secrets in it.
type Config struct {
	Profile Profile `json:"profile"`
	User    string  `json:"user"`
	UID     uint32  `json:"uid"`
	GID     uint32  `json:"gid"`
	// Groups are the supplementary groups of the sandbox user's processes.
	// The container leaves them empty; the VM guest resolves them from
	// its account database, where the user is in the docker group.
	Groups    []uint32          `json:"groups,omitempty"`
	Home      string            `json:"home"`
	Workspace string            `json:"workspace"`
	ReadyDir  string            `json:"ready_dir"`
	Env       map[string]string `json:"env,omitempty"`
	SSHD      *SSHDConfig       `json:"sshd,omitempty"`
	Herdr     *HerdrConfig      `json:"herdr,omitempty"`
	HerdrCore *HerdrCoreConfig  `json:"herdr_core,omitempty"`
	Agent     *AgentConfig      `json:"agent,omitempty"`
	// StopGraceSeconds bounds how long a service gets after SIGTERM before
	// SIGKILL. Zero means the default of 20 seconds.
	StopGraceSeconds int `json:"stop_grace_seconds,omitempty"`
}

// SSHDConfig describes the sandbox sshd (interactive profile only).
type SSHDConfig struct {
	Enabled bool   `json:"enabled"`
	Binary  string `json:"binary"`
	Config  string `json:"config"`
	Port    int    `json:"port"`
}

// HerdrConfig describes the Herdr server run as the sandbox user.
type HerdrConfig struct {
	Enabled    bool     `json:"enabled"`
	Binary     string   `json:"binary"`
	SocketPath string   `json:"socket_path"`
	Args       []string `json:"args,omitempty"`
}

// HerdrCoreConfig describes the herdr-core server run as the sandbox user
// (ADR-0038). SocketPath is where the core listens by its own defaults; it
// is only watched for readiness and never handed to the core, so that SSH
// clients resolve the same socket.
type HerdrCoreConfig struct {
	Enabled    bool   `json:"enabled"`
	Binary     string `json:"binary"`
	SocketPath string `json:"socket_path"`
}

// Terminal servers an interactive runtime can run. The names are the
// provider identifiers of the daemon's configuration.
const (
	TerminalHerdrTUI  = "herdr-tui"
	TerminalHerdrCore = "herdr-core"
)

// UseTerminal makes the named terminal server the one an interactive
// configuration runs. The default configuration runs Herdr TUI; an empty name
// keeps it. A runtime runs one terminal server, so the other is dropped.
func (c *Config) UseTerminal(name string) error {
	switch name {
	case "", TerminalHerdrTUI:
		return nil
	case TerminalHerdrCore:
		if c.Profile != ProfileInteractive {
			return errors.New("a terminal server is only run in the interactive profile")
		}
		c.Herdr = nil
		c.HerdrCore = &HerdrCoreConfig{Enabled: true, Binary: DefaultHerdrCoreBinary, SocketPath: filepath.Join(c.Home, DefaultHerdrCoreSocket)}
		return nil
	}
	return fmt.Errorf("unknown terminal %q: this image knows %s and %s", name, TerminalHerdrTUI, TerminalHerdrCore)
}

// AgentConfig describes an agent started directly by the supervisor. It is
// used by headless runtimes; interactive runtimes launch the agent through the
// terminal provider instead.
type AgentConfig struct {
	Enabled bool              `json:"enabled"`
	Argv    []string          `json:"argv"`
	Env     map[string]string `json:"env,omitempty"`
	Cwd     string            `json:"cwd,omitempty"`
}

// DefaultReadyDir is where readiness markers live; it is on the /run tmpfs.
const DefaultReadyDir = "/run/smith/ready"

// Load reads a configuration file.
func Load(path string) (*Config, error) {
	data, err := os.ReadFile(filepath.Clean(path))
	if err != nil {
		return nil, fmt.Errorf("read config: %w", err)
	}
	return Parse(data)
}

// Parse decodes and validates configuration JSON.
func Parse(data []byte) (*Config, error) {
	var cfg Config
	if err := json.Unmarshal(data, &cfg); err != nil {
		return nil, fmt.Errorf("config is not valid JSON: %w", err)
	}
	if cfg.ReadyDir == "" {
		cfg.ReadyDir = DefaultReadyDir
	}
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	return &cfg, nil
}

// Validate enforces the invariants the supervisor relies on.
func (c *Config) Validate() error {
	var problems []string
	add := func(format string, args ...any) { problems = append(problems, fmt.Sprintf(format, args...)) }
	if c.Profile != ProfileInteractive && c.Profile != ProfileHeadless {
		add("profile must be %s or %s", ProfileInteractive, ProfileHeadless)
	}
	if c.User == "" {
		add("user is required")
	}
	if c.UID == 0 {
		add("uid must not be 0: workloads never run as root")
	}
	if !filepath.IsAbs(c.Home) || !filepath.IsAbs(c.Workspace) || !filepath.IsAbs(c.ReadyDir) {
		add("home, workspace and ready_dir must be absolute paths")
	}
	for k := range c.Env {
		if !validEnvName(k) {
			add("env name %q is invalid", k)
		}
	}
	if c.SSHD != nil && c.SSHD.Enabled {
		if c.Profile != ProfileInteractive {
			add("sshd is only allowed in the interactive profile")
		}
		if !filepath.IsAbs(c.SSHD.Binary) || !filepath.IsAbs(c.SSHD.Config) {
			add("sshd.binary and sshd.config must be absolute paths")
		}
		if c.SSHD.Port < 1 || c.SSHD.Port > 65535 {
			add("sshd.port must be within 1..65535")
		}
	}
	if c.Herdr != nil && c.Herdr.Enabled {
		if !filepath.IsAbs(c.Herdr.Binary) || !filepath.IsAbs(c.Herdr.SocketPath) {
			add("herdr.binary and herdr.socket_path must be absolute paths")
		}
	}
	if c.HerdrCore != nil && c.HerdrCore.Enabled {
		if !filepath.IsAbs(c.HerdrCore.Binary) || !filepath.IsAbs(c.HerdrCore.SocketPath) {
			add("herdr_core.binary and herdr_core.socket_path must be absolute paths")
		}
		if c.Herdr != nil && c.Herdr.Enabled {
			add("herdr and herdr_core cannot both be enabled: a runtime runs one terminal server")
		}
	}
	if c.Agent != nil && c.Agent.Enabled {
		if len(c.Agent.Argv) == 0 || !filepath.IsAbs(c.Agent.Argv[0]) {
			add("agent.argv must start with an absolute executable path")
		}
		if c.Agent.Cwd != "" && !filepath.IsAbs(c.Agent.Cwd) {
			add("agent.cwd must be absolute")
		}
		for k := range c.Agent.Env {
			if !validEnvName(k) {
				add("agent env name %q is invalid", k)
			}
		}
	}
	if len(problems) > 0 {
		return errors.New("invalid sandbox-init config: " + strings.Join(problems, "; "))
	}
	return nil
}

// StopGrace returns the configured grace period.
func (c *Config) StopGrace() time.Duration {
	if c.StopGraceSeconds <= 0 {
		return 20 * time.Second
	}
	return time.Duration(c.StopGraceSeconds) * time.Second
}

// WorkloadEnv builds the explicit environment for processes running as the
// sandbox user. Nothing is inherited from the supervisor's own environment.
// GIT_TERMINAL_PROMPT=0 is part of it (ADR-0015 Decision 2): git never
// authenticates from scratch inside a sandbox, so a clone or push that would
// ask for a password fails at once instead of waiting for input that never
// comes; a credential only ever arrives through the staged helper.
func (c *Config) WorkloadEnv(extra map[string]string) []string {
	env := map[string]string{
		"HOME":                c.Home,
		"USER":                c.User,
		"LOGNAME":             c.User,
		"SHELL":               "/bin/bash",
		"LANG":                "C.UTF-8",
		"LC_ALL":              "C.UTF-8",
		"TERM":                "xterm-256color",
		"GIT_TERMINAL_PROMPT": "0",
		"PATH": strings.Join([]string{
			filepath.Join(c.Home, ".local", "share", "mise", "shims"),
			filepath.Join(c.Home, ".local", "bin"),
			"/usr/local/bin", "/usr/bin", "/bin",
		}, ":"),
	}
	for k, v := range c.Env {
		env[k] = v
	}
	for k, v := range extra {
		env[k] = v
	}
	out := make([]string, 0, len(env))
	for k, v := range env {
		out = append(out, k+"="+v)
	}
	sortStrings(out)
	return out
}

func validEnvName(s string) bool {
	if s == "" {
		return false
	}
	for i, r := range s {
		switch {
		case r == '_', r >= 'A' && r <= 'Z', r >= 'a' && r <= 'z':
		case r >= '0' && r <= '9' && i > 0:
		default:
			return false
		}
	}
	return true
}

func sortStrings(s []string) {
	for i := 1; i < len(s); i++ {
		for j := i; j > 0 && s[j-1] > s[j]; j-- {
			s[j-1], s[j] = s[j], s[j-1]
		}
	}
}
