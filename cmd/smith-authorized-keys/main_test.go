package main

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"

	"github.com/darkodemic/smith/internal/access"
)

const (
	sandboxA = "11111111-1111-4111-8111-111111111111"
	hostUUID = "99999999-9999-4999-8999-999999999999"
)

func setup(t *testing.T) (policyPath string, key *access.DeviceKey, other *access.DeviceKey) {
	t.Helper()
	dir := t.TempDir()
	mk := func(comment string) *access.DeviceKey {
		pub, _, _ := ed25519.GenerateKey(rand.Reader)
		sshPub, _ := ssh.NewPublicKey(pub)
		k, err := access.ParseDeviceKey(strings.TrimSpace(string(ssh.MarshalAuthorizedKey(sshPub))) + " " + comment)
		if err != nil {
			t.Fatal(err)
		}
		return k
	}
	key, other = mk("macbook"), mk("stranger")
	m := &access.Manifest{Version: 1, Generation: 3, HostUUID: hostUUID, GatewayAccount: "smith-gateway", AllowedHost: "127.0.0.1",
		Entries: []access.Entry{{DeviceID: "d1", Device: "macbook", KeyType: key.Type, KeyBase64: key.Base64, Fingerprint: key.Fingerprint,
			Grants: []access.SandboxGrant{{SandboxID: sandboxA, Port: 22101}}}}}
	manifestPath := filepath.Join(dir, "manifest.json")
	if err := access.WriteManifest(manifestPath, m); err != nil {
		t.Fatal(err)
	}
	p := access.Policy{GatewayAccount: "smith-gateway", AllowedHost: "127.0.0.1", PortPool: [2]int{22100, 22999}, MaxBytes: 1 << 20, ManifestPath: manifestPath}
	data, _ := json.Marshal(p)
	policyPath = filepath.Join(dir, "policy.json")
	if err := os.WriteFile(policyPath, data, 0o644); err != nil {
		t.Fatal(err)
	}
	return policyPath, key, other
}

func TestGrantedKeyGetsRestrictedLine(t *testing.T) {
	policyPath, key, _ := setup(t)
	var out, errOut bytes.Buffer
	code := run([]string{"smith-gateway", key.Type, key.Base64}, policyPath, &out, &errOut)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
	want := `restrict,port-forwarding,permitopen="127.0.0.1:22101" ` + key.Type + " " + key.Base64 + " macbook\n"
	if out.String() != want {
		t.Fatalf("out = %q, want %q", out.String(), want)
	}
}

func TestUnknownKeyAndOtherUserProduceNothing(t *testing.T) {
	policyPath, _, other := setup(t)
	var out, errOut bytes.Buffer
	if code := run([]string{"smith-gateway", other.Type, other.Base64}, policyPath, &out, &errOut); code != 0 || out.Len() != 0 {
		t.Fatalf("unknown key: exit %d out %q err %q", code, out.String(), errOut.String())
	}
	out.Reset()
	if code := run([]string{"root", other.Type, other.Base64}, policyPath, &out, &errOut); code != 0 || out.Len() != 0 {
		t.Fatalf("other user: exit %d out %q", code, out.String())
	}
}

func TestFailsClosed(t *testing.T) {
	policyPath, key, _ := setup(t)
	var out, errOut bytes.Buffer
	if code := run([]string{"smith-gateway", key.Type}, policyPath, &out, &errOut); code != 1 {
		t.Fatalf("usage exit %d", code)
	}
	if code := run([]string{"smith-gateway", key.Type, key.Base64}, filepath.Join(t.TempDir(), "missing.json"), &out, &errOut); code != 1 || out.Len() != 0 {
		t.Fatalf("missing policy: exit %d out %q", code, out.String())
	}
	// A manifest that violates policy (port outside pool) yields no keys and a non-zero exit.
	p, _ := os.ReadFile(policyPath)
	var pol access.Policy
	_ = json.Unmarshal(p, &pol)
	m, _ := access.ReadManifest(pol.ManifestPath, pol.MaxBytes)
	m.Entries[0].Grants[0].Port = 80
	_ = access.WriteManifest(pol.ManifestPath, m)
	out.Reset()
	if code := run([]string{"smith-gateway", key.Type, key.Base64}, policyPath, &out, &errOut); code != 1 || out.Len() != 0 {
		t.Fatalf("bad manifest: exit %d out %q err %q", code, out.String(), errOut.String())
	}
	if code := run([]string{"smith-gateway", "ssh-ed25519", "not base64"}, policyPath, &out, &errOut); code != 1 {
		t.Fatalf("bad key: exit %d", code)
	}
}

func TestOperatorAccountGetsOnlyRemoteControlKeys(t *testing.T) {
	policyPath, sandboxKey, _ := setup(t)
	// Extend the fixture: an operator key in the manifest and an operator
	// account in the policy, passed through the sshd_config --policy flag.
	var p access.Policy
	data, _ := os.ReadFile(policyPath)
	if err := json.Unmarshal(data, &p); err != nil {
		t.Fatal(err)
	}
	m, err := access.ReadManifest(p.ManifestPath, p.MaxBytes)
	if err != nil {
		t.Fatal(err)
	}
	pub, _, _ := ed25519.GenerateKey(rand.Reader)
	sshPub, _ := ssh.NewPublicKey(pub)
	opKey, err := access.ParseDeviceKey(strings.TrimSpace(string(ssh.MarshalAuthorizedKey(sshPub))) + " op-laptop")
	if err != nil {
		t.Fatal(err)
	}
	m.Entries = append(m.Entries, access.Entry{DeviceID: "d2", Device: "op-laptop", KeyType: opKey.Type, KeyBase64: opKey.Base64, Fingerprint: opKey.Fingerprint, Scope: access.EntryScopeRemoteControl})
	if err := access.WriteManifest(p.ManifestPath, m); err != nil {
		t.Fatal(err)
	}
	p.OperatorAccount = "smith-operator"
	data, _ = json.Marshal(p)
	if err := os.WriteFile(policyPath, data, 0o644); err != nil {
		t.Fatal(err)
	}

	var out, errb bytes.Buffer
	if code := run([]string{"--policy", policyPath, "smith-operator", opKey.Type, opKey.Base64}, "", &out, &errb); code != 0 {
		t.Fatalf("operator key: exit %d %s", code, errb.String())
	}
	if got := strings.TrimSpace(out.String()); got != "restrict "+opKey.Type+" "+opKey.Base64+" op-laptop" {
		t.Fatalf("operator line = %q", got)
	}
	out.Reset()
	if code := run([]string{"--policy", policyPath, "smith-operator", sandboxKey.Type, sandboxKey.Base64}, "", &out, &errb); code != 0 || out.Len() != 0 {
		t.Fatalf("sandbox key on the operator account must print nothing: %d %q", code, out.String())
	}
	if code := run([]string{"--policy", policyPath, "smith-gateway", opKey.Type, opKey.Base64}, "", &out, &errb); code != 0 || out.Len() != 0 {
		t.Fatalf("operator key on the gateway account must print nothing: %d %q", code, out.String())
	}
	if code := run([]string{"--policy", policyPath, "extra", "smith-operator", opKey.Type, opKey.Base64}, "", &out, &errb); code == 0 {
		t.Fatal("malformed argument list must fail")
	}
}
