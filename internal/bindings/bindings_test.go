package bindings

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/darkodemic/smith/internal/ops"
)

func TestLookupMatchesWholePathComponents(t *testing.T) {
	f := &File{Bindings: []Entry{
		{Dir: "/home/d/Projects/app", Project: "app"},
		{Dir: "/home/d/Projects/app/services/api", Project: "api"},
		{Dir: "/home/d/Projects/app", Project: "app-remote", Remote: "home"},
	}}
	cases := []struct {
		dir, remote, want string
	}{
		{"/home/d/Projects/app", "", "app"},
		{"/home/d/Projects/app/web", "", "app"},
		{"/home/d/Projects/app/services/api/internal", "", "api"},
		{"/home/d/Projects/application", "", ""},
		{"/home/d/Projects", "", ""},
		{"/home/d/Projects/app/web", "home", "app-remote"},
		{"/home/d/Projects/app/web", "office", ""},
	}
	for _, c := range cases {
		e, ok := f.Lookup(c.dir, c.remote)
		got := ""
		if ok {
			got = e.Project
		}
		if got != c.want {
			t.Errorf("Lookup(%s, %q) = %q, want %q", c.dir, c.remote, got, c.want)
		}
	}
	root := &File{Bindings: []Entry{{Dir: "/", Project: "all"}}}
	if e, ok := root.Lookup("/tmp/x", ""); !ok || e.Project != "all" {
		t.Fatalf("root binding = %+v %v", e, ok)
	}
}

func TestSaveLoadSetClear(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cfg", "smith", "bindings.yaml")
	f, err := Load(path)
	if err != nil || len(f.Bindings) != 0 {
		t.Fatalf("missing file = %+v %v", f, err)
	}
	if prev := f.Set("/w/b", "beta", ""); prev != "" {
		t.Fatalf("prev = %q", prev)
	}
	f.Set("/w/a", "alpha", "")
	f.Set("/w/a", "alpha-home", "home")
	if prev := f.Set("/w/a", "alpha2", ""); prev != "alpha" {
		t.Fatalf("rebind prev = %q", prev)
	}
	if err := f.Save(path); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("mode = %v %v", info.Mode(), err)
	}
	if dir, _ := os.Stat(filepath.Dir(path)); dir.Mode().Perm() != 0o700 {
		t.Fatalf("dir mode = %v", dir.Mode())
	}
	back, err := Load(path)
	if err != nil || len(back.Bindings) != 3 || back.Bindings[0].Dir != "/w/a" || back.Bindings[0].Project != "alpha2" {
		t.Fatalf("reloaded = %+v %v", back, err)
	}
	if _, ok := back.Clear("/w/a", "office"); ok {
		t.Fatal("clear of another remote must not match")
	}
	if e, ok := back.Clear("/w/a", ""); !ok || e.Project != "alpha2" {
		t.Fatalf("clear = %+v %v", e, ok)
	}
	if err := back.Save(path); err != nil {
		t.Fatal(err)
	}
	// The rewrite is atomic: no temporary file stays next to the target.
	entries, _ := os.ReadDir(filepath.Dir(path))
	if len(entries) != 1 {
		t.Fatalf("directory holds %d entries", len(entries))
	}
	again, _ := Load(path)
	if len(again.Bindings) != 2 {
		t.Fatalf("after clear = %+v", again.Bindings)
	}
}

func TestLoadRefusesBadFiles(t *testing.T) {
	dir := t.TempDir()
	for name, content := range map[string]string{
		"unknown-field": "schema_version: 1\nbindings:\n  - {dir: /a, project: p, extra: 1}\n",
		"relative-dir":  "schema_version: 1\nbindings:\n  - {dir: a/b, project: p}\n",
		"no-project":    "schema_version: 1\nbindings:\n  - {dir: /a}\n",
		"future":        "schema_version: 2\nbindings: []\n",
	} {
		path := filepath.Join(dir, name+".yaml")
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := Load(path); ops.CategoryOf(err) != ops.CategoryInvalidInput {
			t.Errorf("%s: %v", name, err)
		}
	}
	empty := filepath.Join(dir, "empty.yaml")
	if err := os.WriteFile(empty, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if f, err := Load(empty); err != nil || len(f.Bindings) != 0 {
		t.Fatalf("empty file = %+v %v", f, err)
	}
}

func TestCanonicalDirResolvesSymlinks(t *testing.T) {
	root := t.TempDir()
	real := filepath.Join(root, "real")
	if err := os.MkdirAll(filepath.Join(real, "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "link")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	want, _ := filepath.EvalSymlinks(real)
	got, err := CanonicalDir(link)
	if err != nil || got != want {
		t.Fatalf("CanonicalDir(link) = %q %v, want %q", got, err, want)
	}
	f := &File{Bindings: []Entry{{Dir: want, Project: "p"}}}
	sub, _ := CanonicalDir(filepath.Join(link, "sub"))
	if e, ok := f.Lookup(sub, ""); !ok || e.Project != "p" {
		t.Fatalf("lookup through link = %+v %v", e, ok)
	}
	file := filepath.Join(root, "file")
	_ = os.WriteFile(file, nil, 0o600)
	if _, err := CanonicalDir(file); err == nil || !strings.Contains(err.Error(), "not a directory") {
		t.Fatalf("file = %v", err)
	}
}

func TestDefaultPath(t *testing.T) {
	t.Setenv("SMITH_BINDINGS", "/x/b.yaml")
	if DefaultPath() != "/x/b.yaml" {
		t.Fatal(DefaultPath())
	}
	t.Setenv("SMITH_BINDINGS", "")
	t.Setenv("XDG_CONFIG_HOME", "/cfg")
	if DefaultPath() != "/cfg/smith/bindings.yaml" {
		t.Fatal(DefaultPath())
	}
}
