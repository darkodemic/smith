package egress

import (
	"net"
	"net/url"
	"strconv"
	"strings"
)

// Plain HTTP forwarding. A client with HTTP_PROXY set does not tunnel an
// http:// URL; it sends the request to the proxy in absolute form,
// "GET http://host/path HTTP/1.1", and expects the proxy to fetch it. The
// destination host and port go through exactly the same decision as a
// CONNECT target. The proxy never follows a redirect: the response returns
// to the client untouched, and a Location that names another host becomes a
// new request and a new decision.

// forwardMethods are the request methods forwarded in plain HTTP mode.
// Anything else, CONNECT aside, is refused as before.
var forwardMethods = map[string]bool{
	"GET": true, "HEAD": true, "POST": true, "PUT": true, "DELETE": true, "PATCH": true, "OPTIONS": true,
}

// hopByHop are the headers that belong to the client-proxy leg and must not
// reach the origin. Proxy-Authorization carries the sandbox token; Connection
// is replaced by the proxy's own; the others are the pre-standard proxy
// forms of the same thing.
var hopByHop = map[string]bool{
	"proxy-authorization": true,
	"proxy-connection":    true,
	"connection":          true,
	"keep-alive":          true,
	"te":                  true,
	"trailer":             true,
	"upgrade":             true,
}

// forwardRequest is a parsed absolute-form request ready to be sent to the
// origin in origin form.
type forwardRequest struct {
	method  string
	host    string
	port    int
	target  string // origin-form request target: path and query
	proto   string
	headers []Header
}

// parseForward validates a non-CONNECT request for forwarding. It refuses
// what cannot be checked or would let a request bypass the host decision:
// a method outside the forwarded set, a target that is not an absolute
// http:// URL, a Host header that names a different host than the URL (the
// URL is what the policy checked; the origin would route by Host), and the
// obsolete Transfer-Encoding/Content-Length pairing that request smuggling
// relies on.
func parseForward(req *Request) (*forwardRequest, *ParseError) {
	if !forwardMethods[req.Method] {
		return nil, &ParseError{Status: 405, Reason: "method_not_allowed", Msg: "only CONNECT and plain HTTP requests are forwarded"}
	}
	u, err := url.Parse(req.Target)
	if err != nil || !u.IsAbs() || u.Host == "" {
		return nil, badRequest("not_absolute_form", "a proxied request needs an absolute http:// URL")
	}
	if u.Scheme != "http" {
		return nil, badRequest("unsupported_scheme", "only http:// is forwarded; https uses CONNECT")
	}
	if u.User != nil {
		return nil, badRequest("userinfo_in_url", "credentials in the URL are not forwarded")
	}
	host, port, perr := splitHostPortDefault(u.Host, 80)
	if perr != nil {
		return nil, perr
	}
	if hostHdr, ok := req.Get("Host"); ok {
		hh, hp, herr := splitHostPortDefault(hostHdr, 80)
		if herr != nil || !strings.EqualFold(hh, host) || hp != port {
			return nil, badRequest("host_mismatch", "the Host header does not name the URL's host")
		}
	}
	var hasTE, hasCL bool
	for _, h := range req.Headers {
		switch strings.ToLower(h.Name) {
		case "transfer-encoding":
			hasTE = true
		case "content-length":
			hasCL = true
		}
	}
	if hasTE && hasCL {
		return nil, badRequest("ambiguous_length", "a request may carry Transfer-Encoding or Content-Length, not both")
	}
	target := u.EscapedPath()
	if target == "" {
		target = "/"
	}
	if u.RawQuery != "" {
		target += "?" + u.RawQuery
	}
	return &forwardRequest{method: req.Method, host: host, port: port, target: target, proto: req.Proto, headers: req.Headers}, nil
}

// splitHostPortDefault splits "host[:port]" with a default port and refuses
// anything that is not a name or a bracketed IPv6 literal with a port.
func splitHostPortDefault(hostport string, def int) (string, int, *ParseError) {
	host, portStr, err := net.SplitHostPort(hostport)
	if err != nil {
		// No port: the whole thing is the host, unless it is a bare IPv6
		// literal, which absolute-form URLs always bracket.
		if strings.Contains(hostport, ":") && !strings.HasPrefix(hostport, "[") {
			return "", 0, badRequest("malformed_authority", "host must be a name or a bracketed IPv6 literal")
		}
		return strings.TrimSuffix(strings.TrimPrefix(hostport, "["), "]"), def, nil
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port < 1 || port > 65535 {
		return "", 0, badRequest("malformed_authority", "port is not a number in range")
	}
	if host == "" {
		return "", 0, badRequest("malformed_authority", "host is empty")
	}
	return host, port, nil
}

// upstreamHead is the request head as the origin receives it: origin-form
// target, a Host header, the client's other headers minus the hop-by-hop
// ones, and Connection: close.
func (f *forwardRequest) upstreamHead() []byte { return f.head("") }

// gatewayHead is the request head as smithd's MCP gateway receives it: the
// upstream head with the sandbox the proxy token named. Whatever the client
// sent under the same header name is dropped, so the value is the proxy's
// word alone.
func (f *forwardRequest) gatewayHead(sandbox string) []byte { return f.head(sandbox) }

func (f *forwardRequest) head(sandbox string) []byte {
	var b strings.Builder
	b.WriteString(f.method)
	b.WriteByte(' ')
	b.WriteString(f.target)
	b.WriteByte(' ')
	b.WriteString(f.proto)
	b.WriteString("\r\n")
	hostValue := f.host
	if f.port != 80 {
		hostValue = net.JoinHostPort(f.host, strconv.Itoa(f.port))
	} else if strings.Contains(f.host, ":") {
		hostValue = "[" + f.host + "]"
	}
	b.WriteString("Host: ")
	b.WriteString(hostValue)
	b.WriteString("\r\n")
	for _, h := range f.headers {
		lower := strings.ToLower(h.Name)
		if hopByHop[lower] || lower == "host" || sandbox != "" && lower == sandboxHeaderLower {
			continue
		}
		b.WriteString(h.Name)
		b.WriteString(": ")
		b.WriteString(h.Value)
		b.WriteString("\r\n")
	}
	if sandbox != "" {
		b.WriteString(SandboxHeader + ": " + sandbox + "\r\n")
	}
	b.WriteString("Connection: close\r\n\r\n")
	return []byte(b.String())
}

// auditDetail names the exchange without its query string, which is where
// tokens and identifiers tend to travel in plain HTTP.
func (f *forwardRequest) auditDetail() string {
	path := f.target
	if i := strings.IndexByte(path, '?'); i >= 0 {
		path = path[:i]
	}
	return "http " + f.method + " " + path
}

// GatewayHost is the reserved name of smithd's MCP gateway (ADR-0025 D10).
// A plain HTTP request for it never leaves the host: the proxy hands it to
// the gateway's socket with the sandbox the proxy token names.
const GatewayHost = "mcp.smith.internal"

// EventsHost is the reserved name of smithd's event endpoint (ADR-0026 D7):
// hooks and statuslines in a sandbox report what the agent did. It is
// served on the gateway's socket, which tells the two names apart by Host,
// and reached like the gateway, with the sandbox the proxy token names.
const EventsHost = "events.smith.internal"

// TelemetryHost is the reserved name of smithd's OpenTelemetry receiver
// (ADR-0026 D6). Claude Code's exporter reaches http://otel.smith.internal:4318
// through the proxy with CONNECT even for an http:// endpoint (spike S6), so
// the proxy ends that tunnel on TelemetrySocketName, after a first line that
// names the sandbox of the proxy token (TelemetryPreamble).
const TelemetryHost = "otel.smith.internal"

// TelemetryPort is the OTLP/HTTP port the receiver is reached on.
const TelemetryPort = 4318

// TelemetrySocketName is the receiver's socket in the token directory.
const TelemetrySocketName = "telemetry.sock"

// TelemetryPreamble is the first line the proxy writes on the receiver's
// socket, before the client's bytes: "SMITH-SANDBOX <uuid>\n".
func TelemetryPreamble(sandbox string) []byte {
	return []byte(telemetryPreamblePrefix + sandbox + "\n")
}

const telemetryPreamblePrefix = "SMITH-SANDBOX "

// ParseTelemetryPreamble reads the sandbox from a preamble line; ok is
// false when the line is not one.
func ParseTelemetryPreamble(line string) (string, bool) {
	id, ok := strings.CutPrefix(strings.TrimRight(line, "\r\n"), telemetryPreamblePrefix)
	return id, ok && id != ""
}

// smithdHost reports whether host is one of smithd's own names.
func smithdHost(host string) bool {
	return strings.EqualFold(host, GatewayHost) || strings.EqualFold(host, EventsHost)
}

// GatewaySocketName is the gateway's socket in the token directory, which
// smithd writes and the proxy reads.
const GatewaySocketName = "mcp-gateway.sock"

// SandboxHeader tells the gateway which sandbox's token authenticated the
// request.
const SandboxHeader = "X-Smith-Sandbox"

const sandboxHeaderLower = "x-smith-sandbox"
