package machines

import (
	"context"
	"os"
	"path/filepath"
	"strings"

	"github.com/darkodemic/smith/internal/client"
	"github.com/darkodemic/smith/internal/controlapi"
	"github.com/darkodemic/smith/internal/remote"
)

// ExportFlags are the choices of a command that writes the managed
// ssh_config and known_hosts: where the files are, which key the aliases
// name and how a remote's gateway is reached.
type ExportFlags struct {
	ConfigFile    string
	KnownHosts    string
	Identity      string
	IdentityAgent string
	GatewayHost   string
	GatewayPort   int
	GatewayUser   string
	AliasPrefix   string
}

// DefaultExportFlags are the managed SSH files with the defaults of
// `smith ssh-config`, the ones the Include of ~/.ssh/config points at.
func DefaultExportFlags() ExportFlags {
	return ExportFlags{ConfigFile: remote.DefaultConfigFile, KnownHosts: remote.DefaultKnownHostsFile,
		Identity: remote.DefaultIdentityFile, AliasPrefix: remote.DefaultAliasPrefix}
}

// Options turns the flags into export options for the local loopback
// variant or the gateway variant.
func (f ExportFlags) Options(local bool) remote.ExportOptions {
	return remote.ExportOptions{Local: local, GatewayHost: f.GatewayHost, GatewayPort: f.GatewayPort, GatewayUser: f.GatewayUser,
		IdentityFile: IdentityFileFor(f.Identity), KnownHostsFile: f.KnownHosts, AliasPrefix: f.AliasPrefix,
		IdentityAgent: ResolveIdentityAgent(f.IdentityAgent, f.Identity)}
}

// SyncResult reports what a refresh of the managed files wrote.
type SyncResult struct {
	ConfigFile string   `json:"config_file"`
	KnownHosts string   `json:"known_hosts"`
	Aliases    []string `json:"aliases"`
	Generation uint64   `json:"generation"`
	Local      bool     `json:"local"`
	Config     string   `json:"config,omitempty"`
}

// ExportOptions decides between the local loopback variant (on the
// workstation itself) and the gateway variant (through a remote), filling
// the gateway from the registry of workstations when the flags leave it
// open.
func ExportOptions(remoteName string, f ExportFlags) (remote.ExportOptions, error) {
	if remoteName == "" {
		return f.Options(true), nil
	}
	reg, err := remote.Load(client.RemotesPath())
	if err != nil {
		return remote.ExportOptions{}, err
	}
	r, err := reg.Get(remoteName)
	if err != nil {
		return remote.ExportOptions{}, err
	}
	o := f.Options(false)
	if o.GatewayHost == "" {
		o.GatewayHost = r.GatewayHost
	}
	if o.GatewayPort == 0 {
		o.GatewayPort = r.GatewayPort
	}
	if o.KnownHostsFile == remote.DefaultKnownHostsFile && r.KnownHostsFile != "" {
		o.KnownHostsFile = r.KnownHostsFile
	}
	return o, nil
}

// WriteClientConfig renders the managed ssh_config and known_hosts from the
// daemon's descriptors and writes them atomically. remoteName is the remote
// in effect, empty for the local daemon.
func WriteClientConfig(remoteName string, desc controlapi.AccessDescribeResult, f ExportFlags) (*SyncResult, error) {
	opts, err := ExportOptions(remoteName, f)
	if err != nil {
		return nil, err
	}
	text, lines, err := remote.Export(desc, opts)
	if err != nil {
		return nil, err
	}
	cfgPath, khPath, err := remote.WriteExport(f.ConfigFile, opts.KnownHostsFile, text, lines)
	if err != nil {
		return nil, err
	}
	res := &SyncResult{ConfigFile: cfgPath, KnownHosts: khPath, Generation: desc.Generation, Local: opts.Local}
	for _, s := range desc.Sandboxes {
		if s.Port != 0 {
			res.Aliases = append(res.Aliases, remote.SandboxAlias(opts.AliasPrefix, s.Name))
		}
	}
	return res, nil
}

// SyncRemote refreshes this device's view of one workstation, as
// `smith remote sync NAME` does: it reads the daemon's SSH descriptors
// over s, a session on that remote, pins the workstation's identity on the
// first sync and refuses another one under the same name later, and writes
// the managed ssh_config and known_hosts with the default flags. It
// reports whether this call recorded the pin.
func SyncRemote(ctx context.Context, s *client.Session, name string) (*SyncResult, bool, error) {
	desc, err := client.DescribeAccess(ctx, s)
	if err != nil {
		return nil, false, err
	}
	pinned, err := client.PinHostUUID(client.RemotesPath(), name, desc.HostUUID)
	if err != nil {
		return nil, false, err
	}
	res, err := WriteClientConfig(name, desc, DefaultExportFlags())
	return res, pinned, err
}

// IncludesManagedConfig reports whether ~/.ssh/config already includes the
// managed file. It only reads; the file is never edited by smith.
func IncludesManagedConfig(managed string) bool {
	home, err := os.UserHomeDir()
	if err != nil {
		return false
	}
	data, err := os.ReadFile(filepath.Clean(filepath.Join(home, ".ssh", "config")))
	if err != nil {
		return false
	}
	want := strings.TrimPrefix(managed, home+"/")
	for _, raw := range strings.Split(string(data), "\n") {
		f := strings.Fields(raw)
		if len(f) >= 2 && strings.EqualFold(f[0], "Include") {
			for _, inc := range f[1:] {
				expanded, _ := remote.ExpandHome(inc)
				// ssh_config(5): a relative Include in the user's config
				// is relative to ~/.ssh.
				if !filepath.IsAbs(expanded) {
					expanded = filepath.Join(home, ".ssh", expanded)
				}
				if inc == managed || expanded == managed || strings.TrimPrefix(inc, "~/") == want {
					return true
				}
			}
		}
	}
	return false
}

// ResolveIdentityAgent decides which SSH agent socket the managed config
// should name. It matters only when the private key is not on disk, which is
// how a key held in a password manager looks: `ssh -F file` replaces the
// operator's own configuration, so an IdentityAgent declared there is never
// seen and the connection fails as if no key existed (T2 finding #77).
//
// Order: what the operator passed, then the IdentityAgent already written in
// ~/.ssh/config, then SSH_AUTH_SOCK. The operator's own configuration comes
// before the environment on purpose: SSH_AUTH_SOCK often points at whatever
// agent the shell started, which is not where the device key lives.
func ResolveIdentityAgent(explicit, identity string) string {
	if explicit != "" {
		return explicit
	}
	if !identityIsAgentHeld(identity) {
		return ""
	}
	if sock := identityAgentFromUserConfig(); sock != "" {
		return sock
	}
	if sock := os.Getenv("SSH_AUTH_SOCK"); sock != "" && remote.ValidPath(sock) {
		return sock
	}
	return ""
}

// identityIsAgentHeld reports whether only the public half is on disk.
func identityIsAgentHeld(identity string) bool {
	path, err := remote.ExpandHome(identity)
	if err != nil {
		return false
	}
	if _, err := os.Stat(path); err == nil {
		return false
	}
	_, err = os.Stat(path + ".pub")
	return err == nil
}

// identityAgentFromUserConfig reads the first IdentityAgent line out of the
// operator's own ~/.ssh/config. Only the value is taken; no other directive
// from that file is honoured.
func identityAgentFromUserConfig() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	// The path is the operator's own ~/.ssh/config, built from their home
	// directory and two fixed segments; nothing here comes from input.
	data, err := os.ReadFile(filepath.Join(home, ".ssh", "config"))
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(data), "\n") {
		fields := strings.Fields(strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), "=")))
		if len(fields) == 2 && strings.EqualFold(fields[0], "IdentityAgent") && remote.ValidPath(fields[1]) {
			return fields[1]
		}
	}
	return ""
}

// IdentityFileFor names the file ssh should offer. With the private key on
// disk that is the key itself; with only the public half there, naming the
// .pub is how OpenSSH selects the matching identity from an agent while
// IdentitiesOnly stays on.
func IdentityFileFor(identity string) string {
	if identityIsAgentHeld(identity) {
		return identity + ".pub"
	}
	return identity
}
