package sessioninit

import (
	"os"
	"path/filepath"
)

// Image contract paths; the sandbox service relies on these and the image
// recipes install to them.
const (
	DefaultSSHDBinary   = "/usr/sbin/sshd"
	DefaultSSHDConfig   = "/etc/smith/sshd_config"
	DefaultSSHDPort     = 2222
	DefaultHerdrBinary  = "/usr/local/bin/herdr"
	DefaultHome         = "/home/dev"
	DefaultWorkspace    = "/workspace"
	DefaultUser         = "dev"
	DefaultUID          = 1000
	DefaultGID          = 1000
	DefaultHerdrSockDir = ".config/herdr"
	// herdr-core keeps its state, and the socket of its default session,
	// under the home's XDG state directory (ADR-0038).
	DefaultHerdrCoreBinary = "/usr/local/bin/herdr-core"
	DefaultHerdrCoreSocket = ".local/state/herdr-core/default/default.sock"
)

// DefaultConfig builds the supervisor configuration from the profile alone,
// following the image contract. Interactive runtimes get sshd and the Herdr
// server (UseTerminal swaps it for herdr-core); headless runtimes get no services because the sandbox service
// launches the agent through "agent start". The optional env is applied to
// every workload process.
func DefaultConfig(profile Profile, env map[string]string) *Config {
	cfg := &Config{
		Profile:   profile,
		User:      DefaultUser,
		UID:       DefaultUID,
		GID:       DefaultGID,
		Home:      DefaultHome,
		Workspace: DefaultWorkspace,
		ReadyDir:  ReadyDirFor(os.Geteuid()),
		Env:       env,
	}
	if profile == ProfileInteractive {
		cfg.SSHD = &SSHDConfig{Enabled: true, Binary: DefaultSSHDBinary, Config: DefaultSSHDConfig, Port: DefaultSSHDPort}
		cfg.Herdr = &HerdrConfig{Enabled: true, Binary: DefaultHerdrBinary, SocketPath: filepath.Join(DefaultHome, DefaultHerdrSockDir, "herdr.sock")}
	}
	return cfg
}

// ReadyDirFor picks the readiness directory: /run/smith/ready when the
// supervisor runs as container root (interactive profile), otherwise a
// directory on the writable /tmp tmpfs (headless profile runs as dev).
func ReadyDirFor(euid int) string {
	if euid == 0 {
		return DefaultReadyDir
	}
	return "/tmp/smith/ready"
}
