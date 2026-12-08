package ingress

import (
	"context"
	"net"

	"github.com/darkodemic/smith/internal/backend"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/vsock"
)

// VsockExecutor is the relay's way into a VM sandbox (ADR-0037 D4): every
// relayed connection becomes one vsock connection to the guest's bridge,
// which hands it to the session sshd on the guest loopback. It only
// streams; it never runs a command, so Exec is refused.
type VsockExecutor struct {
	CID  uint32
	Port uint32
	// Dial overrides vsock.Dial, for tests.
	Dial func(ctx context.Context, cid, port uint32) (net.Conn, error)
}

// Exec implements backend.Executor by refusing: the relay never execs.
func (v VsockExecutor) Exec(context.Context, backend.Command) (backend.ExecResult, error) {
	return backend.ExecResult{}, ops.New(ops.CategoryUnsupported, "the vsock relay streams connections and runs no commands")
}

// Stream implements backend.Executor: the command is ignored, the stream is
// the guest's sshd.
func (v VsockExecutor) Stream(ctx context.Context, _ backend.Command) (backend.Stream, error) {
	dial := v.Dial
	if dial == nil {
		dial = vsock.Dial
	}
	conn, err := dial(ctx, v.CID, v.Port)
	if err != nil {
		return nil, err
	}
	return &connStream{Conn: conn}, nil
}

// connStream adapts a net.Conn to backend.Stream.
type connStream struct {
	net.Conn
}

func (c *connStream) CloseWrite() error {
	if cw, ok := c.Conn.(interface{ CloseWrite() error }); ok {
		return cw.CloseWrite()
	}
	return nil
}

// Wait reports a closed connection as a clean exit.
func (c *connStream) Wait(context.Context) (int, error) { return 0, nil }
