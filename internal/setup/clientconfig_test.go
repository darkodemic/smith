package setup

import (
	"strings"
	"testing"
)

const (
	tildeConf = "~/.ssh/smith.conf"
	absConf   = "/home/alice/.ssh/smith.conf"
)

// TestEnsureSSHIncludeGoesOnTopOfAnExistingConfig pins the one placement
// rule that matters: an Include inside a Host block applies only to that
// block, and the operator's file starts with `Host *`, so the fenced block
// must come first.
func TestEnsureSSHIncludeGoesOnTopOfAnExistingConfig(t *testing.T) {
	orig := "Host *\n  IdentityAgent ~/.ssh/agent.sock\n\nHost work\n  HostName work.example\n"
	out, action := EnsureSSHInclude(orig, tildeConf, absConf)
	if action != IncludeAdded {
		t.Fatalf("action = %s", action)
	}
	if !strings.HasPrefix(out, "# BEGIN smith") {
		t.Fatalf("block must be first:\n%s", out)
	}
	if !strings.Contains(out, "\nInclude ~/.ssh/smith.conf\n# END smith\n\nHost *\n") {
		t.Fatalf("block, blank line, then the operator's content:\n%s", out)
	}
	if !strings.HasSuffix(out, orig) {
		t.Fatalf("the operator's content must be untouched:\n%s", out)
	}
	// Idempotent: a second pass changes nothing.
	again, action := EnsureSSHInclude(out, tildeConf, absConf)
	if action != IncludePresent || again != out {
		t.Fatalf("second pass = %s\n%s", action, again)
	}
	// Removal restores the original exactly.
	restored, ok := RemoveSSHInclude(out, tildeConf, absConf)
	if !ok || restored != orig {
		t.Fatalf("restored = %v\n%q\nwant\n%q", ok, restored, orig)
	}
}

func TestEnsureSSHIncludeOnAMissingOrEmptyConfig(t *testing.T) {
	out, action := EnsureSSHInclude("", tildeConf, absConf)
	if action != IncludeAdded || !strings.HasPrefix(out, "# BEGIN smith") || strings.HasSuffix(out, "\n\n") {
		t.Fatalf("empty file: %s\n%q", action, out)
	}
	restored, ok := RemoveSSHInclude(out, tildeConf, absConf)
	if !ok || restored != "" {
		t.Fatalf("restored = %v %q", ok, restored)
	}
}

// TestEnsureSSHIncludeFencesAHandWrittenLineInPlace covers the operator who
// followed the earlier instruction and added the line by hand: it is wrapped
// where it is, so uninstall can remove it, and nothing is moved.
func TestEnsureSSHIncludeFencesAHandWrittenLineInPlace(t *testing.T) {
	for _, spelling := range []string{"Include ~/.ssh/smith.conf", "Include /home/alice/.ssh/smith.conf", "include = ~/.ssh/smith.conf"} {
		orig := spelling + "\n\nHost *\n  IdentityAgent ~/.ssh/agent.sock\n"
		out, action := EnsureSSHInclude(orig, tildeConf, absConf)
		if action != IncludeFenced {
			t.Fatalf("%q: action = %s", spelling, action)
		}
		if strings.Count(out, "Include") != 1 {
			t.Fatalf("%q: the line must be wrapped, not duplicated:\n%s", spelling, out)
		}
		if !strings.HasPrefix(out, "# BEGIN smith") || !strings.Contains(out, "# END smith\n\nHost *\n") {
			t.Fatalf("%q: wrapped in place:\n%s", spelling, out)
		}
		if _, action := EnsureSSHInclude(out, tildeConf, absConf); action != IncludePresent {
			t.Fatalf("%q: second pass = %s", spelling, action)
		}
		// Once fenced the line is setup's: uninstall removes it and leaves
		// the rest of the operator's file as it was.
		restored, ok := RemoveSSHInclude(out, tildeConf, absConf)
		if !ok || restored != "Host *\n  IdentityAgent ~/.ssh/agent.sock\n" {
			t.Fatalf("%q: removal must drop the fenced line only: %v %q", spelling, ok, restored)
		}
	}
}

// TestRemoveSSHIncludeLeavesWhatSetupDidNotWrite: an Include the operator
// never let setup fence stays, and a fence for something else is not ours.
func TestRemoveSSHIncludeLeavesWhatSetupDidNotWrite(t *testing.T) {
	bare := "Include ~/.ssh/smith.conf\nHost *\n"
	if out, ok := RemoveSSHInclude(bare, tildeConf, absConf); ok || out != bare {
		t.Fatalf("a hand-written line is the operator's: %v %q", ok, out)
	}
	other := Fenced("Include ~/.ssh/other.conf") + "\nHost *\n"
	if out, ok := RemoveSSHInclude(other, tildeConf, absConf); ok || out != other {
		t.Fatalf("a fence without our Include is not ours: %v %q", ok, out)
	}
	none := "Host *\n  User alice\n"
	if out, ok := RemoveSSHInclude(none, tildeConf, absConf); ok || out != none {
		t.Fatalf("nothing to remove: %v %q", ok, out)
	}
}

// TestZshCompletionBlockRoundTrip pins the .zshrc edit of the client step:
// the fenced line goes at the end, after the operator's compinit, a second
// pass changes nothing, and removal restores a newline-terminated file byte
// for byte.
func TestZshCompletionBlockRoundTrip(t *testing.T) {
	orig := "autoload -Uz compinit\ncompinit\nalias ll='ls -l'\n"
	out, added := AppendZshCompletion(orig)
	if !added {
		t.Fatal("the block must be added")
	}
	want := orig + "\n# BEGIN smith (managed by `smith install`; removed by `smith uninstall`)\n" + ZshCompletionLine + "\n# END smith\n"
	if out != want {
		t.Fatalf("out =\n%q\nwant\n%q", out, want)
	}
	if again, added := AppendZshCompletion(out); added || again != out {
		t.Fatalf("second pass must change nothing: %v\n%s", added, again)
	}
	restored, ok := RemoveZshCompletion(out)
	if !ok || restored != orig {
		t.Fatalf("restored = %v\n%q\nwant\n%q", ok, restored, orig)
	}

	// Every newline-terminated file comes back byte for byte, blank or
	// whitespace-only ones included; a last line without its newline keeps
	// the one it got.
	for _, c := range []string{"", "\n", "   \n", "compinit\n\n", "a\r\ncompinit\r\n"} {
		out, _ := AppendZshCompletion(c)
		if restored, ok := RemoveZshCompletion(out); !ok || restored != c {
			t.Errorf("%q: restored = %v %q", c, ok, restored)
		}
	}
	out, _ = AppendZshCompletion("compinit")
	if restored, _ := RemoveZshCompletion(out); restored != "compinit\n" {
		t.Errorf("unterminated: %q", restored)
	}
}

// TestZshCompletionLeavesTheOperatorsOwnLines covers what the client step
// must not touch: a completion line the operator wrote outside the fence,
// and another smith fence in the same file.
func TestZshCompletionLeavesTheOperatorsOwnLines(t *testing.T) {
	own := "compinit\nsource <(smith completion zsh)\n"
	if out, added := AppendZshCompletion(own); added || out != own {
		t.Fatalf("an existing line of the operator's must suffice: %v %q", added, out)
	}
	if out, removed := RemoveZshCompletion(own); removed || out != own {
		t.Fatalf("an unfenced line is the operator's: %v %q", removed, out)
	}
	// A comment that mentions the call loads nothing.
	commented := "compinit\n# old: source <(smith completion zsh)\n"
	if _, added := AppendZshCompletion(commented); !added {
		t.Fatal("a commented-out line must not count as loading the completion")
	}
	other := "# BEGIN smith\nexport FOO=1\n# END smith\ncompinit\n"
	out, _ := AppendZshCompletion(other)
	restored, ok := RemoveZshCompletion(out)
	if !ok || restored != other {
		t.Fatalf("only the completion fence goes:\n%q\nwant\n%q", restored, other)
	}
	// Content after the block keeps the blank line before it.
	mid := "compinit\n\n# BEGIN smith\n" + ZshCompletionLine + "\n# END smith\nalias x=y\n"
	if restored, ok := RemoveZshCompletion(mid); !ok || restored != "compinit\n\nalias x=y\n" {
		t.Fatalf("block in the middle: %v %q", ok, restored)
	}
}
