package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	core "github.com/darkodemic/smith/internal/client"

	"github.com/darkodemic/smith/internal/backend"
	"github.com/darkodemic/smith/internal/cliout/ui"
	"github.com/darkodemic/smith/internal/sandbox"

	"github.com/spf13/cobra"

	"github.com/darkodemic/smith/internal/client/machines"
	"github.com/darkodemic/smith/internal/cliout"
	"github.com/darkodemic/smith/internal/controlapi"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/remote"
)

// exportFlags are the client-side choices for the managed SSH files. The
// server never dictates local paths (handover 16.3).
type exportFlags struct {
	configFile    string
	knownHosts    string
	identity      string
	identityAgent string
	gatewayHost   string
	gatewayPort   int
	gatewayUser   string
	aliasPrefix   string
}

func (f *exportFlags) bind(cmd *cobra.Command, gateway bool) {
	cmd.Flags().StringVar(&f.configFile, "config-file", remote.DefaultConfigFile, "managed ssh_config file to write")
	cmd.Flags().StringVar(&f.knownHosts, "known-hosts", remote.DefaultKnownHostsFile, "managed known_hosts file to merge into")
	cmd.Flags().StringVar(&f.identity, "identity", remote.DefaultIdentityFile, "device private key referenced from the aliases")
	cmd.Flags().StringVar(&f.identityAgent, "identity-agent", "", "SSH agent socket to ask for the device key (default: detected when the private key is not on disk)")
	cmd.Flags().StringVar(&f.aliasPrefix, "alias-prefix", remote.DefaultAliasPrefix, "prefix of the sandbox aliases")
	if gateway {
		cmd.Flags().StringVar(&f.gatewayHost, "gateway-host", "", "jump host name for the gateway variant (default from the remote registry)")
		cmd.Flags().IntVar(&f.gatewayPort, "gateway-port", 0, "jump host SSH port")
		cmd.Flags().StringVar(&f.gatewayUser, "gateway-user", "", "gateway account (default from the daemon)")
	}
}

// core is the same choice in the form the client core takes.
func (f exportFlags) core() machines.ExportFlags {
	return machines.ExportFlags{ConfigFile: f.configFile, KnownHosts: f.knownHosts, Identity: f.identity, IdentityAgent: f.identityAgent,
		GatewayHost: f.gatewayHost, GatewayPort: f.gatewayPort, GatewayUser: f.gatewayUser, AliasPrefix: f.aliasPrefix}
}

// syncResult reports what a config refresh wrote.
type syncResult = machines.SyncResult

// exportOptions decides between the local loopback variant (on the
// workstation itself) and the gateway variant (through --remote); see
// machines.ExportOptions.
func (a *app) exportOptions(f exportFlags) (remote.ExportOptions, error) {
	if a.remote != "" {
		a.announceRemote()
	}
	return machines.ExportOptions(a.remote, f.core())
}

// writeClientConfig renders and atomically writes the managed files.
func (a *app) writeClientConfig(desc controlapi.AccessDescribeResult, f exportFlags) (*syncResult, error) {
	if a.remote != "" {
		a.announceRemote()
	}
	return machines.WriteClientConfig(a.remote, desc, f.core())
}

func (a *app) renderSync(res *syncResult) error {
	if a.json {
		return cliout.WriteJSON(a.stdout, "ssh_config", res)
	}
	variant := "gateway"
	if res.Local {
		variant = "local loopback"
	}
	a.out().KeyValues([][2]string{
		{"ssh_config", res.ConfigFile}, {"known_hosts", res.KnownHosts}, {"variant", variant},
		{"generation", fmt.Sprint(res.Generation)}, {"aliases", strings.Join(res.Aliases, ", ")},
	})
	if !includesManagedConfig(res.ConfigFile) {
		a.out().Note("to use the aliases with plain ssh and VS Code, add this line to ~/.ssh/config once: Include " + res.ConfigFile)
	}
	return nil
}

func (a *app) sshConfigCommand() *cobra.Command {
	var f exportFlags
	var stdout bool
	cmd := &cobra.Command{
		Use:   "ssh-config",
		Short: "Write the Smith-managed ssh_config and known_hosts for the reachable sandboxes",
		Long: "Renders one Host block per running sandbox from daemon descriptors and merges the pinned host keys into the managed known_hosts file.\n" +
			"Without --remote the blocks connect to the local loopback endpoints; with --remote they jump through the gateway account.\n" +
			"The user's ~/.ssh/config is never modified; add `Include` once by hand.",
		Args: noArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			cl, err := a.connect(ctx)
			if err != nil {
				return err
			}
			defer cl.close()
			var desc controlapi.AccessDescribeResult
			if err := cl.call(ctx, controlapi.MethodAccessDescribe, nil, &desc, nil, time.Minute); err != nil {
				return err
			}
			if stdout {
				opts, err := a.exportOptions(f)
				if err != nil {
					return err
				}
				text, lines, err := remote.Export(desc, opts)
				if err != nil {
					return err
				}
				if a.json {
					return cliout.WriteJSON(a.stdout, "ssh_config", map[string]any{"config": text, "known_hosts": lines, "generation": desc.Generation})
				}
				fmt.Fprint(a.stdout, text)
				fmt.Fprintln(a.stdout, "# known_hosts lines:")
				for _, l := range lines {
					fmt.Fprintln(a.stdout, "# "+l)
				}
				return nil
			}
			res, err := a.writeClientConfig(desc, f)
			if err != nil {
				return err
			}
			a.syncHerdr(ctx, cl, &f)
			return a.renderSync(res)
		},
	}
	f.bind(cmd, true)
	cmd.Flags().BoolVar(&stdout, "stdout", false, "print the rendered files instead of writing them")
	return cmd
}

// sandboxTarget refreshes the managed config with the caller's export
// choices and returns the alias and descriptor of one running sandbox.
func (a *app) sandboxTarget(ctx context.Context, name string, f exportFlags) (*syncResult, controlapi.AccessSandboxDescriptor, error) {
	cl, err := a.connect(ctx)
	if err != nil {
		return nil, controlapi.AccessSandboxDescriptor{}, err
	}
	defer cl.close()
	return a.sandboxTargetWith(ctx, cl, name, f)
}

// sandboxTargetWith is sandboxTarget over a client the caller keeps open
// for what follows (the Herdr machine sync of attach and ssh).
func (a *app) sandboxTargetWith(ctx context.Context, cl *client, name string, f exportFlags) (*syncResult, controlapi.AccessSandboxDescriptor, error) {
	var desc controlapi.AccessDescribeResult
	if err := cl.call(ctx, controlapi.MethodAccessDescribe, nil, &desc, nil, time.Minute); err != nil {
		return nil, controlapi.AccessSandboxDescriptor{}, err
	}
	var found *controlapi.AccessSandboxDescriptor
	for i := range desc.Sandboxes {
		if desc.Sandboxes[i].Name == name {
			found = &desc.Sandboxes[i]
		}
	}
	if found == nil {
		// Two different situations end here: the name was never created, or
		// the sandbox exists without SSH access (a headless profile). The
		// daemon's own lookup tells them apart; "no SSH access descriptor"
		// for a typo sent the operator reading about profiles instead of
		// checking the name.
		var info sandbox.SandboxInfo
		if err := core.InspectSandboxInto(ctx, cl.Session, name, false, &info); err != nil {
			if ops.CategoryOf(err) == ops.CategoryNotFound {
				return nil, controlapi.AccessSandboxDescriptor{}, ops.Newf(ops.CategoryNotFound, "no sandbox named %s", name).
					WithRemediation("check `smith list` for the exact name; `smith create " + name + " --agent NAME` makes a new one")
			}
			return nil, controlapi.AccessSandboxDescriptor{}, err
		}
		return nil, controlapi.AccessSandboxDescriptor{}, ops.Newf(ops.CategoryNotFound, "sandbox %s has no SSH access descriptor", name).
			WithRemediation("only container-interactive sandboxes accept SSH; this sandbox runs the " + info.Sandbox.Profile + " profile")
	}
	// The descriptor says running when the access binding is ready, which
	// is recorded state: a runtime that died under the relay leaves it ready
	// and the relay listening, so ssh would connect, fail the key exchange
	// and report a reset connection with nothing to explain it. Inspect
	// asks the backend, so it is the one answer that reflects the runtime.
	if err := requireLiveRuntime(ctx, cl, name); err != nil {
		return nil, controlapi.AccessSandboxDescriptor{}, err
	}
	if !found.Running || found.Port == 0 {
		return nil, controlapi.AccessSandboxDescriptor{}, ops.Newf(ops.CategoryPrecondition, "sandbox %s is not running; SSH access needs a running runtime", name).
			WithRemediation("run `smith start " + name + " --no-agent` for an editor-only environment, or `smith resume " + name + "`")
	}
	res, err := a.writeClientConfig(desc, f)
	if err != nil {
		return nil, controlapi.AccessSandboxDescriptor{}, err
	}
	return res, *found, nil
}

// sshArgs accepts at most one argument before `--`: the sandbox. The
// remote command after `--` may be anything.
func sshArgs(cmd *cobra.Command, args []string) error {
	ref, _ := splitAtDash(cmd, args)
	if len(ref) > 1 {
		return usageError(cmd, fmt.Errorf("accepts at most 1 arg before --, received %d", len(ref)))
	}
	return nil
}

// splitAtDash separates the arguments before `--` from the ones after it.
// Without a `--` the first argument is the sandbox and the rest is the
// remote command, as before ADR-0018.
func splitAtDash(cmd *cobra.Command, args []string) (before, after []string) {
	if at := cmd.ArgsLenAtDash(); at >= 0 {
		return args[:at], args[at:]
	}
	if len(args) == 0 {
		return nil, nil
	}
	return args[:1], args[1:]
}

// checkIdentity explains how to create the device key when it is missing.
// Either half on disk is enough: with only the public key present, ssh
// resolves IdentityFile through it and asks the agent that holds the private
// key for the signature (ssh_config(5)), which is how a key kept only in an
// SSH agent works with the aliases.
func checkIdentity(identity string) error {
	if !remote.ValidPath(identity) {
		return ops.New(ops.CategoryInvalidInput, "--identity must be an absolute or ~ path")
	}
	path, err := remote.ExpandHome(identity)
	if err != nil {
		return err
	}
	if _, err := os.Stat(path); err == nil {
		return nil
	}
	if _, err := os.Stat(path + ".pub"); err == nil {
		return nil
	}
	return ops.New(ops.CategoryPrecondition, "device key "+identity+" does not exist, and neither does its .pub").
		WithRemediation("create a key with `ssh-keygen -t ed25519 -f " + identity + "` and register it with `smith access key add DEVICE " + identity + ".pub --all-sandboxes`; " +
			"if the key lives in an SSH agent, only its public key is needed on disk: write the matching `ssh-add -L` line to " + identity + ".pub")
}

// sshArgv builds the ssh invocation for an alias from the managed config.
// The config carries identity, known_hosts and host key pinning; nothing
// here weakens them.
func sshArgv(sshPath, configFile, alias string, extra ...string) []string {
	argv := []string{sshPath, "-F", configFile, "--", alias}
	return append(argv, extra...)
}

// forwardArgv builds a local loopback forward that exits when the forward
// cannot be established (handover 17.2).
func forwardArgv(sshPath, configFile, alias string, local, remotePort int) []string {
	return []string{sshPath, "-F", configFile, "-N", "-o", "ExitOnForwardFailure=yes",
		"-L", fmt.Sprintf("127.0.0.1:%d:127.0.0.1:%d", local, remotePort), "--", alias}
}

// codeArgv builds the VS Code Remote-SSH launch.
func codeArgv(codePath, alias, workspace string) []string {
	return []string{codePath, "--remote", "ssh-remote+" + alias, workspace}
}

func lookSSH() (string, error) {
	p, err := exec.LookPath("ssh")
	if err != nil {
		return "", ops.New(ops.CategoryPrecondition, "ssh binary not found").WithRemediation("install the OpenSSH client")
	}
	return p, nil
}

func (a *app) sshCommand() *cobra.Command {
	var f exportFlags
	cmd := &cobra.Command{
		Use:   "ssh [NAME|N] [-- COMMAND...]",
		Short: "Open a shell in a running sandbox through the pinned SSH alias",
		Long: "Refreshes the managed ssh_config and known_hosts with the same options as `smith ssh-config`, then execs ssh against the sandbox alias. It never gives a shell on the host account.\n" +
			"In a project context the sandbox may be named by its number, or left out when the project has one (`smith ssh -- COMMAND`).\n" +
			"As with ssh, the words after `--` are joined into one command line that the sandbox user's login shell runs; pass a compound command as a single quoted argument: `smith ssh 1 -- 'cd /workspace && make test'`.",
		Args: sshArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := checkIdentity(f.identity); err != nil {
				return err
			}
			// Everything after `--` is the remote command; before it at most
			// the sandbox.
			ref, remoteCmd := splitAtDash(cmd, args)
			name, err := a.sandboxRef(cmd.Context(), ref)
			if err != nil {
				return err
			}
			ctx := cmd.Context()
			cl, err := a.connect(ctx)
			if err != nil {
				return err
			}
			defer cl.close()
			res, _, err := a.sandboxTargetWith(ctx, cl, name, f)
			if err != nil {
				return err
			}
			a.syncHerdr(ctx, cl, &f)
			cl.close()
			sshPath, err := lookSSH()
			if err != nil {
				return err
			}
			argv := sshArgv(sshPath, res.ConfigFile, remote.SandboxAlias(f.aliasPrefix, name), remoteCmd...)
			return a.execve(argv)
		},
	}
	f.bind(cmd, true)
	return cmd
}

func (a *app) codeCommand() *cobra.Command {
	var f exportFlags
	cmd := &cobra.Command{
		Use:   "code" + sandboxRefUse,
		Short: "Open the sandbox workspace in VS Code through Remote-SSH",
		Args:  optionalArg,
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := checkIdentity(f.identity); err != nil {
				return err
			}
			name, err := a.sandboxRef(cmd.Context(), args)
			if err != nil {
				return err
			}
			res, desc, err := a.sandboxTarget(cmd.Context(), name, f)
			if err != nil {
				return err
			}
			alias := remote.SandboxAlias(f.aliasPrefix, name)
			workspace := desc.Workspace
			if workspace == "" {
				workspace = "/workspace"
			}
			u := a.out()
			if !includesManagedConfig(res.ConfigFile) {
				u.Note("VS Code reads ~/.ssh/config; add this line to it once so the alias " + alias + " resolves: Include " + res.ConfigFile)
			}
			codePath, err := exec.LookPath("code")
			if err != nil {
				u.Info("the VS Code CLI is not installed")
				u.Step(ui.Pointer, "in VS Code run \"Remote-SSH: Connect to Host\", pick "+alias+" and open "+workspace)
				return nil
			}
			argv := codeArgv(codePath, alias, workspace)
			u.Step(ui.Pointer, "opening "+workspace+" of "+name+" in VS Code")
			u.Verbosef("running: %s", strings.Join(argv, " "))
			return a.runChild(cmd.Context(), argv)
		},
	}
	f.bind(cmd, true)
	return cmd
}

// includesManagedConfig reports whether ~/.ssh/config already includes the
// managed file (see machines.IncludesManagedConfig).
func includesManagedConfig(managed string) bool { return machines.IncludesManagedConfig(managed) }

func parsePorts(spec string) (local, remotePort int, err error) {
	l, r, ok := strings.Cut(spec, ":")
	if !ok {
		r = l
	}
	local, err = strconv.Atoi(l)
	if err != nil || local < 1 || local > 65535 {
		return 0, 0, ops.New(ops.CategoryInvalidInput, "local port must be 1..65535")
	}
	remotePort, err = strconv.Atoi(r)
	if err != nil || remotePort < 1 || remotePort > 65535 {
		return 0, 0, ops.New(ops.CategoryInvalidInput, "remote port must be 1..65535")
	}
	return local, remotePort, nil
}

func (a *app) forwardCommand() *cobra.Command {
	var f exportFlags
	cmd := &cobra.Command{
		Use:   "forward NAME|N LOCAL[:REMOTE]",
		Short: "Forward a local loopback port to a port inside the sandbox while this command runs",
		Args:  exactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			local, remotePort, err := parsePorts(args[1])
			if err != nil {
				return err
			}
			if err := checkIdentity(f.identity); err != nil {
				return err
			}
			name, err := a.sandboxArg(args[0])
			if err != nil {
				return err
			}
			res, _, err := a.sandboxTarget(cmd.Context(), name, f)
			if err != nil {
				return err
			}
			sshPath, err := lookSSH()
			if err != nil {
				return err
			}
			alias := remote.SandboxAlias(f.aliasPrefix, name)
			a.out().Step(ui.Pointer, fmt.Sprintf("forwarding 127.0.0.1:%d to port %d in %s (Ctrl-C stops it)", local, remotePort, name))
			return a.runChild(cmd.Context(), forwardArgv(sshPath, res.ConfigFile, alias, local, remotePort))
		},
	}
	f.bind(cmd, true)
	return cmd
}

// execve replaces the CLI process with the command so that the terminal is
// handed over cleanly. Tests override it.
func (a *app) execve(argv []string) error {
	// The animated line must be gone before another program draws.
	a.out().Stop()
	if a.execFn != nil {
		return a.execFn(argv)
	}
	return ops.Wrap(ops.CategoryBackend, syscall.Exec(argv[0], argv, os.Environ()), "cannot exec "+argv[0])
}

// runChild runs the command with inherited stdio until it exits or the
// context is cancelled by a signal.
func (a *app) runChild(ctx context.Context, argv []string) error {
	stdout, stderr := a.terminalStreams()
	if a.execFn != nil {
		return a.execFn(argv)
	}
	ctx, stop := signal.NotifyContext(ctx, syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	c := exec.CommandContext(ctx, argv[0], argv[1:]...)
	c.Stdin, c.Stdout, c.Stderr = os.Stdin, stdout, stderr
	if err := c.Run(); err != nil {
		if ctx.Err() != nil {
			return nil
		}
		return ops.Wrap(ops.CategoryBackend, err, filepath.Base(argv[0])+" exited with an error")
	}
	return nil
}

// requireLiveRuntime refuses to hand a sandbox over to ssh when the backend
// says its runtime is not running. Nothing is refused when the daemon cannot
// tell: a missing status is not evidence of a dead runtime, and failing
// there would block access on a backend hiccup.
func requireLiveRuntime(ctx context.Context, cl *client, name string) error {
	var info sandbox.SandboxInfo
	if err := core.InspectSandboxInto(ctx, cl.Session, name, false, &info); err != nil {
		return err
	}
	if info.Runtime == nil || info.Runtime.State == backend.RuntimeRunning {
		return nil
	}
	state := string(info.Runtime.State)
	remedy := "run `smith start " + name + "`"
	if info.Runtime.State == backend.RuntimePaused {
		remedy = "run `smith unpause " + name + "`"
	}
	// The staleness note is only true when the record disagrees with the
	// backend; a sandbox that was stopped on purpose is simply stopped.
	if info.Sandbox.ObservedRuntimeState == string(sandbox.RuntimeRunning) {
		remedy += "; the recorded state still said running because nothing had reconciled the sandbox since the runtime went away"
	}
	return ops.Newf(ops.CategoryPrecondition, "sandbox %s is not running: its runtime is %s", name, state).
		WithRemediation(remedy)
}
