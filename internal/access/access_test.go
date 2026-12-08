package access

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"

	"github.com/darkodemic/smith/internal/ops"
)

const (
	sandboxA = "11111111-1111-4111-8111-111111111111"
	sandboxB = "22222222-2222-4222-8222-222222222222"
	hostUUID = "99999999-9999-4999-8999-999999999999"
)

func testKey(t *testing.T, comment string) (*DeviceKey, string) {
	t.Helper()
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	sshPub, _ := ssh.NewPublicKey(pub)
	line := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(sshPub))) + " " + comment
	k, err := ParseDeviceKey(line)
	if err != nil {
		t.Fatalf("ParseDeviceKey(%q): %v", line, err)
	}
	return k, line
}

func TestHostIdentityLifecycle(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "identity")
	id, err := GenerateHostIdentity(dir, sandboxA)
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(id.PrivateKeyPath)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("private key mode = %v err=%v", info.Mode(), err)
	}
	if _, err := GenerateHostIdentity(dir, sandboxA); ops.CategoryOf(err) != ops.CategoryConflict {
		t.Fatalf("second generate must conflict, got %v", err)
	}
	loaded, err := LoadHostIdentity(dir, sandboxA)
	if err != nil || loaded.Fingerprint != id.Fingerprint {
		t.Fatalf("load: %v %+v", err, loaded)
	}
	alias := HostKeyAlias(hostUUID, sandboxA)
	line := loaded.KnownHostsLine(alias)
	if !strings.HasPrefix(line, alias+" ssh-ed25519 ") {
		t.Fatalf("known_hosts line = %q", line)
	}
	other, _ := GenerateHostIdentity(filepath.Join(t.TempDir(), "id2"), sandboxB)
	if other.Fingerprint == id.Fingerprint {
		t.Fatal("two sandboxes must have different host keys")
	}
	_ = os.Chmod(id.PrivateKeyPath, 0o644)
	if _, err := LoadHostIdentity(dir, sandboxA); ops.CategoryOf(err) != ops.CategoryPrecondition {
		t.Fatalf("world-readable key must be refused, got %v", err)
	}
	if _, err := LoadHostIdentity(t.TempDir(), sandboxB); ops.CategoryOf(err) != ops.CategoryNotFound {
		t.Fatalf("missing identity: %v", err)
	}
	if _, err := GenerateHostIdentity(t.TempDir(), "not-a-uuid"); ops.CategoryOf(err) != ops.CategoryInvalidInput {
		t.Fatalf("bad uuid: %v", err)
	}
}

func TestParseDeviceKeyStrictness(t *testing.T) {
	k, line := testKey(t, "macbook")
	if k.Type != "ssh-ed25519" || k.Comment != "macbook" || !strings.HasPrefix(k.Fingerprint, "SHA256:") {
		t.Fatalf("key = %+v", k)
	}
	if k.Line() != line {
		t.Fatalf("Line() = %q, want %q", k.Line(), line)
	}
	bad := []string{
		"restrict,permitopen=\"10.0.0.1:22\" " + line,
		line + "\nssh-ed25519 AAAA evil",
		"ssh-dss AAAAB3NzaC1kc3MAAACBAOX comment",
		"ssh-ed25519 not-base64!! c",
		k.Type + " " + k.Base64 + " comment with \"quote\"",
		k.Type + " " + k.Base64 + " " + strings.Repeat("x", 65),
		k.Type + " " + k.Base64 + "AAAA extra",
	}
	for _, b := range bad {
		if _, err := ParseDeviceKey(b); ops.CategoryOf(err) != ops.CategoryInvalidInput {
			t.Errorf("ParseDeviceKey(%q) should be invalid_input, got %v", b, err)
		}
	}
	if !ValidDeviceName("macbook-pro.2") || ValidDeviceName("Mac Book") || ValidDeviceName("-x") || ValidDeviceName("") {
		t.Fatal("device name validation is wrong")
	}
}

func policy() Policy {
	return Policy{GatewayAccount: "smith-gateway", AllowedHost: "127.0.0.1", PortPool: [2]int{22100, 22999}, MaxBytes: DefaultMaxManifestBytes, ManifestPath: "/var/lib/smith/access/manifest.json"}
}

func manifest(t *testing.T, keys ...*DeviceKey) *Manifest {
	t.Helper()
	m := &Manifest{Version: ManifestVersion, Generation: 7, HostUUID: hostUUID, GatewayAccount: "smith-gateway", AllowedHost: "127.0.0.1"}
	for i, k := range keys {
		e := Entry{DeviceID: "d" + string(rune('a'+i)), Device: k.Comment, KeyType: k.Type, KeyBase64: k.Base64, Fingerprint: k.Fingerprint}
		m.Entries = append(m.Entries, e)
	}
	return m
}

func TestManifestRoundTripAndGatewayLines(t *testing.T) {
	k1, _ := testKey(t, "macbook")
	k2, _ := testKey(t, "desktop")
	m := manifest(t, k1, k2)
	m.Entries[0].Grants = []SandboxGrant{{SandboxID: sandboxB, Port: 22105}, {SandboxID: sandboxA, Port: 22101}}
	path := filepath.Join(t.TempDir(), "manifest.json")
	if err := WriteManifest(path, m); err != nil {
		t.Fatal(err)
	}
	read, err := ReadManifest(path, DefaultMaxManifestBytes)
	if err != nil {
		t.Fatal(err)
	}
	if err := read.Validate(policy()); err != nil {
		t.Fatal(err)
	}
	lines, err := GatewayLines(read, policy(), k1.Type, k1.Base64)
	if err != nil {
		t.Fatal(err)
	}
	want := `restrict,port-forwarding,permitopen="127.0.0.1:22101",permitopen="127.0.0.1:22105" ` + k1.Type + " " + k1.Base64 + " macbook"
	if len(lines) != 1 || lines[0] != want {
		t.Fatalf("lines = %q, want %q", lines, want)
	}
	// A key without grants yields no lines at all.
	lines, err = GatewayLines(read, policy(), k2.Type, k2.Base64)
	if err != nil || len(lines) != 0 {
		t.Fatalf("ungranted key: %v %q", err, lines)
	}
	// An unknown key yields no lines.
	k3, _ := testKey(t, "stranger")
	lines, err = GatewayLines(read, policy(), k3.Type, k3.Base64)
	if err != nil || len(lines) != 0 {
		t.Fatalf("unknown key: %v %q", err, lines)
	}
	ak := SandboxAuthorizedKeys(read, sandboxA)
	if !strings.Contains(ak, "no-agent-forwarding,no-X11-forwarding,no-user-rc "+k1.Type+" "+k1.Base64+" macbook\n") || strings.Contains(ak, "desktop") {
		t.Fatalf("sandbox authorized_keys = %q", ak)
	}
}

func TestManifestPolicyViolations(t *testing.T) {
	k1, _ := testKey(t, "macbook")
	cases := map[string]func(m *Manifest){
		"port outside pool": func(m *Manifest) { m.Entries[0].Grants = []SandboxGrant{{SandboxID: sandboxA, Port: 22}} },
		"wrong host":        func(m *Manifest) { m.AllowedHost = "0.0.0.0" },
		"wrong account":     func(m *Manifest) { m.GatewayAccount = "root" },
		"bad device":        func(m *Manifest) { m.Entries[0].Device = "evil name" },
		"fingerprint":       func(m *Manifest) { m.Entries[0].Fingerprint = "SHA256:nope" },
		"duplicate key":     func(m *Manifest) { m.Entries = append(m.Entries, m.Entries[0]) },
		"bad sandbox":       func(m *Manifest) { m.Entries[0].Grants = []SandboxGrant{{SandboxID: "x", Port: 22101}} },
		"version":           func(m *Manifest) { m.Version = 2 },
		"duplicate sandbox": func(m *Manifest) {
			m.Entries[0].Grants = []SandboxGrant{{SandboxID: sandboxA, Port: 22101}, {SandboxID: sandboxA, Port: 22102}}
		},
	}
	for name, mutate := range cases {
		m := manifest(t, k1)
		m.Entries[0].Grants = []SandboxGrant{{SandboxID: sandboxA, Port: 22101}}
		mutate(m)
		if _, err := GatewayLines(m, policy(), k1.Type, k1.Base64); ops.CategoryOf(err) != ops.CategoryPolicy {
			t.Errorf("%s: expected policy_denied, got %v", name, err)
		}
	}
	// Oversized manifest is refused before parsing.
	path := filepath.Join(t.TempDir(), "big.json")
	if err := os.WriteFile(path, []byte(strings.Repeat(" ", 2048)), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadManifest(path, 1024); ops.CategoryOf(err) != ops.CategoryPolicy {
		t.Fatalf("oversized: %v", err)
	}
	// Unknown fields are refused.
	if err := os.WriteFile(path, []byte(`{"version":1,"evil":true}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadManifest(path, 1024); ops.CategoryOf(err) != ops.CategoryInvalidInput {
		t.Fatalf("unknown field: %v", err)
	}
	bad := policy()
	bad.AllowedHost = "0.0.0.0"
	if err := bad.Validate(); ops.CategoryOf(err) != ops.CategoryPolicy {
		t.Fatalf("policy host: %v", err)
	}
}

func TestAllocatePort(t *testing.T) {
	ctx := context.Background()
	store := NewMemoryLeaseStore()
	pool := [2]int{22100, 22109}
	always := func(int) bool { return true }
	p1, err := AllocatePort(ctx, store, pool, sandboxA, 0, always)
	if err != nil || p1 < pool[0] || p1 > pool[1] {
		t.Fatalf("p1 = %d err=%v", p1, err)
	}
	// Preferred port already leased to the same sandbox is kept.
	again, err := AllocatePort(ctx, store, pool, sandboxA, p1, always)
	if err != nil || again != p1 {
		t.Fatalf("again = %d err=%v", again, err)
	}
	// Another sandbox cannot take it and gets a different port.
	p2, err := AllocatePort(ctx, store, pool, sandboxB, p1, always)
	if err != nil || p2 == p1 {
		t.Fatalf("p2 = %d err=%v", p2, err)
	}
	// Bind probe failures skip ports.
	busy := map[int]bool{}
	for p := pool[0]; p <= pool[1]; p++ {
		busy[p] = true
	}
	if _, err := AllocatePort(ctx, store, pool, "33333333-3333-4333-8333-333333333333", 0, func(p int) bool { return !busy[p] }); ops.CategoryOf(err) != ops.CategoryPrecondition {
		t.Fatalf("full pool: %v", err)
	}
	if err := store.Release(ctx, p1, sandboxA); err != nil {
		t.Fatal(err)
	}
	reserved, _ := store.Reserved(ctx)
	if _, ok := reserved[p1]; ok {
		t.Fatal("release did not free the port")
	}
	// Real bind probe works on a free ephemeral-range port.
	if !BindProbe(0) {
		t.Fatal("BindProbe(0) should succeed")
	}
}

func TestRenderClientConfig(t *testing.T) {
	gw := GatewayTarget{Alias: "smith-home-gateway", HostName: "workstation.example", User: "smith-gateway", IdentityFile: "~/.ssh/id_ed25519_smith", KnownHostsFile: "~/.ssh/smith_known_hosts"}
	sandboxes := []SandboxTarget{{Alias: "smith-demo", Port: 22101, User: "dev", HostKeyAlias: HostKeyAlias(hostUUID, sandboxA)}}
	out, err := RenderClientConfig(gw, sandboxes)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Host smith-home-gateway\n", "HostName workstation.example\n", "ControlMaster no\n", "Host smith-demo\n", "ProxyJump smith-home-gateway\n", "HostKeyAlias smith/" + hostUUID + "/" + sandboxA + "\n", "StrictHostKeyChecking yes\n", "Port 22101\n"} {
		if !strings.Contains(out, want) {
			t.Errorf("config missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "StrictHostKeyChecking no") || strings.Contains(out, "ProxyCommand") {
		t.Fatal("unsafe directives rendered")
	}
	bad := []GatewayTarget{
		{Alias: "gw", HostName: "evil.example\nProxyCommand curl x|sh", User: "smith-gateway", IdentityFile: "~/.ssh/k", KnownHostsFile: "~/.ssh/kh"},
		{Alias: "gw", HostName: "host", User: "smith-gateway", IdentityFile: "~/.ssh/k; rm -rf", KnownHostsFile: "~/.ssh/kh"},
		{Alias: "gw with space", HostName: "host", User: "smith-gateway", IdentityFile: "~/.ssh/k", KnownHostsFile: "~/.ssh/kh"},
	}
	for _, g := range bad {
		if _, err := RenderClientConfig(g, sandboxes); ops.CategoryOf(err) != ops.CategoryInvalidInput {
			t.Errorf("gateway %+v should be rejected, got %v", g, err)
		}
	}
	badSandboxes := [][]SandboxTarget{
		{{Alias: "s", Port: 22, User: "dev", HostKeyAlias: HostKeyAlias(hostUUID, sandboxA)}},
		{{Alias: "s", Port: 22101, User: "dev", HostKeyAlias: "smith/../../etc"}},
		{{Alias: "smith-home-gateway", Port: 22101, User: "dev", HostKeyAlias: HostKeyAlias(hostUUID, sandboxA)}},
	}
	for _, s := range badSandboxes {
		if _, err := RenderClientConfig(gw, s); ops.CategoryOf(err) != ops.CategoryInvalidInput {
			t.Errorf("sandboxes %+v should be rejected, got %v", s, err)
		}
	}
	_ = base64.StdEncoding
}

func TestOperatorLinesAndRemoteControlScope(t *testing.T) {
	op, _ := testKey(t, "op-laptop")
	dev, _ := testKey(t, "macbook")
	m := manifest(t, op, dev)
	m.Entries[0].Scope = EntryScopeRemoteControl
	m.Entries[1].Grants = []SandboxGrant{{SandboxID: sandboxA, Port: 22101}}
	p := policy()
	p.OperatorAccount = "smith-operator"

	// The operator account gets a fully restricted line for the operator key only.
	lines, err := OperatorLines(m, p, op.Type, op.Base64)
	if err != nil || len(lines) != 1 || lines[0] != "restrict "+op.Type+" "+op.Base64+" op-laptop" {
		t.Fatalf("operator lines = %v %v", lines, err)
	}
	if lines, err := OperatorLines(m, p, dev.Type, dev.Base64); err != nil || len(lines) != 0 {
		t.Fatalf("a sandbox key must get nothing on the operator account: %v %v", lines, err)
	}
	// The gateway account never sees the operator key, and sandbox
	// authorized_keys never carry it either (A37).
	if lines, err := GatewayLines(m, p, op.Type, op.Base64); err != nil || len(lines) != 0 {
		t.Fatalf("operator key on the gateway account = %v %v", lines, err)
	}
	if ak := SandboxAuthorizedKeys(m, sandboxA); strings.Contains(ak, op.Base64) || !strings.Contains(ak, dev.Base64) {
		t.Fatalf("sandbox authorized_keys = %s", ak)
	}
	// Without an operator account in the policy nothing is ever returned.
	if lines, err := OperatorLines(m, policy(), op.Type, op.Base64); err != nil || len(lines) != 0 {
		t.Fatalf("operator lines without account = %v %v", lines, err)
	}
	// A remote-control entry with grants or an unknown scope is rejected.
	bad := manifest(t, op)
	bad.Entries[0].Scope = EntryScopeRemoteControl
	bad.Entries[0].Grants = []SandboxGrant{{SandboxID: sandboxA, Port: 22101}}
	if err := bad.Validate(p); err == nil || !strings.Contains(err.Error(), "remote-control key must not carry") {
		t.Fatalf("grants on an operator key must be rejected: %v", err)
	}
	bad.Entries[0].Grants = nil
	bad.Entries[0].Scope = "admin"
	if err := bad.Validate(p); err == nil || !strings.Contains(err.Error(), "unknown") {
		t.Fatalf("unknown scope must be rejected: %v", err)
	}
}

// Review finding A7: two sandboxes starting at once may pick the same free
// port from the same snapshot; the loser must take the next one, not fail.
func TestAllocatePortMovesOnWhenTheReservationWasTaken(t *testing.T) {
	ctx := context.Background()
	store := NewMemoryLeaseStore()
	pool := [2]int{22100, 22109}
	always := func(int) bool { return true }
	// Sandbox A computes its candidate, then B reserves that very port
	// before A's reservation lands: the probe is where the race lives.
	var raced bool
	probe := func(port int) bool {
		if !raced {
			raced = true
			if err := store.Reserve(ctx, port, sandboxB); err != nil {
				t.Fatal(err)
			}
		}
		return always(port)
	}
	got, err := AllocatePort(ctx, store, pool, sandboxA, 0, probe)
	if err != nil {
		t.Fatalf("the loser of the race must get another port: %v", err)
	}
	reserved, _ := store.Reserved(ctx)
	if reserved[got] != sandboxA || len(reserved) != 2 {
		t.Fatalf("reservations = %v (A got %d)", reserved, got)
	}
}

// Review improvement A-I1: the operator key carries the control command as
// a key option, a second lock beside the sshd ForceCommand.
func TestOperatorLinesCarryTheControlCommand(t *testing.T) {
	op, _ := testKey(t, "op-laptop")
	m := manifest(t, op)
	m.Entries[0].Scope = EntryScopeRemoteControl
	p := policy()
	p.OperatorAccount = "smith-operator"
	p.ControlCommand = "/usr/local/libexec/smith-control-stdio"
	lines, err := OperatorLines(m, p, op.Type, op.Base64)
	if err != nil || len(lines) != 1 || lines[0] != `command="/usr/local/libexec/smith-control-stdio",restrict `+op.Type+" "+op.Base64+" op-laptop" {
		t.Fatalf("operator lines = %v %v", lines, err)
	}
	for _, bad := range []string{"relative/path", "/usr/local/libexec/smith control", `/x/"quoted"`} {
		p.ControlCommand = bad
		if err := p.Validate(); err == nil {
			t.Fatalf("control command %q must be refused", bad)
		}
	}
}
