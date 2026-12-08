// Package gatewayprobe asks a gateway which models a key may use: one GET of
// /v1/models with the profile's key, through smithd's own egress token, so
// that `smith auth check --probe` and the model pick of `smith auth add` see
// what the first prompt would see (T-0027). The key travels in the request
// and nowhere else: never in a log, an error or a result.
package gatewayprobe

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/darkodemic/smith/internal/auth"
	"github.com/darkodemic/smith/internal/ops"
)

// Timeout bounds the whole probe, as Claude Code bounds its own model
// discovery (llm-gateway-protocol, read 2026-10-25).
const Timeout = 3 * time.Second

const maxBody = 1 << 20

// Client is the probe's HTTP client. It refuses redirects and every host but
// the base URL's own: smithd's own egress token admits any public host, so
// this check is what keeps the key on the gateway (the rule of the login
// client and the image refresh).
type Client struct {
	http          *http.Client
	userAgent     string
	allowInsecure bool
	now           func() time.Time
}

// New returns a client that goes through proxy, smithd's own egress token
// (nil connects directly, which only tests do). allowInsecure permits
// http:// on loopback for test fixtures, like the service's option.
func New(proxy *url.URL, userAgent string, allowInsecure bool) *Client {
	t := &http.Transport{
		Proxy:                 http.ProxyURL(proxy),
		DialContext:           (&net.Dialer{Timeout: Timeout}).DialContext,
		TLSHandshakeTimeout:   Timeout,
		ResponseHeaderTimeout: Timeout,
		IdleConnTimeout:       30 * time.Second,
		MaxIdleConnsPerHost:   1,
		ForceAttemptHTTP2:     true,
	}
	if proxy == nil {
		t.Proxy = nil
	}
	return NewWith(t, userAgent, allowInsecure)
}

// NewWith is New with another transport, for tests.
func NewWith(transport http.RoundTripper, userAgent string, allowInsecure bool) *Client {
	return &Client{
		http: &http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error {
			return errors.New("the gateway redirected the request, which the probe refuses")
		}},
		userAgent:     userAgent,
		allowInsecure: allowInsecure,
		now:           time.Now,
	}
}

// Models implements auth.GatewayProber: GET {base}/v1/models?limit=1000
// ({base}/models when the base URL already ends in /v1) with the key as a
// bearer token, the way a launch sends it. A 2xx answer carries
// the model ids; any other status is returned as the status with no models,
// so the caller tells 401 from 403. A failure to reach the gateway at all
// is an error with auth.CodeGatewayUnreachable.
func (c *Client) Models(ctx context.Context, baseURL, key string) (*auth.GatewayModels, error) {
	u, err := auth.ValidateGatewayURL(baseURL, c.allowInsecure)
	if err != nil {
		return nil, err
	}
	// An openai-responses route names its base URL with the version
	// segment Codex appends paths to (https://api.openai.com/v1), an
	// anthropic-messages route without it; the model list is /v1/models
	// either way.
	u.Path = strings.TrimSuffix(u.Path, "/")
	if !strings.HasSuffix(u.Path, "/v1") {
		u.Path += "/v1"
	}
	u.Path += "/models"
	u.RawQuery = "limit=1000"
	ctx, cancel := context.WithTimeout(ctx, Timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, ops.Wrap(ops.CategoryInternal, err, "cannot build the probe request")
	}
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("anthropic-version", "2023-06-01")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", c.userAgent)
	started := c.now()
	res, err := c.http.Do(req)
	if err != nil {
		return nil, ops.Wrap(ops.CategoryBackend, redact(err, key), "the gateway at "+u.Host+" cannot be reached").WithCode(auth.CodeGatewayUnreachable).
			WithRemediation("check the base URL, DNS and TLS of the gateway and that smith-egress admits it; the probe allows " + Timeout.String() + " and no redirect")
	}
	defer func() { _ = res.Body.Close() }()
	out := &auth.GatewayModels{Status: res.StatusCode, Elapsed: c.now().Sub(started)}
	body, _ := io.ReadAll(io.LimitReader(res.Body, maxBody))
	if res.StatusCode < 200 || res.StatusCode > 299 {
		return out, nil
	}
	var doc struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &doc); err != nil {
		return nil, ops.New(ops.CategoryBackend, fmt.Sprintf("the gateway answered %d with a body that is not a model list", res.StatusCode)).WithCode(auth.CodeGatewayUnreachable)
	}
	for _, m := range doc.Data {
		if m.ID != "" {
			out.Models = append(out.Models, m.ID)
		}
	}
	return out, nil
}

// redact makes sure a transport error never carries the key: Go's errors
// name the URL, never a header, but the rule costs nothing.
func redact(err error, key string) error {
	msg := err.Error()
	if key != "" && strings.Contains(msg, key) {
		msg = strings.ReplaceAll(msg, key, "***")
	}
	return errors.New(msg)
}
