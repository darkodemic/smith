//go:build !linux

package vsock

import (
	"context"
	"net"
	"runtime"

	"github.com/darkodemic/smith/internal/ops"
)

// CIDHost is the well-known context ID of the host (VMADDR_CID_HOST).
const CIDHost = 2

// errUnsupported is what Dial and Listen answer outside Linux.
func errUnsupported() error {
	return ops.Newf(ops.CategoryUnsupported, "vsock sockets need Linux; this is %s", runtime.GOOS)
}

// Dial is not available outside Linux: only the daemon and the guest dial
// vsock, and both run on Linux.
func Dial(context.Context, uint32, uint32) (net.Conn, error) { return nil, errUnsupported() }

// Listen is not available outside Linux.
func Listen(uint32) (net.Listener, error) { return nil, errUnsupported() }
