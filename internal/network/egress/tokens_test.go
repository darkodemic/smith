package egress

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/darkodemic/smith/internal/ops"
)

const (
	sessA  = "0f3c6d3e-0d3a-4c2f-9a6e-1c2b3d4e5f60"
	sessB  = "1a2b3c4d-5e6f-4a7b-8c9d-0e1f2a3b4c5d"
	tokenA = "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
	tokenB = "BBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBB"
)

func writeToken(t *testing.T, dir, name, token string, mode os.FileMode) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(token+"\n"), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(dir, name), mode); err != nil {
		t.Fatal(err)
	}
}

func TestTokenStoreReloadAndLookup(t *testing.T) {
	dir := t.TempDir()
	writeToken(t, dir, sessA, tokenA, 0o600)
	writeToken(t, dir, sessB, tokenB, 0o640)
	writeToken(t, dir, "not-a-uuid", tokenA+"x", 0o600)
	writeToken(t, dir, "2a2b3c4d-5e6f-4a7b-8c9d-0e1f2a3b4c5d", "short", 0o600)
	writeToken(t, dir, "3a2b3c4d-5e6f-4a7b-8c9d-0e1f2a3b4c5d", tokenA+"world", 0o644)
	writeToken(t, dir, "4a2b3c4d-5e6f-4a7b-8c9d-0e1f2a3b4c5d", tokenA+"grp", 0o660)
	writeToken(t, dir, "5a2b3c4d-5e6f-4a7b-8c9d-0e1f2a3b4c5d", tokenA, 0o600) // duplicate token
	writeToken(t, dir, "6a2b3c4d-5e6f-4a7b-8c9d-0e1f2a3b4c5d", "bad token with spaces "+tokenA, 0o600)
	if err := os.Symlink(filepath.Join(dir, sessA), filepath.Join(dir, "7a2b3c4d-5e6f-4a7b-8c9d-0e1f2a3b4c5d")); err != nil {
		t.Fatal(err)
	}

	store := NewTokenStore(dir)
	res, err := store.Reload()
	if err != nil {
		t.Fatalf("Reload: %v", err)
	}
	if res.Loaded != 2 {
		t.Fatalf("Loaded = %d, skipped %v", res.Loaded, res.Skipped)
	}
	if len(res.Skipped) != 7 {
		t.Fatalf("Skipped = %d: %v", len(res.Skipped), res.Skipped)
	}
	if s, ok := store.Lookup(tokenA); !ok || s != sessA {
		t.Fatalf("Lookup(tokenA) = %q %v", s, ok)
	}
	if s, ok := store.Lookup(tokenB); !ok || s != sessB {
		t.Fatalf("Lookup(tokenB) = %q %v", s, ok)
	}
	if _, ok := store.Lookup("nope"); ok {
		t.Fatal("unknown token must not resolve")
	}
	if _, ok := store.Lookup(strings.Repeat("Z", 44)); ok {
		t.Fatal("unknown token must not resolve")
	}

	// Revocation: removing the file takes effect on the next reload.
	for _, name := range []string{sessA, "5a2b3c4d-5e6f-4a7b-8c9d-0e1f2a3b4c5d"} {
		if err := os.Remove(filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := store.Reload(); err != nil {
		t.Fatal(err)
	}
	if _, ok := store.Lookup(tokenA); ok {
		t.Fatal("removed token must not resolve after reload")
	}
	if store.Count() != 1 {
		t.Fatalf("Count = %d", store.Count())
	}
}

func TestTokenStoreMissingDirKeepsPrevious(t *testing.T) {
	dir := t.TempDir()
	writeToken(t, dir, sessA, tokenA, 0o600)
	store := NewTokenStore(dir)
	if _, err := store.Reload(); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Reload(); ops.CategoryOf(err) != ops.CategoryPrecondition {
		t.Fatalf("expected precondition error, got %v", err)
	}
	if _, ok := store.Lookup(tokenA); !ok {
		t.Fatal("previous token set must survive a failed reload")
	}
}

// TestTokenFilePolicyLine covers the second line smithd may write: the
// sandbox's egress mode. A file with only a token is the allowlist mode; a
// public mode carries its ports; anything malformed skips the file rather
// than quietly falling back to a different policy than the operator set.
func TestTokenFilePolicyLine(t *testing.T) {
	dir := t.TempDir()
	write := func(name, content string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(sessA, FormatTokenFile(tokenA, ModeAllowlist, nil))
	write(sessB, FormatTokenFile(tokenB, ModePublic, []int{443, 80}))
	bad1, bad2, bad3 := "2a2b3c4d-5e6f-4a7b-8c9d-0e1f2a3b4c5d", "3a2b3c4d-5e6f-4a7b-8c9d-0e1f2a3b4c5d", "4a2b3c4d-5e6f-4a7b-8c9d-0e1f2a3b4c5d"
	write(bad1, tokenA+"1\nmode open ports 443\n")
	write(bad2, tokenA+"2\nmode public ports 443,abc\n")
	write(bad3, tokenA+"3\nmode public ports 443\nextra\n")

	if FormatTokenFile(tokenA, ModeAllowlist, nil) != tokenA+"\n" {
		t.Fatal("the allowlist mode must render as a bare token, so older proxies read it unchanged")
	}
	store := NewTokenStore(dir)
	res, err := store.Reload()
	if err != nil {
		t.Fatal(err)
	}
	if res.Loaded != 2 || len(res.Skipped) != 3 {
		t.Fatalf("loaded=%d skipped=%v", res.Loaded, res.Skipped)
	}
	a, ok := store.LookupPolicy(tokenA)
	if !ok || a.Sandbox != sessA || a.Mode != ModeAllowlist || a.AllowsPublic(443) {
		t.Fatalf("policy A = %+v %v", a, ok)
	}
	b, ok := store.LookupPolicy(tokenB)
	if !ok || b.Sandbox != sessB || b.Mode != ModePublic || !b.AllowsPublic(443) || !b.AllowsPublic(80) || b.AllowsPublic(22) {
		t.Fatalf("policy B = %+v %v", b, ok)
	}
	// The plain lookup still answers with the sandbox.
	if s, ok := store.Lookup(tokenB); !ok || s != sessB {
		t.Fatalf("Lookup(tokenB) = %q %v", s, ok)
	}
	joined := strings.Join(res.Skipped, "\n")
	for _, want := range []string{"unknown egress mode open", "invalid port abc", "more than one policy line"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("skipped reasons %q are missing %q", joined, want)
		}
	}
}

func TestTokenStoreReloadsOnMiss(t *testing.T) {
	dir := t.TempDir()
	store := NewTokenStore(dir)
	if _, err := store.Reload(); err != nil {
		t.Fatal(err)
	}
	// A token published after the last reload is found on first use.
	writeToken(t, dir, sessA, tokenA, 0o640)
	if p, ok := store.LookupPolicyOrReload(tokenA); !ok || p.Sandbox != sessA {
		t.Fatalf("token published after the reload must be found on a miss: %+v %v", p, ok)
	}
	// The reload on miss is bounded: within the bound a second unknown token
	// does not trigger another directory scan.
	store.missEvery = time.Hour
	writeToken(t, dir, sessB, tokenB, 0o640)
	if _, ok := store.LookupPolicyOrReload(tokenB); ok {
		t.Fatal("a miss inside the bound must not reload")
	}
	// Once the bound has passed the next miss reloads again.
	store.missEvery = time.Nanosecond
	time.Sleep(time.Millisecond)
	if p, ok := store.LookupPolicyOrReload(tokenB); !ok || p.Sandbox != sessB {
		t.Fatalf("a miss after the bound must reload: %+v %v", p, ok)
	}
	// Garbage never reloads.
	store.missEvery = time.Nanosecond
	before := store.LoadedAt()
	time.Sleep(time.Millisecond)
	if _, ok := store.LookupPolicyOrReload("short"); ok {
		t.Fatal("an implausible token must not resolve")
	}
	if !store.LoadedAt().Equal(before) {
		t.Fatal("an implausible token must not trigger a reload")
	}
}
