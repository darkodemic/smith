package imagerefresh

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/asn1"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"time"

	"github.com/darkodemic/smith/internal/ops"
)

// The identity that signs Codex releases: keyless cosign in the release
// workflow of openai/codex, with GitHub's OIDC issuer. OpenAI does not
// document it; it is read from .github/actions/linux-code-sign and from the
// certificate of rust-v0.163.0 (ADR-0027 section 1, 2026-10-20).
const (
	codexSignerIssuer = "https://token.actions.githubusercontent.com"
	codexSignerPrefix = "https://github.com/openai/codex/.github/workflows/rust-release.yml@refs/tags/rust-v"
)

// Fulcio's extensions for the OIDC issuer: the first holds the raw string,
// the second a DER UTF8String and replaces it.
var (
	oidFulcioIssuerV1 = asn1.ObjectIdentifier{1, 3, 6, 1, 4, 1, 57264, 1, 1}
	oidFulcioIssuerV2 = asn1.ObjectIdentifier{1, 3, 6, 1, 4, 1, 57264, 1, 8}
)

// legacyCosignBundle is the bundle `cosign sign-blob --bundle` writes,
// which is what Codex releases carry next to each binary.
type legacyCosignBundle struct {
	Base64Signature string `json:"base64Signature"`
	Cert            string `json:"cert"`
	RekorBundle     struct {
		SignedEntryTimestamp string `json:"SignedEntryTimestamp"`
		Payload              struct {
			Body           string `json:"body"`
			IntegratedTime int64  `json:"integratedTime"`
			LogIndex       int64  `json:"logIndex"`
			LogID          string `json:"logID"`
		} `json:"Payload"`
	} `json:"rekorBundle"`
}

// cosignBundle is a legacyCosignBundle with its fields decoded.
type cosignBundle struct {
	cert           *x509.Certificate
	signature      []byte
	set            []byte
	body           []byte
	integratedTime int64
	logIndex       int64
	logID          []byte
}

// hashedRekord is the Rekor entry of a signature over an artifact's digest
// (kind hashedrekord, version 0.0.1).
type hashedRekord struct {
	APIVersion string `json:"apiVersion"`
	Kind       string `json:"kind"`
	Spec       struct {
		Data struct {
			Hash struct {
				Algorithm string `json:"algorithm"`
				Value     string `json:"value"`
			} `json:"hash"`
		} `json:"data"`
		Signature struct {
			Content   []byte `json:"content"`
			PublicKey struct {
				Content []byte `json:"content"`
			} `json:"publicKey"`
		} `json:"signature"`
	} `json:"spec"`
}

// rekorSETPayload is what Rekor signs as an entry's signed entry timestamp.
// The fields are in key order and hold only base64 and hex strings and
// integers, so json.Marshal writes the RFC 8785 canonical form Rekor signs.
type rekorSETPayload struct {
	Body           string `json:"body"`
	IntegratedTime int64  `json:"integratedTime"`
	LogID          string `json:"logID"`
	LogIndex       int64  `json:"logIndex"`
}

// verifyCodexBinary checks a Codex binary against its release's sigstore
// bundle: a Fulcio certificate for the release workflow at the version's
// tag, a signature over the binary, and a Rekor entry for both.
func verifyCodexBinary(trusted *TrustedRoot, bundleJSON []byte, binaryPath, version string) error {
	sum, err := fileSHA256(binaryPath)
	if err != nil {
		return ops.Wrap(ops.CategoryBackend, err, "cannot hash "+binaryPath)
	}
	digest, _ := hex.DecodeString(sum)
	return verifyCodexDigest(trusted, bundleJSON, digest, version)
}

// verifyCodexDigest is verifyCodexBinary for the SHA-256 of the binary.
func verifyCodexDigest(trusted *TrustedRoot, bundleJSON, digest []byte, version string) error {
	b, err := parseCosignBundle(bundleJSON)
	if err != nil {
		return err
	}
	if err := verifyCosignBundle(trusted, b, digest, codexSignerIssuer, codexSignerPrefix+version); err != nil {
		return ops.New(ops.CategoryPrecondition, "Codex "+version+" does not verify against its sigstore bundle: "+err.Error())
	}
	return nil
}

func parseCosignBundle(data []byte) (*cosignBundle, error) {
	var l legacyCosignBundle
	if err := json.Unmarshal(data, &l); err != nil {
		return nil, ops.Wrap(ops.CategoryBackend, err, "the sigstore bundle does not parse")
	}
	certPEM, err := base64.StdEncoding.DecodeString(l.Cert)
	if err != nil {
		return nil, ops.Wrap(ops.CategoryBackend, err, "the bundle's certificate is not base64")
	}
	cert, err := parsePEMCertificate(certPEM)
	if err != nil {
		return nil, ops.Wrap(ops.CategoryBackend, err, "the bundle's certificate")
	}
	b := &cosignBundle{cert: cert, integratedTime: l.RekorBundle.Payload.IntegratedTime, logIndex: l.RekorBundle.Payload.LogIndex}
	if b.signature, err = base64.StdEncoding.DecodeString(l.Base64Signature); err != nil {
		return nil, ops.Wrap(ops.CategoryBackend, err, "the bundle's signature is not base64")
	}
	if b.set, err = base64.StdEncoding.DecodeString(l.RekorBundle.SignedEntryTimestamp); err != nil {
		return nil, ops.Wrap(ops.CategoryBackend, err, "the bundle's signed entry timestamp is not base64")
	}
	if b.body, err = base64.StdEncoding.DecodeString(l.RekorBundle.Payload.Body); err != nil {
		return nil, ops.Wrap(ops.CategoryBackend, err, "the bundle's Rekor entry is not base64")
	}
	if b.logID, err = hex.DecodeString(l.RekorBundle.Payload.LogID); err != nil {
		return nil, ops.Wrap(ops.CategoryBackend, err, "the bundle's Rekor log ID is not hex")
	}
	return b, nil
}

// parsePEMCertificate takes exactly one PEM certificate.
func parsePEMCertificate(data []byte) (*x509.Certificate, error) {
	block, rest := pem.Decode(data)
	if block == nil || block.Type != "CERTIFICATE" || len(bytes.TrimSpace(rest)) != 0 {
		return nil, errors.New("not a single PEM certificate")
	}
	return x509.ParseCertificate(block.Bytes)
}

// verifyCosignBundle checks what sigstore-go checked for this bundle with a
// transparency log threshold of one and the log's integrated time as the
// only observed time:
//
//  1. a Rekor v1 log of the trusted root signed the entry, and its key was
//     valid at the integrated time;
//  2. the entry records this bundle: a SHA-256 hashedrekord of the
//     artifact's digest with the bundle's signature and certificate;
//  3. the certificate chains to a Fulcio authority of the trusted root for
//     code signing at the integrated time, so it was valid then;
//  4. the certificate names the expected workflow and OIDC issuer;
//  5. its key signed the artifact's digest.
func verifyCosignBundle(trusted *TrustedRoot, b *cosignBundle, digest []byte, issuer, san string) error {
	logged, err := verifyRekorSET(trusted, b)
	if err != nil {
		return err
	}
	if err := matchRekorEntry(b, digest); err != nil {
		return err
	}
	if err := verifyFulcioChain(trusted, b.cert, logged); err != nil {
		return err
	}
	if err := matchFulcioIdentity(b.cert, issuer, san); err != nil {
		return err
	}
	key, ok := b.cert.PublicKey.(*ecdsa.PublicKey)
	if !ok {
		return fmt.Errorf("the certificate's key is %T, not ECDSA", b.cert.PublicKey)
	}
	if len(digest) != sha256.Size || !ecdsa.VerifyASN1(key, digest, b.signature) {
		return errors.New("the signature does not match the artifact")
	}
	return nil
}

// verifyRekorSET checks the signed entry timestamp and returns the time the
// log integrated the entry.
func verifyRekorSET(trusted *TrustedRoot, b *cosignBundle) (time.Time, error) {
	logID := hex.EncodeToString(b.logID)
	log, ok := trusted.tlogs[logID]
	if !ok {
		return time.Time{}, fmt.Errorf("the Rekor log %s is not in Sigstore's trusted root", logID)
	}
	logged := time.Unix(b.integratedTime, 0)
	if b.integratedTime <= 0 || !log.validFor.contains(logged) {
		return time.Time{}, fmt.Errorf("the Rekor log's key was not valid at the entry's time %s", logged.UTC().Format(time.RFC3339))
	}
	payload, err := json.Marshal(rekorSETPayload{
		Body:           base64.StdEncoding.EncodeToString(b.body),
		IntegratedTime: b.integratedTime,
		LogID:          logID,
		LogIndex:       b.logIndex,
	})
	if err != nil {
		return time.Time{}, err
	}
	hash := sha256.Sum256(payload)
	if !ecdsa.VerifyASN1(log.key, hash[:], b.set) {
		return time.Time{}, errors.New("the Rekor signed entry timestamp does not verify")
	}
	return logged, nil
}

// matchRekorEntry checks that the logged entry is this bundle's signature
// over this artifact.
func matchRekorEntry(b *cosignBundle, digest []byte) error {
	var e hashedRekord
	if err := json.Unmarshal(b.body, &e); err != nil {
		return fmt.Errorf("the Rekor entry does not parse: %w", err)
	}
	if e.Kind != "hashedrekord" || e.APIVersion != "0.0.1" {
		return fmt.Errorf("the Rekor entry is %s %s, not hashedrekord 0.0.1", e.Kind, e.APIVersion)
	}
	logged, err := hex.DecodeString(e.Spec.Data.Hash.Value)
	if err != nil || e.Spec.Data.Hash.Algorithm != "sha256" || !bytes.Equal(logged, digest) {
		return fmt.Errorf("the Rekor entry records %s:%s, not the artifact's sha256:%s",
			e.Spec.Data.Hash.Algorithm, e.Spec.Data.Hash.Value, hex.EncodeToString(digest))
	}
	if !bytes.Equal(e.Spec.Signature.Content, b.signature) {
		return errors.New("the Rekor entry records another signature")
	}
	cert, err := parsePEMCertificate(e.Spec.Signature.PublicKey.Content)
	if err != nil || !cert.Equal(b.cert) {
		return errors.New("the Rekor entry records another certificate")
	}
	return nil
}

// verifyFulcioChain checks the certificate against every Fulcio authority
// that was valid at the given time; one chain is enough.
func verifyFulcioChain(trusted *TrustedRoot, cert *x509.Certificate, at time.Time) error {
	for _, ca := range trusted.cas {
		if !ca.validFor.contains(at) {
			continue
		}
		opts := x509.VerifyOptions{
			Roots:         x509.NewCertPool(),
			Intermediates: x509.NewCertPool(),
			CurrentTime:   at,
			KeyUsages:     []x509.ExtKeyUsage{x509.ExtKeyUsageCodeSigning},
		}
		opts.Roots.AddCert(ca.root)
		for _, c := range ca.intermediates {
			opts.Intermediates.AddCert(c)
		}
		if _, err := cert.Verify(opts); err == nil {
			return nil
		}
	}
	return fmt.Errorf("the certificate does not chain to a Fulcio authority for code signing at %s", at.UTC().Format(time.RFC3339))
}

// matchFulcioIdentity requires the certificate's one subject alternative
// name to be san and its OIDC issuer to be issuer.
func matchFulcioIdentity(cert *x509.Certificate, issuer, san string) error {
	if len(cert.URIs) != 1 || len(cert.EmailAddresses)+len(cert.DNSNames)+len(cert.IPAddresses) != 0 {
		return fmt.Errorf("the certificate does not name exactly one workflow, it names %v", cert.URIs)
	}
	if got := cert.URIs[0].String(); got != san {
		return fmt.Errorf("the certificate names %s, not %s", got, san)
	}
	got, err := fulcioIssuer(cert)
	if err != nil {
		return err
	}
	if got != issuer {
		return fmt.Errorf("the certificate's OIDC issuer is %q, not %q", got, issuer)
	}
	return nil
}

// fulcioIssuer reads the OIDC issuer from either extension; when a
// certificate carries both, they must agree.
func fulcioIssuer(cert *x509.Certificate) (string, error) {
	var v1, v2 *string
	for _, e := range cert.Extensions {
		switch {
		case e.Id.Equal(oidFulcioIssuerV1):
			s := string(e.Value)
			v1 = &s
		case e.Id.Equal(oidFulcioIssuerV2):
			var s string
			rest, err := asn1.Unmarshal(e.Value, &s)
			if err != nil || len(rest) != 0 {
				return "", errors.New("the certificate's OIDC issuer extension does not parse")
			}
			v2 = &s
		}
	}
	switch {
	case v1 != nil && v2 != nil && *v1 != *v2:
		return "", fmt.Errorf("the certificate names two OIDC issuers, %q and %q", *v1, *v2)
	case v2 != nil:
		return *v2, nil
	case v1 != nil:
		return *v1, nil
	}
	return "", errors.New("the certificate names no OIDC issuer")
}
