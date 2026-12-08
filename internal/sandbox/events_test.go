package sandbox

import (
	"os"
	osexec "os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The event helper runs as written, with a curl that records what it was
// asked to post and the jq of this machine.
func TestEventHelperPostsInTheBackgroundAndRunsTheOperatorsStatusline(t *testing.T) {
	if _, err := osexec.LookPath("jq"); err != nil {
		t.Skip("jq is not installed here")
	}
	home := t.TempDir()
	bin := t.TempDir()
	log := filepath.Join(t.TempDir(), "posts")
	// A slow curl, as with an unreachable proxy: the helper must not wait
	// for it, and must not keep its output open for it either.
	curl := "#!/bin/sh\nfor a in \"$@\"; do last=\"$a\"; done\nbody=$(cat)\nsleep 0.5\nprintf '%s %s\\n' \"$last\" \"$body\" >> " + log + "\n"
	if err := os.WriteFile(filepath.Join(bin, "curl"), []byte(curl), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(home, ".smith", "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	helper := eventHelperPath(home)
	if err := os.WriteFile(helper, eventHelperScript(home), 0o755); err != nil {
		t.Fatal(err)
	}
	run := func(kind, input string) string {
		c := osexec.Command(helper, kind)
		c.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"))
		c.Stdin = strings.NewReader(input)
		start := time.Now()
		out, err := c.Output()
		if err != nil {
			t.Fatalf("%s: %v", kind, err)
		}
		if d := time.Since(start); d > 300*time.Millisecond {
			t.Fatalf("%s waited %v for the post", kind, d)
		}
		return string(out)
	}
	posts := func(n int) string {
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			b, _ := os.ReadFile(log)
			if strings.Count(string(b), "\n") >= n {
				return string(b)
			}
			time.Sleep(20 * time.Millisecond)
		}
		b, _ := os.ReadFile(log)
		return string(b)
	}
	if out := run("hook", `{"hook_event_name":"Stop","last_assistant_message":"a long answer stays here"}`); out != "" {
		t.Fatalf("a hook printed %q", out)
	}
	if got := posts(1); got != "http://events.smith.internal/v1/hook {\"hook_event_name\":\"Stop\",\"error\":null}\n" {
		t.Fatalf("hook post = %q", got)
	}
	// The statusline posts rate_limits once, prints nothing without an
	// operator statusline, and does not post the same numbers again.
	in := `{"model":{"id":"x"},"rate_limits":{"five_hour":{"used_percentage":12,"resets_at":1761156000}}}`
	if out := run("statusline", in); out != "" {
		t.Fatalf("statusline printed %q", out)
	}
	if got := posts(2); !strings.Contains(got, "http://events.smith.internal/v1/statusline {\"five_hour\":{\"used_percentage\":12,\"resets_at\":1761156000}}") {
		t.Fatalf("statusline post = %q", got)
	}
	run("statusline", in)
	time.Sleep(800 * time.Millisecond)
	if got := posts(2); strings.Count(got, "/v1/statusline") != 1 {
		t.Fatalf("the same numbers were posted again: %q", got)
	}
	// New numbers go out at once; the operator's statusline runs with the
	// same input and its output is the statusline.
	if err := os.WriteFile(filepath.Join(home, statuslineInnerRel), []byte(`jq -r '"op: " + .model.id'`), 0o644); err != nil {
		t.Fatal(err)
	}
	if out := run("statusline", strings.Replace(in, "12", "13", 1)); out != "op: x\n" {
		t.Fatalf("operator statusline = %q", out)
	}
	if got := posts(3); strings.Count(got, "/v1/statusline") != 2 {
		t.Fatalf("new numbers were not posted: %q", got)
	}
	// Without rate limits there is nothing to post.
	run("statusline", `{"model":{"id":"y"}}`)
	time.Sleep(800 * time.Millisecond)
	if got := posts(3); strings.Count(got, "\n") != 3 {
		t.Fatalf("posted without rate limits: %q", got)
	}
}
