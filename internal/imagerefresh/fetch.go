package imagerefresh

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/darkodemic/smith/internal/ops"
)

// AllowedHosts are the only hosts a refresh talks to (ADR-0027 D3), for the
// first request and for every redirect. The egress proxy admits any public
// host for the refresh's own token, so this list is what keeps the refresh
// on the official sources.
var AllowedHosts = []string{
	"downloads.claude.ai",
	"api.github.com",
	"github.com",
	"release-assets.githubusercontent.com",
	"objects.githubusercontent.com",
	"herdr.dev",
	"releases.herdr.dev",
	"tuf-repo-cdn.sigstore.dev",
}

// Size limits: metadata is small, binaries are a few hundred MB today.
const (
	maxMetadataBytes = 4 << 20
	maxBinaryBytes   = 1 << 30
)

// Fetcher performs the refresh's HTTP requests through one client that
// refuses every host outside AllowedHosts and every non-HTTPS URL.
type Fetcher struct {
	client  *http.Client
	allowed map[string]bool
}

// NewFetcher returns a fetcher that goes through proxy (nil for a direct
// connection, which only tests use).
func NewFetcher(proxy *url.URL) *Fetcher {
	return newFetcher(proxy, AllowedHosts, nil)
}

func newFetcher(proxy *url.URL, hosts []string, base http.RoundTripper) *Fetcher {
	f := &Fetcher{allowed: map[string]bool{}}
	for _, h := range hosts {
		f.allowed[h] = true
	}
	transport := base
	if transport == nil {
		t := &http.Transport{
			Proxy:                 http.ProxyURL(proxy),
			DialContext:           (&net.Dialer{Timeout: 30 * time.Second}).DialContext,
			TLSHandshakeTimeout:   15 * time.Second,
			ResponseHeaderTimeout: 60 * time.Second,
			IdleConnTimeout:       90 * time.Second,
			MaxIdleConnsPerHost:   2,
			ForceAttemptHTTP2:     true,
		}
		if proxy == nil {
			t.Proxy = nil
		}
		transport = t
	}
	f.client = &http.Client{
		Transport: transport,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return errors.New("too many redirects")
			}
			return f.check(req.URL)
		},
	}
	return f
}

// Client is the restricted client, for libraries that take one (the
// sigstore TUF fetcher).
func (f *Fetcher) Client() *http.Client { return f.client }

func (f *Fetcher) check(u *url.URL) error {
	if u.Scheme != "https" {
		return fmt.Errorf("refusing %s: the image refresh uses HTTPS only", u.Redacted())
	}
	if !f.allowed[strings.ToLower(u.Hostname())] {
		return fmt.Errorf("refusing %s: %s is not one of the image refresh's sources", u.Redacted(), u.Hostname())
	}
	return nil
}

func (f *Fetcher) get(ctx context.Context, rawURL string, header map[string]string) (*http.Response, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, ops.Wrap(ops.CategoryInvalidInput, err, "bad URL "+rawURL)
	}
	if err := f.check(u); err != nil {
		return nil, ops.Wrap(ops.CategoryPrecondition, err, "image refresh source refused")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "smith-image-refresh")
	for k, v := range header {
		req.Header.Set(k, v)
	}
	resp, err := f.client.Do(req)
	if err != nil {
		// A *url.Error repeats the URL; its cause is what the operator needs.
		cause := err
		if inner := errors.Unwrap(err); inner != nil {
			cause = inner
		}
		return nil, ops.Wrap(ops.CategoryBackend, err, "fetching "+u.Redacted()+": "+cause.Error())
	}
	if resp.StatusCode != http.StatusOK {
		_ = resp.Body.Close()
		return nil, ops.Newf(ops.CategoryBackend, "fetching %s: %s", u.Redacted(), resp.Status)
	}
	return resp, nil
}

// Bytes fetches a small document whole.
func (f *Fetcher) Bytes(ctx context.Context, rawURL string, header map[string]string) ([]byte, error) {
	resp, err := f.get(ctx, rawURL, header)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	return readMetadata(resp.Body, rawURL)
}

func readMetadata(body io.Reader, rawURL string) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(body, maxMetadataBytes+1))
	if err != nil {
		return nil, ops.Wrap(ops.CategoryBackend, err, "reading "+rawURL)
	}
	if len(data) > maxMetadataBytes {
		return nil, ops.Newf(ops.CategoryBackend, "%s is larger than %d bytes", rawURL, maxMetadataBytes)
	}
	return data, nil
}

// BytesModified fetches a small document whole, with the time its server
// says it last changed (the Last-Modified header); the time is zero when
// the server names none.
func (f *Fetcher) BytesModified(ctx context.Context, rawURL string, header map[string]string) ([]byte, time.Time, error) {
	resp, err := f.get(ctx, rawURL, header)
	if err != nil {
		return nil, time.Time{}, err
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := readMetadata(resp.Body, rawURL)
	if err != nil {
		return nil, time.Time{}, err
	}
	modified, _ := http.ParseTime(resp.Header.Get("Last-Modified"))
	return data, modified, nil
}

// JSON fetches and decodes a small JSON document.
func (f *Fetcher) JSON(ctx context.Context, rawURL string, header map[string]string, into any) error {
	data, err := f.Bytes(ctx, rawURL, header)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(data, into); err != nil {
		return ops.Wrap(ops.CategoryBackend, err, rawURL+" is not the JSON the refresh expects")
	}
	return nil
}

// Download streams rawURL into dest (never into memory: smithd runs under
// MemoryMax) and returns the SHA-256 of what it wrote. The file appears at
// dest only when the whole body arrived and wantSHA256, when given, matches.
func (f *Fetcher) Download(ctx context.Context, rawURL, dest, wantSHA256 string) (string, error) {
	resp, err := f.get(ctx, rawURL, nil)
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()
	if err := os.MkdirAll(filepath.Dir(dest), 0o750); err != nil {
		return "", ops.Wrap(ops.CategoryBackend, err, "cannot create "+filepath.Dir(dest))
	}
	tmp, err := os.CreateTemp(filepath.Dir(dest), ".download-*")
	if err != nil {
		return "", ops.Wrap(ops.CategoryBackend, err, "cannot create a download file")
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(tmp, h), io.LimitReader(resp.Body, maxBinaryBytes+1))
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return "", ops.Wrap(ops.CategoryBackend, err, "downloading "+rawURL)
	}
	if n > maxBinaryBytes {
		return "", ops.Newf(ops.CategoryBackend, "%s is larger than %d bytes", rawURL, int64(maxBinaryBytes))
	}
	sum := hex.EncodeToString(h.Sum(nil))
	if wantSHA256 != "" && !strings.EqualFold(sum, wantSHA256) {
		return "", ops.Newf(ops.CategoryPrecondition, "%s has SHA-256 %s, the source says %s", rawURL, sum, wantSHA256)
	}
	if err := os.Rename(tmp.Name(), dest); err != nil {
		return "", ops.Wrap(ops.CategoryBackend, err, "cannot keep the download")
	}
	return sum, nil
}
