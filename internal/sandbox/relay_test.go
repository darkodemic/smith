package sandbox

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"
	"time"
)

// fakeIngressScript stands in for smith-ingress: it writes the ready file and
// then sleeps until signalled, like the real relay does.
const fakeIngressScript = `#!/bin/sh
ready=""
while [ $# -gt 0 ]; do
  case "$1" in --ready-file) ready="$2"; shift 2;; *) shift;; esac
done
echo ok > "$ready"
trap 'exit 0' TERM HUP
while :; do sleep 1; done
`

func TestProcessRelayLauncherChecksIdentityAndReaps(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "smith-ingress")
	if err := os.WriteFile(bin, []byte(fakeIngressScript), 0o755); err != nil {
		t.Fatal(err)
	}
	l := ProcessRelayLauncher{Binary: bin, Endpoint: "unix:///nonexistent.sock", ExpectedUID: 1000}
	spec := RelaySpec{SandboxID: sessA, RunID: "r1", ContainerID: "ctr", Port: 22999, LogPath: filepath.Join(dir, "relay.log"), ReadyFile: filepath.Join(dir, "relay.ready")}
	pid, err := l.Start(context.Background(), spec)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if !l.Alive(pid, sessA) {
		t.Fatal("relay must be alive for its own sandbox")
	}
	if l.Alive(pid, sessB) {
		t.Fatal("a PID must not be accepted for another sandbox")
	}
	// An unrelated process with a recycled PID is never mistaken for a relay.
	other := exec.Command("sleep", "30")
	if err := other.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = other.Process.Kill(); _, _ = other.Process.Wait() })
	if l.Alive(other.Process.Pid, sessA) {
		t.Fatal("foreign process accepted as relay")
	}
	if err := l.Disconnect(pid, sessA); err != nil {
		t.Fatalf("Disconnect: %v", err)
	}
	if err := l.Stop(pid, sessA, 5*time.Second); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	// The child is reaped by the launcher, so no zombie keeps the PID alive.
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if err := syscall.Kill(pid, 0); err != nil {
			break
		}
		if data, _ := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat"); len(data) == 0 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if l.Alive(pid, sessA) {
		t.Fatal("stopped relay still reported alive")
	}
	if syscall.Kill(pid, 0) == nil {
		t.Fatal("relay left behind as a zombie or still running")
	}
}

func TestProcessRelayLauncherReportsEarlyExit(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "smith-ingress")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\necho bind failed >&2\nexit 3\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	l := ProcessRelayLauncher{Binary: bin, Endpoint: "unix:///x.sock"}
	start := time.Now()
	_, err := l.Start(context.Background(), RelaySpec{SandboxID: sessA, ContainerID: "c", Port: 22998, LogPath: filepath.Join(dir, "log"), ReadyFile: filepath.Join(dir, "ready")})
	if err == nil || time.Since(start) > 5*time.Second {
		t.Fatalf("early exit must be reported quickly, got %v after %s", err, time.Since(start))
	}
	log, _ := os.ReadFile(filepath.Join(dir, "log"))
	if string(log) != "bind failed\n" {
		t.Fatalf("relay log = %q", log)
	}
}

// TestRelayIsRecognisedAfterItsBinaryPathChanges covers the case where the
// relay was started by an earlier daemon generation from a different path.
// DefaultRelayBinary prefers a smith-ingress next to the running smithd and
// otherwise takes the packaged location, so a state directory carried over
// from a build tree, or a moved libexec, makes the two disagree. Refusing to
// recognise the process would leave it bound to the sandbox port forever
// while the daemon started a second relay on another port.
func TestRelayIsRecognisedAfterItsBinaryPathChanges(t *testing.T) {
	oldDir, newDir := t.TempDir(), t.TempDir()
	started := filepath.Join(oldDir, "smith-ingress")
	if err := os.WriteFile(started, []byte(fakeIngressScript), 0o755); err != nil {
		t.Fatal(err)
	}
	l := ProcessRelayLauncher{Binary: started, Endpoint: "unix:///nonexistent.sock", ExpectedUID: 1000}
	spec := RelaySpec{SandboxID: sessA, RunID: "r1", ContainerID: "ctr", Port: 22998,
		LogPath: filepath.Join(oldDir, "relay.log"), ReadyFile: filepath.Join(oldDir, "relay.ready")}
	pid, err := l.Start(context.Background(), spec)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(func() { _ = l.Stop(pid, sessA, 5*time.Second) })

	// The next daemon generation looks for the relay at the packaged path.
	next := ProcessRelayLauncher{Binary: filepath.Join(newDir, "smith-ingress"), Endpoint: l.Endpoint, ExpectedUID: 1000}
	if !next.Alive(pid, sessA) {
		t.Fatal("a relay of an earlier generation must still be recognised")
	}
	if next.Alive(pid, sessB) {
		t.Fatal("the sandbox ID must still decide which relay a PID is")
	}
	// The program name still has to match, so an unrelated process of the
	// runtime account is never taken for a relay.
	renamed := ProcessRelayLauncher{Binary: filepath.Join(newDir, "something-else"), Endpoint: l.Endpoint, ExpectedUID: 1000}
	if renamed.Alive(pid, sessA) {
		t.Fatal("a different program name must not match")
	}
}

// TestRelayStartedBeforeTheRenameIsStillOurs: a relay that was serving a live
// attach when the binaries were replaced carries "--session" in its argv
// (ADR-0015). A daemon that failed to recognise it would restart the relay
// and drop the connection ADR-0001 exists to keep.
func TestRelayStartedBeforeTheRenameIsStillOurs(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "smith-ingress")
	if err := os.WriteFile(bin, []byte(fakeIngressScript), 0o755); err != nil {
		t.Fatal(err)
	}
	ready := filepath.Join(dir, "relay.ready")
	cmd := exec.Command(bin, "--session", sessA, "--ready-file", ready)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _, _ = cmd.Process.Wait() })
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(ready); err == nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	l := ProcessRelayLauncher{Binary: bin, Endpoint: "unix:///nonexistent.sock", ExpectedUID: 1000}
	if !l.Alive(cmd.Process.Pid, sessA) {
		t.Fatal("a relay started with the pre-rename flag must still be recognised")
	}
	if l.Alive(cmd.Process.Pid, sessB) {
		t.Fatal("the sandbox ID still decides which relay a PID is")
	}
}
