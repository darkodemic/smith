package imagerefresh

import (
	"context"
	"crypto"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sigstore/sigstore/pkg/signature"
	"github.com/theupdateframework/go-tuf/v2/metadata"
	"github.com/theupdateframework/go-tuf/v2/metadata/trustedmetadata"
)

// TestSigstoreTUFRootIsSelfSigned checks the embedded anchor: a root that
// its own keys sign, which go-tuf accepts as the start of the chain.
func TestSigstoreTUFRootIsSelfSigned(t *testing.T) {
	tm, err := trustedmetadata.New(sigstoreTUFRoot)
	if err != nil {
		t.Fatal(err)
	}
	if tm.Root.Signed.Version != 14 || !tm.Root.Signed.ConsistentSnapshot {
		t.Fatalf("version %d, consistent snapshot %v; want the copy of sigstore-go v1.3.0", tm.Root.Signed.Version, tm.Root.Signed.ConsistentSnapshot)
	}
}

// tufKey signs every role of a test repository.
type tufKey struct {
	signer signature.Signer
	key    *metadata.Key
}

func newTUFKey(t *testing.T) tufKey {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := signature.LoadSigner(priv, crypto.Hash(0))
	if err != nil {
		t.Fatal(err)
	}
	key, err := metadata.KeyFromPublicKey(priv.Public())
	if err != nil {
		t.Fatal(err)
	}
	return tufKey{signer: signer, key: key}
}

type tufSignable interface {
	Sign(signature.Signer) (*metadata.Signature, error)
	ToBytes(bool) ([]byte, error)
}

func signTUF(t *testing.T, m tufSignable, keys ...tufKey) []byte {
	t.Helper()
	for _, k := range keys {
		if _, err := m.Sign(k.signer); err != nil {
			t.Fatal(err)
		}
	}
	b, err := m.ToBytes(false)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// tufRepo is a TUF repository that serves trusted_root.json the way
// Sigstore's does: consistent snapshots and hash prefixed targets.
type tufRepo struct {
	t     *testing.T
	srv   *httptest.Server
	mu    sync.Mutex
	files map[string][]byte
	paths []string
}

func newTUFRepo(t *testing.T) *tufRepo {
	t.Helper()
	r := &tufRepo{t: t, files: map[string][]byte{}}
	r.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		r.mu.Lock()
		r.paths = append(r.paths, req.URL.Path)
		data, ok := r.files[req.URL.Path]
		r.mu.Unlock()
		if !ok {
			http.NotFound(w, req)
			return
		}
		_, _ = w.Write(data)
	}))
	t.Cleanup(r.srv.Close)
	return r
}

// root publishes root.json version v, with key k for every role, signed by
// signers, and returns it.
func (r *tufRepo) root(v int64, expires time.Time, k tufKey, signers ...tufKey) []byte {
	r.t.Helper()
	m := metadata.Root(expires)
	m.Signed.Version = v
	for _, role := range []string{metadata.ROOT, metadata.TIMESTAMP, metadata.SNAPSHOT, metadata.TARGETS} {
		if err := m.Signed.AddKey(k.key, role); err != nil {
			r.t.Fatal(err)
		}
	}
	data := signTUF(r.t, m, signers...)
	r.set(fmt.Sprintf("/%d.root.json", v), data)
	return data
}

// publish signs version v of timestamp, snapshot and targets with k; the
// targets name target and the repository serves served in its place.
func (r *tufRepo) publish(k tufKey, v int64, target, served []byte) {
	r.t.Helper()
	expires := time.Now().Add(24 * time.Hour)
	targets := metadata.Targets(expires)
	targets.Signed.Version = v
	tf, err := metadata.TargetFile().FromBytes(sigstoreTrustedRootRef, target, "sha256")
	if err != nil {
		r.t.Fatal(err)
	}
	targets.Signed.Targets[sigstoreTrustedRootRef] = tf
	snapshot := metadata.Snapshot(expires)
	snapshot.Signed.Version = v
	snapshot.Signed.Meta["targets.json"] = metadata.MetaFile(v)
	timestamp := metadata.Timestamp(expires)
	timestamp.Signed.Version = v
	timestamp.Signed.Meta["snapshot.json"] = metadata.MetaFile(v)
	sum := sha256.Sum256(target)
	r.set("/timestamp.json", signTUF(r.t, timestamp, k))
	r.set(fmt.Sprintf("/%d.snapshot.json", v), signTUF(r.t, snapshot, k))
	r.set(fmt.Sprintf("/%d.targets.json", v), signTUF(r.t, targets, k))
	r.set("/targets/"+hex.EncodeToString(sum[:])+"."+sigstoreTrustedRootRef, served)
}

func (r *tufRepo) set(path string, data []byte) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.files[path] = data
}

func (r *tufRepo) requests(prefix string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for _, p := range r.paths {
		if strings.HasPrefix(p, prefix) {
			n++
		}
	}
	return n
}

// fetch runs a fresh TrustedRootFunc, as a restarted daemon would.
func (r *tufRepo) fetch(anchor []byte, dir string) (*TrustedRoot, error) {
	return tufTrustedRoot(r.srv.URL, anchor, dir, r.srv.Client())(context.Background())
}

func TestTUFTrustedRootFetchesAndCachesTheTarget(t *testing.T) {
	trusted := readTestdata(t, "sigstore-trusted-root.json")
	k := newTUFKey(t)
	repo := newTUFRepo(t)
	anchor := repo.root(1, time.Now().Add(24*time.Hour), k, k)
	repo.publish(k, 1, trusted, trusted)
	dir := t.TempDir()

	tr, err := repo.fetch(anchor, dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(tr.cas) != 2 || repo.requests("/targets/") != 1 {
		t.Fatalf("authorities %d, target downloads %d; want 2 and 1", len(tr.cas), repo.requests("/targets/"))
	}
	// A restarted daemon refreshes the metadata and takes the target from
	// the cache, whose hash the targets still name.
	if _, err := repo.fetch(anchor, dir); err != nil {
		t.Fatal(err)
	}
	if repo.requests("/targets/") != 1 {
		t.Fatalf("the cached target was downloaded again (%d downloads)", repo.requests("/targets/"))
	}
	// A cached target that no longer matches is downloaded again.
	if err := os.WriteFile(filepath.Join(dir, "targets", sigstoreTrustedRootRef), []byte("damaged"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.fetch(anchor, dir); err != nil {
		t.Fatal(err)
	}
	if repo.requests("/targets/") != 2 {
		t.Fatalf("a damaged cached target must be downloaded again (%d downloads)", repo.requests("/targets/"))
	}
}

func TestTUFTrustedRootRefusesATargetTheRepositoryDidNotSign(t *testing.T) {
	trusted := readTestdata(t, "sigstore-trusted-root.json")
	served := []byte(strings.Replace(string(trusted), "rekor.sigstore.dev", "rekor.attacker.dev", 1))
	k := newTUFKey(t)
	repo := newTUFRepo(t)
	anchor := repo.root(1, time.Now().Add(24*time.Hour), k, k)
	repo.publish(k, 1, trusted, served)
	if _, err := repo.fetch(anchor, t.TempDir()); err == nil {
		t.Fatal("a trusted root that does not match the signed targets must be refused")
	}
}

// TestTUFTrustedRootWalksFromAnExpiredAnchor is the production case: the
// embedded root has expired, and the client reaches the current one through
// roots each signed by the keys of the one before.
func TestTUFTrustedRootWalksFromAnExpiredAnchor(t *testing.T) {
	trusted := readTestdata(t, "sigstore-trusted-root.json")
	old, cur := newTUFKey(t), newTUFKey(t)

	repo := newTUFRepo(t)
	anchor := repo.root(1, time.Now().Add(-time.Hour), old, old)
	repo.root(2, time.Now().Add(24*time.Hour), cur, old, cur)
	repo.publish(cur, 1, trusted, trusted)
	if _, err := repo.fetch(anchor, t.TempDir()); err != nil {
		t.Fatalf("the rotation from the expired anchor must succeed: %v", err)
	}
	if repo.requests("/2.root.json") != 1 || repo.requests("/3.root.json") != 1 {
		t.Fatal("the client must ask for root 2 and then for root 3")
	}

	// Without the newer root, as when an attacker hides it, the expired
	// anchor stays the final root and nothing is trusted.
	stale := newTUFRepo(t)
	anchor = stale.root(1, time.Now().Add(-time.Hour), old, old)
	stale.publish(old, 1, trusted, trusted)
	if _, err := stale.fetch(anchor, t.TempDir()); err == nil || !strings.Contains(err.Error(), "expired") {
		t.Fatalf("an expired final root must be refused, got %v", err)
	}

	// A root that only the new keys sign does not continue the chain.
	forged := newTUFRepo(t)
	anchor = forged.root(1, time.Now().Add(-time.Hour), old, old)
	forged.root(2, time.Now().Add(24*time.Hour), cur, cur)
	forged.publish(cur, 1, trusted, trusted)
	if _, err := forged.fetch(anchor, t.TempDir()); err == nil {
		t.Fatal("a root the previous keys did not sign must be refused")
	}
}

// TestTUFTrustedRootRefusesARollback serves an older timestamp than the
// cached one, which the persisted metadata must catch.
func TestTUFTrustedRootRefusesARollback(t *testing.T) {
	trusted := readTestdata(t, "sigstore-trusted-root.json")
	k := newTUFKey(t)
	repo := newTUFRepo(t)
	anchor := repo.root(1, time.Now().Add(24*time.Hour), k, k)
	repo.publish(k, 2, trusted, trusted)
	dir := t.TempDir()
	if _, err := repo.fetch(anchor, dir); err != nil {
		t.Fatal(err)
	}
	repo.publish(k, 1, trusted, trusted)
	if _, err := repo.fetch(anchor, dir); err == nil {
		t.Fatal("a timestamp older than the cached one must be refused")
	}
}
