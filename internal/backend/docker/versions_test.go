package docker

import (
	"testing"

	"github.com/darkodemic/smith/internal/backend/docker/engine"
)

// The tested API version is what the recorded test run negotiated, and
// negotiation never exceeds the client's maximum, so the two constants name
// the same version. Whoever raises one must raise the other after a test run
// on the newer daemon, and note the change in CHANGELOG.md.
func TestTestedAPIVersionIsTheClientMaximum(t *testing.T) {
	if TestedAPIVersion != engine.MaxSupportedAPIVersion {
		t.Fatalf("TestedAPIVersion %s != engine.MaxSupportedAPIVersion %s", TestedAPIVersion, engine.MaxSupportedAPIVersion)
	}
	if MinAPIVersion != engine.MinRequiredAPIVersion || MinAPIVersion >= TestedAPIVersion {
		t.Fatalf("MinAPIVersion %s must be the client minimum and below the tested %s", MinAPIVersion, TestedAPIVersion)
	}
	if TestedEngineVersion == "" {
		t.Fatal("TestedEngineVersion must name the engine the recorded test runs used")
	}
}
