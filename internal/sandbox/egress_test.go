package sandbox

import (
	"encoding/base64"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/darkodemic/smith/internal/backend"
	"github.com/darkodemic/smith/internal/network/egress"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/uuidx"
)

// TestEgressTokenIsPublishedForTheProxyAndReadableByIt checks the token
// against the store that actually loads it: the proxy refuses a file whose
// name is not a sandbox UUID, whose permissions let others read or the
// group write, or whose token is too short or oddly encoded. A token that
// smithd writes but the proxy skips would deny every request of that
// sandbox with nothing in the sandbox to explain it.
func TestEgressTokenIsPublishedForTheProxyAndReadableByIt(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "egress-tokens")
	m := NewEgressManager(dir, "", 3128)

	env, err := m.Prepare(sessA, backend.NetworkRestrictedEgress, backend.EgressAllowlist, nil)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, sessA)
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o640 {
		t.Fatalf("token file mode = %04o, want 0640", st.Mode().Perm())
	}
	// The proxy's own loader must accept it and map it to this sandbox.
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	token := strings.TrimSpace(string(data))
	if !egressTokenLooksUsable(token) {
		t.Fatalf("token length %d is outside %d..%d", len(token), egress.MinTokenLength, egress.MaxTokenLength)
	}
	store := egress.NewTokenStore(dir)
	res, err := store.Reload()
	if err != nil {
		t.Fatal(err)
	}
	if res.Loaded != 1 || len(res.Skipped) != 0 {
		t.Fatalf("the proxy must load exactly this token: loaded=%d skipped=%v", res.Loaded, res.Skipped)
	}
	if got, ok := store.Lookup(token); !ok || got != sessA {
		t.Fatalf("lookup = %q %v", got, ok)
	}

	// The environment carries the token to every process in the sandbox, in
	// both spellings, and names the proxy at the RootlessKit gateway rather
	// than at the sandbox's own loopback.
	for _, k := range []string{"HTTP_PROXY", "HTTPS_PROXY", "http_proxy", "https_proxy"} {
		u, err := url.Parse(env[k])
		if err != nil {
			t.Fatalf("%s = %q: %v", k, env[k], err)
		}
		if u.Host != DefaultProxyGateway+":3128" {
			t.Fatalf("%s host = %q", k, u.Host)
		}
		pw, _ := u.User.Password()
		if u.User.Username() != egress.ProxyUser || pw != token {
			t.Fatalf("%s credentials = %q", k, u.User.String())
		}
		// What curl will send from that URL must be what the proxy accepts,
		// and it must map back to this sandbox: the first request through
		// the chain on the production host got 407 because the two halves
		// had been tested separately.
		basic := "Basic " + base64.StdEncoding.EncodeToString([]byte(u.User.Username()+":"+pw))
		parsed, ok := egress.ParseBasicProxyAuth(basic)
		if !ok {
			t.Fatalf("%s: the proxy would refuse the credentials curl derives from %q", k, env[k])
		}
		if got, ok := store.Lookup(parsed); !ok || got != sessA {
			t.Fatalf("%s: parsed token maps to %q %v, want the sandbox", k, got, ok)
		}
	}
	if env["NO_PROXY"] != "localhost,127.0.0.1,::1" || env["no_proxy"] != env["NO_PROXY"] {
		t.Fatalf("NO_PROXY = %q / %q", env["NO_PROXY"], env["no_proxy"])
	}

	// Each start mints a fresh token, so a token seen once cannot be
	// replayed after a restart.
	again, err := m.Prepare(sessA, backend.NetworkRestrictedEgress, backend.EgressAllowlist, nil)
	if err != nil {
		t.Fatal(err)
	}
	if again["HTTP_PROXY"] == env["HTTP_PROXY"] {
		t.Fatal("a new start must mint a new token")
	}

	// Withdrawing leaves the proxy with nothing for the sandbox, twice over.
	if err := m.Discard(sessA); err != nil {
		t.Fatal(err)
	}
	if err := m.Discard(sessA); err != nil {
		t.Fatalf("withdrawing twice must be quiet: %v", err)
	}
	if res, _ := store.Reload(); res.Loaded != 0 {
		t.Fatalf("token still loaded: %+v", res)
	}
}

// TestEgressNoEgressSandboxGetsNothing: with no egress the sandbox must not
// even get the variables, so a process that ignores them behaves the same
// as one that honours them, and a sandbox that used to be restricted does
// not keep a usable token.
func TestEgressNoEgressSandboxGetsNothing(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "egress-tokens")
	m := NewEgressManager(dir, "", 3128)
	if _, err := m.Prepare(sessA, backend.NetworkRestrictedEgress, backend.EgressAllowlist, nil); err != nil {
		t.Fatal(err)
	}
	env, err := m.Prepare(sessA, backend.NetworkNoEgress, backend.EgressAllowlist, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(env) != 0 {
		t.Fatalf("no-egress env = %v", env)
	}
	if _, err := os.Stat(filepath.Join(dir, sessA)); !os.IsNotExist(err) {
		t.Fatal("the previous token must be withdrawn")
	}
}

func TestEgressPrepareRefusesBadInput(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "egress-tokens")
	m := NewEgressManager(dir, "", 3128)
	if _, err := m.Prepare("../escape", backend.NetworkRestrictedEgress, backend.EgressAllowlist, nil); ops.CategoryOf(err) != ops.CategoryInvalidInput {
		t.Fatalf("a name that is not a sandbox UUID must be refused: %v", err)
	}
	if err := m.Discard("../escape"); ops.CategoryOf(err) != ops.CategoryInvalidInput {
		t.Fatalf("discard must refuse it too: %v", err)
	}
	bad := NewEgressManager(dir, "", 0)
	if _, err := bad.Prepare(sessA, backend.NetworkRestrictedEgress, backend.EgressAllowlist, nil); ops.CategoryOf(err) != ops.CategoryPrecondition {
		t.Fatalf("port 0 = %v", err)
	}
	broken := NewEgressManager(dir, "", 3128)
	broken.randRead = func([]byte) (int, error) { return 0, errors.New("no entropy") }
	if _, err := broken.Prepare(sessA, backend.NetworkRestrictedEgress, backend.EgressAllowlist, nil); ops.CategoryOf(err) != ops.CategoryInternal {
		t.Fatalf("a failed mint must not publish anything: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, sessA)); !os.IsNotExist(err) {
		t.Fatal("no token file may be left behind")
	}
}

// TestEgressSweepRemovesTokensNoLiveSandboxOwns covers the self-healing
// path: a crash or a stop that failed halfway would otherwise leave a token
// the proxy still honours for a sandbox that no longer runs.
func TestEgressSweepRemovesTokensNoLiveSandboxOwns(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "egress-tokens")
	m := NewEgressManager(dir, "", 3128)
	for _, id := range []string{sessA, sessB} {
		if _, err := m.Prepare(id, backend.NetworkRestrictedEgress, backend.EgressAllowlist, nil); err != nil {
			t.Fatal(err)
		}
	}
	// A file that is not a sandbox token: not this manager's to remove, and
	// the proxy ignores it as well.
	foreign := filepath.Join(dir, "notes.txt")
	if err := os.WriteFile(foreign, []byte("x\n"), 0o640); err != nil {
		t.Fatal(err)
	}
	// smithd's own tokens (gateway, image refresh) belong to no sandbox and
	// stay.
	if _, err := m.PrepareGateway(); err != nil {
		t.Fatal(err)
	}
	refresh, err := m.PrepareImageRefresh()
	if err != nil {
		t.Fatal(err)
	}
	if pw, _ := refresh.User.Password(); pw == "" || refresh.Host != "127.0.0.1:3128" {
		t.Fatalf("image refresh proxy URL = %s", refresh.Redacted())
	}
	login, err := m.PrepareClaudeLogin()
	if err != nil {
		t.Fatal(err)
	}
	if pw, _ := login.User.Password(); pw == "" || login.Host != "127.0.0.1:3128" {
		t.Fatalf("Claude login proxy URL = %s", login.Redacted())
	}
	if n := m.Sweep(map[string]bool{sessA: true}); n != 1 {
		t.Fatalf("swept %d, want 1", n)
	}
	for _, own := range []string{GatewayEgressID, ImageRefreshEgressID, ClaudeLoginEgressID} {
		data, err := os.ReadFile(filepath.Join(dir, own))
		if err != nil || !strings.Contains(string(data), "mode public ports 443") {
			t.Fatalf("%s must stay, in the public mode on 443: %q %v", own, data, err)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, sessA)); err != nil {
		t.Fatal("a live sandbox keeps its token")
	}
	if _, err := os.Stat(filepath.Join(dir, sessB)); !os.IsNotExist(err) {
		t.Fatal("a sandbox that is not running must lose its token")
	}
	if _, err := os.Stat(foreign); err != nil {
		t.Fatal("a foreign file must be left alone")
	}
	// A missing directory is not an error: nothing was ever published.
	empty := NewEgressManager(filepath.Join(t.TempDir(), "gone"), "", 3128)
	if n := empty.Sweep(nil); n != 0 {
		t.Fatalf("swept %d from a missing directory", n)
	}
	if !uuidx.Valid(sessA) {
		t.Fatal("test fixture must be a UUID")
	}
}

// TestEgressGatewayIsConfigurable keeps the address out of the code path
// that would otherwise guess it: ADR-0009 says smithd reads it from the
// configuration rather than assuming a driver default.
func TestEgressGatewayIsConfigurable(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "egress-tokens")
	m := NewEgressManager(dir, "10.9.8.7", 8080)
	m.NoProxy = "localhost,registry.internal"
	env, err := m.Prepare(sessA, backend.NetworkRestrictedEgress, backend.EgressAllowlist, nil)
	if err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(env["HTTP_PROXY"])
	if u.Host != "10.9.8.7:8080" {
		t.Fatalf("host = %q", u.Host)
	}
	if env["no_proxy"] != "localhost,registry.internal" {
		t.Fatalf("no_proxy = %q", env["no_proxy"])
	}
}

// TestEgressPublicModeReachesTheProxyThroughTheTokenFile ties the sandbox
// layer to the proxy's reader: a public-mode sandbox's token file carries the
// policy line, the proxy's own store reads it back as public on those ports,
// and an allowlist sandbox's file stays a bare token.
func TestEgressPublicModeReachesTheProxyThroughTheTokenFile(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "egress-tokens")
	m := NewEgressManager(dir, "", 3128)
	if _, err := m.Prepare(sessA, backend.NetworkRestrictedEgress, backend.EgressPublic, []int{443, 80}); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Prepare(sessB, backend.NetworkRestrictedEgress, backend.EgressAllowlist, nil); err != nil {
		t.Fatal(err)
	}
	store := egress.NewTokenStore(dir)
	if res, err := store.Reload(); err != nil || res.Loaded != 2 || len(res.Skipped) != 0 {
		t.Fatalf("reload = %+v %v", res, err)
	}
	dataA, _ := os.ReadFile(filepath.Join(dir, sessA))
	pa, ok := store.LookupPolicy(strings.TrimSpace(strings.SplitN(string(dataA), "\n", 2)[0]))
	if !ok || pa.Sandbox != sessA || pa.Mode != egress.ModePublic || !pa.AllowsPublic(80) || pa.AllowsPublic(22) {
		t.Fatalf("public policy = %+v %v", pa, ok)
	}
	dataB, _ := os.ReadFile(filepath.Join(dir, sessB))
	if strings.Count(strings.TrimSpace(string(dataB)), "\n") != 0 {
		t.Fatalf("an allowlist sandbox's file must be a bare token: %q", dataB)
	}
	pb, ok := store.LookupPolicy(strings.TrimSpace(string(dataB)))
	if !ok || pb.Mode != egress.ModeAllowlist || pb.AllowsPublic(443) {
		t.Fatalf("allowlist policy = %+v %v", pb, ok)
	}
}
