package control

import (
	"net"

	"golang.org/x/sys/unix"

	"github.com/darkodemic/smith/internal/ops"
)

// peerCredentials reads SO_PEERCRED from a Unix socket connection.
func peerCredentials(conn *net.UnixConn) (Cred, error) {
	raw, err := conn.SyscallConn()
	if err != nil {
		return Cred{}, ops.Wrap(ops.CategoryInternal, err, "cannot access socket descriptor")
	}
	var cred *unix.Ucred
	var opErr error
	ctrlErr := raw.Control(func(fd uintptr) {
		cred, opErr = unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED)
	})
	if ctrlErr != nil {
		return Cred{}, ops.Wrap(ops.CategoryInternal, ctrlErr, "cannot read peer credentials")
	}
	if opErr != nil {
		return Cred{}, ops.Wrap(ops.CategoryInternal, opErr, "SO_PEERCRED failed")
	}
	return Cred{UID: cred.Uid, GID: cred.Gid, PID: cred.Pid}, nil
}
