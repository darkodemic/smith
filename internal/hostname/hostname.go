// Package hostname holds the rules for a DNS host name as Smith writes one
// into an allowlist, a credential helper or a forge profile. It has no
// dependency, so that client code (a forge profile is planned on the
// operator's device) and the egress policy of the host share one rule
// without the client linking the host's network code.
package hostname

import (
	"fmt"
	"strings"
)

// Normalize lowercases and strips a trailing dot.
func Normalize(host string) string {
	host = strings.ToLower(strings.TrimSpace(host))
	return strings.TrimSuffix(host, ".")
}

// Validate accepts lowercase ASCII DNS names: 1..253 bytes, labels of
// 1..63 characters from [a-z0-9-] that do not start or end with a hyphen.
// Internationalized names must be given as IDNA A-labels (xn--).
func Validate(host string) error {
	if host == "" {
		return fmt.Errorf("empty hostname")
	}
	if len(host) > 253 {
		return fmt.Errorf("hostname longer than 253 bytes")
	}
	labels := strings.Split(host, ".")
	for _, l := range labels {
		if l == "" {
			return fmt.Errorf("empty label")
		}
		if len(l) > 63 {
			return fmt.Errorf("label longer than 63 characters")
		}
		if l[0] == '-' || l[len(l)-1] == '-' {
			return fmt.Errorf("label %q starts or ends with a hyphen", l)
		}
		for i := 0; i < len(l); i++ {
			c := l[i]
			isAlnum := c >= 'a' && c <= 'z' || c >= '0' && c <= '9'
			if !isAlnum && c != '-' {
				return fmt.Errorf("label %q contains a character outside [a-z0-9-]", l)
			}
		}
	}
	last := labels[len(labels)-1]
	allDigits := true
	for i := 0; i < len(last); i++ {
		if last[i] < '0' || last[i] > '9' {
			allDigits = false
			break
		}
	}
	if allDigits {
		return fmt.Errorf("top-level label must not be numeric")
	}
	return nil
}
