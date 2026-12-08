package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/darkodemic/smith/internal/claudeoauth"
	"github.com/darkodemic/smith/internal/ops"
)

// fakeAnthropic stands in for Anthropic behind the daemon: access tokens
// map to an account and organization, a refresh rotates both tokens, and a
// spent refresh token is invalid_grant.
type fakeAnthropic struct {
	mu        sync.Mutex
	accounts  map[string][2]string
	spent     map[string]bool
	refreshes int
	revoked   []string
	// onRefresh runs inside Refresh, for checks of what holds while the
	// daemon refreshes.
	onRefresh func()
}

func newFakeAnthropic() *fakeAnthropic {
	return &fakeAnthropic{accounts: map[string][2]string{}, spent: map[string]bool{}}
}

// register makes an access token belong to an account of the one
// organization the tests use.
func (f *fakeAnthropic) register(access, account string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.accounts[access] = [2]string{account, "org-1"}
}

func (f *fakeAnthropic) Profile(_ context.Context, access string) (*claudeoauth.Profile, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	a, ok := f.accounts[access]
	if !ok {
		return nil, ops.New(ops.CategoryPrecondition, "Anthropic refused the login's access token (401); sign in again")
	}
	return &claudeoauth.Profile{AccountUUID: a[0], OrganizationUUID: a[1], Email: a[0] + "@example.com", OrganizationName: "Example", OrganizationType: "claude_team"}, nil
}

func (f *fakeAnthropic) Revoke(_ context.Context, refresh string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.revoked = append(f.revoked, refresh)
	f.spent[refresh] = true
	return nil
}

func (f *fakeAnthropic) Refresh(_ context.Context, old claudeoauth.OAuth) (*claudeoauth.Refreshed, error) {
	if f.onRefresh != nil {
		f.onRefresh()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.refreshes++
	if f.spent[old.RefreshToken] {
		return nil, &claudeoauth.TokenError{Status: 400, Code: "invalid_grant"}
	}
	f.spent[old.RefreshToken] = true
	a := f.accounts[old.AccessToken]
	delete(f.accounts, old.AccessToken)
	next := old
	next.AccessToken, next.RefreshToken = old.AccessToken+"-r", old.RefreshToken+"-r"
	f.accounts[next.AccessToken] = a
	return &claudeoauth.Refreshed{OAuth: next, AccountUUID: a[0], OrganizationUUID: a[1]}, nil
}

func (f *fakeAnthropic) refreshCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.refreshes
}

// fakeClaudeScript is a `claude` that does what `claude auth login` leaves
// behind: the two files in CLAUDE_CONFIG_DIR, for the access token and
// account the test sets in the environment.
const fakeClaudeScript = `#!/bin/sh
echo "args=$*" >> "$FAKE_CLAUDE_LOG"
echo "dir=$CLAUDE_CONFIG_DIR" >> "$FAKE_CLAUDE_LOG"
if env | grep -q '^ANTHROPIC_API_KEY='; then echo "leaked=ANTHROPIC_API_KEY" >> "$FAKE_CLAUDE_LOG"; fi
[ "$1 $2 $3" = "auth login --claudeai" ] || exit 3
[ -n "$FAKE_CLAUDE_FAIL" ] && exit 1
umask 077
printf '%s' "{\"claudeAiOauth\":{\"accessToken\":\"$FAKE_CLAUDE_ACCESS\",\"refreshToken\":\"refresh-$FAKE_CLAUDE_ACCESS\",\"expiresAt\":4102444800000,\"refreshTokenExpiresAt\":4104000000000,\"scopes\":[\"user:inference\",\"user:profile\"],\"subscriptionType\":\"team\",\"rateLimitTier\":\"default_claude_max_5x\"}}" > "$CLAUDE_CONFIG_DIR/.credentials.json"
printf '%s' "{\"numStartups\":1,\"oauthAccount\":{\"accountUuid\":\"$FAKE_CLAUDE_ACCOUNT\",\"organizationUuid\":\"org-1\",\"emailAddress\":\"$FAKE_CLAUDE_ACCOUNT@example.com\",\"organizationName\":\"Example\"}}" > "$CLAUDE_CONFIG_DIR/.claude.json"
`

// installFakeClaude puts the fake `claude` first on PATH and returns its
// log file.
func installFakeClaude(t *testing.T) string {
	t.Helper()
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "claude"), []byte(fakeClaudeScript), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	log := filepath.Join(t.TempDir(), "claude.log")
	t.Setenv("FAKE_CLAUDE_LOG", log)
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())
	old := stdinIsTerminal
	stdinIsTerminal = func() bool { return true }
	t.Cleanup(func() { stdinIsTerminal = old })
	return log
}

func readLog(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return string(b)
}

func TestAuthAddLoginSignsInThroughClaudeCode(t *testing.T) {
	h := newCLIHarness(t)
	log := installFakeClaude(t)
	t.Setenv("ANTHROPIC_API_KEY", "must-not-reach-claude")
	t.Setenv("FAKE_CLAUDE_ACCESS", "cli-access-1")
	t.Setenv("FAKE_CLAUDE_ACCOUNT", "acc-1")
	h.anthropic.register("cli-access-1", "acc-1")

	out := h.mustRunAll("-v", "auth", "add", "work", "--email", "acc-1@example.com")
	for _, want := range []string{"registered profile work (acc-1@example.com in Example)", "credential", "login", "account", "acc-1@example.com", "team (default_claude_max_5x)", "login ends"} {
		if !strings.Contains(out, want) {
			t.Fatalf("add output lacks %q:\n%s", want, out)
		}
	}
	got := readLog(t, log)
	if !strings.Contains(got, "args=auth login --claudeai --email acc-1@example.com") || strings.Contains(got, "leaked=") {
		t.Fatalf("claude ran as:\n%s", got)
	}
	// The login ran in a private directory under XDG_RUNTIME_DIR, which is
	// gone afterwards.
	dir := strings.TrimPrefix(strings.Split(strings.SplitAfter(got, "dir=")[1], "\n")[0], "dir=")
	if !strings.HasPrefix(dir, os.Getenv("XDG_RUNTIME_DIR")) {
		t.Fatalf("login dir %q is not under XDG_RUNTIME_DIR", dir)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("login dir %s was left behind: %v", dir, err)
	}

	var env struct {
		Data []struct {
			Alias, Credential string
			Login             struct{ Email string } `json:"login"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(h.mustRun("--json", "auth", "list")), &env); err != nil || len(env.Data) != 1 || env.Data[0].Credential != "login" || env.Data[0].Login.Email != "acc-1@example.com" {
		t.Fatalf("list json = %+v %v", env, err)
	}
	if list := h.mustRun("auth", "list"); !strings.Contains(list, "CREDENTIAL") || !strings.Contains(list, "verified (acc-1@example.com)") {
		t.Fatalf("list:\n%s", list)
	}

	// A taken alias fails before Claude Code runs.
	before := strings.Count(readLog(t, log), "args=")
	if _, errOut, code := h.run("auth", "add", "work"); code == 0 || !strings.Contains(errOut, "already exists") {
		t.Fatalf("taken alias: %d %s", code, errOut)
	}
	if n := strings.Count(readLog(t, log), "args="); n != before {
		t.Fatalf("claude ran for a taken alias (%d -> %d)", before, n)
	}
	// The same account again is refused, with the way to sign in again.
	t.Setenv("FAKE_CLAUDE_ACCESS", "cli-access-2")
	h.anthropic.register("cli-access-2", "acc-1")
	if _, errOut, code := h.run("auth", "add", "work-2"); code == 0 || !strings.Contains(errOut, "smith auth import work") {
		t.Fatalf("same account: %d %s", code, errOut)
	}
	// Signing in again keeps the profile and moves the secret on.
	out = h.mustRunAll("-v", "auth", "import", "work")
	if !strings.Contains(out, "signed in again into work") || !strings.Contains(out, "generation 2") || !strings.Contains(out, "revoked the previous login at Anthropic") {
		t.Fatalf("import:\n%s", out)
	}
	if list := h.mustRun("auth", "list"); !strings.Contains(list, "login ends 2100-01-") {
		t.Fatalf("list after import:\n%s", list)
	}
	if insp := h.mustRun("auth", "inspect", "work"); !strings.Contains(insp, "login state") || !strings.Contains(insp, "active") {
		t.Fatalf("inspect:\n%s", insp)
	}
	if _, errOut, code := h.runStdin("sk-ant-oat01-X\n", "auth", "import", "work", "--secret-stdin"); code == 0 || !strings.Contains(errOut, "signing in again") {
		t.Fatalf("import from stdin: %d %s", code, errOut)
	}
	// A failed login stores nothing.
	t.Setenv("FAKE_CLAUDE_FAIL", "1")
	if _, errOut, code := h.run("auth", "add", "other"); code == 0 || !strings.Contains(errOut, "did not finish") {
		t.Fatalf("failed login: %d %s", code, errOut)
	}
	// Removing a login revokes it at Anthropic.
	out = h.mustRunAll("auth", "remove", "work", "--force")
	if !strings.Contains(out, "revoked the claude.ai login at Anthropic") {
		t.Fatalf("remove:\n%s", out)
	}
	h.anthropic.mu.Lock()
	revoked := strings.Join(h.anthropic.revoked, " ")
	h.anthropic.mu.Unlock()
	if !strings.Contains(revoked, "refresh-cli-access-2") {
		t.Fatalf("revoked = %s", revoked)
	}
}

func TestAuthAddLoginFlagCombinations(t *testing.T) {
	h := newCLIHarness(t)
	cases := []struct {
		args []string
		want string
	}{
		{[]string{"auth", "add", "x", "--credential", "magic"}, "not supported"},
		{[]string{"auth", "add", "x", "--credential", "setup-token", "--from-host"}, "apply to --credential login only"},
		{[]string{"auth", "add", "x", "--credential", "setup-token", "--email", "a@example.com"}, "apply to --credential login only"},
		{[]string{"auth", "add", "x", "--from-host", "--sso"}, "--from-host takes over"},
		{[]string{"auth", "add", "x", "--type", "anthropic-gateway", "--credential", "login"}, "apply to --type claude-subscription only"},
		{[]string{"auth", "add", "x", "--type", "git-forge", "--from-host"}, "apply to --type claude-subscription only"},
		{[]string{"auth", "import", "nope", "--email", "a@example.com"}, "does not exist"},
	}
	for _, tc := range cases {
		if _, errOut, code := h.run(tc.args...); code == 0 || !strings.Contains(errOut, tc.want) {
			t.Errorf("smith %s: %d %s, want %q", strings.Join(tc.args, " "), code, errOut, tc.want)
		}
	}
	h.mustRunStdin("sk-ant-oat01-FAKE\n", "auth", "add", "ci", "--credential", "setup-token", "--secret-stdin")
	if _, errOut, code := h.run("auth", "import", "ci", "--email", "a@example.com"); code == 0 || !strings.Contains(errOut, "hold a claude.ai login") {
		t.Errorf("import --email of a setup-token: %d %s", code, errOut)
	}
	if !strings.Contains(h.mustRun("auth", "inspect", "ci"), "setup-token") {
		t.Error("inspect of a setup-token profile does not name the form")
	}
}

// writeHostLogin puts a claude.ai login where Claude Code keeps it: the
// credentials in dir and the account in config.
func writeHostLogin(t *testing.T, dir, config, access, account string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	creds := `{"claudeAiOauth":{"accessToken":"` + access + `","refreshToken":"refresh-` + access + `","expiresAt":4102444800000,"scopes":["user:inference"],"subscriptionType":"max"}}`
	conf := `{"oauthAccount":{"accountUuid":"` + account + `","organizationUuid":"org-1","emailAddress":"` + account + `@example.com","organizationName":"Example"}}`
	if err := os.WriteFile(filepath.Join(dir, ".credentials.json"), []byte(creds), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(config, []byte(conf), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestAuthAddFromHostTakesOverUnderClaudeCodeLocks(t *testing.T) {
	h := newCLIHarness(t)
	oldWait := claudeLockWait
	claudeLockWait = 300 * time.Millisecond
	t.Cleanup(func() { claudeLockWait = oldWait })
	t.Setenv("CLAUDE_CONFIG_DIR", "")

	if _, errOut, code := h.runStdin("y\n", "auth", "add", "host", "--from-host"); code == 0 || !strings.Contains(errOut, "no claude.ai login") {
		t.Fatalf("no host login: %d %s", code, errOut)
	}
	dir := filepath.Join(h.home, ".claude")
	writeHostLogin(t, dir, filepath.Join(h.home, ".claude.json"), "host-access", "acc-2")
	h.anthropic.register("host-access", "acc-2")

	// Declining leaves the host login alone.
	if _, errOut, code := h.runStdin("n\n", "auth", "add", "host", "--from-host"); code == 0 || !strings.Contains(errOut, "left alone") {
		t.Fatalf("declined: %d %s", code, errOut)
	}
	// Nobody at the terminal: nobody agreed.
	if _, errOut, code := h.runStdin("", "auth", "add", "host", "--from-host"); code == 0 || !strings.Contains(errOut, "run it on a terminal") {
		t.Fatalf("no answer: %d %s", code, errOut)
	}
	// Claude Code refreshing (its lock is taken): the takeover waits, then
	// gives up without touching anything.
	busy := filepath.Join(dir, ".oauth_refresh.lock")
	if err := os.Mkdir(busy, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, errOut, code := h.runStdin("y\n", "auth", "add", "host", "--from-host"); code == 0 || !strings.Contains(errOut, "holds its login lock") {
		t.Fatalf("busy lock: %d %s", code, errOut)
	}
	if _, err := os.Stat(dir + ".lock"); !os.IsNotExist(err) {
		t.Fatal("a failed takeover left the other lock behind")
	}
	if err := os.Remove(busy); err != nil {
		t.Fatal(err)
	}
	if n := h.anthropic.refreshCount(); n != 0 {
		t.Fatalf("refreshed %d times before any takeover", n)
	}

	// Both locks are held while the daemon refreshes, and released after.
	var heldDuringRefresh bool
	h.anthropic.onRefresh = func() {
		_, e1 := os.Stat(busy)
		_, e2 := os.Stat(dir + ".lock")
		heldDuringRefresh = e1 == nil && e2 == nil
	}
	out := h.mustRunStdinAll("y\n", "auth", "add", "host", "--from-host")
	if !strings.Contains(out, "registered profile host (acc-2@example.com in Example)") || !strings.Contains(out, "asks for /login") {
		t.Fatalf("takeover:\n%s", out)
	}
	if h.anthropic.refreshCount() != 1 || !heldDuringRefresh {
		t.Fatalf("refreshes = %d, locks held during refresh = %v", h.anthropic.refreshCount(), heldDuringRefresh)
	}
	for _, p := range []string{busy, dir + ".lock"} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Fatalf("lock %s left behind", p)
		}
	}
}

func TestFindHostLoginsFollowsClaudeCodesConfigRules(t *testing.T) {
	home := t.TempDir()
	old := claudeHomeDir
	claudeHomeDir = func() (string, error) { return home, nil }
	t.Cleanup(func() { claudeHomeDir = old })
	// The default directory keeps its account next to the home directory.
	writeHostLogin(t, filepath.Join(home, ".claude"), filepath.Join(home, ".claude.json"), "a1", "acc-1")
	// A named one keeps it inside.
	named := filepath.Join(home, "work-claude")
	writeHostLogin(t, named, filepath.Join(named, ".claude.json"), "a2", "acc-2")
	t.Setenv("CLAUDE_CONFIG_DIR", named)
	got := findHostLogins()
	if len(got) != 2 || got[0].dir != named || got[0].account.AccountUUID != "acc-2" || got[1].account.AccountUUID != "acc-1" || got[1].plan != "max" {
		t.Fatalf("logins = %+v", got)
	}
	if !strings.Contains(got[1].describe(), "acc-1@example.com in Example (max plan)") {
		t.Fatalf("describe = %s", got[1].describe())
	}
	// The default directory named explicitly is counted once.
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(home, ".claude"))
	if got = findHostLogins(); len(got) != 0 {
		// Named explicitly, Claude Code reads the account inside the
		// directory, where there is none.
		t.Fatalf("logins = %+v", got)
	}
}

func TestClaudeLoginEnvDropsOtherCredentials(t *testing.T) {
	env := claudeLoginEnv([]string{"HOME=/h", "CLAUDE_CONFIG_DIR=/old", "ANTHROPIC_API_KEY=k", "ANTHROPIC_BASE_URL=u", "CLAUDE_CODE_OAUTH_TOKEN=t",
		"CLAUDE_CODE_USE_BEDROCK=1", "HTTPS_PROXY=p"}, "/new")
	if strings.Join(env, " ") != "HOME=/h HTTPS_PROXY=p CLAUDE_CONFIG_DIR=/new" {
		t.Fatalf("env = %v", env)
	}
}

// An interrupted wait for Claude Code's lock returns at once and leaves no
// lock of its own behind.
func TestLockWaitStopsWithTheContext(t *testing.T) {
	dir := filepath.Join(t.TempDir(), ".claude")
	if err := os.MkdirAll(filepath.Join(dir, ".oauth_refresh.lock"), 0o700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	go func() { time.Sleep(50 * time.Millisecond); cancel() }()
	start := time.Now()
	if _, err := lockClaudeConfig(ctx, dir); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
	if time.Since(start) > 5*time.Second {
		t.Fatal("the wait did not stop with the context")
	}
	if _, err := os.Stat(dir + ".lock"); !os.IsNotExist(err) {
		t.Fatal("an interrupted wait left the other lock behind")
	}
	// Free locks are taken together and released together.
	if err := os.Remove(filepath.Join(dir, ".oauth_refresh.lock")); err != nil {
		t.Fatal(err)
	}
	l, err := lockClaudeConfig(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range claudeLockPaths(dir) {
		if fi, err := os.Stat(p); err != nil || !fi.IsDir() {
			t.Fatalf("lock %s not held: %v", p, err)
		}
	}
	l.release()
	for _, p := range claudeLockPaths(dir) {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Fatalf("lock %s left behind", p)
		}
	}
}
