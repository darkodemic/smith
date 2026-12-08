package sandbox

import (
	"context"
	"path"
	"strings"
	"time"

	"github.com/darkodemic/smith/internal/agent"
	"github.com/darkodemic/smith/internal/backend"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/sessioninit"
)

// writeEnvironmentRule seeds the short Smith environment note into the
// reserved rules namespace of an adapter with a configuration root. It is
// rewritten on every launch, so it never lags behind the daemon.
func writeEnvironmentRule(ctx context.Context, exec backend.Executor, ad agent.Adapter, user string, spec agent.Spec) error {
	consumer, ok := ad.(agent.ConfigConsumer)
	if !ok {
		return nil
	}
	rel, content := consumer.EnvironmentRule(spec)
	if rel == "" {
		return nil
	}
	return writeSandboxFile(ctx, exec, user, path.Join(consumer.ConfigRoot(spec), rel), []byte(content))
}

// writeFileScript writes stdin to the target given as $1, refusing a
// symlinked target and replacing atomically. It sets its own umask: exec
// processes of the rootless Docker daemon run with umask 0, which left
// directories 0777 and files 0666 (finding #91).
const writeFileScript = `set -e; umask 022; t="$1"; d=$(dirname "$t"); mkdir -p "$d"; if [ -L "$t" ] || [ -L "$d" ]; then echo "refusing symlinked config target" >&2; exit 3; fi; cat > "$t.smith-tmp"; mv -f "$t.smith-tmp" "$t"`

// writeSandboxFile writes content into the sandbox home as the sandbox
// user through writeFileScript. The helper receives the path as an argument
// and the content on stdin.
func writeSandboxFile(ctx context.Context, exec backend.Executor, user, target string, content []byte) error {
	if !path.IsAbs(target) || strings.Contains(target, "..") {
		return ops.New(ops.CategoryInternal, "config target path is not absolute and clean: "+target)
	}
	res, err := exec.Exec(ctx, backend.Command{Argv: []string{"/bin/sh", "-c", writeFileScript, "sh", target}, User: user, Stdin: strings.NewReader(string(content)), Timeout: 30 * time.Second})
	if err != nil {
		return ops.Wrap(ops.CategoryBackend, err, "cannot write "+target)
	}
	if res.ExitCode != 0 {
		return ops.Newf(ops.CategoryBackend, "writing %s failed (exit %d): %s", target, res.ExitCode, strings.TrimSpace(string(res.Stderr)))
	}
	return nil
}

// writeSandboxFileIfAbsent writes the file only when nothing is there yet.
// It is for seeds the agent then owns: once the CLI has rewritten the file,
// Smith must never put its version back.
func writeSandboxFileIfAbsent(ctx context.Context, exec backend.Executor, user, target string, content []byte) error {
	if !path.IsAbs(target) || strings.Contains(target, "..") {
		return ops.New(ops.CategoryInternal, "seed target path is not absolute and clean: "+target)
	}
	res, err := exec.Exec(ctx, backend.Command{Argv: []string{"/bin/sh", "-c", `[ -e "$1" ]`, "sh", target}, User: user, Timeout: 15 * time.Second})
	if err != nil {
		return ops.Wrap(ops.CategoryBackend, err, "cannot check "+target)
	}
	if res.ExitCode == 0 {
		return nil
	}
	return writeSandboxFile(ctx, exec, user, target, content)
}

// AgentHelperName is the command an operator gets inside a sandbox to put
// the primary agent back in the current shell.
const AgentHelperName = agent.ShellHelperName

// agentHelperScript re-runs the staged launch in the caller's shell. Running
// the agent binary by hand does not work: its credential and configuration
// directory live only in the launch Smith staged, never in the shell, so a
// hand-started agent comes up unconfigured and unauthenticated (T2 #81).
// The script holds no secret; it only names the wrapper that reads the stage.
func agentHelperScript() []byte {
	doc := sessioninit.DefaultLaunchStageDir + "/$id/" + sessioninit.LaunchFile
	return []byte("#!/bin/sh\n" +
		"# Written by smithd. Puts the primary agent back in this shell with\n" +
		"# the environment Smith staged for it.\n" +
		"id=\"${1:-primary}\"\n" +
		"doc=\"" + doc + "\"\n" +
		"if [ ! -e \"$doc\" ]; then\n" +
		"  echo \"smith: the $id agent is stopped, so nothing is staged to run.\" >&2\n" +
		"  echo \"smith: start it from the workstation with: smith agent resume <sandbox>\" >&2\n" +
		"  exit 1\n" +
		"fi\n" +
		"# Starting a second copy of a live agent fails deep inside the agent\n" +
		"# with a confusing message about its conversation being in use, so\n" +
		"# say it here instead (T2 finding #83).\n" +
		"# Only the leading words are matched: the initial prompt of a task\n" +
		"# (ADR-0015 Decision 3) is free text that would break a regex.\n" +
		"if command -v jq >/dev/null 2>&1 && command -v pgrep >/dev/null 2>&1; then\n" +
		"  argv=$(jq -r '.argv[:3] | join(\" \")' \"$doc\" 2>/dev/null)\n" +
		"  if [ -n \"$argv\" ] && pgrep -f -- \"^$argv( |\\$)\" >/dev/null 2>&1; then\n" +
		"    echo \"smith: the $id agent is already running; this would start a second copy.\" >&2\n" +
		"    echo \"smith: reach it from the workstation with: smith attach <sandbox>\" >&2\n" +
		"    exit 1\n" +
		"  fi\n" +
		"fi\n" +
		"exec " + SessionInitPath + " agent launch --id \"$id\"\n")
}

// writeAgentHelper puts the helper on the sandbox user's PATH. It is written
// from the host rather than baked into the image so that a change to it does
// not need an image rebuild, and it is rewritten on every launch so it never
// lags behind the daemon.
func writeAgentHelper(ctx context.Context, exec backend.Executor, user, home string) error {
	if home == "" {
		return nil
	}
	target := path.Join(home, ".local", "bin", AgentHelperName)
	if err := writeSandboxFile(ctx, exec, user, target, agentHelperScript()); err != nil {
		return err
	}
	return makeExecutable(ctx, exec, user, target)
}

// makeExecutable gives a file Smith wrote into the sandbox home mode 0755.
func makeExecutable(ctx context.Context, exec backend.Executor, user, target string) error {
	res, err := exec.Exec(ctx, backend.Command{Argv: []string{"/bin/chmod", "0755", target}, User: user, Timeout: 15 * time.Second})
	if err != nil {
		return ops.Wrap(ops.CategoryBackend, err, "cannot make "+target+" executable")
	}
	if res.ExitCode != 0 {
		return ops.Newf(ops.CategoryBackend, "chmod %s exited %d: %s", target, res.ExitCode, strings.TrimSpace(string(res.Stderr)))
	}
	return nil
}

// linkScript points the symbolic link $2 at $1, creating the link's
// directory and replacing whatever link or file was there: the link is
// Smith's, like the helper, and is rewritten on every launch.
const linkScript = `set -e; umask 022; t="$1"; l="$2"; mkdir -p "$(dirname "$l")"; ln -sfn "$t" "$l"`

// writeHomeLauncher writes an adapter's launcher into the sandbox home and
// links it (agent.HomeLauncher, T-0028). Like the agent helper it is a
// convenience written on every launch, never a credential.
func writeHomeLauncher(ctx context.Context, exec backend.Executor, user string, l agent.Launcher) error {
	if l.Path == "" {
		return nil
	}
	if err := writeSandboxFile(ctx, exec, user, l.Path, l.Content); err != nil {
		return err
	}
	if err := makeExecutable(ctx, exec, user, l.Path); err != nil {
		return err
	}
	if l.Link == "" {
		return nil
	}
	if !path.IsAbs(l.Link) || strings.Contains(l.Link, "..") {
		return ops.New(ops.CategoryInternal, "launcher link path is not absolute and clean: "+l.Link)
	}
	res, err := exec.Exec(ctx, backend.Command{Argv: []string{"/bin/sh", "-c", linkScript, "sh", l.Path, l.Link}, User: user, Timeout: 15 * time.Second})
	if err != nil {
		return ops.Wrap(ops.CategoryBackend, err, "cannot link "+l.Link)
	}
	if res.ExitCode != 0 {
		return ops.Newf(ops.CategoryBackend, "linking %s failed (exit %d): %s", l.Link, res.ExitCode, strings.TrimSpace(string(res.Stderr)))
	}
	return nil
}

// sandboxModesScript removes group and other write permission from the
// paths Smith creates in the sandbox home and closes the agent's
// configuration root to the sandbox user alone. It never recurses into user
// data and never follows a symlink.
const sandboxModesScript = `h="$1"; root="$2"; rc=0
for p in "$h/.smith" "$h/.gitconfig" "$h/.config/git" "$h/.local" "$h/.local/bin" "$h/.config/git"/*; do
  if [ -e "$p" ] && [ ! -L "$p" ]; then chmod go-w "$p" || rc=1; fi
done
if [ -n "$root" ] && [ -d "$root" ] && [ ! -L "$root" ]; then chmod 0700 "$root" || rc=1; fi
exit $rc`

// tightenSandboxModes applies sandboxModesScript as the sandbox user. Earlier
// launches wrote these paths under the rootless daemon's umask 0 (finding
// #91), so it runs on every agent start and repairs existing sandboxes too;
// on a fresh sandbox it only closes the configuration root.
func tightenSandboxModes(ctx context.Context, exec backend.Executor, user, home, configRoot string) error {
	if home == "" {
		return nil
	}
	res, err := exec.Exec(ctx, backend.Command{Argv: []string{"/bin/sh", "-c", sandboxModesScript, "sh", home, configRoot}, User: user, Timeout: 15 * time.Second})
	if err != nil {
		return ops.Wrap(ops.CategoryBackend, err, "cannot tighten file modes in the sandbox home")
	}
	if res.ExitCode != 0 {
		return ops.Newf(ops.CategoryBackend, "tightening file modes exited %d: %s", res.ExitCode, strings.TrimSpace(string(res.Stderr)))
	}
	return nil
}

// seedFirstRun gives an adapter that needs it a configuration directory the
// CLI treats as already set up. Nothing here is a credential; the seed only
// removes an interactive gate that would otherwise stop every fresh sandbox.
func (s *Service) seedFirstRun(ctx context.Context, exec backend.Executor, ad agent.Adapter, user string, spec agent.Spec) error {
	seeder, ok := ad.(agent.FirstRunSeeder)
	if !ok {
		return nil
	}
	for target, content := range seeder.FirstRunFiles(spec) {
		if err := writeSandboxFileIfAbsent(ctx, exec, user, target, content); err != nil {
			return err
		}
	}
	return nil
}
