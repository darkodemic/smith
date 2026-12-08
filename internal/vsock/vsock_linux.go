package vsock

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"time"

	"golang.org/x/sys/unix"

	"github.com/darkodemic/smith/internal/ops"
)

// CIDHost is the well-known context ID of the host; a guest dials it, the
// host dials the guest's own CID.
const CIDHost = unix.VMADDR_CID_HOST

// Dial connects to port on the given CID. It respects ctx for the connect
// (vsock connects are quick, the guest either listens or refuses).
func Dial(ctx context.Context, cid, port uint32) (net.Conn, error) {
	fd, err := unix.Socket(unix.AF_VSOCK, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return nil, ops.Wrap(ops.CategoryPrecondition, err, "cannot create a vsock socket").
			WithRemediation("the kernel needs vhost_vsock and the daemon account needs /dev/vhost-vsock (group kvm)")
	}
	sa := &unix.SockaddrVM{CID: cid, Port: port}
	done := make(chan error, 1)
	go func() { done <- unix.Connect(fd, sa) }()
	select {
	case err = <-done:
	case <-ctx.Done():
		_ = unix.Close(fd)
		return nil, ops.Wrap(ops.CategoryTimeout, ctx.Err(), fmt.Sprintf("vsock connect to %d:%d", cid, port))
	}
	if err != nil {
		_ = unix.Close(fd)
		return nil, ops.Wrap(ops.CategoryBackend, err, fmt.Sprintf("vsock connect to %d:%d failed", cid, port))
	}
	return fileConn(fd, Addr{CID: unix.VMADDR_CID_ANY, Port: 0}, Addr{CID: cid, Port: port})
}

// Listen binds port on every CID of this side (the guest's bridge binds
// here; the host could too).
func Listen(port uint32) (net.Listener, error) {
	fd, err := unix.Socket(unix.AF_VSOCK, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return nil, ops.Wrap(ops.CategoryPrecondition, err, "cannot create a vsock socket")
	}
	if err := unix.Bind(fd, &unix.SockaddrVM{CID: unix.VMADDR_CID_ANY, Port: port}); err != nil {
		_ = unix.Close(fd)
		return nil, ops.Wrap(ops.CategoryBackend, err, fmt.Sprintf("vsock bind on port %d failed", port))
	}
	if err := unix.Listen(fd, 64); err != nil {
		_ = unix.Close(fd)
		return nil, ops.Wrap(ops.CategoryBackend, err, "vsock listen failed")
	}
	return &listener{fd: fd, addr: Addr{CID: unix.VMADDR_CID_ANY, Port: port}}, nil
}

type listener struct {
	fd   int
	addr Addr
}

func (l *listener) Accept() (net.Conn, error) {
	for {
		nfd, sa, err := unix.Accept4(l.fd, unix.SOCK_CLOEXEC)
		if err != nil {
			if errors.Is(err, unix.EINTR) {
				continue
			}
			return nil, ops.Wrap(ops.CategoryBackend, err, "vsock accept failed")
		}
		remote := Addr{}
		if vm, ok := sa.(*unix.SockaddrVM); ok {
			remote = Addr{CID: vm.CID, Port: vm.Port}
		}
		return fileConn(nfd, l.addr, remote)
	}
}

func (l *listener) Close() error   { return unix.Close(l.fd) }
func (l *listener) Addr() net.Addr { return l.addr }

// conn is a net.Conn over a vsock file descriptor. net.FileConn does not
// know AF_VSOCK, so the deadlines are implemented with the poller through
// os.File's own methods.
type conn struct {
	f      *os.File
	local  Addr
	remote Addr
}

func fileConn(fd int, local, remote Addr) (net.Conn, error) {
	if err := unix.SetNonblock(fd, true); err != nil {
		_ = unix.Close(fd)
		return nil, ops.Wrap(ops.CategoryInternal, err, "cannot set the vsock socket non-blocking")
	}
	return &conn{f: os.NewFile(uintptr(fd), "vsock"), local: local, remote: remote}, nil
}

func (c *conn) Read(b []byte) (int, error)  { return c.f.Read(b) }
func (c *conn) Write(b []byte) (int, error) { return c.f.Write(b) }
func (c *conn) Close() error                { return c.f.Close() }
func (c *conn) LocalAddr() net.Addr         { return c.local }
func (c *conn) RemoteAddr() net.Addr        { return c.remote }
func (c *conn) SetDeadline(t time.Time) error {
	return c.f.SetDeadline(t)
}
func (c *conn) SetReadDeadline(t time.Time) error  { return c.f.SetReadDeadline(t) }
func (c *conn) SetWriteDeadline(t time.Time) error { return c.f.SetWriteDeadline(t) }

// CloseWrite shuts the sending side, so the peer reads EOF while this side
// still receives; the relay uses it to pass an SSH client's half-close on.
func (c *conn) CloseWrite() error {
	rc, err := c.f.SyscallConn()
	if err != nil {
		return err
	}
	var serr error
	if err := rc.Control(func(fd uintptr) { serr = unix.Shutdown(int(fd), unix.SHUT_WR) }); err != nil {
		return err
	}
	return serr
}
