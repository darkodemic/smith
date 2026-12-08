// Package images carries the recipe files the host side has to know
// verbatim. The recipes themselves are built from this directory by
// smith-imagebuild; what is embedded here is compared against the image.
package images

import (
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
)

// ManagedSettings is Claude Code's managed settings file as the interactive
// recipe copies it to /etc/claude-code/managed-settings.json. It stands
// above every other settings source in a sandbox, so it is part of the
// trust boundary: the build labels the image with its digest and `smith
// doctor` compares that label with this copy (T-0025).
//
//go:embed interactive/managed-settings.json
var ManagedSettings []byte

// ManagedSettingsDigest is the digest the build labels the image with, in
// the form the label carries.
func ManagedSettingsDigest() string {
	return DigestOf(ManagedSettings)
}

// DigestOf renders a sha256 the way the image labels carry it.
func DigestOf(content []byte) string {
	sum := sha256.Sum256(content)
	return "sha256:" + hex.EncodeToString(sum[:])
}
