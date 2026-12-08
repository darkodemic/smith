package gitsign

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestGenerateMakesAnOpenSSHKeyPair(t *testing.T) {
	k, err := Generate(Comment("gh-acme"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.HasPrefix(k.Private, []byte("-----BEGIN OPENSSH PRIVATE KEY-----\n")) {
		t.Fatalf("private key is not an OpenSSH PEM:\n%s", k.Private)
	}
	if !strings.HasPrefix(k.Public, "ssh-ed25519 ") || !strings.HasSuffix(k.Public, " smith gh-acme") || strings.Contains(k.Public, "\n") {
		t.Fatalf("public line = %q", k.Public)
	}
	if !strings.HasPrefix(k.Fingerprint, "SHA256:") {
		t.Fatalf("fingerprint = %q", k.Fingerprint)
	}
	fp, comment, err := ParsePublic(k.Public)
	if err != nil || fp != k.Fingerprint || comment != "smith gh-acme" {
		t.Fatalf("ParsePublic = %q %q %v, want %q", fp, comment, err, k.Fingerprint)
	}
	if Fingerprint(k.Public) != k.Fingerprint || Fingerprint("not a key") != "" {
		t.Fatal("Fingerprint")
	}
	other, _ := Generate("x")
	if other.Fingerprint == k.Fingerprint {
		t.Fatal("two keys share a fingerprint")
	}
	for _, bad := range []string{"", "ssh-ed25519", strings.Repeat("a", MaxPublicKeyLen+1)} {
		if _, _, err := ParsePublic(bad); err == nil {
			t.Errorf("ParsePublic(%q) accepted", bad[:min(len(bad), 20)])
		}
	}
	if got := AllowedSigner("alice@example.com", k.Public+"\n"); got != "alice@example.com namespaces=\"git\" "+k.Public {
		t.Fatalf("AllowedSigner = %q", got)
	}
}

// TestKeyWorksWithSSHKeygen signs and verifies with the real ssh-keygen,
// which is what git runs for gpg.format=ssh: the private key file must load
// and the allowed_signers line must verify the signature.
func TestKeyWorksWithSSHKeygen(t *testing.T) {
	keygen, err := exec.LookPath("ssh-keygen")
	if err != nil {
		t.Skip("ssh-keygen not on the PATH")
	}
	k, err := Generate(Comment("gh-test"))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	keyPath := filepath.Join(dir, "key")
	if err := os.WriteFile(keyPath, k.Private, 0o600); err != nil {
		t.Fatal(err)
	}
	// ssh-keygen -Y sign looks for the public key next to the private one
	// only when the private one cannot be read; with the private file it
	// derives the public half itself.
	msg := filepath.Join(dir, "msg")
	if err := os.WriteFile(msg, []byte("commit payload\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command(keygen, "-Y", "sign", "-f", keyPath, "-n", "git", msg).CombinedOutput(); err != nil {
		t.Fatalf("ssh-keygen -Y sign: %v\n%s", err, out)
	}
	signers := filepath.Join(dir, "allowed_signers")
	if err := os.WriteFile(signers, []byte(AllowedSigner("dev@example.com", k.Public)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	sig, err := os.Open(msg + ".sig")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = sig.Close() }()
	cmd := exec.Command(keygen, "-Y", "verify", "-f", signers, "-I", "dev@example.com", "-n", "git", "-s", msg+".sig")
	cmd.Stdin, _ = os.Open(msg)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("ssh-keygen -Y verify: %v\n%s", err, out)
	}
	// The stored fingerprint is the one ssh-keygen prints.
	out, err := exec.Command(keygen, "-l", "-f", keyPath).CombinedOutput()
	if err != nil || !strings.Contains(string(out), k.Fingerprint) {
		t.Fatalf("ssh-keygen -l = %q %v, want fingerprint %s", out, err, k.Fingerprint)
	}
}
