package sessioninit

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/darkodemic/smith/internal/vmseed"
	"github.com/darkodemic/smith/internal/vsock"
)

// The VM mode of smith-session-init (ADR-0037 plan P4) is the systemd
// service of the guest: it reads the session document from the seed share,
// mounts the shares the host named, prepares the Docker disk and the sshd
// identity, bridges the guest's vsock port to the session sshd, and then
// runs the same supervisor as the interactive container (sshd, Herdr,
// agent). It runs as guest root; every workload drops to the sandbox user
// as in the container.

// Guest paths of the VM mode.
const (
	// identitySourceMount is where the host's identity share is mounted;
	// the files are copied to IdentityDir as root-owned, so that the
	// sandbox user cannot read the host private key through the share's
	// id translation.
	identitySourceMount = "/run/smith-identity-src"
	identityDir         = "/run/smith-identity"
	dockerDiskByID      = "/dev/disk/by-id/virtio-"
	dockerMount         = "/var/lib/docker"
	dockerLabel         = "smith-docker"
)

// VMOptions parameterize RunVM; tests inject the commands.
type VMOptions struct {
	SeedDir string
	Logger  *slog.Logger
	// Run executes a host program and returns its combined output.
	Run func(ctx context.Context, name string, args ...string) (string, error)
	// Listen opens the vsock bridge listener; nil uses vsock.Listen.
	Listen func(port uint32) (net.Listener, error)
	// Dial connects to the session sshd; nil dials the guest loopback.
	Dial func(ctx context.Context, addr string) (net.Conn, error)
}

func (o VMOptions) run(ctx context.Context, name string, args ...string) (string, error) {
	if o.Run != nil {
		return o.Run(ctx, name, args...)
	}
	out, err := exec.CommandContext(ctx, name, args...).CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

// PrepareVM does everything before the services start and returns the
// supervisor configuration.
func PrepareVM(ctx context.Context, o VMOptions) (*Config, error) {
	if o.SeedDir == "" {
		o.SeedDir = vmseed.GuestMount
	}
	if o.Logger == nil {
		o.Logger = slog.Default()
	}
	session, err := vmseed.Load(o.SeedDir)
	if err != nil {
		return nil, fmt.Errorf("seed: %w", err)
	}
	// 0. The guest's hostname: the sandbox's name, so that a prompt and a
	// log line say which sandbox they are from; the image carries the name
	// of its build boot.
	if err := setHostname(ctx, o, session); err != nil {
		o.Logger.Warn("the guest hostname was not set", "error", err.Error())
	}
	// 1. The shares beyond the fstab ones, in the host's order. The identity
	// share lands on its source path; its files are copied below.
	for _, m := range session.Mounts {
		if err := os.MkdirAll(m.Path, 0o755); err != nil {
			return nil, fmt.Errorf("mount point %s: %w", m.Path, err)
		}
		if mounted(m.Path) {
			continue
		}
		opts := "defaults"
		if m.ReadOnly {
			opts = "ro"
		}
		if out, err := o.run(ctx, "mount", "-t", "virtiofs", "-o", opts, m.Tag, m.Path); err != nil {
			return nil, fmt.Errorf("mount %s at %s: %w: %s", m.Tag, m.Path, err, out)
		}
	}
	// 2. The Docker disk: formatted once, mounted before dockerd starts.
	if session.DockerDisk != "" {
		dev := dockerDiskByID + session.DockerDisk
		if _, err := os.Stat(dev); err == nil {
			if out, err := o.run(ctx, "blkid", "-o", "value", "-s", "TYPE", dev); err != nil || strings.TrimSpace(out) == "" {
				o.Logger.Info("formatting the Docker disk", "device", dev)
				if out, err := o.run(ctx, "mkfs.ext4", "-q", "-L", dockerLabel, dev); err != nil {
					return nil, fmt.Errorf("mkfs %s: %w: %s", dev, err, out)
				}
			}
			if !mounted(dockerMount) {
				if err := os.MkdirAll(dockerMount, 0o710); err != nil {
					return nil, fmt.Errorf("docker mount point: %w", err)
				}
				if out, err := o.run(ctx, "mount", "-o", "noatime", dev, dockerMount); err != nil {
					return nil, fmt.Errorf("mount %s: %w: %s", dev, err, out)
				}
			}
			// The image content and the snapshots of dockerd's containerd
			// image store live under /var/lib/containerd, not under
			// /var/lib/docker; they go onto the Docker disk too, or every
			// image and the build cache would be gone with the run's
			// root overlay at the next start.
			if err := bindContainerdStore(ctx, o); err != nil {
				o.Logger.Error("containerd store on the Docker disk failed", "error", err.Error())
			}
			// dockerd pulls through the sandbox's egress proxy like every
			// other process (ADR-0009, ADR-0037 egress): a runtime drop-in
			// carries the session's proxy variables, and the sandbox
			// user's docker client passes them on to build and run
			// containers through its config (plan slice 5).
			if err := writeDockerProxy(ctx, o, session); err != nil {
				o.Logger.Error("docker proxy configuration failed", "error", err.Error())
			}
			if out, err := startDockerd(ctx, o); err != nil {
				o.Logger.Error("dockerd did not start", "error", err.Error(), "output", out)
			}
		} else {
			o.Logger.Warn("no Docker disk attached; dockerd stays stopped", "device", dev)
		}
	}
	// 3. The sshd identity: root-owned copies of the host's files, plus the
	// control channel's authorized key from the seed (plan P1).
	if err := os.MkdirAll(identityDir, 0o700); err != nil {
		return nil, fmt.Errorf("identity dir: %w", err)
	}
	for _, name := range []string{"ssh_host_ed25519_key", "ssh_host_ed25519_key.pub"} {
		data, err := os.ReadFile(filepath.Join(identitySourceMount, name))
		if err != nil {
			return nil, fmt.Errorf("identity %s: %w", name, err)
		}
		mode := os.FileMode(0o600)
		if strings.HasSuffix(name, ".pub") {
			mode = 0o644
		}
		if err := os.WriteFile(filepath.Join(identityDir, name), data, mode); err != nil { //nolint:gosec // G703: name is one of two constants
			return nil, fmt.Errorf("identity %s: %w", name, err)
		}
	}
	control, err := os.ReadFile(filepath.Join(o.SeedDir, vmseed.ControlAuthorizedKeys))
	if err != nil {
		return nil, fmt.Errorf("control key: %w", err)
	}
	if err := os.WriteFile(filepath.Join(identityDir, vmseed.ControlAuthorizedKeys), control, 0o644); err != nil { //nolint:gosec // G703,G306: constant path, a public key
		return nil, fmt.Errorf("control key: %w", err)
	}
	// 4. The session environment becomes this process's environment, as
	// the container's is: the supervisor hands the proxy variables to ssh
	// logins from its own environment (writeSSHDEnv), and the agent and
	// Herdr get them through the workload environment either way.
	exportSessionEnv(session)
	// 5. The supervisor configuration of an interactive session: sshd on
	// the guest loopback, Herdr, the agent through the terminal provider.
	return vmConfig(session)
}

// exportSessionEnv sets the session document's environment on the process.
func exportSessionEnv(session vmseed.Session) {
	for k, v := range session.Env {
		_ = os.Setenv(k, v)
	}
}

// vmConfig is the supervisor configuration of a session document: the
// interactive profile with the session's account, environment and sshd
// port. vm exec builds the same one for the workload environment.
func vmConfig(session vmseed.Session) (*Config, error) {
	cfg := DefaultConfig(ProfileInteractive, session.Env)
	cfg.User, cfg.UID, cfg.GID, cfg.Home, cfg.Workspace = session.User, session.UID, session.GID, session.Home, session.Workspace
	cfg.SSHD.Port = vmseed.SSHPort
	cfg.Groups = supplementaryGroups(session.User)
	if session.StopGraceSeconds > 0 {
		cfg.StopGraceSeconds = session.StopGraceSeconds
	}
	// After the account: the terminal's socket lives under the home.
	if err := cfg.UseTerminal(session.Terminal); err != nil {
		return nil, err
	}
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	return cfg, nil
}

// supplementaryGroups resolves the user's groups from the guest's account
// database: the recipe puts the sandbox user in the docker group, and the
// workloads need it to reach dockerd's socket. An unknown user has none.
func supplementaryGroups(name string) []uint32 {
	u, err := user.Lookup(name)
	if err != nil {
		return nil
	}
	ids, err := u.GroupIds()
	if err != nil {
		return nil
	}
	var out []uint32
	for _, id := range ids {
		n, err := strconv.ParseUint(id, 10, 32)
		if err != nil || id == u.Gid {
			continue
		}
		out = append(out, uint32(n))
	}
	return out
}

// Where the guest's Docker learns the session proxy from. The drop-in
// directory is a variable so that a test can point it at a scratch path.
var dockerDropInDir = "/run/systemd/system/docker.service.d"

const (
	dockerDropInFile = "10-smith-proxy.conf"
	dockerClientFile = ".docker/config.json"
)

// hostsFile is the guest's hosts file; a variable for tests.
var hostsFile = "/etc/hosts"

var hostnameRE = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

// guestHostname is the sandbox's name when that is a DNS label, which
// sandbox names are, and "smith-" plus the short sandbox id otherwise,
// as the container backend names its containers.
func guestHostname(session vmseed.Session) string {
	if hostnameRE.MatchString(session.Name) {
		return session.Name
	}
	id := strings.ReplaceAll(session.SandboxID, "-", "")
	if len(id) > 8 {
		id = id[:8]
	}
	if id == "" {
		return ""
	}
	return "smith-" + id
}

// setHostname names the running guest and makes the name resolve locally:
// the guest has no resolver (ADR-0037 D4), and programs that look their
// own host name up would wait or fail without the hosts entry. The root
// disk is the run's overlay, so both are set at every boot.
func setHostname(ctx context.Context, o VMOptions, session vmseed.Session) error {
	name := guestHostname(session)
	if name == "" {
		return nil
	}
	if out, err := o.run(ctx, "hostname", name); err != nil {
		return fmt.Errorf("hostname %s: %w: %s", name, err, out)
	}
	data, err := os.ReadFile(hostsFile)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	for _, line := range strings.Split(string(data), "\n") {
		if f := strings.Fields(strings.SplitN(line, "#", 2)[0]); len(f) > 1 && slices.Contains(f[1:], name) {
			return nil
		}
	}
	if len(data) > 0 && !strings.HasSuffix(string(data), "\n") {
		data = append(data, '\n')
	}
	data = append(data, []byte("127.0.1.1 "+name+"\n")...)
	return os.WriteFile(hostsFile, data, 0o644) //nolint:gosec // G306: /etc/hosts is world-readable by contract
}

// containerdMount is the root of the system containerd, which holds the
// content store and the snapshots of dockerd's containerd image store (the
// default of Docker 29: `docker info` reports the storage driver overlayfs
// with driver-type io.containerd.snapshotter.v1). containerdStore is the
// directory of the Docker disk bound over it.
var (
	containerdMount = "/var/lib/containerd"
	containerdStore = dockerMount + "/smith-containerd"
)

// bindContainerdStore binds a directory of the mounted Docker disk over
// containerd's root, once per boot. containerd and dockerd are stopped
// first, because a containerd that already runs keeps its files in the
// directory underneath (the guest image does not start either at boot, an
// older image does); the caller starts dockerd afterwards, which brings
// containerd up with it.
func bindContainerdStore(ctx context.Context, o VMOptions) error {
	if mounted(containerdMount) {
		return nil
	}
	if out, err := o.run(ctx, "systemctl", "stop", "docker.service", "containerd.service"); err != nil {
		o.Logger.Warn("stopping dockerd and containerd before the bind", "error", err.Error(), "output", out)
	}
	for _, dir := range []string{containerdStore, containerdMount} {
		if err := os.MkdirAll(dir, 0o711); err != nil {
			return fmt.Errorf("containerd directory %s: %w", dir, err)
		}
	}
	if out, err := o.run(ctx, "mount", "--bind", containerdStore, containerdMount); err != nil {
		return fmt.Errorf("bind %s over %s: %w: %s", containerdStore, containerdMount, err, out)
	}
	return nil
}

// startDockerd starts docker.service with the drop-in in place. A dockerd
// that is already running (an older guest image's session unit wanted it,
// or a restart of this service) is restarted, because a plain start would
// leave it with the environment it was started with, without the proxy.
func startDockerd(ctx context.Context, o VMOptions) (string, error) {
	verb := "start"
	if out, err := o.run(ctx, "systemctl", "is-active", "docker.service"); err == nil && strings.TrimSpace(out) == "active" {
		verb = "restart"
	}
	return o.run(ctx, "systemctl", verb, "docker.service")
}

// writeDockerProxy gives dockerd the session's proxy variables through a
// runtime systemd drop-in (image pulls, registry access) and, when the
// sandbox user has no Docker client configuration yet, writes one whose
// proxies section hands the same values to every container it builds or
// runs. The drop-in is rewritten at every boot from the seed; the client
// file belongs to the user's persistent home and is written once.
func writeDockerProxy(ctx context.Context, o VMOptions, session vmseed.Session) error {
	proxy := map[string]string{}
	for _, k := range proxyEnvKeys {
		if v, ok := session.Env[k]; ok && v != "" {
			proxy[k] = v
		}
	}
	if len(proxy) == 0 {
		return nil
	}
	if err := os.MkdirAll(dockerDropInDir, 0o755); err != nil {
		return err
	}
	var b strings.Builder
	b.WriteString("# Written by smith-session-init at boot from the session document (ADR-0037).\n[Service]\n")
	for _, k := range proxyEnvKeys {
		if v, ok := proxy[k]; ok {
			b.WriteString("Environment=" + k + "=" + v + "\n")
		}
	}
	if err := os.WriteFile(filepath.Join(dockerDropInDir, dockerDropInFile), []byte(b.String()), 0o600); err != nil {
		return err
	}
	if out, err := o.run(ctx, "systemctl", "daemon-reload"); err != nil {
		return fmt.Errorf("daemon-reload: %w: %s", err, out)
	}
	return writeDockerClientProxy(o, session, proxy)
}

// writeDockerClientProxy sets proxies.default in the sandbox user's docker
// client configuration, which is what gives build and run containers the
// proxy. It runs at every boot and replaces only that one entry: the home
// share outlives the run, the proxy token does not, so a file written once
// would hand containers a token the proxy no longer knows after the first
// restart (T2 on the reference host, 13 November 2026). Everything else in the file is
// the user's and stays; a file that is not a regular file or not JSON is
// left alone.
func writeDockerClientProxy(o VMOptions, session vmseed.Session, proxy map[string]string) error {
	warn := func(msg string, args ...any) {
		if o.Logger != nil {
			o.Logger.Warn(msg, args...)
		}
	}
	cfgPath := filepath.Join(session.Home, dockerClientFile)
	doc := map[string]any{}
	if st, err := os.Lstat(cfgPath); err == nil {
		if !st.Mode().IsRegular() {
			warn("the docker client configuration is not a regular file; left as it is", "path", cfgPath)
			return nil
		}
		raw, err := os.ReadFile(cfgPath)
		if err != nil {
			return err
		}
		if err := json.Unmarshal(raw, &doc); err != nil {
			warn("the docker client configuration is not a JSON object; left as it is", "path", cfgPath, "error", err.Error())
			return nil
		}
	}
	pick := func(upper, lower string) string {
		if v := proxy[upper]; v != "" {
			return v
		}
		return proxy[lower]
	}
	proxies, _ := doc["proxies"].(map[string]any)
	if proxies == nil {
		proxies = map[string]any{}
	}
	proxies["default"] = map[string]string{
		"httpProxy": pick("HTTP_PROXY", "http_proxy"), "httpsProxy": pick("HTTPS_PROXY", "https_proxy"), "noProxy": pick("NO_PROXY", "no_proxy")}
	doc["proxies"] = proxies
	data, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return err
	}
	dir := filepath.Dir(cfgPath)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if err := os.Chown(dir, int(session.UID), int(session.GID)); err != nil {
		return err
	}
	// A temporary file renamed into place: the rename replaces whatever
	// sits at the path itself and never writes through it.
	tmp := cfgPath + ".smith-tmp"
	if err := os.WriteFile(tmp, append(data, '\n'), 0o600); err != nil {
		return err
	}
	if err := os.Chown(tmp, int(session.UID), int(session.GID)); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, cfgPath); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// mounted reports whether path is a mount point.
func mounted(path string) bool {
	data, err := os.ReadFile("/proc/self/mounts")
	if err != nil {
		return false
	}
	for _, line := range strings.Split(string(data), "\n") {
		f := strings.Fields(line)
		if len(f) >= 2 && f[1] == path {
			return true
		}
	}
	return false
}

// ServeBridge accepts vsock connections on the session port and forwards
// each to the session sshd on the guest loopback until ctx ends. The
// host's relay (dev logins) and smithd's control channel (root logins)
// both arrive here.
func ServeBridge(ctx context.Context, o VMOptions) error {
	listen := o.Listen
	if listen == nil {
		listen = vsock.Listen
	}
	dial := o.Dial
	if dial == nil {
		d := net.Dialer{Timeout: 5 * time.Second}
		dial = func(ctx context.Context, addr string) (net.Conn, error) { return d.DialContext(ctx, "tcp", addr) }
	}
	ln, err := listen(vmseed.VsockPort)
	if err != nil {
		return err
	}
	go func() {
		<-ctx.Done()
		_ = ln.Close()
	}()
	target := net.JoinHostPort("127.0.0.1", strconv.Itoa(vmseed.SSHPort))
	for {
		conn, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			if errors.Is(err, net.ErrClosed) {
				return nil
			}
			return err
		}
		go bridge(ctx, conn, target, dial)
	}
}

func bridge(ctx context.Context, conn net.Conn, target string, dial func(context.Context, string) (net.Conn, error)) {
	defer func() { _ = conn.Close() }()
	// The session sshd may still be starting right after boot.
	var up net.Conn
	var err error
	for i := 0; i < 50; i++ {
		up, err = dial(ctx, target)
		if err == nil {
			break
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(200 * time.Millisecond):
		}
	}
	if err != nil {
		return
	}
	defer func() { _ = up.Close() }()
	done := make(chan struct{}, 2)
	go func() {
		_, _ = io.Copy(up, conn)
		closeWrite(up)
		done <- struct{}{}
	}()
	go func() {
		_, _ = io.Copy(conn, up)
		closeWrite(conn)
		done <- struct{}{}
	}()
	<-done
	<-done
}

func closeWrite(c net.Conn) {
	if cw, ok := c.(interface{ CloseWrite() error }); ok {
		_ = cw.CloseWrite()
	}
}
