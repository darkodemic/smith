package main

import (
	"context"
	"sort"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/darkodemic/smith/internal/agentsetup"
	"github.com/darkodemic/smith/internal/auth"
	"github.com/darkodemic/smith/internal/config"
	"github.com/darkodemic/smith/internal/controlapi"
	"github.com/darkodemic/smith/internal/project"
	"github.com/darkodemic/smith/internal/remote"
)

// Shell completion of values (ADR-0030 D5, ticket T-0014). The completion
// scripts `smith install` sets up call `smith __complete ...` on every TAB;
// cobra answers for commands and flags on its own, and these functions add
// the values: sandbox names and, in a project context, their numbers;
// profile aliases; project, setup and remote names; and the closed sets of
// flags. A lookup that asks the daemon has a short deadline and yields
// nothing, silently, when it fails: TAB never prints an error and never
// hangs.

const completionTimeout = 1500 * time.Millisecond

type completer = func(cmd *cobra.Command, args []string, toComplete string) ([]string, cobra.ShellCompDirective)

// Commands whose first positional argument is a sandbox, a profile, a
// project, a setup or a remote, by command path without "smith ".
var (
	sandboxArgCommands = set("attach", "ssh", "code", "forward", "start", "stop", "resume", "pause", "unpause", "inspect", "logs", "egress log", "fetch", "destroy",
		"put", "get", "upgrade", "export", "agent stop", "agent resume", "agent switch", "agent rotation", "access disconnect", "setup bind")
	profileArgCommands = set("auth import", "auth inspect", "auth check", "auth rename", "auth set", "auth enable", "auth disable", "auth remove")
	projectArgCommands = set("project show", "project set", "project use", "project repo add", "project repo remove", "project auth allow", "project auth revoke", "project auth apply", "project auth explain")
	setupArgCommands   = set("setup show", "setup diff", "setup push", "setup remove", "setup default", "setup secret set", "setup secret list", "setup secret remove", "setup oauth login", "setup oauth list", "setup oauth remove")
	remoteArgCommands  = set("remote sync", "remote remove")
	// laterArgsDefault lists the sandbox commands whose later arguments are
	// local paths or anything else the shell completes on its own (put
	// NAME LOCAL..., ssh NAME -- CMD); the value is the first argument
	// index from which the shell's default completion applies.
	laterArgsDefault = map[string]int{"put": 1, "ssh": 1, "forward": 1, "get": 2}
)

func set(names ...string) map[string]bool {
	m := make(map[string]bool, len(names))
	for _, n := range names {
		m[n] = true
	}
	return m
}

// commandFlagValues are closed sets that hold for one command only: the
// same flag name means something else elsewhere (`put --mode` is an octal
// permission).
var commandFlagValues = map[string]map[string][]string{
	"setup init": {"mode": {"sync\tpushed again when the host changes", "snapshot\tonly an explicit push"}},
}

// fixedFlagValues are the flags whose values are a closed set, with a word
// of description each.
var fixedFlagValues = map[string][]string{
	"type":              {auth.TypeClaudeSubscription + "\tClaude subscription: browser login or setup-token", auth.KindAnthropicGateway + "\tAnthropic-compatible gateway (Claude Code)", auth.KindOpenAIGateway + "\tOpenAI API or OpenAI-compatible gateway (Codex)", auth.KindGateway + "\tgateway, protocol by --protocol", auth.TypeGitForge + "\tGitHub or GitLab token"},
	"protocol":          {auth.ProtocolAnthropicMessages + "\tClaude Code", auth.ProtocolOpenAIResponses + "\tCodex"},
	"credential":        {auth.CredentialLogin + "\tsign in to claude.ai in the browser", auth.CredentialSetupToken + "\tpaste a token from claude setup-token"},
	"agent":             {"claude\tClaude Code", "codex\tCodex", "fake\ttest adapter"},
	"egress":            {"allowlist\tonly the allowlisted hosts", "public\teverything, through the proxy"},
	"profile":           {"container-interactive\tcontainer with SSH and Herdr", "container-headless\tcontainer without SSH", "vm\tvirtual machine with its own Docker (vm-isolated)"},
	"terminal":          {config.TerminalHerdrTUI + "\tHerdr TUI server", config.TerminalHerdrCore + "\therdr-core server (hc, the Herdr app)"},
	"unset":             {"agent", "model", "setup", "profile", "terminal", "egress", "memory-max", "rotation", "auto-continue", "rotation-strategy"},
	"by":                {"profile", "project", "model", "sandbox"},
	"rotation":          {"on", "off"},
	"auto-continue":     {"on", "off"},
	"rotation-strategy": {"best\tthe login with the most room", "consume-first\tthe login whose week resets soonest"},
	"color":             {"auto", "always", "never"},
	"on-mismatch":       {"ssh-fallback", "fail"},
	"register-key":      {"yes", "no"},
	"shell-completion":  {"yes", "no"},
	"purge-data":        {"yes", "no"},
	"remote-access":     {"yes", "no"},
	"herdr":             {"yes", "no"},
}

// registerCompletions attaches the value completions to the command tree.
func (a *app) registerCompletions(root *cobra.Command) {
	var walk func(*cobra.Command)
	walk = func(cmd *cobra.Command) {
		path := strings.TrimPrefix(cmd.CommandPath(), "smith ")
		switch {
		case sandboxArgCommands[path]:
			cmd.ValidArgsFunction = firstArgThen(a.completeSandboxes, laterArgsDefault[path])
		case profileArgCommands[path]:
			cmd.ValidArgsFunction = firstArg(a.completeProfiles)
		case path == "project auth allow", path == "project auth revoke":
			cmd.ValidArgsFunction = func(c *cobra.Command, args []string, toComplete string) ([]string, cobra.ShellCompDirective) {
				if len(args) == 0 {
					return a.completeProjects(c, args, toComplete)
				}
				return a.completeProfiles(c, nil, toComplete)
			}
		case projectArgCommands[path]:
			cmd.ValidArgsFunction = firstArg(a.completeProjects)
		case setupArgCommands[path]:
			cmd.ValidArgsFunction = firstArg(a.completeSetups)
		case remoteArgCommands[path]:
			cmd.ValidArgsFunction = firstArg(a.completeRemotes)
		case path == "remote use":
			cmd.ValidArgsFunction = firstArg(a.completeRemotesOrLocal)
		}
		if path == "setup bind" {
			cmd.ValidArgsFunction = func(c *cobra.Command, args []string, toComplete string) ([]string, cobra.ShellCompDirective) {
				switch len(args) {
				case 0:
					return a.completeSandboxes(c, args, toComplete)
				case 1:
					return a.completeSetups(c, nil, toComplete)
				}
				return nil, cobra.ShellCompDirectiveNoFileComp
			}
		}
		flags := map[string]completer{"auth-profile": a.completeProfiles, "setup": a.completeSetups, "project": a.completeProjects, "sandbox": a.completeSandboxes}
		for name, values := range fixedFlagValues {
			vals := values
			flags[name] = func(*cobra.Command, []string, string) ([]string, cobra.ShellCompDirective) {
				return vals, cobra.ShellCompDirectiveNoFileComp
			}
		}
		for name, values := range commandFlagValues[path] {
			vals := values
			flags[name] = func(*cobra.Command, []string, string) ([]string, cobra.ShellCompDirective) {
				return vals, cobra.ShellCompDirectiveNoFileComp
			}
		}
		for name, fn := range flags {
			if cmd.Flags().Lookup(name) != nil {
				_ = cmd.RegisterFlagCompletionFunc(name, fn)
			}
		}
		for _, sub := range cmd.Commands() {
			walk(sub)
		}
	}
	walk(root)
	// --remote is a persistent flag of the root, shared by every command, so
	// one registration covers the whole tree (ADR-0033 D3).
	_ = root.RegisterFlagCompletionFunc("remote", a.completeRemotesOrLocal)
}

// firstArg completes only the first positional argument.
func firstArg(fn completer) completer {
	return firstArgThen(fn, 0)
}

// firstArgThen completes the first positional argument with fn and, from
// argument index from on (0: never), leaves the later ones to the shell's
// default completion (file names); the arguments in between get nothing.
func firstArgThen(fn completer, from int) completer {
	return func(cmd *cobra.Command, args []string, toComplete string) ([]string, cobra.ShellCompDirective) {
		switch {
		case len(args) == 0:
			return fn(cmd, args, toComplete)
		case from > 0 && len(args) >= from:
			return nil, cobra.ShellCompDirectiveDefault
		}
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
}

func completionContext() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), completionTimeout)
}

// completeSandboxes offers the sandbox names with their state and, in a
// project context, the numbers of that project's sandboxes first.
func (a *app) completeSandboxes(*cobra.Command, []string, string) ([]string, cobra.ShellCompDirective) {
	ctx, cancel := completionContext()
	defer cancel()
	rows, err := a.listSandboxes(ctx)
	if err != nil {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].Name < rows[j].Name })
	var out []string
	if pc, err := a.resolveProject(""); err == nil && pc != nil {
		for _, r := range projectRows(rows, pc.Name) {
			if n := numberOf(r.Name, pc.Name); n != "" {
				out = append(out, n+"\t"+r.Name)
			}
		}
	}
	for _, r := range rows {
		out = append(out, r.Name+"\t"+sandboxState(r))
	}
	return out, cobra.ShellCompDirectiveNoFileComp
}

// completeProfiles offers the auth profile aliases with their kind.
func (a *app) completeProfiles(*cobra.Command, []string, string) ([]string, cobra.ShellCompDirective) {
	ctx, cancel := completionContext()
	defer cancel()
	var views []auth.View
	if err := a.callOnce(ctx, controlapi.MethodAuthList, nil, &views); err != nil {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	out := make([]string, 0, len(views))
	for _, v := range views {
		desc := v.Kind
		if !v.Enabled {
			desc += " · disabled"
		}
		out = append(out, v.Alias+"\t"+desc)
	}
	return out, cobra.ShellCompDirectiveNoFileComp
}

// completeProjects offers the registered project names.
func (a *app) completeProjects(*cobra.Command, []string, string) ([]string, cobra.ShellCompDirective) {
	ctx, cancel := completionContext()
	defer cancel()
	var views []project.View
	if err := a.callOnce(ctx, controlapi.MethodProjectList, nil, &views); err != nil {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	out := make([]string, 0, len(views))
	for _, v := range views {
		out = append(out, v.Name+"\t"+plural(len(v.Repos), "1 repository", itoa(len(v.Repos))+" repositories"))
	}
	return out, cobra.ShellCompDirectiveNoFileComp
}

// completeSetups offers the published agent setups.
func (a *app) completeSetups(*cobra.Command, []string, string) ([]string, cobra.ShellCompDirective) {
	ctx, cancel := completionContext()
	defer cancel()
	var views []agentsetup.View
	if err := a.callOnce(ctx, controlapi.MethodSetupList, nil, &views); err != nil {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	out := make([]string, 0, len(views))
	for _, v := range views {
		desc := v.Mode
		if v.Default {
			desc += " · default"
		}
		out = append(out, v.Name+"\t"+desc)
	}
	return out, cobra.ShellCompDirectiveNoFileComp
}

// completeRemotes offers the registered workstations, from the local
// registry: no network.
func (a *app) completeRemotes(*cobra.Command, []string, string) ([]string, cobra.ShellCompDirective) {
	reg, err := remote.Load(remotesPath())
	if err != nil {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	out := make([]string, 0, len(reg.Remotes))
	for name, r := range reg.Remotes {
		out = append(out, name+"\t"+r.GatewayHost)
	}
	sort.Strings(out)
	return out, cobra.ShellCompDirectiveNoFileComp
}

// completeRemotesOrLocal adds the reserved `local` to the remote names, for
// `remote use` and the --remote flag, where it means this host (ADR-0033 D2).
func (a *app) completeRemotesOrLocal(cmd *cobra.Command, args []string, toComplete string) ([]string, cobra.ShellCompDirective) {
	out, directive := a.completeRemotes(cmd, args, toComplete)
	return append(out, remote.LocalName+"\tthis host"), directive
}
