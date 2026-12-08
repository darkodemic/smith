package imagerefresh

import (
	"context"
	"crypto/ecdsa"
	"crypto/x509"
	_ "embed" // Sigstore's TUF root
	"encoding/hex"
	"encoding/json"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/theupdateframework/go-tuf/v2/metadata/config"
	"github.com/theupdateframework/go-tuf/v2/metadata/fetcher"
	"github.com/theupdateframework/go-tuf/v2/metadata/updater"

	"github.com/darkodemic/smith/internal/ops"
)

// tufRequestTimeout bounds each TUF request. go-tuf takes no context, so
// without it a slow mirror would hold the refresh past its deadline; the
// metadata and the trusted root are a few kilobytes each.
const tufRequestTimeout = 2 * time.Minute

// Sigstore's public-good TUF repository, which serves trusted_root.json.
const (
	sigstoreTUFMirror      = "https://tuf-repo-cdn.sigstore.dev"
	sigstoreTrustedRootRef = "trusted_root.json"
	trustedRootMediaType   = "application/vnd.dev.sigstore.trustedroot+json;version=0.1"
)

// sigstoreTUFRoot anchors the TUF repository: root.json version 14, copied
// from sigstore-go v1.3.0 (pkg/tuf/repository/root.json), the copy the
// refresh trusted before T-0001. The client walks forward from it through
// every newer root the repository signed, so it may be expired.
//
//go:embed keys/sigstore-tuf-root.json
var sigstoreTUFRoot []byte

// TrustedRoot is the part of Sigstore's trusted root a Codex bundle needs:
// the Fulcio certificate authorities and the Rekor logs.
type TrustedRoot struct {
	cas   []fulcioCA
	tlogs map[string]rekorLog // by hex log ID
}

// validity is a validFor period; a zero end is open.
type validity struct {
	start, end time.Time
}

func (v validity) contains(t time.Time) bool {
	return !t.Before(v.start) && (v.end.IsZero() || !t.After(v.end))
}

type fulcioCA struct {
	root          *x509.Certificate
	intermediates []*x509.Certificate
	validFor      validity
}

// rekorLog is a Rekor v1 log, the only kind that signs entry timestamps.
type rekorLog struct {
	key      *ecdsa.PublicKey
	validFor validity
}

// trustedRootJSON is the protobuf JSON of trusted_root.json; bytes fields
// are standard base64, which encoding/json decodes into []byte.
type trustedRootJSON struct {
	MediaType string `json:"mediaType"`
	Tlogs     []struct {
		BaseURL       string `json:"baseUrl"`
		HashAlgorithm string `json:"hashAlgorithm"`
		PublicKey     struct {
			RawBytes   []byte       `json:"rawBytes"`
			KeyDetails string       `json:"keyDetails"`
			ValidFor   validForJSON `json:"validFor"`
		} `json:"publicKey"`
		LogID struct {
			KeyID []byte `json:"keyId"`
		} `json:"logId"`
	} `json:"tlogs"`
	CertificateAuthorities []struct {
		URI       string `json:"uri"`
		CertChain struct {
			Certificates []struct {
				RawBytes []byte `json:"rawBytes"`
			} `json:"certificates"`
		} `json:"certChain"`
		ValidFor validForJSON `json:"validFor"`
	} `json:"certificateAuthorities"`
}

type validForJSON struct {
	Start *time.Time `json:"start"`
	End   *time.Time `json:"end"`
}

func (v validForJSON) period() validity {
	var p validity
	if v.Start != nil {
		p.start = *v.Start
	}
	if v.End != nil {
		p.end = *v.End
	}
	return p
}

// ParseTrustedRoot reads trusted_root.json. Logs with keys other than
// ECDSA, such as Rekor v2's Ed25519 logs, are left out: a cosign bundle's
// entry carries a signed entry timestamp, which only Rekor v1 logs sign.
func ParseTrustedRoot(data []byte) (*TrustedRoot, error) {
	var j trustedRootJSON
	if err := json.Unmarshal(data, &j); err != nil {
		return nil, ops.Wrap(ops.CategoryBackend, err, "Sigstore's trusted root does not parse")
	}
	if j.MediaType != trustedRootMediaType {
		return nil, ops.Newf(ops.CategoryBackend, "Sigstore's trusted root has media type %q, Smith reads %q", j.MediaType, trustedRootMediaType)
	}
	tr := &TrustedRoot{tlogs: map[string]rekorLog{}}
	for _, l := range j.Tlogs {
		if l.HashAlgorithm != "SHA2_256" || len(l.LogID.KeyID) == 0 {
			return nil, ops.Newf(ops.CategoryBackend, "Sigstore's trusted root has an unusable log %s", l.BaseURL)
		}
		if l.PublicKey.ValidFor.Start == nil {
			return nil, ops.Newf(ops.CategoryBackend, "Sigstore's trusted root gives log %s no start of validity", l.BaseURL)
		}
		switch l.PublicKey.KeyDetails {
		case "PKIX_ECDSA_P256_SHA_256", "PKIX_ECDSA_P384_SHA_384", "PKIX_ECDSA_P521_SHA_512":
		default:
			continue
		}
		key, err := x509.ParsePKIXPublicKey(l.PublicKey.RawBytes)
		if err != nil {
			return nil, ops.Wrap(ops.CategoryBackend, err, "the key of log "+l.BaseURL+" does not parse")
		}
		ec, ok := key.(*ecdsa.PublicKey)
		if !ok {
			return nil, ops.Newf(ops.CategoryBackend, "the key of log %s is not ECDSA", l.BaseURL)
		}
		tr.tlogs[hex.EncodeToString(l.LogID.KeyID)] = rekorLog{key: ec, validFor: l.PublicKey.ValidFor.period()}
	}
	// A chain lists the issuing certificate first and the root last.
	for _, a := range j.CertificateAuthorities {
		certs := a.CertChain.Certificates
		if len(certs) == 0 {
			return nil, ops.Newf(ops.CategoryBackend, "Sigstore's trusted root has an empty chain for %s", a.URI)
		}
		ca := fulcioCA{validFor: a.ValidFor.period()}
		for i, c := range certs {
			cert, err := x509.ParseCertificate(c.RawBytes)
			if err != nil {
				return nil, ops.Wrap(ops.CategoryBackend, err, "a certificate of "+a.URI+" does not parse")
			}
			if i == len(certs)-1 {
				ca.root = cert
			} else {
				ca.intermediates = append(ca.intermediates, cert)
			}
		}
		tr.cas = append(tr.cas, ca)
	}
	if len(tr.tlogs) == 0 || len(tr.cas) == 0 {
		return nil, ops.New(ops.CategoryBackend, "Sigstore's trusted root names no Rekor v1 log or no Fulcio authority")
	}
	return tr, nil
}

// TrustedRootFunc returns Sigstore's trusted root (Fulcio CAs, Rekor keys).
type TrustedRootFunc func(ctx context.Context) (*TrustedRoot, error)

// TUFTrustedRoot fetches Sigstore's public-good trusted root through its
// TUF repository, with the client the refresh uses, and keeps it for a day.
// The metadata and the target are cached under cacheDir in the layout
// sigstore-go used, so an existing cache keeps its rollback protection.
func TUFTrustedRoot(cacheDir string, client *http.Client) TrustedRootFunc {
	dir := filepath.Join(cacheDir, strings.TrimPrefix(sigstoreTUFMirror, "https://"))
	return tufTrustedRoot(sigstoreTUFMirror, sigstoreTUFRoot, dir, client)
}

// tufTrustedRoot is TUFTrustedRoot for any TUF repository, anchored by
// tufRoot, with its metadata cached in dir.
func tufTrustedRoot(mirror string, tufRoot []byte, dir string, client *http.Client) TrustedRootFunc {
	var (
		mu      sync.Mutex
		cached  *TrustedRoot
		fetched time.Time
	)
	return func(context.Context) (*TrustedRoot, error) {
		mu.Lock()
		defer mu.Unlock()
		if cached != nil && time.Since(fetched) < 24*time.Hour {
			return cached, nil
		}
		data, err := fetchTUFTarget(mirror, tufRoot, dir, client)
		if err != nil {
			// The cause goes into the message: a refresh reports a
			// component's failure as text, which drops the wrapped error.
			return nil, ops.New(ops.CategoryBackend, "cannot fetch Sigstore's trusted root: "+err.Error())
		}
		tr, err := ParseTrustedRoot(data)
		if err != nil {
			return nil, err
		}
		cached, fetched = tr, time.Now()
		return tr, nil
	}
}

// fetchTUFTarget refreshes the TUF metadata from tufRoot onwards and
// returns trusted_root.json, from the cache when its hashes still match.
func fetchTUFTarget(mirror string, tufRoot []byte, dir string, client *http.Client) ([]byte, error) {
	cfg, err := config.New(mirror, tufRoot)
	if err != nil {
		return nil, err
	}
	cfg.LocalMetadataDir = dir
	cfg.LocalTargetsDir = filepath.Join(dir, "targets")
	bounded := *client
	bounded.Timeout = tufRequestTimeout
	f := fetcher.NewDefaultFetcher()
	f.SetHTTPClient(&bounded)
	cfg.Fetcher = f
	up, err := updater.New(cfg)
	if err != nil {
		return nil, err
	}
	if err := up.Refresh(); err != nil {
		return nil, err
	}
	ti, err := up.GetTargetInfo(sigstoreTrustedRootRef)
	if err != nil {
		return nil, err
	}
	path, data, err := up.FindCachedTarget(ti, "")
	if err != nil || path != "" {
		return data, err
	}
	_, data, err = up.DownloadTarget(ti, "", "")
	return data, err
}
