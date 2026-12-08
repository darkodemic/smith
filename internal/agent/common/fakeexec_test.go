package common

import (
	"context"
	"strings"
	"testing"

	"github.com/darkodemic/smith/internal/backend"
	"github.com/darkodemic/smith/internal/ops"
)

type scripted struct {
	calls   [][]string
	replies map[string]backend.ExecResult
}

func (s *scripted) Exec(_ context.Context, cmd backend.Command) (backend.ExecResult, error) {
	s.calls = append(s.calls, cmd.Argv)
	if r, ok := s.replies[strings.Join(cmd.Argv, " ")]; ok {
		return r, nil
	}
	return backend.ExecResult{ExitCode: 127, Stderr: []byte("not scripted")}, nil
}

func (s *scripted) Stream(context.Context, backend.Command) (backend.Stream, error) {
	return nil, ops.New(ops.CategoryUnsupported, "no streams")
}

func TestProbeVersion(t *testing.T) {
	ex := &scripted{replies: map[string]backend.ExecResult{
		"/usr/local/bin/claude --version": {Stdout: []byte("2.1.261 (Claude Code)\n")},
		"/usr/local/bin/codex --version":  {Stdout: []byte("codex-cli 0.124.0\n")},
		"/usr/local/bin/broken --version": {ExitCode: 1},
		"/usr/local/bin/weird --version":  {Stdout: []byte("no version here")},
	}}
	if v, err := ProbeVersion(context.Background(), ex, "/usr/local/bin/claude", "dev"); err != nil || v != "2.1.261" {
		t.Fatalf("claude: %q %v", v, err)
	}
	if v, err := ProbeVersion(context.Background(), ex, "/usr/local/bin/codex", "dev"); err != nil || v != "0.124.0" {
		t.Fatalf("codex: %q %v", v, err)
	}
	if _, err := ProbeVersion(context.Background(), ex, "/usr/local/bin/broken", "dev"); ops.CategoryOf(err) != ops.CategoryPrecondition {
		t.Fatalf("broken: %v", err)
	}
	if _, err := ProbeVersion(context.Background(), ex, "/usr/local/bin/weird", "dev"); ops.CategoryOf(err) != ops.CategoryPrecondition {
		t.Fatalf("weird: %v", err)
	}
	if ex.calls[0][len(ex.calls[0])-1] != "--version" {
		t.Fatalf("argv = %v", ex.calls[0])
	}
}

func TestFileExistsAndGlob(t *testing.T) {
	ex := &scripted{replies: map[string]backend.ExecResult{
		"/usr/bin/test -s /home/dev/.claude/projects/-workspace/abc.jsonl": {ExitCode: 0},
		"/usr/bin/find /home/dev/.codex/sessions -type f -name rollout-*.jsonl -printf %T@ %p\n": {Stdout: []byte(
			"1700000000.1 /home/dev/.codex/sessions/2026/09/05/rollout-a.jsonl\n1700000900.5 /home/dev/.codex/sessions/2026/09/05/rollout-b.jsonl\n")},
	}}
	ok, err := FileExists(context.Background(), ex, "dev", "/home/dev/.claude/projects/-workspace/abc.jsonl")
	if err != nil || !ok {
		t.Fatalf("exists: %v %v", ok, err)
	}
	ok, err = FileExists(context.Background(), ex, "dev", "/home/dev/missing")
	if err != nil || ok {
		t.Fatalf("missing: %v %v", ok, err)
	}
	if _, err := FileExists(context.Background(), ex, "dev", "relative"); ops.CategoryOf(err) != ops.CategoryInvalidInput {
		t.Fatalf("relative: %v", err)
	}
	files, err := Glob(context.Background(), ex, "dev", "/home/dev/.codex/sessions", "rollout-*.jsonl")
	if err != nil || len(files) != 2 || !strings.HasSuffix(files[0], "rollout-b.jsonl") {
		t.Fatalf("glob = %v %v", files, err)
	}
}

func TestStopCommand(t *testing.T) {
	c := StopCommand("dev", 4242, "/usr/local/bin/claude")
	if strings.Join(c.Argv, " ") != "/bin/kill -TERM 4242" || c.User != "dev" {
		t.Fatalf("pid stop = %+v", c)
	}
	c = StopCommand("dev", 0, "/usr/local/bin/claude")
	if c.Argv[0] != "/usr/bin/pkill" || c.Argv[len(c.Argv)-1] != `^/usr/local/bin/claude( |$)` {
		t.Fatalf("pkill stop = %+v", c)
	}
	if PIDFromOptions(map[string]string{"pid": "12"}) != 12 || PIDFromOptions(map[string]string{"pid": "-1"}) != 0 || PIDFromOptions(nil) != 0 {
		t.Fatal("PIDFromOptions")
	}
	if got := strings.Join(EnvSlice(map[string]string{"B": "2", "A": "1"}), ","); got != "A=1,B=2" {
		t.Fatalf("EnvSlice = %q", got)
	}
}
