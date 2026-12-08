package sessioninit

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/darkodemic/smith/internal/vmseed"
)

func TestWriteDockerProxyGivesDockerdAndTheClientTheSessionProxy(t *testing.T) {
	saved := dockerDropInDir
	dockerDropInDir = filepath.Join(t.TempDir(), "docker.service.d")
	t.Cleanup(func() { dockerDropInDir = saved })
	home := t.TempDir()
	var runs []string
	o := VMOptions{Run: func(_ context.Context, name string, args ...string) (string, error) {
		runs = append(runs, name+" "+strings.Join(args, " "))
		return "", nil
	}}
	uid, gid := uint32(os.Getuid()), uint32(os.Getgid())
	session := vmseed.Session{Home: home, UID: uid, GID: gid, Env: map[string]string{
		"HTTPS_PROXY": "http://sandbox:tok@10.0.2.2:3128", "https_proxy": "http://sandbox:tok@10.0.2.2:3128", "NO_PROXY": "localhost,127.0.0.1,::1", "SMITH_SANDBOX_ID": "sb"}}
	if err := writeDockerProxy(context.Background(), o, session); err != nil {
		t.Fatal(err)
	}
	dropIn, err := os.ReadFile(filepath.Join(dockerDropInDir, dockerDropInFile))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(dropIn), "[Service]\nEnvironment=HTTPS_PROXY=http://sandbox:tok@10.0.2.2:3128\n") || strings.Contains(string(dropIn), "SMITH_SANDBOX_ID") {
		t.Fatalf("drop-in:\n%s", dropIn)
	}
	if len(runs) != 1 || runs[0] != "systemctl daemon-reload" {
		t.Fatalf("runs = %v", runs)
	}
	cfg, err := os.ReadFile(filepath.Join(home, ".docker", "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(cfg), `"httpsProxy": "http://sandbox:tok@10.0.2.2:3128"`) || !strings.Contains(string(cfg), `"noProxy": "localhost,127.0.0.1,::1"`) || !strings.Contains(string(cfg), `"httpProxy": ""`) {
		t.Fatalf("client config:\n%s", cfg)
	}
	// The next boot has a new proxy token: the entry is replaced, and what
	// the user added to the file stays (T2 on the reference host, 13 November 2026: a
	// file written only once left containers with a dead token).
	if err := os.WriteFile(filepath.Join(home, ".docker", "config.json"), []byte(`{"auths":{"registry.example":{"auth":"eA=="}},"proxies":{"default":{"httpsProxy":"http://sandbox:tok@10.0.2.2:3128"},"other":{"httpProxy":"http://mine"}}}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	session.Env["HTTPS_PROXY"], session.Env["https_proxy"] = "http://sandbox:tok2@10.0.2.2:3128", "http://sandbox:tok2@10.0.2.2:3128"
	if err := writeDockerProxy(context.Background(), o, session); err != nil {
		t.Fatal(err)
	}
	cfg, _ = os.ReadFile(filepath.Join(home, ".docker", "config.json"))
	for _, want := range []string{`"httpsProxy": "http://sandbox:tok2@10.0.2.2:3128"`, `"registry.example"`, `"httpProxy": "http://mine"`} {
		if !strings.Contains(string(cfg), want) {
			t.Fatalf("client config after the second boot lacks %s:\n%s", want, cfg)
		}
	}
	if strings.Contains(string(cfg), "sandbox:tok@") {
		t.Fatalf("the old token stayed:\n%s", cfg)
	}
	// A file that is not JSON is the user's business and is left alone.
	if err := os.WriteFile(filepath.Join(home, ".docker", "config.json"), []byte("not json\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := writeDockerProxy(context.Background(), o, session); err != nil {
		t.Fatal(err)
	}
	if cfg, _ := os.ReadFile(filepath.Join(home, ".docker", "config.json")); string(cfg) != "not json\n" {
		t.Fatalf("a non-JSON config was replaced: %s", cfg)
	}
	// Without proxy variables nothing is written and nothing runs.
	runs = nil
	dockerDropInDir = filepath.Join(t.TempDir(), "none")
	if err := writeDockerProxy(context.Background(), o, vmseed.Session{Home: t.TempDir(), UID: uid, GID: gid}); err != nil || len(runs) != 0 {
		t.Fatalf("err %v runs %v", err, runs)
	}
	if _, err := os.Stat(dockerDropInDir); !os.IsNotExist(err) {
		t.Fatal("no drop-in directory without a proxy")
	}
}

func TestExportSessionEnvReachesTheProcess(t *testing.T) {
	t.Setenv("HTTPS_PROXY", "")
	exportSessionEnv(vmseed.Session{Env: map[string]string{"HTTPS_PROXY": "http://sandbox:tok@10.0.2.2:3128"}})
	if got := proxyEnviron(os.Environ()); len(got) != 1 || got[0] != "HTTPS_PROXY=http://sandbox:tok@10.0.2.2:3128" {
		t.Fatalf("proxy environ = %v", got)
	}
}

func TestStartDockerdRestartsARunningDaemonSoItTakesTheProxy(t *testing.T) {
	// On the reference host the session unit's Wants=docker.service started dockerd a
	// second before the drop-in existed; `systemctl start` was a no-op
	// and dockerd pulled without the proxy (T2, 13 November 2026).
	for _, tc := range []struct{ state, want string }{{"active\n", "systemctl restart docker.service"}, {"inactive\n", "systemctl start docker.service"}} {
		var runs []string
		o := VMOptions{Run: func(_ context.Context, name string, args ...string) (string, error) {
			runs = append(runs, name+" "+strings.Join(args, " "))
			if args[0] == "is-active" {
				if tc.state == "active\n" {
					return tc.state, nil
				}
				return tc.state, errors.New("exit status 3")
			}
			return "", nil
		}}
		if _, err := startDockerd(context.Background(), o); err != nil {
			t.Fatal(err)
		}
		if len(runs) != 2 || runs[1] != tc.want {
			t.Fatalf("state %q: runs = %v", tc.state, runs)
		}
	}
}

func TestBindContainerdStorePutsTheImageStoreOnTheDockerDisk(t *testing.T) {
	// Docker 29 keeps image content and snapshots in containerd's root,
	// not under /var/lib/docker; on the reference host every image and the build cache
	// were gone after a restart, because that root was on the run's
	// overlay (T2, 13 November 2026).
	savedMount, savedStore := containerdMount, containerdStore
	t.Cleanup(func() { containerdMount, containerdStore = savedMount, savedStore })
	base := t.TempDir()
	containerdMount, containerdStore = filepath.Join(base, "var-lib-containerd"), filepath.Join(base, "docker-disk", "smith-containerd")
	var runs []string
	o := VMOptions{Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), Run: func(_ context.Context, name string, args ...string) (string, error) {
		runs = append(runs, name+" "+strings.Join(args, " "))
		return "", nil
	}}
	if err := bindContainerdStore(context.Background(), o); err != nil {
		t.Fatal(err)
	}
	want := []string{"systemctl stop docker.service containerd.service", "mount --bind " + containerdStore + " " + containerdMount}
	if strings.Join(runs, "\n") != strings.Join(want, "\n") {
		t.Fatalf("runs = %v, want %v", runs, want)
	}
	for _, dir := range []string{containerdStore, containerdMount} {
		if st, err := os.Stat(dir); err != nil || !st.IsDir() {
			t.Fatalf("%s was not created: %v", dir, err)
		}
	}
	// A failed bind is an error the caller logs; dockerd must not be
	// started on a store that would vanish.
	o.Run = func(_ context.Context, name string, args ...string) (string, error) {
		if name == "mount" {
			return "mount: permission denied", errors.New("exit status 32")
		}
		return "", nil
	}
	if err := bindContainerdStore(context.Background(), o); err == nil || !strings.Contains(err.Error(), "permission denied") {
		t.Fatalf("a failed bind must be reported: %v", err)
	}
}

func TestSetHostnameNamesTheGuestAfterTheSandbox(t *testing.T) {
	// A guest kept the name of the image's build boot, smith-vm-build
	// (T2 on the reference host, 13 November 2026).
	saved := hostsFile
	t.Cleanup(func() { hostsFile = saved })
	hostsFile = filepath.Join(t.TempDir(), "hosts")
	if err := os.WriteFile(hostsFile, []byte("127.0.0.1 localhost\n127.0.1.1 smith-vm-build"), 0o644); err != nil {
		t.Fatal(err)
	}
	var runs []string
	o := VMOptions{Run: func(_ context.Context, name string, args ...string) (string, error) {
		runs = append(runs, name+" "+strings.Join(args, " "))
		return "", nil
	}}
	session := vmseed.Session{Name: "agent-workspace-2", SandboxID: "7a1b2c3d-4e5f-4a6b-8c7d-9e0f1a2b3c4d"}
	for range 2 { // a second boot of the same root must not add the line twice
		if err := setHostname(context.Background(), o, session); err != nil {
			t.Fatal(err)
		}
	}
	if len(runs) != 2 || runs[0] != "hostname agent-workspace-2" {
		t.Fatalf("runs = %v", runs)
	}
	hosts, _ := os.ReadFile(hostsFile)
	if string(hosts) != "127.0.0.1 localhost\n127.0.1.1 smith-vm-build\n127.0.1.1 agent-workspace-2\n" {
		t.Fatalf("hosts:\n%s", hosts)
	}
	// A name that is not a DNS label falls back to the container
	// backend's naming; without either nothing is set.
	if got := guestHostname(vmseed.Session{Name: "Not_A_Label", SandboxID: "7a1b2c3d-4e5f-4a6b-8c7d-9e0f1a2b3c4d"}); got != "smith-7a1b2c3d" {
		t.Fatalf("fallback hostname = %q", got)
	}
	if got := guestHostname(vmseed.Session{}); got != "" {
		t.Fatalf("empty session hostname = %q", got)
	}
}
