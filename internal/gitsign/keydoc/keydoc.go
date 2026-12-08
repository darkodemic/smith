// Package keydoc is the document smithd hands the in-image supervisor to
// stage commit signing keys into a sandbox (ADR-0035 D3), and the files
// the keys land in. The daemon writes the document, `smith-session-init
// git-signing stage` validates it and writes two files per host under Dir:
// the key, and the git configuration that signs with it. It depends on
// nothing but the standard library so that the helper binary stays small.
//
// The signing configuration lives next to the key on purpose. The sandbox
// user's home is persistent and the key is not: a signing block in the home
// would outlive the key and make git refuse every commit. The home only
// includes the staged file, and git skips an include that is not there.
//
// The document is JSON: {"keys":[{"host":"github.com","private_key":"..."}]}.
// The only writer is Smith itself, so an unknown member, a missing "keys",
// trailing data, an invalid host or key and a host named twice are errors.
package keydoc

import (
	"bytes"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"strings"
)

// Dir is the tmpfs directory that holds the staged keys inside a sandbox
// runtime, below the directory of the git credential.
const Dir = "/run/smith-git/signing"

// DirName is the last element of Dir.
const DirName = "signing"

// Suffix is the file name suffix of a staged key, ConfigSuffix the one of
// the git configuration staged with it.
const (
	Suffix       = ".key"
	ConfigSuffix = ".gitconfig"
)

// AllowedSignersFile is the file, in the sandbox user's home, that names
// the keys git accepts when it verifies a signature. smithd writes it with
// the other git configuration (internal/gitident); the staged configuration
// points at it.
const AllowedSignersFile = "~/.config/git/smith/allowed_signers"

// MaxBytes bounds a document; an ed25519 key is about 400 bytes.
const MaxBytes = 256 << 10

// MaxKeyBytes bounds one private key.
const MaxKeyBytes = 16 << 10

// MaxHostLen bounds a host name. 253 is the longest DNS name; a longer one
// would also not fit a file name with its suffix and the temporary prefix.
const MaxHostLen = 230

// pemType is the PEM block type of an OpenSSH private key file.
const pemType = "OPENSSH PRIVATE KEY"

// Key is the signing key of one forge host.
type Key struct {
	Host string `json:"host"`
	// PrivateKey is the OpenSSH private key file (PEM, unencrypted).
	PrivateKey string `json:"private_key"`
}

type document struct {
	// Keys is a pointer so that a document without the member is told from
	// one with an empty list.
	Keys *[]Key `json:"keys"`
}

// FileName is the name of a host's staged key below Dir.
func FileName(host string) string { return host + Suffix }

// Path is where a host's key is staged: what git gets as user.signingkey.
func Path(host string) string { return Dir + "/" + FileName(host) }

// ConfigFileName is the name of a host's staged git configuration.
func ConfigFileName(host string) string { return host + ConfigSuffix }

// ConfigPath is where a host's signing configuration is staged: what the
// host's file in the sandbox user's home includes.
func ConfigPath(host string) string { return Dir + "/" + ConfigFileName(host) }

// GitConfig is the signing configuration of a host (ADR-0035 D3): commits
// and tags in the repositories that include it are signed with the staged
// key. The user's own files are above it, so `git config commit.gpgsign
// false` turns it off. With tag.gpgSign every new tag is a signed tag, and
// a signed tag has a message: `git tag NAME -m MESSAGE` signs (an empty
// message is accepted), a plain `git tag NAME` is refused by git, which
// asks for -m, and `git tag --no-sign NAME` makes a lightweight tag. What
// the agent is told about this is gitident.SigningNote.
func GitConfig(host string) []byte {
	return []byte("# Written by smithd (ADR-0035): commits and tags in repositories with a remote\n" +
		"# on " + host + " are signed with the key staged next to this file. A signed tag\n" +
		"# has a message: `git tag NAME -m MESSAGE` (the message may be empty);\n" +
		"# `git tag --no-sign NAME` makes a lightweight tag.\n" +
		"[gpg]\n\tformat = ssh\n" +
		"[gpg \"ssh\"]\n\tallowedSignersFile = \"" + AllowedSignersFile + "\"\n" +
		"[user]\n\tsigningkey = \"" + Path(host) + "\"\n" +
		"[commit]\n\tgpgsign = true\n" +
		"[tag]\n\tgpgSign = true\n")
}

// ValidHost reports whether host can name a file below Dir and stand in a
// git configuration unquoted: a host name of letters, digits, dots,
// hyphens and underscores that does not start with a dot or a hyphen.
func ValidHost(host string) error {
	if host == "" || len(host) > MaxHostLen || host[0] == '.' || host[0] == '-' {
		return fmt.Errorf("signing key host %q is not a bare host name", host)
	}
	for i := 0; i < len(host); i++ {
		switch c := host[i]; {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '.', c == '-', c == '_':
		default:
			return fmt.Errorf("signing key host %q is not a bare host name", host)
		}
	}
	return nil
}

// Validate checks that the key can be staged: a usable host and one
// OpenSSH private key block with nothing around it, ending in a newline as
// a key file does.
func (k Key) Validate() error {
	if err := ValidHost(k.Host); err != nil {
		return err
	}
	if len(k.PrivateKey) > MaxKeyBytes {
		return fmt.Errorf("signing key of %s exceeds %d bytes", k.Host, MaxKeyBytes)
	}
	if !strings.HasPrefix(k.PrivateKey, "-----BEGIN "+pemType+"-----") || !strings.HasSuffix(k.PrivateKey, "\n") {
		return fmt.Errorf("signing key of %s is not one OpenSSH private key", k.Host)
	}
	block, rest := pem.Decode([]byte(k.PrivateKey))
	if block == nil || block.Type != pemType || len(block.Bytes) == 0 || len(bytes.TrimSpace(rest)) != 0 {
		return fmt.Errorf("signing key of %s is not one OpenSSH private key", k.Host)
	}
	return nil
}

// Format renders the document for keys.
func Format(keys []Key) ([]byte, error) {
	if err := validate(keys); err != nil {
		return nil, err
	}
	if keys == nil {
		keys = []Key{}
	}
	return json.Marshal(document{Keys: &keys})
}

// Parse decodes a document. Unknown members, a missing "keys", trailing
// data, an invalid key and a host named twice are errors.
func Parse(data []byte) ([]Key, error) {
	if len(data) > MaxBytes {
		return nil, fmt.Errorf("signing key document exceeds %d bytes", MaxBytes)
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var doc document
	if err := dec.Decode(&doc); err != nil {
		// The decoder's message can quote the input, which holds keys.
		return nil, errors.New("signing key document is not valid JSON of the expected shape")
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("signing key document has trailing data")
	}
	if doc.Keys == nil {
		return nil, errors.New("signing key document has no keys member")
	}
	if err := validate(*doc.Keys); err != nil {
		return nil, err
	}
	return *doc.Keys, nil
}

func validate(keys []Key) error {
	seen := map[string]bool{}
	for _, k := range keys {
		if err := k.Validate(); err != nil {
			return err
		}
		if seen[k.Host] {
			return fmt.Errorf("signing key host %s appears twice", k.Host)
		}
		seen[k.Host] = true
	}
	return nil
}
