package main

import (
	"fmt"
	"strings"
	"time"

	core "github.com/darkodemic/smith/internal/client"

	"github.com/spf13/cobra"

	"github.com/darkodemic/smith/internal/auth"
	"github.com/darkodemic/smith/internal/cliout"
	"github.com/darkodemic/smith/internal/cliout/ui"
	"github.com/darkodemic/smith/internal/controlapi"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/store"
)

// renderProfile prints a profile view: the JSON envelope, or its fields as
// key/value lines on stdout. The credential is never part of it.
func (a *app) renderProfile(v *auth.View) error {
	if a.json {
		return cliout.WriteJSON(a.stdout, "auth_profile", v)
	}
	expiry := "expiry unknown"
	switch {
	case v.ExpiryKnown && v.GitForge != nil:
		expiry = "expires " + v.GitForge.ExpiresAt.Format("2006-01-02")
	case v.ExpiryKnown && v.Login != nil && v.Login.LoginExpiresAt != nil:
		expiry = "login ends " + v.Login.LoginExpiresAt.Format("2006-01-02")
	}
	pairs := [][2]string{{"alias", v.Alias}, {"type", v.Kind}}
	if v.Credential != "" {
		pairs = append(pairs, [2]string{"credential", v.Credential})
	}
	pairs = append(pairs, [][2]string{{"id", v.ID}, {"enabled", fmt.Sprint(v.Enabled)},
		{"identity", v.IdentityStatus + labelSuffix(v.AccountLabel)}, {"metadata revision", fmt.Sprint(v.MetadataRevision)},
		{"secret", fmt.Sprintf("generation %d in %s store, available=%v, %s", v.SecretGeneration, v.SecretStore, v.SecretAvailable, expiry)},
		{"bound sandboxes", fmt.Sprint(v.BoundSandboxes)}, {"grants", fmt.Sprint(v.Grants)}}...)
	if v.GitForge != nil {
		pairs = append(pairs, gitForgePairs(v.GitForge)...)
	}
	if v.Login != nil {
		pairs = append(pairs, [2]string{"login state", v.LoginState})
		pairs = append(pairs, loginPairs(v.Login)...)
		if v.Rotation != nil {
			line := "on: rotation may move an agent onto this login in projects it is granted to"
			if !*v.Rotation {
				line = "off: rotation never moves an agent onto this login (smith auth set " + v.Alias + " --rotation on)"
			}
			pairs = append(pairs, [2]string{"rotation", line})
		}
		if v.Usage != nil {
			now := time.Now()
			for _, w := range v.Usage.Windows {
				pairs = append(pairs, [2]string{"usage " + windowName(w), fmt.Sprintf("%.0f%%, resets %s", w.Percent, windowReset(w, now))})
			}
		}
	}
	if len(v.Default) > 0 {
		pairs = append(pairs, [2]string{"default for", strings.Join(v.Default, ", ")})
	}
	for _, rt := range v.Routes {
		// One route keeps the keys of before; several are told apart by
		// protocol (ADR-0032 D1).
		prefix := ""
		if len(v.Routes) > 1 {
			prefix = rt.Protocol + " "
		}
		pairs = append(pairs, [2]string{prefix + "gateway", rt.BaseURL + " (" + rt.Protocol + ", serves " + auth.AgentForProtocol(rt.Protocol) + ")"})
		if rt.UpstreamDeclared != "" {
			pairs = append(pairs, [2]string{prefix + "upstream", rt.UpstreamDeclared + " (administrator-declared)"})
		}
		if rt.Protocol == auth.ProtocolAnthropicMessages {
			if rt.DisableExperimentalBetas {
				pairs = append(pairs, [2]string{prefix + "experimental betas", "off: every launch sets CLAUDE_CODE_DISABLE_EXPERIMENTAL_BETAS=1"})
			} else {
				pairs = append(pairs, [2]string{prefix + "experimental betas", "on (Claude Code's default); `smith auth set " + v.Alias + " --disable-experimental-betas` turns them off"})
			}
		}
		var mm []string
		for role, m := range rt.Models {
			mm = append(mm, role+"="+m)
		}
		pairs = append(pairs, [2]string{prefix + "models", strings.Join(sortedStrings(mm), " ")})
	}
	a.out().KeyValues(pairs)
	return nil
}

// renderAdded prints a newly registered profile: the decisions the daemon
// made on its own, the profile, and the next step.
func (a *app) renderAdded(v *auth.View) error {
	if a.json {
		return a.renderProfile(v)
	}
	a.stepNotes(v.Notes)
	if a.out().Verbose() {
		if err := a.renderProfile(v); err != nil {
			return err
		}
	}
	a.next(ui.NextItem{Command: "smith project auth allow PROJECT " + v.Alias, What: "let a project's agents use it"},
		ui.NextItem{Command: "smith auth inspect " + v.Alias, What: "the whole profile"})
	return nil
}

// shortUsage is the list's usage column: the session and the week of a
// login, or "-".
func shortUsage(v *auth.View) string {
	if v.Usage == nil {
		return "-"
	}
	var parts []string
	for _, w := range v.Usage.Windows {
		switch w.Kind {
		case "session":
			parts = append(parts, fmt.Sprintf("5h %.0f%%", w.Percent))
		case "weekly_all":
			parts = append(parts, fmt.Sprintf("7d %.0f%%", w.Percent))
		}
	}
	if len(parts) == 0 {
		return "-"
	}
	return strings.Join(parts, " · ")
}

// loginColumn is the list's last column for a login: its end, with the
// days left once the warning week has begun, or the state that needs the
// operator.
func loginColumn(v *auth.View, now time.Time) string {
	l := v.Login
	switch v.LoginState {
	case auth.LoginQuarantined:
		return "QUARANTINED: smith auth import " + v.Alias
	case auth.LoginEnded:
		return "LOGIN ENDED: smith auth import " + v.Alias
	}
	if l.LoginExpiresAt == nil {
		return "login end unknown"
	}
	out := "login ends " + l.LoginExpiresAt.Local().Format("2006-01-02")
	if left := l.LoginExpiresAt.Sub(now); left < 7*24*time.Hour {
		out += fmt.Sprintf(" (in %d days)", int(left.Hours()/24))
	}
	if v.LoginState == auth.LoginRefreshFailing {
		out += ", refresh failing"
	}
	return out
}

// loginPairs are the inspect lines of a claude.ai login.
func loginPairs(l *store.ClaudeLogin) [][2]string {
	plan := l.SubscriptionType
	if plan == "" {
		plan = "unknown"
	}
	if l.RateLimitTier != "" {
		plan += " (" + l.RateLimitTier + ")"
	}
	pairs := [][2]string{{"account", l.Email}, {"organization", l.OrganizationName + labelSuffix(l.OrganizationType)}, {"plan", plan},
		{"access token", "valid until " + l.AccessExpiresAt.Local().Format("2006-01-02 15:04")}}
	if l.LoginExpiresAt != nil {
		pairs = append(pairs, [2]string{"login ends", l.LoginExpiresAt.Local().Format("2006-01-02 15:04") + "; sign in again with `smith auth import`"})
	}
	if l.RefreshedAt != nil {
		pairs = append(pairs, [2]string{"refreshed", l.RefreshedAt.Local().Format("2006-01-02 15:04") + " by smithd"})
	}
	if l.RefreshError != "" {
		at := ""
		if l.RefreshErrorAt != nil {
			at = " (" + l.RefreshErrorAt.Local().Format("2006-01-02 15:04") + ")"
		}
		pairs = append(pairs, [2]string{"refresh error", l.RefreshError + at})
	}
	return append(pairs, [2]string{"verified", l.VerifiedAt.Local().Format("2006-01-02 15:04") + " with Anthropic"})
}

func labelSuffix(label string) string {
	if label == "" {
		return ""
	}
	return " (" + label + ")"
}

// renderMutation prints the profile a mutation returned, then what it
// means for running agents and sandboxes: executions that keep the old
// state are a note, a git token re-staged into running sandboxes a step.
func (a *app) renderMutation(kind string, res controlapi.AuthMutationResult, note string) error {
	if a.json {
		return cliout.WriteJSON(a.stdout, kind, res)
	}
	b, _ := jsonRoundTrip[auth.View](res.Profile)
	u := a.out()
	// The step line said what changed (ADR-0030 D7); the whole profile is
	// for -v and `smith auth inspect`.
	if u.Verbose() {
		if err := a.renderProfile(&b); err != nil {
			return err
		}
	}
	defer a.next(ui.NextItem{Command: "smith auth inspect " + b.Alias, What: "the whole profile"})
	if n := len(res.ActiveExecutions); n > 0 {
		u.Note(fmt.Sprintf("%d active agent %s %s", n, plural(n, "execution", "executions"), note))
	}
	if len(res.RestagedSandboxes) > 0 {
		u.Step(ui.OK, "updated the git credential and identity in running sandboxes: "+strings.Join(res.RestagedSandboxes, ", "))
	}
	for _, e := range res.RestageErrors {
		u.Note("git credential and identity not updated: " + e)
	}
	return nil
}

// stepNotes prints what a mutation decided on its own, such as a profile
// that became a default, one step line each.
func (a *app) stepNotes(notes []string) {
	for _, n := range notes {
		a.out().Step(ui.OK, n)
	}
}

func (a *app) authListCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "List profiles (never credentials)",
		Args:  noArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			cl, err := a.connect(ctx)
			if err != nil {
				return err
			}
			defer cl.close()
			var views []auth.View
			if err := core.ListProfilesInto(ctx, cl.Session, &views); err != nil {
				return err
			}
			if a.json {
				return cliout.WriteJSON(a.stdout, "auth_profiles", views)
			}
			if len(views) == 0 {
				a.out().Info("no auth profiles")
				a.next(ui.NextItem{Command: "smith auth add ALIAS", What: "register one; it signs in to claude.ai in the browser"})
				return nil
			}
			rows := make([][]string, 0, len(views))
			for _, v := range views {
				state := "enabled"
				if !v.Enabled {
					state = "disabled"
				}
				secret := "available"
				if !v.SecretAvailable {
					secret = "MISSING"
				}
				route := "-"
				if len(v.Routes) > 0 {
					var urls []string
					for _, rt := range v.Routes {
						urls = append(urls, rt.BaseURL)
					}
					route = strings.Join(urls, ", ")
				}
				if v.GitForge != nil {
					route = v.GitForge.Host + " (expires " + v.GitForge.ExpiresAt.Format("2006-01-02") + ")"
				}
				identity := v.IdentityStatus
				if v.Login != nil {
					identity += " (" + v.Login.Email + ")"
					route = loginColumn(&v, time.Now())
				}
				credential := v.Credential
				if credential == "" {
					credential = "-"
				}
				rows = append(rows, []string{v.Alias, v.Kind, credential, identity, state, secret, fmt.Sprint(v.Grants), fmt.Sprint(v.BoundSandboxes), shortUsage(&v), route})
			}
			st := a.out().OutStyle()
			a.out().Table([]string{"ALIAS", "TYPE", "CREDENTIAL", "IDENTITY", "STATE", "SECRET", "GRANTS", "SANDBOXES", "USAGE", "GATEWAY"}, rows, func(_, col int, cell string) string {
				switch {
				case col == 0:
					return st.Cyan(cell)
				case col == 4 && cell == "enabled", col == 5 && cell == "available":
					return st.Green(cell)
				case col == 4:
					return st.Dim(cell)
				case col == 5:
					return st.Red(cell)
				}
				return cell
			}, ui.TableOptions{DropFirst: []int{5, 7, 6}})
			return nil
		},
	}
}

func (a *app) authInspectCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "inspect ALIAS",
		Short: "Show a profile's metadata, secret generation and bindings",
		Args:  exactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			cl, err := a.connect(ctx)
			if err != nil {
				return err
			}
			defer cl.close()
			var view auth.View
			if err := cl.call(ctx, controlapi.MethodAuthInspect, controlapi.AuthAliasParams{Alias: args[0]}, &view, nil, time.Minute); err != nil {
				return err
			}
			return a.renderProfile(&view)
		},
	}
}

func (a *app) authCheckCommand() *cobra.Command {
	var probe bool
	cmd := &cobra.Command{
		Use:   "check ALIAS [--probe]",
		Short: "Validate a profile locally: metadata, secret availability, route shape; --probe adds one call to a gateway",
		Long: "Without --probe the command is local: metadata, the secret in the store, the shape of a gateway route, the egress allowlist and the start models (no provider call).\n" +
			"--probe asks a gateway profile's route once, GET /v1/models with the profile's key through smithd's own egress token, and adds the rows reachable, credential (200 against 401 and 403), models (every role of the map in the gateway's list) and start-model (the configured and project start models against that list). The key is sent to the gateway and nowhere else.",
		Args: exactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			cl, err := a.connect(ctx)
			if err != nil {
				return err
			}
			defer cl.close()
			var checks []auth.CheckResult
			if err := cl.call(ctx, controlapi.MethodAuthCheck, controlapi.AuthCheckParams{Alias: args[0], Probe: probe}, &checks, nil, time.Minute); err != nil {
				return err
			}
			if a.json {
				return cliout.WriteJSON(a.stdout, "auth_check", checks)
			}
			rows := make([][]string, 0, len(checks))
			failed := false
			for _, c := range checks {
				rows = append(rows, []string{c.Status, c.Check, c.Detail})
				failed = failed || c.Status == "FAIL"
			}
			st := a.out().OutStyle()
			a.out().Table([]string{"STATUS", "CHECK", "DETAIL"}, rows, func(_, col int, cell string) string {
				if col == 0 {
					return paintCheck(st, cell)
				}
				return cell
			})
			if failed {
				return ops.New(ops.CategoryPrecondition, "profile "+args[0]+" has failing checks")
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&probe, "probe", false, "gateway: ask the route for its model list with the profile's key (the only network call of this command)")
	return cmd
}
