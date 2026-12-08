// Package access owns SSH access material: per-sandbox host identities,
// device public keys, the grant manifest consumed by the gateway helper, the
// sandbox authorized_keys rendering, port leases and the client-side SSH
// configuration export. Private keys never leave the control plane; the
// package only ever writes them to the daemon's state directory.
package access

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/crypto/ssh"

	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/uuidx"
)

// Host key file names inside a sandbox identity directory.
const (
	HostKeyFile       = "ssh_host_ed25519_key"
	HostKeyPublicFile = "ssh_host_ed25519_key.pub"
)

// HostIdentity is one sandbox's SSH server identity.
type HostIdentity struct {
	SandboxID      string
	Dir            string
	PrivateKeyPath string
	PublicKeyPath  string
	PublicKey      ssh.PublicKey
	Fingerprint    string
}

// ValidUUID reports whether s is a lowercase RFC 4122 textual UUID.
func ValidUUID(s string) bool { return uuidx.Valid(s) }

// GenerateHostIdentity creates a fresh Ed25519 host key for the sandbox in
// dir (created with mode 0700). It refuses to overwrite an existing key:
// identity rotation is an explicit operation.
func GenerateHostIdentity(dir, sandboxID string) (*HostIdentity, error) {
	if !ValidUUID(sandboxID) {
		return nil, ops.New(ops.CategoryInvalidInput, "sandbox id must be a UUID")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, ops.Wrap(ops.CategoryBackend, err, "cannot create identity directory")
	}
	priv := filepath.Join(dir, HostKeyFile)
	if _, err := os.Stat(priv); err == nil {
		return nil, ops.New(ops.CategoryConflict, "host identity already exists for sandbox "+sandboxID).
			WithRemediation("use the explicit rotate operation to replace a host key")
	}
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, ops.Wrap(ops.CategoryInternal, err, "key generation failed")
	}
	block, err := ssh.MarshalPrivateKey(key, "smith sandbox "+sandboxID)
	if err != nil {
		return nil, ops.Wrap(ops.CategoryInternal, err, "private key encoding failed")
	}
	sshPub, err := ssh.NewPublicKey(pub)
	if err != nil {
		return nil, ops.Wrap(ops.CategoryInternal, err, "public key encoding failed")
	}
	if err := writeFileAtomic(priv, pem.EncodeToMemory(block), 0o600); err != nil {
		return nil, err
	}
	pubLine := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(sshPub))) + " smith-sandbox-" + sandboxID + "\n"
	if err := writeFileAtomic(filepath.Join(dir, HostKeyPublicFile), []byte(pubLine), 0o644); err != nil {
		return nil, err
	}
	return &HostIdentity{
		SandboxID:      sandboxID,
		Dir:            dir,
		PrivateKeyPath: priv,
		PublicKeyPath:  filepath.Join(dir, HostKeyPublicFile),
		PublicKey:      sshPub,
		Fingerprint:    ssh.FingerprintSHA256(sshPub),
	}, nil
}

// LoadHostIdentity reads an existing identity. The private key is checked
// for existence and mode but never parsed into memory here.
func LoadHostIdentity(dir, sandboxID string) (*HostIdentity, error) {
	priv := filepath.Join(dir, HostKeyFile)
	info, err := os.Stat(priv)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, ops.New(ops.CategoryNotFound, "no host identity for sandbox "+sandboxID)
		}
		return nil, ops.Wrap(ops.CategoryBackend, err, "cannot read host identity")
	}
	if info.Mode().Perm()&0o077 != 0 {
		return nil, ops.Newf(ops.CategoryPrecondition, "host private key %s has mode %o; expected 0600", priv, info.Mode().Perm()).
			WithRemediation("fix the permissions; the key must be readable by the daemon account only")
	}
	data, err := os.ReadFile(filepath.Clean(filepath.Join(dir, HostKeyPublicFile)))
	if err != nil {
		return nil, ops.Wrap(ops.CategoryBackend, err, "cannot read host public key")
	}
	pub, _, _, _, err := ssh.ParseAuthorizedKey(data)
	if err != nil {
		return nil, ops.Wrap(ops.CategoryPrecondition, err, "host public key is corrupt")
	}
	return &HostIdentity{
		SandboxID:      sandboxID,
		Dir:            dir,
		PrivateKeyPath: priv,
		PublicKeyPath:  filepath.Join(dir, HostKeyPublicFile),
		PublicKey:      pub,
		Fingerprint:    ssh.FingerprintSHA256(pub),
	}, nil
}

// HostKeyAlias is the client-side alias used with HostKeyAlias in ssh_config
// and in known_hosts; it is bound to identities, not to names or ports.
func HostKeyAlias(hostUUID, sandboxUUID string) string {
	return "smith/" + hostUUID + "/" + sandboxUUID
}

// KnownHostsLine renders the pinned known_hosts entry for the alias.
func (h *HostIdentity) KnownHostsLine(alias string) string {
	return alias + " " + strings.TrimSpace(string(ssh.MarshalAuthorizedKey(h.PublicKey)))
}

// writeFileAtomic writes data to a temporary file in the same directory and
// renames it into place so readers never observe a partial file.
func writeFileAtomic(path string, data []byte, mode os.FileMode) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return ops.Wrap(ops.CategoryBackend, err, "cannot create temporary file in "+dir)
	}
	tmpName := tmp.Name()
	cleanup := func() { _ = os.Remove(tmpName) }
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		cleanup()
		return ops.Wrap(ops.CategoryBackend, err, "write failed for "+path)
	}
	if err := tmp.Chmod(mode); err != nil {
		_ = tmp.Close()
		cleanup()
		return ops.Wrap(ops.CategoryBackend, err, "chmod failed for "+path)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		cleanup()
		return ops.Wrap(ops.CategoryBackend, err, "fsync failed for "+path)
	}
	if err := tmp.Close(); err != nil {
		cleanup()
		return ops.Wrap(ops.CategoryBackend, err, "close failed for "+path)
	}
	if err := os.Rename(tmpName, path); err != nil {
		cleanup()
		return ops.Wrap(ops.CategoryBackend, err, "rename failed for "+path)
	}
	return nil
}

// WriteFileAtomic is the exported form used by other packages for managed
// files that OpenSSH reads (authorized_keys, manifests).
func WriteFileAtomic(path string, data []byte, mode os.FileMode) error {
	return writeFileAtomic(path, data, mode)
}
