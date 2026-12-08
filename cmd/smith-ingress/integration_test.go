//go:build integration

package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/darkodemic/smith/internal/backend"
	"github.com/darkodemic/smith/internal/backend/docker"
	"github.com/darkodemic/smith/internal/backend/docker/engine"
	"github.com/darkodemic/smith/internal/imagelock"
	"github.com/darkodemic/smith/internal/images"
)

const (
	headlessTag = "smith-runtime-headless:p1test"
	echoTag     = "smith-ingress-test:dev"
	testSandbox = "33333333-3333-4333-8333-333333333333"
	// testInstance labels the test's container as this package's, apart from
	// the instances of the other packages that run on the shared development
	// daemon at the same time and sweep their own containers (T-0016).
	testInstance = "smith-ingress-test"
)

// lockedBuffer collects the relay's log from its goroutine while the test
// reads it on a failure path.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func repoRoot(t *testing.T) string {
	t.Helper()
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	return filepath.Clean(filepath.Join(wd, "..", ".."))
}

func buildHelpers(t *testing.T, root string) map[string]string {
	t.Helper()
	dir := t.TempDir()
	out := map[string]string{}
	for _, name := range []string{"smith-session-init", "smith-connect", "smith-fake-agent"} {
		path := filepath.Join(dir, name)
		cmd := exec.Command("go", "build", "-trimpath", "-o", path, "./cmd/"+name)
		cmd.Dir = root
		cmd.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS=linux", "GOARCH=amd64")
		if outp, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("build %s: %v\n%s", name, err, outp)
		}
		out[name] = path
	}
	return out
}

// ensureEchoImage builds the headless image (with smith-connect) if needed
// and derives an image that adds netcat for a loopback service.
func ensureEchoImage(ctx context.Context, t *testing.T, be *docker.Backend, root string) {
	t.Helper()
	if _, err := be.ResolveImage(ctx, headlessTag); err != nil {
		lock, err := imagelock.Load(filepath.Join(root, "images", "versions.lock.yaml"))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := images.Build(ctx, be, lock, images.Spec{Recipe: images.RecipeHeadless, Dir: filepath.Join(root, "images", "headless"), Tag: headlessTag, Binaries: buildHelpers(t, root), AllowUnpinnedHelpers: true}); err != nil {
			t.Fatalf("build headless: %v", err)
		}
	}
	dockerfile := "FROM " + headlessTag + "\nUSER root\nRUN apt-get update && apt-get install -y --no-install-recommends netcat-openbsd && rm -rf /var/lib/apt/lists/*\nUSER dev\n"
	tarBytes, err := engine.TarFiles(map[string][]byte{"Dockerfile": []byte(dockerfile)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := be.BuildImage(ctx, bytes.NewReader(tarBytes), echoTag, nil, nil); err != nil {
		t.Fatalf("build echo image: %v", err)
	}
}

func TestIntegrationRelayServesContainerLoopback(t *testing.T) {
	ep := os.Getenv("SMITH_TEST_DOCKER_HOST")
	if ep == "" {
		t.Skip("SMITH_TEST_DOCKER_HOST not set")
	}
	root := repoRoot(t)
	be, err := docker.New(docker.Options{Endpoint: ep, ExpectedDaemonUID: os.Getuid(), StateDir: t.TempDir(), InstanceID: testInstance})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()
	if _, err := be.Probe(ctx); err != nil {
		t.Fatal(err)
	}
	ensureEchoImage(ctx, t, be, root)
	// A loopback service that hands its hostname to every connection.
	spec := backend.SandboxSpec{
		SandboxID: testSandbox, RunID: "run-ingress-test", Name: "ingress-test", Image: echoTag,
		Profile: backend.ProfileHeadless, Network: backend.NetworkNoEgress, User: "dev", Workspace: "/workspace", Home: "/home/dev",
		Limits:     backend.ResourceLimits{MemoryMax: 256 << 20, PidsMax: 64},
		Entrypoint: []string{"/usr/bin/tini", "--"},
		Args:       []string{"sh", "-c", "while true; do cat /etc/hostname | nc -l -p 2222 -q 1; done"},
	}
	ref, err := be.Provision(ctx, spec)
	if err != nil {
		t.Fatalf("provision: %v", err)
	}
	t.Cleanup(func() {
		cctx, ccancel := context.WithTimeout(context.Background(), time.Minute)
		defer ccancel()
		_ = be.Stop(cctx, ref, backend.StopMode{GracePeriod: 2 * time.Second, Force: true})
		_ = be.DestroyRuntime(cctx, ref)
	})
	if err := be.Start(ctx, ref); err != nil {
		t.Fatalf("start: %v", err)
	}
	hostname := ""
	for i := 0; i < 20 && hostname == ""; i++ {
		res, err := be.Executor(ref).Exec(ctx, backend.Command{Argv: []string{"/bin/cat", "/etc/hostname"}, User: "dev", Timeout: 10 * time.Second})
		if err == nil && res.ExitCode == 0 {
			hostname = strings.TrimSpace(string(res.Stdout))
		}
		time.Sleep(200 * time.Millisecond)
	}
	if hostname == "" {
		t.Fatal("container never answered exec")
	}

	readyFile := filepath.Join(t.TempDir(), "ready.json")
	auditFile := filepath.Join(t.TempDir(), "audit.log")
	signals := make(chan os.Signal, 2)
	stderr := &lockedBuffer{}
	done := make(chan int, 1)
	go func() {
		done <- run([]string{"--sandbox", testSandbox, "--run-id", spec.RunID, "--listen", "127.0.0.1:0",
			"--docker-endpoint", ep, "--expected-uid", strconv.Itoa(os.Getuid()), "--container", ref.ID,
			"--ready-file", readyFile, "--audit-log", auditFile, "--max-conns", "4"}, stderr, signals)
	}()
	var ready readyRecord
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		if data, err := os.ReadFile(readyFile); err == nil && json.Unmarshal(data, &ready) == nil && ready.Listen != "" {
			break
		}
		select {
		case code := <-done:
			t.Fatalf("relay exited early with %d: %s", code, stderr.String())
		default:
		}
		time.Sleep(50 * time.Millisecond)
	}
	if ready.Listen == "" || ready.PID != os.Getpid() {
		t.Fatalf("ready record = %+v (stderr %s)", ready, stderr.String())
	}

	readHostname := func() string {
		conn, err := net.DialTimeout("tcp", ready.Listen, 5*time.Second)
		if err != nil {
			t.Fatalf("dial relay: %v", err)
		}
		defer func() { _ = conn.Close() }()
		_ = conn.SetReadDeadline(time.Now().Add(20 * time.Second))
		line, err := bufio.NewReader(conn).ReadString('\n')
		if err != nil {
			t.Fatalf("read through relay: %v (stderr %s)", err, stderr.String())
		}
		return strings.TrimSpace(line)
	}
	if got := readHostname(); got != hostname {
		t.Fatalf("relay returned %q, want container hostname %q", got, hostname)
	}
	time.Sleep(1200 * time.Millisecond) // let the loopback service cycle
	if got := readHostname(); got != hostname {
		t.Fatalf("second connection returned %q", got)
	}

	// A hanging client is dropped by lockdown (SIGHUP).
	hang, err := net.DialTimeout("tcp", ready.Listen, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond)
	signals <- syscall.SIGHUP
	_ = hang.SetReadDeadline(time.Now().Add(10 * time.Second))
	buf := make([]byte, 64)
	for {
		if _, err := hang.Read(buf); err != nil {
			break
		}
	}
	_ = hang.Close()
	// Still serving after lockdown.
	time.Sleep(1200 * time.Millisecond)
	if got := readHostname(); got != hostname {
		t.Fatalf("after lockdown returned %q", got)
	}

	signals <- syscall.SIGTERM
	select {
	case code := <-done:
		if code != 0 {
			t.Fatalf("relay exit %d: %s", code, stderr.String())
		}
	case <-time.After(30 * time.Second):
		t.Fatal("relay did not stop on SIGTERM")
	}
	if _, err := os.Stat(readyFile); err == nil {
		t.Fatal("ready file must be removed on exit")
	}
	audit, _ := os.ReadFile(auditFile)
	if !strings.Contains(string(audit), `"sandbox":"`+testSandbox+`"`) || !strings.Contains(string(audit), `"bytes_out"`) {
		t.Fatalf("audit log = %s", audit)
	}
}
