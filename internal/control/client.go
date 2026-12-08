package control

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"github.com/darkodemic/smith/internal/ops"
)

// ErrTransport marks failures of the control channel itself (closed stream,
// read or write error, malformed frame) as opposed to errors the daemon
// returned. Callers use errors.Is to decide whether to consult the transport
// for a better diagnosis.
var ErrTransport = errors.New("control transport failure")

// ErrNotSent marks a transport failure that happened before the request left
// this process, so the daemon never saw it and a caller may send it again
// over a new connection without risking a repeated operation.
var ErrNotSent = errors.New("request not sent")

func transportErr(cause error, message string) error {
	if cause == nil {
		cause = ErrTransport
	} else {
		cause = fmt.Errorf("%w: %w", ErrTransport, cause)
	}
	return ops.Wrap(ops.CategoryBackend, cause, message)
}

// Client speaks the control protocol over one stream.
type Client struct {
	conn   io.ReadWriteCloser
	reader *bufio.Reader
	mu     sync.Mutex
	seq    atomic.Uint64
	// closed is set once Close ran, so that a read that fails because this
	// side hung up (a cancelled context, a silence timeout) is reported as
	// such and not as a daemon that went away.
	closed atomic.Bool
	// silent is set when the silence timer closed the stream.
	silent atomic.Bool
}

// Dial connects to the control socket.
func Dial(ctx context.Context, path string) (*Client, error) {
	var d net.Dialer
	conn, err := d.DialContext(ctx, "unix", path)
	if err != nil {
		if errors.Is(err, fs.ErrPermission) {
			// Group membership is read at login: an account added to
			// smith-control by setup keeps its old groups in every shell that
			// was already open.
			return nil, ops.Wrap(ops.CategoryUnauthorized, err, "the control socket at "+path+" refused this process").
				WithRemediation("your account must be in the smith-control group and the shell must have picked it up: open a new login session (or run `newgrp smith-control`) and try again")
		}
		return nil, ops.Wrap(ops.CategoryPrecondition, err, "cannot connect to smithd at "+path).
			WithRemediation("start smithd or check that your account belongs to the smith-control group")
	}
	return NewClient(conn), nil
}

// NewClient wraps an existing stream, for example the stdio pair of an SSH
// relay.
func NewClient(rw io.ReadWriteCloser) *Client {
	return &Client{conn: rw, reader: bufio.NewReaderSize(rw, 64<<10)}
}

// Close closes the underlying stream. Closing twice is harmless.
func (c *Client) Close() error {
	if c.closed.Swap(true) {
		return nil
	}
	return c.conn.Close()
}

// deadliner is a stream that bounds its own reads and writes (a socket); a
// pipe pair has no such thing and gets a timer instead.
type streamDeadliner interface{ SetDeadline(time.Time) error }

// silenceTimer closes the stream when the daemon says nothing for timeout
// (no progress, no result) on a transport without deadlines, and when the
// context ends, so that a blocked read returns.
func (c *Client) silenceTimer(ctx context.Context, timeout time.Duration) (reset func(), stop func()) {
	var timer *time.Timer
	if _, ok := c.conn.(streamDeadliner); !ok && timeout > 0 {
		timer = time.AfterFunc(timeout, func() {
			c.silent.Store(true)
			_ = c.Close()
		})
	}
	stopCtx := context.AfterFunc(ctx, func() { _ = c.Close() })
	reset = func() {
		if timer != nil {
			timer.Reset(timeout)
		}
	}
	stop = func() {
		if timer != nil {
			timer.Stop()
		}
		stopCtx()
	}
	return reset, stop
}

// failure classifies an error from the stream: a stream this side closed
// because the context ended or the daemon fell silent is reported as that,
// anything else as a transport failure.
func (c *Client) failure(ctx context.Context, cause error, message string) error {
	switch {
	case ctx.Err() != nil:
		return ops.Wrap(ops.CategoryTimeout, fmt.Errorf("%w: %w", ErrTransport, ctx.Err()), "the control call was cancelled before a response arrived")
	case c.silent.Load():
		return ops.Wrap(ops.CategoryTimeout, fmt.Errorf("%w: %w", ErrTransport, context.DeadlineExceeded), "smithd sent nothing for the whole timeout").
			WithRemediation("check that smithd is alive on the host and retry; a long operation reports progress while it runs")
	}
	return transportErr(cause, message)
}

// CallOptions tune one call.
type CallOptions struct {
	IdempotencyKey string
	OnProgress     func(Progress)
	Timeout        time.Duration
}

// Call sends one request and decodes the final result into result (which may
// be nil). Progress messages are delivered to OnProgress as they arrive.
func (c *Client) Call(ctx context.Context, method string, params any, result any, opts *CallOptions) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if opts == nil {
		opts = &CallOptions{}
	}
	var raw json.RawMessage
	if params != nil {
		b, err := json.Marshal(params)
		if err != nil {
			return ops.Wrap(ops.CategoryInvalidInput, err, "parameters are not serializable")
		}
		raw = b
	}
	id := fmt.Sprintf("r%d", c.seq.Add(1))
	req := Request{ID: id, Protocol: ProtocolVersion, Method: method, Params: raw, IdempotencyKey: opts.IdempotencyKey}
	data, err := json.Marshal(req)
	if err != nil {
		return ops.Wrap(ops.CategoryInternal, err, "request encoding failed")
	}
	if len(data)+1 > MaxLineBytes {
		return ops.Newf(ops.CategoryInvalidInput, "request exceeds %d bytes", MaxLineBytes)
	}
	if ctx.Err() != nil {
		return c.failure(ctx, ctx.Err(), "")
	}
	if c.closed.Load() {
		return transportErr(ErrNotSent, "control channel is closed")
	}
	if d, ok := c.conn.(streamDeadliner); ok {
		deadline := time.Time{}
		if opts.Timeout > 0 {
			deadline = time.Now().Add(opts.Timeout)
		}
		if dl, ok := ctx.Deadline(); ok && (deadline.IsZero() || dl.Before(deadline)) {
			deadline = dl
		}
		_ = d.SetDeadline(deadline)
	}
	reset, stop := c.silenceTimer(ctx, opts.Timeout)
	defer stop()
	if n, err := c.conn.Write(append(data, '\n')); err != nil {
		if ctx.Err() != nil {
			return c.failure(ctx, err, "")
		}
		if n > 0 {
			// Part of the request went out: the daemon may take it as a
			// request, even without its end of line.
			return transportErr(err, "control channel write failed after part of the request was sent")
		}
		// Nothing of the request can have reached the daemon when the
		// write itself failed on a stream that was already gone.
		return transportErr(fmt.Errorf("%w: %w", ErrNotSent, err), "control channel write failed")
	}
	for {
		line, err := readLine(c.reader)
		if err != nil {
			if errors.Is(err, io.EOF) && ctx.Err() == nil && !c.silent.Load() {
				return transportErr(nil, "control channel closed before a response arrived")
			}
			return c.failure(ctx, err, "control channel read failed")
		}
		if len(line) == 0 {
			continue
		}
		var resp Response
		if err := json.Unmarshal(line, &resp); err != nil {
			return transportErr(err, "control channel sent invalid JSON")
		}
		if resp.ID != "" && resp.ID != id {
			// Responses are strictly sequential per connection; anything
			// else indicates a protocol violation.
			return ops.Newf(ops.CategoryBackend, "control channel answered request %s while waiting for %s", resp.ID, id)
		}
		switch resp.Type {
		case TypeProgress:
			// A daemon that reports progress is alive; the timeout bounds
			// silence, not the whole operation.
			if opts.Timeout > 0 {
				if d, ok := c.conn.(streamDeadliner); ok {
					deadline := time.Now().Add(opts.Timeout)
					if dl, ok := ctx.Deadline(); ok && dl.Before(deadline) {
						deadline = dl
					}
					_ = d.SetDeadline(deadline)
				}
				reset()
			}
			if opts.OnProgress != nil && resp.Progress != nil {
				opts.OnProgress(*resp.Progress)
			}
		case TypeError:
			if resp.Error == nil {
				return ops.New(ops.CategoryBackend, "control channel sent an error without details")
			}
			// The peer's own answer: it has the request and is done with it.
			return resp.Error.AsAnswer()
		case TypeResult:
			if result == nil || len(resp.Result) == 0 {
				return nil
			}
			if err := json.Unmarshal(resp.Result, result); err != nil {
				return ops.Wrap(ops.CategoryBackend, err, "control channel result does not match the expected shape")
			}
			return nil
		default:
			return ops.Newf(ops.CategoryBackend, "control channel sent unknown response type %q", resp.Type)
		}
	}
}
