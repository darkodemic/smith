package sandbox

import (
	"context"

	"github.com/darkodemic/smith/internal/controlapi"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/store"
)

// The access API resolves sandbox names to IDs and delegates to the
// AccessManager. Key operations are not per-sandbox lifecycle operations, so
// they take no sandbox lock and are not journaled; every change is
// immediately visible in the published manifest generation.

func (s *Service) accessManager() (*AccessManager, error) {
	if s.access == nil {
		return nil, ops.New(ops.CategoryUnsupported, "SSH access is not enabled on this daemon")
	}
	return s.access, nil
}

// AccessKeyAdd registers a device key granted to the named sandboxes or to all
// sandboxes including future ones.
func (s *Service) AccessKeyAdd(ctx context.Context, p controlapi.AccessKeyAddParams) (*controlapi.AccessKey, error) {
	am, err := s.accessManager()
	if err != nil {
		return nil, err
	}
	var rec *store.DeviceKey
	if p.RemoteControl {
		if p.AllSandboxes || len(p.Sandboxes) > 0 {
			return nil, ops.New(ops.CategoryInvalidInput, "a remote-control key cannot carry sandbox grants").
				WithRemediation("register a separate device key for sandbox access")
		}
		rec, err = am.AddRemoteControlKey(ctx, p.Device, p.PublicKey)
	} else {
		ids := make([]string, 0, len(p.Sandboxes))
		for _, name := range p.Sandboxes {
			sess, err := s.sandboxByName(ctx, name)
			if err != nil {
				return nil, err
			}
			ids = append(ids, sess.ID)
		}
		rec, err = am.AddKey(ctx, p.Device, p.PublicKey, ids, p.AllSandboxes)
	}
	if err != nil {
		return nil, err
	}
	keys, err := am.ListKeys(ctx)
	if err != nil {
		return nil, err
	}
	for i := range keys {
		if keys[i].ID == rec.ID {
			s.keySandboxNames(ctx, &keys[i])
			return &keys[i], nil
		}
	}
	return nil, ops.New(ops.CategoryInternal, "registered key disappeared")
}

// AccessKeyList lists device keys with their grants as sandbox names.
func (s *Service) AccessKeyList(ctx context.Context) ([]controlapi.AccessKey, error) {
	am, err := s.accessManager()
	if err != nil {
		return nil, err
	}
	keys, err := am.ListKeys(ctx)
	if err != nil {
		return nil, err
	}
	for i := range keys {
		s.keySandboxNames(ctx, &keys[i])
	}
	return keys, nil
}

// keySandboxNames replaces grant sandbox IDs with names where the sandbox
// still exists; deleted sandboxes keep their ID so the output stays honest.
func (s *Service) keySandboxNames(ctx context.Context, k *controlapi.AccessKey) {
	for i, id := range k.Sandboxes {
		if sess, err := s.store.GetSandbox(ctx, id); err == nil {
			k.Sandboxes[i] = sess.Name
		}
	}
}

// AccessKeyRevoke revokes a device key and optionally drops live relay
// connections of the sandboxes it could reach.
func (s *Service) AccessKeyRevoke(ctx context.Context, p controlapi.AccessKeyRevokeParams) (*controlapi.AccessKeyRevokeResult, error) {
	am, err := s.accessManager()
	if err != nil {
		return nil, err
	}
	res, err := am.RevokeKey(ctx, p.Device, p.Disconnect)
	if err != nil {
		return nil, err
	}
	for i, id := range res.Disconnected {
		if sess, err := s.store.GetSandbox(ctx, id); err == nil {
			res.Disconnected[i] = sess.Name
		}
	}
	return res, nil
}

// AccessDisconnect drops every live ingress connection of a sandbox.
func (s *Service) AccessDisconnect(ctx context.Context, name string) (*controlapi.AccessDisconnectResult, error) {
	am, err := s.accessManager()
	if err != nil {
		return nil, err
	}
	sess, err := s.sandboxByName(ctx, name)
	if err != nil {
		return nil, err
	}
	n, err := am.Disconnect(ctx, sess.ID)
	if err != nil {
		return nil, err
	}
	return &controlapi.AccessDisconnectResult{Name: name, Count: n,
		Note: "the sandbox relay was told to close every live connection; SSH, VS Code and Herdr clients see a disconnect and may reconnect if their key is still granted"}, nil
}

// AccessDescribe exports the descriptors the client renders its SSH
// configuration from.
func (s *Service) AccessDescribe(ctx context.Context) (*controlapi.AccessDescribeResult, error) {
	am, err := s.accessManager()
	if err != nil {
		return nil, err
	}
	return am.Describe(ctx)
}
