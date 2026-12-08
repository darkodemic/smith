package egress

import (
	"bufio"
	"encoding/base64"
	"errors"
	"io"
	"strings"
	"testing"
)

func parse(t *testing.T, raw string) (*Request, error) {
	t.Helper()
	return ReadRequest(bufio.NewReader(strings.NewReader(raw)))
}

func TestReadRequestConnect(t *testing.T) {
	req, err := parse(t, "CONNECT api.example.com:443 HTTP/1.1\r\nHost: api.example.com:443\r\nProxy-Authorization: Basic abc\r\n\r\n")
	if err != nil {
		t.Fatal(err)
	}
	if req.Method != "CONNECT" || req.Target != "api.example.com:443" || req.Proto != "HTTP/1.1" {
		t.Fatalf("req = %+v", req)
	}
	if v, ok := req.Get("proxy-authorization"); !ok || v != "Basic abc" {
		t.Fatalf("Get = %q,%v", v, ok)
	}
	if _, err := parse(t, "CONNECT a.b:443 HTTP/1.0\n\n"); err != nil {
		t.Fatalf("bare LF and HTTP/1.0 must parse: %v", err)
	}
}

func TestReadRequestRejections(t *testing.T) {
	cases := map[string]struct {
		raw    string
		status int
		reason string
	}{
		"empty line":    {"\r\n", 400, "empty_request_line"},
		"two parts":     {"CONNECT a.b:443\r\n\r\n", 400, "malformed_request_line"},
		"lowercase":     {"connect a.b:443 HTTP/1.1\r\n\r\n", 400, "malformed_method"},
		"http2":         {"CONNECT a.b:443 HTTP/2\r\n\r\n", 400, "unsupported_protocol"},
		"long line":     {"CONNECT " + strings.Repeat("a", 2000) + ":443 HTTP/1.1\r\n\r\n", 431, "request_line_too_long"},
		"nul":           {"CONNECT a.b:443 HTTP/1.1\r\nX: \x00\r\n\r\n", 400, "nul_byte"},
		"fold":          {"CONNECT a.b:443 HTTP/1.1\r\nX: a\r\n b\r\n\r\n", 400, "obsolete_line_folding"},
		"no name":       {"CONNECT a.b:443 HTTP/1.1\r\n: v\r\n\r\n", 400, "malformed_header"},
		"bad name":      {"CONNECT a.b:443 HTTP/1.1\r\nX Y: v\r\n\r\n", 400, "malformed_header"},
		"ctrl value":    {"CONNECT a.b:443 HTTP/1.1\r\nX: a\x01b\r\n\r\n", 400, "malformed_header"},
		"too many":      {"CONNECT a.b:443 HTTP/1.1\r\n" + strings.Repeat("X: y\r\n", 65) + "\r\n", 431, "too_many_headers"},
		"headers large": {"CONNECT a.b:443 HTTP/1.1\r\nX: " + strings.Repeat("y", 9000) + "\r\n\r\n", 431, "headers_too_large"},
		"truncated":     {"CONNECT a.b:443 HTTP/1.1\r\nX: y", 400, "truncated"},
		"tab in target": {"CONNECT a.b:443\tHTTP/1.1 HTTP/1.1\r\n\r\n", 400, "malformed_target"},
	}
	for name, c := range cases {
		_, err := parse(t, c.raw)
		var pe *ParseError
		if !errors.As(err, &pe) {
			t.Errorf("%s: expected ParseError, got %v", name, err)
			continue
		}
		if pe.Status != c.status || pe.Reason != c.reason {
			t.Errorf("%s: got %d %s, want %d %s", name, pe.Status, pe.Reason, c.status, c.reason)
		}
	}
	if _, err := parse(t, ""); !errors.Is(err, io.EOF) {
		t.Fatalf("empty input must surface as io.EOF, got %v", err)
	}
}

func TestParseAuthority(t *testing.T) {
	host, port, err := ParseAuthority("API.Example.com.:443")
	if err != nil || host != "api.example.com" || port != 443 {
		t.Fatalf("ParseAuthority = %q %d %v", host, port, err)
	}
	host, port, err = ParseAuthority("[::1]:22")
	if err != nil || host != "::1" || port != 22 {
		t.Fatalf("ParseAuthority ipv6 = %q %d %v", host, port, err)
	}
	for _, bad := range []string{"example.com", ":443", "example.com:0", "example.com:65536", "example.com:x", "a:b:443"} {
		if _, _, err := ParseAuthority(bad); err == nil {
			t.Errorf("ParseAuthority(%q) should fail", bad)
		}
	}
}

func TestParseBasicProxyAuth(t *testing.T) {
	good := base64.StdEncoding.EncodeToString([]byte("sandbox:tok-1234"))
	if tok, ok := ParseBasicProxyAuth("Basic " + good); !ok || tok != "tok-1234" {
		t.Fatalf("got %q %v", tok, ok)
	}
	if tok, ok := ParseBasicProxyAuth("basic " + good); !ok || tok != "tok-1234" {
		t.Fatalf("scheme must be case-insensitive: %q %v", tok, ok)
	}
	for _, bad := range []string{"", "Bearer x", "Basic", "Basic !!!", "Basic " + base64.StdEncoding.EncodeToString([]byte("admin:tok")), "Basic " + base64.StdEncoding.EncodeToString([]byte("sandbox:")), "Basic " + base64.StdEncoding.EncodeToString([]byte("nocolon"))} {
		if _, ok := ParseBasicProxyAuth(bad); ok {
			t.Errorf("ParseBasicProxyAuth(%q) should fail", bad)
		}
	}
}

func FuzzReadRequest(f *testing.F) {
	seeds := []string{
		"CONNECT a.b:443 HTTP/1.1\r\n\r\n",
		"GET / HTTP/1.1\r\nHost: x\r\n\r\n",
		"CONNECT [::1]:443 HTTP/1.0\nProxy-Authorization: Basic YQ==\n\n",
		"\r\n", "", "CONNECT", strings.Repeat("A", 1100),
		"CONNECT a.b:443 HTTP/1.1\r\n" + strings.Repeat("X: y\r\n", 70) + "\r\n",
	}
	for _, s := range seeds {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		req, err := ReadRequest(bufio.NewReader(strings.NewReader(string(data))))
		if err == nil {
			if req == nil || req.Method == "" || req.Target == "" || len(req.Headers) > MaxHeaderCount {
				t.Fatalf("accepted request violates invariants: %+v", req)
			}
			for _, h := range req.Headers {
				if !isToken(h.Name) {
					t.Fatalf("accepted header with non-token name %q", h.Name)
				}
			}
			if _, _, err := ParseAuthority(req.Target); err == nil && req.Method == "CONNECT" {
				_ = err
			}
		}
	})
}
