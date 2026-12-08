package docker

import (
	"os"
	"path/filepath"

	"github.com/darkodemic/smith/internal/atomicfile"
	"github.com/darkodemic/smith/internal/ops"
)

// SealedResolvConf is what every sandbox sees as /etc/resolv.conf.
//
// Docker gives a container on a user-defined network its embedded resolver
// at 127.0.0.11, which forwards to the host's nameservers from the daemon;
// on a production host that forwarding leaves as the runtime uid and the
// egress rule drops it, so every lookup from a sandbox hangs until the
// resolver gives up. That is the intended posture (a sandbox resolves
// nothing itself; the proxy resolves the CONNECT target on the host), but a
// resolv.conf that promises servers which never answer turns each failure
// into a multi-second timeout. Pointing at the sandbox's own loopback, where
// nothing listens, makes it fail immediately: glibc and musl both return in
// milliseconds (measured against both). The options bound any resolver that
// insists on waiting to a single one-second attempt.
const SealedResolvConf = `# Smith: a sandbox has no resolver of its own. Names are resolved by the
# egress proxy for CONNECT requests (see HTTP_PROXY); a lookup here fails
# immediately instead of timing out. Managed by smithd; edits do not persist.
nameserver 127.0.0.1
options timeout:1 attempts:1
`

// sealedResolvConfPath is where the file lives under the state directory, so
// it passes the mount policy (read-only binds from inside the state dir only).
func sealedResolvConfPath(stateDir string) string {
	return filepath.Join(stateDir, "resolv.conf.sealed")
}

// ensureSealedResolvConf writes the file when it is missing or differs.
// World-readable: the daemon mounts it into containers running as other
// uids, and it holds nothing but the two lines above.
func ensureSealedResolvConf(stateDir string) (string, error) {
	path := sealedResolvConfPath(stateDir)
	if current, err := os.ReadFile(path); err == nil && string(current) == SealedResolvConf {
		return path, nil
	}
	if err := atomicfile.Write(path, []byte(SealedResolvConf), 0o644); err != nil {
		return "", ops.Wrap(ops.CategoryBackend, err, "cannot write the sealed resolv.conf under the state directory")
	}
	return path, nil
}
