package sessioninit

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func gitCredDir(t *testing.T) string {
	t.Helper()
	old := GitCredentialDir
	GitCredentialDir = filepath.Join(t.TempDir(), "smith-git")
	t.Cleanup(func() { GitCredentialDir = old })
	return GitCredentialDir
}

func TestStageGitCredentialWritesGroupReadableFileAndReplacesIt(t *testing.T) {
	dir := gitCredDir(t)
	doc := "host=github.com\nusername=x-access-token\npassword=github_pat_FAKE\npassword_expiry_utc=1820491200\n"
	var stderr bytes.Buffer
	if code := RunGitCredentialCommand([]string{"stage", "--gid", "1000"}, strings.NewReader(doc), &stderr); code != 0 {
		t.Fatalf("stage exit %d: %s", code, stderr.String())
	}
	info, err := os.Stat(dir)
	if err != nil || info.Mode().Perm() != 0o750 {
		t.Fatalf("dir = %v %v", info, err)
	}
	finfo, err := os.Stat(filepath.Join(dir, GitCredentialFile))
	if err != nil || finfo.Mode().Perm() != 0o640 || !finfo.Mode().IsRegular() {
		t.Fatalf("file = %v %v", finfo, err)
	}
	got, _ := os.ReadFile(filepath.Join(dir, GitCredentialFile))
	if string(got) != doc {
		t.Fatalf("content = %q", got)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 1 {
		t.Fatalf("temporary file left behind: %v", entries)
	}
	// Restaging replaces the document in place; a rotated token arrives
	// without a restart.
	doc2 := "host=github.com\nusername=x-access-token\npassword=github_pat_ROTATED\n"
	if err := StageGitCredential(os.Getgid(), strings.NewReader(doc2)); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(filepath.Join(dir, GitCredentialFile)); string(got) != doc2 {
		t.Fatalf("restaged = %q", got)
	}
	if code := RunGitCredentialCommand([]string{"unstage"}, nil, &stderr); code != 0 {
		t.Fatalf("unstage exit %d: %s", code, stderr.String())
	}
	if _, err := os.Stat(filepath.Join(dir, GitCredentialFile)); !os.IsNotExist(err) {
		t.Fatalf("file must be gone: %v", err)
	}
	if err := UnstageGitCredential(); err != nil {
		t.Fatalf("unstaging twice is fine: %v", err)
	}
}

func TestStageGitCredentialRejectsBadInput(t *testing.T) {
	dir := gitCredDir(t)
	for name, doc := range map[string]string{
		"empty":         "",
		"json":          `{"host":"github.com"}`,
		"no password":   "host=github.com\nusername=x\n",
		"unknown key":   "host=github.com\nusername=x\npassword=y\ntoken=z\n",
		"too large":     "host=github.com\nusername=x\npassword=" + strings.Repeat("p", 70000) + "\n",
		"nul":           "host=github.com\nusername=x\npassword=y\x00\n",
		"host twice":    "host=a.example\nusername=x\npassword=y\n\nhost=a.example\nusername=x\npassword=z\n",
		"host has path": "host=github.com/org\nusername=x\npassword=y\n",
	} {
		if err := StageGitCredential(os.Getgid(), strings.NewReader(doc)); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, GitCredentialFile)); !os.IsNotExist(err) {
		t.Fatal("a rejected document must not leave a file")
	}
	var stderr bytes.Buffer
	if code := RunGitCredentialCommand([]string{"stage", "--gid", "x"}, strings.NewReader(""), &stderr); code != 2 {
		t.Fatalf("bad gid exit %d", code)
	}
	if code := RunGitCredentialCommand([]string{"frob"}, strings.NewReader(""), &stderr); code != 1 {
		t.Fatalf("unknown subcommand exit %d", code)
	}
	if code := RunGitCredentialCommand(nil, nil, &stderr); code != 2 {
		t.Fatalf("no args exit %d", code)
	}
}

func TestStageGitCredentialRefusesSymlinkedTarget(t *testing.T) {
	dir := gitCredDir(t)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatal(err)
	}
	victim := filepath.Join(t.TempDir(), "victim")
	if err := os.Symlink(victim, filepath.Join(dir, GitCredentialFile)); err != nil {
		t.Skip("symlinks unavailable")
	}
	if err := StageGitCredential(os.Getgid(), strings.NewReader("host=github.com\nusername=x\npassword=y\n")); err == nil || !strings.Contains(err.Error(), "symbolic link") {
		t.Fatalf("symlinked target = %v", err)
	}
	if _, err := os.Stat(victim); !os.IsNotExist(err) {
		t.Fatal("nothing may be written through the link")
	}
}
