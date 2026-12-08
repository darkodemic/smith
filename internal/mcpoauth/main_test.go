package mcpoauth_test

import (
	"os"
	"testing"

	"github.com/darkodemic/smith/internal/mcpoauth"
)

// TestMain lets the fake servers of these tests speak plain http on
// loopback, which production refuses.
func TestMain(m *testing.M) {
	mcpoauth.ForTestsAllowLoopbackHTTP = true
	os.Exit(m.Run())
}
