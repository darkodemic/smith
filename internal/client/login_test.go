package client_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/darkodemic/smith/internal/auth"
	"github.com/darkodemic/smith/internal/client"
	"github.com/darkodemic/smith/internal/ops"
)

// fakeClaude is a `claude` that behaves like `claude auth login` without a
// terminal: it prints the sign-in address, starts something that keeps its
// output open (the browser it opens does), waits for a code on its input,
// and leaves the two files of a login in its configuration directory.
const fakeClaude = `#!/bin/sh
echo "args: $*" > "$CLAUDE_CONFIG_DIR/args"
env > "$CLAUDE_CONFIG_DIR/env"
pwd > "$CLAUDE_CONFIG_DIR/cwd"
echo "Opening browser to sign in…"
echo "If the browser didn't open, visit:"
echo "https://evil.example/oauth/authorize?first"
echo "Read https://docs.claude.com/en/docs/claude-code/setup first."
echo "https://claude.ai:8443/oauth/authorize?port"
echo "https://CLAUDE.ai/oauth/authorize?code=true&state=abc"
# A line longer than any buffer does not stop the reading of what follows.
head -c 2000000 /dev/zero | tr '\0' 'x'; echo
# What the command starts to open the page outlives it and holds the pipe.
(sleep 30 &) 
printf 'Paste code here if prompted > '
read code || exit 3
[ "$code" = "fail" ] && { echo "Login failed: the code was not accepted"; exit 4; }
[ "$code" = "nothing" ] && exit 0
printf '%s' '{"claudeAiOauth":{"accessToken":"made-up-access","refreshToken":"made-up-refresh","expiresAt":4102444800000,"scopes":["user:inference"],"subscriptionType":"max"}}' > "$CLAUDE_CONFIG_DIR/.credentials.json"
printf '%s' '{"oauthAccount":{"accountUuid":"acct-1","organizationUuid":"org-1","emailAddress":"alice@example.com","organizationName":"Example"}}' > "$CLAUDE_CONFIG_DIR/.claude.json"
`

func fakeLogin(t *testing.T) (look func(string) (string, error), runtime string) {
	t.Helper()
	bin := t.TempDir()
	path := filepath.Join(bin, "claude")
	if err := os.WriteFile(path, []byte(fakeClaude), 0o700); err != nil {
		t.Fatal(err)
	}
	// The logins live in a directory of their own inside the runtime
	// directory, which is what the test looks into.
	base := t.TempDir()
	t.Setenv("XDG_RUNTIME_DIR", base)
	runtime = filepath.Join(base, "smith-app", "logins")
	if err := os.MkdirAll(runtime, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ANTHROPIC_API_KEY", "a-key-of-the-person")
	t.Setenv("CLAUDE_CONFIG_DIR", "/the/persons/own")
	t.Setenv("CLAUDE_CODE_OAUTH_REFRESH_TOKEN", "a-refresh-token-of-the-person")
	t.Setenv("CLAUDE_SECURESTORAGE_CONFIG_DIR", "/the/persons/own/storage")
	return func(name string) (string, error) {
		if name != "claude" {
			return "", errors.New("not installed")
		}
		return path, nil
	}, runtime
}

func left(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		out = append(out, e.Name())
	}
	return out
}

func TestLoginKindsMatchTheDaemon(t *testing.T) {
	if client.KindCodexSubscription != auth.TypeCodexSubscription || client.KindClaudeSubscription != auth.TypeClaudeSubscription {
		t.Fatal("a login kind differs from the daemon's")
	}
}

// TestAgentLogin runs the login flow against a stand-in for the agent's
// command: the address it prints is found (and only one on the provider's
// own hosts), a code reaches it, the login it leaves is returned, and its
// private directory is gone afterwards, whatever happened.
func TestAgentLogin(t *testing.T) {
	look, runtime := fakeLogin(t)
	ctx := context.Background()

	l, err := client.StartAgentLogin(client.LoginRequest{Kind: client.KindClaudeSubscription, Email: "alice@example.com", SSO: true}, look)
	if err != nil {
		t.Fatal(err)
	}
	// The first address the command printed is on a host that is none of
	// claude.ai's, the second is on one but is no sign-in, the third names
	// a port: none is the sign-in address. The one that is comes back
	// written out again from its parts, its host in lower case.
	if got := l.Address(5 * time.Second); got != "https://claude.ai/oauth/authorize?code=true&state=abc" {
		t.Fatalf("address = %q", got)
	}
	dirs := left(t, runtime)
	if len(dirs) != 1 || !strings.HasPrefix(dirs[0], "smith-app-claude-login-") {
		t.Fatalf("the private directory: %v", dirs)
	}
	if info, err := os.Stat(filepath.Join(runtime, dirs[0])); err != nil || info.Mode().Perm() != 0o700 {
		t.Fatalf("the private directory is not private: %v, %v", info, err)
	}
	// What the command was started with: its own arguments, and the
	// person's environment without what would make it use another
	// credential, its configuration directory pointed at the private one.
	private := filepath.Join(runtime, dirs[0])
	args, _ := os.ReadFile(filepath.Join(private, "args"))
	env, _ := os.ReadFile(filepath.Join(private, "env"))
	// It runs in its private directory, not where the caller stands: the
	// program reads project settings from its working directory.
	if cwd, _ := os.ReadFile(filepath.Join(private, "cwd")); strings.TrimSpace(string(cwd)) != private {
		t.Fatalf("the command ran in %q, not in its private directory", cwd)
	}
	if strings.TrimSpace(string(args)) != "args: auth login --claudeai --email alice@example.com --sso" {
		t.Fatalf("arguments = %q", args)
	}
	if !strings.Contains(string(env), "CLAUDE_CONFIG_DIR="+private+"\n") || strings.Contains(string(env), "ANTHROPIC_API_KEY") || strings.Contains(string(env), "/the/persons/own") ||
		strings.Contains(string(env), "a-refresh-token-of-the-person") || strings.Contains(string(env), "CLAUDE_SECURESTORAGE") {
		t.Fatalf("environment of the command:\n%s", env)
	}
	for _, bad := range []string{"", "  ", "two\nlines", "a\x1b[2Jb", strings.Repeat("x", 3000)} {
		if err := l.SendCode(bad); err == nil {
			t.Fatalf("%q was sent as a code", bad)
		}
	}
	// A code is sent as one line, without the blanks around it.
	if err := l.SendCode(" the-code \n"); err != nil {
		t.Fatal(err)
	}
	doc, err := l.Wait(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var cred struct {
		OAuth struct {
			AccessToken string `json:"accessToken"`
		} `json:"claudeAiOauth"`
	}
	if err := json.Unmarshal(doc, &cred); err != nil || cred.OAuth.AccessToken != "made-up-access" || !strings.Contains(string(doc), "alice@example.com") {
		t.Fatalf("document = %s, %v", doc, err)
	}
	if rest := left(t, runtime); len(rest) != 0 || l.Leftover() != "" {
		t.Fatalf("the private directory stayed: %v, %q", rest, l.Leftover())
	}

	// A command that ends without a login, and one that fails.
	for code, want := range map[string]string{"nothing": "finished without leaving", "fail": "did not finish the login"} {
		l, err := client.StartAgentLogin(client.LoginRequest{Kind: client.KindClaudeSubscription}, look)
		if err != nil {
			t.Fatal(err)
		}
		_ = l.Address(5 * time.Second)
		if err := l.SendCode(code); err != nil {
			t.Fatal(err)
		}
		_, err = l.Wait(ctx)
		if e, ok := ops.As(err); !ok || e.Category != ops.CategoryPrecondition || !strings.Contains(e.Message, want) {
			t.Fatalf("code %q: %v", code, err)
		}
		// A command that failed is quoted, without the lines that hold an
		// address: those can carry the state of a sign-in.
		if code == "fail" && (!strings.Contains(err.Error(), "it said:") || !strings.Contains(err.Error(), "Login failed: the code was not accepted") || strings.Contains(err.Error(), "://")) {
			t.Fatalf("what the failed command said: %v", err)
		}
		if rest := left(t, runtime); len(rest) != 0 {
			t.Fatalf("code %q: the private directory stayed: %v", code, rest)
		}
	}

	// A login nobody finishes is cancelled, or runs out of time; either
	// stops the command and removes the directory.
	l, err = client.StartAgentLogin(client.LoginRequest{Kind: client.KindClaudeSubscription}, look)
	if err != nil {
		t.Fatal(err)
	}
	_ = l.Address(5 * time.Second)
	l.Cancel()
	if rest := left(t, runtime); len(rest) != 0 {
		t.Fatalf("after a cancel the private directory stayed: %v", rest)
	}
	l, err = client.StartAgentLogin(client.LoginRequest{Kind: client.KindClaudeSubscription}, look)
	if err != nil {
		t.Fatal(err)
	}
	short, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
	defer cancel()
	if _, err := l.Wait(short); err == nil || !strings.Contains(err.Error(), "not finished in time") {
		t.Fatalf("a login nobody finished = %v", err)
	}
	if rest := left(t, runtime); len(rest) != 0 {
		t.Fatalf("after the time ran out the private directory stayed: %v", rest)
	}
	// A wait that is called off says that, not that the time ran out.
	l, err = client.StartAgentLogin(client.LoginRequest{Kind: client.KindClaudeSubscription}, look)
	if err != nil {
		t.Fatal(err)
	}
	off, stop := context.WithCancel(ctx)
	stop()
	if _, err := l.Wait(off); err == nil || !strings.Contains(err.Error(), "was cancelled; nothing was stored") {
		t.Fatalf("a login that was called off = %v", err)
	}

	// The directory of a login whose application was killed stays behind,
	// perhaps with a login in it. The next login removes it once it is
	// older than any login runs; a younger one may be a login of another
	// window and is left.
	stale, young := filepath.Join(runtime, "smith-app-claude-login-stale"), filepath.Join(runtime, "smith-app-claude-login-young")
	for _, dir := range []string{stale, young} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, ".credentials.json"), []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	old := time.Now().Add(-2 * time.Hour)
	if err := os.Chtimes(stale, old, old); err != nil {
		t.Fatal(err)
	}
	l, err = client.StartAgentLogin(client.LoginRequest{Kind: client.KindClaudeSubscription}, look)
	if err != nil {
		t.Fatal(err)
	}
	l.Cancel()
	if rest := left(t, runtime); len(rest) != 1 || rest[0] != "smith-app-claude-login-young" {
		t.Fatalf("after the sweep: %v", rest)
	}
	if err := os.RemoveAll(young); err != nil {
		t.Fatal(err)
	}
	// Nothing beside the logins' own directory is touched by that sweep,
	// however old and whatever it is called.
	beside := filepath.Join(filepath.Dir(filepath.Dir(runtime)), "smith-app-claude-login-of-someone-else")
	if err := os.Mkdir(beside, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(beside, old, old); err != nil {
		t.Fatal(err)
	}
	if l, err = client.StartAgentLogin(client.LoginRequest{Kind: client.KindClaudeSubscription}, look); err != nil {
		t.Fatal(err)
	}
	l.Cancel()
	if _, err := os.Stat(beside); err != nil {
		t.Fatalf("a directory outside the logins' own was removed: %v", err)
	}

	// What is refused before anything starts.
	for name, req := range map[string]client.LoginRequest{
		"no kind":                    {},
		"an email that is a flag":    {Kind: client.KindClaudeSubscription, Email: "--console"},
		"an email with a blank":      {Kind: client.KindClaudeSubscription, Email: "a b@example.com"},
		"an email with a command":    {Kind: client.KindClaudeSubscription, Email: "a@b&calc.exe"},
		"an email with a variable":   {Kind: client.KindClaudeSubscription, Email: "a%PATH%@example.com"},
		"an email with a pipe":       {Kind: client.KindClaudeSubscription, Email: "a@example.com|more"},
		"an email without a host":    {Kind: client.KindClaudeSubscription, Email: "alice@"},
		"an email for ChatGPT":       {Kind: client.KindCodexSubscription, Email: "alice@example.com"},
		"single sign-on for ChatGPT": {Kind: client.KindCodexSubscription, SSO: true},
	} {
		if _, err := client.StartAgentLogin(req, look); err == nil {
			t.Errorf("%s was started", name)
		}
		if err := client.CheckAgentLogin(req, look); err == nil {
			t.Errorf("%s passed the check before a start", name)
		}
	}
	if err := client.CheckAgentLogin(client.LoginRequest{Kind: client.KindClaudeSubscription, Email: "alice.o+work@mail.example.com"}, look); err != nil || len(left(t, runtime)) != 0 {
		t.Fatalf("the check of a login that can start = %v, directories %v", err, left(t, runtime))
	}
	// A command that is a batch file is run through the system's command
	// interpreter, which reads arguments by its own rules: it is refused.
	batch := func(string) (string, error) { return `C:\Users\alice\AppData\Roaming\npm\claude.CMD`, nil }
	if err := client.CheckAgentLogin(client.LoginRequest{Kind: client.KindClaudeSubscription}, batch); err == nil || !strings.Contains(err.Error(), "batch file") {
		t.Fatalf("a batch file as the command = %v", err)
	}
	// A program that is not on the device.
	if _, err := client.StartAgentLogin(client.LoginRequest{Kind: client.KindCodexSubscription}, look); err == nil || !strings.Contains(err.Error(), "was not found on this device") {
		t.Fatalf("codex without codex = %v", err)
	}
	if rest := left(t, runtime); len(rest) != 0 {
		t.Fatalf("a refused login left a directory: %v", rest)
	}
}

// TestLoginEnvironments: the command runs with the person's environment,
// its configuration directory pointed at the private one, and nothing that
// would make it use another credential.
func TestLoginEnvironments(t *testing.T) {
	// Every variable of Claude Code's own goes, not a list of known ones:
	// a refresh token would finish the login without a person, another
	// storage directory would put it into the person's own files, and the
	// switches of the sign-in service would send it elsewhere.
	env := client.ClaudeLoginEnv([]string{"HOME=/h", "CLAUDE_CONFIG_DIR=/old", "ANTHROPIC_API_KEY=k", "ANTHROPIC_BASE_URL=u", "CLAUDE_CODE_OAUTH_TOKEN=t", "CLAUDE_CODE_USE_BEDROCK=1",
		"CLAUDE_CODE_OAUTH_REFRESH_TOKEN=r", "CLAUDE_CODE_OAUTH_SCOPES=s", "CLAUDE_SECURESTORAGE_CONFIG_DIR=/own", "CLAUDE_CODE_OAUTH_CLIENT_ID=c", "CLAUDE_CODE_CUSTOM_OAUTH_URL=https://x",
		"CLAUDE_LOCAL_OAUTH_API_BASE=http://l", "USE_STAGING_OAUTH=1", "USE_LOCAL_OAUTH=1", "PATH=/bin", "HTTPS_PROXY=http://proxy"}, "/private")
	if got := strings.Join(env, " "); got != "HOME=/h PATH=/bin HTTPS_PROXY=http://proxy CLAUDE_CONFIG_DIR=/private" {
		t.Fatalf("claude env = %q", got)
	}
	// Names are compared as Windows reads them, without regard to case;
	// and what a login needs to reach its provider through a proxy that
	// inspects TLS, or to start at all on Windows, stays.
	env = client.ClaudeLoginEnv([]string{"claude_code_oauth_refresh_token=r", "Anthropic_Api_Key=k", "CLAUDE_CODE_CLIENT_CERT=/c.pem", "CLAUDE_CODE_CLIENT_KEY=/k.pem",
		"CLAUDE_CODE_GIT_BASH_PATH=C:/bash.exe"}, "/private")
	if got := strings.Join(env, " "); got != "CLAUDE_CODE_CLIENT_CERT=/c.pem CLAUDE_CODE_CLIENT_KEY=/k.pem CLAUDE_CODE_GIT_BASH_PATH=C:/bash.exe CLAUDE_CONFIG_DIR=/private" {
		t.Fatalf("claude env, the kept and the lower case = %q", got)
	}
	env = client.CodexLoginEnv([]string{"HOME=/h", "CODEX_HOME=/old", "OPENAI_API_KEY=k", "CODEX_SANDBOX=x", "codex_home=/lower", "CODEX_CA_CERTIFICATE=/ca.pem", "PATH=/bin"}, "/private")
	if got := strings.Join(env, " "); got != "HOME=/h CODEX_CA_CERTIFICATE=/ca.pem PATH=/bin CODEX_HOME=/private" {
		t.Fatalf("codex env = %q", got)
	}
}

// TestFindLoginProgram: an application started from a desktop gets a PATH
// without the places an agent is installed to; the command is looked for
// there too.
func TestFindLoginProgram(t *testing.T) {
	if os.PathSeparator != '/' {
		t.Skip("the stand-in is a shell script")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("PATH", t.TempDir())
	if _, err := client.FindLoginProgram("claude"); err == nil {
		t.Fatal("a command that is nowhere was found")
	}
	bin := filepath.Join(home, ".local", "bin")
	if err := os.MkdirAll(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, "claude"), []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	if got, err := client.FindLoginProgram("claude"); err != nil || got != filepath.Join(bin, "claude") {
		t.Fatalf("found %q, %v", got, err)
	}
}
