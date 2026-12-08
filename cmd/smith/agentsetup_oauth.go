package main

import (
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/darkodemic/smith/internal/cliout"
	"github.com/darkodemic/smith/internal/cliout/ui"
	"github.com/darkodemic/smith/internal/controlapi"
	"github.com/darkodemic/smith/internal/mcpoauth"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/store"
)

// oauthHTTPClient talks to MCP and authorization servers during a login;
// tests replace it.
var oauthHTTPClient = func() *http.Client { return &http.Client{Timeout: 30 * time.Second} }

func (a *app) agentSetupOAuthCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "oauth",
		Short: "OAuth grants of the MCP servers a setup reaches through smithd's gateway",
		Long: `A setup lists OAuth-protected MCP servers under oauth_mcp in its manifest. Agents
reach them at http://mcp.smith.internal/NAME; smithd's gateway adds the access token
of the grant you made here, so the token never enters a sandbox, refreshes it, and
lets only the tools the manifest names through. Every sandbox of the setup acts with
your identity (ADR-0025 D10).`,
	}
	var scope, clientID string
	var noBrowser bool
	login := &cobra.Command{
		Use:   "login SETUP SERVER [--scope S] [--client-id ID] [--no-browser]",
		Short: "Grant the setup access to an MCP server: log in in a browser on this device",
		Long: `Runs the OAuth authorization code flow for the MCP server the setup's manifest names
under oauth_mcp: discovery of the authorization server, client registration, PKCE, a
redirect to a loopback port of this device. If the browser runs elsewhere, paste the
address it ends on. The tokens go to smithd's secret store; a new login replaces the
grant.`,
		Args: exactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			setup, server := args[0], args[1]
			m, err := loadSetupManifest(setup)
			if err != nil {
				return err
			}
			o, ok := m.OAuthMCP[server]
			if !ok {
				return ops.Newf(ops.CategoryInvalidInput, "the manifest of setup %s has no oauth_mcp server %s", setup, server).
					WithRemediation("add it under oauth_mcp with its url and push the setup")
			}
			ctx := cmd.Context()
			// The workstation must know the setup before the operator spends
			// a browser round on it.
			cl, err := a.connect(ctx)
			if err != nil {
				return err
			}
			var shown map[string]any
			err = cl.call(ctx, controlapi.MethodSetupShow, controlapi.SetupShowParams{Name: setup}, &shown, nil, time.Minute)
			cl.close()
			if err != nil {
				return err
			}
			l := &mcpoauth.Login{HTTP: oauthHTTPClient(), URL: o.URL, Scope: scope, ClientID: clientID,
				ClientName: fmt.Sprintf("Smith (setup %s, %s)", setup, server)}
			l.Present = func(authURL string) error {
				u := a.out()
				u.Step(ui.Pointer, "log in to "+server+" in a browser to grant setup "+setup+" access:")
				_, _ = fmt.Fprintln(a.stdout, authURL)
				if l.RequestedScope != "" {
					u.Detail("scope asked for: " + l.RequestedScope + " (narrow it with --scope)")
				} else {
					u.Detail("no scope asked for: the authorization server decides what the grant covers")
				}
				if !noBrowser && stdinIsTerminal() {
					if open := browserOpener(); open != nil {
						if err := open(authURL); err == nil {
							u.Detail("opened in your browser")
						}
					}
				}
				if stdinIsTerminal() {
					u.Detail("if the browser runs on another machine, paste the address it ends on here")
				}
				return nil
			}
			if stdinIsTerminal() {
				l.Paste = a.stdin
			}
			res, err := l.Run(ctx)
			if err != nil {
				return err
			}
			cl, err = a.connect(ctx)
			if err != nil {
				return err
			}
			defer cl.close()
			p := controlapi.SetupOAuthParams{Setup: setup, Server: server, URL: o.URL, Resource: res.Discovery.Resource,
				Issuer: res.Discovery.Issuer, TokenEndpoint: res.Discovery.TokenEndpoint, ClientID: res.Client.ID,
				ClientSecret: res.Client.Secret, AuthMethod: res.Client.AuthMethod, Scope: res.Tokens.Scope,
				AccessToken: res.Tokens.AccessToken, RefreshToken: res.Tokens.RefreshToken, ExpiresAt: res.Tokens.ExpiresAt}
			if p.Scope == "" {
				p.Scope = scope
			}
			var g store.AgentSetupGrant
			if err := cl.call(ctx, controlapi.MethodSetupOAuthPut, p, &g, nil, time.Minute); err != nil {
				return err
			}
			if a.json {
				return cliout.WriteJSON(a.stdout, "agent_setup_grant", g)
			}
			u := a.out()
			u.Step(ui.OK, fmt.Sprintf("granted setup %s access to %s", setup, server))
			if !g.ExpiresAt.IsZero() {
				u.Detail("access token valid until " + g.ExpiresAt.Local().Format("2006-01-02 15:04"))
			}
			if res.Tokens.RefreshToken == "" {
				u.Note("the authorization server issued no refresh token: the grant ends with the access token")
			} else {
				u.Detail("smithd refreshes it; agents reach " + server + " at http://mcp.smith.internal/" + server)
			}
			return nil
		},
	}
	login.Flags().StringVar(&scope, "scope", "", "scope to ask for (default: what the server asks for, else every scope it lists)")
	login.Flags().StringVar(&clientID, "client-id", "", "a client registered with the provider beforehand (default: register one)")
	login.Flags().BoolVar(&noBrowser, "no-browser", false, "print the address only, do not open a browser")

	list := &cobra.Command{
		Use:   "list [SETUP]",
		Short: "List OAuth grants and their state",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			p := controlapi.SetupOAuthParams{}
			if len(args) == 1 {
				p.Setup = args[0]
			}
			ctx := cmd.Context()
			cl, err := a.connect(ctx)
			if err != nil {
				return err
			}
			defer cl.close()
			var grants []store.AgentSetupGrant
			if err := cl.call(ctx, controlapi.MethodSetupOAuthList, p, &grants, nil, time.Minute); err != nil {
				return err
			}
			if a.json {
				if grants == nil {
					grants = []store.AgentSetupGrant{}
				}
				return cliout.WriteJSON(a.stdout, "agent_setup_grants", grants)
			}
			if len(grants) == 0 {
				a.out().Info("no OAuth grants; make one with smith setup oauth login SETUP SERVER")
				return nil
			}
			sort.Slice(grants, func(i, j int) bool {
				return grants[i].Setup+"\x00"+grants[i].Server < grants[j].Setup+"\x00"+grants[j].Server
			})
			rows := [][]string{}
			for _, g := range grants {
				expires := "-"
				if !g.ExpiresAt.IsZero() {
					expires = g.ExpiresAt.Local().Format("2006-01-02 15:04")
				}
				rows = append(rows, []string{g.Setup, g.Server, g.Status, expires, g.URL})
			}
			st := a.out().OutStyle()
			a.out().Table([]string{"SETUP", "SERVER", "STATE", "TOKEN UNTIL", "URL"}, rows, func(_, col int, cell string) string {
				if col == 2 && cell == store.GrantExpired {
					return st.Yellow(cell)
				}
				return cell
			})
			for _, g := range grants {
				if g.Status == store.GrantExpired {
					a.out().Note(fmt.Sprintf("%s/%s: %s; renew it with smith setup oauth login %s %s", g.Setup, g.Server, strings.TrimSpace(g.LastError), g.Setup, g.Server))
				}
			}
			return nil
		},
	}
	remove := &cobra.Command{
		Use:   "remove SETUP SERVER",
		Short: "Delete a grant and its tokens; agents lose access to the server at once",
		Args:  exactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			cl, err := a.connect(ctx)
			if err != nil {
				return err
			}
			defer cl.close()
			var res map[string]string
			if err := cl.call(ctx, controlapi.MethodSetupOAuthRemove, controlapi.SetupOAuthParams{Setup: args[0], Server: args[1]}, &res, nil, time.Minute); err != nil {
				return err
			}
			if a.json {
				return cliout.WriteJSON(a.stdout, "agent_setup_grant_remove", res)
			}
			a.out().Step(ui.OK, "removed the grant of "+args[1]+" from setup "+args[0])
			a.out().Detail("the authorization server still knows the client; revoke it there to end the grant on its side too")
			return nil
		},
	}
	cmd.AddCommand(login, list, remove)
	return cmd
}
