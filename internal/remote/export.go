package remote

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/darkodemic/smith/internal/access"
	"github.com/darkodemic/smith/internal/controlapi"
	"github.com/darkodemic/smith/internal/ops"
)

// DefaultAliasPrefix prefixes sandbox aliases in the exported ssh_config.
const DefaultAliasPrefix = "smith-"

// Default client file locations.
const (
	DefaultConfigFile     = "~/.ssh/smith.conf"
	DefaultKnownHostsFile = "~/.ssh/smith_known_hosts"
	DefaultIdentityFile   = "~/.ssh/id_ed25519_smith"
	DefaultGatewayAlias   = "smith-home-gateway"
)

// ExportOptions describe how to render the client files.
type ExportOptions struct {
	// Local renders direct loopback Host blocks for use on the workstation
	// itself; otherwise every sandbox goes through the gateway alias.
	Local          bool
	GatewayAlias   string
	GatewayHost    string
	GatewayPort    int
	GatewayUser    string
	IdentityFile   string
	KnownHostsFile string
	AliasPrefix    string
	// IdentityAgent names the SSH agent socket for a device key that is not
	// on disk (T2 finding #77). Empty leaves the line out.
	IdentityAgent string
}

func (o *ExportOptions) defaults() {
	if o.GatewayAlias == "" {
		o.GatewayAlias = DefaultGatewayAlias
	}
	if o.IdentityFile == "" {
		o.IdentityFile = DefaultIdentityFile
	}
	if o.KnownHostsFile == "" {
		o.KnownHostsFile = DefaultKnownHostsFile
	}
	if o.AliasPrefix == "" {
		o.AliasPrefix = DefaultAliasPrefix
	}
}

var (
	aliasRE      = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
	keyAliasRE   = regexp.MustCompile(`^smith/[0-9a-f-]{36}/[0-9a-f-]{36}$`)
	keyTypeRE    = regexp.MustCompile(`^(ssh-ed25519|ssh-rsa|ecdsa-sha2-nistp(256|384|521)|sk-ssh-ed25519@openssh\.com|sk-ecdsa-sha2-nistp256@openssh\.com)$`)
	knownHostsRE = regexp.MustCompile(`^\S+\s+\S+\s+\S+`)
)

// SandboxAlias returns the ssh alias for a sandbox name.
func SandboxAlias(prefix, name string) string { return prefix + name }

// sandboxTargets converts descriptors to validated targets, skipping
// sandboxes that are not running: a stale port must never become an alias.
func sandboxTargets(desc controlapi.AccessDescribeResult, prefix string) ([]access.SandboxTarget, error) {
	var out []access.SandboxTarget
	for _, s := range desc.Sandboxes {
		if s.Port == 0 || !s.Running {
			continue
		}
		alias := SandboxAlias(prefix, s.Name)
		if !aliasRE.MatchString(alias) {
			return nil, ops.New(ops.CategoryInvalidInput, "sandbox name renders an invalid ssh alias: "+s.Name)
		}
		user := s.User
		if user == "" {
			user = "dev"
		}
		out = append(out, access.SandboxTarget{Alias: alias, Port: s.Port, User: user, HostKeyAlias: s.HostKeyAlias})
	}
	return out, nil
}

// RenderGatewayConfig renders Host blocks that reach sandboxes through the
// forwarding-only gateway account (handover 16.3).
func RenderGatewayConfig(desc controlapi.AccessDescribeResult, opts ExportOptions) (string, error) {
	opts.defaults()
	host := opts.GatewayHost
	if host == "" {
		host = desc.GatewayHost
	}
	port := opts.GatewayPort
	if port == 0 {
		port = desc.GatewayPort
	}
	user := opts.GatewayUser
	if user == "" {
		user = desc.GatewayAccount
	}
	if user == "" {
		user = "smith-gateway"
	}
	if host == "" {
		return "", ops.New(ops.CategoryInvalidInput, "gateway host is unknown").
			WithRemediation("pass --gateway-host or register the remote with `smith remote add`")
	}
	targets, err := sandboxTargets(desc, opts.AliasPrefix)
	if err != nil {
		return "", err
	}
	return access.RenderClientConfig(access.GatewayTarget{
		Alias: opts.GatewayAlias, HostName: host, Port: port, User: user,
		IdentityFile: opts.IdentityFile, KnownHostsFile: opts.KnownHostsFile, IdentityAgent: opts.IdentityAgent,
	}, targets)
}

// RenderLocalConfig renders Host blocks that connect directly to the host
// loopback endpoints, for use on the workstation itself where no jump host is
// needed. The same validation rules as the gateway variant apply.
func RenderLocalConfig(desc controlapi.AccessDescribeResult, opts ExportOptions) (string, error) {
	opts.defaults()
	if opts.IdentityAgent != "" && !ValidPath(opts.IdentityAgent) {
		return "", ops.New(ops.CategoryInvalidInput, "identity agent path is invalid")
	}
	if !ValidPath(opts.IdentityFile) || !ValidPath(opts.KnownHostsFile) {
		return "", ops.New(ops.CategoryInvalidInput, "identity and known_hosts paths must be absolute or ~ paths")
	}
	targets, err := sandboxTargets(desc, opts.AliasPrefix)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	b.WriteString("# Managed by smith (local variant); edit through `smith ssh-config`, not by hand.\n")
	for _, s := range targets {
		if s.Port < 1024 || s.Port > 65535 {
			return "", ops.New(ops.CategoryInvalidInput, "sandbox port is invalid")
		}
		if !access.ValidUnixName(s.User) || !keyAliasRE.MatchString(s.HostKeyAlias) {
			return "", ops.New(ops.CategoryInvalidInput, "sandbox user or host key alias is invalid")
		}
		fmt.Fprintf(&b, "Host %s\n", s.Alias)
		fmt.Fprintf(&b, "    HostName 127.0.0.1\n    Port %d\n    User %s\n", s.Port, s.User)
		fmt.Fprintf(&b, "    IdentityFile %s\n", opts.IdentityFile)
		if opts.IdentityAgent != "" {
			fmt.Fprintf(&b, "    IdentityAgent %s\n", opts.IdentityAgent)
		}
		b.WriteString("    IdentitiesOnly yes\n    ForwardAgent no\n")
		fmt.Fprintf(&b, "    HostKeyAlias %s\n", s.HostKeyAlias)
		b.WriteString("    StrictHostKeyChecking yes\n")
		fmt.Fprintf(&b, "    UserKnownHostsFile %s\n", opts.KnownHostsFile)
		b.WriteString("    ServerAliveInterval 30\n    ServerAliveCountMax 3\n\n")
	}
	return b.String(), nil
}

// KnownHostsLines validates and returns the pinned known_hosts lines of the
// descriptors. Each line must be "alias type base64" with the alias equal to
// the descriptor's host key alias.
func KnownHostsLines(desc controlapi.AccessDescribeResult) ([]string, error) {
	var out []string
	for _, s := range desc.Sandboxes {
		if s.HostKeyLine == "" {
			continue
		}
		if strings.ContainsAny(s.HostKeyLine, "\r\n") {
			return nil, ops.New(ops.CategoryInvalidInput, "host key line contains a line break")
		}
		fields := strings.Fields(s.HostKeyLine)
		if len(fields) != 3 || fields[0] != s.HostKeyAlias || !keyAliasRE.MatchString(fields[0]) || !keyTypeRE.MatchString(fields[1]) {
			return nil, ops.New(ops.CategoryInvalidInput, "host key line for "+s.Name+" is malformed")
		}
		if _, err := base64.StdEncoding.DecodeString(fields[2]); err != nil {
			return nil, ops.New(ops.CategoryInvalidInput, "host key for "+s.Name+" is not valid base64")
		}
		out = append(out, strings.Join(fields, " "))
	}
	return out, nil
}

// MergeKnownHosts replaces existing lines for the aliases in lines, keeps
// every other line (including foreign hosts and comments) and appends the
// new ones. Lines for smith/ aliases that are not in the new set are kept,
// because a stopped sandbox keeps its identity.
func MergeKnownHosts(existing []byte, lines []string) []byte {
	replace := map[string]bool{}
	for _, l := range lines {
		if f := strings.Fields(l); len(f) > 0 {
			replace[f[0]] = true
		}
	}
	var out bytes.Buffer
	for _, raw := range strings.Split(string(existing), "\n") {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			continue
		}
		if knownHostsRE.MatchString(trimmed) {
			if f := strings.Fields(trimmed); replace[f[0]] {
				continue
			}
		}
		out.WriteString(raw)
		out.WriteString("\n")
	}
	for _, l := range lines {
		out.WriteString(l)
		out.WriteString("\n")
	}
	return out.Bytes()
}

// Export renders the ssh_config and known_hosts content for the descriptors.
func Export(desc controlapi.AccessDescribeResult, opts ExportOptions) (configText string, knownHosts []string, err error) {
	opts.defaults()
	if opts.Local {
		configText, err = RenderLocalConfig(desc, opts)
	} else {
		configText, err = RenderGatewayConfig(desc, opts)
	}
	if err != nil {
		return "", nil, err
	}
	knownHosts, err = KnownHostsLines(desc)
	if err != nil {
		return "", nil, err
	}
	return configText, knownHosts, nil
}

// WriteExport writes the config file and merges the known_hosts file, both
// atomically with mode 0600 under a 0700 directory. Paths may start with ~.
func WriteExport(configPath, knownHostsPath, configText string, knownHosts []string) (string, string, error) {
	cfgPath, err := ExpandHome(configPath)
	if err != nil {
		return "", "", err
	}
	khPath, err := ExpandHome(knownHostsPath)
	if err != nil {
		return "", "", err
	}
	for _, p := range []string{cfgPath, khPath} {
		if !filepath.IsAbs(p) {
			return "", "", ops.New(ops.CategoryInvalidInput, "output paths must be absolute: "+p)
		}
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			return "", "", ops.Wrap(ops.CategoryBackend, err, "cannot create "+filepath.Dir(p))
		}
	}
	if err := access.WriteFileAtomic(cfgPath, []byte(configText), 0o600); err != nil {
		return "", "", err
	}
	existing, err := os.ReadFile(filepath.Clean(khPath))
	if err != nil && !os.IsNotExist(err) {
		return "", "", ops.Wrap(ops.CategoryBackend, err, "cannot read "+khPath)
	}
	if err := access.WriteFileAtomic(khPath, MergeKnownHosts(existing, knownHosts), 0o600); err != nil {
		return "", "", err
	}
	return cfgPath, khPath, nil
}
