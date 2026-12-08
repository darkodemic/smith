package sandbox

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/darkodemic/smith/internal/access"
	"github.com/darkodemic/smith/internal/backend"
	"github.com/darkodemic/smith/internal/controlapi"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/store"
)

// Publish rebuilds the gateway manifest and every enabled sandbox's
// authorized_keys from the store, atomically, and bumps the generation.
func (m *AccessManager) Publish(ctx context.Context) (uint64, error) {
	m.pub.Lock()
	defer m.pub.Unlock()
	gen, err := m.store.NextAccessGeneration(ctx)
	if err != nil {
		return 0, err
	}
	sandboxes, err := m.liveSandboxes(ctx)
	if err != nil {
		return 0, err
	}
	bindings := map[string]*store.AccessBinding{}
	for _, s := range sandboxes {
		b, err := m.store.GetAccessBinding(ctx, s.ID)
		if ops.CategoryOf(err) == ops.CategoryNotFound {
			continue // headless or legacy sandbox without access material
		}
		if err != nil {
			return 0, ops.Coerce(err).WithRemediation("the manifest was not republished; retry the command")
		}
		bindings[s.ID] = b
	}
	keys, err := m.store.ListDeviceKeys(ctx, false)
	if err != nil {
		return 0, err
	}
	manifest := &access.Manifest{Version: access.ManifestVersion, Generation: gen, HostUUID: m.hostUUID,
		GatewayAccount: m.cfg.Access.GatewayAccount, AllowedHost: m.cfg.Access.HostBind, GeneratedAt: m.now().UTC()}
	for _, k := range keys {
		keyType, keyB64, _ := strings.Cut(k.PublicKey, " ")
		entry := access.Entry{DeviceID: k.ID, Device: k.Name, KeyType: keyType, KeyBase64: keyB64, Fingerprint: k.Fingerprint, Scope: access.EntryScopeSandbox}
		if k.Scope == store.ScopeRemoteControl {
			entry.Scope = access.EntryScopeRemoteControl
			manifest.Entries = append(manifest.Entries, entry)
			continue
		}
		// This is the one place a key's scope becomes a set of sandboxes:
		// an all-sandboxes key is resolved against the live sandboxes every
		// time the manifest is rebuilt, which is what makes it cover
		// sandboxes created after the key was registered.
		var targets []string
		if k.Scope == store.ScopeAllSandboxes {
			for _, s := range sandboxes {
				targets = append(targets, s.ID)
			}
		} else {
			targets, err = m.store.GrantsForKey(ctx, k.ID)
			if err != nil {
				return 0, err
			}
		}
		for _, sid := range targets {
			b := bindings[sid]
			if b == nil || b.State != string(AccessReady) || b.EndpointPort == 0 {
				continue
			}
			entry.Grants = append(entry.Grants, access.SandboxGrant{SandboxID: sid, Port: b.EndpointPort})
		}
		manifest.Entries = append(manifest.Entries, entry)
	}
	if err := access.WriteManifest(m.ManifestPath(), manifest); err != nil {
		return 0, err
	}
	for _, s := range sandboxes {
		b := bindings[s.ID]
		if b == nil {
			continue
		}
		content := access.SandboxAuthorizedKeys(manifest, s.ID)
		if b.State != string(AccessReady) {
			content = fmt.Sprintf("# managed by smithd; generation %d; access disabled\n", gen)
		}
		dir := m.accessDir(s.ID)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return 0, ops.Wrap(ops.CategoryBackend, err, "cannot create access directory")
		}
		if err := access.WriteFileAtomic(filepath.Join(dir, "authorized_keys"), []byte(content), 0o644); err != nil {
			return 0, err
		}
		b.GrantGeneration = int64(gen) //nolint:gosec // G115: the value is bounded before the conversion
		if err := m.store.UpsertAccessBinding(ctx, b); err != nil {
			return 0, err
		}
	}
	return gen, nil
}

// Describe exports access descriptors for the client-side configuration. The
// endpoint port is only exposed while access is READY so that a client never
// renders an alias for a stale lease; the pinned host key is always exported
// because a stopped sandbox keeps its identity.
func (m *AccessManager) Describe(ctx context.Context) (*controlapi.AccessDescribeResult, error) {
	sandboxes, err := m.liveSandboxes(ctx)
	if err != nil {
		return nil, err
	}
	gen, err := m.store.AccessGeneration(ctx)
	if err != nil {
		return nil, err
	}
	res := &controlapi.AccessDescribeResult{HostUUID: m.hostUUID, GatewayAccount: m.cfg.Access.GatewayAccount, Generation: gen}
	for _, s := range sandboxes {
		if !backend.Profile(s.Profile).Interactive() {
			continue
		}
		id, err := access.LoadHostIdentity(m.identityDir(s.ID), s.ID)
		if err != nil {
			continue
		}
		alias := access.HostKeyAlias(m.hostUUID, s.ID)
		d := controlapi.AccessSandboxDescriptor{Name: s.Name, SandboxID: s.ID, EndpointHost: m.cfg.Access.HostBind, User: m.cfg.SandboxDefaults.User, HostKeyAlias: alias, HostKeyLine: id.KnownHostsLine(alias), Profile: s.Profile, Workspace: m.cfg.SandboxDefaults.Workspace}
		var pol struct {
			User      string `json:"user"`
			Workspace string `json:"workspace"`
		}
		if json.Unmarshal(s.Policy, &pol) == nil {
			if pol.User != "" {
				d.User = pol.User
			}
			if pol.Workspace != "" {
				d.Workspace = pol.Workspace
			}
		}
		if b, err := m.store.GetAccessBinding(ctx, s.ID); err == nil && b.State == string(AccessReady) {
			d.Port = b.EndpointPort
			d.Running = true
		}
		res.Sandboxes = append(res.Sandboxes, d)
	}
	return res, nil
}

// liveSandboxes lists sandboxes that are not marked deleted. A sandbox being
// purged is already DELETED when the access material is removed, so nothing
// is republished for it.
func (m *AccessManager) liveSandboxes(ctx context.Context) ([]*store.Sandbox, error) {
	all, err := m.store.ListSandboxes(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]*store.Sandbox, 0, len(all))
	for _, s := range all {
		if s.DesiredRuntimeState == string(RuntimeDeleted) {
			continue
		}
		out = append(out, s)
	}
	return out, nil
}

// PrepareStart makes sure an interactive sandbox has its host identity
// before its runtime is provisioned. A sandbox that never had access
// material (created before access existed, or reconciled from a foreign
// registry) gets a fresh identity: nothing is pinned anywhere yet. A sandbox
// whose fingerprint is recorded but whose key directory is gone fails
// closed, because silently minting a new key would turn every client's
// pinned known_hosts entry into a mismatch without explanation.
func (m *AccessManager) PrepareStart(ctx context.Context, sess *store.Sandbox) error {
	binding, err := m.store.GetAccessBinding(ctx, sess.ID)
	switch {
	case ops.CategoryOf(err) == ops.CategoryNotFound, err == nil && binding.HostKeyFingerprint == "":
		_, err := m.EnsureIdentity(ctx, sess.ID)
		return err
	case err != nil:
		return err
	}
	if !m.HasIdentity(sess.ID) {
		return ops.Newf(ops.CategoryPrecondition, "sandbox %s has a recorded SSH host identity (%s) but its key directory is missing from the state dir", sess.Name, binding.HostKeyFingerprint).
			WithRemediation("restore " + m.identityDir(sess.ID) + " from the state directory backup; if the key is lost for good, `smith destroy NAME --purge` and create the sandbox again")
	}
	return nil
}

// HasIdentity reports whether the sandbox's host identity exists on disk.
func (m *AccessManager) HasIdentity(sandboxID string) bool {
	_, err := access.LoadHostIdentity(m.identityDir(sandboxID), sandboxID)
	return err == nil
}

// Reconcile aligns access state with the observed runtime after a daemon
// restart. A running runtime whose relay died gets a new relay on the same
// port; a runtime that is not running loses its grants and relay. It
// returns the resulting access state.
func (m *AccessManager) Reconcile(ctx context.Context, sess *store.Sandbox, ref backend.RuntimeRef, running bool) (AccessState, error) {
	binding, err := m.store.GetAccessBinding(ctx, sess.ID)
	if ops.CategoryOf(err) == ops.CategoryNotFound {
		if !running {
			return AccessNone, nil
		}
		if err := m.PrepareStart(ctx, sess); err != nil {
			return AccessNone, err
		}
		binding, err = m.store.GetAccessBinding(ctx, sess.ID)
	}
	if err != nil {
		return AccessNone, err
	}
	state := AccessState(binding.State)
	if !running {
		if state == AccessReady || state == AccessProvisioning {
			if err := m.Disable(ctx, sess.ID); err != nil {
				return state, err
			}
			return AccessDisabled, nil
		}
		return state, nil
	}
	if state == AccessReady && m.RelayAlive(sess.ID) {
		return state, nil
	}
	if ref.ID == "" {
		return state, ops.New(ops.CategoryInternal, "running sandbox has no runtime reference for the relay")
	}
	// Either the relay died with the daemon or the previous Enable never
	// finished: start over from the lease, which prefers the recorded port.
	if pid := m.relayPID(sess.ID); pid > 0 {
		_ = m.launcher.Stop(pid, sess.ID, 5*time.Second)
		m.relays.Delete(sess.ID)
	}
	b, err := m.Enable(ctx, sess, ref)
	if err != nil {
		return AccessDisabled, err
	}
	return AccessState(b.State), nil
}

// accessTransition moves an access binding's state by an event of
// AccessMachine; an empty state is a fresh binding, NONE.
func accessTransition(b *store.AccessBinding, ev Event) error {
	from := AccessState(b.State)
	if from == "" {
		from = AccessNone
	}
	next, err := AccessMachine.Transition(from, ev)
	if err != nil {
		return err
	}
	b.State = string(next)
	return nil
}
