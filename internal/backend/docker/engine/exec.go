package engine

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"time"

	"github.com/darkodemic/smith/internal/ops"
)

// Stream types of the daemon's multiplexed attach protocol.
const (
	frameStdin  = 0
	frameStdout = 1
	frameStderr = 2
	frameHeader = 8
)

// ExecCreate creates an exec instance in a running container.
func (c *Client) ExecCreate(ctx context.Context, containerID string, req ExecCreateRequest) (string, error) {
	var out ExecCreateResponse
	if err := c.do(ctx, http.MethodPost, "/containers/"+url.PathEscape(containerID)+"/exec", nil, req, &out, true); err != nil {
		return "", err
	}
	if out.ID == "" {
		return "", newBackendError("exec create returned no ID")
	}
	return out.ID, nil
}

// ExecInspect returns the state of an exec instance.
func (c *Client) ExecInspect(ctx context.Context, execID string) (ExecInspect, error) {
	var out ExecInspect
	err := c.do(ctx, http.MethodGet, "/exec/"+url.PathEscape(execID)+"/json", nil, nil, &out, true)
	return out, err
}

// HijackedConn is the bidirectional stream of a started exec instance. When
// the exec has no TTY the daemon multiplexes stdout and stderr; Read returns
// stdout bytes only and stderr is collected into a bounded buffer.
type HijackedConn struct {
	conn        net.Conn
	r           *bufio.Reader
	tty         bool
	remaining   int
	stderr      bytes.Buffer
	stderrLimit int
	stderrTrunc bool
}

// ExecStart attaches to an exec instance and returns its stream. The
// caller must Close the stream; the daemon ends it when the process exits.
func (c *Client) ExecStart(ctx context.Context, execID string, tty bool) (*HijackedConn, error) {
	dialer := &net.Dialer{Timeout: 10 * time.Second}
	conn, err := dialer.DialContext(ctx, "unix", c.socketPath)
	if err != nil {
		return nil, ops.Wrap(ops.CategoryBackend, err, "dialing docker socket for exec: "+err.Error())
	}
	body, err := json.Marshal(ExecStartRequest{Detach: false, Tty: tty})
	if err != nil {
		_ = conn.Close()
		return nil, ops.Wrap(ops.CategoryInternal, err, "encoding exec start")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.url("/exec/"+url.PathEscape(execID)+"/start", nil, true), bytes.NewReader(body))
	if err != nil {
		_ = conn.Close()
		return nil, ops.Wrap(ops.CategoryInternal, err, "building exec start request")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Connection", "Upgrade")
	req.Header.Set("Upgrade", "tcp")
	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	}
	if err := req.Write(conn); err != nil {
		_ = conn.Close()
		return nil, ops.Wrap(ops.CategoryBackend, err, "sending exec start: "+err.Error())
	}
	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, req)
	if err != nil {
		_ = conn.Close()
		return nil, ops.Wrap(ops.CategoryBackend, err, "reading exec start response: "+err.Error())
	}
	if resp.StatusCode != http.StatusSwitchingProtocols && resp.StatusCode != http.StatusOK {
		mapped := c.mapError(resp)
		_ = resp.Body.Close()
		_ = conn.Close()
		return nil, mapped
	}
	// The response has no body of its own: the raw stream follows on the
	// connection, possibly already partially buffered in br.
	_ = conn.SetDeadline(time.Time{})
	return &HijackedConn{conn: conn, r: br, tty: tty, stderrLimit: 256 << 10}, nil
}

// Read returns stdout bytes (demultiplexed when the exec has no TTY).
func (h *HijackedConn) Read(p []byte) (int, error) {
	if h.tty {
		return h.r.Read(p)
	}
	for h.remaining == 0 {
		var hdr [frameHeader]byte
		if _, err := io.ReadFull(h.r, hdr[:]); err != nil {
			if errors.Is(err, io.ErrUnexpectedEOF) {
				return 0, io.EOF
			}
			return 0, err
		}
		size := int(binary.BigEndian.Uint32(hdr[4:]))
		switch hdr[0] {
		case frameStderr:
			if err := h.collectStderr(size); err != nil {
				return 0, err
			}
		case frameStdout, frameStdin:
			h.remaining = size
		default:
			return 0, newBackendError("exec stream carries an unknown frame type")
		}
	}
	if len(p) > h.remaining {
		p = p[:h.remaining]
	}
	n, err := h.r.Read(p)
	h.remaining -= n
	return n, err
}

// collectStderr stores up to stderrLimit bytes and discards the rest.
func (h *HijackedConn) collectStderr(size int) error {
	room := h.stderrLimit - h.stderr.Len()
	if room < 0 {
		room = 0
	}
	keep := size
	if keep > room {
		keep = room
		h.stderrTrunc = true
	}
	if keep > 0 {
		if _, err := io.CopyN(&h.stderr, h.r, int64(keep)); err != nil {
			return err
		}
	}
	if size > keep {
		if _, err := io.CopyN(io.Discard, h.r, int64(size-keep)); err != nil {
			return err
		}
	}
	return nil
}

// Stderr returns the stderr collected so far (non-TTY only).
func (h *HijackedConn) Stderr() []byte { return h.stderr.Bytes() }

// StderrTruncated reports whether stderr exceeded the buffer.
func (h *HijackedConn) StderrTruncated() bool { return h.stderrTrunc }

// Write sends bytes to the process's stdin.
func (h *HijackedConn) Write(p []byte) (int, error) { return h.conn.Write(p) }

// CloseWrite half-closes the connection so the process sees EOF on stdin.
func (h *HijackedConn) CloseWrite() error {
	if uc, ok := h.conn.(*net.UnixConn); ok {
		return uc.CloseWrite()
	}
	if cw, ok := h.conn.(interface{ CloseWrite() error }); ok {
		return cw.CloseWrite()
	}
	return errors.New("connection does not support half-close")
}

// Close terminates the stream.
func (h *HijackedConn) Close() error { return h.conn.Close() }

// WaitExec polls the exec instance until it has exited and returns its exit
// code. The caller bounds the wait through ctx.
func (c *Client) WaitExec(ctx context.Context, execID string) (int, error) {
	delay := 20 * time.Millisecond
	for {
		insp, err := c.ExecInspect(ctx, execID)
		if err != nil {
			return -1, err
		}
		if !insp.Running && insp.ExitCode != nil {
			return *insp.ExitCode, nil
		}
		select {
		case <-ctx.Done():
			return -1, ops.Wrap(ops.CategoryTimeout, ctx.Err(), "waiting for exec to finish")
		case <-time.After(delay):
		}
		if delay < 500*time.Millisecond {
			delay *= 2
		}
	}
}

// ExecOptions describes one command run to completion.
type ExecOptions struct {
	Cmd         []string
	User        string
	Env         []string
	WorkingDir  string
	Stdin       io.Reader
	Tty         bool
	OutputLimit int64
}

// ExecResult is the captured outcome of ExecRun.
type ExecResult struct {
	ExitCode  int
	Stdout    []byte
	Stderr    []byte
	Truncated bool
}

// ExecRun creates, starts and waits for an exec instance, capturing bounded
// output. It is the building block of the backend's Executor.Exec. ctx
// bounds the whole run: when it ends, the call returns with a timeout error
// even while the process still holds its output open. The daemon has no
// call that stops an exec, so the process itself may keep running.
func (c *Client) ExecRun(ctx context.Context, containerID string, opts ExecOptions) (ExecResult, error) {
	limit := opts.OutputLimit
	if limit <= 0 {
		limit = 4 << 20
	}
	execID, err := c.ExecCreate(ctx, containerID, ExecCreateRequest{
		AttachStdin:  opts.Stdin != nil,
		AttachStdout: true,
		AttachStderr: true,
		Tty:          opts.Tty,
		Env:          opts.Env,
		Cmd:          opts.Cmd,
		User:         opts.User,
		WorkingDir:   opts.WorkingDir,
	})
	if err != nil {
		return ExecResult{}, err
	}
	stream, err := c.ExecStart(ctx, execID, opts.Tty)
	if err != nil {
		return ExecResult{}, err
	}
	defer func() { _ = stream.Close() }()
	// The connection's deadline ends with the start handshake, and nothing
	// else interrupts the reads below; closing the stream when ctx ends is
	// what bounds them (T-0011).
	stopClosing := context.AfterFunc(ctx, func() { _ = stream.Close() })
	defer stopClosing()
	if opts.Stdin != nil {
		go func() {
			_, _ = io.Copy(stream, opts.Stdin)
			_ = stream.CloseWrite()
		}()
	}
	var stdout bytes.Buffer
	truncated := false
	n, err := io.CopyN(&stdout, stream, limit)
	if err == nil && n == limit {
		// More output than we keep: drain so the process can finish.
		truncated = true
		_, err = io.Copy(io.Discard, stream)
	}
	if ctx.Err() != nil {
		return ExecResult{}, ops.Wrap(ops.CategoryTimeout, ctx.Err(), "exec did not finish: "+ctx.Err().Error())
	}
	if err != nil && !errors.Is(err, io.EOF) {
		return ExecResult{}, ops.Wrap(ops.CategoryBackend, err, "reading exec output: "+err.Error())
	}
	code, err := c.WaitExec(ctx, execID)
	if err != nil {
		return ExecResult{}, err
	}
	return ExecResult{ExitCode: code, Stdout: stdout.Bytes(), Stderr: stream.Stderr(), Truncated: truncated || stream.StderrTruncated()}, nil
}

// demuxAll splits a complete multiplexed stream into stdout and stderr.
func demuxAll(r io.Reader) (stdout, stderr []byte, err error) {
	var out, errBuf bytes.Buffer
	br := bufio.NewReader(r)
	for {
		var hdr [frameHeader]byte
		if _, rerr := io.ReadFull(br, hdr[:]); rerr != nil {
			if errors.Is(rerr, io.EOF) || errors.Is(rerr, io.ErrUnexpectedEOF) {
				return out.Bytes(), errBuf.Bytes(), nil
			}
			return nil, nil, rerr
		}
		size := int64(binary.BigEndian.Uint32(hdr[4:]))
		var dst io.Writer
		switch hdr[0] {
		case frameStderr:
			dst = &errBuf
		case frameStdout, frameStdin:
			dst = &out
		default:
			return nil, nil, newBackendError("log stream carries an unknown frame type")
		}
		if _, cerr := io.CopyN(dst, br, size); cerr != nil {
			if errors.Is(cerr, io.EOF) {
				return out.Bytes(), errBuf.Bytes(), nil
			}
			return nil, nil, cerr
		}
	}
}
