package sandbox

import (
	"context"
	"encoding/json"
	"path"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/darkodemic/smith/internal/agent"
	"github.com/darkodemic/smith/internal/agentsetup"
	"github.com/darkodemic/smith/internal/auth/secrets"
	"github.com/darkodemic/smith/internal/backend"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/project"
	"github.com/darkodemic/smith/internal/store"
)

// Sources of a sandbox's setup, in the order the resolver tries them
// (ADR-0025 D8).
const (
	SetupFromFlag    = "flag"
	SetupFromProject = "project"
	SetupFromRepo    = "repo"
	SetupFromDefault = "default"
	SetupFromBind    = "bind"
)

// SetupInfo is the setup part of a sandbox view.
type SetupInfo struct {
	Setup    string `json:"setup"`
	Source   string `json:"source"`
	Pinned   string `json:"pinned_revision,omitempty"`
	Applied  string `json:"applied_revision,omitempty"`
	Current  string `json:"current_revision,omitempty"`
	MountDir string `json:"mount,omitempty"`
	// HomeConflicts are home entries the last start left alone because the
	// sandbox has its own file there.
	HomeConflicts []string `json:"home_conflicts,omitempty"`
}

// bindSetup resolves the setup of a new sandbox and records the binding.
// Nothing named and no default means no setup.
func (s *Service) bindSetup(ctx context.Context, sess *store.Sandbox, req CreateRequest) error {
	if s.setups == nil {
		if req.Setup != "" && req.setupSource == SetupFromFlag {
			return ops.New(ops.CategoryPrecondition, "agent setups are not available in this daemon")
		}
		return nil
	}
	ref, source := req.Setup, req.setupSource
	if req.NoSetup {
		return nil
	}
	if ref == "" && sess.ProjectID != "" {
		if p, err := s.store.GetProject(ctx, sess.ProjectID); err == nil && p.ApprovedConfig != "" {
			if rc, perr := project.ParseRepoConfig([]byte(p.ApprovedConfig)); perr == nil && rc.Setup != "" {
				ref, source = rc.Setup, SetupFromRepo
			}
		}
	}
	if ref == "" {
		def, err := s.setups.Default(ctx)
		if err != nil {
			return err
		}
		ref, source = def, SetupFromDefault
	}
	if ref == "" {
		return nil
	}
	if source == "" {
		source = SetupFromFlag
	}
	r, err := s.setups.ResolveRef(ctx, ref)
	if err != nil {
		if source == SetupFromRepo || source == SetupFromDefault {
			// A suggestion that no longer resolves must not stop the create:
			// the sandbox starts without a setup and says why.
			s.log.Warn("setup not bound", "sandbox", sess.Name, "source", source, "setup", ref, "error", err)
			return nil
		}
		return err
	}
	return s.store.PutSandboxSetup(ctx, &store.SandboxSetup{SandboxID: sess.ID, Setup: r.Setup, PinnedRevision: r.Revision, Source: source, UpdatedAt: s.now()})
}

// setupMount is the read-only mount of a sandbox's setup, or nil.
func (s *Service) setupMount(ctx context.Context, sess *store.Sandbox) (*backend.MountSpec, error) {
	if s.setups == nil {
		return nil, nil
	}
	b, err := s.store.GetSandboxSetup(ctx, sess.ID)
	if err != nil {
		if ops.CategoryOf(err) == ops.CategoryNotFound {
			return nil, nil
		}
		return nil, err
	}
	dir, rev, err := s.setups.MountSource(ctx, b)
	if err != nil {
		return nil, err
	}
	if b.AppliedRevision != rev {
		b.AppliedRevision, b.UpdatedAt = rev, s.now()
		if err := s.store.PutSandboxSetup(ctx, b); err != nil {
			return nil, err
		}
	}
	return &backend.MountSpec{HostPath: dir, ContainerPath: agentsetup.MountPath}, nil
}

// setupHomeScript links the home entries of a setup into the sandbox home
// and unlinks the ones the previous run linked and the setup no longer has.
// Arguments: home, mount root, then the entries. It never replaces a file or
// directory of the sandbox's own; such an entry is printed as
// "conflict ENTRY". The list of what it linked lives in ~/.smith, next to
// Smith's other sandbox-local state. Like every script Smith runs through
// the rootless daemon's exec, it sets its own umask (finding #91).
const setupHomeScript = `set -u
umask 022
home=$1; root=$2; shift 2
state="$home/.smith/setup-links"
mkdir -p "$home/.smith"
want=$(printf '%s\n' "$@")
if [ -f "$state" ]; then
  while IFS= read -r e; do
    [ -n "$e" ] || continue
    case "
$want
" in *"
$e
"*) continue ;; esac
    t="$home/$e"
    if [ -L "$t" ]; then
      case "$(readlink "$t")" in "$root"/*) rm -f "$t" ;; esac
    fi
  done < "$state"
fi
: > "$state.tmp"
for e in "$@"; do
  t="$home/$e"
  dest="$root/home/$e"
  if ! mkdir -p "$(dirname "$t")" 2>/dev/null; then
    echo "conflict $e"
    continue
  fi
  if [ -L "$t" ]; then
    [ "$(readlink "$t")" = "$dest" ] || ln -sfn "$dest" "$t"
  elif [ -e "$t" ]; then
    echo "conflict $e"
    continue
  else
    ln -s "$dest" "$t"
  fi
  printf '%s\n' "$e" >> "$state.tmp"
done
mv -f "$state.tmp" "$state"
`

// applySetupHome links the setup's home entries for the sandbox user and
// records the entries it had to leave alone. A sandbox without a setup gets
// its earlier links removed.
func (s *Service) applySetupHome(ctx context.Context, exec backend.Executor, sess *store.Sandbox, policy Policy) error {
	if s.setups == nil {
		return nil
	}
	var entries []string
	b, err := s.store.GetSandboxSetup(ctx, sess.ID)
	switch {
	case err == nil:
		rev, err := s.setups.RevisionOf(ctx, b)
		if err != nil {
			return err
		}
		entries = rev.Home
	case ops.CategoryOf(err) != ops.CategoryNotFound:
		return err
	}
	argv := append([]string{"/bin/sh", "-c", setupHomeScript, "smith-setup-home", policy.Home, agentsetup.MountPath}, entries...)
	res, err := exec.Exec(ctx, backend.Command{Argv: argv, User: policy.User, Timeout: 30 * time.Second})
	if err != nil {
		return ops.Wrap(ops.CategoryBackend, err, "setup home links")
	}
	if res.ExitCode != 0 {
		return ops.Newf(ops.CategoryBackend, "setup home links failed: %s", strings.TrimSpace(string(res.Stderr)))
	}
	if b == nil {
		return nil
	}
	var conflicts []string
	for _, line := range strings.Split(string(res.Stdout), "\n") {
		if e, ok := strings.CutPrefix(line, "conflict "); ok {
			conflicts = append(conflicts, e)
		}
	}
	b.HomeConflicts, b.UpdatedAt = conflicts, s.now()
	return s.store.PutSandboxSetup(ctx, b)
}

// BindSetup changes the setup of an existing sandbox; it applies from the
// next start, because the mount is part of the runtime.
func (s *Service) BindSetup(ctx context.Context, name, ref string) (*SetupInfo, error) {
	if s.setups == nil {
		return nil, ops.New(ops.CategoryPrecondition, "agent setups are not available in this daemon")
	}
	sess, err := s.sandboxByName(ctx, name)
	if err != nil {
		return nil, err
	}
	if ref == "" {
		if err := s.store.DeleteSandboxSetup(ctx, sess.ID); err != nil {
			return nil, err
		}
		return nil, nil
	}
	r, err := s.setups.ResolveRef(ctx, ref)
	if err != nil {
		return nil, err
	}
	b := &store.SandboxSetup{SandboxID: sess.ID, Setup: r.Setup, PinnedRevision: r.Revision, Source: SetupFromBind, UpdatedAt: s.now()}
	if prev, err := s.store.GetSandboxSetup(ctx, sess.ID); err == nil {
		b.AppliedRevision, b.HomeConflicts = prev.AppliedRevision, prev.HomeConflicts
	}
	if err := s.store.PutSandboxSetup(ctx, b); err != nil {
		return nil, err
	}
	return s.setupInfo(ctx, sess)
}

// setupInfo builds the setup view of a sandbox, or nil without a setup.
func (s *Service) setupInfo(ctx context.Context, sess *store.Sandbox) (*SetupInfo, error) {
	if s.setups == nil {
		return nil, nil
	}
	b, err := s.store.GetSandboxSetup(ctx, sess.ID)
	if err != nil {
		if ops.CategoryOf(err) == ops.CategoryNotFound {
			return nil, nil
		}
		return nil, err
	}
	info := &SetupInfo{Setup: b.Setup, Source: b.Source, Pinned: b.PinnedRevision, Applied: b.AppliedRevision, HomeConflicts: b.HomeConflicts}
	if a, err := s.store.GetAgentSetup(ctx, b.Setup); err == nil {
		info.Current = a.CurrentRevision
	}
	return info, nil
}

// preflightSetup checks the setup a create names before anything is
// recorded, so that a setup that does not resolve leaves no half-created
// sandbox behind. Suggestions (repository, default) are checked later and
// never stop a create.
func (s *Service) preflightSetup(ctx context.Context, req CreateRequest) error {
	if req.Setup != "" && req.NoSetup {
		return ops.New(ops.CategoryInvalidInput, "--setup and --no-setup exclude each other")
	}
	if req.Setup == "" || req.NoSetup {
		return nil
	}
	if s.setups == nil {
		return ops.New(ops.CategoryPrecondition, "agent setups are not available in this daemon")
	}
	if _, err := s.setups.ResolveRef(ctx, req.Setup); err != nil {
		if req.setupSource == SetupFromProject {
			return ops.Coerce(err).WithRemediation("the project's default setup does not resolve; publish it, or change the default with `smith project set PROJECT --setup NAME` or `--unset setup`")
		}
		return err
	}
	return nil
}

// Markers of the block Smith keeps in the agent's user instructions file.
// Everything outside the block is the sandbox's own: Claude Code's memory
// shortcut writes to the same file.
const (
	setupBlockBegin = "<!-- smith:setup begin: written by Smith from the agent setup; edits inside this block are replaced -->"
	setupBlockEnd   = "<!-- smith:setup end -->"
)

// setupKeysFile records, inside the sandbox, which settings keys the setup
// owns, so that a key a newer revision drops is removed again.
const setupKeysFile = ".smith/setup-settings-keys"

// prepareSetupLaunch hands the agent setup to a launch (ADR-0025 D5, D11):
// the mount's contents for the adapter, the secret values the MCP
// configuration needs, the MCP servers for adapters that translate them, and
// for adapters that consume setups the instructions and the settings keys
// the setup owns. A sandbox without a setup gets earlier setup traces
// removed.
func (s *Service) prepareSetupLaunch(ctx context.Context, exec backend.Executor, sess *store.Sandbox, ad agent.Adapter, policy Policy, spec *agent.Spec) error {
	if s.setups == nil {
		return nil
	}
	var rev *agentsetup.Revision
	b, err := s.store.GetSandboxSetup(ctx, sess.ID)
	switch {
	case err == nil:
		if rev, err = s.setups.RevisionOf(ctx, b); err != nil {
			return err
		}
	case ops.CategoryOf(err) != ops.CategoryNotFound:
		return err
	}
	if rev != nil {
		launch := &agent.SetupLaunch{Root: agentsetup.MountPath, Setup: rev.Setup, MCP: rev.MCP}
		launch.Revision, _ = rev.ID()
		if c := rev.Claude; c != nil {
			launch.ClaudeDir = len(c.Skills) > 0 || len(c.Agents) > 0
			launch.Instructions, launch.Plugins, launch.PermissionMode = c.Instructions, c.Plugins, c.PermissionMode
		}
		if rev.MCP {
			servers, err := s.setups.MCPServers(rev)
			if err != nil {
				return err
			}
			launch.MCPServers = servers
		}
		vals, missing := s.setups.ResolveSecrets(ctx, rev)
		if len(missing) > 0 {
			s.log.Warn("setup secrets without a value", "sandbox", sess.Name, "setup", rev.Setup, "missing", strings.Join(missing, ","))
		}
		if len(rev.OAuthMCP) > 0 {
			// The gateway is reached through the sandbox's egress proxy
			// (ADR-0025 D10); without one the token would open nothing.
			if s.egress == nil || policy.Network != backend.NetworkRestrictedEgress {
				s.log.Warn("the setup's OAuth MCP servers need the egress proxy, which this sandbox does not have", "sandbox", sess.Name, "setup", rev.Setup)
			} else if tok, err := s.setups.GatewayToken(ctx, sess.ID); err != nil {
				s.log.Warn("no MCP gateway token", "sandbox", sess.Name, "error", err.Error())
			} else {
				vals[agentsetup.GatewayTokenVar] = secrets.New([]byte(tok))
			}
		}
		launch.Secrets = vals
		spec.Setup = launch
	}
	consumer, ok := ad.(agent.SetupConsumer)
	if !ok {
		return nil
	}
	conflict, err := applySetupConfig(ctx, exec, policy.User, policy.Home, consumer, *spec, rev)
	if err != nil {
		return err
	}
	if b != nil && conflict != "" && !slices.Contains(b.HomeConflicts, conflict) {
		b.HomeConflicts, b.UpdatedAt = append(b.HomeConflicts, conflict), s.now()
		return s.store.PutSandboxSetup(ctx, b)
	}
	return nil
}

// applySetupConfig writes what an agent reads of its setup from its own
// configuration: the instructions (an import block for Claude Code, a link
// for Codex) and the settings keys of the revision. It returns the
// home-relative path of an instructions file it had to leave alone.
func applySetupConfig(ctx context.Context, exec backend.Executor, user, home string, consumer agent.SetupConsumer, spec agent.Spec, rev *agentsetup.Revision) (string, error) {
	var instructions bool
	var source string
	var settings map[string]json.RawMessage
	switch consumer.SetupHarness() {
	case "claude":
		source = agentsetup.ClaudeInstructions
		if rev != nil && rev.Claude != nil {
			instructions, settings = rev.Claude.Instructions, rev.Claude.Settings
		}
	case "codex":
		source = agentsetup.CodexInstructions
		instructions = rev != nil && rev.Codex != nil && rev.Codex.Instructions
	}
	conflict := ""
	if target, block := consumer.SetupInstructions(spec); target != "" {
		mounted := path.Join(agentsetup.MountPath, source)
		if block {
			if err := updateInstructionsBlock(ctx, exec, user, target, mounted, instructions); err != nil {
				return "", err
			}
		} else {
			own, err := updateInstructionsLink(ctx, exec, user, target, mounted, instructions)
			if err != nil {
				return "", err
			}
			if own {
				conflict = strings.TrimPrefix(target, strings.TrimSuffix(home, "/")+"/")
			}
		}
	}
	if file := consumer.SetupSettingsFile(spec); file != "" {
		if err := updateSetupSettings(ctx, exec, user, file, path.Join(home, setupKeysFile), settings); err != nil {
			return "", err
		}
	}
	return conflict, nil
}

// instructionsLinkScript links (want=1) or unlinks (want=0) an agent's
// instructions file to the setup's file in the mount. A file of the
// sandbox's own is never replaced; it prints "own". It sets its own umask
// (finding #91).
const instructionsLinkScript = `set -u
umask 022
t=$1; dest=$2; want=$3
if [ "$want" = 1 ]; then
  mkdir -p "$(dirname "$t")"
  if [ -L "$t" ]; then
    [ "$(readlink "$t")" = "$dest" ] || ln -sfn "$dest" "$t"
  elif [ -e "$t" ]; then
    echo own
  else
    ln -s "$dest" "$t"
  fi
elif [ -L "$t" ] && [ "$(readlink "$t")" = "$dest" ]; then
  rm -f "$t"
fi
`

// updateInstructionsLink links an agent's instructions file to the mount, or
// removes Smith's link; it reports a file the sandbox has itself.
func updateInstructionsLink(ctx context.Context, exec backend.Executor, user, target, mounted string, instructions bool) (bool, error) {
	want := "0"
	if instructions {
		want = "1"
	}
	res, err := exec.Exec(ctx, backend.Command{Argv: []string{"/bin/sh", "-c", instructionsLinkScript, "smith-setup-link", target, mounted, want}, User: user, Timeout: 15 * time.Second})
	if err != nil {
		return false, ops.Wrap(ops.CategoryBackend, err, "cannot link "+target)
	}
	if res.ExitCode != 0 {
		return false, ops.Newf(ops.CategoryBackend, "linking %s failed: %s", target, strings.TrimSpace(string(res.Stderr)))
	}
	return strings.TrimSpace(string(res.Stdout)) == "own", nil
}

// readSandboxFile reads a file as the sandbox user; a missing file is not
// an error.
func readSandboxFile(ctx context.Context, exec backend.Executor, user, target string) ([]byte, bool, error) {
	res, err := exec.Exec(ctx, backend.Command{Argv: []string{"/bin/sh", "-c", `[ -f "$1" ] || exit 3; cat "$1"`, "sh", target}, User: user, Timeout: 15 * time.Second})
	if err != nil {
		return nil, false, ops.Wrap(ops.CategoryBackend, err, "cannot read "+target)
	}
	switch res.ExitCode {
	case 0:
		return res.Stdout, true, nil
	case 3:
		return nil, false, nil
	}
	return nil, false, ops.Newf(ops.CategoryBackend, "reading %s failed: %s", target, strings.TrimSpace(string(res.Stderr)))
}

// updateInstructionsBlock puts the import of the setup's instructions at the
// top of the user instructions file, or takes it out, and leaves the rest
// of the file as it is.
func updateInstructionsBlock(ctx context.Context, exec backend.Executor, user, target, mounted string, instructions bool) error {
	old, exists, err := readSandboxFile(ctx, exec, user, target)
	if err != nil {
		return err
	}
	rest := stripSetupBlock(string(old))
	next := rest
	if instructions {
		next = setupBlockBegin + "\n@" + mounted + "\n" + setupBlockEnd + "\n"
		if rest != "" {
			next += "\n" + rest
		}
	}
	if next == string(old) || (!exists && next == "") {
		return nil
	}
	return writeSandboxFile(ctx, exec, user, target, []byte(next))
}

// stripSetupBlock removes Smith's block and the blank line after it.
func stripSetupBlock(s string) string {
	begin := strings.Index(s, setupBlockBegin)
	if begin < 0 {
		return s
	}
	end := strings.Index(s[begin:], setupBlockEnd)
	if end < 0 {
		return s
	}
	end += begin + len(setupBlockEnd)
	after := strings.TrimPrefix(s[end:], "\n")
	after = strings.TrimPrefix(after, "\n")
	return s[:begin] + after
}

// updateSetupSettings sets the setup's keys in the user settings file,
// removes the keys an earlier revision set and this one does not, and
// leaves every other key alone. A file that is not a JSON object is an
// error, never a reset.
func updateSetupSettings(ctx context.Context, exec backend.Executor, user, target, keysFile string, settings map[string]json.RawMessage) error {
	var prev []string
	if data, ok, err := readSandboxFile(ctx, exec, user, keysFile); err != nil {
		return err
	} else if ok {
		_ = json.Unmarshal(data, &prev)
	}
	data, exists, err := readSandboxFile(ctx, exec, user, target)
	if err != nil {
		return err
	}
	doc := map[string]json.RawMessage{}
	if exists && len(strings.TrimSpace(string(data))) > 0 {
		if err := json.Unmarshal(data, &doc); err != nil {
			return ops.Newf(ops.CategoryPrecondition, "%s is not a JSON object; fix it so the setup's settings can be applied", target)
		}
	}
	changed := false
	for _, k := range prev {
		if _, keep := settings[k]; !keep {
			if _, ok := doc[k]; ok {
				delete(doc, k)
				changed = true
			}
		}
	}
	keys := make([]string, 0, len(settings))
	for k, v := range settings {
		if string(doc[k]) != string(v) {
			doc[k] = v
			changed = true
		}
		keys = append(keys, k)
	}
	sort.Strings(keys)
	if changed {
		out, err := json.MarshalIndent(doc, "", "  ")
		if err != nil {
			return ops.Wrap(ops.CategoryInternal, err, "settings are not serializable")
		}
		if err := writeSandboxFile(ctx, exec, user, target, append(out, '\n')); err != nil {
			return err
		}
	}
	sort.Strings(prev)
	if strings.Join(prev, ",") == strings.Join(keys, ",") {
		return nil
	}
	list, _ := json.Marshal(keys)
	return writeSandboxFile(ctx, exec, user, keysFile, append(list, '\n'))
}

// refreshSetup brings running sandboxes that follow a setup to its new
// revision without a restart: home links and, for agents with a
// configuration root, the instructions block and settings keys. Skills,
// agents and settings are watched by Claude Code; the rest waits for the
// next start. Failures are logged; the next start applies everything.
func (s *Service) refreshSetup(ctx context.Context, setup string, rev *agentsetup.Revision) []string {
	bindings, err := s.store.SandboxSetupsOf(ctx, setup)
	if err != nil {
		s.log.Warn("setup refresh", "setup", setup, "error", err)
		return nil
	}
	id, _ := rev.ID()
	var names []string
	for _, b := range bindings {
		if b.PinnedRevision != "" {
			continue
		}
		sess, err := s.store.GetSandbox(ctx, b.SandboxID)
		if err != nil || RuntimeState(sess.ObservedRuntimeState) != RuntimeRunning {
			continue
		}
		if err := s.refreshSandboxSetup(ctx, sess, rev); err != nil {
			s.log.Warn("setup refresh", "sandbox", sess.Name, "setup", setup, "error", err)
			continue
		}
		b.AppliedRevision, b.UpdatedAt = id, s.now()
		if cur, err := s.store.GetSandboxSetup(ctx, sess.ID); err == nil {
			b.HomeConflicts = cur.HomeConflicts
		}
		_ = s.store.PutSandboxSetup(ctx, b)
		names = append(names, sess.Name)
	}
	return names
}

func (s *Service) refreshSandboxSetup(ctx context.Context, sess *store.Sandbox, rev *agentsetup.Revision) error {
	run, err := s.latestRun(ctx, sess.ID)
	if err != nil {
		return err
	}
	if run.RuntimeID == "" {
		return ops.New(ops.CategoryPrecondition, "no runtime")
	}
	policy, err := s.loadPolicy(sess)
	if err != nil {
		return err
	}
	exec := s.backend.Executor(backend.RuntimeRef{ID: run.RuntimeID, SandboxID: sess.ID, RunID: run.ID, Backend: sess.Backend})
	if err := s.applySetupHome(ctx, exec, sess, policy); err != nil {
		return err
	}
	binding, err := s.store.GetAgentBinding(ctx, sess.ID)
	if err != nil {
		return err
	}
	ad, err := s.adapter(binding.Adapter)
	if err != nil {
		return err
	}
	consumer, ok := ad.(agent.SetupConsumer)
	if !ok {
		return nil
	}
	_, err = applySetupConfig(ctx, exec, policy.User, policy.Home, consumer, agent.Spec{SandboxID: sess.ID, Workspace: policy.Workspace, Home: policy.Home}, rev)
	return err
}
