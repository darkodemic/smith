package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/darkodemic/smith/internal/paths"
	"github.com/darkodemic/smith/internal/setup"
)

// TestCompletionScriptsMatchTheCompletionCommand: what the tarball install
// writes and the client step offers is exactly what `smith completion
// <shell>` prints, the text the smith package ships.
func TestCompletionScriptsMatchTheCompletionCommand(t *testing.T) {
	scripts, err := completionScripts(newApp(&bytes.Buffer{}, &bytes.Buffer{}).rootCommand())
	if err != nil {
		t.Fatal(err)
	}
	for _, shell := range []string{paths.ShellBash, paths.ShellZsh, paths.ShellFish} {
		var out, errOut bytes.Buffer
		if code := run([]string{"completion", shell}, &out, &errOut); code != 0 {
			t.Fatalf("completion %s: exit %d %s", shell, code, errOut.String())
		}
		if scripts[shell] == "" || scripts[shell] != out.String() {
			t.Errorf("%s script differs from `smith completion %s`", shell, shell)
		}
	}
}

// completionEnv isolates one client completion test: a fresh home, the
// given login shell, no XDG or ZDOTDIR overrides, and a data root of its own
// so that a script installed on the machine running the test does not count.
// It returns the home and the data root.
func completionEnv(t *testing.T, shell string) (home, share string) {
	t.Helper()
	home = t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("SHELL", "/usr/bin/"+shell)
	for _, v := range []string{"ZDOTDIR", "XDG_DATA_HOME", "XDG_CONFIG_HOME", "BASH_COMPLETION_USER_DIR"} {
		t.Setenv(v, "")
	}
	saved := paths.Datadir
	share = filepath.Join(t.TempDir(), "share")
	paths.Datadir = filepath.Join(share, "smith")
	t.Cleanup(func() { paths.Datadir = saved })
	return home, share
}

// completionApp is an app at a terminal, or not, with its output in out.
func completionApp(out *bytes.Buffer, terminal bool) *app {
	a := newApp(out, out)
	a.setupEnv = &setupEnv{terminal: func() bool { return terminal }}
	return a
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// TestClientZshCompletionThroughInstallAndUninstall drives the whole client
// step: without an answer it only prints the line, --shell-completion yes
// appends the fenced line once, and uninstall --client restores .zshrc byte
// for byte while keeping its mode.
func TestClientZshCompletionThroughInstallAndUninstall(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("the client step refuses root")
	}
	home, _ := completionEnv(t, "zsh")
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("SMITH_REMOTES", filepath.Join(home, ".config", "smith", "remotes.yaml"))
	writeFile(t, filepath.Join(home, ".ssh", "id_ed25519_smith.pub"), "ssh-ed25519 AAAA test\n")
	rc := filepath.Join(home, ".zshrc")
	orig := "autoload -Uz compinit\ncompinit\n"
	writeFile(t, rc, orig)
	var out, errOut bytes.Buffer
	run := func(args ...string) string {
		t.Helper()
		out.Reset()
		errOut.Reset()
		if code := run(args, &out, &errOut); code != 0 {
			t.Fatalf("%v: exit %d %s%s", args, code, out.String(), errOut.String())
		}
		return out.String() + errOut.String()
	}

	seen := run("install", "--client", "--non-interactive")
	if readFile(t, rc) != orig || !strings.Contains(seen, "zsh completion for smith: add this line at the end of ~/.zshrc, after compinit") || !strings.Contains(seen, setup.ZshCompletionLine) {
		t.Fatalf("without an answer only the line is printed:\n%s", seen)
	}

	seen = run("install", "--client", "--non-interactive", "--shell-completion", "yes")
	added := readFile(t, rc)
	if want, _ := setup.AppendZshCompletion(orig); added != want || !strings.Contains(seen, "✓ added the zsh completion of smith at the end of ~/.zshrc") {
		t.Fatalf("--shell-completion yes:\n%s\n%s", added, seen)
	}
	if st, _ := os.Stat(rc); st.Mode().Perm() != 0o600 {
		t.Fatalf(".zshrc mode = %o, want the operator's 0600", st.Mode().Perm())
	}
	seen = run("install", "--client", "--non-interactive", "--shell-completion", "yes")
	if readFile(t, rc) != added || !strings.Contains(seen, "~/.zshrc already loads the zsh completion of smith") {
		t.Fatalf("a second run changes nothing:\n%s", seen)
	}

	seen = run("uninstall", "--client", "--non-interactive")
	if readFile(t, rc) != orig || !strings.Contains(seen, "✓ removed the zsh completion block from ~/.zshrc") {
		t.Fatalf("uninstall --client must restore .zshrc:\n%q\n%s", readFile(t, rc), seen)
	}
	if st, _ := os.Stat(rc); st.Mode().Perm() != 0o600 {
		t.Fatalf(".zshrc mode after uninstall = %o", st.Mode().Perm())
	}

	if code := runWithStdin([]string{"install", "--client", "--shell-completion", "maybe"}, strings.NewReader(""), &out, &errOut); code != 2 || !strings.Contains(out.String()+errOut.String(), "--shell-completion must be yes or no") {
		t.Fatalf("a bad answer is invalid input: %d %s%s", code, out.String(), errOut.String())
	}
}

// TestClientZshCompletionAsksWithNoAsTheDefault: at a terminal the line is
// shown and only an explicit yes writes it.
func TestClientZshCompletionAsksWithNoAsTheDefault(t *testing.T) {
	home, _ := completionEnv(t, "zsh")
	rc := filepath.Join(home, ".zshrc")
	writeFile(t, rc, "compinit\n")
	var out bytes.Buffer
	a := completionApp(&out, true)
	for _, answer := range []string{"\n", "n\n"} {
		if err := a.offerShellCompletion(setupFlags{}, home, strings.NewReader(answer)); err != nil {
			t.Fatal(err)
		}
		if readFile(t, rc) != "compinit\n" {
			t.Fatalf("answer %q must not write", answer)
		}
	}
	if !strings.Contains(out.String(), "Add it to ~/.zshrc?") || !strings.Contains(out.String(), "fenced so that `smith uninstall --client` removes it") {
		t.Fatalf("question:\n%s", out.String())
	}
	a = completionApp(&out, true)
	if err := a.offerShellCompletion(setupFlags{}, home, strings.NewReader("y\n")); err != nil {
		t.Fatal(err)
	}
	if !setup.HasZshCompletion(readFile(t, rc)) {
		t.Fatal("yes must add the line")
	}
}

// TestClientZshCompletionLeavesWhatItShouldNotWrite: no .zshrc (nothing
// runs compinit), a .zshrc that is a symbolic link, and a script installed
// system-wide each leave the files alone even with --shell-completion yes;
// ZDOTDIR moves the file that is written.
func TestClientZshCompletionLeavesWhatItShouldNotWrite(t *testing.T) {
	home, share := completionEnv(t, "zsh")
	yes := setupFlags{shellCompletion: "yes"}
	rc := filepath.Join(home, ".zshrc")
	var out bytes.Buffer

	if err := completionApp(&out, false).offerShellCompletion(yes, home, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(rc); err == nil || !strings.Contains(out.String(), "~/.zshrc does not exist") {
		t.Fatalf("a missing .zshrc is not created:\n%s", out.String())
	}

	real := filepath.Join(home, "dotfiles", "zshrc")
	writeFile(t, real, "compinit\n")
	if err := os.Symlink(real, rc); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if err := completionApp(&out, false).offerShellCompletion(yes, home, nil); err != nil {
		t.Fatal(err)
	}
	if readFile(t, real) != "compinit\n" || !strings.Contains(out.String(), "is a symbolic link") {
		t.Fatalf("a symlinked .zshrc is not written through:\n%s", out.String())
	}

	zdot := filepath.Join(home, ".config", "zsh")
	t.Setenv("ZDOTDIR", zdot)
	writeFile(t, filepath.Join(zdot, ".zshrc"), "compinit\n")
	if err := completionApp(&out, false).offerShellCompletion(yes, home, nil); err != nil {
		t.Fatal(err)
	}
	if !setup.HasZshCompletion(readFile(t, filepath.Join(zdot, ".zshrc"))) {
		t.Fatal("ZDOTDIR names the .zshrc zsh reads")
	}

	t.Setenv("ZDOTDIR", "")
	if err := os.Remove(rc); err != nil {
		t.Fatal(err)
	}
	writeFile(t, rc, "compinit\n")
	writeFile(t, paths.CompletionFiles(share)[paths.ShellZsh], "#compdef smith\n")
	out.Reset()
	if err := completionApp(&out, false).offerShellCompletion(yes, home, nil); err != nil {
		t.Fatal(err)
	}
	if readFile(t, rc) != "compinit\n" || !strings.Contains(out.String(), "zsh completion for smith is installed system-wide") {
		t.Fatalf("a system-wide script makes the .zshrc line unnecessary:\n%s", out.String())
	}
}

// TestClientBashCompletionWritesAMarkedScript: bash gets the script in
// bash-completion's user directory, marked, and uninstall --client removes
// it; a script the operator put there stays in both directions.
func TestClientBashCompletionWritesAMarkedScript(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("the client step refuses root")
	}
	home, _ := completionEnv(t, "bash")
	data := filepath.Join(home, "data")
	t.Setenv("XDG_DATA_HOME", data)
	target := filepath.Join(data, "bash-completion", "completions", "smith")
	var out bytes.Buffer
	a := completionApp(&out, false)
	root := a.rootCommand()
	if err := a.offerShellCompletion(setupFlags{shellCompletion: "yes", root: root}, home, nil); err != nil {
		t.Fatal(err)
	}
	scripts, err := completionScripts(root)
	if err != nil {
		t.Fatal(err)
	}
	if got := readFile(t, target); got != clientCompletionMarker+"\n"+scripts[paths.ShellBash] {
		t.Fatalf("script = %.200q", got)
	}
	if !strings.Contains(out.String(), "bash-completion package") {
		t.Fatalf("output:\n%s", out.String())
	}
	if got := clientCompletionFiles(home); len(got) != 1 || got[0] != target {
		t.Fatalf("uninstall would remove %v", got)
	}

	writeFile(t, target, "# my own\n")
	out.Reset()
	if err := completionApp(&out, false).offerShellCompletion(setupFlags{shellCompletion: "yes", root: root}, home, nil); err != nil {
		t.Fatal(err)
	}
	if readFile(t, target) != "# my own\n" || !strings.Contains(out.String(), "smith did not write it; left alone") {
		t.Fatalf("the operator's script stays:\n%s", out.String())
	}
	if got := clientCompletionFiles(home); len(got) != 0 {
		t.Fatalf("the operator's script is never removed: %v", got)
	}
}

// TestClientCompletionNeverBlocksTheClientStep: a .zshrc that cannot be read
// is reported and the client step still finishes; a .zshrc with another hard
// link is not replaced, since the rename would split it from its other name.
func TestClientCompletionNeverBlocksTheClientStep(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("the client step refuses root")
	}
	home, _ := completionEnv(t, "zsh")
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	writeFile(t, filepath.Join(home, ".ssh", "id_ed25519_smith.pub"), "ssh-ed25519 AAAA test\n")
	rc := filepath.Join(home, ".zshrc")
	if err := os.MkdirAll(rc, 0o755); err != nil {
		t.Fatal(err)
	}
	var out, errOut bytes.Buffer
	if code := run([]string{"install", "--client", "--non-interactive", "--shell-completion", "yes"}, &out, &errOut); code != 0 {
		t.Fatalf("exit %d: %s%s", code, out.String(), errOut.String())
	}
	if seen := out.String() + errOut.String(); !strings.Contains(seen, "shell completion is not set up: cannot read") || !strings.Contains(seen, "register the key once for every sandbox") {
		t.Fatalf("the step must report and go on to the key registration:\n%s", seen)
	}

	if err := os.Remove(rc); err != nil {
		t.Fatal(err)
	}
	writeFile(t, rc, "compinit\n")
	if err := os.Link(rc, filepath.Join(home, "zshrc.link")); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if err := completionApp(&out, false).offerShellCompletion(setupFlags{shellCompletion: "yes"}, home, nil); err != nil {
		t.Fatal(err)
	}
	if readFile(t, rc) != "compinit\n" || !strings.Contains(out.String(), "has other hard links") {
		t.Fatalf("a hard-linked .zshrc is not replaced:\n%s", out.String())
	}
}
