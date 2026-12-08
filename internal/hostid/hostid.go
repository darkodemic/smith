// Package hostid derives a stable, non-secret identifier for this host
// installation. It feeds host key aliases and the access manifest, so it must
// stay constant across reboots and daemon upgrades and must not reveal the
// raw machine ID.
package hostid

import (
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/google/uuid"

	"github.com/darkodemic/smith/internal/atomicfile"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/uuidx"
)

var namespace = uuid.MustParse("2b7a5f1e-8c3d-4e2f-9a6b-0d1c2e3f4a5b")

// FromMachineID derives a UUID from /etc/machine-id, falling back to the
// hostname when the file is unavailable (containers, unusual distributions).
func FromMachineID() string {
	if data, err := os.ReadFile("/etc/machine-id"); err == nil {
		if id := strings.TrimSpace(string(data)); id != "" {
			return uuid.NewSHA1(namespace, []byte("machine-id:"+id)).String()
		}
	}
	host, err := os.Hostname()
	if err != nil || host == "" {
		host = "unknown-host"
	}
	return uuid.NewSHA1(namespace, []byte("hostname:"+host)).String()
}

// FileName is the state-dir file that pins the host UUID once derived, so
// that a changed machine-id or hostname never silently changes every
// sandbox's HostKeyAlias.
const FileName = "host-uuid"

// Load returns the host UUID recorded under stateDir, deriving and recording
// it on first use. A corrupt file is an error rather than a silent re-derive.
func Load(stateDir string) (string, error) {
	path := filepath.Join(stateDir, FileName)
	data, err := os.ReadFile(filepath.Clean(path))
	switch {
	case err == nil:
		id := strings.TrimSpace(string(data))
		if !uuidx.Valid(id) {
			return "", ops.New(ops.CategoryPrecondition, "host uuid file "+path+" does not contain a UUID").
				WithRemediation("restore the file from the state directory backup; changing it changes every sandbox's host key alias")
		}
		return id, nil
	case errors.Is(err, os.ErrNotExist):
		id := FromMachineID()
		// Atomic: a torn file would read as a corrupt UUID at the next
		// start, which is a hard precondition error, not a re-derive.
		if err := atomicfile.Write(path, []byte(id+"\n"), 0o644); err != nil {
			return "", ops.Wrap(ops.CategoryBackend, err, "cannot record the host uuid in "+path)
		}
		return id, nil
	default:
		return "", ops.Wrap(ops.CategoryBackend, err, "cannot read "+path)
	}
}

// Derive returns the UUID for an explicit seed; tests and imports use it.
func Derive(seed string) string {
	return uuid.NewSHA1(namespace, []byte(seed)).String()
}
