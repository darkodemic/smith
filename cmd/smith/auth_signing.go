package main

import (
	"context"
	"fmt"
	"time"

	"github.com/spf13/cobra"

	"github.com/darkodemic/smith/internal/auth"
	core "github.com/darkodemic/smith/internal/client"
	"github.com/darkodemic/smith/internal/cliout"
	"github.com/darkodemic/smith/internal/cliout/ui"
	"github.com/darkodemic/smith/internal/controlapi"
	"github.com/darkodemic/smith/internal/gitforge"
	"github.com/darkodemic/smith/internal/ops"
)

// Commit signing key of a git-forge profile (ADR-0035). smithd makes the
// key when the profile is stored; the CLI, which holds the token at add
// and import time, registers the public key on the forge account when the
// token may, and records that with the daemon. Where the token cannot
// register (a GitHub token owned by an organisation, a token requested
// without the account permission), the operator adds the key once by
// hand on the account page the command prints.

// registerSigningKey registers the profile's key with the token in hand,
// as one step that waits on the forge, and records the registration; the
// client core does both (core.RegisterForgeKey). Any outcome short of a
// registration ends in the manual step: the key exists and commits sign
// with it; "Verified" on the forge waits for the key to be on the account.
func (a *app) registerSigningKey(ctx context.Context, cl *client, p *core.ForgePlan, token string, k *auth.SigningKey) {
	u := a.out()
	// The step is shown only when the forge is asked at all.
	asks := gitforge.CanRegisterSigningKey(p.Forge, p.OwnerIsOrg, p.Permissions)
	var t *ui.Task
	if asks {
		t = u.Begin("registering the signing key on " + p.Host)
	}
	out := core.RegisterForgeKey(ctx, cl.Session, newGitForgeVerifier(), p, token, &core.ForgeSigningKey{PublicKey: k.PublicKey, Fingerprint: k.Fingerprint})
	switch {
	case !asks:
		u.Note(out.Text)
	case out.Registered:
		t.Done(out.Text)
	default:
		t.Warn(out.Text)
	}
	if out.ManualStep != "" {
		a.manualSigningStep(p.Forge, p.Host, k)
	}
}

// manualSigningStep tells the operator where to add the key by hand.
func (a *app) manualSigningStep(forge, host string, k *auth.SigningKey) {
	u := a.out()
	switch forge {
	case gitforge.ForgeGitHub:
		u.Instruction("add it once on this page as a Signing Key, so that the sandbox's commits show as verified", gitforge.SigningKeyURL(forge, host))
	case gitforge.ForgeGitLab:
		u.Instruction("add it once on this page with usage type Signing, so that the sandbox's commits show as verified", gitforge.SigningKeyURL(forge, host))
	default:
		u.Instruction("add it to the account the token belongs to, as a signing key", "")
	}
	u.Detail(k.PublicKey)
}

// authSetSigning makes or removes the signing key of a profile. The CLI
// has no token here, so a new key is registered by hand or at the next
// `auth import`.
func (a *app) authSetSigning(cmd *cobra.Command, alias string, on bool) error {
	ctx := cmd.Context()
	cl, err := a.connect(ctx)
	if err != nil {
		return err
	}
	defer cl.close()
	var res controlapi.AuthMutationResult
	done := alias + " no longer signs commits"
	t := a.out().Begin("updating " + alias)
	err = cl.call(ctx, controlapi.MethodAuthSet, controlapi.AuthSetParams{Alias: alias, Signing: &on}, &res, nil, time.Minute)
	view, _ := jsonRoundTrip[auth.View](res.Profile)
	if on && err == nil && view.GitForge != nil && view.GitForge.Signing != nil {
		done = alias + " signs commits with SSH key " + view.GitForge.Signing.Fingerprint
	}
	if err := t.End(err, done); err != nil {
		return err
	}
	if !a.json && view.GitForge != nil {
		if on && view.GitForge.Signing != nil {
			a.out().Info("the key is registered at the next `smith auth import " + alias + "` when the token may, or by hand now:")
			a.manualSigningStep(view.GitForge.Forge, view.GitForge.Host, view.GitForge.Signing)
		} else if !on && gitforge.SigningKeyURL(view.GitForge.Forge, view.GitForge.Host) != "" {
			a.out().Info("remove the old key from the account at " + gitforge.SigningKeyURL(view.GitForge.Forge, view.GitForge.Host) + " if it was added there")
		}
	}
	return a.renderMutation("auth_set", res, "")
}

// authSigningKeyCommand prints the public key, for adding it by hand.
func (a *app) authSigningKeyCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "signing-key ALIAS",
		Short: "Print the public commit signing key of a git-forge profile, to add it to the forge account by hand",
		Long: "The public key line goes to stdout, nothing else, so it can be piped or pasted into the account's SSH key page (GitHub: key type Signing Key; GitLab: usage type Signing). " +
			"A profile gets its key at `smith auth add` or with `smith auth set ALIAS --signing`; `smith auth check ALIAS` says whether Smith registered it (ADR-0035).",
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
			if view.GitForge == nil {
				return ops.Newf(ops.CategoryInvalidInput, "auth profile %s is a %s profile; a signing key belongs to git-forge profiles", args[0], view.Kind)
			}
			k := view.GitForge.Signing
			if k == nil {
				return ops.Newf(ops.CategoryNotFound, "auth profile %s has no signing key", args[0]).
					WithRemediation("make one with `smith auth set " + args[0] + " --signing`")
			}
			if a.json {
				return cliout.WriteJSON(a.stdout, "auth_signing_key", k)
			}
			_, err = fmt.Fprintln(a.stdout, k.PublicKey)
			return err
		},
	}
}

// gitForgeSigningPair is the `signing key` line of inspect for a profile
// on a forge that supports signing keys.
func gitForgeSigningPair(spec *auth.GitForgeSpec) [2]string {
	k := spec.Signing
	switch {
	case k == nil:
		return [2]string{"signing key", "(none: commits from sandboxes are not signed)"}
	case k.Registered():
		return [2]string{"signing key", fmt.Sprintf("SSH ed25519 %s (registered on %s %s)", k.Fingerprint, spec.Host, k.RegisteredAt.Format("2006-01-02"))}
	default:
		return [2]string{"signing key", fmt.Sprintf("SSH ed25519 %s (registration not recorded: add it at %s)", k.Fingerprint, gitforge.SigningKeyURL(spec.Forge, spec.Host))}
	}
}
