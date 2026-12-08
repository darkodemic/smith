package imagerefresh

import (
	"bytes"
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/asn1"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"net/url"
	"strings"
	"testing"
	"time"
)

// sigstoreFixture is a Sigstore of its own: a Fulcio root and intermediate,
// a Rekor log key and a signer, so that each check of verifyCosignBundle
// can be broken on its own.
type sigstoreFixture struct {
	t                    *testing.T
	rootKey, interKey    *ecdsa.PrivateKey
	rekorKey, signerKey  *ecdsa.PrivateKey
	otherKey             *ecdsa.PrivateKey
	root, inter, otherCA *x509.Certificate
	logged               time.Time
	digest               []byte
}

const fixtureVersion = "0.163.0"

// sigstoreCase changes one stage of a fixture's bundle: the signer's
// certificate, the logged entry before Rekor signs it, the bundle after,
// or the trusted root.
type sigstoreCase struct {
	leaf   func(f *sigstoreFixture, tmpl *x509.Certificate)
	entry  func(f *sigstoreFixture, e map[string]any)
	bundle func(f *sigstoreFixture, b *legacyCosignBundle)
	root   func(f *sigstoreFixture, r *rootSpec)
	// signer signs the artifact instead of the certificate's key; setKey
	// signs the entry timestamp instead of the log's key.
	signer, setKey *ecdsa.PrivateKey
	// leafKey is the certificate's key instead of the signer's.
	leafKey crypto.PublicKey
	// digest is what the caller verifies against, when not the artifact.
	digest []byte
}

// rootSpec is the trusted root a case verifies against.
type rootSpec struct {
	chain              []*x509.Certificate
	caStart, caEnd     time.Time
	logStart, logEnd   time.Time
	logKey             *ecdsa.PublicKey
	logKeyDetails      string
	mediaType          string
	extraEd25519Rekor2 bool
}

func newSigstoreFixture(t *testing.T) *sigstoreFixture {
	t.Helper()
	f := &sigstoreFixture{t: t, logged: time.Date(2026, 10, 20, 12, 0, 0, 0, time.UTC)}
	f.rootKey, f.interKey, f.rekorKey, f.signerKey, f.otherKey = f.key(), f.key(), f.key(), f.key(), f.key()
	ca := func(serial int64, name string, key *ecdsa.PrivateKey, parent *x509.Certificate, parentKey *ecdsa.PrivateKey) *x509.Certificate {
		tmpl := &x509.Certificate{
			SerialNumber:          big.NewInt(serial),
			Subject:               pkix.Name{CommonName: name, Organization: []string{"sigstore.test"}},
			NotBefore:             time.Date(2021, 1, 1, 0, 0, 0, 0, time.UTC),
			NotAfter:              time.Date(2031, 1, 1, 0, 0, 0, 0, time.UTC),
			IsCA:                  true,
			BasicConstraintsValid: true,
			KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		}
		if parent == nil {
			parent, parentKey = tmpl, key
		} else {
			tmpl.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageCodeSigning}
		}
		return f.cert(tmpl, parent, &key.PublicKey, parentKey)
	}
	f.root = ca(1, "sigstore", f.rootKey, nil, nil)
	f.inter = ca(2, "sigstore-intermediate", f.interKey, f.root, f.rootKey)
	f.otherCA = ca(3, "other", f.otherKey, nil, nil)
	sum := sha256.Sum256([]byte("codex binary"))
	f.digest = sum[:]
	return f
}

func (f *sigstoreFixture) key() *ecdsa.PrivateKey {
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		f.t.Fatal(err)
	}
	return k
}

func (f *sigstoreFixture) cert(tmpl, parent *x509.Certificate, pub crypto.PublicKey, signer *ecdsa.PrivateKey) *x509.Certificate {
	der, err := x509.CreateCertificate(rand.Reader, tmpl, parent, pub, signer)
	if err != nil {
		f.t.Fatal(err)
	}
	c, err := x509.ParseCertificate(der)
	if err != nil {
		f.t.Fatal(err)
	}
	return c
}

func fulcioIssuerExtensions(f *sigstoreFixture, v1, v2 string) []pkix.Extension {
	var exts []pkix.Extension
	if v1 != "" {
		exts = append(exts, pkix.Extension{Id: oidFulcioIssuerV1, Value: []byte(v1)})
	}
	if v2 != "" {
		der, err := asn1.MarshalWithParams(v2, "utf8")
		if err != nil {
			f.t.Fatal(err)
		}
		exts = append(exts, pkix.Extension{Id: oidFulcioIssuerV2, Value: der})
	}
	return exts
}

func pemCert(c *x509.Certificate) []byte {
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: c.Raw})
}

// make builds the trusted root and the bundle a case describes; with no
// changes the bundle is a valid one for fixtureVersion.
func (f *sigstoreFixture) make(c sigstoreCase) (*TrustedRoot, []byte, []byte) {
	f.t.Helper()
	san, _ := url.Parse(codexSignerPrefix + fixtureVersion)
	tmpl := &x509.Certificate{
		SerialNumber:    big.NewInt(42),
		NotBefore:       f.logged.Add(-5 * time.Minute),
		NotAfter:        f.logged.Add(5 * time.Minute),
		KeyUsage:        x509.KeyUsageDigitalSignature,
		ExtKeyUsage:     []x509.ExtKeyUsage{x509.ExtKeyUsageCodeSigning},
		URIs:            []*url.URL{san},
		ExtraExtensions: fulcioIssuerExtensions(f, codexSignerIssuer, codexSignerIssuer),
	}
	if c.leaf != nil {
		c.leaf(f, tmpl)
	}
	var leafKey crypto.PublicKey = &f.signerKey.PublicKey
	if c.leafKey != nil {
		leafKey = c.leafKey
	}
	leaf := f.cert(tmpl, f.inter, leafKey, f.interKey)

	signer := f.signerKey
	if c.signer != nil {
		signer = c.signer
	}
	sig, err := ecdsa.SignASN1(rand.Reader, signer, f.digest)
	if err != nil {
		f.t.Fatal(err)
	}
	entry := map[string]any{
		"apiVersion": "0.0.1",
		"kind":       "hashedrekord",
		"spec": map[string]any{
			"data": map[string]any{"hash": map[string]any{"algorithm": "sha256", "value": hex.EncodeToString(f.digest)}},
			"signature": map[string]any{
				"content":   base64.StdEncoding.EncodeToString(sig),
				"publicKey": map[string]any{"content": base64.StdEncoding.EncodeToString(pemCert(leaf))},
			},
		},
	}
	if c.entry != nil {
		c.entry(f, entry)
	}
	body, err := json.Marshal(entry)
	if err != nil {
		f.t.Fatal(err)
	}

	logDER, err := x509.MarshalPKIXPublicKey(&f.rekorKey.PublicKey)
	if err != nil {
		f.t.Fatal(err)
	}
	logID := sha256.Sum256(logDER)
	payload, err := json.Marshal(rekorSETPayload{
		Body:           base64.StdEncoding.EncodeToString(body),
		IntegratedTime: f.logged.Unix(),
		LogID:          hex.EncodeToString(logID[:]),
		LogIndex:       7,
	})
	if err != nil {
		f.t.Fatal(err)
	}
	setKey := f.rekorKey
	if c.setKey != nil {
		setKey = c.setKey
	}
	payloadHash := sha256.Sum256(payload)
	set, err := ecdsa.SignASN1(rand.Reader, setKey, payloadHash[:])
	if err != nil {
		f.t.Fatal(err)
	}
	var b legacyCosignBundle
	b.Base64Signature = base64.StdEncoding.EncodeToString(sig)
	b.Cert = base64.StdEncoding.EncodeToString(pemCert(leaf))
	b.RekorBundle.SignedEntryTimestamp = base64.StdEncoding.EncodeToString(set)
	b.RekorBundle.Payload.Body = base64.StdEncoding.EncodeToString(body)
	b.RekorBundle.Payload.IntegratedTime = f.logged.Unix()
	b.RekorBundle.Payload.LogIndex = 7
	b.RekorBundle.Payload.LogID = hex.EncodeToString(logID[:])
	if c.bundle != nil {
		c.bundle(f, &b)
	}
	bundleJSON, err := json.Marshal(b)
	if err != nil {
		f.t.Fatal(err)
	}

	r := rootSpec{
		chain:         []*x509.Certificate{f.inter, f.root},
		caStart:       time.Date(2021, 1, 1, 0, 0, 0, 0, time.UTC),
		logStart:      time.Date(2021, 1, 1, 0, 0, 0, 0, time.UTC),
		logKey:        &f.rekorKey.PublicKey,
		logKeyDetails: "PKIX_ECDSA_P256_SHA_256",
		mediaType:     trustedRootMediaType,
	}
	if c.root != nil {
		c.root(f, &r)
	}
	rootJSON := r.json(f.t, logID[:])
	trusted, err := ParseTrustedRoot(rootJSON)
	if err != nil {
		f.t.Fatal(err)
	}
	digest := f.digest
	if c.digest != nil {
		digest = c.digest
	}
	return trusted, bundleJSON, digest
}

func (r rootSpec) json(t *testing.T, logID []byte) []byte {
	t.Helper()
	period := func(start, end time.Time) map[string]any {
		p := map[string]any{"start": start}
		if !end.IsZero() {
			p["end"] = end
		}
		return p
	}
	logDER, err := x509.MarshalPKIXPublicKey(r.logKey)
	if err != nil {
		t.Fatal(err)
	}
	var certs []any
	for _, c := range r.chain {
		certs = append(certs, map[string]any{"rawBytes": c.Raw})
	}
	tlogs := []any{map[string]any{
		"baseUrl":       "https://rekor.test",
		"hashAlgorithm": "SHA2_256",
		"publicKey":     map[string]any{"rawBytes": logDER, "keyDetails": r.logKeyDetails, "validFor": period(r.logStart, r.logEnd)},
		"logId":         map[string]any{"keyId": logID},
	}}
	if r.extraEd25519Rekor2 {
		pub, _, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		der, err := x509.MarshalPKIXPublicKey(pub)
		if err != nil {
			t.Fatal(err)
		}
		tlogs = append(tlogs, map[string]any{
			"baseUrl":       "https://log2025-1.rekor.test",
			"hashAlgorithm": "SHA2_256",
			"publicKey":     map[string]any{"rawBytes": der, "keyDetails": "PKIX_ED25519", "validFor": period(r.logStart, time.Time{})},
			"logId":         map[string]any{"keyId": []byte("rekor v2 checkpoint key")},
		})
	}
	data, err := json.Marshal(map[string]any{
		"mediaType": r.mediaType,
		"tlogs":     tlogs,
		"certificateAuthorities": []any{map[string]any{
			"uri":       "https://fulcio.test",
			"certChain": map[string]any{"certificates": certs},
			"validFor":  period(r.caStart, r.caEnd),
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func setEntrySpec(e map[string]any, path string, v any) {
	keys := strings.Split(path, ".")
	m := e
	for _, k := range keys[:len(keys)-1] {
		m = m[k].(map[string]any)
	}
	m[keys[len(keys)-1]] = v
}

func TestCosignBundleChecks(t *testing.T) {
	f := newSigstoreFixture(t)
	later := f.logged.Add(time.Hour)
	earlier := f.logged.Add(-time.Hour)
	cases := []struct {
		name string
		c    sigstoreCase
		want string // empty: the bundle verifies
	}{
		{name: "valid", c: sigstoreCase{}},
		{name: "issuer in the v1 extension only", c: sigstoreCase{leaf: func(f *sigstoreFixture, c *x509.Certificate) {
			c.ExtraExtensions = fulcioIssuerExtensions(f, codexSignerIssuer, "")
		}}},
		{name: "issuer in the v2 extension only", c: sigstoreCase{leaf: func(f *sigstoreFixture, c *x509.Certificate) {
			c.ExtraExtensions = fulcioIssuerExtensions(f, "", codexSignerIssuer)
		}}},
		{name: "a newer trusted root next to the logs it can use", c: sigstoreCase{root: func(_ *sigstoreFixture, r *rootSpec) {
			r.extraEd25519Rekor2 = true
		}}},

		// 1. the log signed the entry
		{name: "entry timestamp by another key", want: "signed entry timestamp does not verify", c: sigstoreCase{setKey: f.otherKey}},
		{name: "integrated time changed after logging", want: "signed entry timestamp does not verify", c: sigstoreCase{bundle: func(_ *sigstoreFixture, b *legacyCosignBundle) {
			b.RekorBundle.Payload.IntegratedTime++
		}}},
		{name: "log index changed after logging", want: "signed entry timestamp does not verify", c: sigstoreCase{bundle: func(_ *sigstoreFixture, b *legacyCosignBundle) {
			b.RekorBundle.Payload.LogIndex++
		}}},
		{name: "entry changed after logging", want: "signed entry timestamp does not verify", c: sigstoreCase{bundle: func(_ *sigstoreFixture, b *legacyCosignBundle) {
			body, _ := base64.StdEncoding.DecodeString(b.RekorBundle.Payload.Body)
			b.RekorBundle.Payload.Body = base64.StdEncoding.EncodeToString(append(body, ' '))
		}}},
		{name: "log not in the trusted root", want: "is not in Sigstore's trusted root", c: sigstoreCase{bundle: func(_ *sigstoreFixture, b *legacyCosignBundle) {
			b.RekorBundle.Payload.LogID = strings.Repeat("ab", 32)
		}}},
		{name: "log key not valid yet", want: "log's key was not valid", c: sigstoreCase{root: func(_ *sigstoreFixture, r *rootSpec) {
			r.logStart = later
		}}},
		{name: "no integrated time", want: "log's key was not valid", c: sigstoreCase{bundle: func(_ *sigstoreFixture, b *legacyCosignBundle) {
			b.RekorBundle.Payload.IntegratedTime = 0
		}}},
		{name: "entry in a Rekor v2 log", want: "is not in Sigstore's trusted root", c: sigstoreCase{
			root: func(_ *sigstoreFixture, r *rootSpec) { r.extraEd25519Rekor2 = true },
			bundle: func(_ *sigstoreFixture, b *legacyCosignBundle) {
				b.RekorBundle.Payload.LogID = hex.EncodeToString([]byte("rekor v2 checkpoint key"))
			},
		}},
		{name: "log key retired", want: "log's key was not valid", c: sigstoreCase{root: func(_ *sigstoreFixture, r *rootSpec) {
			r.logEnd = earlier
		}}},

		// 2. the entry is this bundle
		{name: "entry for another artifact", want: "Rekor entry records sha256:", c: sigstoreCase{entry: func(_ *sigstoreFixture, e map[string]any) {
			setEntrySpec(e, "spec.data.hash.value", strings.Repeat("00", 32))
		}}},
		{name: "artifact other than the logged one", want: "Rekor entry records sha256:", c: sigstoreCase{digest: bytes.Repeat([]byte{1}, 32)}},
		{name: "entry with another hash algorithm", want: "Rekor entry records sha512:", c: sigstoreCase{entry: func(_ *sigstoreFixture, e map[string]any) {
			setEntrySpec(e, "spec.data.hash.algorithm", "sha512")
		}}},
		{name: "entry of another kind", want: "not hashedrekord 0.0.1", c: sigstoreCase{entry: func(_ *sigstoreFixture, e map[string]any) {
			e["kind"] = "rekord"
		}}},
		{name: "entry with another signature", want: "records another signature", c: sigstoreCase{entry: func(_ *sigstoreFixture, e map[string]any) {
			setEntrySpec(e, "spec.signature.content", base64.StdEncoding.EncodeToString([]byte("other")))
		}}},
		{name: "entry with a second certificate", want: "records another certificate", c: sigstoreCase{entry: func(f *sigstoreFixture, e map[string]any) {
			spec := e["spec"].(map[string]any)["signature"].(map[string]any)
			content, _ := base64.StdEncoding.DecodeString(spec["publicKey"].(map[string]any)["content"].(string))
			spec["publicKey"] = map[string]any{"content": base64.StdEncoding.EncodeToString(append(content, pemCert(f.inter)...))}
		}}},
		{name: "entry with another certificate", want: "records another certificate", c: sigstoreCase{entry: func(f *sigstoreFixture, e map[string]any) {
			setEntrySpec(e, "spec.signature.publicKey", map[string]any{"content": base64.StdEncoding.EncodeToString(pemCert(f.inter))})
		}}},

		// 3. the certificate chains to Fulcio for code signing at that time
		{name: "certificate from another authority", want: "does not chain to a Fulcio authority", c: sigstoreCase{root: func(f *sigstoreFixture, r *rootSpec) {
			r.chain = []*x509.Certificate{f.otherCA}
		}}},
		{name: "authority not valid yet", want: "does not chain to a Fulcio authority", c: sigstoreCase{root: func(_ *sigstoreFixture, r *rootSpec) {
			r.caStart = later
		}}},
		{name: "authority retired", want: "does not chain to a Fulcio authority", c: sigstoreCase{root: func(_ *sigstoreFixture, r *rootSpec) {
			r.caEnd = earlier
		}}},
		{name: "certificate expired before logging", want: "does not chain to a Fulcio authority", c: sigstoreCase{leaf: func(f *sigstoreFixture, c *x509.Certificate) {
			c.NotBefore, c.NotAfter = f.logged.Add(-20*time.Minute), f.logged.Add(-10*time.Minute)
		}}},
		{name: "certificate issued after logging", want: "does not chain to a Fulcio authority", c: sigstoreCase{leaf: func(f *sigstoreFixture, c *x509.Certificate) {
			c.NotBefore, c.NotAfter = f.logged.Add(time.Minute), f.logged.Add(10*time.Minute)
		}}},
		{name: "certificate not for code signing", want: "does not chain to a Fulcio authority", c: sigstoreCase{leaf: func(_ *sigstoreFixture, c *x509.Certificate) {
			c.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}
		}}},

		// 4. the certificate names the release workflow and GitHub's issuer
		{name: "another tag", want: "rust-v0.162.0, not", c: sigstoreCase{leaf: func(_ *sigstoreFixture, c *x509.Certificate) {
			c.URIs[0], _ = url.Parse(codexSignerPrefix + "0.162.0")
		}}},
		{name: "another workflow", want: "not " + codexSignerPrefix, c: sigstoreCase{leaf: func(_ *sigstoreFixture, c *x509.Certificate) {
			c.URIs[0], _ = url.Parse("https://github.com/openai/codex/.github/workflows/other.yml@refs/tags/rust-v" + fixtureVersion)
		}}},
		{name: "two names", want: "exactly one workflow", c: sigstoreCase{leaf: func(_ *sigstoreFixture, c *x509.Certificate) {
			extra, _ := url.Parse("https://example.test/")
			c.URIs = append(c.URIs, extra)
		}}},
		{name: "an email name next to the workflow", want: "exactly one workflow", c: sigstoreCase{leaf: func(_ *sigstoreFixture, c *x509.Certificate) {
			c.EmailAddresses = []string{"someone@example.test"}
		}}},
		{name: "another issuer", want: "OIDC issuer is", c: sigstoreCase{leaf: func(f *sigstoreFixture, c *x509.Certificate) {
			c.ExtraExtensions = fulcioIssuerExtensions(f, "https://accounts.google.com", "https://accounts.google.com")
		}}},
		{name: "issuer extensions disagree", want: "two OIDC issuers", c: sigstoreCase{leaf: func(f *sigstoreFixture, c *x509.Certificate) {
			c.ExtraExtensions = fulcioIssuerExtensions(f, "https://accounts.google.com", codexSignerIssuer)
		}}},
		{name: "no issuer", want: "names no OIDC issuer", c: sigstoreCase{leaf: func(_ *sigstoreFixture, c *x509.Certificate) {
			c.ExtraExtensions = nil
		}}},

		// 5. the certificate's key signed the artifact
		{name: "artifact signed by another key", want: "signature does not match the artifact", c: sigstoreCase{signer: f.otherKey}},
		{name: "certificate with an Ed25519 key", want: "not ECDSA", c: sigstoreCase{leafKey: ed25519Public(t)}},

		// the bundle itself
		{name: "a second certificate in the bundle", want: "the bundle's certificate", c: sigstoreCase{bundle: func(f *sigstoreFixture, b *legacyCosignBundle) {
			certs, _ := base64.StdEncoding.DecodeString(b.Cert)
			b.Cert = base64.StdEncoding.EncodeToString(append(certs, pemCert(f.inter)...))
		}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			trusted, bundle, digest := f.make(tc.c)
			err := verifyCodexDigest(trusted, bundle, digest, fixtureVersion)
			switch {
			case tc.want == "" && err != nil:
				t.Fatalf("must verify: %v", err)
			case tc.want != "" && err == nil:
				t.Fatalf("must not verify, want %q", tc.want)
			case tc.want != "" && !strings.Contains(err.Error(), tc.want):
				t.Fatalf("error %q does not say %q", err, tc.want)
			}
		})
	}
}

func ed25519Public(t *testing.T) ed25519.PublicKey {
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return pub
}

// TestRekorSETPayloadIsCanonical pins the bytes Rekor signs. The fixture
// signs with the same struct, so only this test and the real bundle catch a
// payload that is not RFC 8785: keys in code point order, no whitespace.
func TestRekorSETPayloadIsCanonical(t *testing.T) {
	got, err := json.Marshal(rekorSETPayload{Body: "eyJraW5kIjoiaGFzaGVkcmVrb3JkIn0=", IntegratedTime: 1792091863, LogID: "c0d23d6a", LogIndex: 3267983038})
	if err != nil {
		t.Fatal(err)
	}
	const want = `{"body":"eyJraW5kIjoiaGFzaGVkcmVrb3JkIn0=","integratedTime":1792091863,"logID":"c0d23d6a","logIndex":3267983038}`
	if string(got) != want {
		t.Fatalf("payload\n %s\nwant\n %s", got, want)
	}
}

func TestTrustedRootReadsSigstoresFile(t *testing.T) {
	tr, err := ParseTrustedRoot(readTestdata(t, "sigstore-trusted-root.json"))
	if err != nil {
		t.Fatal(err)
	}
	// Rekor v1 is the one ECDSA log; the Ed25519 Rekor v2 log is left out.
	if len(tr.tlogs) != 1 || len(tr.cas) != 2 {
		t.Fatalf("logs %d, authorities %d; want 1 and 2", len(tr.tlogs), len(tr.cas))
	}
	if _, ok := tr.tlogs["c0d23d6ad406973f9559f3ba2d1ca01f84147d8ffc5b8445c224f98b9591801d"]; !ok {
		t.Fatal("rekor.sigstore.dev is missing")
	}
	for _, ca := range tr.cas {
		if !ca.root.IsCA || ca.root.CheckSignatureFrom(ca.root) != nil {
			t.Fatalf("the last certificate of a chain must be a self-signed root: %s", ca.root.Subject)
		}
	}

	f := newSigstoreFixture(t)
	for name, change := range map[string]func(*rootSpec){
		"another media type": func(r *rootSpec) { r.mediaType = "application/vnd.dev.sigstore.trustedroot.v0.9+json" },
		"no Rekor v1 log":    func(r *rootSpec) { r.logKeyDetails = "PKIX_ED25519" },
		"empty chain":        func(r *rootSpec) { r.chain = nil },
	} {
		r := rootSpec{chain: []*x509.Certificate{f.inter, f.root}, caStart: f.logged, logStart: f.logged,
			logKey: &f.rekorKey.PublicKey, logKeyDetails: "PKIX_ECDSA_P256_SHA_256", mediaType: trustedRootMediaType}
		change(&r)
		if _, err := ParseTrustedRoot(r.json(t, []byte("id"))); err == nil {
			t.Errorf("%s: the trusted root must be refused", name)
		}
	}
}
