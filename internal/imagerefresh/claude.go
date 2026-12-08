package imagerefresh

import (
	"bytes"
	"context"
	_ "embed" // the release signing key
	"encoding/hex"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/ProtonMail/go-crypto/openpgp"

	"github.com/darkodemic/smith/internal/ops"
)

// claudeBase is the official release channel claude.ai/install.sh uses.
const claudeBase = "https://downloads.claude.ai/claude-code-releases"

// claudeKeyFingerprint is the fingerprint of Anthropic's "Claude Code
// Release Signing" key, published at downloads.claude.ai/keys/claude-code.asc
// and checked against that file on 2026-10-20. The embedded key must carry
// exactly this fingerprint, so a swapped file fails the build's tests and
// every refresh rather than being trusted.
const claudeKeyFingerprint = "31DDDE24DDFAB679F42D7BD2BAA929FF1A7ECACE"

//go:embed keys/claude-code.asc
var claudeKeyArmored []byte

// claudeManifest is <base>/<version>/manifest.json.
type claudeManifest struct {
	Version   string    `json:"version"`
	BuildDate time.Time `json:"buildDate"`
	Platforms map[string]struct {
		Binary   string `json:"binary"`
		Checksum string `json:"checksum"`
		Size     int64  `json:"size"`
	} `json:"platforms"`
}

type claudeSource struct {
	f        *Fetcher
	base     string
	platform string
	keyring  openpgp.EntityList
}

func newClaudeSource(f *Fetcher, platform string) (*claudeSource, error) {
	keyring, err := claudeKeyring()
	if err != nil {
		return nil, err
	}
	return &claudeSource{f: f, base: claudeBase, platform: platform, keyring: keyring}, nil
}

func claudeKeyring() (openpgp.EntityList, error) {
	keyring, err := openpgp.ReadArmoredKeyRing(bytes.NewReader(claudeKeyArmored))
	if err != nil {
		return nil, ops.Wrap(ops.CategoryInternal, err, "the embedded Claude Code release key does not parse")
	}
	if len(keyring) != 1 || strings.ToUpper(hex.EncodeToString(keyring[0].PrimaryKey.Fingerprint)) != claudeKeyFingerprint {
		return nil, ops.New(ops.CategoryInternal, "the embedded Claude Code release key is not the one with fingerprint "+claudeKeyFingerprint)
	}
	return keyring, nil
}

// pick reads the channel pointer, then the version's manifest, and accepts
// the manifest only with a valid signature by the pinned key.
func (s *claudeSource) pick(ctx context.Context, p Policy, now time.Time) (*candidate, string, error) {
	pointer, err := s.f.Bytes(ctx, s.base+"/"+p.Channel, nil)
	if err != nil {
		return nil, "", err
	}
	version := strings.TrimSpace(string(pointer))
	if !p.Acceptable(version) {
		return nil, fmt.Sprintf("the %s channel offers %q, which is below the pin %s or outside its major version", p.Channel, version, p.Floor), nil
	}
	manifestURL := s.base + "/" + version + "/manifest.json"
	manifest, err := s.f.Bytes(ctx, manifestURL, nil)
	if err != nil {
		return nil, "", err
	}
	sig, err := s.f.Bytes(ctx, manifestURL+".sig", nil)
	if err != nil {
		return nil, "", err
	}
	if err := checkSignature(s.keyring, manifest, sig); err != nil {
		return nil, "", ops.Wrap(ops.CategoryPrecondition, err, "the manifest of Claude Code "+version+" is not signed by the release key "+claudeKeyFingerprint+": "+err.Error())
	}
	var m claudeManifest
	if err := json.Unmarshal(manifest, &m); err != nil {
		return nil, "", ops.Wrap(ops.CategoryBackend, err, "the manifest of Claude Code "+version+" does not parse")
	}
	if m.Version != version {
		return nil, "", ops.Newf(ops.CategoryPrecondition, "the %s channel points at %s, but that version's signed manifest says %s", p.Channel, version, m.Version)
	}
	plat, ok := m.Platforms[s.platform]
	if !ok || len(plat.Checksum) != 64 {
		return nil, "", ops.Newf(ops.CategoryBackend, "the manifest of Claude Code %s has no SHA-256 for %s", version, s.platform)
	}
	if age := now.Sub(m.BuildDate); age < p.MinAge {
		return nil, fmt.Sprintf("Claude Code %s from the %s channel is %s old, younger than min_age %s", version, p.Channel, age.Round(time.Minute), p.MinAge), nil
	}
	return &candidate{
		version:     version,
		publishedAt: m.BuildDate,
		url:         s.base + "/" + version + "/" + s.platform + "/claude",
		sha256:      strings.ToLower(plat.Checksum),
		verified:    []string{"manifest.json signed by Anthropic's release key " + claudeKeyFingerprint, "SHA-256 from the signed manifest"},
	}, "", nil
}

// checkSignature verifies a detached signature, ASCII-armored (what
// downloads.claude.ai serves) or binary.
func checkSignature(keyring openpgp.EntityList, signed, sig []byte) error {
	var err error
	if bytes.HasPrefix(bytes.TrimSpace(sig), []byte("-----BEGIN PGP SIGNATURE-----")) {
		_, err = openpgp.CheckArmoredDetachedSignature(keyring, bytes.NewReader(signed), bytes.NewReader(sig), nil)
	} else {
		_, err = openpgp.CheckDetachedSignature(keyring, bytes.NewReader(signed), bytes.NewReader(sig), nil)
	}
	return err
}

func (s *claudeSource) fetch(ctx context.Context, _ Policy, c *candidate, dir string) (*Release, error) {
	bin := filepath.Join(dir, "claude")
	sum, err := s.f.Download(ctx, c.url, bin, c.sha256)
	if err != nil {
		return nil, err
	}
	return &Release{Component: ClaudeCode, Version: c.version, URL: c.url, SHA256: sum, PublishedAt: c.publishedAt,
		Verified: strings.Join(c.verified, "; "), Binary: bin, BinarySHA256: sum}, nil
}
