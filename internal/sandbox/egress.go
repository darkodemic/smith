package sandbox

import (
	"crypto/rand"
	"encoding/base64"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strconv"

	"github.com/darkodemic/smith/internal/atomicfile"
	"github.com/darkodemic/smith/internal/backend"
	"github.com/darkodemic/smith/internal/network/egress"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/uuidx"
)

// Egress wiring (ADR-0009). A restricted-egress sandbox reaches the outside
// world only through smith-egress, which listens on host loopback under its
// own account (ADR-0006). The sandbox's own 127.0.0.1 is its namespace's
// loopback, so the proxy is addressed at the RootlessKit gateway; the host
// side of that path is opened by the rootless daemon environment setup
// writes and bounded by the nftables rule keyed on the runtime UID
// (ADR-0002), which admits nothing but the proxy port.
//
// Each sandbox gets its own token, in a file the proxy reads, so the audit
// log names the sandbox behind every request. The token is an audit
// identifier, not a credential: it grants nothing the allowlist would not
// grant any sandbox. That is why it may travel in the container
// environment, which is the only way HTTP_PROXY can reach every process in
// the sandbox.

// DefaultProxyGateway is the address a sandbox uses for the host loopback
// proxy. RootlessKit maps the host to this address in both the pasta and
// the slirp4netns driver with the default CIDR (ADR-0009 spike 7).
const DefaultProxyGateway = "10.0.2.2"

// tokenBytes is the entropy behind one sandbox token. Base64url of 32 bytes
// is 43 characters, comfortably inside the proxy's accepted length.
const tokenBytes = 32

// EgressManager mints, publishes and withdraws the per-sandbox proxy tokens
// and builds the proxy environment a sandbox sees.
type EgressManager struct {
	// TokenDir is the directory the proxy reads, one file per sandbox named
	// by the sandbox UUID. It is created by smithd's unit as
	// smith-runtime:smith-egress with the setgid bit, so files written here
	// carry the proxy's group without smithd being a member of it.
	TokenDir string
	// Gateway and Port address the proxy from inside a sandbox.
	Gateway string
	Port    int
	// NoProxy is the value sandboxes get for NO_PROXY; empty means the
	// loopback default.
	NoProxy string
	// AuditPath is the proxy's audit log, which `smith egress log` reads.
	// Empty means this daemon has none to read.
	AuditPath string
	// randRead fills a buffer with randomness; nil means crypto/rand.
	randRead func([]byte) (int, error)
}

// NewEgressManager builds the manager from the configured proxy port.
func NewEgressManager(tokenDir, gateway string, port int) *EgressManager {
	if gateway == "" {
		gateway = DefaultProxyGateway
	}
	return &EgressManager{TokenDir: tokenDir, Gateway: gateway, Port: port}
}

func (m *EgressManager) read(b []byte) (int, error) {
	if m.randRead != nil {
		return m.randRead(b)
	}
	return rand.Read(b)
}

// tokenPath is where one sandbox's token lives.
func (m *EgressManager) tokenPath(sandboxID string) string {
	return filepath.Join(m.TokenDir, sandboxID)
}

// Prepare mints a token for the sandbox, publishes it for the proxy and
// returns the environment the sandbox needs. A sandbox whose policy has no
// egress gets neither: nothing is written and the environment is empty, so
// a process that ignores the proxy variables still finds no way out.
func (m *EgressManager) Prepare(sandboxID string, policy backend.NetworkPolicy, mode backend.EgressMode, ports []int) (map[string]string, error) {
	if policy != backend.NetworkRestrictedEgress {
		// A sandbox may have been restricted before; leave nothing behind.
		_ = m.Discard(sandboxID)
		return nil, nil
	}
	if !uuidx.Valid(sandboxID) {
		return nil, ops.New(ops.CategoryInvalidInput, "egress token needs a sandbox UUID")
	}
	if m.Port < 1 || m.Port > 65535 {
		return nil, ops.Newf(ops.CategoryPrecondition, "egress proxy port %d is out of range", m.Port)
	}
	buf := make([]byte, tokenBytes)
	if _, err := m.read(buf); err != nil {
		return nil, ops.Wrap(ops.CategoryInternal, err, "cannot generate an egress token")
	}
	token := base64.RawURLEncoding.EncodeToString(buf)
	if err := os.MkdirAll(m.TokenDir, 0o750); err != nil {
		return nil, ops.Wrap(ops.CategoryPrecondition, err, "cannot create the egress token directory "+m.TokenDir).
			WithRemediation("the directory is created by smithd's unit as smith-runtime:smith-egress with the setgid bit; re-run `smith install --apply` if it is missing")
	}
	// The file carries the sandbox's egress mode on a second line when it is
	// not the allowlist default; the proxy's own formatter writes it so the
	// two sides cannot disagree on the format.
	content := egress.FormatTokenFile(token, egress.EgressMode(mode), ports)
	// 0640: the proxy reads it through the directory's group, and the token
	// store refuses anything group-writable or readable by others.
	if err := atomicfile.Write(m.tokenPath(sandboxID), []byte(content), 0o640); err != nil {
		return nil, ops.Wrap(ops.CategoryBackend, err, "cannot publish the egress token for the sandbox")
	}
	return m.env(token), nil
}

// Discard withdraws the sandbox's token. A missing file is not an error:
// stop, purge and reconciliation all call this.
func (m *EgressManager) Discard(sandboxID string) error {
	if !uuidx.Valid(sandboxID) {
		return ops.New(ops.CategoryInvalidInput, "egress token needs a sandbox UUID")
	}
	if err := os.Remove(m.tokenPath(sandboxID)); err != nil && !os.IsNotExist(err) {
		return ops.Wrap(ops.CategoryBackend, err, "cannot withdraw the egress token for the sandbox")
	}
	return nil
}

// env is the proxy environment for one sandbox. Both spellings are set:
// curl and most Go and Python tooling read the upper-case names, while a
// good deal of shell tooling reads only the lower-case ones.
func (m *EgressManager) env(token string) map[string]string {
	noProxy := m.NoProxy
	if noProxy == "" {
		noProxy = "localhost,127.0.0.1,::1"
	}
	// The user name is the literal the proxy requires (ADR-0009,
	// egress.ParseBasicProxyAuth); the token alone identifies the sandbox.
	// Anything else in the user field is answered with 407, which is what
	// the first request through the chain on the production host got.
	proxy := (&url.URL{
		Scheme: "http",
		User:   url.UserPassword(egress.ProxyUser, token),
		Host:   net.JoinHostPort(m.Gateway, strconv.Itoa(m.Port)),
	}).String()
	return map[string]string{
		"HTTP_PROXY":  proxy,
		"HTTPS_PROXY": proxy,
		"http_proxy":  proxy,
		"https_proxy": proxy,
		"NO_PROXY":    noProxy,
		"no_proxy":    noProxy,
	}
}

// GatewayEgressID names smithd's MCP gateway in the token directory and in
// the proxy's audit log: the gateway reaches MCP and authorization servers
// through smith-egress, as a sandbox does (ADR-0025 D10). Sandbox IDs are
// random, so none is ever this one.
const GatewayEgressID = "00000000-0000-4000-8000-000000000001"

// ImageRefreshEgressID names smithd's image refresh in the token directory
// and in the proxy's audit log (ADR-0027 D3): smithd's account reaches the
// network only through smith-egress, so the refresh asks it like the
// gateway does, under a name of its own.
const ImageRefreshEgressID = "00000000-0000-4000-8000-000000000002"

// ClaudeLoginEgressID names smithd's calls to Anthropic for login profiles
// (ADR-0026 D9): the profile check, the refresh and, later, the usage and
// the revocation of a login.
const ClaudeLoginEgressID = "00000000-0000-4000-8000-000000000003"

// GatewayProbeEgressID is the identity of smithd's probe of a gateway
// profile's route (`smith auth check --probe`, the model pick of `smith
// auth add`; T-0027). Public mode on port 443 like the others: the host is
// the gateway the operator approved as the profile's route, and a private
// gateway stays out of the probe's reach, as it is for every own token.
const GatewayProbeEgressID = "00000000-0000-4000-8000-000000000004"

// PrepareGateway publishes the gateway's own proxy token and returns the
// proxy URL smithd uses, with the token in it. The token is in the public
// mode on port 443: the hosts the gateway reaches are the MCP and
// authorization servers of grants the operator made, which is the decision
// to reach them, so they need no allowlist entry; the address checks of
// the proxy still keep the host and the LAN out of reach.
func (m *EgressManager) PrepareGateway() (*url.URL, error) {
	return m.prepareOwnToken(GatewayEgressID, "the gateway's")
}

// PrepareImageRefresh publishes the image refresh's own proxy token, in the
// public mode on port 443 like the gateway's. Which hosts the refresh may
// reach is fixed in its client (imagerefresh.AllowedHosts), so the operator
// allowlist stays the sandboxes' alone.
func (m *EgressManager) PrepareImageRefresh() (*url.URL, error) {
	return m.prepareOwnToken(ImageRefreshEgressID, "the image refresh's")
}

// PrepareClaudeLogin publishes the own proxy token of smithd's calls to
// Anthropic, in the public mode on port 443 like the gateway's. Its client
// (claudeoauth) refuses every host but Anthropic's two.
func (m *EgressManager) PrepareClaudeLogin() (*url.URL, error) {
	return m.prepareOwnToken(ClaudeLoginEgressID, "the Claude login client's")
}

// PrepareGatewayProbe publishes the own proxy token of smithd's probes of
// gateway routes (T-0027). Its client refuses every host but the route's.
func (m *EgressManager) PrepareGatewayProbe() (*url.URL, error) {
	return m.prepareOwnToken(GatewayProbeEgressID, "the gateway probe's")
}

func (m *EgressManager) prepareOwnToken(id, whose string) (*url.URL, error) {
	if m.Port < 1 || m.Port > 65535 {
		return nil, ops.Newf(ops.CategoryPrecondition, "egress proxy port %d is out of range", m.Port)
	}
	buf := make([]byte, tokenBytes)
	if _, err := m.read(buf); err != nil {
		return nil, ops.Wrap(ops.CategoryInternal, err, "cannot generate "+whose+" egress token")
	}
	token := base64.RawURLEncoding.EncodeToString(buf)
	if err := os.MkdirAll(m.TokenDir, 0o750); err != nil {
		return nil, ops.Wrap(ops.CategoryPrecondition, err, "cannot create the egress token directory "+m.TokenDir)
	}
	content := egress.FormatTokenFile(token, egress.ModePublic, []int{443})
	if err := atomicfile.Write(m.tokenPath(id), []byte(content), 0o640); err != nil {
		return nil, ops.Wrap(ops.CategoryBackend, err, "cannot publish "+whose+" egress token")
	}
	return &url.URL{Scheme: "http", User: url.UserPassword(egress.ProxyUser, token), Host: net.JoinHostPort("127.0.0.1", strconv.Itoa(m.Port))}, nil
}

// Sweep removes tokens no live sandbox owns. Reconcile calls it, so a token
// left behind by a crash, a failed stop or a sandbox removed while the
// daemon was down cannot outlive its sandbox: /run is a tmpfs, but a daemon
// that keeps running for weeks would otherwise accumulate them.
func (m *EgressManager) Sweep(keep map[string]bool) (removed int) {
	entries, err := os.ReadDir(m.TokenDir)
	if err != nil {
		return 0
	}
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !uuidx.Valid(name) || keep[name] || name == GatewayEgressID || name == ImageRefreshEgressID || name == ClaudeLoginEgressID || name == GatewayProbeEgressID {
			// A name that is not a sandbox UUID was not written here by
			// this manager, and the proxy ignores it too.
			continue
		}
		if err := os.Remove(filepath.Join(m.TokenDir, name)); err == nil {
			removed++
		}
	}
	return removed
}

// EgressTokenDir is where the token files live under the runtime directory
// of smithd's unit.
func EgressTokenDir(runtimeDir string) string {
	return filepath.Join(runtimeDir, "egress-tokens")
}

// egressTokenLooksUsable is a sanity check on a published token, so a
// mistake here shows up in tests rather than as a silent proxy denial.
func egressTokenLooksUsable(token string) bool {
	return len(token) >= egress.MinTokenLength && len(token) <= egress.MaxTokenLength
}
