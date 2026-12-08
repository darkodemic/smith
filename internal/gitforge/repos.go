package gitforge

import (
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"sort"
	"strings"

	"github.com/darkodemic/smith/internal/repos"
)

// Repo is one repository on a forge, named owner/name.
type Repo struct {
	Owner string `json:"owner"`
	Name  string `json:"name"`
}

// String renders owner/name.
func (r Repo) String() string { return r.Owner + "/" + r.Name }

// Owner and repository names: GitHub allows [A-Za-z0-9-] for owners and
// [A-Za-z0-9._-] for repositories; GitLab groups may nest (owner/sub). The
// pattern is permissive across forges but refuses anything that could
// escape a URL path segment.
var (
	ownerRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,99}(/[A-Za-z0-9][A-Za-z0-9._-]{0,99}){0,4}$`)
	nameRE  = regexp.MustCompile(`^[A-Za-z0-9._-]{1,100}$`)
)

// ValidOwner reports whether s is an acceptable resource owner.
func ValidOwner(s string) bool { return ownerRE.MatchString(s) && !strings.Contains(s, "..") }

// ParseRepo parses "owner/name" (a trailing .git is dropped). GitLab
// subgroups make the owner itself contain slashes, so the name is the last
// segment and the owner everything before it.
func ParseRepo(s string) (Repo, error) {
	s = strings.TrimSpace(strings.TrimSuffix(strings.TrimSuffix(strings.TrimSpace(s), "/"), ".git"))
	idx := strings.LastIndex(s, "/")
	if idx <= 0 || idx == len(s)-1 {
		return Repo{}, fmt.Errorf("repository %q must be OWNER/NAME", s)
	}
	r := Repo{Owner: s[:idx], Name: s[idx+1:]}
	if !ValidOwner(r.Owner) || !nameRE.MatchString(r.Name) || r.Name == "." || r.Name == ".." {
		return Repo{}, fmt.Errorf("repository %q has an invalid owner or name", s)
	}
	return r, nil
}

// ParseRepoStrings parses stored "owner/name" strings.
func ParseRepoStrings(list []string) ([]Repo, error) {
	out := make([]Repo, 0, len(list))
	for _, s := range list {
		r, err := ParseRepo(s)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, nil
}

// RepoStrings renders repos as stored strings.
func RepoStrings(repos []Repo) []string {
	out := make([]string, 0, len(repos))
	for _, r := range repos {
		out = append(out, r.String())
	}
	return out
}

// Remote is a repository on a forge: the host and the repository on it.
type Remote struct {
	Host string
	Repo Repo
}

// HTTPSURL renders the clone URL the sandbox uses.
func (r Remote) HTTPSURL() string { return "https://" + r.Host + "/" + r.Repo.String() }

// ParseRemote turns a clone URL into a Remote. It accepts what `project add
// --repo` accepts and what a local `origin` commonly is, through the same
// normalization (repos.Normalize): https://host/owner/name(.git),
// ssh://git@host/owner/name(.git) and git@host:owner/name(.git). A bare
// OWNER/NAME says nothing about the host and is refused with the URL form
// to use, because a guess here would send a token to the wrong place.
func ParseRemote(raw string) (Remote, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return Remote{}, errors.New("repository URL is empty")
	}
	if !strings.Contains(raw, "://") && !strings.Contains(raw, "@") && !strings.Contains(raw, ":") {
		return Remote{}, fmt.Errorf("repository %q is not a clone URL; give it as https://HOST/%s (or the ssh form git@HOST:%s.git)", raw, strings.Trim(raw, "/"), strings.Trim(raw, "/"))
	}
	https, err := repos.Normalize(raw)
	if err != nil {
		return Remote{}, err
	}
	u, err := url.Parse(https)
	if err != nil {
		return Remote{}, fmt.Errorf("repository URL %q does not parse: %v", raw, err)
	}
	host, err := NormalizeHost(u.Hostname())
	if err != nil {
		return Remote{}, fmt.Errorf("repository URL %q: %v", raw, err)
	}
	repo, err := ParseRepo(strings.TrimPrefix(u.Path, "/"))
	if err != nil {
		return Remote{}, fmt.Errorf("repository URL %q: %v", raw, err)
	}
	return Remote{Host: host, Repo: repo}, nil
}

// HostsOf returns the distinct hosts of remotes, sorted.
func HostsOf(remotes []Remote) []string {
	seen := map[string]bool{}
	var out []string
	for _, r := range remotes {
		if !seen[r.Host] {
			seen[r.Host] = true
			out = append(out, r.Host)
		}
	}
	sort.Strings(out)
	return out
}

// ReposOn returns the repositories of the remotes on host, deduplicated
// and sorted.
func ReposOn(remotes []Remote, host string) []Repo {
	seen := map[string]bool{}
	var out []Repo
	for _, r := range remotes {
		if r.Host != host || seen[r.Repo.String()] {
			continue
		}
		seen[r.Repo.String()] = true
		out = append(out, r.Repo)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].String() < out[j].String() })
	return out
}

// GroupByOwner splits repositories by owner, owners sorted.
func GroupByOwner(repos []Repo) (map[string][]Repo, []string) {
	groups := map[string][]Repo{}
	for _, r := range repos {
		groups[r.Owner] = append(groups[r.Owner], r)
	}
	owners := make([]string, 0, len(groups))
	for o := range groups {
		owners = append(owners, o)
		sort.Slice(groups[o], func(i, j int) bool { return groups[o][i].Name < groups[o][j].Name })
	}
	sort.Strings(owners)
	return groups, owners
}

// SingleOwner returns the one resource owner of repos, or "" for an empty
// list. Repositories of several owners are an error that lists the groups:
// a GitHub fine-grained token has exactly one resource owner, so the
// operator creates one profile per owner. Nothing but the repository URLs
// decides the owner; a local directory name never does.
func SingleOwner(repos []Repo) (string, error) {
	groups, owners := GroupByOwner(repos)
	switch len(owners) {
	case 0:
		return "", nil
	case 1:
		return owners[0], nil
	}
	var b strings.Builder
	fmt.Fprintf(&b, "the repositories belong to %d owners and a GitHub fine-grained token has exactly one resource owner:", len(owners))
	for _, o := range owners {
		fmt.Fprintf(&b, "\n  %s: %s", o, strings.Join(RepoStrings(groups[o]), ", "))
	}
	b.WriteString("\ncreate one profile per owner, passing --repo only for the repositories of that owner")
	return "", errors.New(b.String())
}
