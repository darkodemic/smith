package access

import (
	"encoding/base64"
	"strings"

	"golang.org/x/crypto/ssh"

	"github.com/darkodemic/smith/internal/ops"
)

// DeviceKey is a validated device public key in canonical form.
type DeviceKey struct {
	Type        string
	Base64      string
	Comment     string
	Fingerprint string
	key         ssh.PublicKey
}

// Line renders "type base64 comment" without any options.
func (k *DeviceKey) Line() string {
	if k.Comment == "" {
		return k.Type + " " + k.Base64
	}
	return k.Type + " " + k.Base64 + " " + k.Comment
}

// KeyOnly renders "type base64", the form matched against %t %k from sshd.
func (k *DeviceKey) KeyOnly() string { return k.Type + " " + k.Base64 }

var allowedKeyTypes = map[string]bool{
	ssh.KeyAlgoED25519:             true,
	ssh.KeyAlgoSKED25519:           true,
	ssh.KeyAlgoECDSA256:            true,
	ssh.KeyAlgoECDSA384:            true,
	ssh.KeyAlgoECDSA521:            true,
	ssh.KeyAlgoSKECDSA256:          true,
	ssh.KeyAlgoRSA:                 true,
	"ssh-rsa-cert-v01@openssh.com": false,
}

// MinRSABits is the smallest accepted RSA modulus.
const MinRSABits = 3072

// MaxCommentLen bounds the device comment.
const MaxCommentLen = 64

// ParseDeviceKey validates one public key line strictly: exactly one line,
// no authorized_keys options in front of the key, an allowed algorithm, a
// canonical base64 blob and a printable comment. Anything else is rejected
// so that a key file can never smuggle options or extra lines into the
// managed authorized_keys.
func ParseDeviceKey(line string) (*DeviceKey, error) {
	if strings.ContainsAny(line, "\r\n\x00") {
		return nil, ops.New(ops.CategoryInvalidInput, "public key must be a single line")
	}
	fields := strings.Fields(line)
	if len(fields) < 2 {
		return nil, ops.New(ops.CategoryInvalidInput, "public key must be \"type base64 [comment]\"")
	}
	keyType := fields[0]
	if !allowedKeyTypes[keyType] {
		return nil, ops.Newf(ops.CategoryInvalidInput, "key type %q is not accepted (use ed25519, ecdsa or rsa>=%d)", keyType, MinRSABits).
			WithRemediation("authorized_keys options are not accepted in front of the key")
	}
	blob, err := base64.StdEncoding.DecodeString(fields[1])
	if err != nil {
		return nil, ops.Wrap(ops.CategoryInvalidInput, err, "public key blob is not valid base64")
	}
	pub, err := ssh.ParsePublicKey(blob)
	if err != nil {
		return nil, ops.Wrap(ops.CategoryInvalidInput, err, "public key blob does not parse")
	}
	if pub.Type() != keyType {
		return nil, ops.Newf(ops.CategoryInvalidInput, "key type %q does not match blob type %q", keyType, pub.Type())
	}
	if keyType == ssh.KeyAlgoRSA {
		if cpk, ok := pub.(ssh.CryptoPublicKey); ok {
			if bits := rsaBits(cpk); bits > 0 && bits < MinRSABits {
				return nil, ops.Newf(ops.CategoryInvalidInput, "rsa key has %d bits; minimum is %d", bits, MinRSABits)
			}
		}
	}
	canonical := base64.StdEncoding.EncodeToString(pub.Marshal())
	if canonical != fields[1] {
		return nil, ops.New(ops.CategoryInvalidInput, "public key blob is not in canonical form")
	}
	comment := strings.Join(fields[2:], " ")
	if err := validateComment(comment); err != nil {
		return nil, err
	}
	return &DeviceKey{Type: keyType, Base64: canonical, Comment: comment, Fingerprint: ssh.FingerprintSHA256(pub), key: pub}, nil
}

func validateComment(c string) error {
	if len(c) > MaxCommentLen {
		return ops.Newf(ops.CategoryInvalidInput, "comment longer than %d characters", MaxCommentLen)
	}
	for _, r := range c {
		if r < 0x20 || r > 0x7e || r == '"' || r == '\'' || r == ',' || r == '\\' {
			return ops.New(ops.CategoryInvalidInput, "comment contains characters that are not allowed")
		}
	}
	return nil
}

// ValidDeviceName restricts device names to a safe identifier.
func ValidDeviceName(s string) bool {
	if s == "" || len(s) > 32 {
		return false
	}
	for i, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
		case (r == '-' || r == '_' || r == '.') && i > 0:
		default:
			return false
		}
	}
	return true
}
