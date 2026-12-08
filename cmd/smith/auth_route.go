package main

import (
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/darkodemic/smith/internal/auth"
	"github.com/darkodemic/smith/internal/controlapi"
	"github.com/darkodemic/smith/internal/ops"
)

// authRouteCommand manages the routes of a gateway profile: one per
// protocol, so that one key serves Claude Code (anthropic-messages) and
// Codex (openai-responses) through the same gateway (ADR-0032 D1).
func (a *app) authRouteCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "route",
		Short: "Routes of a gateway profile: one per protocol, so one key serves Claude Code and Codex",
		Long: "A gateway profile is one key. Each route says how an agent talks to what the key opens: the anthropic-messages route is Claude Code's, the openai-responses route is Codex's (base URL and model map each). " +
			"`auth add` creates the first route; `auth route add` gives the profile the other one. Changing a route's base URL, models or upstream moves the profile's metadata revision, so every project granting it approves it again with `smith project auth allow`.",
	}
	cmd.AddCommand(a.authRouteAddCommand(), a.authRouteSetCommand(), a.authRouteRemoveCommand())
	return cmd
}

// routeFlags are the route fields of `auth route add` and `set`.
type routeFlags struct {
	baseURL, upstream       string
	models                  []string
	disableBetas, keepBetas bool
}

func (f *routeFlags) bind(cmd *cobra.Command, add bool) {
	cmd.Flags().StringVar(&f.baseURL, "base-url", "", "route base URL (https); for an openai-responses route the one Codex appends /responses to, for example https://api.openai.com/v1")
	cmd.Flags().StringArrayVar(&f.models, "model", nil, "model map ROLE=NAME (repeatable); roles primary, opus, sonnet and haiku for an anthropic-messages route, primary for an openai-responses route")
	cmd.Flags().StringVar(&f.upstream, "upstream", "", "administrator-declared upstream, for example aws-bedrock")
	cmd.Flags().BoolVar(&f.disableBetas, "disable-experimental-betas", false, "anthropic-messages route: every launch sets CLAUDE_CODE_DISABLE_EXPERIMENTAL_BETAS=1")
	if !add {
		cmd.Flags().BoolVar(&f.keepBetas, "keep-experimental-betas", false, "anthropic-messages route: turn the experimental betas back on")
	}
}

func routeProtocolArg(protocol string) error {
	if auth.AgentForProtocol(protocol) == "" {
		return ops.Newf(ops.CategoryInvalidInput, "unknown route protocol %q; use %s", protocol, strings.Join(auth.Protocols, " or "))
	}
	return nil
}

func (a *app) authRouteAddCommand() *cobra.Command {
	var f routeFlags
	cmd := &cobra.Command{
		Use:   "add ALIAS PROTOCOL",
		Short: "Give a gateway profile a route for one more protocol (anthropic-messages or openai-responses)",
		Long: "The route needs --base-url and a --model map for its roles. The agent of the new protocol gets the profile as its global default when it has none yet, as a new profile would. " +
			"On a terminal the base URL and the models are asked when missing.",
		Args: exactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			alias, protocol := args[0], args[1]
			if err := routeProtocolArg(protocol); err != nil {
				return err
			}
			roles := auth.RequiredRolesFor(protocol)
			if f.baseURL == "" {
				if !a.interactive() {
					return a.needInput("the route base URL", "--base-url URL")
				}
				v, err := a.input("Route base URL (https)", "")
				if err != nil {
					return err
				}
				f.baseURL = v
			}
			mm, err := parseModels(f.models)
			if err != nil {
				return err
			}
			if len(mm) == 0 {
				if !a.interactive() {
					return ops.New(ops.CategoryInvalidInput, "the route needs --model ROLE=NAME for "+strings.Join(roles, ", "))
				}
				if mm, err = a.askGatewayModelsTyped(roles); err != nil {
					return err
				}
			}
			same := []string{"smith", "auth", "route", "add", alias, protocol, "--base-url", f.baseURL}
			for _, role := range roles {
				same = append(same, "--model", role+"="+mm[role])
			}
			a.sameAs(same...)
			params := controlapi.AuthRouteParams{Alias: alias, Protocol: protocol, BaseURL: &f.baseURL, Models: mm}
			if f.upstream != "" {
				params.Upstream = &f.upstream
			}
			if f.disableBetas || f.upstream == auth.UpstreamBedrock {
				off := true
				params.DisableExperimentalBetas = &off
			}
			return a.authRouteCall(cmd, controlapi.MethodAuthRouteAdd, params, "adding the "+protocol+" route to "+alias, "added the "+protocol+" route to "+alias)
		},
	}
	f.bind(cmd, true)
	return cmd
}

func (a *app) authRouteSetCommand() *cobra.Command {
	var f routeFlags
	cmd := &cobra.Command{
		Use:   "set ALIAS PROTOCOL",
		Short: "Change a route of a gateway profile: base URL, model map, upstream, experimental betas",
		Long:  "A new base URL, model map or upstream changes what the projects' grants approved, so the profile's metadata revision moves and every project granting it has to approve it again.",
		Args:  exactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			alias, protocol := args[0], args[1]
			if err := routeProtocolArg(protocol); err != nil {
				return err
			}
			if f.disableBetas && f.keepBetas {
				return usageError(cmd, ops.New(ops.CategoryInvalidInput, "--disable-experimental-betas and --keep-experimental-betas exclude each other"))
			}
			params := controlapi.AuthRouteParams{Alias: alias, Protocol: protocol}
			if cmd.Flags().Changed("base-url") {
				params.BaseURL = &f.baseURL
			}
			if cmd.Flags().Changed("upstream") {
				params.Upstream = &f.upstream
			}
			if len(f.models) > 0 {
				mm, err := parseModels(f.models)
				if err != nil {
					return err
				}
				params.Models = mm
			}
			if f.disableBetas || f.keepBetas {
				off := f.disableBetas
				params.DisableExperimentalBetas = &off
			}
			if params.BaseURL == nil && params.Upstream == nil && params.Models == nil && params.DisableExperimentalBetas == nil {
				return ops.New(ops.CategoryInvalidInput, "nothing to change").WithRemediation("pass --base-url, --model ROLE=NAME, --upstream, or --disable-experimental-betas|--keep-experimental-betas")
			}
			return a.authRouteCall(cmd, controlapi.MethodAuthRouteSet, params, "changing the "+protocol+" route of "+alias, "changed the "+protocol+" route of "+alias)
		},
	}
	f.bind(cmd, false)
	return cmd
}

func (a *app) authRouteRemoveCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "remove ALIAS PROTOCOL",
		Short: "Take a route off a gateway profile; the last route stays, remove the profile instead",
		Args:  exactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			alias, protocol := args[0], args[1]
			if err := routeProtocolArg(protocol); err != nil {
				return err
			}
			return a.authRouteCall(cmd, controlapi.MethodAuthRouteRemove, controlapi.AuthRouteParams{Alias: alias, Protocol: protocol},
				"removing the "+protocol+" route of "+alias, "removed the "+protocol+" route of "+alias)
		},
	}
}

// authRouteCall runs one route method as a step and prints the profile the
// daemon returns, with its notes.
func (a *app) authRouteCall(cmd *cobra.Command, method string, params controlapi.AuthRouteParams, running, done string) error {
	ctx := cmd.Context()
	cl, err := a.connect(ctx)
	if err != nil {
		return err
	}
	defer cl.close()
	var view auth.View
	t := a.out().Begin(running)
	err = cl.call(ctx, method, params, &view, nil, time.Minute)
	if err := t.End(err, done); err != nil {
		return err
	}
	if a.json {
		return a.renderProfile(&view)
	}
	a.stepNotes(view.Notes)
	if a.out().Verbose() {
		return a.renderProfile(&view)
	}
	return nil
}
