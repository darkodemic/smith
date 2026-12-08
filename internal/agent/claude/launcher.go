package claude

import (
	"path"

	"github.com/darkodemic/smith/internal/agent"
)

// launcherEntry is the name of Smith's entry in Claude Code's versions
// directory. The native installer names entries after versions; its doctor
// only follows the launcher's link there and does not read the name (probed
// on 2026-10-25 with Claude Code 2.1.310), so a plain name says what it is.
const launcherEntry = "smith"

// HomeLauncher implements agent.HomeLauncher (T-0028). Claude Code's native
// installer keeps ~/.local/bin/claude as a symbolic link into
// ~/.local/share/claude/versions/, and `claude doctor` and `/status` warn
// that the command is "missing or broken" when the link is not there, which
// it never is in a sandbox: Smith's claude is the image's /usr/local/bin
// binary. The launcher Smith links there behaves instead of mimicking: a
// bare `claude` in a sandbox shell puts the managed agent back through
// smith-agent, since a hand-started claude would come up without its
// credential and configuration (T2 #80, #81); `claude update` and `claude
// install` are refused, the image refresh moves the version; anything else
// runs the image's binary as asked.
func (a *Adapter) HomeLauncher(spec agent.Spec) agent.Launcher {
	if spec.Home == "" {
		return agent.Launcher{}
	}
	return agent.Launcher{
		Path:    path.Join(spec.Home, ".local", "share", "claude", "versions", launcherEntry),
		Content: launcherScript(a.Binary, path.Join(spec.Home, ".local", "bin", agent.ShellHelperName)),
		Link:    path.Join(spec.Home, ".local", "bin", "claude"),
	}
}

// launcherScript renders the launcher. It holds no secret: it names the
// helper and the binary, nothing else.
func launcherScript(binary, helper string) []byte {
	return []byte("#!/bin/sh\n" +
		"# Written by smithd. Claude Code's native installer keeps ~/.local/bin/claude\n" +
		"# as a link into this directory and its doctor expects one; in a sandbox\n" +
		"# claude is the image's " + binary + ", pinned by the image lock.\n" +
		"# A bare `claude` puts the managed agent back in this shell with the\n" +
		"# environment Smith staged for it; anything else runs the image's claude.\n" +
		"case \"${1:-}\" in\n" +
		"  \"\") exec \"" + helper + "\" ;;\n" +
		"  update|install)\n" +
		"    echo \"smith: Claude Code in a sandbox comes from the image; the image refresh moves it, not claude $1.\" >&2\n" +
		"    exit 1 ;;\n" +
		"esac\n" +
		"exec \"" + binary + "\" \"$@\"\n")
}

var _ agent.HomeLauncher = (*Adapter)(nil)
