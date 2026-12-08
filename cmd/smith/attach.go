package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	core "github.com/darkodemic/smith/internal/client"
	"github.com/darkodemic/smith/internal/client/machines"

	"github.com/spf13/cobra"

	"github.com/darkodemic/smith/internal/cliout/ui"
	"github.com/darkodemic/smith/internal/config"
	"github.com/darkodemic/smith/internal/control"
	"github.com/darkodemic/smith/internal/controlapi"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/remote"
	"github.com/darkodemic/smith/internal/sandbox"
	"github.com/darkodemic/smith/internal/setup"
)

// remoteHerdrPath is the pinned Herdr binary inside the sandbox image.
const remoteHerdrPath = "/usr/local/bin/herdr"

// remoteHerdrCorePath is the pinned herdr-core binary inside the sandbox
// image, and agentTerminal the name Smith gives the agent's terminal.
const (
	remoteHerdrCorePath = "/usr/local/bin/herdr-core"
	agentTerminal       = "primary"
)

// sshHerdrCoreArgv attaches to a herdr-core sandbox over the pinned alias
// (ADR-0038 D8): to the agent's terminal while the agent runs, and to
// herdr-core's own terminal picker otherwise, where a shell can be opened.
func sshHerdrCoreArgv(sshPath, configFile, alias string, agentRunning bool) []string {
	argv := []string{sshPath, "-F", configFile, "-tt", "--", alias, remoteHerdrCorePath}
	if agentRunning {
		argv = append(argv, "attach", agentTerminal)
	}
	return argv
}

// attachMode is the transport chosen by the preflight.
type attachMode string

const (
	attachNative attachMode = "native" // herdr --remote through the SSH alias
	attachSSH    attachMode = "ssh"    // ssh -tt alias herdr (server-side UI)
)

// attachOptions are the operator's choices and the local circumstances the
// preflight weighs.
type attachOptions struct {
	// ForceSSH and ForceNative are the --ssh and --native flags.
	ForceSSH, ForceNative bool
	// InsideHerdr is true when this command runs in a pane of a local Herdr
	// (HERDR_ENV=1), and NestedAllowed when that Herdr's configuration
	// permits a client inside a pane ([experimental] allow_nested = true).
	InsideHerdr, NestedAllowed bool
}

// chooseAttach decides how to attach without ever restarting anything:
// native Herdr remote needs a local client compatible with the server in
// the sandbox (the same version, or both at Herdr's stable remote endpoint,
// setup.HerdrRemoteFloor or newer); otherwise the full UI runs over plain
// SSH, or the command refuses when the operator asked for that.
//
// Inside a local Herdr pane the native client is itself a Herdr, and Herdr
// refuses to nest unless its configuration says otherwise. The SSH fallback
// is not nested from Herdr's point of view: the UI runs in the sandbox, and
// ssh does not forward HERDR_ENV, so it is the default there.
func chooseAttach(localVersion, remoteVersion, onMismatch string, o attachOptions) (attachMode, string, error) {
	switch {
	case o.ForceSSH:
		return attachSSH, "requested with --ssh", nil
	case o.ForceNative:
		// The operator knows their Herdr allows nesting, or wants Herdr's
		// own message; either way it is their call.
	case o.InsideHerdr && !o.NestedAllowed:
		return attachSSH, "this terminal is a local Herdr pane (HERDR_ENV=1) and Herdr refuses a nested client; set `allow_nested = true` under [experimental] in its config.toml or pass --native to insist", nil
	}
	switch {
	case localVersion == "":
		return attachSSH, "no local herdr client found", nil
	case remoteVersion == "":
		return attachSSH, "the sandbox has not reported its herdr version yet (start the agent once, or use the SSH UI)", nil
	case localVersion == remoteVersion, setup.HerdrRemoteCompatible(localVersion, remoteVersion):
		return attachNative, "", nil
	}
	reason := fmt.Sprintf("local herdr %s cannot attach natively to sandbox herdr %s: different versions need Herdr %s or newer on both sides",
		localVersion, remoteVersion, setup.HerdrRemoteFloor)
	if onMismatch == "fail" {
		return "", reason, ops.New(ops.CategoryPrecondition, "herdr version mismatch: "+reason).
			WithRemediation(herdrMismatchRemedy(remoteVersion))
	}
	return attachSSH, reason, nil
}

// herdrMismatchRemedy names the side that is too old for a native attach
// across versions; the sandbox is never restarted for a client.
func herdrMismatchRemedy(remoteVersion string) string {
	if setup.CompareVersion(remoteVersion, setup.HerdrRemoteFloor) == setup.VersionOlder {
		return "the sandbox runs an older image: `smith upgrade NAME` moves it to the current one; until then `smith attach NAME --ssh` opens the server-side UI"
	}
	return "update the local client (`herdr update`, or `smith install --herdr=yes`), or run `smith attach NAME --ssh` for the server-side UI; the sandbox is never restarted for a client"
}

// herdrRemoteArgv builds the native attach; Herdr resolves the alias through
// the user's ssh config, which is why the Include hint matters here.
func herdrRemoteArgv(herdrPath, alias string) []string {
	return []string{herdrPath, "--remote", alias}
}

// sshHerdrArgv runs the full Herdr UI in the remote terminal over the pinned
// alias; -tt forces a PTY even when stdin is not one.
func sshHerdrArgv(sshPath, configFile, alias string) []string {
	return []string{sshPath, "-F", configFile, "-tt", "--", alias, remoteHerdrPath}
}

// herdrNesting reports whether this command runs inside a local Herdr pane
// and whether that Herdr allows a nested client. The config is read the way
// Herdr resolves it: HERDR_CONFIG_PATH, then $XDG_CONFIG_HOME/herdr, then
// ~/.config/herdr. A config that cannot be read counts as the default,
// which is no nesting.
func herdrNesting() (inside, allowed bool) {
	if os.Getenv("HERDR_ENV") != "1" {
		return false, false
	}
	path := os.Getenv("HERDR_CONFIG_PATH")
	if path == "" {
		base := os.Getenv("XDG_CONFIG_HOME")
		if base == "" {
			if home, err := os.UserHomeDir(); err == nil {
				base = filepath.Join(home, ".config")
			}
		}
		path = filepath.Join(base, "herdr", "config.toml")
	}
	data, err := os.ReadFile(path) //nolint:gosec // G703: the path is built from validated components, not taken from the request as given
	if err != nil {
		return true, false
	}
	return true, herdrAllowsNested(string(data))
}

// herdrAllowsNested finds `allow_nested = true` in the [experimental] table
// of a Herdr config.toml. It reads only that one key, so it does not need a
// TOML parser and tolerates anything else in the file.
func herdrAllowsNested(config string) bool {
	section := ""
	for _, raw := range strings.Split(config, "\n") {
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			section = strings.TrimSpace(line[1 : len(line)-1])
			continue
		}
		if section != "experimental" {
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if !ok || strings.TrimSpace(key) != "allow_nested" {
			continue
		}
		value = strings.TrimSpace(value)
		if i := strings.Index(value, "#"); i >= 0 {
			value = strings.TrimSpace(value[:i])
		}
		return value == "true"
	}
	return false
}

func localHerdrVersion() (path, version string) { return machines.LocalHerdrVersion() }

// attachFlags are the choices of `smith attach`, shared with `smith up`.
type attachFlags struct {
	export      exportFlags
	forceSSH    bool
	forceNative bool
	onMismatch  string
	// noResume keeps a stopped or paused sandbox as it is instead of
	// bringing it back before attaching.
	noResume bool
}

func (o *attachFlags) bind(cmd *cobra.Command, withResume bool) {
	o.export.bind(cmd, true)
	cmd.Flags().BoolVar(&o.forceSSH, "ssh", false, "always run the Herdr UI over SSH instead of the native remote client")
	cmd.Flags().BoolVar(&o.forceNative, "native", false, "insist on the native herdr client even inside a local Herdr pane (needs allow_nested = true in Herdr's config); for a herdr-core sandbox: attach with the local hc instead of over SSH")
	cmd.Flags().StringVar(&o.onMismatch, "on-mismatch", "ssh-fallback", "what to do when the local herdr client cannot attach natively to the sandbox's version: ssh-fallback or fail")
	if withResume {
		cmd.Flags().BoolVar(&o.noResume, "no-resume", false, "do not resume a stopped sandbox or unpause a paused one before attaching; fail instead")
	}
}

// validate checks the flag combination and the device key before anything
// connects.
func (o attachFlags) validate() error {
	if err := o.validateFlags(); err != nil {
		return err
	}
	return checkIdentity(o.export.identity)
}

// validateFlags checks the flag combination without requiring the device
// key; up checks the key only when it is going to attach.
func (o attachFlags) validateFlags() error {
	if o.onMismatch != "ssh-fallback" && o.onMismatch != "fail" {
		return ops.New(ops.CategoryInvalidInput, "--on-mismatch must be ssh-fallback or fail")
	}
	if o.forceSSH && o.forceNative {
		return ops.New(ops.CategoryInvalidInput, "--ssh and --native exclude each other")
	}
	return nil
}

func (a *app) attachCommand() *cobra.Command {
	var o attachFlags
	cmd := &cobra.Command{
		Use:   "attach" + sandboxRefUse,
		Short: "Attach to the sandbox's terminal (Herdr TUI: native client or SSH fallback; herdr-core: over SSH, or the local hc with --native)",
		Long: "Refreshes the managed SSH config, compares the local herdr client with the sandbox's server version and attaches natively when they are compatible (the same version, or Herdr " + setup.HerdrRemoteFloor + " or newer on both sides).\n" +
			"Otherwise it falls back to the full Herdr UI over SSH (or fails with --on-mismatch fail). Active agents are never restarted for a client.\n" +
			"A sandbox created with --terminal herdr-core is attached over SSH to the agent's terminal (`herdr-core attach primary`; ctrl+\\ detaches), or to herdr-core's terminal picker when the agent is not running; --ssh and --on-mismatch change nothing for it. " +
			"With --native the local hc attaches instead (`hc attach NAME/primary`), which needs the sandbox as a machine of the local hc: the machine sync adds it (`smith herdr sync`).\n" +
			"A stopped sandbox is resumed first (same conversation) and a paused one unpaused, unless --no-resume. In a project context the sandbox may be named by its number, or left out when the project has one.",
		Args: optionalArg,
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := o.validate(); err != nil {
				return err
			}
			name, err := a.sandboxRef(cmd.Context(), args)
			if err != nil {
				return err
			}
			return a.attachSandbox(cmd.Context(), name, o)
		},
	}
	o.bind(cmd, true)
	return cmd
}

// attachSandbox brings a stopped or paused sandbox back (unless noResume)
// and hands the terminal over to its Herdr UI.
func (a *app) attachSandbox(ctx context.Context, name string, o attachFlags) error {
	cl, err := a.connect(ctx)
	if err != nil {
		return err
	}
	a.checkSyncSetups(ctx, cl)
	defer cl.close()
	var info sandbox.SandboxInfo
	err = core.InspectSandboxInto(ctx, cl.Session, name, false, &info)
	if err == nil && !o.noResume {
		err = a.bringBack(ctx, cl, name, &info)
	}
	if err != nil {
		return err
	}
	// The image label is the source of truth for the sandbox's Herdr; the
	// terminal binding only exists once an agent ran, and after an upgrade
	// it still names the previous image's version (herdrVersionOf).
	remoteVersion := herdrVersionOf(&info)
	res, _, err := a.sandboxTargetWith(ctx, cl, name, o.export)
	if err != nil {
		return err
	}
	a.syncHerdr(ctx, cl, &o.export)
	cl.close()
	alias := remote.SandboxAlias(o.export.aliasPrefix, name)
	if info.TerminalProvider == config.TerminalHerdrCore {
		return a.attachHerdrCore(ctx, name, alias, res.ConfigFile, &info, o)
	}
	herdrPath, localVersion := localHerdrVersion()
	inside, allowed := herdrNesting()
	mode, reason, err := chooseAttach(localVersion, remoteVersion, o.onMismatch,
		attachOptions{ForceSSH: o.forceSSH, ForceNative: o.forceNative, InsideHerdr: inside, NestedAllowed: allowed})
	if err != nil {
		return err
	}
	if mode == attachNative {
		if !includesManagedConfig(res.ConfigFile) {
			a.out().Note("herdr resolves " + alias + " through ~/.ssh/config; add this line to it once: Include " + res.ConfigFile)
		}
		via := "herdr " + localVersion
		if remoteVersion != localVersion {
			via += " (sandbox " + remoteVersion + ")"
		}
		a.out().Step(ui.Pointer, "attaching to "+name+" natively with "+via)
		return a.execve(herdrRemoteArgv(herdrPath, alias))
	}
	sshPath, err := lookSSH()
	if err != nil {
		return err
	}
	a.out().Step(ui.Pointer, "attaching to "+name+" through SSH ("+strings.TrimSpace(reason)+")")
	return a.execve(sshHerdrArgv(sshPath, res.ConfigFile, alias))
}

// herdrCoreAttachArgv attaches the local hc to the agent's terminal of a
// sandbox that is one of its machines; herdr-core addresses a terminal on
// another machine as MACHINE/TERMINAL.
func herdrCoreAttachArgv(hcPath, machine string) []string {
	return []string{hcPath, "attach", machine + "/" + agentTerminal}
}

// attachHerdrCore hands the terminal over to herdr-core. By default that
// is the sandbox's own herdr-core over SSH, which needs nothing on this
// device. With --native it is the operator's hc, through the machine the
// sync added for the sandbox (ADR-0038 D8).
func (a *app) attachHerdrCore(ctx context.Context, name, alias, configFile string, info *sandbox.SandboxInfo, o attachFlags) error {
	running := info.Agent != nil && info.Agent.ObservedAgentState == string(sandbox.AgentRunning)
	if o.forceNative {
		return a.attachHerdrCoreNative(ctx, name, alias, running)
	}
	sshPath, err := lookSSH()
	if err != nil {
		return err
	}
	if running {
		a.out().Step(ui.Pointer, "attaching to the agent's terminal of "+name+" through SSH (herdr-core; ctrl+\\ detaches)")
	} else {
		a.out().Note("the agent of " + name + " is not running, so herdr-core's terminal picker opens instead of its terminal; `smith agent resume " + name + "` starts the agent")
		a.out().Step(ui.Pointer, "attaching to "+name+" through SSH (herdr-core)")
	}
	return a.execve(sshHerdrCoreArgv(sshPath, configFile, alias, running))
}

// attachHerdrCoreNative attaches with the local hc. It adds nothing by
// itself: the sandbox must already be a machine there, by the sync or by
// the operator's own `hc machine add`.
func (a *app) attachHerdrCoreNative(ctx context.Context, name, alias string, running bool) error {
	withoutNative := "leave --native out to attach over SSH, which needs nothing on this device"
	cli, version, ok := herdrCoreCLI()
	if !ok {
		return ops.New(ops.CategoryPrecondition, "hc (herdr-core) is not installed on this device").WithRemediation(withoutNative)
	}
	if !running {
		return ops.New(ops.CategoryPrecondition, "the agent of "+name+" is not running, so it has no terminal to attach to").
			WithRemediation("`smith agent resume " + name + "` starts the agent; or " + withoutNative + " and opens herdr-core's terminal picker in the sandbox")
	}
	machines, err := cli.List(ctx)
	if err != nil {
		return ops.Wrap(ops.CategoryPrecondition, err, "hc "+version+" cannot list its machines: "+err.Error()).WithRemediation(withoutNative)
	}
	for _, m := range machines {
		if m.Via || m.Target != alias {
			continue
		}
		a.out().Step(ui.Pointer, "attaching to the agent's terminal of "+name+" natively with hc "+version+" (ctrl+\\ detaches)")
		return a.execve(herdrCoreAttachArgv(cli.Path, m.Name))
	}
	return ops.New(ops.CategoryPrecondition, name+" is not a machine of the local hc").
		WithRemediation("`smith herdr sync` adds it and says why when it cannot (`smith herdr on` when the sync is off); or " + withoutNative)
}

// bringBack resumes a stopped sandbox (the same conversation continues) or
// unpauses a paused one, and replaces info with the state it returns, so
// the attach decision sees the terminal version of the running sandbox.
func (a *app) bringBack(ctx context.Context, cl *client, name string, info *sandbox.SandboxInfo) error {
	var method, running, done string
	var params any
	switch sandbox.RuntimeState(info.Sandbox.ObservedRuntimeState) {
	case sandbox.RuntimeStopped:
		method, params = controlapi.MethodSandboxResume, controlapi.StartParams{Name: name}
		running, done = "resuming "+name+" (it was stopped; --no-resume leaves it so)", "resumed "+name+", same conversation"
	case sandbox.RuntimePaused:
		method, params = controlapi.MethodSandboxUnpause, controlapi.NameParams{Name: name}
		running, done = "unpausing "+name+" (it was paused; --no-resume leaves it so)", "unpaused "+name
	default:
		return nil
	}
	var next sandbox.SandboxInfo
	if err := a.step(running, done, func(p func(control.Progress)) error {
		return cl.call(ctx, method, params, &next, p, lifecycleTimeout)
	}); err != nil {
		return err
	}
	*info = next
	return nil
}
