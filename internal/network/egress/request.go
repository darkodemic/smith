package egress

import (
	"bufio"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
)

// Hard limits on what the proxy is willing to parse from a client.
const (
	MaxRequestLineBytes = 1024
	MaxHeaderBytes      = 8192
	MaxHeaderCount      = 64
)

// Header is one raw header field.
type Header struct {
	Name  string
	Value string
}

// Request is a parsed HTTP/1.x request head. Bodies are never read: CONNECT
// has none and every other method is rejected before a body could matter.
type Request struct {
	Method  string
	Target  string
	Proto   string
	Headers []Header
}

// Get returns the first header with the given name, case-insensitively.
func (r *Request) Get(name string) (string, bool) {
	for _, h := range r.Headers {
		if strings.EqualFold(h.Name, name) {
			return h.Value, true
		}
	}
	return "", false
}

// ParseError describes a malformed request and the HTTP status to answer.
type ParseError struct {
	Status int
	Reason string
	Msg    string
}

func (e *ParseError) Error() string { return fmt.Sprintf("%d %s: %s", e.Status, e.Reason, e.Msg) }

func badRequest(reason, msg string) *ParseError {
	return &ParseError{Status: 400, Reason: reason, Msg: msg}
}
func tooLarge(reason, msg string) *ParseError {
	return &ParseError{Status: 431, Reason: reason, Msg: msg}
}

// ReadRequest reads a request head with strict limits. It never panics on
// arbitrary input and returns a ParseError for anything malformed.
func ReadRequest(br *bufio.Reader) (*Request, error) {
	line, err := readLine(br, MaxRequestLineBytes)
	if err != nil {
		if errors.Is(err, errLineTooLong) {
			return nil, tooLarge("request_line_too_long", "request line exceeds limit")
		}
		return nil, err
	}
	if len(line) == 0 {
		return nil, badRequest("empty_request_line", "empty request line")
	}
	parts := strings.Split(line, " ")
	if len(parts) != 3 {
		return nil, badRequest("malformed_request_line", "request line must be METHOD TARGET PROTO")
	}
	method, target, proto := parts[0], parts[1], parts[2]
	if !isToken(method) || method != strings.ToUpper(method) {
		return nil, badRequest("malformed_method", "method is not a valid token")
	}
	if target == "" || strings.ContainsAny(target, " \t") {
		return nil, badRequest("malformed_target", "target is empty or contains whitespace")
	}
	if proto != "HTTP/1.1" && proto != "HTTP/1.0" {
		return nil, badRequest("unsupported_protocol", "only HTTP/1.0 and HTTP/1.1 are accepted")
	}
	req := &Request{Method: method, Target: target, Proto: proto}
	total := 0
	for {
		hl, err := readLine(br, MaxHeaderBytes-total)
		if err != nil {
			if errors.Is(err, errLineTooLong) {
				return nil, tooLarge("headers_too_large", "headers exceed limit")
			}
			return nil, err
		}
		if hl == "" {
			return req, nil
		}
		total += len(hl) + 2
		if total > MaxHeaderBytes {
			return nil, tooLarge("headers_too_large", "headers exceed limit")
		}
		if len(req.Headers) >= MaxHeaderCount {
			return nil, tooLarge("too_many_headers", "header count exceeds limit")
		}
		if hl[0] == ' ' || hl[0] == '\t' {
			return nil, badRequest("obsolete_line_folding", "header line folding is not accepted")
		}
		colon := strings.IndexByte(hl, ':')
		if colon <= 0 {
			return nil, badRequest("malformed_header", "header field has no name")
		}
		name := hl[:colon]
		if !isToken(name) {
			return nil, badRequest("malformed_header", "header name is not a valid token")
		}
		value := strings.Trim(hl[colon+1:], " \t")
		for i := 0; i < len(value); i++ {
			if c := value[i]; c < 0x20 && c != '\t' || c == 0x7f {
				return nil, badRequest("malformed_header", "header value contains a control character")
			}
		}
		req.Headers = append(req.Headers, Header{Name: name, Value: value})
	}
}

var errLineTooLong = errors.New("line too long")

// readLine reads one line terminated by LF or CRLF, rejecting lines longer
// than limit bytes (excluding the terminator) and any NUL byte.
func readLine(br *bufio.Reader, limit int) (string, error) {
	if limit < 0 {
		limit = 0
	}
	buf := make([]byte, 0, min(limit, 256)+2)
	for {
		b, err := br.ReadByte()
		if err != nil {
			if err == io.EOF && len(buf) > 0 {
				return "", badRequest("truncated", "request ended mid-line")
			}
			return "", err
		}
		if b == '\n' {
			break
		}
		if b == 0 {
			return "", badRequest("nul_byte", "NUL byte in request")
		}
		if len(buf) >= limit {
			return "", errLineTooLong
		}
		buf = append(buf, b)
	}
	if n := len(buf); n > 0 && buf[n-1] == '\r' {
		buf = buf[:n-1]
	}
	return string(buf), nil
}

// isToken reports whether s is a non-empty RFC 7230 token.
func isToken(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		case strings.IndexByte("!#$%&'*+-.^_`|~", c) >= 0:
		default:
			return false
		}
	}
	return true
}

// ParseAuthority splits a CONNECT target into host and port. The host is
// returned normalized but not yet classified; callers decide whether IP
// literals are acceptable.
func ParseAuthority(target string) (string, int, error) {
	host, portStr, err := net.SplitHostPort(target)
	if err != nil {
		return "", 0, badRequest("malformed_authority", "CONNECT target must be host:port")
	}
	if host == "" {
		return "", 0, badRequest("malformed_authority", "CONNECT target has an empty host")
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port < 1 || port > 65535 {
		return "", 0, badRequest("malformed_authority", "CONNECT target port is invalid")
	}
	return NormalizeHostname(host), port, nil
}

// ParseBasicProxyAuth extracts the sandbox token from a
// "Proxy-Authorization: Basic ..." value whose user name must be ProxyUser,
// or the pre-rename spelling that a running sandbox still carries.
// ProxyUser is the user name a sandbox presents in Proxy-Authorization. It
// carries no information: the token identifies the sandbox. smithd builds
// the HTTP_PROXY URL with it, and this parser refuses anything else.
const ProxyUser = "sandbox"

// proxyUserLegacy is the user name minted before the sandbox rename
// (ADR-0015). HTTP_PROXY is fixed in a container's environment at creation,
// so a sandbox that was running when the proxy was replaced would get 407 on
// every request if only the new spelling were accepted.
const proxyUserLegacy = "session"

func ParseBasicProxyAuth(value string) (string, bool) {
	fields := strings.Fields(value)
	if len(fields) != 2 || !strings.EqualFold(fields[0], "Basic") {
		return "", false
	}
	raw, err := base64.StdEncoding.DecodeString(fields[1])
	if err != nil {
		return "", false
	}
	user, token, ok := strings.Cut(string(raw), ":")
	if !ok || (user != ProxyUser && user != proxyUserLegacy) || token == "" {
		return "", false
	}
	return token, true
}
