package client

import (
	"context"
	"fmt"
	"strings"

	"github.com/darkodemic/smith/internal/gitforge"
	"github.com/darkodemic/smith/internal/ops"
)

// RenewForgePlan is the plan for a new token of an existing git-forge
// profile: the forge's token page rebuilt from what the profile stores,
// so that the replacement reaches what the first token reached. days is
// the lifetime of the new token, zero for the default.
//
// A signing key that Smith has not registered gets its chance with the
// new token: the plan then asks for the account permission, when the
// person owns the token, and Signing says that a registration is due.
func RenewForgePlan(ctx context.Context, api ForgeAPI, prof *AuthProfile, days int) (*ForgePlan, error) {
	spec := prof.GitForge
	if prof.Type != TypeGitForge || spec == nil {
		return nil, ops.Newf(ops.CategoryInvalidInput, "auth profile %s is not a git-forge profile; it has no forge token to renew", prof.Alias)
	}
	list, err := gitforge.ParseRepoStrings(spec.Repos)
	if err != nil {
		return nil, ops.Wrap(ops.CategoryInternal, err, "the repository list the profile stores is invalid")
	}
	if days == 0 {
		days = gitforge.DefaultExpiryDays
	}
	if days < 1 || days > gitforge.MaxExpiryDays {
		return nil, ops.Newf(ops.CategoryInvalidInput, "a token lifetime of %d days is out of range; forges accept 1 to %d days", days, gitforge.MaxExpiryDays)
	}
	p := &ForgePlan{Alias: prof.Alias, Host: spec.Host, Forge: spec.Forge, Username: spec.Username, Owner: spec.Owner, Repos: list, Days: days,
		Permissions: append([]string{}, spec.Permissions...)}
	if k := spec.Signing; k != nil && k.KeyID == "" {
		p.Signing = true
		if spec.Forge == gitforge.ForgeGitHub && spec.Owner != "" {
			org, err := api.OwnerIsOrg(ctx, spec.Host, spec.Owner)
			if err != nil {
				p.OwnerNote = ownerNote(spec.Owner, err)
				p.Notes = append(p.Notes, p.OwnerNote)
				org = true
			}
			p.OwnerIsOrg = org
		}
		if spec.Forge == gitforge.ForgeGitHub && !p.OwnerIsOrg {
			p.Permissions = gitforge.WithSigningPermission(spec.Forge, p.Permissions)
			p.Notes = append(p.Notes, "SSH signing keys is set to write: the new token registers the profile's commit signing key on your account")
		}
	}
	switch spec.Forge {
	case gitforge.ForgeGitHub:
		p.URL = gitforge.GitHubTemplateURL(spec.Host, prof.Alias, spec.Owner, list, days, p.Permissions)
		if len(list) > 0 {
			p.Instruction = "Create the replacement token on the page and tick " + reposOrAll(list) + "."
		} else {
			p.Instruction = "Create the replacement token on the page. The profile has no repository list; the form defaults to \"All repositories\" of the account."
		}
	case gitforge.ForgeGitLab:
		p.URL = gitforge.GitLabTemplateURL(spec.Host, prof.Alias, list)
		p.Instruction = "Create the replacement token on the page with the scopes " + strings.Join(gitforge.GitLabScopes, ", ") + "."
	default:
		p.Instruction = fmt.Sprintf("Create a replacement token on %s for the user %q with push access to %s.", spec.Host, spec.Username, reposOrAll(list))
	}
	if len(list) == 0 {
		p.Notes = append(p.Notes, noReposNote(spec.Forge))
	}
	return p, nil
}
