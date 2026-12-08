package main

import (
	"context"
	"fmt"
	"strings"
	"time"

	core "github.com/darkodemic/smith/internal/client"

	"github.com/spf13/cobra"

	"github.com/darkodemic/smith/internal/auth"
	"github.com/darkodemic/smith/internal/controlapi"
	"github.com/darkodemic/smith/internal/gitident"
	"github.com/darkodemic/smith/internal/ops"
)

// The git identity of sandbox commits (ADR-0021): a git-forge profile may
// carry one, the operator's own git configuration is the fallback that
// create and up send along, and the result is shown after create and in
// inspect.

// hostGitIdentity reads the operator's git identity as git resolves it in
// dir, so a repository's own setting and an includeIf of the operator apply.
// It returns nil when either half is missing or not usable, and where the
// email comes from, such as "~/.gitconfig".
func (a *app) hostGitIdentity(ctx context.Context, dir string) (*gitident.Identity, string) {
	id, file := core.HostGitIdentity(ctx, func(ctx context.Context, dir string, args ...string) (string, error) {
		return a.git()(ctx, dir, nil, nil, args...)
	}, dir)
	switch {
	case id == nil:
		return nil, ""
	case file == "":
		return id, "your git configuration"
	}
	return id, tildePath(file)
}

// identityDir is where create and up read the operator's identity: the
// bound folder, else the current one.
func (a *app) identityDir() string {
	if a.pc != nil && a.pc.Dir != "" {
		return a.pc.Dir
	}
	dir, err := a.currentDir()
	if err != nil {
		return ""
	}
	return dir
}

// describeGitIdentity tells, after a sandbox was created, whom its commits
// name (ADR-0021 D7). origin is where the operator's identity was read.
func (a *app) describeGitIdentity(plan *gitident.Plan, origin string) {
	u := a.out()
	if plan == nil || plan.Empty() {
		u.Info("no git identity: the agent asks whom to commit as; give a git-forge profile one with `smith auth set PROFILE --git-name NAME --git-email EMAIL`")
		return
	}
	for _, line := range gitIdentityLines(plan, origin) {
		u.Info(line)
	}
}

// gitIdentityLines renders a plan. When the project's profiles share one
// identity it covers everything and is one line; otherwise the default
// comes with its source, then each host with its profile.
func gitIdentityLines(plan *gitident.Plan, origin string) []string {
	if plan.Default != nil && plan.DefaultSource == gitident.SourceProject {
		src := plural(len(plan.DefaultProfiles), "profile ", "profiles ") + strings.Join(plan.DefaultProfiles, ", ")
		return []string{"git identity: " + plan.Default.String() + " (" + src + ")"}
	}
	var lines []string
	if plan.Default != nil {
		lines = append(lines, "git identity: "+plan.Default.String()+" (from "+origin+")")
	}
	for _, h := range plan.Hosts {
		lines = append(lines, fmt.Sprintf("git identity on %s: %s (profile %s)", h.Host, h.String(), h.Profile))
	}
	return lines
}

// gitIdentityFlags are --git-name and --git-email of a git-forge profile.
type gitIdentityFlags struct {
	name, email string
}

func (f gitIdentityFlags) given() bool { return f.name != "" || f.email != "" }

// gitForgeIdentity decides the identity of a new git-forge profile: from
// the flags, else by asking on a terminal with the operator's own identity
// as the proposal, else none.
func (a *app) gitForgeIdentity(ctx context.Context, alias string, f gitIdentityFlags, fromStdin bool) (*gitident.Identity, error) {
	if f.given() {
		return gitident.New(f.name, f.email)
	}
	if fromStdin || !a.interactive() {
		return nil, nil
	}
	dir, _ := a.currentDir()
	proposal, _ := a.hostGitIdentity(ctx, dir)
	hint := "Name <email>, or none"
	if proposal != nil {
		hint = proposal.String()
	}
	question := "Git identity for commits through " + alias
	for attempt := 0; ; attempt++ {
		a.out().Question(question, hint)
		line, err := a.readLine()
		a.out().Answered()
		if err != nil {
			return nil, ops.New(ops.CategoryPrecondition, "no answer to: "+question).
				WithRemediation("answer on the terminal, or pass --git-name and --git-email")
		}
		switch strings.ToLower(strings.TrimSpace(line)) {
		case "":
			return proposal, nil
		case "none", "-":
			return nil, nil
		}
		id, err := gitident.Parse(line)
		if err == nil || attempt == 2 {
			return id, err
		}
		a.out().Note(ops.Coerce(err).Message + `; write it as Name <email>, or none`)
	}
}

// gitIdentityNote is what add says about a profile without an identity.
func gitIdentityNote(alias string) string {
	return "no git identity: sandboxes use the project's or yours; set one with `smith auth set " + alias + " --git-name NAME --git-email EMAIL`"
}

func (a *app) authSetCommand() *cobra.Command {
	var f gitIdentityFlags
	var clear bool
	var rotation string
	var disableBetas, keepBetas bool
	var signingOn, signingOff bool
	cmd := &cobra.Command{
		Use:   "set ALIAS",
		Short: "Change a profile's settings: the git identity or signing key of a git-forge profile, the rotation of a claude.ai login, the experimental betas of a gateway",
		Long: "--git-name and --git-email set the name and email that commits carry in the repositories whose remote is on the profile's host; --no-git-identity removes them (ADR-0021).\n" +
			"--signing makes an SSH key the profile's sandboxes sign commits and tags with, in repositories whose remote is on the profile's host (a new tag there is a signed tag and takes a message: `git tag NAME -m MESSAGE`; `git tag --no-sign NAME` makes a lightweight one); --no-signing removes it (ADR-0035). A sandbox whose image was built before commit signing does not sign until the image is rebuilt and the sandbox upgraded; `smith inspect NAME` shows the state per host. The daemon never calls a forge: a new key is registered on the account at the next `smith auth import ALIAS`, or by hand on the page the command prints; `smith auth signing-key ALIAS` prints the key again.\n" +
			"Running sandboxes of projects that grant the profile get the change at once; a sandbox's own ~/.gitconfig and a repository's configuration stay above it.\n" +
			"--rotation off keeps a claude.ai login out of account rotation in every project (ADR-0026 D8): it stays usable where it is granted, but rotation never moves an agent onto it; an agent already on it still moves off when it fills. Logins rotate by default.\n" +
			"--disable-experimental-betas makes every launch through a gateway route set CLAUDE_CODE_DISABLE_EXPERIMENTAL_BETAS=1, so Claude Code sends none of its beta fields and headers to the gateway (Bedrock behind a gateway refuses them); --keep-experimental-betas turns them back on. The grants stand: the flag changes what the agent sends, not whom the profile trusts (T-0027).",
		Args: exactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			rot, err := onOffFlag(cmd, "rotation", rotation)
			if err != nil {
				return err
			}
			if signingOn && signingOff {
				return usageError(cmd, fmt.Errorf("--signing and --no-signing exclude each other"))
			}
			if (signingOn || signingOff) && (rot != nil || clear || f.given() || disableBetas || keepBetas) {
				return usageError(cmd, fmt.Errorf("a signing key change goes alone; pass --signing or --no-signing by itself"))
			}
			if signingOn || signingOff {
				return a.authSetSigning(cmd, args[0], signingOn)
			}
			if disableBetas && keepBetas {
				return usageError(cmd, fmt.Errorf("--disable-experimental-betas and --keep-experimental-betas exclude each other"))
			}
			if (disableBetas || keepBetas) && (rot != nil || clear || f.given()) {
				return usageError(cmd, fmt.Errorf("the experimental betas apply to a gateway, --rotation to a claude.ai login and a git identity to a git-forge profile; pass one of them"))
			}
			if disableBetas || keepBetas {
				return a.authSetBetas(cmd, args[0], disableBetas)
			}
			if rot != nil && (clear || f.given()) {
				return usageError(cmd, fmt.Errorf("--rotation applies to a claude.ai login and a git identity to a git-forge profile; pass one of them"))
			}
			if rot != nil {
				return a.authSetRotation(cmd, args[0], *rot)
			}
			if clear == f.given() {
				return ops.New(ops.CategoryInvalidInput, "pass --git-name and --git-email, --no-git-identity, --signing|--no-signing, --rotation on|off, or --disable-experimental-betas|--keep-experimental-betas")
			}
			params := controlapi.AuthSetParams{Alias: args[0], ClearGitIdentity: clear}
			if !clear {
				id, err := gitident.New(f.name, f.email)
				if err != nil {
					return err
				}
				params.GitName, params.GitEmail = id.Name, id.Email
			}
			ctx := cmd.Context()
			cl, err := a.connect(ctx)
			if err != nil {
				return err
			}
			defer cl.close()
			var res controlapi.AuthMutationResult
			done := args[0] + " has no git identity"
			if !clear {
				done = args[0] + " commits as " + params.GitName + " <" + params.GitEmail + ">"
			}
			t := a.out().Begin("updating " + args[0])
			err = cl.call(ctx, controlapi.MethodAuthSet, params, &res, nil, time.Minute)
			if err := t.End(err, done); err != nil {
				return err
			}
			return a.renderMutation("auth_set", res, "")
		},
	}
	cmd.Flags().StringVar(&f.name, "git-name", "", "git-forge: name the commits carry (with --git-email)")
	cmd.Flags().StringVar(&f.email, "git-email", "", "git-forge: email the commits carry (with --git-name)")
	cmd.Flags().BoolVar(&clear, "no-git-identity", false, "git-forge: remove the git identity of the profile")
	cmd.Flags().BoolVar(&signingOn, "signing", false, "git-forge (GitHub, GitLab): make an SSH key the profile's sandboxes sign commits with")
	cmd.Flags().BoolVar(&signingOff, "no-signing", false, "git-forge: remove the profile's commit signing key; running sandboxes stop signing at once")
	cmd.Flags().StringVar(&rotation, "rotation", "", "claude.ai login: on (default) or off, whether account rotation may move an agent onto it")
	cmd.Flags().BoolVar(&disableBetas, "disable-experimental-betas", false, "gateway: every launch sets CLAUDE_CODE_DISABLE_EXPERIMENTAL_BETAS=1 (Bedrock behind a gateway refuses the beta fields)")
	cmd.Flags().BoolVar(&keepBetas, "keep-experimental-betas", false, "gateway: launches send Claude Code's beta fields again (the default)")
	return cmd
}

// authSetBetas turns the experimental betas of a gateway route off or on.
func (a *app) authSetBetas(cmd *cobra.Command, alias string, disable bool) error {
	ctx := cmd.Context()
	cl, err := a.connect(ctx)
	if err != nil {
		return err
	}
	defer cl.close()
	var res controlapi.AuthMutationResult
	done := alias + " keeps Claude Code's experimental betas on"
	if disable {
		done = alias + " turns Claude Code's experimental betas off at every launch"
	}
	t := a.out().Begin("updating " + alias)
	err = cl.call(ctx, controlapi.MethodAuthSet, controlapi.AuthSetParams{Alias: alias, DisableExperimentalBetas: &disable}, &res, nil, time.Minute)
	if err := t.End(err, done); err != nil {
		return err
	}
	return a.renderMutation("auth_set", res, "")
}

// authSetRotation turns a login profile in or out of account rotation.
func (a *app) authSetRotation(cmd *cobra.Command, alias string, on bool) error {
	ctx := cmd.Context()
	cl, err := a.connect(ctx)
	if err != nil {
		return err
	}
	defer cl.close()
	var res controlapi.AuthMutationResult
	done := alias + " takes part in account rotation"
	if !on {
		done = alias + " stays out of account rotation"
	}
	t := a.out().Begin("updating " + alias)
	err = cl.call(ctx, controlapi.MethodAuthSet, controlapi.AuthSetParams{Alias: alias, Rotation: &on}, &res, nil, time.Minute)
	if err := t.End(err, done); err != nil {
		return err
	}
	return a.renderMutation("auth_set", res, "")
}

// gitForgeIdentityPair is the `git identity` line of a git-forge profile.
func gitForgeIdentityPair(spec *auth.GitForgeSpec) [2]string {
	if id := spec.GitIdentity(); id != nil {
		return [2]string{"git identity", id.String()}
	}
	return [2]string{"git identity", "(none: sandboxes use the project's or the operator's)"}
}

// sandboxGitIdentityPairs are the git identity lines of inspect.
func sandboxGitIdentityPairs(plan *gitident.Plan) [][2]string {
	if plan == nil || plan.Empty() {
		return [][2]string{{"git identity", "(none: the agent asks)"}}
	}
	var pairs [][2]string
	for _, l := range gitIdentityLines(plan, "the operator's git configuration at create") {
		key, val, _ := strings.Cut(l, ": ")
		pairs = append(pairs, [2]string{key, val})
	}
	return pairs
}
