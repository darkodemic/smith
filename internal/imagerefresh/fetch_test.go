package imagerefresh

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// upstream fakes the refresh's sources: one plain HTTP server that answers
// by the original host and path, behind a fetcher whose transport sends
// every request there. The fetcher still sees the real https URLs, so its
// host and scheme checks are what the tests exercise.
type upstream struct {
	t      *testing.T
	srv    *httptest.Server
	routes map[string]http.HandlerFunc
	hits   map[string]int
}

func newUpstream(t *testing.T) *upstream {
	t.Helper()
	u := &upstream{t: t, routes: map[string]http.HandlerFunc{}, hits: map[string]int{}}
	u.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := r.Host + r.URL.RequestURI()
		u.hits[key]++
		h, ok := u.routes[key]
		if !ok {
			http.NotFound(w, r)
			return
		}
		h(w, r)
	}))
	t.Cleanup(u.srv.Close)
	return u
}

// serve answers GET rawURL with body.
func (u *upstream) serve(rawURL string, body []byte) {
	p, err := url.Parse(rawURL)
	if err != nil {
		u.t.Fatal(err)
	}
	u.routes[p.Host+p.RequestURI()] = func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(body) }
}

// redirect answers GET rawURL with a 302 to target.
func (u *upstream) redirect(rawURL, target string) {
	p, err := url.Parse(rawURL)
	if err != nil {
		u.t.Fatal(err)
	}
	u.routes[p.Host+p.RequestURI()] = func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, target, http.StatusFound) }
}

func (u *upstream) fetcher() *Fetcher {
	target, err := url.Parse(u.srv.URL)
	if err != nil {
		u.t.Fatal(err)
	}
	return newFetcher(nil, AllowedHosts, routeTransport{target: target})
}

type routeTransport struct{ target *url.URL }

func (rt routeTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	r := req.Clone(req.Context())
	r.Host = req.URL.Host
	r.URL.Scheme, r.URL.Host = rt.target.Scheme, rt.target.Host
	return http.DefaultTransport.RoundTrip(r)
}

func sha256Hex(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

func TestFetcherStaysOnTheOfficialSources(t *testing.T) {
	u := newUpstream(t)
	u.serve("https://herdr.dev/latest.json", []byte(`{}`))
	u.redirect("https://github.com/x/releases/download/v1/a", "https://release-assets.githubusercontent.com/a")
	u.serve("https://release-assets.githubusercontent.com/a", []byte("asset"))
	u.redirect("https://github.com/x/releases/download/v1/evil", "https://evil.example/a")
	f := u.fetcher()
	ctx := context.Background()
	if _, err := f.Bytes(ctx, "https://herdr.dev/latest.json", nil); err != nil {
		t.Fatalf("allowed host: %v", err)
	}
	if b, err := f.Bytes(ctx, "https://github.com/x/releases/download/v1/a", nil); err != nil || string(b) != "asset" {
		t.Fatalf("redirect between allowed hosts: %q %v", b, err)
	}
	for _, bad := range []string{"http://herdr.dev/latest.json", "https://evil.example/a", "https://github.com/x/releases/download/v1/evil"} {
		if _, err := f.Bytes(ctx, bad, nil); err == nil || !strings.Contains(err.Error(), "refus") {
			t.Errorf("%s: want a refusal, got %v", bad, err)
		}
	}
	if u.hits["evil.example/a"] != 0 {
		t.Fatal("a refused redirect must not be followed")
	}
}

func TestDownloadKeepsOnlyAMatchingFile(t *testing.T) {
	u := newUpstream(t)
	body := []byte("binary contents")
	u.serve("https://downloads.claude.ai/claude-code-releases/9.9.9/linux-x64/claude", body)
	f := u.fetcher()
	dir := t.TempDir()
	dest := filepath.Join(dir, "claude")
	url := "https://downloads.claude.ai/claude-code-releases/9.9.9/linux-x64/claude"
	if _, err := f.Download(context.Background(), url, dest, strings.Repeat("0", 64)); err == nil {
		t.Fatal("a wrong SHA-256 must fail")
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Fatalf("a refused download must leave nothing behind: %v", entries)
	}
	sum, err := f.Download(context.Background(), url, dest, sha256Hex(body))
	if err != nil || sum != sha256Hex(body) {
		t.Fatalf("download = %s %v", sum, err)
	}
	if got, _ := os.ReadFile(dest); string(got) != string(body) {
		t.Fatalf("file = %q", got)
	}
}

func TestBytesRefusesAnOversizedDocument(t *testing.T) {
	u := newUpstream(t)
	u.serve("https://herdr.dev/latest.json", make([]byte, maxMetadataBytes+1))
	if _, err := u.fetcher().Bytes(context.Background(), "https://herdr.dev/latest.json", nil); err == nil {
		t.Fatal("an oversized document must be refused")
	}
}
