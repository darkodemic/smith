package transfer

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/darkodemic/smith/internal/ops"
)

// Review finding E11: a symbolic link anywhere on the path, not only at its
// last component, is seen in its parent's listing and refused.
func TestLinkedAncestorSeesALinkHigherUp(t *testing.T) {
	if got := AncestorParents("/workspace/api/cfg/settings.json"); len(got) != 2 || got[0] != "/workspace" || got[1] != "/workspace/api" {
		t.Fatalf("ancestor parents = %v", got)
	}
	if got := AncestorParents("/workspace/top.txt"); len(got) != 0 {
		t.Fatalf("a file at the root has no ancestors: %v", got)
	}
	listings := map[string]Listing{
		"/workspace":     {Dir: "/workspace", Entries: map[string]Entry{"api": {Kind: KindSymlink}, "src": {Kind: KindDir}}},
		"/workspace/src": {Dir: "/workspace/src", Entries: map[string]Entry{"cfg": {Kind: KindDir}}},
	}
	if got := LinkedAncestor(listings, "/workspace/api/cfg/settings.json"); got != "/workspace/api" {
		t.Fatalf("linked ancestor = %q", got)
	}
	if got := LinkedAncestor(listings, "/workspace/src/cfg/settings.json"); got != "" {
		t.Fatalf("a plain path has no linked ancestor: %q", got)
	}
	if got := LinkedAncestor(listings, "/workspace/api"); got != "" {
		t.Fatalf("the last component is the caller's check, not an ancestor: %q", got)
	}
}

// Review finding E12: with several PATHs every destination is checked
// before the first one is placed.
func TestPlanMoveRefusesWhatMoveWould(t *testing.T) {
	out := t.TempDir()
	stagedFile := filepath.Join(out, ".smith-get-1", "a.txt")
	stagedDir := filepath.Join(out, ".smith-get-2", "b")
	if err := os.MkdirAll(filepath.Dir(stagedFile), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(stagedFile, []byte("a"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(stagedDir, 0o700); err != nil {
		t.Fatal(err)
	}
	// Free destination: fine. Existing without force: conflict. Type
	// mismatch with force: precondition. A link: never.
	if err := PlanMove(stagedFile, filepath.Join(out, "a.txt"), false); err != nil {
		t.Fatalf("free destination: %v", err)
	}
	if err := os.WriteFile(filepath.Join(out, "b"), []byte("file where a dir goes"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := PlanMove(stagedDir, filepath.Join(out, "b"), false); ops.CategoryOf(err) != ops.CategoryConflict {
		t.Fatalf("existing without --force: %v", err)
	}
	if err := PlanMove(stagedDir, filepath.Join(out, "b"), true); ops.CategoryOf(err) != ops.CategoryPrecondition {
		t.Fatalf("type mismatch with --force: %v", err)
	}
	if err := os.Symlink(filepath.Join(out, "b"), filepath.Join(out, "link")); err != nil {
		t.Fatal(err)
	}
	if err := PlanMove(stagedFile, filepath.Join(out, "link"), true); ops.CategoryOf(err) != ops.CategoryPrecondition {
		t.Fatalf("a link destination: %v", err)
	}
	// Nothing moved.
	if _, err := os.Stat(stagedFile); err != nil {
		t.Fatal("PlanMove must not move anything")
	}
}
