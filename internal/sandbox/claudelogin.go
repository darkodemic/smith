package sandbox

import (
	"bytes"
	"context"
	"encoding/json"
	"path"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/darkodemic/smith/internal/agent"
	"github.com/darkodemic/smith/internal/auth"
	"github.com/darkodemic/smith/internal/backend"
	"github.com/darkodemic/smith/internal/claudeoauth"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/store"
)

// A claude.ai login reaches the agent as two files in its configuration
// root (ADR-0026 D4): the credentials file with the access token and
// without the refresh token, and the account block in the config file.
// smithd rewrites the credentials file in every sandbox that runs with the
// login right after each refresh, because a refresh revokes the previous
// access token at once (spike S3).

// writePrivateFileScript writes stdin to the target given as $1 like
// writeFileScript, but readable by the sandbox user alone: the credentials
// file must not be replaceable or readable by another uid in the container
// (ADR-0026 D4, finding #91).
const writePrivateFileScript = `set -e; umask 077; t="$1"; d=$(dirname "$t"); mkdir -p "$d"; if [ -L "$t" ] || [ -L "$d" ]; then echo "refusing symlinked config target" >&2; exit 3; fi; cat > "$t.smith-tmp"; mv -f "$t.smith-tmp" "$t"`

// readFileScript prints the target given as $1, or exits 4 when it does not
// exist; it refuses a symlink like the writers do.
const readFileScript = `t="$1"; if [ -L "$t" ]; then echo "refusing symlinked config target" >&2; exit 3; fi; [ -e "$t" ] || exit 4; cat "$t"`

// setAccountScript sets the oauthAccount key of the JSON config file given
// as $1 to the document on stdin, or creates the file with that key alone;
// every other key stays as the agent wrote it. The merge runs in the
// container with jq (part of the interactive image, the only profile that
// takes a managed credential), so the file never has to pass through
// smithd: Claude Code's .claude.json grows with its project history. A file
// that is not JSON stops the write and stays as it is.
const setAccountScript = `set -e; umask 077; t="$1"; d=$(dirname "$t"); mkdir -p "$d"
if [ -L "$t" ] || [ -L "$d" ]; then echo "refusing symlinked config target" >&2; exit 3; fi
trap 'rm -f "$t.smith-tmp"' EXIT
if [ -s "$t" ]; then jq --slurpfile a /dev/stdin '.oauthAccount = $a[0]' "$t" > "$t.smith-tmp"
else jq -n --slurpfile a /dev/stdin '{oauthAccount: $a[0]}' > "$t.smith-tmp"; fi
mv -f "$t.smith-tmp" "$t"`

// clearAccountScript removes the oauthAccount key from the JSON config file
// given as $1 when it is there, and changes nothing otherwise.
const clearAccountScript = `t="$1"; if [ -L "$t" ]; then echo "refusing symlinked config target" >&2; exit 3; fi
[ -s "$t" ] || exit 0
jq -e 'has("oauthAccount")' "$t" >/dev/null 2>&1 || exit 0
set -e; umask 077; trap 'rm -f "$t.smith-tmp"' EXIT
jq 'del(.oauthAccount)' "$t" > "$t.smith-tmp"; mv -f "$t.smith-tmp" "$t"`

// loginDeliveryTimeout bounds one sandbox's delivery.
const loginDeliveryTimeout = 20 * time.Second

func writePrivateSandboxFile(ctx context.Context, exec backend.Executor, user, target string, content []byte) error {
	if !path.IsAbs(target) || strings.Contains(target, "..") {
		return ops.New(ops.CategoryInternal, "credential target path is not absolute and clean: "+target)
	}
	res, err := exec.Exec(ctx, backend.Command{Argv: []string{"/bin/sh", "-c", writePrivateFileScript, "sh", target}, User: user, Stdin: bytes.NewReader(content), Timeout: 30 * time.Second})
	if err != nil {
		return ops.Wrap(ops.CategoryBackend, err, "cannot write "+target)
	}
	if res.ExitCode != 0 {
		return ops.Newf(ops.CategoryBackend, "writing %s failed (exit %d): %s", target, res.ExitCode, strings.TrimSpace(string(res.Stderr)))
	}
	return nil
}

// readPrivateSandboxFile reads a file as the sandbox user, refusing a
// symlink like the writers do; ok is false when it does not exist.
func readPrivateSandboxFile(ctx context.Context, exec backend.Executor, user, target string) ([]byte, bool, error) {
	res, err := exec.Exec(ctx, backend.Command{Argv: []string{"/bin/sh", "-c", readFileScript, "sh", target}, User: user, Timeout: 30 * time.Second})
	if err != nil {
		return nil, false, ops.Wrap(ops.CategoryBackend, err, "cannot read "+target)
	}
	switch res.ExitCode {
	case 0:
	case 4:
		return nil, false, nil
	default:
		return nil, false, ops.Newf(ops.CategoryBackend, "reading %s failed (exit %d): %s", target, res.ExitCode, strings.TrimSpace(string(res.Stderr)))
	}
	return res.Stdout, true, nil
}

// writeLoginFiles puts a login into a sandbox before the agent starts: the
// credentials file and the account block, which gives Claude Code the plan
// and the full model list (spike S1).
func writeLoginFiles(ctx context.Context, exec backend.Executor, user, credPath, configPath string, cred *claudeoauth.Credential) error {
	creds, err := cred.SandboxCredentials()
	if err != nil {
		return err
	}
	if err := writePrivateSandboxFile(ctx, exec, user, credPath, creds); err != nil {
		return err
	}
	return setAccountBlock(ctx, exec, user, configPath, cred.Account)
}

// removeSandboxFile deletes a credential file as the sandbox user; a file
// that is not there is fine.
func removeSandboxFile(ctx context.Context, exec backend.Executor, user, target string) error {
	if !path.IsAbs(target) || strings.Contains(target, "..") {
		return ops.New(ops.CategoryInternal, "credential target path is not absolute and clean: "+target)
	}
	res, err := exec.Exec(ctx, backend.Command{Argv: []string{"/bin/rm", "-f", target}, User: user, Timeout: 15 * time.Second})
	if err != nil {
		return ops.Wrap(ops.CategoryBackend, err, "cannot remove "+target)
	}
	if res.ExitCode != 0 {
		return ops.Newf(ops.CategoryBackend, "removing %s exited %d", target, res.ExitCode)
	}
	return nil
}

// clearLoginFiles takes a login out of a sandbox whose agent now runs with
// another credential, so that Claude Code neither reads a revoked access
// token nor shows the account of a profile the sandbox no longer uses.
func clearLoginFiles(ctx context.Context, exec backend.Executor, user, credPath, configPath string) error {
	res, err := exec.Exec(ctx, backend.Command{Argv: []string{"/bin/rm", "-f", credPath}, User: user, Timeout: 15 * time.Second})
	if err != nil {
		return ops.Wrap(ops.CategoryBackend, err, "cannot remove "+credPath)
	}
	if res.ExitCode != 0 {
		return ops.Newf(ops.CategoryBackend, "removing %s exited %d", credPath, res.ExitCode)
	}
	return setAccountBlock(ctx, exec, user, configPath, nil)
}

// setAccountBlock writes the account block into the agent's config file, or
// takes it out when account is nil.
func setAccountBlock(ctx context.Context, exec backend.Executor, user, configPath string, account json.RawMessage) error {
	if !path.IsAbs(configPath) || strings.Contains(configPath, "..") {
		return ops.New(ops.CategoryInternal, "config target path is not absolute and clean: "+configPath)
	}
	cmd := backend.Command{Argv: []string{"/bin/sh", "-c", clearAccountScript, "sh", configPath}, User: user, Timeout: 30 * time.Second}
	if account != nil {
		cmd.Argv[2], cmd.Stdin = setAccountScript, bytes.NewReader(account)
	}
	res, err := exec.Exec(ctx, cmd)
	if err != nil {
		return ops.Wrap(ops.CategoryBackend, err, "cannot update "+configPath)
	}
	if res.ExitCode != 0 {
		return ops.Newf(ops.CategoryBackend, "updating the account block in %s failed (exit %d): %s", configPath, res.ExitCode, strings.TrimSpace(string(res.Stderr)))
	}
	return nil
}

// prepareLaunchLogin writes the login of the launching sandbox, refreshed
// first when its access token is about to end, and records which
// generation the agent starts with. The profile's login lock is held, so
// no refresh replaces the token in between.
func (s *Service) prepareLaunchLogin(ctx context.Context, exec backend.Executor, ad agent.Adapter, user string, spec agent.Spec, prep *authPrep) error {
	lc, ok := ad.(agent.LoginConsumer)
	if !ok {
		return ops.Newf(ops.CategoryUnsupported, "%s does not take a claude.ai login", ad.Name()).WithCode(auth.CodeProviderUnsupp)
	}
	credPath, configPath := lc.LoginFiles(spec)
	return s.auth.UseLogin(ctx, prep.binding.Profile.ID, auth.LoginRefreshAhead, func(cred *claudeoauth.Credential, gen int) error {
		if err := writeLoginFiles(ctx, exec, user, credPath, configPath, cred); err != nil {
			return err
		}
		prep.execution.SecretGeneration = gen
		prep.execution.UpdatedAt = s.now()
		return s.store.SetExecutionGeneration(ctx, prep.execution.ID, gen, prep.execution.UpdatedAt)
	})
}

// loginTarget is one running agent that holds a login.
type loginTarget struct {
	name       string
	exec       backend.Executor
	user       string
	credPath   string
	execution  *store.AgentExecution
	configPath string
}

// loginTargets finds the running agents of a profile's login, or of every
// login with an empty id.
func (s *Service) loginTargets(ctx context.Context, profileID string) ([]loginTarget, error) {
	execs, err := s.store.ActiveLoginExecutions(ctx, profileID)
	if err != nil {
		return nil, err
	}
	var out []loginTarget
	for _, e := range execs {
		sess, err := s.store.GetSandbox(ctx, e.SandboxID)
		if err != nil || RuntimeState(sess.ObservedRuntimeState) != RuntimeRunning {
			continue
		}
		ab, err := s.store.GetAgentBinding(ctx, sess.ID)
		if err != nil {
			continue
		}
		lc, ok := s.adapters[ab.Adapter].(agent.LoginConsumer)
		if !ok {
			continue
		}
		run, err := s.latestRun(ctx, sess.ID)
		if err != nil {
			continue
		}
		ref, ok := runtimeRef(sess, run)
		if !ok {
			continue
		}
		policy, err := s.loadPolicy(sess)
		if err != nil {
			continue
		}
		credPath, configPath := lc.LoginFiles(agent.Spec{SandboxID: sess.ID, Home: policy.Home, Workspace: policy.Workspace})
		out = append(out, loginTarget{name: sess.Name, exec: s.backend.Executor(ref), user: policy.User, credPath: credPath, configPath: configPath, execution: e})
	}
	return out, nil
}

// DeliverLogin writes a refreshed or newly imported login into every
// sandbox whose agent runs with it, in parallel: the previous access token
// stopped working with the refresh. The auth service calls it under the
// profile's login lock (auth.Service.LoginRefreshed). A sandbox that
// cannot be reached now gets the token from CheckLoginDeliveries or at its
// next start.
func (s *Service) DeliverLogin(ctx context.Context, profileID string, cred *claudeoauth.Credential, gen int) {
	targets, err := s.loginTargets(ctx, profileID)
	if err != nil {
		s.log.Warn("cannot list the sandboxes of a refreshed login", "profile", profileID, "error", err)
		return
	}
	creds, err := cred.SandboxCredentials()
	if err != nil {
		s.log.Warn("cannot encode a refreshed login", "profile", profileID, "error", err)
		return
	}
	var wg sync.WaitGroup
	for _, t := range targets {
		wg.Add(1)
		go func() {
			defer wg.Done()
			dctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), loginDeliveryTimeout)
			defer cancel()
			start := s.now()
			if err := writePrivateSandboxFile(dctx, t.exec, t.user, t.credPath, creds); err != nil {
				s.log.Warn("login delivery failed", "sandbox", t.name, "profile", profileID, "error", err)
				return
			}
			s.recordDelivery(dctx, t.execution, gen)
			s.log.Info("login delivered", "sandbox", t.name, "profile", profileID, "generation", gen, "ms", s.now().Sub(start).Milliseconds())
		}()
	}
	wg.Wait()
}

func (s *Service) recordDelivery(ctx context.Context, e *store.AgentExecution, gen int) {
	if e.SecretGeneration == gen {
		return
	}
	e.SecretGeneration = gen
	e.UpdatedAt = s.now()
	_ = s.store.SetExecutionGeneration(ctx, e.ID, gen, e.UpdatedAt)
}

// RedeliverLogin writes the current login into one sandbox again, at once:
// its agent reported a refused token (StopFailure with
// authentication_failed, ADR-0026 D4), so its file holds a token a refresh
// revoked.
func (s *Service) RedeliverLogin(ctx context.Context, sandboxID string) {
	e, err := s.store.LatestAgentExecution(ctx, sandboxID)
	if err != nil || e == nil || e.EndedAt != nil {
		return
	}
	err = s.auth.UseLogin(ctx, e.ProfileID, auth.LoginRefreshAhead, func(cred *claudeoauth.Credential, gen int) error {
		targets, err := s.loginTargets(ctx, e.ProfileID)
		if err != nil {
			return err
		}
		creds, err := cred.SandboxCredentials()
		if err != nil {
			return err
		}
		for _, t := range targets {
			if t.execution.SandboxID != sandboxID {
				continue
			}
			dctx, cancel := context.WithTimeout(ctx, loginDeliveryTimeout)
			err := writePrivateSandboxFile(dctx, t.exec, t.user, t.credPath, creds)
			if err == nil {
				s.recordDelivery(dctx, t.execution, gen)
				s.log.Info("login delivered again after a refused token", "sandbox", t.name, "generation", gen)
			}
			cancel()
			return err
		}
		return nil
	})
	if err != nil {
		s.log.Warn("cannot deliver the login again", "sandbox", sandboxID, "error", err)
	}
}

// CheckLoginDeliveries compares the access token in the credentials file of
// every running agent on a login with the profile's current one and writes
// the file again where it differs or is gone: after a delivery that failed,
// or after `/logout` in the sandbox, which deletes the file but leaves the
// chain alive (spike S7). A login due for its refresh is refreshed on the
// way. It returns how many files it rewrote.
func (s *Service) CheckLoginDeliveries(ctx context.Context) int {
	execs, err := s.store.ActiveLoginExecutions(ctx, "")
	if err != nil {
		s.log.Warn("cannot list the sandboxes on a login", "error", err)
		return 0
	}
	seen := map[string]bool{}
	var rewritten atomic.Int64
	for _, e := range execs {
		if seen[e.ProfileID] {
			continue
		}
		seen[e.ProfileID] = true
		err := s.auth.UseLogin(ctx, e.ProfileID, auth.LoginRefreshAhead, func(cred *claudeoauth.Credential, gen int) error {
			targets, err := s.loginTargets(ctx, e.ProfileID)
			if err != nil {
				return err
			}
			want, err := cred.SandboxCredentials()
			if err != nil {
				return err
			}
			var wg sync.WaitGroup
			for _, t := range targets {
				wg.Add(1)
				go func() {
					defer wg.Done()
					dctx, cancel := context.WithTimeout(ctx, loginDeliveryTimeout)
					defer cancel()
					have, ok, err := readPrivateSandboxFile(dctx, t.exec, t.user, t.credPath)
					if err == nil && ok && sandboxAccessToken(have) == cred.OAuth.AccessToken {
						s.recordDelivery(dctx, t.execution, gen)
						return
					}
					if err := writePrivateSandboxFile(dctx, t.exec, t.user, t.credPath, want); err != nil {
						s.log.Warn("login delivery failed", "sandbox", t.name, "profile", e.ProfileID, "error", err)
						return
					}
					rewritten.Add(1)
					s.recordDelivery(dctx, t.execution, gen)
					s.log.Info("login delivered again", "sandbox", t.name, "profile", e.ProfileID, "generation", gen)
				}()
			}
			wg.Wait()
			return nil
		})
		if err != nil {
			s.log.Warn("cannot check the deliveries of a login", "profile", e.ProfileID, "error", err)
		}
	}
	return int(rewritten.Load())
}

// sandboxAccessToken reads the access token of a credentials file as the
// sandbox has it; empty when the file is not one. Comparing the token, not
// the bytes, keeps a Claude Code that reformats the file from looking like
// a missed delivery.
func sandboxAccessToken(doc []byte) string {
	var f struct {
		OAuth struct {
			AccessToken string `json:"accessToken"`
		} `json:"claudeAiOauth"`
	}
	if json.Unmarshal(doc, &f) != nil {
		return ""
	}
	return f.OAuth.AccessToken
}
