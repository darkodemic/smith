package access

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/darkodemic/smith/internal/ops"
)

// GatewayTarget describes the jump host the client connects through.
type GatewayTarget struct {
	Alias          string
	HostName       string
	Port           int
	User           string
	IdentityFile   string
	KnownHostsFile string
	// IdentityAgent names the SSH agent socket to ask for the device key.
	// It matters when the private key never touches the disk, for example a
	// key held in a password manager: `ssh -F file` replaces the operator's
	// own configuration, so an IdentityAgent declared there never reaches
	// the client and the connection fails as if the key were missing
	// (T2 finding #77). Empty leaves the line out.
	IdentityAgent string
}

// SandboxTarget describes one sandbox reachable through the gateway.
type SandboxTarget struct {
	Alias        string
	Port         int
	User         string
	HostKeyAlias string
}

var (
	aliasRE    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
	hostnameRE = regexp.MustCompile(`^(?:[A-Za-z0-9](?:[A-Za-z0-9-]{0,61}[A-Za-z0-9])?)(?:\.(?:[A-Za-z0-9](?:[A-Za-z0-9-]{0,61}[A-Za-z0-9])?))*\.?$|^\[?[0-9A-Fa-f:.]+\]?$`)
	keyAliasRE = regexp.MustCompile(`^smith/[0-9a-f-]{36}/[0-9a-f-]{36}$`)
	pathRE     = regexp.MustCompile(`^[~/][A-Za-z0-9._/~-]*$`)
)

// RenderClientConfig produces the Smith-managed ssh_config include. Every
// value is validated so that daemon-provided metadata can never inject a
// directive; the client, not the server, decides identity file paths.
func RenderClientConfig(gw GatewayTarget, sandboxes []SandboxTarget) (string, error) {
	if !aliasRE.MatchString(gw.Alias) {
		return "", ops.New(ops.CategoryInvalidInput, "gateway alias is invalid")
	}
	if !hostnameRE.MatchString(gw.HostName) || strings.ContainsAny(gw.HostName, " \t\r\n#") {
		return "", ops.New(ops.CategoryInvalidInput, "gateway hostname is invalid")
	}
	if gw.Port < 0 || gw.Port > 65535 {
		return "", ops.New(ops.CategoryInvalidInput, "gateway port is invalid")
	}
	if gw.IdentityAgent != "" && !pathRE.MatchString(gw.IdentityAgent) {
		return "", ops.New(ops.CategoryInvalidInput, "identity agent path is invalid")
	}
	if !ValidUnixName(gw.User) || !pathRE.MatchString(gw.IdentityFile) || !pathRE.MatchString(gw.KnownHostsFile) {
		return "", ops.New(ops.CategoryInvalidInput, "gateway user or file paths are invalid")
	}
	var b strings.Builder
	b.WriteString("# Managed by smith; edit through `smith ssh-config`, not by hand.\n")
	fmt.Fprintf(&b, "Host %s\n", gw.Alias)
	fmt.Fprintf(&b, "    HostName %s\n", gw.HostName)
	if gw.Port != 0 && gw.Port != 22 {
		fmt.Fprintf(&b, "    Port %d\n", gw.Port)
	}
	fmt.Fprintf(&b, "    User %s\n", gw.User)
	fmt.Fprintf(&b, "    IdentityFile %s\n", gw.IdentityFile)
	writeIdentityAgent(&b, gw.IdentityAgent)
	b.WriteString("    IdentitiesOnly yes\n    ForwardAgent no\n    StrictHostKeyChecking yes\n")
	fmt.Fprintf(&b, "    UserKnownHostsFile %s\n", gw.KnownHostsFile)
	b.WriteString("    ControlMaster no\n    ControlPath none\n\n")
	for _, s := range sandboxes {
		if !aliasRE.MatchString(s.Alias) || s.Alias == gw.Alias {
			return "", ops.New(ops.CategoryInvalidInput, "sandbox alias is invalid: "+s.Alias)
		}
		if s.Port < 1024 || s.Port > 65535 {
			return "", ops.New(ops.CategoryInvalidInput, "sandbox port is invalid")
		}
		if !ValidUnixName(s.User) || !keyAliasRE.MatchString(s.HostKeyAlias) {
			return "", ops.New(ops.CategoryInvalidInput, "sandbox user or host key alias is invalid")
		}
		fmt.Fprintf(&b, "Host %s\n", s.Alias)
		fmt.Fprintf(&b, "    HostName 127.0.0.1\n    Port %d\n    User %s\n", s.Port, s.User)
		fmt.Fprintf(&b, "    ProxyJump %s\n", gw.Alias)
		fmt.Fprintf(&b, "    IdentityFile %s\n", gw.IdentityFile)
		writeIdentityAgent(&b, gw.IdentityAgent)
		b.WriteString("    IdentitiesOnly yes\n    ForwardAgent no\n")
		fmt.Fprintf(&b, "    HostKeyAlias %s\n", s.HostKeyAlias)
		b.WriteString("    StrictHostKeyChecking yes\n")
		fmt.Fprintf(&b, "    UserKnownHostsFile %s\n", gw.KnownHostsFile)
		b.WriteString("    ServerAliveInterval 30\n    ServerAliveCountMax 3\n\n")
	}
	return b.String(), nil
}

var unixNameRE = regexp.MustCompile(`^[a-z_][a-z0-9_-]{0,31}$`)

// ValidUnixName reports whether s is a safe account name.
func ValidUnixName(s string) bool { return unixNameRE.MatchString(s) }

// writeIdentityAgent emits the agent line when one is configured. The
// generated file is used with `ssh -F`, which replaces the operator's own
// configuration, so the agent has to be named here or not at all.
func writeIdentityAgent(b *strings.Builder, socket string) {
	if socket == "" {
		return
	}
	fmt.Fprintf(b, "    IdentityAgent %s\n", socket)
}
