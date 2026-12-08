package gitenv

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestCleanDropsOnlyTheRelocatingVariables(t *testing.T) {
	in := []string{
		"GIT_DIR=/elsewhere/.git",
		"GIT_INDEX_FILE=/elsewhere/.git/index",
		"GIT_WORK_TREE=/elsewhere",
		"GIT_PREFIX=",
		"GIT_COMMON_DIR=/elsewhere/.git",
		"GIT_TERMINAL_PROMPT=0",
		"GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_AUTHOR_NAME=t",
		"HOME=/home/t",
		"PATH=/usr/bin",
	}
	want := []string{"GIT_TERMINAL_PROMPT=0", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_AUTHOR_NAME=t", "HOME=/home/t", "PATH=/usr/bin"}
	got := Clean(in)
	if !slices.Equal(got, want) {
		t.Fatalf("Clean = %q, want %q", got, want)
	}
	if in[0] != "GIT_DIR=/elsewhere/.git" {
		t.Fatal("Clean must not modify its input")
	}
}

// TestEnvironKeepsGitInTheWorkingDirectory is the regression test for T-0032:
// with GIT_DIR and GIT_INDEX_FILE pointing at another repository, as a git
// hook exports them from a worktree, a git child started with Environ() still
// works on the repository of its working directory.
func TestEnvironKeepsGitInTheWorkingDirectory(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	root := t.TempDir()
	other := filepath.Join(root, "other")
	mine := filepath.Join(root, "mine")
	for _, d := range []string{other, mine} {
		if out, err := exec.Command("git", "init", "-q", d).CombinedOutput(); err != nil {
			t.Fatalf("git init %s: %v\n%s", d, err, out)
		}
	}
	t.Setenv("GIT_DIR", filepath.Join(other, ".git"))
	t.Setenv("GIT_INDEX_FILE", filepath.Join(other, ".git", "index"))

	cmd := exec.Command("git", "-C", mine, "rev-parse", "--absolute-git-dir")
	cmd.Env = Environ()
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	got, _ := filepath.EvalSymlinks(strings.TrimSpace(string(out)))
	want, _ := filepath.EvalSymlinks(filepath.Join(mine, ".git"))
	if got != want {
		t.Fatalf("git dir with Environ() = %s, want %s", got, want)
	}

	// Without Clean the same command follows GIT_DIR, which is the defect.
	cmd = exec.Command("git", "-C", mine, "rev-parse", "--absolute-git-dir")
	cmd.Env = os.Environ()
	out, err = cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	got, _ = filepath.EvalSymlinks(strings.TrimSpace(string(out)))
	if got == want {
		t.Fatal("expected the inherited GIT_DIR to redirect git; the test premise no longer holds")
	}
}
