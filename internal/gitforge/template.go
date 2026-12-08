package gitforge

import (
	"fmt"
	"net/url"
	"sort"
	"strconv"
	"strings"
)

// Form limits documented by GitHub for the fine-grained token page.
const (
	MaxTokenNameLen        = 40
	MaxTokenDescriptionLen = 1024
)

// Permission keys as GitHub spells them in template URLs, and the level
// each one gets. Contents and pull requests are what a contributor needs;
// issues, actions and statuses let the agent read its task and watch CI.
// Workflows is added only on request because it lets a push change
// .github/workflows. Metadata is implied by GitHub. There is no checks key:
// GitHub offers that permission to GitHub Apps only, and the token form
// ignores it.
const (
	PermContents     = "contents"
	PermPullRequests = "pull_requests"
	PermIssues       = "issues"
	PermActions      = "actions"
	PermStatuses     = "statuses"
	PermWorkflows    = "workflows"
)

// WorkflowsWrite is the stored permission a project with
// --requires-workflows looks for.
const WorkflowsWrite = PermWorkflows + "=write"

// githubPermissionOrder is the order permissions appear in the URL; it is
// the order of the ADR table so the URL reads the same as the document.
var githubPermissionOrder = []string{PermContents, PermPullRequests, PermIssues, PermActions, PermStatuses, PermWorkflows, PermSigningKeys}

// GitLabScopes are the classic PAT scopes git push and the API need.
var GitLabScopes = []string{"api", "write_repository"}

// DefaultPermissions returns the stored "key=level" permissions of a new
// profile for a forge. GitLab has no scope that narrows CI configuration,
// so allowWorkflows changes nothing there; a generic forge records none.
func DefaultPermissions(forge string, allowWorkflows bool) []string {
	switch forge {
	case ForgeGitHub:
		perms := []string{PermContents + "=write", PermPullRequests + "=write", PermIssues + "=read", PermActions + "=read", PermStatuses + "=read"}
		if allowWorkflows {
			perms = append(perms, WorkflowsWrite)
		}
		return perms
	case ForgeGitLab:
		out := make([]string, 0, len(GitLabScopes))
		for _, s := range GitLabScopes {
			out = append(out, s+"=scope")
		}
		return out
	default:
		return []string{}
	}
}

// WithSigningPermission adds the GitHub account permission a token needs
// to register the profile's commit signing key (ADR-0035 D2). The caller
// adds it only when the resource owner is the operator: the form has no
// account permissions for a token owned by an organisation.
func WithSigningPermission(forge string, perms []string) []string {
	if forge != ForgeGitHub || HasPermission(perms, SigningKeysWrite) {
		return perms
	}
	return append(append([]string{}, perms...), SigningKeysWrite)
}

// HasPermission reports whether the stored list carries key=level.
func HasPermission(perms []string, want string) bool {
	for _, p := range perms {
		if p == want {
			return true
		}
	}
	return false
}

// ValidPermission accepts the stored form key=level.
func ValidPermission(s string) bool {
	k, v, ok := strings.Cut(s, "=")
	if !ok || k == "" || v == "" {
		return false
	}
	for _, r := range k {
		if (r < 'a' || r > 'z') && r != '_' {
			return false
		}
	}
	switch v {
	case "read", "write", "admin", "scope":
		return true
	}
	return false
}

// TokenName is the prefilled token name, bounded to the form limit.
func TokenName(alias string) string {
	name := "smith-" + alias
	if len(name) > MaxTokenNameLen {
		name = name[:MaxTokenNameLen]
	}
	return name
}

// Description is the prefilled description: it names the profile and
// lists the repositories to tick, so the list is visible on the form
// itself. Without repositories it says what to pick instead. It is
// truncated to the form limit.
func Description(alias string, repos []Repo) string {
	s := fmt.Sprintf("Smith git-forge profile %s. Select the repositories its sandboxes may reach.", alias)
	if len(repos) > 0 {
		s = fmt.Sprintf("Smith git-forge profile %s. Select: %s", alias, strings.Join(RepoStrings(repos), ", "))
	}
	if len(s) > MaxTokenDescriptionLen {
		s = s[:MaxTokenDescriptionLen-3] + "..."
	}
	return s
}

// GitHubTemplateURL builds the fine-grained token form URL with name,
// description, expiry and permissions prefilled. The resource owner
// (target_name) is sent only when one is known from the repositories;
// without it the form defaults to the operator's own account. The
// repository selection has no parameter; the list travels in the
// description and is verified after the token is pasted.
func GitHubTemplateURL(host, alias, owner string, repos []Repo, days int, perms []string) string {
	levels := map[string]string{}
	for _, p := range perms {
		k, v, ok := strings.Cut(p, "=")
		if ok {
			levels[k] = v
		}
	}
	parts := []string{"name=" + url.QueryEscape(TokenName(alias)), "description=" + url.QueryEscape(Description(alias, repos))}
	if owner != "" {
		parts = append(parts, "target_name="+url.QueryEscape(owner))
	}
	parts = append(parts, "expires_in="+strconv.Itoa(days))
	// Ordered by the ADR table; unknown keys follow alphabetically.
	seen := map[string]bool{}
	for _, k := range githubPermissionOrder {
		if v, ok := levels[k]; ok {
			parts = append(parts, k+"="+v)
			seen[k] = true
		}
	}
	var rest []string
	for k := range levels {
		if !seen[k] {
			rest = append(rest, k)
		}
	}
	sort.Strings(rest)
	for _, k := range rest {
		parts = append(parts, k+"="+levels[k])
	}
	if host == "" {
		host = HostGitHub
	}
	return "https://" + host + "/settings/personal-access-tokens/new?" + strings.Join(parts, "&")
}

// GitLabTemplateURL builds the classic personal access token form URL.
// GitLab documents name, description and scopes as prefill parameters;
// its fine-grained tokens have no documented prefill, so the caller prints
// what to pick for those.
func GitLabTemplateURL(host, alias string, repos []Repo) string {
	return "https://" + host + "/-/user_settings/personal_access_tokens?name=" + url.QueryEscape(TokenName(alias)) +
		"&description=" + url.QueryEscape(Description(alias, repos)) + "&scopes=" + strings.Join(GitLabScopes, ",")
}
