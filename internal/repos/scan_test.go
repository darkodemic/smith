package repos

import (
	"os"
	"path/filepath"
	"testing"
)

// Review finding E6: a linked worktree (a .git file) is a checkout too.
func TestFindCheckoutsSeesLinkedWorktrees(t *testing.T) {
	root := t.TempDir()
	wt := filepath.Join(root, "feature")
	if err := os.MkdirAll(wt, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wt, ".git"), []byte("gitdir: /somewhere/.git/worktrees/feature\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := FindCheckouts(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0] != wt {
		t.Fatalf("a .git file must count as a checkout: %v", got)
	}
}
