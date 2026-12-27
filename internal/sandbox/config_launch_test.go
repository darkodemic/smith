package sandbox

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/darkodemic/smith/internal/backend"
	"github.com/darkodemic/smith/internal/backend/fake"
	"github.com/darkodemic/smith/internal/sessioninit"
)

// TestAgentHelperScriptNamesTheWrapperAndCarriesNoSecret: the helper is what
// an operator runs in a sandbox shell instead of the agent binary, which
// would come up unconfigured and unauthenticated (T2 finding #81). It must
// point at the wrapper, say what to do when nothing is staged, and hold
// nothing sensitive of its own.
func TestAgentHelperScriptNamesTheWrapperAndCarriesNoSecret(t *testing.T) {
	text := string(agentHelperScript())
	if !strings.Contains(text, SessionInitPath+" agent launch") {
		t.Fatalf("helper must exec the wrapper:\n%s", text)
	}
	if !strings.Contains(text, sessioninit.DefaultLaunchStageDir) || !strings.Contains(text, "smith agent resume") {
		t.Fatalf("helper must check the stage and name the way back:\n%s", text)
	}
	// Starting a second copy of a live agent fails inside the agent with a
	// message about its conversation being in use, which reads like a bug
	// (T2 finding #83); the helper says it plainly instead.
	if !strings.Contains(text, "already running") || !strings.Contains(text, "pgrep") || !strings.Contains(text, "smith attach") {
		t.Fatalf("helper must refuse when the agent is already running:\n%s", text)
	}
	for _, forbidden := range []string{"CLAUDE_CODE_OAUTH_TOKEN", "ANTHROPIC", "Bearer", "sk-ant"} {
		if strings.Contains(text, forbidden) {
			t.Fatalf("helper must not mention %q", forbidden)
		}
	}
}

// runUnderZeroUmask runs a helper script with /bin/sh the way the rootless
// Docker daemon starts exec processes: with umask 0 (finding #91).
func runUnderZeroUmask(t *testing.T, script string, stdin string, args ...string) {
	t.Helper()
	argv := append([]string{"-c", `umask 0; s="$1"; shift; exec /bin/sh -c "$s" sh "$@"`, "outer", script}, args...)
	cmd := exec.Command("/bin/sh", argv...)
	cmd.Stdin = strings.NewReader(stdin)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("script failed: %v\n%s", err, out)
	}
}

func modeOf(t *testing.T, p string) os.FileMode {
	t.Helper()
	fi, err := os.Lstat(p)
	if err != nil {
		t.Fatal(err)
	}
	return fi.Mode().Perm()
}

// TestWriteFileScriptIgnoresInheritedUmask: config, seed, git identity and
// task files are written through this script under the daemon's umask 0;
// the script must still create 0755 directories and 0644 files.
func TestWriteFileScriptIgnoresInheritedUmask(t *testing.T) {
	home := t.TempDir()
	target := filepath.Join(home, ".smith", "claude", "settings.json")
	runUnderZeroUmask(t, writeFileScript, "{}\n", target)
	for p, want := range map[string]os.FileMode{
		filepath.Join(home, ".smith"):           0o755,
		filepath.Join(home, ".smith", "claude"): 0o755,
		target:                                  0o644,
	} {
		if got := modeOf(t, p); got != want {
			t.Errorf("%s: mode %o, want %o", p, got, want)
		}
	}
	if b, _ := os.ReadFile(target); string(b) != "{}\n" {
		t.Fatalf("content = %q", b)
	}
}

// TestSandboxModesScriptRepairsOnlySmithPaths: older launches left Smith's
// paths world-writable. The repair drops group and other write on exactly
// those paths, closes the configuration root, and leaves user data and
// symlink targets alone.
func TestSandboxModesScriptRepairsOnlySmithPaths(t *testing.T) {
	home := t.TempDir()
	outside := t.TempDir()
	mk := func(rel string, dir bool) string {
		p := filepath.Join(home, rel)
		if dir {
			if err := os.MkdirAll(p, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(p, 0o777); err != nil {
				t.Fatal(err)
			}
			return p
		}
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(p, 0o666); err != nil {
			t.Fatal(err)
		}
		return p
	}
	smithDir := mk(".smith", true)
	root := mk(".smith/claude", true)
	seed := mk(".smith/claude/.claude.json", false)
	gitconfig := mk(".gitconfig", false)
	gitDir := mk(".config/git", true)
	gitFile := mk(".config/git/smith-identity", false)
	localDir := mk(".local", true)
	userFile := mk("notes.txt", false)
	if err := os.Chmod(outside, 0o777); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(localDir, "bin")); err != nil {
		t.Fatal(err)
	}

	runUnderZeroUmask(t, sandboxModesScript, "", home, root)

	for p, want := range map[string]os.FileMode{
		smithDir:  0o755,
		root:      0o700,
		gitconfig: 0o644,
		gitDir:    0o755,
		gitFile:   0o644,
		localDir:  0o755,
		seed:      0o666, // inside the closed root; the repair does not recurse
		userFile:  0o666, // user data is never touched
		outside:   0o777, // a symlinked path is never followed
	} {
		if got := modeOf(t, p); got != want {
			t.Errorf("%s: mode %o, want %o", p, got, want)
		}
	}
}

// fakeModesCall lets a fake /bin/sh handler recognise tightenSandboxModes and
// record its home and configuration root instead of treating it as a write.
func fakeModesCall(rt *fake.Runtime, cmd backend.Command) bool {
	if len(cmd.Argv) < 6 || cmd.Argv[2] != sandboxModesScript {
		return false
	}
	rt.State.Set("modes:"+cmd.Argv[4], cmd.Argv[5])
	return true
}

// TestLinkScriptPointsTheLinkAtTheLauncherUnderZeroUmask: the launcher's
// link (T-0028) is made under the daemon's umask 0 like every other file
// Smith writes into the home; the script creates the directory with 0755,
// points the link at the target and replaces whatever was there, since the
// link is Smith's and is rewritten on every launch.
func TestLinkScriptPointsTheLinkAtTheLauncherUnderZeroUmask(t *testing.T) {
	home := t.TempDir()
	target := filepath.Join(home, ".local", "share", "claude", "versions", "smith")
	runUnderZeroUmask(t, writeFileScript, "#!/bin/sh\nexit 0\n", target)
	link := filepath.Join(home, ".local", "bin", "claude")
	runUnderZeroUmask(t, linkScript, "", target, link)
	if got, err := os.Readlink(link); err != nil || got != target {
		t.Fatalf("link = %q %v; want %s", got, err, target)
	}
	if got := modeOf(t, filepath.Join(home, ".local", "bin")); got != 0o755 {
		t.Fatalf(".local/bin mode %o, want 755", got)
	}
	// A stray file or an older link in the way is replaced.
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(link, []byte("stale"), 0o644); err != nil {
		t.Fatal(err)
	}
	runUnderZeroUmask(t, linkScript, "", target, link)
	if got, err := os.Readlink(link); err != nil || got != target {
		t.Fatalf("link after a stray file = %q %v; want %s", got, err, target)
	}
}
