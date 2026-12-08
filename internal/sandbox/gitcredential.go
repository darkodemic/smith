package sandbox

import (
	"bytes"
	"context"
	"fmt"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/darkodemic/smith/internal/auth"
	"github.com/darkodemic/smith/internal/backend"
	"github.com/darkodemic/smith/internal/gitforge/credfile"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/sessioninit"
	"github.com/darkodemic/smith/internal/store"
)

// Git credential delivery (ADR-0015 Decision 2, M10a). A sandbox whose
// project holds git-forge grants gets the tokens as a staged tmpfs file in
// the runtime, written by the in-image supervisor as container root with the
// document on stdin: root:dev 0640 under /run/smith-git, the same channel the
// agent's launch document uses. A host bind mount is not an option in
// rootless Docker, where container root is the smith-runtime account and a
// file the sandbox user could read would have to be world-readable on the
// host. Nothing is written on the host outside the secret store, the token
// never enters argv, the container configuration or the journal, and a
// stop takes the tmpfs with it.

// GHBinaryPath is where the image installs the real gh.
const GHBinaryPath = "/usr/local/bin/gh"

// GHShimName is the wrapper on the sandbox user's PATH that hands gh the
// staged token for its own process only.
const GHShimName = "gh"

// gitCredentialGID is the sandbox group that may read the staged file.
func (s *Service) gitCredentialGID() int {
	if tl, ok := s.terminal.(TerminalLauncher); ok && tl.GID > 0 {
		return tl.GID
	}
	return sessioninit.DefaultGID
}

// gitCredentialRecords resolves the git-forge grants of a sandbox's project
// into credential records, one per host. Two grants for the same host are
// refused: the helper answers by host and could not tell them apart.
func (s *Service) gitCredentialRecords(ctx context.Context, sess *store.Sandbox) ([]credfile.Record, []string, error) {
	if s.auth == nil || s.projects == nil || sess.ProjectID == "" {
		return nil, nil, nil
	}
	profiles, err := s.projects.GitForgeGrants(ctx, sess.ProjectID)
	if err != nil {
		return nil, nil, err
	}
	var records []credfile.Record
	var aliases []string
	byHost := map[string]string{}
	for _, p := range profiles {
		spec, err := s.auth.GitForgeOf(ctx, p)
		if err != nil {
			return nil, nil, err
		}
		if other, dup := byHost[spec.Host]; dup {
			return nil, nil, ops.Newf(ops.CategoryConflict, "git-forge profiles %s and %s are both granted to the project for host %s; the credential helper answers by host and cannot pick", other, p.Alias, spec.Host).
				WithRemediation("revoke one of them with `smith project auth revoke PROJECT PROFILE`")
		}
		byHost[spec.Host] = p.Alias
		secret, err := s.auth.Secrets().Resolve(ctx, p.SecretRef, p.SecretGeneration)
		if err != nil {
			return nil, nil, ops.Wrap(ops.CategoryPrecondition, err, "credential of git-forge profile "+p.Alias+" is not available").WithCode(auth.CodeSecretUnavailable).
				WithRemediation("import the token again with `smith auth import " + p.Alias + "`")
		}
		records = append(records, credfile.Record{Host: spec.Host, Username: spec.Username, Password: string(secret.Bytes()), ExpiresAt: spec.ExpiresAt})
		aliases = append(aliases, p.Alias)
	}
	return records, aliases, nil
}

// stageGitCredential writes the sandbox's git credential into the running
// runtime, or removes a stale one when the project holds no git-forge
// grant. It runs after the runtime is ready and before anything clones or
// the agent starts, and again on every rotation.
func (s *Service) stageGitCredential(ctx context.Context, exec backend.Executor, sess *store.Sandbox) ([]string, error) {
	records, aliases, err := s.gitCredentialRecords(ctx, sess)
	if err != nil {
		return nil, err
	}
	if len(records) == 0 {
		if sess.ProjectID != "" && s.projects != nil {
			// A grant may have been revoked while the sandbox ran; the
			// supervisor treats a missing file as success.
			s.unstageGitCredential(ctx, exec)
		}
		return nil, nil
	}
	doc := credfile.Format(records)
	res, err := exec.Exec(ctx, backend.Command{
		Argv:    []string{SessionInitPath, "git-credential", "stage", "--gid", strconv.Itoa(s.gitCredentialGID())},
		User:    "root",
		Stdin:   bytes.NewReader(doc),
		Timeout: 30 * time.Second,
	})
	if err != nil {
		return nil, ops.Wrap(ops.CategoryBackend, err, "cannot stage the git credential in the runtime: "+err.Error())
	}
	if res.ExitCode != 0 {
		return nil, ops.Newf(ops.CategoryBackend, "staging the git credential failed (exit %d): %s", res.ExitCode, strings.TrimSpace(string(res.Stderr))).
			WithRemediation("the image must carry a smith-session-init that knows `git-credential stage`; rebuild it and `smith upgrade` the sandbox")
	}
	return aliases, nil
}

// unstageGitCredential removes the staged file; failures are not reported
// because a runtime without the file is the desired end state either way.
func (s *Service) unstageGitCredential(ctx context.Context, exec backend.Executor) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer cancel()
	_, _ = exec.Exec(ctx, backend.Command{Argv: []string{SessionInitPath, "git-credential", "unstage"}, User: "root", Timeout: 15 * time.Second})
}

// ghShimScript is the wrapper written to ~/.local/bin/gh. It reads the
// staged credential, picks the github.com record (or the only record) and
// execs the real gh with GH_TOKEN set for that process alone; a self-hosted
// host also gets GH_HOST. Without a credential file it execs gh unchanged.
// The token is never put in the launch environment of the agent: that
// environment is fixed for the life of the process and inherited by every
// subprocess, while this shim reads the current file on every call, so a
// rotated token reaches gh without a restart.
func ghShimScript(realGH, credFile string) []byte {
	return []byte("#!/bin/sh\n" +
		"# Written by smithd (ADR-0015). Runs the real gh with the token Smith\n" +
		"# staged for this sandbox, exported only into gh's own environment.\n" +
		"f=\"" + credFile + "\"\n" +
		"real=\"" + realGH + "\"\n" +
		"if [ ! -r \"$f\" ]; then\n" +
		"  exec \"$real\" \"$@\"\n" +
		"fi\n" +
		"host=\"\"; tok=\"\"; sel_host=\"\"; sel_tok=\"\"; n=0\n" +
		"flush() {\n" +
		"  if [ -n \"$host\" ] && [ -n \"$tok\" ]; then\n" +
		"    n=$((n+1))\n" +
		"    if [ \"$host\" = \"github.com\" ] || [ -z \"$sel_host\" ]; then\n" +
		"      sel_host=\"$host\"; sel_tok=\"$tok\"\n" +
		"    fi\n" +
		"  fi\n" +
		"  host=\"\"; tok=\"\"\n" +
		"}\n" +
		"while IFS= read -r line || [ -n \"$line\" ]; do\n" +
		"  case \"$line\" in\n" +
		"    host=*) host=\"${line#host=}\" ;;\n" +
		"    password=*) tok=\"${line#password=}\" ;;\n" +
		"    \"\") flush ;;\n" +
		"  esac\n" +
		"done < \"$f\"\n" +
		"flush\n" +
		"# Several records and none for github.com: gh cannot know which one.\n" +
		"if [ \"$n\" -gt 1 ] && [ \"$sel_host\" != \"github.com\" ]; then\n" +
		"  exec \"$real\" \"$@\"\n" +
		"fi\n" +
		"if [ -z \"$sel_tok\" ]; then\n" +
		"  exec \"$real\" \"$@\"\n" +
		"fi\n" +
		"if [ \"$sel_host\" = \"github.com\" ]; then\n" +
		"  GH_TOKEN=\"$sel_tok\" exec \"$real\" \"$@\"\n" +
		"fi\n" +
		"GH_TOKEN=\"$sel_tok\" GH_HOST=\"$sel_host\" exec \"$real\" \"$@\"\n")
}

// writeGHShim puts the gh wrapper on the sandbox user's PATH. Like the
// smith-agent helper it is written from the host on every start, so it
// never lags behind the daemon and needs no image rebuild.
func writeGHShim(ctx context.Context, exec backend.Executor, user, home string) error {
	if home == "" {
		return nil
	}
	target := path.Join(home, ".local", "bin", GHShimName)
	if err := writeSandboxFile(ctx, exec, user, target, ghShimScript(GHBinaryPath, credfile.DefaultPath)); err != nil {
		return err
	}
	res, err := exec.Exec(ctx, backend.Command{Argv: []string{"/bin/chmod", "0755", target}, User: user, Timeout: 15 * time.Second})
	if err != nil {
		return ops.Wrap(ops.CategoryBackend, err, "cannot make "+target+" executable")
	}
	if res.ExitCode != 0 {
		return ops.Newf(ops.CategoryBackend, "chmod %s exited %d: %s", target, res.ExitCode, strings.TrimSpace(string(res.Stderr)))
	}
	return nil
}

// RestageResult reports a re-staging pass over running sandboxes.
type RestageResult struct {
	Sandboxes []string `json:"sandboxes,omitempty"`
	Errors    []string `json:"errors,omitempty"`
}

// RestageGitCredentials rewrites the staged git credential of every running
// sandbox whose project grants the profile: after `auth import` the rotated
// token arrives without a restart, after disable or remove the file is
// rewritten without that profile (or removed). Each sandbox is its own
// journalled operation under the sandbox lock; a failure on one sandbox does
// not stop the others and is reported by name.
//
// alsoProjects names projects whose sandboxes are restaged whether or not
// they grant the profile now. A revoke passes its project: the grant is
// gone by the time this runs, and the sandboxes that held the token and the
// signing key are exactly the ones that must lose them.
func (s *Service) RestageGitCredentials(ctx context.Context, oc OpContext, profileID string, alsoProjects ...string) (*RestageResult, error) {
	out := &RestageResult{}
	projectIDs, err := s.store.ProjectsGrantingProfile(ctx, profileID)
	if err != nil {
		return nil, err
	}
	projectIDs = append(projectIDs, alsoProjects...)
	if len(projectIDs) == 0 {
		return out, nil
	}
	wanted := map[string]bool{}
	for _, id := range projectIDs {
		wanted[id] = true
	}
	sandboxes, err := s.store.ListSandboxes(ctx)
	if err != nil {
		return nil, err
	}
	for _, sess := range sandboxes {
		if !wanted[sess.ProjectID] {
			continue
		}
		if RuntimeState(sess.ObservedRuntimeState) == RuntimePaused {
			// Frozen: nothing can be written into it now. Unpause re-stages
			// the credential, and the operator is told rather than left
			// to believe the rotation reached every sandbox.
			out.Errors = append(out.Errors, fmt.Sprintf("sandbox %s is paused; it receives the credential when it is unpaused", sess.Name))
			continue
		}
		if RuntimeState(sess.ObservedRuntimeState) != RuntimeRunning {
			continue
		}
		// One operation per sandbox; the caller's idempotency key belongs
		// to the auth mutation and must not collapse these into one.
		soc := OpContext{Principal: oc.Principal, Deadline: oc.Deadline}
		var aliases []string
		err := s.run(ctx, soc, "git-credential-restage", sess.ID, map[string]any{"profile_id": profileID}, &aliases, func(ctx context.Context, op *store.Operation) (any, error) {
			sess, err := s.store.GetSandbox(ctx, sess.ID)
			if err != nil {
				return nil, err
			}
			ref, err := s.recordedRuntime(ctx, sess, "running")
			if err != nil {
				return nil, err
			}
			exec := s.backend.Executor(ref)
			aliases, err := s.stageGitCredential(ctx, exec, sess)
			if err != nil {
				return nil, err
			}
			// The profile's git identity may have changed with it
			// (ADR-0021 D2); the file is rewritten in the same pass.
			policy, err := s.loadPolicy(sess)
			if err != nil {
				return nil, err
			}
			if err := s.applyGitIdentity(ctx, exec, sess, policy); err != nil {
				return nil, err
			}
			if aliases == nil {
				aliases = []string{}
			}
			return aliases, nil
		})
		if err != nil {
			out.Errors = append(out.Errors, sess.Name+": "+ops.Coerce(err).Message)
			continue
		}
		out.Sandboxes = append(out.Sandboxes, sess.Name)
	}
	return out, nil
}
