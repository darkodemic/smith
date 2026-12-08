package localrepo

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// newFolder makes a folder without git: plain files, an executable script,
// a .gitignore with an ignored directory and file, and a symbolic link.
func newFolder(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "notes")
	write(t, filepath.Join(dir, "README.md"), "hello\n")
	write(t, filepath.Join(dir, "src/main.go"), "package main\n")
	write(t, filepath.Join(dir, ".gitignore"), "build/\n*.log\n")
	write(t, filepath.Join(dir, "build/out.bin"), "ignored\n")
	write(t, filepath.Join(dir, "debug.log"), "ignored\n")
	write(t, filepath.Join(dir, "run.sh"), "#!/bin/sh\necho hi\n")
	if err := os.Chmod(filepath.Join(dir, "run.sh"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("README.md", filepath.Join(dir, "link.md")); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestListFolderHonorsGitignoreAndNeverCreatesGit(t *testing.T) {
	needGit(t)
	dir := newFolder(t)
	snap, err := ListFolder(context.Background(), isolated, dir, true)
	if err != nil {
		t.Fatal(err)
	}
	var rels []string
	exec := map[string]bool{}
	for _, f := range snap.Files {
		rels = append(rels, f.Rel)
		exec[f.Rel] = f.Exec
		if len(f.ID) != 64 {
			t.Fatalf("%s: ID %q is not a SHA-256 object ID", f.Rel, f.ID)
		}
	}
	if want := []string{".gitignore", "README.md", "run.sh", "src/main.go"}; !reflect.DeepEqual(rels, want) {
		t.Fatalf("files = %v, want %v", rels, want)
	}
	if !exec["run.sh"] || exec["README.md"] {
		t.Fatalf("exec bits = %v", exec)
	}
	if len(snap.Skipped) != 1 || !strings.HasPrefix(snap.Skipped[0], "link.md: a symbolic link") {
		t.Fatalf("skipped = %v", snap.Skipped)
	}
	if _, err := os.Stat(filepath.Join(dir, ".git")); !os.IsNotExist(err) {
		t.Fatal("listing created .git in the operator's folder")
	}
	// A git blob ID in the SHA-256 format is sha256("blob <size>\0" + content).
	sum := sha256.Sum256([]byte("blob 6\x00hello\n"))
	if want := hex.EncodeToString(sum[:]); snap.IDs()["README.md"] != want {
		t.Fatalf("README.md ID %s, want %s", snap.IDs()["README.md"], want)
	}
}

func TestFolderStatusInTheSandboxMatchesTheLocalIDs(t *testing.T) {
	needGit(t)
	dir := newFolder(t)
	snap, err := ListFolder(context.Background(), isolated, dir, true)
	if err != nil {
		t.Fatal(err)
	}
	// The sandbox side runs the same script against a copy; here the copy
	// is the folder itself, so both sides must agree on every ID.
	target := Target{Alias: "unused", Workspace: filepath.Dir(dir), Name: filepath.Base(dir)}
	now, err := ParseFolderStatus(runScript(t, FolderStatusScript(target)))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(now, snap.IDs()) {
		t.Fatalf("sandbox status %v\nlocal snapshot %v", now, snap.IDs())
	}

	// The agent edits one file, adds one, deletes one, and creates a link
	// and an ignored file, neither of which counts.
	write(t, filepath.Join(dir, "README.md"), "hello, changed\n")
	write(t, filepath.Join(dir, "docs/new.md"), "new\n")
	if err := os.Remove(filepath.Join(dir, "src/main.go")); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(dir, "trace.log"), "ignored\n")
	if err := os.Symlink("/dev/zero", filepath.Join(dir, "zero")); err != nil {
		t.Fatal(err)
	}
	now, err = ParseFolderStatus(runScript(t, FolderStatusScript(target)))
	if err != nil {
		t.Fatal(err)
	}
	got := CompareFolder(snap.IDs(), now)
	want := FolderChanges{Changed: []string{"README.md"}, Added: []string{"docs/new.md"}, Deleted: []string{"src/main.go"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("changes = %+v, want %+v", got, want)
	}
	if got.String() != "1 changed, 1 new, 1 deleted" {
		t.Fatalf("summary %q", got.String())
	}
}

func TestFolderStatusOfAMissingFolderIsEmpty(t *testing.T) {
	needGit(t)
	target := Target{Alias: "unused", Workspace: t.TempDir(), Name: "gone"}
	now, err := ParseFolderStatus(runScript(t, FolderStatusScript(target)))
	if err != nil || len(now) != 0 {
		t.Fatalf("missing folder: %v %v", now, err)
	}
	if c := CompareFolder(map[string]string{"a": "1"}, now); len(c.Deleted) != 1 || c.Empty() {
		t.Fatalf("everything deleted: %+v", c)
	}
}

func TestParseFolderStatusRefusesMismatchesAndDropsUnsafePaths(t *testing.T) {
	if _, err := ParseFolderStatus("a\nb\n" + folderStatusSeparator + "\nx\n"); err == nil {
		t.Fatal("a count mismatch must fail")
	}
	got, err := ParseFolderStatus("ok.txt\n../escape\nweird*name\n" + folderStatusSeparator + "\n1\n2\n3\n")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, map[string]string{"ok.txt": "1"}) {
		t.Fatalf("parsed %v", got)
	}
}

func TestHashFilesSkipsWhatIsMissing(t *testing.T) {
	needGit(t)
	dir := newFolder(t)
	ids, err := HashFiles(context.Background(), isolated, dir, []string{"README.md", "missing.txt", "link.md"})
	if err != nil {
		t.Fatal(err)
	}
	if len(ids) != 1 || len(ids["README.md"]) != 64 {
		t.Fatalf("ids = %v", ids)
	}
}

// Review finding E3: paths with a version control component never come
// back from a sandbox, whatever the status listing says.
func TestParseFolderStatusDropsVersionControlPaths(t *testing.T) {
	out := "src/main.go\n.git/config\nsub/.hg/hgrc\nREADME.md\n" + folderStatusSeparator + "\naaa bbb ccc ddd\n"
	files, err := ParseFolderStatus(out)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := files[".git/config"]; ok {
		t.Fatal(".git/config must be dropped")
	}
	if _, ok := files["sub/.hg/hgrc"]; ok {
		t.Fatal("a nested .hg must be dropped")
	}
	if files["src/main.go"] != "aaa" || files["README.md"] != "ddd" {
		t.Fatalf("ordinary files must stay with their ids: %v", files)
	}
	if !vcsComponent(".git/x") || !vcsComponent("a/.svn/b") || vcsComponent("a/.gitignore") || vcsComponent("src/git/x") {
		t.Fatal("vcsComponent misclassifies")
	}
}
