package sandbox

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/darkodemic/smith/internal/access"
	"github.com/darkodemic/smith/internal/backend"
	"github.com/darkodemic/smith/internal/config"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/store"
)

// Container paths of the read-only control-plane mounts (handover 15.1,
// 15.2, 16.2).
const (
	IdentityMountPath = "/run/smith-identity"
	AccessMountPath   = "/run/smith-access"
)

// AccessOptions configure the AccessManager.
type AccessOptions struct {
	Store    *store.Store
	StateDir string
	HostUUID string
	Config   *config.Config
	Launcher RelayLauncher
	// Handshake verifies that the sandbox sshd answers through the relay
	// with the pinned host key. Nil uses the real SSH handshake; tests inject
	// a stub.
	Handshake func(ctx context.Context, port int, hostKey ssh.PublicKey) error
	Now       func() time.Time
	// VsockCID returns the guest CID of a VM runtime (ADR-0037 D4); nil
	// means no VM backend. The relay of such a runtime dials vsock.
	VsockCID func(ctx context.Context, ref backend.RuntimeRef) (uint32, error)
}

// AccessManager owns SSH access material and the ingress relays: sandbox host
// identities, device keys and grants, the gateway manifest, per-sandbox
// authorized_keys, port leases and relay processes.
type AccessManager struct {
	store     *store.Store
	stateDir  string
	hostUUID  string
	cfg       *config.Config
	launcher  RelayLauncher
	handshake func(ctx context.Context, port int, hostKey ssh.PublicKey) error
	now       func() time.Time
	vsockCID  func(ctx context.Context, ref backend.RuntimeRef) (uint32, error)
	pub       sync.Mutex
	relays    sync.Map // sandboxID -> pid
}

// NewAccessManager validates options and prepares the state directories.
func NewAccessManager(o AccessOptions) (*AccessManager, error) {
	if o.Store == nil || o.Config == nil || o.Launcher == nil {
		return nil, ops.New(ops.CategoryInvalidInput, "access manager needs a store, a configuration and a relay launcher")
	}
	if !access.ValidUUID(o.HostUUID) {
		return nil, ops.New(ops.CategoryInvalidInput, "host uuid must be a UUID")
	}
	if !filepath.IsAbs(o.StateDir) {
		return nil, ops.New(ops.CategoryInvalidInput, "state dir must be absolute")
	}
	for _, d := range []string{filepath.Join(o.StateDir, "access"), filepath.Join(o.StateDir, "sandboxes")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return nil, ops.Wrap(ops.CategoryBackend, err, "cannot create "+d)
		}
	}
	m := &AccessManager{store: o.Store, stateDir: o.StateDir, hostUUID: o.HostUUID, cfg: o.Config, launcher: o.Launcher, handshake: o.Handshake, now: o.Now, vsockCID: o.VsockCID}
	if m.handshake == nil {
		m.handshake = sshHandshake
	}
	if m.now == nil {
		m.now = time.Now
	}
	return m, nil
}

func (m *AccessManager) sandboxDir(sandboxID string) string {
	return filepath.Join(m.stateDir, "sandboxes", sandboxID)
}

func (m *AccessManager) identityDir(sandboxID string) string {
	return filepath.Join(m.sandboxDir(sandboxID), "identity")
}

func (m *AccessManager) accessDir(sandboxID string) string {
	return filepath.Join(m.sandboxDir(sandboxID), "access")
}

// ManifestPath is where the gateway helper reads grants.
func (m *AccessManager) ManifestPath() string {
	return filepath.Join(m.stateDir, "access", "manifest.json")
}

// EnsureIdentity creates the sandbox host key on first call and records its
// fingerprint in the access binding.
func (m *AccessManager) EnsureIdentity(ctx context.Context, sandboxID string) (*access.HostIdentity, error) {
	dir := m.identityDir(sandboxID)
	id, err := access.LoadHostIdentity(dir, sandboxID)
	if ops.CategoryOf(err) == ops.CategoryNotFound {
		id, err = access.GenerateHostIdentity(dir, sandboxID)
	}
	if err != nil {
		return nil, err
	}
	// The identity directory is bind-mounted into the runtime; the container
	// root (this account) must traverse it while the private key stays 0600.
	if err := os.Chmod(dir, 0o755); err != nil {
		return nil, ops.Wrap(ops.CategoryBackend, err, "cannot set identity directory mode")
	}
	if err := os.MkdirAll(m.accessDir(sandboxID), 0o755); err != nil {
		return nil, ops.Wrap(ops.CategoryBackend, err, "cannot create access directory")
	}
	binding, err := m.store.GetAccessBinding(ctx, sandboxID)
	if ops.CategoryOf(err) == ops.CategoryNotFound {
		binding = &store.AccessBinding{SandboxID: sandboxID, State: string(AccessNone)}
	} else if err != nil {
		return nil, err
	}
	binding.HostKeyFingerprint = id.Fingerprint
	binding.UpdatedAt = m.now()
	if err := m.store.UpsertAccessBinding(ctx, binding); err != nil {
		return nil, err
	}
	return id, nil
}

// Mounts returns the read-only control-plane mounts for an interactive
// runtime.
func (m *AccessManager) Mounts(sandboxID string) []backend.MountSpec {
	return []backend.MountSpec{
		{HostPath: m.identityDir(sandboxID), ContainerPath: IdentityMountPath},
		{HostPath: m.accessDir(sandboxID), ContainerPath: AccessMountPath},
	}
}

// Enable is called once the interactive runtime is running: it leases a port,
// publishes the sandbox's authorized_keys and the gateway manifest, starts
// the relay and verifies the pinned host key through it.
func (m *AccessManager) Enable(ctx context.Context, sess *store.Sandbox, ref backend.RuntimeRef) (*store.AccessBinding, error) {
	id, err := access.LoadHostIdentity(m.identityDir(sess.ID), sess.ID)
	if err != nil {
		return nil, err
	}
	binding, err := m.store.GetAccessBinding(ctx, sess.ID)
	if err != nil {
		return nil, err
	}
	pool := [2]int{m.cfg.Access.HostPortPool[0], m.cfg.Access.HostPortPool[1]}
	port, err := access.AllocatePort(ctx, store.PortLeaseStore{S: m.store, Now: m.now}, pool, sess.ID, binding.EndpointPort, nil)
	if err != nil {
		return nil, err
	}
	binding.EndpointPort = port
	if err := accessTransition(binding, EvProvision); err != nil {
		return nil, err
	}
	binding.UpdatedAt = m.now()
	if err := m.store.UpsertAccessBinding(ctx, binding); err != nil {
		return nil, err
	}
	if _, err := m.Publish(ctx); err != nil {
		return nil, err
	}
	var cid uint32
	if ref.Backend == backend.BackendQEMU {
		if m.vsockCID == nil {
			return nil, ops.New(ops.CategoryUnsupported, "this daemon has no VM backend to look up the guest's vsock address")
		}
		if cid, err = m.vsockCID(ctx, ref); err != nil {
			return nil, err
		}
	}
	pid, err := m.launcher.Start(ctx, RelaySpec{
		SandboxID:   sess.ID,
		RunID:       ref.RunID,
		ContainerID: ref.ID,
		VsockCID:    cid,
		Port:        port,
		User:        m.sandboxUser(sess),
		LogPath:     filepath.Join(m.sandboxDir(sess.ID), "relay.log"),
		ReadyFile:   filepath.Join(m.sandboxDir(sess.ID), "relay.ready"),
	})
	if err != nil {
		_ = accessTransition(binding, EvDisable)
		_ = m.store.UpsertAccessBinding(ctx, binding)
		return nil, err
	}
	m.relays.Store(sess.ID, pid)
	// From here on every failure must take the relay down again: a listener
	// left behind would keep the leased port bound against a runtime the
	// caller is about to stop, with nothing left that knows its PID.
	abort := func(err error) (*store.AccessBinding, error) {
		_ = m.launcher.Stop(pid, sess.ID, 5*time.Second)
		m.relays.Delete(sess.ID)
		_ = os.Remove(m.relayPIDPath(sess.ID))
		_ = accessTransition(binding, EvDisable)
		binding.UpdatedAt = m.now()
		_ = m.store.UpsertAccessBinding(ctx, binding)
		return nil, err
	}
	if err := m.writeRelayPID(sess.ID, pid); err != nil {
		return abort(err)
	}
	if err := m.waitForSSH(ctx, port, id.PublicKey); err != nil {
		return abort(err)
	}
	if err := accessTransition(binding, EvReady); err != nil {
		return abort(err)
	}
	binding.UpdatedAt = m.now()
	if err := m.store.UpsertAccessBinding(ctx, binding); err != nil {
		return abort(err)
	}
	if _, err := m.Publish(ctx); err != nil {
		return abort(err)
	}
	return binding, nil
}

// sandboxUser returns the account the sandbox runs as, from the stored
// policy with the configured default as fallback.
func (m *AccessManager) sandboxUser(sess *store.Sandbox) string {
	var pol struct {
		User string `json:"user"`
	}
	if json.Unmarshal(sess.Policy, &pol) == nil && pol.User != "" {
		return pol.User
	}
	return m.cfg.SandboxDefaults.User
}

func (m *AccessManager) relayPIDPath(sandboxID string) string {
	return filepath.Join(m.sandboxDir(sandboxID), "relay.pid")
}

func (m *AccessManager) writeRelayPID(sandboxID string, pid int) error {
	return access.WriteFileAtomic(m.relayPIDPath(sandboxID), []byte(strconv.Itoa(pid)+"\n"), 0o600)
}

func (m *AccessManager) relayPID(sandboxID string) int {
	if v, ok := m.relays.Load(sandboxID); ok {
		return v.(int)
	}
	data, err := os.ReadFile(m.relayPIDPath(sandboxID))
	if err != nil {
		return 0
	}
	pid, _ := strconv.Atoi(strings.TrimSpace(string(data)))
	return pid
}

// RelayAlive reports whether the sandbox's relay process is running. The
// PID file alone is never trusted: the launcher checks the process identity.
func (m *AccessManager) RelayAlive(sandboxID string) bool {
	pid := m.relayPID(sandboxID)
	return pid > 0 && m.launcher.Alive(pid, sandboxID)
}

// waitForSSH retries the handshake until sshd answers with the pinned key.
func (m *AccessManager) waitForSSH(ctx context.Context, port int, hostKey ssh.PublicKey) error {
	deadline := m.now().Add(60 * time.Second)
	var last error
	for m.now().Before(deadline) {
		err := m.handshake(ctx, port, hostKey)
		if err == nil {
			return nil
		}
		if ops.CategoryOf(err) == ops.CategoryPolicy {
			return err
		}
		last = err
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
	return ops.Wrap(ops.CategoryTimeout, last, fmt.Sprintf("sandbox sshd did not answer through the relay at 127.0.0.1:%d", port)).
		WithRemediation("check `smith logs NAME` for the sandbox's sshd: if it shows no connection at all, the daemon's own loopback traffic to the relay is being dropped (the smith_egress table must admit the relay port pool, ADR-0002); otherwise check sandbox-init and the relay log")
}

// sshHandshake connects through the relay and checks the host key. No client
// key is offered, so authentication is expected to fail; what matters is
// whether the server proved the pinned identity during key exchange. The
// outcome is decided by our own host key callback, not by parsing error
// text: a mismatch is a policy error that must never be retried away.
func sshHandshake(ctx context.Context, port int, hostKey ssh.PublicKey) error {
	d := net.Dialer{Timeout: 3 * time.Second}
	conn, err := d.DialContext(ctx, "tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	verified, mismatch := false, false
	want := hostKey.Marshal()
	cfg := &ssh.ClientConfig{User: "dev", Timeout: 5 * time.Second,
		HostKeyCallback: func(_ string, _ net.Addr, key ssh.PublicKey) error {
			if !bytes.Equal(key.Marshal(), want) {
				mismatch = true
				return errors.New("host key mismatch")
			}
			verified = true
			return nil
		}}
	c, chans, reqs, err := ssh.NewClientConn(conn, "127.0.0.1", cfg)
	if err == nil {
		// Only possible if the server accepted "none" authentication, which
		// the sandbox sshd_config forbids; treat it as a verified identity
		// but do not keep the connection.
		go ssh.DiscardRequests(reqs)
		go func() {
			for range chans {
				_ = 0
			}
		}()
		_ = c.Close()
		return nil
	}
	switch {
	case mismatch:
		return ops.New(ops.CategoryPolicy, "sandbox sshd presented a host key that does not match the sandbox identity").
			WithRemediation("the runtime was stopped; the image or the identity mount is wrong, do not proceed until the cause is understood")
	case verified:
		// Key exchange completed with the pinned key; the failure is the
		// expected authentication refusal.
		return nil
	default:
		return err
	}
}

// Disable revokes the sandbox's grants, stops the relay and marks access
// disabled. The port lease is kept so a restart can reuse it.
func (m *AccessManager) Disable(ctx context.Context, sandboxID string) error {
	binding, err := m.store.GetAccessBinding(ctx, sandboxID)
	if ops.CategoryOf(err) == ops.CategoryNotFound {
		return nil
	}
	if err != nil {
		return err
	}
	if err := accessTransition(binding, EvDisable); err != nil {
		return err
	}
	binding.UpdatedAt = m.now()
	if err := m.store.UpsertAccessBinding(ctx, binding); err != nil {
		return err
	}
	// Grants are withdrawn first (handover 14.3), but the relay goes down
	// whether or not the publish succeeded: a listener nobody can reach any
	// more must never outlive this call. The publish error is still
	// reported so the caller records an unclean stop.
	_, pubErr := m.Publish(ctx)
	if pid := m.relayPID(sandboxID); pid > 0 {
		_ = m.launcher.Stop(pid, sandboxID, 10*time.Second)
		m.relays.Delete(sandboxID)
		_ = os.Remove(m.relayPIDPath(sandboxID))
		_ = os.Remove(filepath.Join(m.sandboxDir(sandboxID), "relay.ready"))
	}
	return pubErr
}

// Purge removes the identity, access files and lease of a sandbox after its
// runtime is gone. It is only called from the explicit purge path.
func (m *AccessManager) Purge(ctx context.Context, sandboxID string) error {
	if err := m.Disable(ctx, sandboxID); err != nil {
		return err
	}
	if binding, err := m.store.GetAccessBinding(ctx, sandboxID); err == nil && binding.EndpointPort > 0 {
		_ = m.store.ReleasePort(ctx, binding.EndpointPort, sandboxID)
	}
	if err := os.RemoveAll(m.sandboxDir(sandboxID)); err != nil {
		return ops.Wrap(ops.CategoryBackend, err, "cannot remove sandbox access state")
	}
	_, err := m.Publish(ctx)
	return err
}
