// Package engine is a minimal Docker Engine API client. It speaks HTTP over a
// Unix socket only, negotiates the API version explicitly and never consults
// DOCKER_HOST, DOCKER_CONTEXT or the user's Docker configuration. It covers
// exactly the operations the Smith backend needs; it is not a general SDK.
package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/darkodemic/smith/internal/ops"
)

const (
	// MaxSupportedAPIVersion is the newest API version this client is written
	// against. Negotiation never goes above it.
	MaxSupportedAPIVersion = "1.51"
	// MinRequiredAPIVersion is the oldest API version whose semantics this
	// client relies on (Docker 25 and later).
	MinRequiredAPIVersion = "1.44"

	defaultTimeout = 60 * time.Second
	defaultMaxBody = 16 << 20
)

// Client talks to one daemon over one Unix socket.
type Client struct {
	socketPath string
	http       *http.Client
	// apiVersion is written by Negotiate and read by every request; the
	// backend probes on every create and start, so two operations on
	// different sandboxes negotiate concurrently.
	apiVersion atomic.Pointer[string]
	timeout    time.Duration
	maxBody    int64
}

// Option configures a Client.
type Option func(*Client)

// WithTimeout sets the default per-request timeout applied when the caller's
// context has no deadline. Streaming calls ignore it.
func WithTimeout(d time.Duration) Option { return func(c *Client) { c.timeout = d } }

// WithMaxBody bounds the size of any JSON response body the client decodes.
func WithMaxBody(n int64) Option { return func(c *Client) { c.maxBody = n } }

// New creates a client for a unix:// endpoint. Any other scheme is refused:
// TCP daemons are outside the trust model of this tool.
func New(endpoint string, opts ...Option) (*Client, error) {
	path, err := SocketPath(endpoint)
	if err != nil {
		return nil, err
	}
	c := &Client{socketPath: path, timeout: defaultTimeout, maxBody: defaultMaxBody}
	for _, o := range opts {
		o(c)
	}
	dialer := &net.Dialer{Timeout: 10 * time.Second}
	c.http = &http.Client{
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return dialer.DialContext(ctx, "unix", path)
			},
			MaxIdleConns:          4,
			IdleConnTimeout:       30 * time.Second,
			ResponseHeaderTimeout: 0,
			DisableCompression:    true,
		},
	}
	return c, nil
}

// SocketPath extracts the absolute socket path from a unix:// endpoint.
func SocketPath(endpoint string) (string, error) {
	const prefix = "unix://"
	if !strings.HasPrefix(endpoint, prefix) {
		return "", ops.Newf(ops.CategoryPolicy, "docker endpoint %q is not a unix:// socket; only local Unix sockets are supported", endpoint)
	}
	path := strings.TrimPrefix(endpoint, prefix)
	if !strings.HasPrefix(path, "/") || strings.Contains(path, "\x00") {
		return "", ops.Newf(ops.CategoryInvalidInput, "docker endpoint %q must carry an absolute socket path", endpoint)
	}
	return path, nil
}

// SocketPath returns the socket this client dials.
func (c *Client) SocketPath() string { return c.socketPath }

// APIVersion returns the negotiated version, or "" before Negotiate.
func (c *Client) APIVersion() string {
	if v := c.apiVersion.Load(); v != nil {
		return *v
	}
	return ""
}

// Negotiate reads the daemon's API version and pins the client to the
// highest version both sides support. It fails when the daemon is too old.
func (c *Client) Negotiate(ctx context.Context) (Version, error) {
	var v Version
	if err := c.do(ctx, http.MethodGet, "/version", nil, nil, &v, false); err != nil {
		return v, err
	}
	if v.APIVersion == "" {
		return v, ops.New(ops.CategoryBackend, "daemon did not report an API version")
	}
	if compareVersions(v.APIVersion, MinRequiredAPIVersion) < 0 {
		return v, ops.Newf(ops.CategoryUnsupported, "daemon API %s is older than the minimum %s", v.APIVersion, MinRequiredAPIVersion)
	}
	pinned := v.APIVersion
	if compareVersions(v.APIVersion, MaxSupportedAPIVersion) > 0 {
		pinned = MaxSupportedAPIVersion
	}
	c.apiVersion.Store(&pinned)
	return v, nil
}

// compareVersions compares dotted numeric versions such as "1.51" and "1.44".
func compareVersions(a, b string) int {
	as, bs := strings.Split(a, "."), strings.Split(b, ".")
	for i := 0; i < len(as) || i < len(bs); i++ {
		var ai, bi int
		if i < len(as) {
			ai, _ = strconv.Atoi(as[i])
		}
		if i < len(bs) {
			bi, _ = strconv.Atoi(bs[i])
		}
		if ai != bi {
			if ai < bi {
				return -1
			}
			return 1
		}
	}
	return 0
}

// Info returns daemon information.
func (c *Client) Info(ctx context.Context) (Info, error) {
	var info Info
	err := c.do(ctx, http.MethodGet, "/info", nil, nil, &info, true)
	return info, err
}

// Ping checks that the daemon answers.
func (c *Client) Ping(ctx context.Context) error {
	resp, err := c.doRaw(ctx, http.MethodHead, "/_ping", nil, nil, "", true)
	if err != nil {
		return err
	}
	_ = resp.Body.Close()
	return nil
}

// url builds the request URL. The host is a placeholder required by
// net/http; the transport ignores it and dials the socket.
func (c *Client) url(path string, query url.Values, versioned bool) string {
	var b strings.Builder
	b.WriteString("http://docker")
	if v := c.APIVersion(); versioned && v != "" {
		b.WriteString("/v")
		b.WriteString(v)
	}
	b.WriteString(path)
	if len(query) > 0 {
		b.WriteString("?")
		b.WriteString(query.Encode())
	}
	return b.String()
}

// withDeadline applies the default timeout when the context has none.
func (c *Client) withDeadline(ctx context.Context) (context.Context, context.CancelFunc) {
	if _, ok := ctx.Deadline(); ok || c.timeout <= 0 {
		return ctx, func() {}
	}
	return context.WithTimeout(ctx, c.timeout)
}

// doRaw performs a request and returns the response after mapping error
// statuses. The caller owns the body.
func (c *Client) doRaw(ctx context.Context, method, path string, query url.Values, body io.Reader, contentType string, versioned bool) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, c.url(path, query, versioned), body)
	if err != nil {
		return nil, ops.Wrap(ops.CategoryInternal, err, "building docker request")
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, ops.Wrap(ops.CategoryBackend, err, fmt.Sprintf("docker daemon at %s unreachable: %v", c.socketPath, err)).
			WithRemediation("check that the rootless docker user service is running")
	}
	if resp.StatusCode >= 400 {
		defer func() { _ = resp.Body.Close() }()
		return nil, c.mapError(resp)
	}
	return resp, nil
}

// do performs a JSON request/response round trip with a bounded body.
func (c *Client) do(ctx context.Context, method, path string, query url.Values, in, out any, versioned bool) error {
	ctx, cancel := c.withDeadline(ctx)
	defer cancel()
	var body io.Reader
	contentType := ""
	if in != nil {
		data, err := json.Marshal(in)
		if err != nil {
			return ops.Wrap(ops.CategoryInternal, err, "encoding docker request")
		}
		body = bytes.NewReader(data)
		contentType = "application/json"
	}
	resp, err := c.doRaw(ctx, method, path, query, body, contentType, versioned)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if out == nil {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, c.maxBody))
		return nil
	}
	dec := json.NewDecoder(io.LimitReader(resp.Body, c.maxBody))
	if err := dec.Decode(out); err != nil {
		return ops.Wrap(ops.CategoryBackend, err, "decoding docker response for "+path)
	}
	return nil
}

// apiMessage is the daemon's JSON error body.
type apiMessage struct {
	Message string `json:"message"`
}

// mapError converts an HTTP error status into a categorized error.
func (c *Client) mapError(resp *http.Response) error {
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	var m apiMessage
	msg := strings.TrimSpace(string(data))
	if json.Unmarshal(data, &m) == nil && m.Message != "" {
		msg = m.Message
	}
	if msg == "" {
		msg = resp.Status
	}
	var cat ops.Category
	switch {
	case resp.StatusCode == http.StatusNotFound:
		cat = ops.CategoryNotFound
	case resp.StatusCode == http.StatusConflict:
		cat = ops.CategoryConflict
	case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
		cat = ops.CategoryUnauthorized
	case resp.StatusCode == http.StatusBadRequest || resp.StatusCode == http.StatusNotModified:
		cat = ops.CategoryInvalidInput
	case resp.StatusCode >= 500:
		cat = ops.CategoryBackend
	default:
		cat = ops.CategoryBackend
	}
	return &APIError{StatusCode: resp.StatusCode, Err: ops.Newf(cat, "docker API %d: %s", resp.StatusCode, msg)}
}

// APIError carries the HTTP status alongside the categorized error.
type APIError struct {
	StatusCode int
	Err        *ops.Error
}

func (e *APIError) Error() string { return e.Err.Error() }

// Unwrap exposes the categorized error.
func (e *APIError) Unwrap() error { return e.Err }

// IsNotFound reports whether err is a 404 from the daemon.
func IsNotFound(err error) bool {
	return ops.CategoryOf(err) == ops.CategoryNotFound
}

// IsConflict reports whether err is a 409 from the daemon.
func IsConflict(err error) bool {
	return ops.CategoryOf(err) == ops.CategoryConflict
}

// filtersQuery encodes a label filter as the daemon expects.
func filtersQuery(labels map[string]string) url.Values {
	f := map[string][]string{}
	for k, v := range labels {
		if v == "" {
			f["label"] = append(f["label"], k)
		} else {
			f["label"] = append(f["label"], k+"="+v)
		}
	}
	data, _ := json.Marshal(f)
	return url.Values{"filters": {string(data)}}
}
