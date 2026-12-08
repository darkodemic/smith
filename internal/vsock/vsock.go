// Package vsock dials and listens on AF_VSOCK, the host-to-guest socket
// family the VM backend uses for its ingress relay and its control channel
// (ADR-0037 D4, plan P1 and P4). It wraps the kernel socket into a net.Conn
// so that SSH and the relay treat it like any other stream.
//
// AF_VSOCK as Smith uses it is a Linux facility: the sockets are in
// vsock_linux.go. Every other system gets Dial and Listen that answer
// "unsupported" (vsock_other.go), so that the `smith` client, which shares
// packages with the daemon, builds there.
package vsock

import "fmt"

// Addr is a vsock address.
type Addr struct {
	CID  uint32
	Port uint32
}

// Network implements net.Addr.
func (a Addr) Network() string { return "vsock" }

// String implements net.Addr.
func (a Addr) String() string { return fmt.Sprintf("vsock:%d:%d", a.CID, a.Port) }
