package sandbox

import (
	"context"
	"strings"

	"github.com/darkodemic/smith/internal/access"
	"github.com/darkodemic/smith/internal/controlapi"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/store"
)

// AddKey registers a device key with its grants. Sandbox names are resolved
// to IDs by the caller.
func (m *AccessManager) AddKey(ctx context.Context, device, publicKey string, sandboxIDs []string, allSandboxes bool) (*store.DeviceKey, error) {
	if allSandboxes == (len(sandboxIDs) > 0) {
		return nil, ops.New(ops.CategoryInvalidInput, "choose either --all-sandboxes or one or more --sandbox names")
	}
	for _, sid := range sandboxIDs {
		if !access.ValidUUID(sid) {
			return nil, ops.New(ops.CategoryInvalidInput, "grant target is not a sandbox id")
		}
	}
	scope := store.ScopeSandboxes
	if allSandboxes {
		scope = store.ScopeAllSandboxes
	}
	return m.addKey(ctx, device, publicKey, scope, sandboxIDs)
}

// AddRemoteControlKey registers an operator key for the smith-operator
// relay (A37). It never carries sandbox grants; the manifest publishes it
// with the remote-control scope and the gateway helper ignores it.
func (m *AccessManager) AddRemoteControlKey(ctx context.Context, device, publicKey string) (*store.DeviceKey, error) {
	return m.addKey(ctx, device, publicKey, store.ScopeRemoteControl, nil)
}

func (m *AccessManager) addKey(ctx context.Context, device, publicKey, scope string, sandboxIDs []string) (*store.DeviceKey, error) {
	if !access.ValidDeviceName(device) {
		return nil, ops.New(ops.CategoryInvalidInput, "device name must be lowercase letters, digits, '-', '_' or '.', up to 32 characters")
	}
	key, err := access.ParseDeviceKey(publicKey)
	if err != nil {
		return nil, err
	}
	rec := &store.DeviceKey{ID: newKeyID(key.Fingerprint), Name: device, PublicKey: key.KeyOnly(), Fingerprint: key.Fingerprint, Scope: scope, CreatedAt: m.now()}
	if err := m.store.CreateDeviceKey(ctx, rec); err != nil {
		if ops.CategoryOf(err) == ops.CategoryConflict {
			return nil, ops.New(ops.CategoryConflict, "a device with this name or key already exists").
				WithRemediation("revoke the old key first or choose another device name")
		}
		return nil, err
	}
	for _, sid := range sandboxIDs {
		if err := m.store.AddGrant(ctx, rec.ID, sid, m.now()); err != nil {
			return nil, err
		}
	}
	if _, err := m.Publish(ctx); err != nil {
		return nil, err
	}
	return rec, nil
}

func newKeyID(fingerprint string) string {
	h := strings.TrimPrefix(fingerprint, "SHA256:")
	h = strings.NewReplacer("/", "_", "+", "-", "=", "").Replace(h)
	if len(h) > 16 {
		h = h[:16]
	}
	return "dk-" + h
}

// ListKeys returns registered keys with their grants.
func (m *AccessManager) ListKeys(ctx context.Context) ([]controlapi.AccessKey, error) {
	keys, err := m.store.ListDeviceKeys(ctx, true)
	if err != nil {
		return nil, err
	}
	out := make([]controlapi.AccessKey, 0, len(keys))
	for _, k := range keys {
		grants, err := m.store.GrantsForKey(ctx, k.ID)
		if err != nil {
			return nil, err
		}
		keyType, _, _ := strings.Cut(k.PublicKey, " ")
		out = append(out, controlapi.AccessKey{ID: k.ID, Device: k.Name, KeyType: keyType, Fingerprint: k.Fingerprint, Scope: k.Scope, Sandboxes: grants, Revoked: k.RevokedAt != nil, CreatedAt: k.CreatedAt})
	}
	return out, nil
}

// RevokeKey revokes a device key immediately for future authentications and
// optionally terminates live relay connections of the sandboxes it could
// reach. The result says honestly what happened to live connections.
func (m *AccessManager) RevokeKey(ctx context.Context, device string, disconnect bool) (*controlapi.AccessKeyRevokeResult, error) {
	k, err := m.store.GetDeviceKeyByName(ctx, device)
	if err != nil {
		return nil, err
	}
	if k.RevokedAt != nil {
		return nil, ops.New(ops.CategoryConflict, "device key is already revoked")
	}
	reach, err := m.reachableSandboxes(ctx, k)
	if err != nil {
		return nil, err
	}
	if err := m.store.RevokeDeviceKey(ctx, k.ID, m.now()); err != nil {
		return nil, err
	}
	gen, err := m.Publish(ctx)
	if err != nil {
		return nil, err
	}
	res := &controlapi.AccessKeyRevokeResult{Device: device, Generation: gen}
	if !disconnect {
		res.Note = "future authentications are refused; connections already established with this key stay open until they end or `smith access disconnect SANDBOX` is run"
		return res, nil
	}
	for _, sid := range reach {
		n, err := m.Disconnect(ctx, sid)
		if err != nil {
			continue
		}
		res.DisconnectedCount += n
		res.Disconnected = append(res.Disconnected, sid)
	}
	res.Note = "future authentications are refused; every live relay connection of the reachable sandboxes was dropped, including connections of other devices"
	return res, nil
}

// reachableSandboxes lists the sandbox IDs a key can currently reach.
func (m *AccessManager) reachableSandboxes(ctx context.Context, k *store.DeviceKey) ([]string, error) {
	if k.Scope == store.ScopeAllSandboxes {
		sandboxes, err := m.liveSandboxes(ctx)
		if err != nil {
			return nil, err
		}
		out := make([]string, 0, len(sandboxes))
		for _, s := range sandboxes {
			out = append(out, s.ID)
		}
		return out, nil
	}
	return m.store.GrantsForKey(ctx, k.ID)
}

// Disconnect drops every live relay connection of a sandbox. Relay-level
// disconnect is sandbox wide by design; per-key termination is not possible.
func (m *AccessManager) Disconnect(_ context.Context, sandboxID string) (int, error) {
	pid := m.relayPID(sandboxID)
	if pid <= 0 || !m.launcher.Alive(pid, sandboxID) {
		return 0, ops.New(ops.CategoryUnsupported, "sandbox has no running relay; nothing to disconnect")
	}
	if err := m.launcher.Disconnect(pid, sandboxID); err != nil {
		return 0, ops.Wrap(ops.CategoryBackend, err, "relay did not accept the disconnect signal")
	}
	return 1, nil
}
