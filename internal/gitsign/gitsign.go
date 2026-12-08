// Package gitsign makes and describes the SSH key a git-forge profile signs
// commits with (ADR-0035 D1). smithd generates the key: the private half
// goes to the secret store and is staged into sandboxes next to the token,
// the public half is forge metadata that the forge account learns and that
// `auth inspect` shows. Nothing here talks to a forge or touches a disk.
package gitsign

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"errors"
	"fmt"
	"strings"

	"golang.org/x/crypto/ssh"
)

// Key is a freshly generated signing key pair.
type Key struct {
	// Private is the OpenSSH private key file (PEM, unencrypted), as
	// `ssh-keygen -Y sign` reads it.
	Private []byte
	// Public is the one-line authorized_keys form with the comment, without
	// a trailing newline: what a forge's "add key" form takes.
	Public string
	// Fingerprint is the SHA256 fingerprint forges and ssh-keygen show.
	Fingerprint string
}

// MaxPublicKeyLen bounds a stored public key line; an ed25519 line with a
// comment is under 150 bytes.
const MaxPublicKeyLen = 1024

// Comment is the key comment of a profile's key: it is also the title the
// forge shows, so the operator sees which profile a key belongs to.
func Comment(alias string) string { return "smith " + alias }

// Generate makes an ed25519 key with the comment.
func Generate(comment string) (*Key, error) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("generate signing key: %w", err)
	}
	block, err := ssh.MarshalPrivateKey(priv, comment)
	if err != nil {
		return nil, fmt.Errorf("encode signing key: %w", err)
	}
	sshPub, err := ssh.NewPublicKey(pub)
	if err != nil {
		return nil, fmt.Errorf("encode signing key: %w", err)
	}
	line := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(sshPub)))
	if comment != "" {
		line += " " + comment
	}
	return &Key{Private: pem.EncodeToMemory(block), Public: line, Fingerprint: ssh.FingerprintSHA256(sshPub)}, nil
}

// ParsePublic validates a stored public key line and returns its
// fingerprint and comment.
func ParsePublic(line string) (fingerprint, comment string, err error) {
	line = strings.TrimSpace(line)
	if line == "" {
		return "", "", errors.New("empty public key")
	}
	if len(line) > MaxPublicKeyLen {
		return "", "", errors.New("public key line is too long")
	}
	pub, comment, _, _, err := ssh.ParseAuthorizedKey([]byte(line))
	if err != nil {
		return "", "", fmt.Errorf("public key is not an OpenSSH key line: %w", err)
	}
	return ssh.FingerprintSHA256(pub), comment, nil
}

// Fingerprint is the SHA256 fingerprint of a public key line, or "" when
// the line does not parse.
func Fingerprint(line string) string {
	fp, _, err := ParsePublic(line)
	if err != nil {
		return ""
	}
	return fp
}

// AllowedSigner renders one allowed_signers line (ssh-keygen(1), "ALLOWED
// SIGNERS"): the principal is the committer email, the namespace is git's.
// git uses the file to verify signatures locally (gpg.ssh.allowedSignersFile).
func AllowedSigner(email, publicKey string) string {
	return email + " namespaces=\"git\" " + strings.TrimSpace(publicKey)
}
