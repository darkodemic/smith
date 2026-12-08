package client

import (
	"context"
	"strings"

	"github.com/darkodemic/smith/internal/controlapi"
	"github.com/darkodemic/smith/internal/ops"
)

// maxPublicKeyBytes bounds a public key a front end hands in.
const maxPublicKeyBytes = 16 << 10

// CheckPublicKey validates the text of a device's public key before it is
// sent: exactly one line, not a private key, of a sane size. It returns
// the line. The daemon parses the key itself; this is the check that keeps
// a person from pasting the wrong file.
func CheckPublicKey(text string) (string, error) {
	if len(text) > maxPublicKeyBytes {
		return "", ops.New(ops.CategoryInvalidInput, "the key is larger than a public key can be")
	}
	if strings.Contains(text, "PRIVATE KEY") {
		return "", ops.New(ops.CategoryInvalidInput, "this is a private key; a device is registered with its public key").
			WithRemediation("use the .pub file next to it; the private key never leaves the device")
	}
	key := strings.TrimSpace(text)
	if key == "" || strings.ContainsAny(key, "\r\n") {
		return "", ops.New(ops.CategoryInvalidInput, "a public key is exactly one line")
	}
	return key, nil
}

// ListAccessKeys returns the device keys the daemon knows.
func ListAccessKeys(ctx context.Context, s *Session) ([]controlapi.AccessKey, error) {
	var out []controlapi.AccessKey
	err := s.Call(ctx, controlapi.MethodAccessKeyList, nil, &out, nil, readTimeout)
	return out, err
}

// AddAccessKey registers a device's public key for SSH access to
// sandboxes: the named ones, or with params.AllSandboxes every one,
// present and future.
func AddAccessKey(ctx context.Context, s *Session, params controlapi.AccessKeyAddParams) (controlapi.AccessKey, error) {
	var out controlapi.AccessKey
	err := s.Call(ctx, controlapi.MethodAccessKeyAdd, params, &out, nil, readTimeout)
	return out, err
}

// RevokeAccessKey revokes a device's key. With disconnect its open
// sessions are closed as well.
func RevokeAccessKey(ctx context.Context, s *Session, device string, disconnect bool) (controlapi.AccessKeyRevokeResult, error) {
	var out controlapi.AccessKeyRevokeResult
	err := s.Call(ctx, controlapi.MethodAccessKeyRevoke, controlapi.AccessKeyRevokeParams{Device: device, Disconnect: disconnect}, &out, nil, readTimeout)
	return out, err
}

// DescribeAccess returns the daemon's SSH descriptors: the gateway, the
// host keys and the endpoint of every reachable sandbox, which the managed
// ssh_config of a device is rendered from.
func DescribeAccess(ctx context.Context, s *Session) (controlapi.AccessDescribeResult, error) {
	var out controlapi.AccessDescribeResult
	err := s.Call(ctx, controlapi.MethodAccessDescribe, nil, &out, nil, readTimeout)
	return out, err
}

// DisconnectSandbox drops every live SSH, VS Code and Herdr connection of
// a sandbox, those of every device. New connections are not refused: a
// key that is still valid connects again.
func DisconnectSandbox(ctx context.Context, s *Session, name string) (controlapi.AccessDisconnectResult, error) {
	var out controlapi.AccessDisconnectResult
	err := s.Call(ctx, controlapi.MethodAccessDisconnect, controlapi.AccessDisconnectParams{Name: name}, &out, nil, readTimeout)
	return out, err
}
