package claude

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/darkodemic/smith/internal/agent"
)

// TestHomeLauncherBringsTheManagedAgentBackAndRefusesUpdates: the launcher
// Smith links at ~/.local/bin/claude (T-0028) runs the helper when called
// bare, refuses the two update paths with a word about the image, and runs
// the image's binary with any other arguments; it names no secret.
func TestHomeLauncherBringsTheManagedAgentBackAndRefusesUpdates(t *testing.T) {
	a := New()
	l := a.HomeLauncher(agent.Spec{Home: "/home/dev"})
	if l.Path != "/home/dev/.local/share/claude/versions/smith" || l.Link != "/home/dev/.local/bin/claude" || len(l.Content) == 0 {
		t.Fatalf("launcher = %+v", l)
	}
	if empty := a.HomeLauncher(agent.Spec{}); empty.Path != "" || empty.Link != "" {
		t.Fatalf("no home must mean no launcher: %+v", empty)
	}
	for _, forbidden := range []string{"CLAUDE_CODE_OAUTH_TOKEN", "ANTHROPIC", "Bearer", "sk-ant"} {
		if strings.Contains(string(l.Content), forbidden) {
			t.Fatalf("launcher must not mention %q", forbidden)
		}
	}
	dir := t.TempDir()
	binary, helper, script := filepath.Join(dir, "claude"), filepath.Join(dir, "smith-agent"), filepath.Join(dir, "launcher")
	for p, body := range map[string]string{binary: "#!/bin/sh\necho \"binary $*\"\n", helper: "#!/bin/sh\necho helper\n"} {
		if err := os.WriteFile(p, []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(script, launcherScript(binary, helper), 0o755); err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) (string, int) {
		t.Helper()
		out, err := exec.Command(script, args...).CombinedOutput()
		var ee *exec.ExitError
		switch {
		case err == nil:
			return string(out), 0
		case errors.As(err, &ee):
			return string(out), ee.ExitCode()
		}
		t.Fatalf("launcher %v: %v", args, err)
		return "", -1
	}
	if out, code := run(); out != "helper\n" || code != 0 {
		t.Fatalf("bare claude = %q %d; want the helper", out, code)
	}
	if out, code := run("--version"); out != "binary --version\n" || code != 0 {
		t.Fatalf("claude --version = %q %d", out, code)
	}
	if out, code := run("-p", "hi there", "--model", "opus"); out != "binary -p hi there --model opus\n" || code != 0 {
		t.Fatalf("claude with arguments = %q %d", out, code)
	}
	for _, sub := range []string{"update", "install"} {
		if out, code := run(sub); code != 1 || !strings.Contains(out, "image refresh") || strings.Contains(out, "binary") {
			t.Fatalf("claude %s = %q %d; want a refusal", sub, out, code)
		}
	}
}
