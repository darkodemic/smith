package sandbox

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	osexec "os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/darkodemic/smith/internal/agent"
	fakeagent "github.com/darkodemic/smith/internal/agent/fake"
	"github.com/darkodemic/smith/internal/auth"
	"github.com/darkodemic/smith/internal/backend"
	"github.com/darkodemic/smith/internal/backend/fake"
	"github.com/darkodemic/smith/internal/claudeoauth"
	"github.com/darkodemic/smith/internal/ops"
)

// rotatingAccount answers every access token with the same account and
// refreshes by numbering the tokens.
type rotatingAccount struct {
	mu        sync.Mutex
	refreshes int
}

func (*rotatingAccount) Profile(context.Context, string) (*claudeoauth.Profile, error) {
	return &claudeoauth.Profile{AccountUUID: "acc-1", OrganizationUUID: "org-1", Email: "a@example.com", OrganizationName: "Example"}, nil
}

func (*rotatingAccount) Revoke(context.Context, string) error { return nil }

func (r *rotatingAccount) Refresh(_ context.Context, old claudeoauth.OAuth) (*claudeoauth.Refreshed, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.refreshes++
	next := old
	next.AccessToken = old.AccessToken + "-r"
	next.RefreshToken = old.RefreshToken + "-r"
	next.ExpiresAt = 4102444800000
	return &claudeoauth.Refreshed{OAuth: next, AccountUUID: "acc-1", OrganizationUUID: "org-1"}, nil
}

// loginFake is the auth fake agent that also takes a claude.ai login as
// files, like Claude Code.
type loginFake struct{ authFake }

func (loginFake) Name() string { return "fakelogin" }

func (a loginFake) AuthEnv(la agent.LaunchAuth) (map[string]string, error) {
	if la.Credential == auth.CredentialLogin {
		return map[string]string{}, nil
	}
	return a.authFake.AuthEnv(la)
}

func (a loginFake) withAuth(cmd backend.Command, spec agent.Spec) (backend.Command, error) {
	if spec.Auth == nil {
		return cmd, nil
	}
	ae, err := a.AuthEnv(*spec.Auth)
	if err != nil {
		return cmd, err
	}
	for k, v := range ae {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	return cmd, nil
}

func (a loginFake) StartCommand(spec agent.Spec) (backend.Command, agent.NativeSessionRef, error) {
	cmd, ref, err := a.Adapter.StartCommand(spec)
	if err != nil {
		return cmd, ref, err
	}
	cmd, err = a.withAuth(cmd, spec)
	return cmd, ref, err
}

func (a loginFake) ResumeCommand(spec agent.Spec, ref agent.NativeSessionRef) (backend.Command, error) {
	cmd, err := a.Adapter.ResumeCommand(spec, ref)
	if err != nil {
		return cmd, err
	}
	return a.withAuth(cmd, spec)
}

func (loginFake) LoginFiles(spec agent.Spec) (string, string) {
	return spec.Home + "/.fake/.credentials.json", spec.Home + "/.fake/.claude.json"
}

var _ agent.LoginConsumer = loginFake{}

// fakeFS answers the scripts Smith writes and reads sandbox files with,
// per runtime.
type fakeFS struct {
	mu    sync.Mutex
	files map[string]map[string]string // runtime -> path -> content
}

func installFakeFS(be *fake.Backend) *fakeFS {
	fs := &fakeFS{files: map[string]map[string]string{}}
	be.Handle("/bin/sh", func(_ context.Context, rt *fake.Runtime, cmd backend.Command) (backend.ExecResult, error) {
		fs.mu.Lock()
		defer fs.mu.Unlock()
		if len(cmd.Argv) < 5 {
			return backend.ExecResult{}, nil
		}
		files := fs.files[rt.Ref.ID]
		if files == nil {
			files = map[string]string{}
			fs.files[rt.Ref.ID] = files
		}
		target := cmd.Argv[4]
		switch cmd.Argv[2] {
		case writePrivateFileScript, writeFileScript:
			b, _ := io.ReadAll(cmd.Stdin)
			files[target] = string(b)
			files[target+" mode"] = map[bool]string{true: "private", false: "shared"}[cmd.Argv[2] == writePrivateFileScript]
		case readFileScript:
			c, ok := files[target]
			if !ok {
				return backend.ExecResult{ExitCode: 4}, nil
			}
			return backend.ExecResult{Stdout: []byte(c)}, nil
		case setAccountScript, clearAccountScript:
			// What jq does in the container, on the fake's files.
			fields := map[string]json.RawMessage{}
			if c := files[target]; c != "" {
				if err := json.Unmarshal([]byte(c), &fields); err != nil {
					return backend.ExecResult{ExitCode: 5, Stderr: []byte("jq: parse error")}, nil
				}
			}
			if cmd.Argv[2] == clearAccountScript {
				if _, had := fields["oauthAccount"]; !had {
					return backend.ExecResult{}, nil
				}
				delete(fields, "oauthAccount")
			} else {
				b, _ := io.ReadAll(cmd.Stdin)
				fields["oauthAccount"] = b
			}
			out, _ := json.Marshal(fields)
			files[target] = string(out)
			files[target+" mode"] = "private"
		case `[ -e "$1" ]`:
			if _, ok := files[target]; !ok {
				return backend.ExecResult{ExitCode: 1}, nil
			}
		}
		return backend.ExecResult{}, nil
	})
	be.Handle("/bin/rm", func(_ context.Context, rt *fake.Runtime, cmd backend.Command) (backend.ExecResult, error) {
		fs.mu.Lock()
		defer fs.mu.Unlock()
		delete(fs.files[rt.Ref.ID], cmd.Argv[len(cmd.Argv)-1])
		return backend.ExecResult{}, nil
	})
	be.Handle("/bin/chmod", func(context.Context, *fake.Runtime, backend.Command) (backend.ExecResult, error) {
		return backend.ExecResult{}, nil
	})
	return fs
}

func (fs *fakeFS) get(runtime, path string) (string, bool) {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	c, ok := fs.files[runtime][path]
	return c, ok
}

func (fs *fakeFS) put(runtime, path, content string) {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	if fs.files[runtime] == nil {
		fs.files[runtime] = map[string]string{}
	}
	fs.files[runtime][path] = content
}

func (fs *fakeFS) remove(runtime, path string) {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	delete(fs.files[runtime], path)
}

type loginHarness struct {
	*authHarness
	fs        *fakeFS
	anthropic *rotatingAccount
}

func newLoginHarness(t *testing.T) *loginHarness {
	t.Helper()
	h := newAuthHarness(t)
	h.svc.adapters["fakelogin"] = loginFake{authFake{fakeagent.New()}}
	fs := installFakeFS(h.be)
	r := &rotatingAccount{}
	h.auth.Login = r
	h.auth.LoginRefreshed = h.svc.DeliverLogin
	return &loginHarness{authHarness: h, fs: fs, anthropic: r}
}

func (h *loginHarness) addLogin(access string) {
	h.t.Helper()
	ctx := context.Background()
	doc, err := (&claudeoauth.Credential{
		OAuth: claudeoauth.OAuth{AccessToken: access, RefreshToken: "refresh-" + access, ExpiresAt: 4102444800000, RefreshTokenExpiresAt: 4103000000000,
			Scopes: []string{"user:inference"}, SubscriptionType: "team"},
		Account: json.RawMessage(`{"accountUuid":"acc-1","organizationUuid":"org-1","emailAddress":"a@example.com","organizationName":"Example"}`),
	}).Marshal()
	if err != nil {
		h.t.Fatal(err)
	}
	if _, err := h.auth.Add(ctx, auth.AddRequest{Alias: "work", Kind: auth.TypeClaudeSubscription, Credential: auth.CredentialLogin, Secret: doc}); err != nil {
		h.t.Fatal(err)
	}
}

func (h *loginHarness) startLogin(name string) string {
	h.t.Helper()
	ctx := context.Background()
	if _, err := h.projects.Add(ctx, "company-product", "work"); err != nil && ops.CategoryOf(err) != ops.CategoryConflict {
		h.t.Fatal(err)
	}
	if _, err := h.projects.Allow(ctx, "company-product", "fakelogin", "work", true); err != nil {
		h.t.Fatal(err)
	}
	info, err := h.svc.Create(h.ctx, h.oc(), CreateRequest{Name: name, Adapter: "fakelogin", Project: "company-product"})
	if err != nil {
		h.t.Fatal(err)
	}
	if _, err := h.svc.Start(h.ctx, h.oc(), name, StartOptions{}); err != nil {
		h.t.Fatalf("start %s: %v", name, err)
	}
	return info.Sandbox.ID
}

func (h *loginHarness) runtimeOf(sandboxID string) string {
	h.t.Helper()
	sess, err := h.st.GetSandbox(context.Background(), sandboxID)
	if err != nil {
		h.t.Fatal(err)
	}
	run, err := h.svc.latestRun(context.Background(), sandboxID)
	if err != nil {
		h.t.Fatal(err)
	}
	ref, ok := runtimeRef(sess, run)
	if !ok {
		h.t.Fatal("no runtime")
	}
	return ref.ID
}

// An agent that cannot take a login as files is refused instead of being
// started without a credential.
func TestLoginProfileNeedsAnAgentThatTakesIt(t *testing.T) {
	h := newLoginHarness(t)
	ctx := context.Background()
	h.addLogin("ACCESS")
	if _, err := h.projects.Add(ctx, "company-product", "work"); err != nil {
		t.Fatal(err)
	}
	if _, err := h.projects.Allow(ctx, "company-product", "fakeauth", "work", true); err != nil {
		t.Fatal(err)
	}
	h.createAuth("demo", "company-product")
	_, err := h.svc.Start(h.ctx, h.oc(), "demo", StartOptions{})
	if ops.CodeOf(err) != auth.CodeProviderUnsupp || !strings.Contains(err.Error(), "cannot take") {
		t.Fatalf("start = %v", err)
	}
}

func TestLoginLaunchWritesTheAccessTokenAndTheAccountBlock(t *testing.T) {
	h := newLoginHarness(t)
	h.addLogin("ACCESS-1")
	id := h.startLogin("demo")
	rt := h.runtimeOf(id)
	creds, ok := h.fs.get(rt, "/home/dev/.fake/.credentials.json")
	if !ok || !strings.Contains(creds, `"accessToken":"ACCESS-1"`) || strings.Contains(creds, "refresh") {
		t.Fatalf("credentials = %q", creds)
	}
	if mode, _ := h.fs.get(rt, "/home/dev/.fake/.credentials.json mode"); mode != "private" {
		t.Fatalf("credentials written %s", mode)
	}
	conf, _ := h.fs.get(rt, "/home/dev/.fake/.claude.json")
	if !strings.Contains(conf, `"oauthAccount":{"accountUuid":"acc-1"`) {
		t.Fatalf("config = %q", conf)
	}
	env := h.stagedEnv()
	if v, set := env["FAKE_AUTH_TOKEN"]; set {
		t.Fatalf("a login reached the launch environment: %q", v)
	}
	info, _ := h.svc.Inspect(h.ctx, "demo")
	if info.Auth == nil || info.Auth.Execution == nil || info.Auth.Execution.Phase != ExecActive || info.Auth.Execution.SecretGeneration != 1 {
		t.Fatalf("auth = %+v", info.Auth)
	}
}

// A refresh revokes the previous access token, so it reaches every running
// agent on the login at once; a sandbox that lost the file gets it back
// from the periodic check.
func TestRefreshReachesEveryRunningSandboxAndTheCheckRepairs(t *testing.T) {
	h := newLoginHarness(t)
	h.addLogin("ACCESS-1")
	one := h.runtimeOf(h.startLogin("one"))
	two := h.runtimeOf(h.startLogin("two"))
	p, _ := h.auth.ByAlias(context.Background(), "work")
	// A launch still under way counts as well: put "two" back into its
	// prepared phase, as during the seconds before its agent starts.
	twoInfo, _ := h.svc.Inspect(h.ctx, "two")
	prepared := *twoInfo.Auth.Execution
	prepared.Phase = ExecPrepared
	if err := h.st.UpdateAgentExecution(context.Background(), &prepared); err != nil {
		t.Fatal(err)
	}
	// A window longer than the token's life forces the refresh.
	if err := h.auth.UseLogin(context.Background(), p.ID, 1000000*60*60*1e9, nil); err != nil {
		t.Fatal(err)
	}
	if h.anthropic.refreshes != 1 {
		t.Fatalf("refreshes = %d", h.anthropic.refreshes)
	}
	for _, rt := range []string{one, two} {
		creds, _ := h.fs.get(rt, "/home/dev/.fake/.credentials.json")
		if !strings.Contains(creds, `"accessToken":"ACCESS-1-r"`) {
			t.Fatalf("runtime %s credentials = %q", rt, creds)
		}
	}
	for _, name := range []string{"one", "two"} {
		info, _ := h.svc.Inspect(h.ctx, name)
		if info.Auth.Execution.SecretGeneration != 2 {
			t.Fatalf("%s execution generation = %d", name, info.Auth.Execution.SecretGeneration)
		}
	}
	// `/logout` in a sandbox deletes the file; the check writes it back and
	// leaves the other one alone.
	h.fs.remove(two, "/home/dev/.fake/.credentials.json")
	if n := h.svc.CheckLoginDeliveries(context.Background()); n != 1 {
		t.Fatalf("rewritten = %d", n)
	}
	if creds, ok := h.fs.get(two, "/home/dev/.fake/.credentials.json"); !ok || !strings.Contains(creds, "ACCESS-1-r") {
		t.Fatalf("restored = %q", creds)
	}
	if n := h.svc.CheckLoginDeliveries(context.Background()); n != 0 {
		t.Fatalf("second check rewrote %d", n)
	}
	if h.anthropic.refreshes != 1 {
		t.Fatalf("the checks refreshed a fresh token (%d)", h.anthropic.refreshes)
	}
}

// The account scripts run as they are, with the jq of this machine: the
// block is set and replaced without touching the agent's own keys, taken
// out again, a broken file is left alone and a symlink is refused.
func TestAccountScriptsWithJq(t *testing.T) {
	if _, err := osexec.LookPath("jq"); err != nil {
		t.Skip("jq is not installed here; the integration test covers the image")
	}
	dir := t.TempDir()
	conf := filepath.Join(dir, "claude", ".claude.json")
	run := func(script, stdin string) (int, string) {
		c := osexec.Command("/bin/sh", "-c", script, "sh", conf)
		c.Stdin = strings.NewReader(stdin)
		out, err := c.CombinedOutput()
		var ee *osexec.ExitError
		if errors.As(err, &ee) {
			return ee.ExitCode(), string(out)
		}
		if err != nil {
			t.Fatal(err)
		}
		return 0, string(out)
	}
	read := func() map[string]json.RawMessage {
		b, err := os.ReadFile(conf)
		if err != nil {
			t.Fatal(err)
		}
		var m map[string]json.RawMessage
		if err := json.Unmarshal(b, &m); err != nil {
			t.Fatalf("not JSON: %s", b)
		}
		return m
	}
	// No file yet: created with the block alone, private.
	if code, out := run(setAccountScript, `{"accountUuid":"a"}`); code != 0 {
		t.Fatalf("create: %d %s", code, out)
	}
	if m := read(); string(compact(m["oauthAccount"])) != `{"accountUuid":"a"}` || len(m) != 1 {
		t.Fatalf("created = %v", m)
	}
	if fi, _ := os.Stat(conf); fi.Mode().Perm() != 0o600 {
		t.Fatalf("mode = %v", fi.Mode())
	}
	// The agent's own keys stay; the block is replaced.
	if err := os.WriteFile(conf, []byte(`{"numStartups":3,"projects":{"/workspace":{"hasTrustDialogAccepted":true}},"oauthAccount":{"accountUuid":"old"}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if code, out := run(setAccountScript, `{"accountUuid":"b"}`); code != 0 {
		t.Fatalf("replace: %d %s", code, out)
	}
	if m := read(); string(m["numStartups"]) != "3" || !strings.Contains(string(m["projects"]), "hasTrustDialogAccepted") || string(compact(m["oauthAccount"])) != `{"accountUuid":"b"}` {
		t.Fatalf("replaced = %v", m)
	}
	if fi, _ := os.Stat(conf); fi.Mode().Perm() != 0o600 {
		t.Fatalf("mode after replace = %v", fi.Mode())
	}
	// Taken out, and a second clear changes nothing.
	if code, out := run(clearAccountScript, ""); code != 0 {
		t.Fatalf("clear: %d %s", code, out)
	}
	if m := read(); m["oauthAccount"] != nil || string(m["numStartups"]) != "3" {
		t.Fatalf("cleared = %v", m)
	}
	if code, _ := run(clearAccountScript, ""); code != 0 {
		t.Fatal("a second clear failed")
	}
	// A broken file is left as it is.
	if err := os.WriteFile(conf, []byte("not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, _ := run(setAccountScript, `{"accountUuid":"c"}`); code == 0 {
		t.Fatal("a broken config file was overwritten")
	}
	if b, _ := os.ReadFile(conf); string(b) != "not json" {
		t.Fatalf("broken file changed: %q", b)
	}
	if _, err := os.Stat(conf + ".smith-tmp"); !os.IsNotExist(err) {
		t.Fatal("the temporary file stayed")
	}
	// A symlink is refused.
	if err := os.Remove(conf); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(dir, "elsewhere"), conf); err != nil {
		t.Fatal(err)
	}
	if code, out := run(setAccountScript, `{"accountUuid":"d"}`); code != 3 || !strings.Contains(out, "symlinked") {
		t.Fatalf("symlink: %d %s", code, out)
	}
}

func compact(b []byte) []byte {
	var buf bytes.Buffer
	if json.Compact(&buf, b) != nil {
		return b
	}
	return buf.Bytes()
}

// A sandbox that switches from a login to another credential loses the
// login files, so Claude Code neither reads a revoked token nor shows the
// old account.
func TestClearLoginFilesTakesTheLoginOut(t *testing.T) {
	h := newLoginHarness(t)
	h.addLogin("ACCESS-1")
	id := h.startLogin("demo")
	rt := h.runtimeOf(id)
	h.fs.put(rt, "/home/dev/.fake/.claude.json", `{"numStartups":1,"oauthAccount":{"accountUuid":"acc-1"}}`)
	sess, _ := h.st.GetSandbox(context.Background(), id)
	run, _ := h.svc.latestRun(context.Background(), id)
	ref, _ := runtimeRef(sess, run)
	if err := clearLoginFiles(context.Background(), h.be.Executor(ref), "dev", "/home/dev/.fake/.credentials.json", "/home/dev/.fake/.claude.json"); err != nil {
		t.Fatal(err)
	}
	if _, ok := h.fs.get(rt, "/home/dev/.fake/.credentials.json"); ok {
		t.Fatal("the credentials file stayed")
	}
	if conf, _ := h.fs.get(rt, "/home/dev/.fake/.claude.json"); strings.Contains(conf, "oauthAccount") || !strings.Contains(conf, "numStartups") {
		t.Fatalf("config = %q", conf)
	}
}
