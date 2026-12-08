// Package version carries build metadata injected through -ldflags.
package version

// Values are overridden at build time with
// -ldflags "-X github.com/darkodemic/smith/internal/version.Version=..." and
// friends; the defaults identify an untagged development build.
var (
	Version = "dev"
	Commit  = "none"
	Date    = "unknown"
)

// String renders the version in a single human-readable line.
func String() string {
	return Version + " (" + Commit + ", " + Date + ")"
}
