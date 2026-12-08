package main

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/darkodemic/smith/internal/auth"
	"github.com/darkodemic/smith/internal/cliout/prompt"
	"github.com/darkodemic/smith/internal/controlapi"
	"github.com/darkodemic/smith/internal/gitforge"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/redact"
)

func (a *app) authCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "auth",
		Short: "Manage auth profiles: who pays for an agent's inference and through which route",
		Long: "Profiles hold an identity and a credential reference; the credential itself lives in the daemon's secret store and never appears in list, inspect or JSON output.\n" +
			"Credentials enter through a no-echo prompt or --secret-stdin, never as a command line argument.",
	}
	cmd.AddCommand(a.authAddCommand(), a.authRouteCommand(), a.authImportCommand(), a.authListCommand(), a.authInspectCommand(), a.authCheckCommand(),
		a.authRenameCommand(), a.authSetCommand(), a.authEnableCommand(true), a.authEnableCommand(false), a.authRemoveCommand(), a.authDefaultCommand(), a.authSigningKeyCommand())
	return cmd
}

// readSecret obtains the credential: from stdin when --secret-stdin is set,
// otherwise through a no-echo terminal prompt, marked and separated like
// every other question (ADR-0020). It refuses empty input and trims a
// single trailing newline only. The prompt is written to the terminal
// directly, so no task may be running when it is called.
func (a *app) readSecret(fromStdin bool, prompt string) (string, error) {
	if fromStdin {
		data, err := io.ReadAll(io.LimitReader(a.stdin, 128<<10))
		if err != nil {
			return "", ops.Wrap(ops.CategoryInvalidInput, err, "cannot read the credential from stdin")
		}
		s := strings.TrimRight(string(data), "\r\n")
		if s == "" {
			return "", ops.New(ops.CategoryInvalidInput, "no credential on stdin")
		}
		return s, nil
	}
	// The prompt reads the controlling terminal, so a piped stdin alone
	// does not rule it out; --json and --non-interactive do.
	if a.json || a.nonInteractive {
		return "", a.needInput("the credential", "--secret-stdin")
	}
	u := a.out()
	u.Gap()
	st := u.ErrStyle()
	return promptSecret(st.Question() + " " + st.Bold(redact.Line(prompt)) + " ")
}

func parseModels(pairs []string) (map[string]string, error) {
	if len(pairs) == 0 {
		return nil, nil
	}
	out := map[string]string{}
	for _, p := range pairs {
		role, model, ok := strings.Cut(p, "=")
		if !ok || role == "" || model == "" {
			return nil, ops.Newf(ops.CategoryInvalidInput, "--model expects ROLE=MODEL, got %q", p)
		}
		out[role] = model
	}
	return out, nil
}

// credentialPrompt says what to paste, per profile type. The first operator
// to reach this prompt on a production host saw "credential for claude-work"
// and did not know which credential was meant (T2 finding #72).
func credentialPrompt(kind, alias string) string {
	switch kind {
	case auth.TypeClaudeSubscription:
		return "paste the token that `claude setup-token` printed, for profile " + alias + " (it starts with sk-ant-oat; nothing is echoed): "
	case auth.KindAnthropicGateway, auth.KindOpenAIGateway, auth.KindGateway:
		return "paste the gateway's virtual key for profile " + alias + " (nothing is echoed): "
	case auth.TypeGitForge:
		return "paste the token the forge just created for profile " + alias + " (nothing is echoed): "
	}
	return "credential for " + alias + " (nothing is echoed): "
}

func (a *app) authAddCommand() *cobra.Command {
	var kind, label, baseURL, upstream, protocol string
	var models []string
	var fromStdin, setDefault bool
	var gf gitForgeFlags
	var lf claudeLoginFlags
	var disableBetas, keepBetas bool
	cmd := &cobra.Command{
		Use:   "add [ALIAS] [--type claude-subscription|codex-subscription|anthropic-gateway|openai-gateway|gateway|git-forge]",
		Short: "Register a profile and import its credential",
		Long: "For claude-subscription the command signs in to claude.ai through Claude Code on this machine (`claude auth login` in a private, temporary config directory; the browser opens) and hands the login to the daemon, which checks with Anthropic whose it is and refreshes it from then on; your own Claude Code login stays untouched. --from-host takes over the login Claude Code already holds here instead, after asking: Claude Code here then has to sign in again. A login ends about four weeks after sign-in; `smith auth import` signs in again. --credential setup-token pastes the long-lived token from `claude setup-token` instead, as before.\n" +
			"For codex-subscription the command signs in to ChatGPT through Codex on this machine (`codex login` in a private, temporary CODEX_HOME; the browser opens) and hands the login file to the daemon, which reads the account from its tokens; your own Codex login stays untouched. --from-host shares the login Codex already holds here (~/.codex/auth.json) instead, after asking: Codex here keeps working, and `smith auth remove` later revokes the login for both. A sandbox gets the file as it is and Codex refreshes it there on its own (ADR-0032 D4); a sandbox must never run `codex logout`, which revokes the login everywhere.\n" +
			"For anthropic-gateway paste the gateway's own virtual key and give --base-url plus a --model ROLE=NAME map for primary, opus, sonnet and haiku; on a terminal without --model the command asks the gateway which models the key may use (one GET of /v1/models through smithd's own egress token) and lets you pick a model per role. --upstream aws-bedrock turns Claude Code's experimental betas off for the route, because Bedrock refuses the beta fields a gateway does not bridge; --keep-experimental-betas keeps them, --disable-experimental-betas turns them off for any upstream.\n" +
			"For openai-gateway (the OpenAI API at https://api.openai.com/v1, or a gateway that speaks its Responses API, which Codex talks) paste the key and give --base-url plus --model primary=NAME. --type gateway with --protocol names the protocol itself. A gateway profile is one key: `smith auth route add` later gives it a route for the other protocol, so the same key serves Claude Code and Codex (ADR-0032).\n" +
			"For git-forge the command adds a forge token to the system: it prints the forge's token page with the form prefilled (and opens it in an interactive terminal unless --no-open), reads the token, verifies it as you and only then stores it. --host names the forge (github, gitlab or a self-hosted host name; default github.com, or the host of the --repo URLs). Repositories are optional and exist to verify that the token reaches them: --repo URL (repeatable) and --repos-from-path DIR (the origin URL of each local clone) list them on the form and each is checked for push access; without them Smith verifies only that the token authenticates, and its scope is whatever the form grants it (GitHub defaults to all repositories of the account, or of the organisation chosen as resource owner). The token is staged into sandboxes of projects that grant the profile, for git and gh. A github or gitlab profile also gets an SSH key its sandboxes sign commits and tags with, in repositories whose remote is on the profile's host (ADR-0035): the command registers the public key on your account when the token may (GitHub: a token you own with the SSH signing keys permission; GitLab: the api scope), otherwise it prints the key to add by hand; --no-signing skips the key.\n" +
			"The first profile of an agent becomes that agent's global default; --set-default moves the default to the new profile when the agent already has one.\n" +
			"The credential is read from a no-echo prompt, or from stdin with --secret-stdin. It is delivered to the daemon over the control channel and never logged.\n" +
			"On a terminal the command asks for what it was not given: the alias, the profile type, the credential form of a claude-subscription, the forge of a git-forge, the URL and model map of a gateway (ADR-0030).",
		Args: optionalArg,
		RunE: func(cmd *cobra.Command, args []string) error {
			alias, err := a.authAddAlias(args)
			if err != nil {
				return err
			}
			same, err := a.authAddAsk(cmd, alias, &kind, &protocol, &lf, &gf, &baseURL, &models, fromStdin)
			if err != nil {
				return err
			}
			if kind == auth.TypeGitForge {
				a.sameAs(same...)
				if setDefault {
					return ops.New(ops.CategoryInvalidInput, "--set-default does not apply to --type git-forge: a git-forge profile has no default, every git-forge grant of a project is staged into its sandboxes")
				}
				if lf.given(cmd) {
					return ops.New(ops.CategoryInvalidInput, "--credential, --from-host, --email and --sso apply to --type claude-subscription only")
				}
				return a.authAddGitForge(cmd, alias, gf, fromStdin)
			}
			if gf.given(cmd) {
				return ops.New(ops.CategoryInvalidInput, "--host, --repo, --repos-from-path, --expires-in, --allow-workflows, --no-open, --no-signing, --forge, --username, --git-name and --git-email apply to --type git-forge only")
			}
			if kind == auth.TypeCodexSubscription {
				if cmd.Flags().Changed("credential") || lf.email != "" || lf.sso {
					return ops.New(ops.CategoryInvalidInput, "--credential, --email and --sso apply to --type claude-subscription only; a codex-subscription signs in with `codex login`, or shares the host's login with --from-host")
				}
				if fromStdin {
					return ops.New(ops.CategoryInvalidInput, "a codex-subscription profile signs in to ChatGPT through `codex login`, so it reads no credential from stdin").
						WithRemediation("drop --secret-stdin, or share this machine's Codex login with --from-host")
				}
				a.sameAs(same...)
				return a.authAddCodexLogin(cmd, alias, label, setDefault, lf.fromHost)
			}
			if kind == auth.TypeClaudeSubscription {
				if err := lf.check(fromStdin); err != nil {
					return err
				}
				if lf.credential == auth.CredentialLogin {
					a.sameAs(same...)
					return a.authAddLogin(cmd, alias, label, setDefault, lf)
				}
			} else if lf.given(cmd) {
				return ops.New(ops.CategoryInvalidInput, "--credential, --from-host, --email and --sso apply to --type claude-subscription only (--from-host also to codex-subscription)")
			}
			if disableBetas && keepBetas {
				return usageError(cmd, fmt.Errorf("--disable-experimental-betas and --keep-experimental-betas exclude each other"))
			}
			if (disableBetas || keepBetas || upstream != "") && !auth.IsGatewayKind(kind) {
				return ops.New(ops.CategoryInvalidInput, "--upstream, --disable-experimental-betas and --keep-experimental-betas apply to the gateway types only")
			}
			if protocol != "" && !auth.IsGatewayKind(kind) {
				return ops.New(ops.CategoryInvalidInput, "--protocol applies to the gateway types only")
			}
			mm, err := parseModels(models)
			if err != nil {
				return err
			}
			// The protocol of the first route: implied by the typed kind, or
			// named with --protocol for --type gateway (ADR-0032 D1).
			proto := auth.ProtocolForKind(kind)
			if proto == "" {
				proto = protocol
			}
			if kind == auth.KindGateway && proto == "" {
				return ops.New(ops.CategoryInvalidInput, "--type gateway needs --protocol anthropic-messages or openai-responses").
					WithRemediation("or name the protocol through the type: --type anthropic-gateway, --type openai-gateway")
			}
			roles := auth.RequiredRolesFor(proto)
			if auth.IsGatewayKind(kind) && baseURL == "" {
				return ops.New(ops.CategoryInvalidInput, kind+" needs --base-url")
			}
			if auth.IsGatewayKind(kind) && len(mm) == 0 && !a.interactive() {
				return ops.New(ops.CategoryInvalidInput, kind+" needs --model ROLE=NAME for "+strings.Join(roles, ", ")).
					WithRemediation("on a terminal the command asks the gateway for its models and lets you pick the roles")
			}
			secret, err := a.readSecret(fromStdin, credentialPrompt(kind, alias))
			if err != nil {
				return err
			}
			ctx := cmd.Context()
			cl, err := a.connect(ctx)
			if err != nil {
				return err
			}
			defer cl.close()
			if auth.IsGatewayKind(kind) && len(mm) == 0 {
				if mm, err = a.pickGatewayModels(ctx, cl, baseURL, secret, roles); err != nil {
					return err
				}
				for _, role := range roles {
					same = append(same, "--model", role+"="+mm[role])
				}
			}
			a.sameAs(same...)
			// Bedrock behind a gateway refuses the beta fields the gateway does
			// not bridge, so --upstream aws-bedrock turns them off unless told
			// to keep them (T-0027).
			betasOff := disableBetas || (upstream == auth.UpstreamBedrock && !keepBetas)
			var view auth.View
			params := controlapi.AuthAddParams{Alias: alias, Kind: kind, Protocol: protocol, AccountLabel: label, BaseURL: baseURL, Upstream: upstream, Models: mm, Secret: secret, SetDefault: setDefault,
				DisableExperimentalBetas: betasOff}
			if kind == auth.TypeClaudeSubscription {
				params.Credential = auth.CredentialSetupToken
			}
			t := a.out().Begin("registering profile " + alias)
			err = cl.call(ctx, controlapi.MethodAuthAdd, params, &view, nil, time.Minute)
			if err := t.End(err, "registered profile "+alias+" ("+view.Kind+")"); err != nil {
				return err
			}
			return a.renderAdded(&view)
		},
	}
	cmd.Flags().StringVar(&kind, "type", auth.TypeClaudeSubscription, "profile type: claude-subscription, codex-subscription, anthropic-gateway, openai-gateway, gateway (with --protocol) or git-forge (asked on a terminal when no flag tells)")
	cmd.Flags().StringVar(&protocol, "protocol", "", "gateway: the protocol of its first route, anthropic-messages (Claude Code) or openai-responses (Codex); implied by --type anthropic-gateway and openai-gateway, required with --type gateway")
	cmd.Flags().StringVar(&label, "account-label", "", "declared account label (not proof of identity)")
	cmd.Flags().StringVar(&baseURL, "base-url", "", "gateway base URL (https; gateway types only)")
	cmd.Flags().StringVar(&upstream, "upstream", "", "administrator-declared upstream, for example aws-bedrock (which also turns the experimental betas off unless --keep-experimental-betas)")
	cmd.Flags().StringArrayVar(&models, "model", nil, "gateway model map ROLE=NAME (repeatable; roles primary, opus, sonnet and haiku for an Anthropic route, primary for an OpenAI route); on a terminal without it the command asks the gateway for its models and lets you pick")
	cmd.Flags().BoolVar(&disableBetas, "disable-experimental-betas", false, "gateway: every launch sets CLAUDE_CODE_DISABLE_EXPERIMENTAL_BETAS=1, so Claude Code sends none of its beta fields and headers to the gateway (the default with --upstream aws-bedrock)")
	cmd.Flags().BoolVar(&keepBetas, "keep-experimental-betas", false, "gateway: keep Claude Code's beta fields on although --upstream is aws-bedrock")
	cmd.Flags().BoolVar(&fromStdin, "secret-stdin", false, "read the credential from stdin instead of the terminal prompt")
	cmd.Flags().BoolVar(&setDefault, "set-default", false, "make the new profile the global default of its agent even when the agent already has one (the first profile of an agent becomes the default without it); not for git-forge")
	addClaudeLoginFlags(cmd, &lf, true)
	cmd.Flags().StringVar(&gf.host, "host", "", "git-forge: github, gitlab or the host name of a self-hosted forge (must be on the egress allowlist); default the host of the --repo URLs, else github.com")
	cmd.Flags().StringArrayVar(&gf.repos, "repo", nil, "git-forge: repository the token must reach, as a clone URL (https or ssh form; repeatable, optional); listed on the form and verified for push access")
	cmd.Flags().StringVar(&gf.reposFromPath, "repos-from-path", "", "git-forge: directory of local clones (depth 3); the origin URL of each clone on the host is taken as a --repo, the path is used for nothing else")
	cmd.Flags().StringVar(&gf.expiresIn, "expires-in", fmt.Sprint(gitforge.DefaultExpiryDays), "git-forge: token lifetime in days (1-366; none is refused); an expiry the forge reports for the token takes precedence")
	cmd.Flags().BoolVar(&gf.allowWorkflows, "allow-workflows", false, "git-forge (GitHub): request the Workflows write permission so pushes may change .github/workflows; default from auth.git_forge.allow_workflows")
	cmd.Flags().BoolVar(&gf.noOpen, "no-open", false, "git-forge: do not open the token page with xdg-open (it is opened in an interactive terminal for GitHub and GitLab; the URL is always printed)")
	cmd.Flags().BoolVar(&gf.noSigning, "no-signing", false, "git-forge (GitHub, GitLab): no commit signing key; by default the profile gets an SSH key its sandboxes sign commits with")
	cmd.Flags().StringVar(&gf.forge, "forge", "", "git-forge: forge kind of a self-hosted host (github, gitlab, generic) when --host does not tell; rarely needed")
	cmd.Flags().StringVar(&gf.username, "username", "", "git-forge: username git sends next to the token (default x-access-token for GitHub, oauth2 for GitLab; required for generic); rarely needed")
	cmd.Flags().StringVar(&gf.identity.name, "git-name", "", "git-forge: name the sandbox's commits carry in repositories on this host (with --git-email; asked on a terminal, proposing your own git identity)")
	cmd.Flags().StringVar(&gf.identity.email, "git-email", "", "git-forge: email the sandbox's commits carry in repositories on this host (with --git-name)")
	return cmd
}

func (a *app) authImportCommand() *cobra.Command {
	var fromStdin bool
	var expiresIn string
	var lf claudeLoginFlags
	cmd := &cobra.Command{
		Use:   "import ALIAS",
		Short: "Replace the credential of a profile (rotation); running agents keep the old one until restarted, running sandboxes get a rotated git token at once",
		Long: "For a git-forge profile the prefilled token form URL is printed again from the stored metadata, the new token is verified for push access like at add time, and the daemon re-stages it into every running sandbox of a project that grants the profile.\n" +
			"For a claude-subscription login the command signs in to claude.ai again, like `auth add`; the new login must be of the same account in the same organization. A login ends about four weeks after sign-in, so this is a monthly step per account.\n" +
			"For a codex-subscription the command runs `codex login` again, like `auth add` (or shares the host's login with --from-host); the new login must be of the same ChatGPT account. The previous login is revoked, so sandboxes that ran on it need `smith agent resume`.\n" +
			"For other profiles running agents keep the old credential until `smith agent resume`.",
		Args: exactArgs(1),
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
			if view.Kind == auth.TypeGitForge && view.GitForge != nil {
				return a.authImportGitForge(cmd, cl, &view, expiresIn, fromStdin)
			}
			if cmd.Flags().Changed("expires-in") {
				return ops.New(ops.CategoryInvalidInput, "--expires-in applies to git-forge profiles only")
			}
			if view.Credential == auth.CredentialCodexLogin {
				if fromStdin || lf.email != "" || lf.sso {
					return ops.New(ops.CategoryInvalidInput, "profile "+view.Alias+" holds a Codex login, which is replaced by `codex login` again, not by a pasted credential").
						WithRemediation("drop --secret-stdin, --email and --sso")
				}
				return a.authImportCodexLogin(cmd, &view, lf.fromHost)
			}
			if view.Credential == auth.CredentialLogin {
				if fromStdin {
					return ops.New(ops.CategoryInvalidInput, "profile "+view.Alias+" holds a claude.ai login, which is replaced by signing in again, not by a pasted credential").
						WithRemediation("drop --secret-stdin")
				}
				return a.authImportLogin(cmd, &view, lf)
			}
			if lf.email != "" || lf.sso {
				return ops.New(ops.CategoryInvalidInput, "--email and --sso apply to profiles that hold a claude.ai login")
			}
			// The connection is let go while the operator fetches the
			// credential; smithd closes an idle one after five minutes, and
			// the import after the paste would then fail with the new
			// credential already consumed on the issuing side.
			cl.release()
			secret, err := a.readSecret(fromStdin, "new credential for "+args[0]+" (the token or key that replaces the current one; nothing is echoed): ")
			if err != nil {
				return err
			}
			var res controlapi.AuthMutationResult
			t := a.out().Begin("replacing the credential of " + args[0])
			err = cl.call(ctx, controlapi.MethodAuthImport, controlapi.AuthImportParams{Alias: args[0], Secret: secret}, &res, nil, time.Minute)
			if err := t.End(err, "replaced the credential of "+args[0]); err != nil {
				return err
			}
			return a.renderMutation("auth_import", res, "still run with the previous credential; restart them with `smith agent resume` when convenient")
		},
	}
	cmd.Flags().BoolVar(&fromStdin, "secret-stdin", false, "read the credential from stdin instead of the terminal prompt")
	cmd.Flags().StringVar(&expiresIn, "expires-in", fmt.Sprint(gitforge.DefaultExpiryDays), "git-forge: lifetime in days of the new token (1-366)")
	addClaudeLoginFlags(cmd, &lf, false)
	return cmd
}

func sortedStrings(in []string) []string {
	out := append([]string{}, in...)
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && out[j-1] > out[j]; j-- {
			out[j-1], out[j] = out[j], out[j-1]
		}
	}
	return out
}

// plural picks the word for a count.
func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

// pickGatewayModels settles the model map of a new gateway profile on a
// terminal (ADR-0030): it offers to ask the gateway which models the key
// may use and lets the operator pick one per role from that list; when the
// operator declines or the gateway cannot be asked, the roles are typed as
// before. The list is shown and not kept.
func (a *app) pickGatewayModels(ctx context.Context, cl *client, baseURL, secret string, roles []string) (map[string]string, error) {
	fetch, err := a.confirm("Ask the gateway which models the key may use, to pick the roles from its list?")
	if err != nil {
		return nil, err
	}
	if fetch {
		var res controlapi.AuthGatewayModelsResult
		t := a.out().Begin("asking the gateway for its models")
		err := cl.call(ctx, controlapi.MethodAuthGatewayModels, controlapi.AuthGatewayModelsParams{BaseURL: baseURL, Secret: secret}, &res, nil, time.Minute)
		if err == nil && len(res.Models) == 0 {
			err = ops.New(ops.CategoryBackend, "the gateway listed no models for the key")
		}
		if err := t.End(err, fmt.Sprintf("the gateway lists %d models the key may use", len(res.Models))); err != nil {
			a.out().Note("the roles are typed instead: " + ops.Coerce(err).Message)
		} else {
			return a.chooseGatewayRoles(res.Models, roles)
		}
	}
	return a.askGatewayModelsTyped(roles)
}

// chooseGatewayRoles picks one model per role from the gateway's list; the
// pick for primary is proposed for the other roles.
func (a *app) chooseGatewayRoles(models []string, roles []string) (map[string]string, error) {
	opts := make([]prompt.Option, len(models))
	for i, m := range models {
		opts[i] = prompt.Option{Label: m}
	}
	out := map[string]string{}
	def := 0
	for _, role := range roles {
		i, err := a.choose("Model for role "+role, opts, def)
		if err != nil {
			return nil, err
		}
		out[role] = models[i]
		def = i
	}
	return out, nil
}

// askGatewayModelsTyped asks the roles as plain names; the primary is
// proposed for the others.
func (a *app) askGatewayModelsTyped(roles []string) (map[string]string, error) {
	primary, err := a.input("Model for role primary", "")
	if err != nil {
		return nil, err
	}
	out := map[string]string{auth.RolePrimary: primary}
	for _, role := range roles {
		if role == auth.RolePrimary {
			continue
		}
		v, err := a.input("Model for role "+role, primary)
		if err != nil {
			return nil, err
		}
		out[role] = v
	}
	return out, nil
}

func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	return sortedStrings(keys)
}

// readAll reads a bounded document from a reader (repo config files).
func readAll(r io.Reader, limit int64) ([]byte, error) {
	return io.ReadAll(io.LimitReader(bufio.NewReader(r), limit))
}

// authAddAlias is the alias of `auth add`: the argument, or a question on
// a terminal (ADR-0030 D3).
func (a *app) authAddAlias(args []string) (string, error) {
	if len(args) == 1 {
		return args[0], nil
	}
	if !a.interactive() {
		return "", a.needInput("the profile alias", "it as the first argument: smith auth add ALIAS")
	}
	for {
		alias, err := a.input("Profile alias (lowercase letters, digits and -)", "")
		if err != nil {
			return "", err
		}
		if auth.ValidAlias(alias) {
			return alias, nil
		}
		a.out().Note("an alias is lowercase letters, digits and -, up to 48 characters")
	}
}

// authAddAsk fills in what `auth add` was not given, on a terminal: the
// profile type when no flag hints at one, the credential form of a
// claude-subscription, the forge of a git-forge, the URL and model map of
// a gateway (ADR-0030 D3). It returns the command line equivalent to the
// answers, for sameAs.
func (a *app) authAddAsk(cmd *cobra.Command, alias string, kind, protocol *string, lf *claudeLoginFlags, gf *gitForgeFlags, baseURL *string, models *[]string, fromStdin bool) ([]string, error) {
	argv := []string{"smith", "auth", "add", alias}
	hinted := cmd.Flags().Changed("type") || cmd.Flags().Changed("protocol") || lf.given(cmd) || gf.given(cmd) || *baseURL != "" || len(*models) > 0
	// guided is the flow of a command that named no type: the type is asked,
	// and so are the choices below it that otherwise have a documented
	// default (the credential form, the forge). A typed --type keeps those
	// defaults, as before.
	guided := !hinted && a.interactive()
	if guided {
		opts := []prompt.Option{
			{Label: auth.TypeClaudeSubscription, Detail: "Claude subscription: sign in in the browser, or paste a setup-token"},
			{Label: auth.TypeCodexSubscription, Detail: "ChatGPT subscription for Codex: sign in in the browser, or share this machine's Codex login"},
			{Label: auth.KindAnthropicGateway, Detail: "Anthropic-compatible gateway for Claude Code: base URL and a model map"},
			{Label: auth.KindOpenAIGateway, Detail: "OpenAI API or an OpenAI-compatible gateway for Codex: base URL and a model"},
			{Label: auth.TypeGitForge, Detail: "GitHub or GitLab token for pushes and pull requests"},
		}
		i, err := a.choose("Profile type", opts, 0)
		if err != nil {
			return nil, err
		}
		*kind = opts[i].Label
	}
	argv = append(argv, "--type", *kind)
	switch *kind {
	case auth.TypeClaudeSubscription:
		if guided && !fromStdin {
			opts := []prompt.Option{
				{Label: auth.CredentialLogin, Detail: "sign in at Anthropic in the browser"},
				{Label: "from this host", Detail: "take over the claude.ai login of the Claude Code on this machine"},
				{Label: auth.CredentialSetupToken, Detail: "paste the token of `claude setup-token`"},
			}
			i, err := a.choose("Credential", opts, 0)
			if err != nil {
				return nil, err
			}
			lf.credential = auth.CredentialLogin
			switch i {
			case 1:
				lf.fromHost = true
			case 2:
				lf.credential = auth.CredentialSetupToken
			}
		}
		switch {
		case lf.fromHost:
			argv = append(argv, "--from-host")
		case lf.credential == auth.CredentialSetupToken:
			argv = append(argv, "--credential", auth.CredentialSetupToken)
		}
	case auth.TypeCodexSubscription:
		if guided && !fromStdin {
			opts := []prompt.Option{
				{Label: "codex login", Detail: "sign in to ChatGPT in the browser through Codex"},
				{Label: "from this host", Detail: "share the login Codex holds on this machine (~/.codex/auth.json)"},
			}
			i, err := a.choose("Credential", opts, 0)
			if err != nil {
				return nil, err
			}
			lf.fromHost = i == 1
		}
		if lf.fromHost {
			argv = append(argv, "--from-host")
		}
	case auth.KindAnthropicGateway, auth.KindOpenAIGateway, auth.KindGateway:
		if *kind == auth.KindGateway && *protocol == "" && a.interactive() {
			opts := []prompt.Option{
				{Label: auth.ProtocolAnthropicMessages, Detail: "Anthropic Messages: the route Claude Code uses"},
				{Label: auth.ProtocolOpenAIResponses, Detail: "OpenAI Responses: the route Codex uses"},
			}
			i, err := a.choose("Route protocol", opts, 0)
			if err != nil {
				return nil, err
			}
			*protocol = opts[i].Label
		}
		if *protocol != "" {
			argv = append(argv, "--protocol", *protocol)
		}
		if *baseURL == "" && a.interactive() {
			v, err := a.input("Gateway base URL (https)", "")
			if err != nil {
				return nil, err
			}
			*baseURL = v
		}
		// The model map is asked after the key is read (pickGatewayModels),
		// so that the gateway's own list can be offered.
		if *baseURL != "" {
			argv = append(argv, "--base-url", *baseURL)
		}
		for _, m := range *models {
			argv = append(argv, "--model", m)
		}
	case auth.TypeGitForge:
		if guided {
			opts := []prompt.Option{
				{Label: "github", Detail: "github.com"},
				{Label: "gitlab", Detail: "gitlab.com"},
				{Label: "other", Detail: "a self-hosted forge, by host name"},
			}
			i, err := a.choose("Forge", opts, 0)
			if err != nil {
				return nil, err
			}
			gf.host = opts[i].Label
			if i == 2 {
				if gf.host, err = a.input("Host name of the forge", ""); err != nil {
					return nil, err
				}
			}
		}
		if gf.host != "" {
			argv = append(argv, "--host", gf.host)
		}
	}
	return argv, nil
}
