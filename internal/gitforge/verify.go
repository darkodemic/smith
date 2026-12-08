package gitforge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// VerifyRequest asks whether a token can push to one repository.
type VerifyRequest struct {
	Forge string
	Host  string
	Repo  Repo
	// Token is the credential in hand. It goes into a request header and
	// nowhere else.
	Token string
}

// TokenRequest asks whether a token authenticates at all, without naming
// a repository. It is the check for a profile without repositories, where
// nothing narrower than "the forge accepts this token" can be asked.
type TokenRequest struct {
	Forge string
	Host  string
	// Token is the credential in hand. It goes into a request header and
	// nowhere else.
	Token string
}

// TokenInfo is what the forge reported about a token that was not
// rejected. Fields a forge does not report stay empty.
type TokenInfo struct {
	// Login is the account the token authenticates as (GitHub).
	Login string
	// Active and Scopes come from GitLab's personal_access_tokens/self.
	Active *bool
	Scopes []string
	// ExpiresAt is the expiry the forge reported: GitHub's
	// github-authentication-token-expiration header, GitLab's expires_at.
	// Zero when the forge reported none.
	ExpiresAt time.Time
	// ExpiresRaw is the expiry text as sent when it did not parse; the
	// caller prints it and keeps its own expiry.
	ExpiresRaw string
	// Unverified is set when the forge answered with something other than
	// 200 or 401, or could not be reached: the token was not rejected, but
	// nothing about it could be confirmed. The text says why.
	Unverified string
	// Warnings are findings to print but not to refuse over, such as
	// missing GitLab scopes.
	Warnings []string
}

// Verifier checks a token against the forge API. The CLI runs it as the
// operator at the one moment the token exists outside the secret store;
// tests use a fake. VerifyPush asks about one repository; VerifyToken asks
// whether the token authenticates at all. It also carries the two calls of
// the commit signing key (ADR-0035 D2): the registration with the token
// and the owner kind that decides whether a GitHub token may register.
type Verifier interface {
	VerifyPush(ctx context.Context, req VerifyRequest) error
	VerifyToken(ctx context.Context, req TokenRequest) (TokenInfo, error)
	Registrar
	OwnerClassifier
}

// ErrVerifyUnsupported is returned for a generic forge, which has no
// documented API to ask; the caller prints a notice and stores anyway.
var ErrVerifyUnsupported = errors.New("push verification is not available for a generic forge")

// ErrTokenRejected is returned when the forge answers HTTP 401 to the
// authentication check: the token as pasted is not a token the forge knows.
var ErrTokenRejected = errors.New("the token was rejected (HTTP 401)")

// GitHubExpirationHeader carries the expiry of a fine-grained or classic
// token on every authenticated GitHub API response.
const GitHubExpirationHeader = "github-authentication-token-expiration"

// HTTPVerifier talks to the forge REST API.
type HTTPVerifier struct {
	// Client defaults to a client with a short timeout.
	Client *http.Client
	// GitHubAPI overrides the API base (tests). Empty derives it from the
	// host: api.github.com for github.com, <host>/api/v3 for an enterprise
	// instance.
	GitHubAPI string
	// GitLabAPI overrides the API base (tests). Empty means <host>/api/v4.
	GitLabAPI string
}

// maxBodyBytes bounds an API response body.
const maxBodyBytes = 1 << 20

// client returns the HTTP client of the checks. It follows no redirect: a
// request carries the token in a header, and a forge that answers with a
// redirect would have the token, or a request of the operator's device,
// sent to an address the operator never named. The redirect is returned as
// the answer, and every check reads a status other than the one it expects
// as a failure.
func (v HTTPVerifier) client() *http.Client {
	if v.Client != nil {
		return v.Client
	}
	return &http.Client{Timeout: 20 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
}

func (v HTTPVerifier) githubAPI(host string) string {
	if v.GitHubAPI != "" {
		return strings.TrimSuffix(v.GitHubAPI, "/")
	}
	if host == HostGitHub {
		return "https://api.github.com"
	}
	return "https://" + host + "/api/v3"
}

func (v HTTPVerifier) gitlabAPI(host string) string {
	if v.GitLabAPI != "" {
		return strings.TrimSuffix(v.GitLabAPI, "/")
	}
	return "https://" + host + "/api/v4"
}

// VerifyPush implements Verifier.
func (v HTTPVerifier) VerifyPush(ctx context.Context, req VerifyRequest) error {
	if req.Token == "" {
		return errors.New("no token to verify")
	}
	switch req.Forge {
	case ForgeGitHub:
		return v.verifyGitHub(ctx, req)
	case ForgeGitLab:
		return v.verifyGitLab(ctx, req)
	default:
		return ErrVerifyUnsupported
	}
}

func (v HTTPVerifier) do(r *http.Request) (int, []byte, error) {
	status, body, _, err := v.doWithHeader(r)
	return status, body, err
}

// doWithHeader performs the request and returns the status, the bounded
// body and the response header.
func (v HTTPVerifier) doWithHeader(r *http.Request) (int, []byte, http.Header, error) {
	// The URL names the operator's own forge, validated by NormalizeHost and
	// escaped per path segment; the request runs on the workstation as the
	// operator, not in a sandbox.
	res, err := v.client().Do(r) //nolint:gosec // G704: the URL is a configured or discovered endpoint, validated before use
	if err != nil {
		// The token never appears in a transport error: it is a header.
		return 0, nil, nil, fmt.Errorf("request to %s failed: %w", r.URL.Host, err)
	}
	defer func() { _ = res.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(res.Body, maxBodyBytes))
	if err != nil {
		return res.StatusCode, nil, res.Header, err
	}
	return res.StatusCode, body, res.Header, nil
}

func githubHeaders(r *http.Request, token string) {
	r.Header.Set("Authorization", "Bearer "+token)
	r.Header.Set("Accept", "application/vnd.github+json")
	r.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	r.Header.Set("User-Agent", "smith-auth-add")
}

func gitlabHeaders(r *http.Request, token string) {
	r.Header.Set("PRIVATE-TOKEN", token)
	r.Header.Set("Accept", "application/json")
	r.Header.Set("User-Agent", "smith-auth-add")
}

// VerifyToken implements Verifier: a best-effort authentication check for
// a profile without repositories. Only HTTP 401 refuses; any other answer
// than 200, and a forge that cannot be reached, come back as Unverified so
// the caller can warn and store. A generic forge yields
// ErrVerifyUnsupported.
func (v HTTPVerifier) VerifyToken(ctx context.Context, req TokenRequest) (TokenInfo, error) {
	if req.Token == "" {
		return TokenInfo{}, errors.New("no token to verify")
	}
	switch req.Forge {
	case ForgeGitHub:
		return v.tokenGitHub(ctx, req)
	case ForgeGitLab:
		return v.tokenGitLab(ctx, req)
	default:
		return TokenInfo{}, ErrVerifyUnsupported
	}
}

// githubExpirationLayouts are the forms the expiration header has been
// seen in; GitHub documents "2006-01-02 15:04:05 UTC".
var githubExpirationLayouts = []string{"2006-01-02 15:04:05 MST", "2006-01-02 15:04:05 -0700", time.RFC3339}

// ParseGitHubExpiration parses the expiration header. It returns the zero
// time when the text is empty or in an unknown form.
func ParseGitHubExpiration(s string) time.Time {
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Time{}
	}
	for _, layout := range githubExpirationLayouts {
		if t, err := time.Parse(layout, s); err == nil {
			return t.UTC()
		}
	}
	return time.Time{}
}

func (v HTTPVerifier) tokenGitHub(ctx context.Context, req TokenRequest) (TokenInfo, error) {
	r, err := http.NewRequestWithContext(ctx, http.MethodGet, v.githubAPI(req.Host)+"/user", nil)
	if err != nil {
		return TokenInfo{}, err
	}
	githubHeaders(r, req.Token)
	status, body, header, err := v.doWithHeader(r)
	if err != nil {
		return TokenInfo{Unverified: err.Error()}, nil
	}
	switch status {
	case http.StatusOK:
	case http.StatusUnauthorized:
		return TokenInfo{}, ErrTokenRejected
	default:
		return TokenInfo{Unverified: fmt.Sprintf("unexpected HTTP %d from the GitHub API", status)}, nil
	}
	var doc struct {
		Login string `json:"login"`
	}
	if err := json.Unmarshal(body, &doc); err != nil || doc.Login == "" {
		return TokenInfo{Unverified: "the GitHub API answer to /user is not the expected JSON"}, nil
	}
	info := TokenInfo{Login: doc.Login}
	if raw := header.Get(GitHubExpirationHeader); raw != "" {
		if info.ExpiresAt = ParseGitHubExpiration(raw); info.ExpiresAt.IsZero() {
			info.ExpiresRaw = raw
		}
	}
	return info, nil
}

// GitLabRequiredScopes are the scopes a whole-account GitLab token needs
// for a sandbox: write_repository for git push, api for the REST calls a
// forge CLI makes.
var GitLabRequiredScopes = GitLabScopes

func (v HTTPVerifier) tokenGitLab(ctx context.Context, req TokenRequest) (TokenInfo, error) {
	r, err := http.NewRequestWithContext(ctx, http.MethodGet, v.gitlabAPI(req.Host)+"/personal_access_tokens/self", nil)
	if err != nil {
		return TokenInfo{}, err
	}
	gitlabHeaders(r, req.Token)
	status, body, err := v.do(r)
	if err != nil {
		return TokenInfo{Unverified: err.Error()}, nil
	}
	switch status {
	case http.StatusOK:
	case http.StatusUnauthorized:
		return TokenInfo{}, ErrTokenRejected
	default:
		return TokenInfo{Unverified: fmt.Sprintf("unexpected HTTP %d from the GitLab API", status)}, nil
	}
	var doc struct {
		Active    *bool    `json:"active"`
		Scopes    []string `json:"scopes"`
		ExpiresAt string   `json:"expires_at"`
	}
	if err := json.Unmarshal(body, &doc); err != nil || doc.Active == nil {
		return TokenInfo{Unverified: "the GitLab API answer to /personal_access_tokens/self is not the expected JSON"}, nil
	}
	if !*doc.Active {
		return TokenInfo{}, errors.New("the token is not active (revoked or expired)")
	}
	info := TokenInfo{Active: doc.Active, Scopes: doc.Scopes}
	for _, want := range GitLabRequiredScopes {
		if !containsString(doc.Scopes, want) {
			info.Warnings = append(info.Warnings, "the token lacks the "+want+" scope; "+gitlabScopeUse(want))
		}
	}
	if doc.ExpiresAt != "" {
		// GitLab reports a date; the token stops working at the start of
		// that day (UTC), which is the conservative reading for auth check.
		if t, err := time.Parse("2006-01-02", doc.ExpiresAt); err == nil {
			info.ExpiresAt = t.UTC()
		} else {
			info.ExpiresRaw = doc.ExpiresAt
		}
	}
	return info, nil
}

func gitlabScopeUse(scope string) string {
	switch scope {
	case "write_repository":
		return "git push from a sandbox will fail"
	case "api":
		return "API calls (merge requests, pipelines) will fail"
	}
	return "some operations will fail"
}

func containsString(list []string, want string) bool {
	for _, s := range list {
		if s == want {
			return true
		}
	}
	return false
}

func (v HTTPVerifier) verifyGitHub(ctx context.Context, req VerifyRequest) error {
	u := v.githubAPI(req.Host) + "/repos/" + url.PathEscape(req.Repo.Owner) + "/" + url.PathEscape(req.Repo.Name)
	r, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return err
	}
	githubHeaders(r, req.Token)
	status, body, err := v.do(r)
	if err != nil {
		return err
	}
	switch status {
	case http.StatusOK:
	case http.StatusUnauthorized:
		return fmt.Errorf("%s: the token was rejected (HTTP 401); paste the token exactly as shown on the form", req.Repo)
	case http.StatusNotFound:
		return fmt.Errorf("%s: not visible to this token (HTTP 404); tick the repository under \"Only select repositories\" or check the owner", req.Repo)
	case http.StatusForbidden:
		return fmt.Errorf("%s: access forbidden (HTTP 403); the resource owner may require approval of the token", req.Repo)
	default:
		return fmt.Errorf("%s: unexpected HTTP %d from the GitHub API", req.Repo, status)
	}
	var doc struct {
		Permissions *struct {
			Push bool `json:"push"`
		} `json:"permissions"`
	}
	if err := json.Unmarshal(body, &doc); err != nil {
		return fmt.Errorf("%s: GitHub API answer is not JSON", req.Repo)
	}
	if doc.Permissions == nil || !doc.Permissions.Push {
		return fmt.Errorf("%s: the token has no push access (permissions.push is false); give Contents the write level", req.Repo)
	}
	return nil
}

func (v HTTPVerifier) verifyGitLab(ctx context.Context, req VerifyRequest) error {
	u := v.gitlabAPI(req.Host) + "/projects/" + url.PathEscape(req.Repo.String())
	r, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return err
	}
	gitlabHeaders(r, req.Token)
	status, body, err := v.do(r)
	if err != nil {
		return err
	}
	switch status {
	case http.StatusOK:
	case http.StatusUnauthorized:
		return fmt.Errorf("%s: the token was rejected (HTTP 401)", req.Repo)
	case http.StatusNotFound:
		return fmt.Errorf("%s: project not visible to this token (HTTP 404)", req.Repo)
	default:
		return fmt.Errorf("%s: unexpected HTTP %d from the GitLab API", req.Repo, status)
	}
	// The ADR requires HTTP 200. When the answer also carries the caller's
	// access level, anything below Developer (30) cannot push, so say so
	// now rather than at the first push from a sandbox.
	var doc struct {
		Permissions *struct {
			Project *struct {
				AccessLevel int `json:"access_level"`
			} `json:"project_access"`
			Group *struct {
				AccessLevel int `json:"access_level"`
			} `json:"group_access"`
		} `json:"permissions"`
	}
	if json.Unmarshal(body, &doc) == nil && doc.Permissions != nil && (doc.Permissions.Project != nil || doc.Permissions.Group != nil) {
		level := 0
		if doc.Permissions.Project != nil && doc.Permissions.Project.AccessLevel > level {
			level = doc.Permissions.Project.AccessLevel
		}
		if doc.Permissions.Group != nil && doc.Permissions.Group.AccessLevel > level {
			level = doc.Permissions.Group.AccessLevel
		}
		if level < 30 {
			return fmt.Errorf("%s: the token's account has access level %d, below Developer (30), so it cannot push", req.Repo, level)
		}
	}
	return nil
}

// VerifyAll checks every repository and returns one line per repository
// plus the first failure, or nil when every repository allows a push. A
// generic forge yields ErrVerifyUnsupported without lines.
func VerifyAll(ctx context.Context, v Verifier, forge, host, token string, repos []Repo) ([]string, error) {
	var lines []string
	var failed error
	for _, r := range repos {
		err := v.VerifyPush(ctx, VerifyRequest{Forge: forge, Host: host, Repo: r, Token: token})
		if errors.Is(err, ErrVerifyUnsupported) {
			return nil, err
		}
		if err != nil {
			lines = append(lines, r.String()+" push FAILED: "+err.Error())
			if failed == nil {
				failed = fmt.Errorf("push verification failed for %s", r)
			}
			continue
		}
		lines = append(lines, r.String()+" push OK")
	}
	return lines, failed
}
