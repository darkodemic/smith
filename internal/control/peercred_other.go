//go:build !linux

package control

import (
	"net"
	"runtime"

	"github.com/darkodemic/smith/internal/ops"
)

// peerCredentials is the server's half of the control socket: smithd
// authorizes a connection by the peer's kernel-reported identity, which it
// reads with SO_PEERCRED, a Linux socket option. smithd runs on Linux only;
// on any other system a server refuses every connection instead of
// accepting one it cannot identify. The client half (Dial, Client) needs no
// peer credentials and works everywhere, which is what lets the `smith`
// client run on another system against a Linux workstation (ADR-0033).
func peerCredentials(*net.UnixConn) (Cred, error) {
	return Cred{}, ops.Newf(ops.CategoryUnsupported, "the control socket server needs Linux for peer credentials; this is %s", runtime.GOOS)
}
