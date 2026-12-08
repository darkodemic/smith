package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/darkodemic/smith/internal/codexauth"
)

// fakeCodexRevoke stands in for the issuer's revoke endpoint.
type fakeCodexRevoke struct {
	mu      sync.Mutex
	revoked []string
}

func (f *fakeCodexRevoke) Revoke(_ context.Context, l *codexauth.Login) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.revoked = append(f.revoked, l.AccountID)
	return nil
}

func (f *fakeCodexRevoke) list() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.revoked...)
}

// fakeCodexScript is a `codex` that does what `codex login` leaves behind:
// auth.json in CODEX_HOME with unsigned tokens for the account the test
// sets in the environment.
const fakeCodexScript = `#!/bin/sh
echo "args=$*" >> "$FAKE_CODEX_LOG"
echo "home=$CODEX_HOME" >> "$FAKE_CODEX_LOG"
if env | grep -q '^OPENAI_API_KEY='; then echo "leaked=OPENAI_API_KEY" >> "$FAKE_CODEX_LOG"; fi
[ "$1" = "login" ] || exit 3
[ -n "$FAKE_CODEX_FAIL" ] && exit 1
b64() { printf '%s' "$1" | base64 -w0 | tr '+/' '-_' | tr -d '='; }
H=$(b64 '{"alg":"RS256"}')
ACCESS="$H.$(b64 "{\"exp\":4102444800,\"https://api.openai.com/auth\":{\"chatgpt_account_id\":\"$FAKE_CODEX_ACCOUNT\",\"chatgpt_plan_type\":\"team\"},\"https://api.openai.com/profile\":{\"email\":\"$FAKE_CODEX_ACCOUNT@example.com\"}}").$(b64 sig)"
ID="$H.$(b64 '{"exp":4102444800}').$(b64 sig)"
umask 077
printf '%s' "{\"auth_mode\":\"chatgpt\",\"OPENAI_API_KEY\":null,\"tokens\":{\"id_token\":\"$ID\",\"access_token\":\"$ACCESS\",\"refresh_token\":\"rt.1.$FAKE_CODEX_ACCOUNT\",\"account_id\":\"$FAKE_CODEX_ACCOUNT\"},\"last_refresh\":\"2026-11-16T15:02:18Z\"}" > "$CODEX_HOME/auth.json"
`

func installFakeCodex(t *testing.T) string {
	t.Helper()
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "codex"), []byte(fakeCodexScript), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	log := filepath.Join(t.TempDir(), "codex.log")
	t.Setenv("FAKE_CODEX_LOG", log)
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())
	old := stdinIsTerminal
	stdinIsTerminal = func() bool { return true }
	t.Cleanup(func() { stdinIsTerminal = old })
	return log
}

func TestAuthAddCodexLoginSignsInThroughCodex(t *testing.T) {
	h := newCLIHarness(t)
	log := installFakeCodex(t)
	t.Setenv("OPENAI_API_KEY", "must-not-reach-codex")
	t.Setenv("FAKE_CODEX_ACCOUNT", "acct-1")

	out := h.mustRunAll("-v", "auth", "add", "chatgpt", "--type", "codex-subscription")
	for _, want := range []string{"registered profile chatgpt (acct-1@example.com (team plan))", "codex-login"} {
		if !strings.Contains(out, want) {
			t.Fatalf("add output lacks %q:\n%s", want, out)
		}
	}
	got := readLog(t, log)
	if !strings.Contains(got, "args=login") || strings.Contains(got, "leaked=") || strings.Contains(got, "home="+os.Getenv("HOME")) {
		t.Fatalf("codex was run wrongly:\n%s", got)
	}
	list := h.mustRunAll("auth", "list")
	if !strings.Contains(list, "codex-subscription") || !strings.Contains(list, "codex-login") {
		t.Fatalf("list = %s", list)
	}
	check := h.mustRunAll("auth", "check", "chatgpt")
	if !strings.Contains(check, "acct-1@example.com (team plan), account acct-1") || !strings.Contains(check, "refreshes it in the sandbox") {
		t.Fatalf("check = %s", check)
	}
	// Flags of the other forms are refused before anything runs.
	for _, c := range [][]string{
		{"auth", "add", "x", "--type", "codex-subscription", "--secret-stdin"},
		{"auth", "add", "x", "--type", "codex-subscription", "--credential", "setup-token"},
		{"auth", "add", "x", "--type", "codex-subscription", "--email", "a@example.com"},
	} {
		if _, errOut, code := h.runStdin("", c...); code == 0 || !strings.Contains(errOut, "codex") {
			t.Fatalf("%v: code %d, stderr %s", c, code, errOut)
		}
	}
	// Removal revokes the login at its issuer.
	out = h.mustRunAll("auth", "remove", "chatgpt", "--force")
	if !strings.Contains(out, "revoked") || strings.Join(h.codex.list(), ",") != "acct-1" {
		t.Fatalf("remove = %s (revoked %v)", out, h.codex.list())
	}
}

func TestAuthAddCodexLoginFromHostSharesTheFile(t *testing.T) {
	h := newCLIHarness(t)
	installFakeCodex(t)
	t.Setenv("FAKE_CODEX_ACCOUNT", "acct-host")
	// The host's login is what `codex login` wrote into CODEX_HOME.
	home := t.TempDir()
	t.Setenv("CODEX_HOME", home)
	if _, errOut, code := h.runStdin("", "auth", "add", "shared", "--type", "codex-subscription", "--from-host"); code == 0 || !strings.Contains(errOut, "no Codex login") {
		t.Fatalf("without a host login: %d %s", code, errOut)
	}
	// Run the fake once to produce the file where --from-host looks.
	if _, errOut, code := h.runStdin("", "auth", "add", "fresh", "--type", "codex-subscription"); code != 0 {
		t.Fatalf("fresh login: %s", errOut)
	}
	// The fresh login used a private directory, so the host still has none.
	if _, errOut, code := h.runStdin("y\n", "auth", "add", "shared", "--type", "codex-subscription", "--from-host"); code == 0 || !strings.Contains(errOut, "no Codex login") {
		t.Fatalf("a browser login must not touch the host's directory: %d %s", code, errOut)
	}
	login := exec.Command("codex", "login")
	login.Env = append(os.Environ(), "FAKE_CODEX_LOG=/dev/null", "CODEX_HOME="+home)
	if out, err := login.CombinedOutput(); err != nil {
		t.Fatalf("host login: %v %s", err, out)
	}
	if _, errOut, code := h.runStdin("n\n", "auth", "add", "shared", "--type", "codex-subscription", "--from-host"); code == 0 || !strings.Contains(errOut, "left alone") {
		t.Fatalf("declined: %d %s", code, errOut)
	}
	out := h.mustRunStdinAll("y\n", "auth", "add", "shared", "--type", "codex-subscription", "--from-host")
	if !strings.Contains(out, "registered profile shared (acct-host@example.com (team plan))") || !strings.Contains(out, "shared between Codex on this machine") {
		t.Fatalf("from host = %s", out)
	}
	if _, err := os.Stat(filepath.Join(home, "auth.json")); err != nil {
		t.Fatalf("the host's login must stay: %v", err)
	}
}
