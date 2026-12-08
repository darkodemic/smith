package sandbox

import (
	"context"
	"path"

	"github.com/darkodemic/smith/internal/backend"
	"github.com/darkodemic/smith/internal/gitforge"
	"github.com/darkodemic/smith/internal/gitident"
	"github.com/darkodemic/smith/internal/store"
)

// Git identity (ADR-0021). Every git-forge profile of the project that
// carries an identity gives it to the repositories with a remote on its
// host; the identity those profiles share, or else the operator's own
// identity from the create request, is the default for every other
// repository. smithd writes this as the sandbox user's XDG global git
// configuration on every start, before anything clones or the agent starts,
// the same way it writes the gh shim: no image change, nothing on the host.
// ~/.gitconfig and a repository's own configuration stay above it.

// gitIdentityPlan decides the identity of a sandbox from its project's
// git-forge grants and the identity recorded in its policy, and lists
// commit signing for every granted host whose forge supports it (ADR-0035),
// without a state: the caller stages the keys or observes the runtime.
func (s *Service) gitIdentityPlan(ctx context.Context, sess *store.Sandbox, policy Policy) (gitident.Plan, error) {
	var hosts []gitident.HostIdentity
	var signing []gitident.HostSigning
	seen := map[string]bool{}
	if s.auth != nil && s.projects != nil && sess.ProjectID != "" {
		profiles, err := s.projects.GitForgeGrants(ctx, sess.ProjectID)
		if err != nil {
			return gitident.Plan{}, err
		}
		for _, p := range profiles {
			spec, err := s.auth.GitForgeOf(ctx, p)
			if err != nil {
				return gitident.Plan{}, err
			}
			if id := spec.GitIdentity(); id != nil {
				hosts = append(hosts, gitident.HostIdentity{Host: spec.Host, Profile: p.Alias, Identity: *id})
			}
			// Two grants for one host are refused when the credential is
			// staged; here the first one stands so that a view still renders.
			if !gitforge.SigningSupported(spec.Forge) || seen[spec.Host] {
				continue
			}
			seen[spec.Host] = true
			hs := gitident.HostSigning{Host: spec.Host, Profile: p.Alias}
			if k := spec.Signing; k != nil {
				hs.Fingerprint, hs.PublicKey = k.Fingerprint, k.PublicKey
			}
			signing = append(signing, hs)
		}
	}
	return gitident.Decide(hosts, policy.GitIdentity).WithSigning(signing), nil
}

// writeGitIdentity writes the plan into the sandbox user's home. A plan
// without any identity still rewrites the file, so an identity removed
// since the last start disappears. ~/.gitconfig is created when missing:
// `git config --global` writes the XDG file when ~/.gitconfig does not
// exist, and the next start would overwrite what the agent stored there.
func writeGitIdentity(ctx context.Context, exec backend.Executor, user, home string, plan gitident.Plan) error {
	if home == "" {
		return nil
	}
	dir := path.Join(home, ".config", "git")
	config, hosts := plan.Files()
	for rel, data := range hosts {
		if err := writeSandboxFile(ctx, exec, user, path.Join(dir, rel), data); err != nil {
			return err
		}
	}
	if err := writeSandboxFile(ctx, exec, user, path.Join(dir, gitident.ConfigFile), config); err != nil {
		return err
	}
	return writeSandboxFileIfAbsent(ctx, exec, user, path.Join(home, ".gitconfig"), []byte(gitident.UserFileComment))
}

// applyGitIdentity decides and writes the identity of a running sandbox.
// The signing keys are staged first, and the configuration signs only with
// the keys that arrived.
func (s *Service) applyGitIdentity(ctx context.Context, exec backend.Executor, sess *store.Sandbox, policy Policy) error {
	plan, err := s.gitIdentityPlan(ctx, sess, policy)
	if err != nil {
		return err
	}
	plan.Signing = s.stageGitSigning(ctx, exec, sess, plan.Signing)
	return writeGitIdentity(ctx, exec, policy.User, policy.Home, plan)
}
