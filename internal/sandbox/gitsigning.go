package sandbox

import (
	"bytes"
	"context"
	"strconv"
	"strings"
	"time"

	"github.com/darkodemic/smith/internal/backend"
	"github.com/darkodemic/smith/internal/gitident"
	"github.com/darkodemic/smith/internal/gitsign/keydoc"
	"github.com/darkodemic/smith/internal/store"
)

// Commit signing (ADR-0035 D3). A git-forge profile on GitHub or GitLab may
// carry an SSH signing key. Its private half travels the way the token
// does: staged by the in-image supervisor as container root with the
// document on stdin, one root:dev 0640 file per host on the /run tmpfs.
// The supervisor writes the git configuration that signs with the key next
// to it, and the host's file in the sandbox user's home includes that
// configuration (gitident.Plan.Files).
//
// Signing never stops a start, an unpause or a restage. A key that cannot
// be staged, because the image carries a supervisor from before the
// `git-signing` subcommand or the secret store does not answer, leaves the
// runtime without the key and without the configuration: git then skips
// the include and commits unsigned, as it did before.

// gitSigningRemediation is what the operator does about a runtime whose
// supervisor cannot stage a signing key.
const gitSigningRemediation = "the image must carry a smith-session-init that knows `git-signing stage`; rebuild it and `smith upgrade` the sandbox"

// stageGitSigning stages the signing keys of the hosts in signing and
// returns the entries with their state: SigningSigned when the key is in
// the runtime, SigningNotStaged when it could not be put there, and
// SigningNone for a profile without a key. Without any key it removes
// what an earlier start staged.
func (s *Service) stageGitSigning(ctx context.Context, exec backend.Executor, sess *store.Sandbox, signing []gitident.HostSigning) []gitident.HostSigning {
	out := append([]gitident.HostSigning(nil), signing...)
	var keys []keydoc.Key
	wanted := map[string]bool{}
	if len(out) > 0 && s.auth != nil && s.projects != nil {
		profiles, err := s.projects.GitForgeGrants(ctx, sess.ProjectID)
		if err != nil {
			s.log.Warn("commit signing keys not staged", "sandbox", sess.Name, "error", err.Error())
		}
		byAlias := map[string]*store.AuthProfile{}
		for _, p := range profiles {
			byAlias[p.Alias] = p
		}
		for i := range out {
			h := &out[i]
			if !h.HasKey() {
				h.State = gitident.SigningNone
				continue
			}
			h.State = gitident.SigningNotStaged
			p := byAlias[h.Profile]
			if p == nil {
				continue
			}
			if err := keydoc.ValidHost(h.Host); err != nil {
				s.log.Warn("commit signing key not staged", "sandbox", sess.Name, "profile", h.Profile, "error", err.Error())
				continue
			}
			// The error names the profile and the secret store's reason,
			// never the key.
			private, err := s.auth.SigningPrivateKey(ctx, p)
			if err != nil {
				s.log.Warn("commit signing key is not available", "sandbox", sess.Name, "profile", h.Profile, "host", h.Host, "error", err.Error())
				continue
			}
			if len(private) == 0 {
				continue
			}
			key := keydoc.Key{Host: h.Host, PrivateKey: string(private)}
			if key.Validate() != nil {
				s.log.Warn("commit signing key is not an OpenSSH private key", "sandbox", sess.Name, "profile", h.Profile, "host", h.Host)
				continue
			}
			keys = append(keys, key)
			wanted[h.Host] = true
		}
	}
	if len(keys) == 0 {
		// Nothing to sign with: a key staged earlier in this runtime, for
		// a grant revoked or a key removed since, must not stay behind. A
		// sandbox without a project never had one.
		if sess.ProjectID != "" && s.projects != nil {
			s.unstageGitSigning(ctx, exec)
		}
		return out
	}
	// From here a failure removes what an earlier pass staged: a key that
	// stayed behind would keep signing, under a fingerprint the profile no
	// longer shows.
	doc, err := keydoc.Format(keys)
	if err != nil {
		s.log.Warn("commit signing keys not staged", "sandbox", sess.Name, "error", err.Error())
		s.unstageGitSigning(ctx, exec)
		return out
	}
	res, err := exec.Exec(ctx, backend.Command{
		Argv:    []string{SessionInitPath, "git-signing", "stage", "--gid", strconv.Itoa(s.gitCredentialGID())},
		User:    "root",
		Stdin:   bytes.NewReader(doc),
		Timeout: 30 * time.Second,
	})
	switch {
	case err != nil:
		s.log.Warn("commit signing keys not staged; commits in this sandbox are not signed", "sandbox", sess.Name, "error", err.Error())
		s.unstageGitSigning(ctx, exec)
		return out
	case res.ExitCode != 0:
		s.log.Warn("commit signing keys not staged; commits in this sandbox are not signed", "sandbox", sess.Name,
			"exit", res.ExitCode, "stderr", strings.TrimSpace(string(res.Stderr)), "remediation", gitSigningRemediation)
		s.unstageGitSigning(ctx, exec)
		return out
	}
	for i := range out {
		if wanted[out[i].Host] {
			out[i].State = gitident.SigningSigned
		}
	}
	return out
}

// unstageGitSigning removes the staged keys; failures are not reported
// because a runtime without them is the desired end state either way, and
// a supervisor that does not know the subcommand never staged any.
func (s *Service) unstageGitSigning(ctx context.Context, exec backend.Executor) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer cancel()
	_, _ = exec.Exec(ctx, backend.Command{Argv: []string{SessionInitPath, "git-signing", "unstage"}, User: "root", Timeout: 15 * time.Second})
}

// observeGitSigning fills the state of the signing entries from the
// runtime: whether the sandbox user can read each host's key and the git
// configuration staged with it right now.
// Without a running runtime a profile with a key keeps an empty state: the
// key is staged at the next start.
func (s *Service) observeGitSigning(ctx context.Context, exec backend.Executor, user string, signing []gitident.HostSigning) {
	for i := range signing {
		h := &signing[i]
		switch {
		case !h.HasKey():
			h.State = gitident.SigningNone
		case exec == nil:
			h.State = ""
		case keydoc.ValidHost(h.Host) == nil && sandboxFilesReadable(ctx, exec, user, keydoc.Path(h.Host), keydoc.ConfigPath(h.Host)):
			h.State = gitident.SigningSigned
		default:
			h.State = gitident.SigningNotStaged
		}
	}
}

// agentGitNote is what a launch tells the agent about signing
// (gitident.SigningNote): the hosts whose key and configuration are in the
// runtime at this moment. A change of the profile's key while the agent
// runs reaches git at once and the note at the next launch.
func (s *Service) agentGitNote(ctx context.Context, exec backend.Executor, sess *store.Sandbox, policy Policy) string {
	plan, err := s.gitIdentityPlan(ctx, sess, policy)
	if err != nil {
		s.log.Warn("git signing note not written", "sandbox", sess.Name, "error", err)
		return ""
	}
	s.observeGitSigning(ctx, exec, policy.User, plan.Signing)
	var hosts []string
	for _, h := range plan.Signing {
		if h.State == gitident.SigningSigned {
			hosts = append(hosts, h.Host)
		}
	}
	return gitident.SigningNote(hosts)
}

// sandboxFilesReadable reports whether the sandbox user can read both files.
func sandboxFilesReadable(ctx context.Context, exec backend.Executor, user, first, second string) bool {
	res, err := exec.Exec(ctx, backend.Command{Argv: []string{"/bin/sh", "-c", `[ -r "$1" ] && [ -r "$2" ]`, "sh", first, second}, User: user, Timeout: 15 * time.Second})
	return err == nil && res.ExitCode == 0
}
