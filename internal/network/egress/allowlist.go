// Package egress implements the CONNECT-only forward proxy that realizes the
// restricted-egress policy (ADR-0006). The host firewall (ADR-0002) forces all
// sandbox traffic through this proxy; the proxy decides per destination. It
// never forwards plain HTTP, never intercepts TLS and never re-resolves a
// name between the policy check and the dial.
package egress

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/darkodemic/smith/internal/hostname"
	"github.com/darkodemic/smith/internal/ops"
)

// AllowlistSchemaVersion is the only supported allowlist file version.
const AllowlistSchemaVersion = 1

// Entry is one allowlisted destination: an exact host or a "*.suffix"
// wildcard, and the TCP ports permitted for it.
type Entry struct {
	Host        string `yaml:"host"`
	Ports       []int  `yaml:"ports"`
	Description string `yaml:"description,omitempty"`
	// AllowPrivate lets this one host resolve to a private (RFC 1918, ULA,
	// CGNAT) address: the operator-approved exception for a private LLM
	// gateway or a local inference server (ADR-0009). Loopback, link-local,
	// multicast and unspecified addresses stay denied regardless.
	AllowPrivate bool `yaml:"allow_private,omitempty"`
}

type allowlistFile struct {
	SchemaVersion int     `yaml:"schema_version"`
	Entries       []Entry `yaml:"entries"`
}

// Allowlist answers "may this host:port be reached".
type Allowlist struct {
	exact    map[string]Entry
	wildcard map[string]Entry
}

// LoadAllowlist reads and parses an allowlist file.
func LoadAllowlist(path string) (*Allowlist, error) {
	data, err := os.ReadFile(filepath.Clean(path))
	if err != nil {
		return nil, ops.Wrap(ops.CategoryNotFound, err, "egress allowlist not readable: "+path).
			WithRemediation("create the allowlist with `smith install` or fix the path")
	}
	return ParseAllowlist(data)
}

// ParseAllowlist parses allowlist YAML. Unknown fields, duplicate hosts,
// invalid host syntax and invalid ports are errors: a policy file that does
// not parse exactly must not be partially applied.
func ParseAllowlist(data []byte) (*Allowlist, error) {
	var f allowlistFile
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&f); err != nil {
		return nil, ops.Wrap(ops.CategoryInvalidInput, err, "egress allowlist does not parse: "+err.Error())
	}
	if f.SchemaVersion != AllowlistSchemaVersion {
		return nil, ops.Newf(ops.CategoryInvalidInput, "egress allowlist schema_version must be %d, got %d", AllowlistSchemaVersion, f.SchemaVersion)
	}
	a := &Allowlist{exact: map[string]Entry{}, wildcard: map[string]Entry{}}
	var problems []string
	for i, e := range f.Entries {
		host := e.Host
		pattern := host
		wildcard := false
		if strings.HasPrefix(host, "*.") {
			wildcard = true
			host = host[2:]
		}
		if err := ValidateHostname(host); err != nil {
			problems = append(problems, fmt.Sprintf("entries[%d].host %q: %v", i, e.Host, err))
			continue
		}
		if wildcard && strings.Count(host, ".") < 1 {
			problems = append(problems, fmt.Sprintf("entries[%d].host %q: wildcard suffix needs at least two labels", i, e.Host))
			continue
		}
		if len(e.Ports) == 0 {
			problems = append(problems, fmt.Sprintf("entries[%d].host %q: ports must not be empty", i, e.Host))
			continue
		}
		seen := map[int]bool{}
		bad := false
		for _, p := range e.Ports {
			if p < 1 || p > 65535 {
				problems = append(problems, fmt.Sprintf("entries[%d].host %q: port %d out of range", i, e.Host, p))
				bad = true
				break
			}
			seen[p] = true
		}
		if bad {
			continue
		}
		ports := make([]int, 0, len(seen))
		for p := range seen {
			ports = append(ports, p)
		}
		sort.Ints(ports)
		clean := Entry{Host: pattern, Ports: ports, Description: e.Description, AllowPrivate: e.AllowPrivate}
		target := a.exact
		if wildcard {
			target = a.wildcard
		}
		if _, dup := target[host]; dup {
			problems = append(problems, fmt.Sprintf("entries[%d].host %q: duplicate entry", i, e.Host))
			continue
		}
		target[host] = clean
	}
	if len(problems) > 0 {
		return nil, ops.New(ops.CategoryInvalidInput, "egress allowlist is invalid:\n  - "+strings.Join(problems, "\n  - ")).
			WithRemediation("fix the listed entries; hosts are lowercase ASCII, wildcards are *.suffix with at least two labels")
	}
	return a, nil
}

// Len returns the number of entries.
func (a *Allowlist) Len() int { return len(a.exact) + len(a.wildcard) }

// Allows reports whether host:port is permitted and returns the matching
// entry. The host is normalized (lowercase, trailing dot removed) and must
// be a valid hostname; IP literals never match.
func (a *Allowlist) Allows(host string, port int) (Entry, bool) {
	host = NormalizeHostname(host)
	if ValidateHostname(host) != nil {
		return Entry{}, false
	}
	if e, ok := a.exact[host]; ok {
		return e, hasPort(e, port)
	}
	rest := host
	for {
		idx := strings.IndexByte(rest, '.')
		if idx < 0 {
			return Entry{}, false
		}
		rest = rest[idx+1:]
		if e, ok := a.wildcard[rest]; ok {
			return e, hasPort(e, port)
		}
	}
}

func hasPort(e Entry, port int) bool {
	for _, p := range e.Ports {
		if p == port {
			return true
		}
	}
	return false
}

// NormalizeHostname lowercases and strips a trailing dot.
func NormalizeHostname(host string) string { return hostname.Normalize(host) }

// ValidateHostname accepts lowercase ASCII DNS names: 1..253 bytes, labels of
// 1..63 characters from [a-z0-9-] that do not start or end with a hyphen.
// Internationalized names must be given as IDNA A-labels (xn--).
func ValidateHostname(host string) error { return hostname.Validate(host) }
