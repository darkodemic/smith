// Package uuidx holds the single definition of the UUID form Smith accepts.
//
// A conversation id, a sandbox id and a host id all travel through places
// that treat them as opaque path segments: token file names under the egress
// proxy, transcript file names in an agent's home, SSH identity directories.
// Those places accept only the canonical lowercase hyphenated form, so a
// lenient parser anywhere else creates ids that one component accepts and
// another rejects. Every validator in the tree goes through Valid.
package uuidx

import "regexp"

// canonical is the RFC 4122 textual form, lowercase and hyphenated. Braced,
// urn-prefixed, uppercase and unhyphenated variants are deliberately not
// accepted: they are legal UUIDs but not legal Smith identifiers.
var canonical = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// Valid reports whether s is a canonical lowercase hyphenated UUID.
func Valid(s string) bool { return canonical.MatchString(s) }
