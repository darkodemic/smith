package qemu

import (
	"bufio"
	"context"
	"encoding/json"
	"net"
	"time"

	"github.com/darkodemic/smith/internal/ops"
)

// qmpClient is a minimal QEMU Machine Protocol client over the unix socket
// a runtime exposes (ADR-0037 D6): capabilities handshake, one command at a
// time, no events.
type qmpClient struct {
	conn net.Conn
	r    *bufio.Reader
}

// qmpDial connects to the QMP socket and completes the handshake. It fails
// fast when nothing listens, which is how Inspect learns that a runtime is
// not running.
func qmpDial(ctx context.Context, path string) (*qmpClient, error) {
	d := net.Dialer{Timeout: 2 * time.Second}
	conn, err := d.DialContext(ctx, "unix", path)
	if err != nil {
		return nil, ops.Wrap(ops.CategoryBackend, err, "qmp socket "+path+" does not answer")
	}
	c := &qmpClient{conn: conn, r: bufio.NewReader(conn)}
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := c.r.ReadBytes('\n'); err != nil { // the greeting
		_ = conn.Close()
		return nil, ops.Wrap(ops.CategoryBackend, err, "qmp greeting not received")
	}
	if _, err := c.execute("qmp_capabilities"); err != nil {
		_ = conn.Close()
		return nil, err
	}
	return c, nil
}

func (c *qmpClient) Close() error { return c.conn.Close() }

// execute sends one command and returns its "return" value.
func (c *qmpClient) execute(cmd string) (json.RawMessage, error) {
	req := map[string]any{"execute": cmd}
	data, err := json.Marshal(req)
	if err != nil {
		return nil, ops.Wrap(ops.CategoryInternal, err, "qmp request")
	}
	_ = c.conn.SetDeadline(time.Now().Add(10 * time.Second))
	if _, err := c.conn.Write(append(data, '\n')); err != nil {
		return nil, ops.Wrap(ops.CategoryBackend, err, "qmp write failed")
	}
	for {
		line, err := c.r.ReadBytes('\n')
		if err != nil {
			return nil, ops.Wrap(ops.CategoryBackend, err, "qmp read failed")
		}
		var resp struct {
			Return json.RawMessage `json:"return"`
			Error  *struct {
				Class string `json:"class"`
				Desc  string `json:"desc"`
			} `json:"error"`
			Event string `json:"event"`
		}
		if err := json.Unmarshal(line, &resp); err != nil {
			return nil, ops.Wrap(ops.CategoryBackend, err, "qmp answer does not parse")
		}
		if resp.Event != "" {
			continue // asynchronous events are not consumed here
		}
		if resp.Error != nil {
			return nil, ops.Newf(ops.CategoryBackend, "qmp %s: %s: %s", cmd, resp.Error.Class, resp.Error.Desc)
		}
		return resp.Return, nil
	}
}

// status returns QEMU's run state name ("running", "paused", "shutdown",
// "prelaunch", ...).
func (c *qmpClient) status() (string, error) {
	ret, err := c.execute("query-status")
	if err != nil {
		return "", err
	}
	var st struct {
		Status  string `json:"status"`
		Running bool   `json:"running"`
	}
	if err := json.Unmarshal(ret, &st); err != nil {
		return "", ops.Wrap(ops.CategoryBackend, err, "query-status answer does not parse")
	}
	return st.Status, nil
}
