// Package gitforge holds the forge-side knowledge of the git-forge auth
// profile (ADR-0015 Decision 2): which forge a host belongs to, which
// username rides next to a token, how the token creation form is
// prefilled, how a repository list is discovered from local clones and how
// push access is verified before a token is stored. It is shared by the
// smith CLI (operator side, where the token is in hand) and by smithd
// (validation of the stored metadata). Nothing here touches the secret
// store.
package gitforge

import (
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/darkodemic/smith/internal/hostname"
)

// Forge kinds. The kind decides which CLI tool gets the token, which
// username git sends next to it and which template URL is built; the
// credential helper itself never looks at it.
const (
	ForgeGitHub  = "github"
	ForgeGitLab  = "gitlab"
	ForgeGeneric = "generic"
)

// Well-known hosts.
const (
	HostGitHub = "github.com"
	HostGitLab = "gitlab.com"
)

// Expiry bounds. GitHub accepts 1 to 366 days for a fine-grained token;
// GitLab caps a personal access token at 365 days unless an administrator
// raises it. The default follows the operator's decision of 9 September
// 2026. "none" is refused: a token without an expiry is exactly what
// `auth check` exists to warn about.
const (
	DefaultExpiryDays = 365
	MaxExpiryDays     = 366
	// ExpiryWarnDays is when `auth check` starts to warn.
	ExpiryWarnDays = 30
)

// DeriveForge maps a host to its forge kind: github.com is GitHub,
// gitlab.com is GitLab, anything else is generic until --forge says
// otherwise for a self-hosted instance.
func DeriveForge(host string) string {
	switch hostname.Normalize(host) {
	case HostGitHub:
		return ForgeGitHub
	case HostGitLab:
		return ForgeGitLab
	default:
		return ForgeGeneric
	}
}

// ValidForge reports whether s names a known forge kind.
func ValidForge(s string) bool {
	return s == ForgeGitHub || s == ForgeGitLab || s == ForgeGeneric
}

// DefaultUsername is what git sends next to the token. GitHub and GitLab do
// not check it for token auth but each documents a conventional value; a
// generic forge has no convention, so the operator must name one.
func DefaultUsername(forge string) string {
	switch forge {
	case ForgeGitHub:
		return "x-access-token"
	case ForgeGitLab:
		return "oauth2"
	default:
		return ""
	}
}

// ResolveHost turns the --host value into a host name: the shorthands
// "github" and "gitlab" mean the public instances, anything else is the
// host name of a self-hosted forge, validated like NormalizeHost.
func ResolveHost(raw string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "github":
		return HostGitHub, nil
	case "gitlab":
		return HostGitLab, nil
	}
	return NormalizeHost(raw)
}

// NormalizeHost lowercases and validates a forge host. Ports and schemes
// are refused: the credential helper matches on the bare host git reports.
func NormalizeHost(raw string) (string, error) {
	host := hostname.Normalize(raw)
	if host == "" {
		return "", fmt.Errorf("host is required")
	}
	if strings.ContainsAny(host, "/:@ ") {
		return "", fmt.Errorf("host %q must be a bare host name without scheme, port or path", raw)
	}
	if err := hostname.Validate(host); err != nil {
		return "", fmt.Errorf("host %q is not a valid host name: %v", raw, err)
	}
	return host, nil
}

var usernameRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._@+-]{0,127}$`)

// ValidUsername accepts the usernames forges document for token auth.
func ValidUsername(s string) bool { return usernameRE.MatchString(s) }

// ParseExpiryDays parses the --expires-in value. It refuses "none", zero
// and anything beyond MaxExpiryDays.
func ParseExpiryDays(s string) (int, error) {
	s = strings.TrimSpace(strings.ToLower(s))
	if s == "" {
		return DefaultExpiryDays, nil
	}
	if s == "none" || s == "never" || s == "0" {
		return 0, fmt.Errorf("--expires-in %s is refused: a git token must expire so that `smith auth check` can warn before it does", s)
	}
	var days int
	if _, err := fmt.Sscanf(s, "%d", &days); err != nil || fmt.Sprint(days) != s {
		return 0, fmt.Errorf("--expires-in %q must be a number of days", s)
	}
	if days < 1 || days > MaxExpiryDays {
		return 0, fmt.Errorf("--expires-in %d is out of range; forges accept 1 to %d days", days, MaxExpiryDays)
	}
	return days, nil
}

// ExpiresAt turns a day count into the profile's expiry instant.
func ExpiresAt(now time.Time, days int) time.Time {
	return now.UTC().Add(time.Duration(days) * 24 * time.Hour).Truncate(time.Second)
}
