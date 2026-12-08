package secrets

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func backends(t *testing.T) map[string]Store {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "secrets")
	f, err := OpenFile(dir)
	if err != nil {
		t.Fatal(err)
	}
	return map[string]Store{"memory": NewMemory(), "file": f}
}

func TestLifecycleAcrossBackends(t *testing.T) {
	ctx := context.Background()
	for name, st := range backends(t) {
		t.Run(name, func(t *testing.T) {
			if _, err := st.Current(ctx, "profile-work"); !errors.Is(err, ErrNotFound) {
				t.Fatalf("missing ref = %v", err)
			}
			gen, err := st.Import(ctx, "profile-work", []byte("fake-token-one"))
			if err != nil || gen != 1 {
				t.Fatalf("import = %d %v", gen, err)
			}
			if _, err := st.Import(ctx, "profile-work", []byte("again")); err == nil {
				t.Fatal("second import of the same ref must fail")
			}
			sec, err := st.Resolve(ctx, "profile-work", 1)
			if err != nil || string(sec.Bytes()) != "fake-token-one" {
				t.Fatalf("resolve = %q %v", sec.Bytes(), err)
			}
			gen, err = st.Replace(ctx, "profile-work", []byte("fake-token-two"))
			if err != nil || gen != 2 {
				t.Fatalf("replace = %d %v", gen, err)
			}
			if _, err := st.Resolve(ctx, "profile-work", 1); !errors.Is(err, ErrGenerationGone) {
				t.Fatalf("old generation must be gone: %v", err)
			}
			if sec, err := st.Resolve(ctx, "profile-work", 2); err != nil || string(sec.Bytes()) != "fake-token-two" {
				t.Fatalf("resolve gen 2 = %q %v", sec.Bytes(), err)
			}
			if cur, _ := st.Current(ctx, "profile-work"); cur != 2 {
				t.Fatalf("current = %d", cur)
			}
			if _, err := st.Replace(ctx, "nope", []byte("x")); !errors.Is(err, ErrNotFound) {
				t.Fatalf("replace of missing ref = %v", err)
			}
			if err := st.Remove(ctx, "profile-work"); err != nil {
				t.Fatal(err)
			}
			if _, err := st.Resolve(ctx, "profile-work", 2); !errors.Is(err, ErrNotFound) {
				t.Fatalf("removed ref = %v", err)
			}
			if err := st.Remove(ctx, "profile-work"); err != nil {
				t.Fatalf("removing twice is fine: %v", err)
			}
			for _, bad := range []struct {
				ref string
				val []byte
			}{{"Bad/Ref", []byte("x")}, {"../x", []byte("x")}, {"ok", nil}, {"ok", make([]byte, MaxSecretBytes+1)}} {
				if _, err := st.Import(ctx, bad.ref, bad.val); err == nil {
					t.Fatalf("import %q with %d bytes must fail", bad.ref, len(bad.val))
				}
			}
			if err := st.Health(ctx); err != nil {
				t.Fatalf("health: %v", err)
			}
		})
	}
}

func TestSecretNeverSerializes(t *testing.T) {
	s := New([]byte("fake-token"))
	b, _ := json.Marshal(map[string]any{"secret": s})
	if strings.Contains(string(b), "fake-token") || !strings.Contains(string(b), "[REDACTED]") {
		t.Fatalf("json = %s", b)
	}
	if out := fmt.Sprintf("%v %s %+v %#v", s, s, s, s); strings.Contains(out, "fake-token") {
		t.Fatalf("fmt leaked: %s", out)
	}
	if txt, _ := s.MarshalText(); string(txt) != "[REDACTED]" {
		t.Fatalf("text = %s", txt)
	}
	if s.Len() != len("fake-token") || string(s.Bytes()) != "fake-token" {
		t.Fatal("bytes must still be available to the materializer")
	}
}

func TestFileBackendPermissionsAndSymlinks(t *testing.T) {
	ctx := context.Background()
	dir := filepath.Join(t.TempDir(), "secrets")
	f, err := OpenFile(dir)
	if err != nil {
		t.Fatal(err)
	}
	if info, _ := os.Stat(dir); info.Mode().Perm() != 0o700 {
		t.Fatalf("dir mode = %04o", info.Mode().Perm())
	}
	if _, err := f.Import(ctx, "p1", []byte("v1")); err != nil {
		t.Fatal(err)
	}
	if info, _ := os.Stat(filepath.Join(dir, "p1.g1")); info.Mode().Perm() != 0o600 {
		t.Fatalf("file mode = %04o", info.Mode().Perm())
	}
	// A loose directory mode fails health and open.
	if err := os.Chmod(dir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := f.Health(ctx); err == nil {
		t.Fatal("0750 directory must fail health")
	}
	if _, err := OpenFile(dir); err == nil {
		t.Fatal("open must refuse a loose directory")
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	// A symlink planted where the next generation would go is refused.
	if err := os.Symlink("/etc/hostname", filepath.Join(dir, "p1.g2")); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Replace(ctx, "p1", []byte("v2")); err == nil {
		t.Fatal("replace over a symlink must fail")
	}
	// The symlinked "generation" is never resolved either.
	if _, err := f.Resolve(ctx, "p1", 2); err == nil {
		t.Fatal("symlinked secret file must not resolve")
	}
	// A symlinked store directory is refused outright.
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(dir, link); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenFile(link); err == nil {
		t.Fatal("symlinked store directory must be refused")
	}
	if _, err := OpenFile("relative/dir"); err == nil {
		t.Fatal("relative directory must be refused")
	}
}
