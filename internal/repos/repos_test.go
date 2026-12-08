package repos

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/darkodemic/smith/internal/gitenv"
	"github.com/darkodemic/smith/internal/ops"
)

func TestNormalizeRewritesSSHOriginsToHTTPS(t *testing.T) {
	cases := map[string]string{
		"git@github.com:octocat/Hello-World.git":       "https://github.com/octocat/Hello-World",
		"git@github.com:octocat/Hello-World":           "https://github.com/octocat/Hello-World",
		"ssh://git@github.com/octocat/Hello-World.git": "https://github.com/octocat/Hello-World",
		"ssh://git@GitLab.com/group/sub/project.git":   "https://gitlab.com/group/sub/project",
		"https://github.com/octocat/Hello-World.git":   "https://github.com/octocat/Hello-World.git",
		"https://github.com/octocat/Hello-World":       "https://github.com/octocat/Hello-World",
		"  git@bitbucket.org:team/repo.git  ":          "https://bitbucket.org/team/repo",
	}
	for in, want := range cases {
		got, err := Normalize(in)
		if err != nil || got != want {
			t.Errorf("Normalize(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	refused := []string{
		"",
		"http://github.com/octocat/Hello-World",
		"git://github.com/octocat/Hello-World.git",
		"file:///home/alice/Projects/x",
		"/home/alice/Projects/x",
		"../relative",
		"ssh://git@github.com:2222/octocat/Hello-World.git",
		"ssh://git@github.com/",
		"git@github.com:",
		"https://user:secret@github.com/octocat/Hello-World",
	}
	for _, in := range refused {
		if got, err := Normalize(in); ops.CategoryOf(err) != ops.CategoryInvalidInput {
			t.Errorf("Normalize(%q) = %q, %v; want invalid_input", in, got, err)
		}
	}
}

func TestParseFlagGrammar(t *testing.T) {
	s, err := ParseFlag("https://github.com/octocat/Hello-World")
	if err != nil || s.Name != "Hello-World" || s.URL != "https://github.com/octocat/Hello-World" || s.Ref != "" {
		t.Fatalf("plain = %+v %v", s, err)
	}
	s, err = ParseFlag("https://github.com/octocat/Spoon-Knife.git#main")
	if err != nil || s.Name != "Spoon-Knife" || s.Ref != "main" || s.URL != "https://github.com/octocat/Spoon-Knife.git" {
		t.Fatalf("ref = %+v %v", s, err)
	}
	s, err = ParseFlag("api-v2=https://github.com/org/api#release/2.0")
	if err != nil || s.Name != "api-v2" || s.Ref != "release/2.0" || s.URL != "https://github.com/org/api" {
		t.Fatalf("named = %+v %v", s, err)
	}
	for name, bad := range map[string]string{
		"empty":            "",
		"ssh":              "git@github.com:org/api.git",
		"http":             "http://github.com/org/api",
		"credentials":      "https://x:y@github.com/org/api",
		"query":            "https://github.com/org/api?x=1",
		"empty ref":        "https://github.com/org/api#",
		"bad ref":          "https://github.com/org/api#a..b",
		"flag-like ref":    "https://github.com/org/api#-x",
		"bad name":         ".hidden=https://github.com/org/api",
		"dash name":        "-x=https://github.com/org/api",
		"space in name":    "a b=https://github.com/org/api",
		"no path":          "https://github.com/",
		"local path":       "/home/alice/Projects/x",
		"whitespace":       "https://github.com/org/api x",
		"dot only segment": "https://github.com/org/.git",
	} {
		if _, err := ParseFlag(bad); ops.CategoryOf(err) != ops.CategoryInvalidInput {
			t.Errorf("%s: ParseFlag(%q) = %v, want invalid_input", name, bad, err)
		}
	}
}

func TestFinalizeNamesDuplicatesAndPrimary(t *testing.T) {
	list, err := ParseFlags([]string{"https://github.com/org/api", "https://github.com/org/web#main", "https://github.com/org/shared-libs"}, "")
	if err != nil || len(list) != 3 || !list[0].Primary || list[1].Primary || list[2].Primary {
		t.Fatalf("default primary must be the first: %+v %v", list, err)
	}
	list, err = ParseFlags([]string{"https://github.com/org/api", "https://github.com/org/web"}, "web")
	if err != nil || list[0].Primary || !list[1].Primary {
		t.Fatalf("--primary web = %+v %v", list, err)
	}
	if _, err := ParseFlags([]string{"https://github.com/org/api"}, "ghost"); ops.CategoryOf(err) != ops.CategoryInvalidInput {
		t.Fatalf("unknown primary = %v", err)
	}
	if _, err := ParseFlags(nil, "api"); ops.CategoryOf(err) != ops.CategoryInvalidInput {
		t.Fatalf("primary without repos = %v", err)
	}
	// Two repositories named api collide; renaming one resolves it.
	_, err = ParseFlags([]string{"https://github.com/org/api", "https://github.com/other/api"}, "")
	if ops.CategoryOf(err) != ops.CategoryInvalidInput || !strings.Contains(err.Error(), "/workspace/api") {
		t.Fatalf("duplicate names = %v", err)
	}
	list, err = ParseFlags([]string{"https://github.com/org/api", "api-other=https://github.com/other/api"}, "api-other")
	if err != nil || list[1].Name != "api-other" || !list[1].Primary {
		t.Fatalf("renamed duplicate = %+v %v", list, err)
	}
	// Finalize re-validates a list that arrived over the wire.
	if _, err := Finalize([]Spec{{Name: "ok", URL: "http://x/y"}}, ""); ops.CategoryOf(err) != ops.CategoryInvalidInput {
		t.Fatalf("finalize must re-check URLs: %v", err)
	}
	if _, err := Finalize([]Spec{{Name: "a", URL: "https://x/a", Primary: true}, {Name: "b", URL: "https://x/b", Primary: true}}, ""); ops.CategoryOf(err) != ops.CategoryInvalidInput {
		t.Fatalf("two primaries = %v", err)
	}
	if _, err := Finalize([]Spec{{Name: "a", URL: "https://x/a", Primary: true}, {Name: "b", URL: "https://x/b"}}, "b"); ops.CategoryOf(err) != ops.CategoryInvalidInput {
		t.Fatalf("primary conflict = %v", err)
	}
	empty, err := Finalize(nil, "")
	if err != nil || empty != nil {
		t.Fatalf("empty list = %v %v", empty, err)
	}
	if p := Primary(list); p == nil || p.Name != "api-other" {
		t.Fatalf("Primary = %+v", p)
	}
	if got := Describe(Spec{Name: "api", URL: "https://x/api", Ref: "main"}); got != "https://x/api#main -> /workspace/api" {
		t.Fatalf("Describe = %q", got)
	}
}

func gitInit(t *testing.T, dir, origin string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) {
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		cmd.Env = append(gitenv.Environ(), "GIT_TERMINAL_PROMPT=0", "HOME="+t.TempDir())
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	run("init", "-q")
	if origin != "" {
		run("remote", "add", "origin", origin)
	}
}

func TestScanFindsCheckoutsAndNormalizesOrigins(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not on PATH")
	}
	root := t.TempDir()
	gitInit(t, filepath.Join(root, "api"), "git@github.com:acme/api.git")
	gitInit(t, filepath.Join(root, "web"), "https://github.com/acme/web.git")
	gitInit(t, filepath.Join(root, "group", "deep", "shared"), "ssh://git@github.com/acme/shared.git")
	gitInit(t, filepath.Join(root, "no-origin"), "")
	// Too deep: depth 4 is not visited.
	gitInit(t, filepath.Join(root, "a", "b", "c", "toodeep"), "git@github.com:acme/toodeep.git")
	// Hidden directories are skipped.
	gitInit(t, filepath.Join(root, ".cache", "hidden"), "git@github.com:acme/hidden.git")
	// Nested checkout inside a checkout is not descended into.
	gitInit(t, filepath.Join(root, "api", "vendor", "nested"), "git@github.com:acme/nested.git")

	res, err := Scan(context.Background(), root, nil)
	if err != nil {
		t.Fatal(err)
	}
	specs := res.Specs()
	if len(specs) != 3 {
		t.Fatalf("scan = %+v", res)
	}
	want := map[string]string{"api": "https://github.com/acme/api", "shared": "https://github.com/acme/shared", "web": "https://github.com/acme/web.git"}
	for _, s := range specs {
		if want[s.Name] != s.URL {
			t.Errorf("scanned %s = %s, want %s", s.Name, s.URL, want[s.Name])
		}
	}
	if len(res.Skipped) != 1 || !strings.Contains(res.Skipped[0], "no-origin") {
		t.Fatalf("skipped = %v", res.Skipped)
	}
	// Explicit --repo entries win over scanned ones with the same URL.
	merged := Merge([]Spec{{Name: "api-main", URL: "https://github.com/acme/api", Ref: "main"}}, specs)
	if len(merged) != 3 || merged[0].Name != "api-main" || merged[0].Ref != "main" {
		t.Fatalf("merged = %+v", merged)
	}
	final, err := Finalize(merged, "api-main")
	if err != nil || !final[0].Primary {
		t.Fatalf("finalize merged = %+v %v", final, err)
	}

	// An origin that cannot be rewritten refuses the scan and names the checkout.
	bad := t.TempDir()
	gitInit(t, filepath.Join(bad, "local"), "/srv/git/local.git")
	if _, err := Scan(context.Background(), bad, nil); ops.CategoryOf(err) != ops.CategoryInvalidInput || !strings.Contains(err.Error(), "local") {
		t.Fatalf("unnormalizable origin = %v", err)
	}
	// No checkouts at all is an error too.
	if _, err := Scan(context.Background(), t.TempDir(), nil); ops.CategoryOf(err) != ops.CategoryInvalidInput {
		t.Fatalf("empty dir = %v", err)
	}
	if _, err := Scan(context.Background(), filepath.Join(root, "nope"), nil); ops.CategoryOf(err) != ops.CategoryInvalidInput {
		t.Fatalf("missing dir = %v", err)
	}
}

func TestScanUsesTheInjectedRemote(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{"one", "two"} {
		if err := os.MkdirAll(filepath.Join(root, name, ".git"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	remote := func(_ context.Context, dir string) (string, error) {
		return "git@example.org:team/" + filepath.Base(dir) + ".git", nil
	}
	res, err := Scan(context.Background(), root, remote)
	if err != nil || len(res.Repos) != 2 || res.Repos[0].Spec.URL != "https://example.org/team/one" || res.Repos[1].Dir != filepath.Join(root, "two") {
		t.Fatalf("scan = %+v %v", res, err)
	}
}

// TestCheckCountLimitsOneRequest: MaxRepos is the bound of a list a client
// sends, and --no-repo-limit lifts it.
func TestCheckCountLimitsOneRequest(t *testing.T) {
	if err := CheckCount(MaxRepos, false); err != nil {
		t.Fatalf("CheckCount(MaxRepos) = %v", err)
	}
	err := CheckCount(MaxRepos+1, false)
	if ops.CategoryOf(err) != ops.CategoryInvalidInput || !strings.Contains(err.Error(), "at most 1024") {
		t.Fatalf("CheckCount(MaxRepos+1) = %v", err)
	}
	if err := CheckCount(MaxRepos+1, true); err != nil {
		t.Fatalf("CheckCount(MaxRepos+1, noLimit) = %v", err)
	}
}
