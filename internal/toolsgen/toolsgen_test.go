package toolsgen

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/darkodemic/smith/internal/imagerefresh"
	"github.com/darkodemic/smith/internal/ops"
)

func release(t *testing.T, dir, component, version, content string) *imagerefresh.Release {
	t.Helper()
	p := filepath.Join(dir, component+"-"+version)
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return &imagerefresh.Release{Component: component, Version: version, URL: "https://example.invalid/" + component, Verified: "sha256", Binary: p, BinarySHA256: "sha-" + version + "-" + content}
}

func TestBuildMakesGenerationsAndMovesCurrentAtomically(t *testing.T) {
	src := t.TempDir()
	dir := filepath.Join(t.TempDir(), "tools")
	if _, _, err := Current(dir); ops.CategoryOf(err) != ops.CategoryNotFound {
		t.Fatalf("no generation yet: %v", err)
	}
	rels := map[string]*imagerefresh.Release{
		imagerefresh.ClaudeCode: release(t, src, "claude-code", "2.1.308", "#!/bin/sh\necho claude\n"),
		imagerefresh.CodexCLI:   release(t, src, "codex-cli", "0.164.0", "#!/bin/sh\necho codex\n"),
		imagerefresh.Herdr:      release(t, src, "herdr", "0.9.5", "#!/bin/sh\necho herdr\n"),
	}
	now := time.Date(2026, 11, 7, 3, 4, 5, 0, time.UTC)
	res, err := Build(dir, rels, now)
	if err != nil || !res.Built || res.Generation != "20261107T030405Z" {
		t.Fatalf("build = %+v, %v", res, err)
	}
	m, gen, err := Current(dir)
	if err != nil || gen != res.Dir || m.Components["claude-code"].Version != "2.1.308" || m.Components["herdr"].File != "herdr" {
		t.Fatalf("current = %+v %s %v", m, gen, err)
	}
	st, err := os.Stat(filepath.Join(gen, "codex"))
	if err != nil || st.Mode().Perm() != 0o755 {
		t.Fatalf("executable mode = %v %v", st, err)
	}
	// The same executables again: nothing new.
	again, err := Build(dir, rels, now.Add(time.Hour))
	if err != nil || again.Built || again.Generation != res.Generation {
		t.Fatalf("unchanged build = %+v, %v", again, err)
	}
	// A moved component makes a new generation and the link follows.
	rels[imagerefresh.ClaudeCode] = release(t, src, "claude-code", "2.1.309", "#!/bin/sh\necho claude 2\n")
	next, err := Build(dir, rels, now.Add(time.Hour))
	if err != nil || !next.Built || next.Generation != "20261107T040405Z" {
		t.Fatalf("next build = %+v, %v", next, err)
	}
	if _, gen, _ := Current(dir); gen != next.Dir {
		t.Fatalf("current = %s, want %s", gen, next.Dir)
	}
	if target, _ := os.Readlink(filepath.Join(dir, CurrentLink)); target != next.Generation {
		t.Fatalf("link target = %q (relative name expected)", target)
	}
	// Two generations in the same second get distinct names.
	rels[imagerefresh.Herdr] = release(t, src, "herdr", "0.9.6", "#!/bin/sh\necho herdr 2\n")
	third, err := Build(dir, rels, now.Add(time.Hour))
	if err != nil || third.Generation != "20261107T040405Z-1" {
		t.Fatalf("third = %+v, %v", third, err)
	}
	gens, _ := List(dir)
	if len(gens) != 3 || gens[0] != third.Generation {
		t.Fatalf("list = %v", gens)
	}
	// A companion of a release lands in the generation under its own name
	// and counts for sameness.
	host := filepath.Join(src, "host")
	if err := os.WriteFile(host, []byte("#!/bin/sh\necho host\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	rels[imagerefresh.CodexCLI].Companions = map[string]imagerefresh.CompanionFile{"codex-code-mode-host": {URL: "https://example.invalid/host", Binary: host, BinarySHA256: "sha-host-1"}}
	withHost, err := Build(dir, rels, now.Add(2*time.Hour))
	if err != nil || !withHost.Built {
		t.Fatalf("build with a companion = %+v, %v", withHost, err)
	}
	if st, err := os.Stat(filepath.Join(withHost.Dir, "codex-code-mode-host")); err != nil || st.Mode().Perm() != 0o755 {
		t.Fatalf("companion in the generation = %v %v", st, err)
	}
	if m, _, _ := Current(dir); m.Components["codex-cli"].Companions["codex-code-mode-host"].SHA256 != "sha-host-1" {
		t.Fatalf("manifest companions = %+v", m.Components["codex-cli"])
	}
	if same, err := Build(dir, rels, now.Add(3*time.Hour)); err != nil || same.Built || same.Generation != withHost.Generation {
		t.Fatalf("the same companion again must not build: %+v %v", same, err)
	}
}

func TestPruneKeepsCurrentInUseAndPrevious(t *testing.T) {
	src := t.TempDir()
	dir := filepath.Join(t.TempDir(), "tools")
	base := time.Date(2026, 11, 7, 0, 0, 0, 0, time.UTC)
	var names []string
	for i := 0; i < 5; i++ {
		rels := map[string]*imagerefresh.Release{imagerefresh.Herdr: release(t, src, "herdr", "0.9."+string(rune('0'+i)), "v"+string(rune('0'+i)))}
		res, err := Build(dir, rels, base.Add(time.Duration(i)*time.Minute))
		if err != nil || !res.Built {
			t.Fatal(err)
		}
		names = append(names, res.Generation)
	}
	// names[4] is current; names[1] is used by a live VM; one previous
	// (names[3]) stays; names[2] and names[0] go.
	removed, err := Prune(dir, KeepPrevious, func(g string) bool { return g == names[1] })
	if err != nil {
		t.Fatal(err)
	}
	if len(removed) != 2 || removed[0] != names[2] || removed[1] != names[0] {
		t.Fatalf("removed = %v (names %v)", removed, names)
	}
	left, _ := List(dir)
	if len(left) != 3 || left[0] != names[4] || left[1] != names[3] || left[2] != names[1] {
		t.Fatalf("left = %v", left)
	}
}

func TestBuildReplacesAPlaceholderDirectory(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "tools")
	if err := os.MkdirAll(filepath.Join(dir, CurrentLink), 0o755); err != nil {
		t.Fatal(err)
	}
	rels := map[string]*imagerefresh.Release{imagerefresh.Herdr: release(t, t.TempDir(), "herdr", "0.9.5", "x")}
	if res, err := Build(dir, rels, time.Now()); err != nil || !res.Built {
		t.Fatalf("build over a placeholder = %+v, %v", res, err)
	}
	if st, err := os.Lstat(filepath.Join(dir, CurrentLink)); err != nil || st.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("current is not a link: %v %v", st, err)
	}
	if _, err := Build(dir, map[string]*imagerefresh.Release{imagerefresh.Herdr: {Version: "1"}}, time.Now()); err == nil {
		t.Fatal("a release without an executable is refused")
	}
}
