package client

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

// serverOnly are the packages a client must never link: the daemon, what
// runs inside a sandbox, the backends and the host setup. The spike of
// ADR-0041 found that one import of internal/daemon pulled the supervisor
// of a sandbox into a desktop application and broke its Windows build.
var serverOnly = []string{
	"/internal/daemon",
	"/internal/sessioninit",
	"/internal/backend",
	"/internal/store",
	"/internal/setup",
	"/internal/doctor",
	"/internal/images",
	"/internal/imagerefresh",
	"/internal/ingress",
	"/internal/network",
	"/internal/mcpgateway",
	"/internal/rotation",
	"/internal/vmimage",
	"/internal/vmseed",
	"/internal/vsock",
	"/internal/cliout",
	"/cmd/",
}

// TestImportsNoServerCode lists everything this package links and fails on
// a server-only package, and on the terminal UI: a flow that prints is not
// a flow of the core.
func TestImportsNoServerCode(t *testing.T) {
	const module = "github.com/darkodemic/smith"
	// The list is taken per operating system: a forbidden import in a file
	// with a _windows or _darwin suffix is invisible to the host's list.
	for _, goos := range []string{"linux", "darwin", "windows"} {
		cmd := exec.Command("go", "list", "-deps", "-f", "{{.ImportPath}}", ".")
		cmd.Env = append(os.Environ(), "GOOS="+goos, "CGO_ENABLED=0")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("go list for %s: %v\n%s", goos, err, out)
		}
		for _, pkg := range strings.Fields(string(out)) {
			if !strings.HasPrefix(pkg, module+"/") {
				continue
			}
			rel := strings.TrimPrefix(pkg, module)
			for _, bad := range serverOnly {
				if rel == bad || strings.HasPrefix(rel, strings.TrimSuffix(bad, "/")+"/") {
					t.Errorf("internal/client links %s on %s, which is not client code", pkg, goos)
				}
			}
		}
	}
}

// TestBuildsForClientPlatforms compiles the package for the operating
// systems a client runs on besides Linux (ADR-0041 D5).
func TestBuildsForClientPlatforms(t *testing.T) {
	if testing.Short() {
		t.Skip("cross-compiles the package")
	}
	for _, target := range []string{"darwin/arm64", "windows/amd64"} {
		goos, goarch, _ := strings.Cut(target, "/")
		cmd := exec.Command("go", "build", "-o", os.DevNull, ".")
		cmd.Env = append(os.Environ(), "GOOS="+goos, "GOARCH="+goarch, "CGO_ENABLED=0")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Errorf("%s: %v\n%s", target, err, out)
		}
	}
}
