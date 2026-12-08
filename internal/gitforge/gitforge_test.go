package gitforge

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestDeriveForgeAndDefaults(t *testing.T) {
	cases := map[string]struct{ forge, user string }{
		"github.com":         {ForgeGitHub, "x-access-token"},
		"GitHub.com.":        {ForgeGitHub, "x-access-token"},
		"gitlab.com":         {ForgeGitLab, "oauth2"},
		"gitlab.example.com": {ForgeGeneric, ""},
		"codeberg.org":       {ForgeGeneric, ""},
	}
	for host, want := range cases {
		forge := DeriveForge(host)
		if forge != want.forge || DefaultUsername(forge) != want.user {
			t.Errorf("%s: forge %s user %q", host, forge, DefaultUsername(forge))
		}
	}
	if _, err := NormalizeHost("https://github.com"); err == nil {
		t.Fatal("scheme in host must be refused")
	}
	if _, err := NormalizeHost("github.com:443"); err == nil {
		t.Fatal("port in host must be refused")
	}
	if h, err := NormalizeHost(" GitHub.com "); err != nil || h != "github.com" {
		t.Fatalf("normalize = %q %v", h, err)
	}
}

func TestParseExpiryDays(t *testing.T) {
	for in, want := range map[string]int{"": 365, "365": 365, "1": 1, "366": 366, " 30 ": 30} {
		if got, err := ParseExpiryDays(in); err != nil || got != want {
			t.Errorf("%q = %d %v", in, got, err)
		}
	}
	for _, in := range []string{"none", "never", "0", "-1", "367", "abc", "30d", "1.5"} {
		if _, err := ParseExpiryDays(in); err == nil {
			t.Errorf("%q must be refused", in)
		}
	}
	now := time.Date(2026, 9, 9, 10, 30, 0, 0, time.UTC)
	if got := ExpiresAt(now, 365); got != time.Date(2027, 9, 9, 10, 30, 0, 0, time.UTC) {
		t.Fatalf("ExpiresAt = %s", got)
	}
}

func TestParseRepo(t *testing.T) {
	good := map[string]Repo{
		"acme/api":           {"acme", "api"},
		"acme/api.git":       {"acme", "api"},
		" acme/web/ ":        {"acme", "web"},
		"group/sub/project":  {"group/sub", "project"},
		"Owner-1/repo_name":  {"Owner-1", "repo_name"},
		"owner/dot.repo.git": {"owner", "dot.repo"},
	}
	for in, want := range good {
		if got, err := ParseRepo(in); err != nil || got != want {
			t.Errorf("%q = %+v %v", in, got, err)
		}
	}
	for _, in := range []string{"", "api", "/api", "acme/", "acme//api", "acme/../api", "fir ma/api", "acme/a b", "acme/.."} {
		if _, err := ParseRepo(in); err == nil {
			t.Errorf("%q must be refused", in)
		}
	}
	if got, err := ParseRepoStrings([]string{"acme/web", "acme/api"}); err != nil || len(got) != 2 || got[0].Name != "web" {
		t.Fatalf("ParseRepoStrings = %+v %v", got, err)
	}
	if _, err := ParseRepoStrings([]string{"acme/web", "bad"}); err == nil {
		t.Fatal("an invalid stored entry must be refused")
	}
}

func TestParseRemoteSharesTheProjectAddNormalization(t *testing.T) {
	cases := map[string]string{
		"https://github.com/acme/api.git":         "github.com acme/api",
		"https://github.com/acme/api":             "github.com acme/api",
		"ssh://git@github.com/acme/api.git":       "github.com acme/api",
		"git@github.com:acme/api.git":             "github.com acme/api",
		"git@GitHub.com:acme/api":                 "github.com acme/api",
		"deploy@gitlab.example.com:grp/sub/p.git": "gitlab.example.com grp/sub/p",
		"https://gitlab.com/grp/sub/p":            "gitlab.com grp/sub/p",
	}
	for in, want := range cases {
		r, err := ParseRemote(in)
		if err != nil {
			t.Errorf("%q: %v", in, err)
			continue
		}
		if got := r.Host + " " + r.Repo.String(); got != want {
			t.Errorf("%q = %q, want %q", in, got, want)
		}
	}
	if r, _ := ParseRemote("git@github.com:acme/api.git"); r.HTTPSURL() != "https://github.com/acme/api" {
		t.Fatalf("HTTPSURL = %s", r.HTTPSURL())
	}
	// Refused: not a URL, http, file, local path, credentials in the URL, no repository path.
	for _, in := range []string{"", "acme/api", "github.com/acme/api", "/home/me/repo", "file:///home/me/repo", "http://github.com/acme/api", "https://user:pw@github.com/acme/api", "https://github.com/api", "ftp://github.com/a/b", "git@github.com"} {
		if _, err := ParseRemote(in); err == nil {
			t.Errorf("%q must be refused", in)
		}
	}
	// A bare OWNER/NAME gets the URL form to use instead.
	if _, err := ParseRemote("acme/api"); err == nil || !strings.Contains(err.Error(), "https://HOST/acme/api") {
		t.Fatalf("bare owner/name = %v", err)
	}
}

func TestHostsReposAndSingleOwner(t *testing.T) {
	var remotes []Remote
	for _, u := range []string{"git@github.com:acme/api.git", "https://github.com/acme/web", "https://github.com/acme/api", "git@github.com:someone/else.git", "git@gitlab.com:acme/gl.git"} {
		r, err := ParseRemote(u)
		if err != nil {
			t.Fatal(err)
		}
		remotes = append(remotes, r)
	}
	if got := strings.Join(HostsOf(remotes), ","); got != "github.com,gitlab.com" {
		t.Fatalf("hosts = %s", got)
	}
	if got := strings.Join(RepoStrings(ReposOn(remotes, "github.com")), ","); got != "acme/api,acme/web,someone/else" {
		t.Fatalf("repos on github.com = %s (duplicates must collapse, order sorted)", got)
	}
	if got := ReposOn(remotes, "codeberg.org"); len(got) != 0 {
		t.Fatalf("repos on an absent host = %v", got)
	}
	// Two owners: the error lists the groups and suggests one profile per owner; no flag is named.
	_, err := SingleOwner(ReposOn(remotes, "github.com"))
	if err == nil || !strings.Contains(err.Error(), "exactly one resource owner") || !strings.Contains(err.Error(), "acme: acme/api, acme/web") || !strings.Contains(err.Error(), "someone: someone/else") || !strings.Contains(err.Error(), "one profile per owner") || strings.Contains(err.Error(), "--owner") {
		t.Fatalf("two owners = %v", err)
	}
	if owner, err := SingleOwner(ReposOn(remotes, "gitlab.com")); err != nil || owner != "acme" {
		t.Fatalf("single owner = %q %v", owner, err)
	}
	if owner, err := SingleOwner(nil); err != nil || owner != "" {
		t.Fatalf("no repositories = %q %v", owner, err)
	}
}

func TestGitHubTemplateURLMatchesTheADR(t *testing.T) {
	repos := []Repo{{"acme", "api"}, {"acme", "web"}}
	perms := DefaultPermissions(ForgeGitHub, false)
	u := GitHubTemplateURL("", "gh-work", "acme", repos, 365, perms)
	want := "https://github.com/settings/personal-access-tokens/new?name=smith-gh-work&description=Smith+git-forge+profile+gh-work.+Select%3A+acme%2Fapi%2C+acme%2Fweb&target_name=acme&expires_in=365&contents=write&pull_requests=write&issues=read&actions=read&statuses=read"
	if u != want {
		t.Fatalf("url =\n%s\nwant\n%s", u, want)
	}
	withWF := GitHubTemplateURL("", "gh-work", "acme", repos, 30, DefaultPermissions(ForgeGitHub, true))
	if !strings.HasSuffix(withWF, "&statuses=read&workflows=write") || !strings.Contains(withWF, "expires_in=30") {
		t.Fatalf("workflows url = %s", withWF)
	}
	if !HasPermission(DefaultPermissions(ForgeGitHub, true), WorkflowsWrite) || HasPermission(perms, WorkflowsWrite) {
		t.Fatal("HasPermission")
	}
	// The signing permission is an account permission and comes last.
	signing := WithSigningPermission(ForgeGitHub, perms)
	if u := GitHubTemplateURL("", "gh-me", "", nil, 365, signing); !strings.HasSuffix(u, "&statuses=read&git_signing_ssh_public_keys=write") {
		t.Fatalf("signing url = %s", u)
	}
	if len(WithSigningPermission(ForgeGitHub, signing)) != len(signing) || len(WithSigningPermission(ForgeGitLab, perms)) != len(perms) || len(perms) != 5 {
		t.Fatal("WithSigningPermission must add the permission once and only on GitHub")
	}
	// Enterprise host.
	if u := GitHubTemplateURL("ghe.example.com", "x", "o", nil, 1, nil); !strings.HasPrefix(u, "https://ghe.example.com/settings/personal-access-tokens/new?name=smith-x&") {
		t.Fatalf("enterprise url = %s", u)
	}
	// No repositories: no target_name (the form defaults to the user) and a
	// description that says what to pick.
	noRepos := GitHubTemplateURL("", "gh-test", "", nil, 365, perms)
	if strings.Contains(noRepos, "target_name") || !strings.Contains(noRepos, "description=Smith+git-forge+profile+gh-test.+Select+the+repositories+its+sandboxes+may+reach.&expires_in=365&contents=write") {
		t.Fatalf("no-repos url = %s", noRepos)
	}
	// Name and description limits.
	long := strings.Repeat("a", 48)
	if n := TokenName(long); len(n) != MaxTokenNameLen {
		t.Fatalf("token name length %d", len(n))
	}
	var many []Repo
	for i := 0; i < 200; i++ {
		many = append(many, Repo{"acme", strings.Repeat("r", 20) + "-" + strings.Repeat("x", 3)})
	}
	if d := Description("x", many); len(d) != MaxTokenDescriptionLen || !strings.HasSuffix(d, "...") {
		t.Fatalf("description length %d", len(d))
	}
	gl := GitLabTemplateURL("gitlab.com", "gl-work", repos)
	if gl != "https://gitlab.com/-/user_settings/personal_access_tokens?name=smith-gl-work&description=Smith+git-forge+profile+gl-work.+Select%3A+acme%2Fapi%2C+acme%2Fweb&scopes=api,write_repository" {
		t.Fatalf("gitlab url = %s", gl)
	}
	if p := DefaultPermissions(ForgeGitLab, true); strings.Join(p, " ") != "api=scope write_repository=scope" {
		t.Fatalf("gitlab perms = %v", p)
	}
	if p := DefaultPermissions(ForgeGeneric, true); len(p) != 0 {
		t.Fatalf("generic perms = %v", p)
	}
	for _, ok := range []string{"contents=write", "api=scope"} {
		if !ValidPermission(ok) {
			t.Errorf("%q must be valid", ok)
		}
	}
	for _, bad := range []string{"contents", "=write", "Contents=write", "contents=full"} {
		if ValidPermission(bad) {
			t.Errorf("%q must be invalid", bad)
		}
	}
}

func TestHTTPVerifierGitHub(t *testing.T) {
	var seenAuth, seenAccept, seenVersion string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenAuth, seenAccept, seenVersion = r.Header.Get("Authorization"), r.Header.Get("Accept"), r.Header.Get("X-GitHub-Api-Version")
		switch r.URL.Path {
		case "/repos/acme/api":
			_ = json.NewEncoder(w).Encode(map[string]any{"permissions": map[string]bool{"push": true, "pull": true}})
		case "/repos/acme/readonly":
			_ = json.NewEncoder(w).Encode(map[string]any{"permissions": map[string]bool{"push": false, "pull": true}})
		case "/repos/acme/hidden":
			w.WriteHeader(http.StatusNotFound)
		case "/repos/acme/badtoken":
			w.WriteHeader(http.StatusUnauthorized)
		default:
			w.WriteHeader(http.StatusInternalServerError)
		}
	}))
	defer srv.Close()
	v := HTTPVerifier{Client: srv.Client(), GitHubAPI: srv.URL}
	ctx := context.Background()
	if err := v.VerifyPush(ctx, VerifyRequest{Forge: ForgeGitHub, Host: "github.com", Repo: Repo{"acme", "api"}, Token: "github_pat_FAKE"}); err != nil {
		t.Fatalf("push ok repo: %v", err)
	}
	if seenAuth != "Bearer github_pat_FAKE" || seenAccept != "application/vnd.github+json" || seenVersion != "2022-11-28" {
		t.Fatalf("headers = %q %q %q", seenAuth, seenAccept, seenVersion)
	}
	for name, want := range map[string]string{"readonly": "no push access", "hidden": "404", "badtoken": "401", "boom": "HTTP 500"} {
		err := v.VerifyPush(ctx, VerifyRequest{Forge: ForgeGitHub, Host: "github.com", Repo: Repo{"acme", name}, Token: "t"})
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", name, err)
		}
		if err != nil && strings.Contains(err.Error(), "github_pat") {
			t.Errorf("token leaked into the error: %v", err)
		}
	}
	lines, err := VerifyAll(ctx, v, ForgeGitHub, "github.com", "t", []Repo{{"acme", "api"}, {"acme", "readonly"}})
	if err == nil || len(lines) != 2 || lines[0] != "acme/api push OK" || !strings.HasPrefix(lines[1], "acme/readonly push FAILED") {
		t.Fatalf("VerifyAll = %v %v", lines, err)
	}
	if _, err := VerifyAll(ctx, v, ForgeGeneric, "example.com", "t", []Repo{{"a", "b"}}); err != ErrVerifyUnsupported {
		t.Fatalf("generic = %v", err)
	}
	if v.githubAPI("ghe.example.com") != srv.URL || (HTTPVerifier{}).githubAPI("ghe.example.com") != "https://ghe.example.com/api/v3" || (HTTPVerifier{}).githubAPI("github.com") != "https://api.github.com" {
		t.Fatal("github api base derivation")
	}
}

func TestHTTPVerifierGitLab(t *testing.T) {
	var seenToken, seenPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenToken, seenPath = r.Header.Get("PRIVATE-TOKEN"), r.URL.EscapedPath()
		switch r.URL.EscapedPath() {
		case "/projects/grp%2Fsub%2Fapi":
			_ = json.NewEncoder(w).Encode(map[string]any{"permissions": map[string]any{"project_access": map[string]int{"access_level": 40}, "group_access": nil}})
		case "/projects/grp%2Freporter":
			_ = json.NewEncoder(w).Encode(map[string]any{"permissions": map[string]any{"project_access": map[string]int{"access_level": 20}, "group_access": nil}})
		case "/projects/grp%2Fnoperms":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": 1})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	v := HTTPVerifier{Client: srv.Client(), GitLabAPI: srv.URL}
	ctx := context.Background()
	if err := v.VerifyPush(ctx, VerifyRequest{Forge: ForgeGitLab, Host: "gitlab.com", Repo: Repo{"grp/sub", "api"}, Token: "glpat-FAKE"}); err != nil {
		t.Fatalf("gitlab ok: %v", err)
	}
	if seenToken != "glpat-FAKE" || seenPath != "/projects/grp%2Fsub%2Fapi" {
		t.Fatalf("request = %q %q", seenToken, seenPath)
	}
	if err := v.VerifyPush(ctx, VerifyRequest{Forge: ForgeGitLab, Host: "gitlab.com", Repo: Repo{"grp", "noperms"}, Token: "t"}); err != nil {
		t.Fatalf("200 without permissions must pass per the ADR: %v", err)
	}
	if err := v.VerifyPush(ctx, VerifyRequest{Forge: ForgeGitLab, Host: "gitlab.com", Repo: Repo{"grp", "reporter"}, Token: "t"}); err == nil || !strings.Contains(err.Error(), "access level 20") {
		t.Fatalf("reporter = %v", err)
	}
	if err := v.VerifyPush(ctx, VerifyRequest{Forge: ForgeGitLab, Host: "gitlab.com", Repo: Repo{"grp", "missing"}, Token: "t"}); err == nil || !strings.Contains(err.Error(), "404") {
		t.Fatalf("missing = %v", err)
	}
	if (HTTPVerifier{}).gitlabAPI("gitlab.example.com") != "https://gitlab.example.com/api/v4" {
		t.Fatal("gitlab api base derivation")
	}
}

func TestHTTPVerifierGitHubToken(t *testing.T) {
	var seenAuth, seenPath string
	mode := "ok"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenAuth, seenPath = r.Header.Get("Authorization"), r.URL.Path
		switch mode {
		case "ok":
			w.Header().Set("GitHub-Authentication-Token-Expiration", "2027-03-01 10:30:00 UTC")
			_ = json.NewEncoder(w).Encode(map[string]any{"login": "alice", "id": 1})
		case "noheader":
			_ = json.NewEncoder(w).Encode(map[string]any{"login": "alice"})
		case "oddheader":
			w.Header().Set("GitHub-Authentication-Token-Expiration", "someday")
			_ = json.NewEncoder(w).Encode(map[string]any{"login": "alice"})
		case "401":
			w.WriteHeader(http.StatusUnauthorized)
		case "403":
			w.WriteHeader(http.StatusForbidden)
		case "html":
			_, _ = w.Write([]byte("<html>"))
		}
	}))
	defer srv.Close()
	v := HTTPVerifier{Client: srv.Client(), GitHubAPI: srv.URL}
	ctx := context.Background()
	req := TokenRequest{Forge: ForgeGitHub, Host: "github.com", Token: "github_pat_FAKE"}

	info, err := v.VerifyToken(ctx, req)
	if err != nil || info.Login != "alice" || info.Unverified != "" || !info.ExpiresAt.Equal(time.Date(2027, 3, 1, 10, 30, 0, 0, time.UTC)) {
		t.Fatalf("200 = %+v %v", info, err)
	}
	if seenAuth != "Bearer github_pat_FAKE" || seenPath != "/user" {
		t.Fatalf("request = %q %q", seenAuth, seenPath)
	}
	mode = "noheader"
	if info, err := v.VerifyToken(ctx, req); err != nil || !info.ExpiresAt.IsZero() || info.ExpiresRaw != "" {
		t.Fatalf("no header = %+v %v", info, err)
	}
	mode = "oddheader"
	if info, err := v.VerifyToken(ctx, req); err != nil || !info.ExpiresAt.IsZero() || info.ExpiresRaw != "someday" {
		t.Fatalf("unparsable header = %+v %v", info, err)
	}
	mode = "401"
	if _, err := v.VerifyToken(ctx, req); !errors.Is(err, ErrTokenRejected) || strings.Contains(err.Error(), "github_pat") {
		t.Fatalf("401 = %v", err)
	}
	mode = "403"
	if info, err := v.VerifyToken(ctx, req); err != nil || !strings.Contains(info.Unverified, "HTTP 403") {
		t.Fatalf("403 = %+v %v", info, err)
	}
	mode = "html"
	if info, err := v.VerifyToken(ctx, req); err != nil || info.Unverified == "" {
		t.Fatalf("non-JSON = %+v %v", info, err)
	}
	// A forge that cannot be reached is unverified, not an error.
	srv.Close()
	if info, err := v.VerifyToken(ctx, req); err != nil || info.Unverified == "" || strings.Contains(info.Unverified, "github_pat") {
		t.Fatalf("unreachable = %+v %v", info, err)
	}
	if _, err := v.VerifyToken(ctx, TokenRequest{Forge: ForgeGeneric, Host: "example.com", Token: "t"}); !errors.Is(err, ErrVerifyUnsupported) {
		t.Fatalf("generic = %v", err)
	}
	if _, err := v.VerifyToken(ctx, TokenRequest{Forge: ForgeGitHub, Host: "github.com"}); err == nil {
		t.Fatal("empty token must be refused")
	}
	for in, want := range map[string]time.Time{
		"2027-03-01 10:30:00 UTC":   time.Date(2027, 3, 1, 10, 30, 0, 0, time.UTC),
		"2027-03-01 10:30:00 +0000": time.Date(2027, 3, 1, 10, 30, 0, 0, time.UTC),
		"2027-03-01T10:30:00Z":      time.Date(2027, 3, 1, 10, 30, 0, 0, time.UTC),
		"":                          {},
		"never":                     {},
	} {
		if got := ParseGitHubExpiration(in); !got.Equal(want) {
			t.Errorf("ParseGitHubExpiration(%q) = %s, want %s", in, got, want)
		}
	}
}

func TestHTTPVerifierGitLabToken(t *testing.T) {
	var seenToken, seenPath string
	mode := "ok"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenToken, seenPath = r.Header.Get("PRIVATE-TOKEN"), r.URL.Path
		switch mode {
		case "ok":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": 42, "name": "smith-gl", "active": true, "scopes": []string{"api", "write_repository"}, "expires_at": "2027-01-15"})
		case "narrow":
			_ = json.NewEncoder(w).Encode(map[string]any{"active": true, "scopes": []string{"read_api"}, "expires_at": nil})
		case "inactive":
			_ = json.NewEncoder(w).Encode(map[string]any{"active": false, "scopes": []string{"api"}})
		case "401":
			w.WriteHeader(http.StatusUnauthorized)
		case "500":
			w.WriteHeader(http.StatusInternalServerError)
		}
	}))
	defer srv.Close()
	v := HTTPVerifier{Client: srv.Client(), GitLabAPI: srv.URL}
	ctx := context.Background()
	req := TokenRequest{Forge: ForgeGitLab, Host: "gitlab.com", Token: "glpat-FAKE"}

	info, err := v.VerifyToken(ctx, req)
	if err != nil || info.Active == nil || !*info.Active || strings.Join(info.Scopes, ",") != "api,write_repository" || len(info.Warnings) != 0 || !info.ExpiresAt.Equal(time.Date(2027, 1, 15, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("200 = %+v %v", info, err)
	}
	if seenToken != "glpat-FAKE" || seenPath != "/personal_access_tokens/self" {
		t.Fatalf("request = %q %q", seenToken, seenPath)
	}
	mode = "narrow"
	info, err = v.VerifyToken(ctx, req)
	if err != nil || len(info.Warnings) != 2 || !strings.Contains(info.Warnings[0], "api scope") || !strings.Contains(info.Warnings[1], "write_repository scope") || !info.ExpiresAt.IsZero() {
		t.Fatalf("narrow scopes = %+v %v", info, err)
	}
	mode = "inactive"
	if _, err := v.VerifyToken(ctx, req); err == nil || !strings.Contains(err.Error(), "not active") {
		t.Fatalf("inactive = %v", err)
	}
	mode = "401"
	if _, err := v.VerifyToken(ctx, req); !errors.Is(err, ErrTokenRejected) {
		t.Fatalf("401 = %v", err)
	}
	mode = "500"
	if info, err := v.VerifyToken(ctx, req); err != nil || !strings.Contains(info.Unverified, "HTTP 500") {
		t.Fatalf("500 = %+v %v", info, err)
	}
}

func TestResolveHostShorthands(t *testing.T) {
	for in, want := range map[string]string{"github": "github.com", "GitHub": "github.com", "gitlab": "gitlab.com", "github.com": "github.com", " GitLab.example.com ": "gitlab.example.com"} {
		if got, err := ResolveHost(in); err != nil || got != want {
			t.Errorf("ResolveHost(%q) = %q %v", in, got, err)
		}
	}
	for _, in := range []string{"", "https://github.com", "github.com:443", "git hub"} {
		if _, err := ResolveHost(in); err == nil {
			t.Errorf("ResolveHost(%q) must fail", in)
		}
	}
}

func TestRegisterSigningKey(t *testing.T) {
	var ghBody, glBody map[string]string
	var seenAuth, seenPrivate string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenAuth, seenPrivate = r.Header.Get("Authorization"), r.Header.Get("PRIVATE-TOKEN")
		switch r.Method + " " + r.URL.Path {
		case "POST /user/ssh_signing_keys":
			_ = json.NewDecoder(r.Body).Decode(&ghBody)
			switch ghBody["title"] {
			case "smith forbidden":
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"message":"Resource not accessible by personal access token"}`))
			case "smith exists":
				w.WriteHeader(http.StatusUnprocessableEntity)
				_, _ = w.Write([]byte(`{"message":"Validation Failed","errors":[{"message":"key is already in use"}]}`))
			case "smith badtoken":
				w.WriteHeader(http.StatusUnauthorized)
			case "smith boom":
				w.WriteHeader(http.StatusInternalServerError)
			default:
				w.WriteHeader(http.StatusCreated)
				_, _ = w.Write([]byte(`{"id": 4242, "key": "ssh-ed25519 AAAA", "title": "smith gh-x"}`))
			}
		case "POST /user/keys":
			_ = json.NewDecoder(r.Body).Decode(&glBody)
			switch glBody["title"] {
			case "smith exists":
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"message":{"fingerprint_sha256":["has already been taken"]}}`))
			case "smith forbidden":
				w.WriteHeader(http.StatusForbidden)
				_, _ = w.Write([]byte(`{"message":"403 Forbidden"}`))
			default:
				w.WriteHeader(http.StatusCreated)
				_, _ = w.Write([]byte(`{"id": 77, "usage_type": "signing"}`))
			}
		case "GET /users/acme":
			_, _ = w.Write([]byte(`{"login":"acme","type":"Organization"}`))
		case "GET /users/alice":
			_, _ = w.Write([]byte(`{"login":"alice","type":"User"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	v := HTTPVerifier{Client: srv.Client(), GitHubAPI: srv.URL, GitLabAPI: srv.URL}
	ctx := context.Background()
	reg, err := v.RegisterSigningKey(ctx, RegisterRequest{Forge: ForgeGitHub, Host: "github.com", Token: "github_pat_FAKE", Title: "smith gh-x", PublicKey: "ssh-ed25519 AAAA smith gh-x\n"})
	if err != nil || reg.ID != "4242" {
		t.Fatalf("github register = %+v %v", reg, err)
	}
	if seenAuth != "Bearer github_pat_FAKE" || ghBody["key"] != "ssh-ed25519 AAAA smith gh-x" || ghBody["title"] != "smith gh-x" {
		t.Fatalf("github request = %q %v", seenAuth, ghBody)
	}
	for title, want := range map[string]error{"smith forbidden": ErrSigningKeyForbidden, "smith exists": ErrSigningKeyExists, "smith badtoken": ErrTokenRejected} {
		_, err := v.RegisterSigningKey(ctx, RegisterRequest{Forge: ForgeGitHub, Host: "github.com", Token: "github_pat_FAKE", Title: title, PublicKey: "ssh-ed25519 AAAA"})
		if !errors.Is(err, want) {
			t.Errorf("github %s = %v, want %v", title, err, want)
		}
		if err != nil && strings.Contains(err.Error(), "github_pat") {
			t.Errorf("token leaked: %v", err)
		}
	}
	if _, err := v.RegisterSigningKey(ctx, RegisterRequest{Forge: ForgeGitHub, Host: "github.com", Token: "t", Title: "smith boom", PublicKey: "ssh-ed25519 AAAA"}); err == nil || !strings.Contains(err.Error(), "HTTP 500") {
		t.Fatalf("github 500 = %v", err)
	}
	reg, err = v.RegisterSigningKey(ctx, RegisterRequest{Forge: ForgeGitLab, Host: "gitlab.com", Token: "glpat-FAKE", Title: "smith gl-x", PublicKey: "ssh-ed25519 BBBB"})
	if err != nil || reg.ID != "77" || seenPrivate != "glpat-FAKE" || glBody["usage_type"] != "signing" || glBody["key"] != "ssh-ed25519 BBBB" {
		t.Fatalf("gitlab register = %+v %v, token %q, body %v", reg, err, seenPrivate, glBody)
	}
	for title, want := range map[string]error{"smith forbidden": ErrSigningKeyForbidden, "smith exists": ErrSigningKeyExists} {
		if _, err := v.RegisterSigningKey(ctx, RegisterRequest{Forge: ForgeGitLab, Host: "gitlab.com", Token: "t", Title: title, PublicKey: "ssh-ed25519 BBBB"}); !errors.Is(err, want) {
			t.Errorf("gitlab %s = %v, want %v", title, err, want)
		}
	}
	if _, err := v.RegisterSigningKey(ctx, RegisterRequest{Forge: ForgeGeneric, Host: "x", Token: "t", Title: "t", PublicKey: "k"}); err != ErrVerifyUnsupported {
		t.Fatalf("generic = %v", err)
	}
	if _, err := v.RegisterSigningKey(ctx, RegisterRequest{Forge: ForgeGitHub, Host: "x", Token: "", Title: "t", PublicKey: "k"}); err == nil {
		t.Fatal("empty token accepted")
	}
	org, err := v.OwnerIsOrg(ctx, "github.com", "acme")
	if err != nil || !org {
		t.Fatalf("acme = %v %v", org, err)
	}
	if org, err := v.OwnerIsOrg(ctx, "github.com", "alice"); err != nil || org {
		t.Fatalf("alice = %v %v", org, err)
	}
	if _, err := v.OwnerIsOrg(ctx, "github.com", "nobody"); err == nil {
		t.Fatal("unknown owner must error")
	}
	if org, err := v.OwnerIsOrg(ctx, "github.com", ""); err != nil || org {
		t.Fatal("empty owner is the user")
	}
	// What a stored profile may do.
	gh := DefaultPermissions(ForgeGitHub, false)
	if CanRegisterSigningKey(ForgeGitHub, false, gh) || !CanRegisterSigningKey(ForgeGitHub, false, append(gh, SigningKeysWrite)) ||
		CanRegisterSigningKey(ForgeGitHub, true, append(gh, SigningKeysWrite)) || !CanRegisterSigningKey(ForgeGitLab, true, nil) || CanRegisterSigningKey(ForgeGeneric, false, nil) {
		t.Fatal("CanRegisterSigningKey")
	}
	if SigningKeyURL(ForgeGitHub, "github.com") != "https://github.com/settings/ssh/new" || SigningKeyURL(ForgeGitLab, "gitlab.com") != "https://gitlab.com/-/user_settings/ssh_keys" || SigningKeyURL(ForgeGeneric, "x") != "" {
		t.Fatal("SigningKeyURL")
	}
}

// TestTheForgeClientFollowsNoRedirect: a forge that answers with a redirect
// gets neither the token nor a request sent on to the address it names.
// Each check reads the redirect as a failed check.
func TestTheForgeClientFollowsNoRedirect(t *testing.T) {
	var elsewhere []string
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		elsewhere = append(elsewhere, r.Method+" "+r.URL.Path+" "+r.Header.Get("Authorization")+r.Header.Get("PRIVATE-TOKEN"))
		_, _ = w.Write([]byte(`{"login":"alice","type":"User","permissions":{"push":true},"active":true,"scopes":["api","write_repository"]}`))
	}))
	defer other.Close()
	forge := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL+r.URL.Path, http.StatusFound)
	}))
	defer forge.Close()
	ctx := context.Background()
	const token = "made-up-forge-token"
	repo := Repo{Owner: "alice", Name: "storefront"}
	for _, kind := range []string{ForgeGitHub, ForgeGitLab} {
		// No Client is set: the default one is under test.
		v := HTTPVerifier{GitHubAPI: forge.URL, GitLabAPI: forge.URL}
		if err := v.VerifyPush(ctx, VerifyRequest{Forge: kind, Host: "forge.example", Repo: repo, Token: token}); err == nil {
			t.Errorf("%s: a push check behind a redirect passed", kind)
		}
		if info, err := v.VerifyToken(ctx, TokenRequest{Forge: kind, Host: "forge.example", Token: token}); err == nil && info.Unverified == "" {
			t.Errorf("%s: a token check behind a redirect passed: %+v", kind, info)
		}
		if _, err := v.RegisterSigningKey(ctx, RegisterRequest{Forge: kind, Host: "forge.example", Token: token, Title: "smith a", PublicKey: "ssh-ed25519 AAAA"}); err == nil {
			t.Errorf("%s: a key registration behind a redirect passed", kind)
		}
	}
	if _, err := (HTTPVerifier{GitHubAPI: forge.URL}).OwnerIsOrg(ctx, "forge.example", "alice"); err == nil {
		t.Error("an owner lookup behind a redirect passed")
	}
	if len(elsewhere) != 0 {
		t.Fatalf("requests followed the redirect: %q", elsewhere)
	}
}
