package agentsetup

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// publishFiles publishes a revision of setup personal with the given home files
// (path relative to the home entry ".agents") and returns its ID.
func publishFiles(t *testing.T, s *Service, files map[string]string, modes map[string]uint32) string {
	const name = "personal"
	t.Helper()
	ctx := context.Background()
	rev := Revision{Contract: Contract, Setup: name, Home: []string{".agents"}}
	var pieces []BlobPiece
	for p, content := range files {
		mode := uint32(0o644)
		if m, ok := modes[p]; ok {
			mode = m
		}
		sum := HashBytes([]byte(content))
		rev.Files = append(rev.Files, FileEntry{Path: "home/.agents/" + p, SHA256: sum, Size: int64(len(content)), Mode: mode})
		pieces = append(pieces, BlobPiece{SHA256: sum, Size: int64(len(content)), Data: []byte(content)})
	}
	if _, err := s.PutBlobs(pieces); err != nil {
		t.Fatal(err)
	}
	res, err := s.Commit(ctx, PublishRequest{Owner: "uid=1000", Origin: "laptop-1", Mode: ModeSync, Revision: rev})
	if err != nil {
		t.Fatal(err)
	}
	return res.RevisionID
}

func readTree(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		out[filepath.ToSlash(rel)] = string(data)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestCommitKeepsTheLiveTreeEqualToTheCurrentRevision(t *testing.T) {
	ctx := context.Background()
	s := newService(t)
	publishFiles(t, s, map[string]string{"AGENTS.md": "v1", "skills/a/SKILL.md": "a", "bin/run": "#!/bin/sh\n"}, map[string]uint32{"bin/run": 0o755})
	live := s.LiveDir("personal")
	got := readTree(t, live)
	if got["home/.agents/AGENTS.md"] != "v1" || got["home/.agents/skills/a/SKILL.md"] != "a" || len(got) != 3 {
		t.Fatalf("live = %v", got)
	}
	info, _ := os.Stat(filepath.Join(live, "home/.agents/bin/run"))
	if info.Mode().Perm() != 0o755 {
		t.Fatalf("mode = %v", info.Mode())
	}
	dirInfo, _ := os.Stat(filepath.Join(live, "home/.agents/skills"))
	if dirInfo.Mode().Perm() != 0o755 {
		t.Fatalf("directory mode = %v", dirInfo.Mode())
	}
	// An unchanged file is not rewritten: watchers in sandboxes see events
	// only for real changes.
	stable := filepath.Join(live, "home/.agents/skills/a/SKILL.md")
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(stable, old, old); err != nil {
		t.Fatal(err)
	}
	before, _ := os.Stat(stable)
	// skills/a becomes a file and AGENTS.md a directory; bin goes away.
	publishFiles(t, s, map[string]string{"AGENTS.md/inner": "x", "skills/a/SKILL.md": "a", "new.md": "n"}, nil)
	got = readTree(t, live)
	if got["home/.agents/AGENTS.md/inner"] != "x" || got["home/.agents/new.md"] != "n" || len(got) != 3 {
		t.Fatalf("live after change = %v", got)
	}
	if _, err := os.Stat(filepath.Join(live, "home/.agents/bin")); !os.IsNotExist(err) {
		t.Fatalf("a directory the revision lost is still there: %v", err)
	}
	after, _ := os.Stat(stable)
	if !after.ModTime().Equal(before.ModTime()) {
		t.Fatal("an unchanged file was rewritten")
	}
	// Leftover temporaries and links never survive a materialization.
	if err := os.Symlink("/etc/passwd", filepath.Join(live, "home/.agents/evil")); err != nil {
		t.Fatal(err)
	}
	if err := s.MaterializeLive(ctx, "personal"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(live, "home/.agents/evil")); !os.IsNotExist(err) {
		t.Fatal("a link inside the live tree survived")
	}
}

func TestPinnedRevisionTreeAndReconcile(t *testing.T) {
	ctx := context.Background()
	s := newService(t)
	first := publishFiles(t, s, map[string]string{"AGENTS.md": "v1"}, nil)
	publishFiles(t, s, map[string]string{"AGENTS.md": "v2"}, nil)
	dir, err := s.MaterializeRevision(ctx, "personal", first)
	if err != nil {
		t.Fatal(err)
	}
	if got := readTree(t, dir); got["home/.agents/AGENTS.md"] != "v1" {
		t.Fatalf("pinned tree = %v", got)
	}
	if got := readTree(t, s.LiveDir("personal")); got["home/.agents/AGENTS.md"] != "v2" {
		t.Fatalf("live tree = %v", got)
	}
	// A live tree damaged or missing heals on reconcile.
	if err := os.RemoveAll(s.LiveDir("personal")); err != nil {
		t.Fatal(err)
	}
	if err := s.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	if got := readTree(t, s.LiveDir("personal")); got["home/.agents/AGENTS.md"] != "v2" {
		t.Fatalf("reconciled tree = %v", got)
	}
}

func TestResolveRefAndPruneKeepCurrentPinnedAndNewest(t *testing.T) {
	ctx := context.Background()
	s := newService(t)
	var ids []string
	for i := 0; i < KeepRevisions+3; i++ {
		ids = append(ids, publishFiles(t, s, map[string]string{"AGENTS.md": string(rune('a' + i))}, nil))
		// Revisions are ordered by time; make it distinct.
		time.Sleep(2 * time.Millisecond)
	}
	if _, err := s.ResolveRef(ctx, "personal@"+ids[0][:6]); err == nil {
		t.Fatal("a six-character prefix was accepted")
	}
	if _, err := s.ResolveRef(ctx, "ghost"); err == nil {
		t.Fatal("an unknown setup resolved")
	}
	last := ids[len(ids)-2]
	r, err := s.ResolveRef(ctx, "personal@"+last[:10])
	if err != nil || r.Revision != last {
		t.Fatalf("resolve = %+v %v", r, err)
	}
	// Pruning ran on every commit: only the newest KeepRevisions are left,
	// and a pruned revision no longer resolves.
	history, _ := s.store.ListAgentSetupRevisions(ctx, "personal")
	if len(history) != KeepRevisions {
		t.Fatalf("%d revisions kept, want %d", len(history), KeepRevisions)
	}
	if _, err := s.ResolveRef(ctx, "personal@"+ids[0][:10]); err == nil {
		t.Fatal("a pruned revision resolved")
	}
}
