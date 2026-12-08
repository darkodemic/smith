// Package repos holds the repository list a project or a sandbox carries
// (ADR-0015 Decision 1): the `--repo` flag grammar, the SSH-to-HTTPS
// normalization of `origin` URLs, the layout name of a repository under
// /workspace and the scan of a local directory for git checkouts. It is
// shared by the CLI, which parses operator input, and by the daemon, which
// never trusts what a client sent and validates the list again.
package repos

import (
	"fmt"
	"net/url"
	"path"
	"regexp"
	"sort"
	"strings"

	"github.com/darkodemic/smith/internal/ops"
)

// Spec is one repository of a project or a sandbox. Name is the directory
// under the workspace root, URL the HTTPS clone URL without credentials, Ref
// the branch or tag to check out (empty means the upstream default) and
// Primary marks the repository whose .smith.yaml the project reads.
type Spec struct {
	Name    string `json:"name"`
	URL     string `json:"url"`
	Ref     string `json:"ref,omitempty"`
	Primary bool   `json:"primary,omitempty"`
}

// MaxRepos bounds a repository list a client sends in one request, unless
// the operator lifts it with --no-repo-limit. It is a guard against a
// malformed or runaway request, not a project size policy: the CLI asks
// before it records more than one scanned repository, and a list the daemon
// accepted once (a project's stored list) is not counted again.
const MaxRepos = 1024

// CheckCount refuses a list of n repositories over MaxRepos unless noLimit
// is set. Only the places that take a whole list from a client call it.
func CheckCount(n int, noLimit bool) error {
	if noLimit || n <= MaxRepos {
		return nil
	}
	return ops.Newf(ops.CategoryInvalidInput, "at most %d repositories are accepted in one request, got %d", MaxRepos, n).
		WithRemediation("check that the scanned directory is the project's root, or pass --no-repo-limit to accept the whole list")
}

var (
	// nameRE is the safe layout name: it has to be a plain directory name
	// that git and every shell handle without quoting. Names may not start
	// with a dot (hidden directories) or a dash (looks like a flag).
	nameRE = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._-]{0,99}$`)
	// refRE accepts branch and tag names git itself accepts, minus the
	// characters that would need quoting or could be mistaken for a flag.
	refRE = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._/-]{0,199}$`)
	// scpLikeRE matches the scp-like SSH form git accepts: user@host:path.
	scpLikeRE = regexp.MustCompile(`^(?:[A-Za-z0-9._-]+@)?([A-Za-z0-9.-]+):([^/].*)$`)
)

// ValidName reports whether name is an acceptable layout name.
func ValidName(name string) bool { return nameRE.MatchString(name) && name != "." && name != ".." }

// ValidRef reports whether ref is an acceptable branch or tag name.
func ValidRef(ref string) bool {
	return refRE.MatchString(ref) && !strings.Contains(ref, "..") && !strings.HasSuffix(ref, ".lock") && !strings.HasSuffix(ref, "/") && !strings.Contains(ref, "//")
}

// NameFromURL derives the layout name from a clone URL: the last path
// segment without a trailing .git.
func NameFromURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	p := strings.TrimRight(u.Path, "/")
	base := path.Base(p)
	base = strings.TrimSuffix(base, ".git")
	if base == "." || base == "/" {
		return ""
	}
	return base
}

// ValidateURL accepts an https:// clone URL: a host, at least one path
// segment, no userinfo (a credential never travels in a URL here), no query
// and no fragment. Anything else is invalid input with a reason.
func ValidateURL(raw string) error {
	if strings.ContainsAny(raw, " \t\r\n\x00") {
		return ops.New(ops.CategoryInvalidInput, "repository URL contains whitespace or control characters")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return ops.Wrap(ops.CategoryInvalidInput, err, "repository URL does not parse: "+raw)
	}
	if u.Scheme != "https" {
		return ops.Newf(ops.CategoryInvalidInput, "repository URL %q must use https://; ssh, git, http and local paths are not accepted", raw).
			WithRemediation("give the HTTPS clone URL; SSH origins are rewritten by --repos-from-path, local paths are not supported in this release")
	}
	if u.User != nil {
		return ops.Newf(ops.CategoryInvalidInput, "repository URL must not carry credentials; use a git-forge auth profile instead")
	}
	if u.Hostname() == "" {
		return ops.Newf(ops.CategoryInvalidInput, "repository URL %q has no host", raw)
	}
	if u.RawQuery != "" || u.Fragment != "" {
		return ops.Newf(ops.CategoryInvalidInput, "repository URL %q must not carry a query or fragment; give the ref as URL#REF", raw)
	}
	if strings.Trim(u.Path, "/") == "" {
		return ops.Newf(ops.CategoryInvalidInput, "repository URL %q has no repository path", raw)
	}
	return nil
}

// Normalize rewrites the forms a local `origin` remote commonly has into the
// HTTPS URL the sandbox clones through the proxy:
//
//	git@host:owner/name.git        -> https://host/owner/name
//	ssh://git@host/owner/name.git  -> https://host/owner/name
//	https://host/owner/name(.git)  -> unchanged
//
// Everything else (http://, git://, file://, a local path, a non-standard
// SSH port) is refused with a message that says what could not be rewritten.
func Normalize(origin string) (string, error) {
	origin = strings.TrimSpace(origin)
	if origin == "" {
		return "", ops.New(ops.CategoryInvalidInput, "origin URL is empty")
	}
	if strings.Contains(origin, "://") {
		u, err := url.Parse(origin)
		if err != nil {
			return "", ops.Wrap(ops.CategoryInvalidInput, err, "origin URL does not parse: "+origin)
		}
		switch u.Scheme {
		case "https":
			if err := ValidateURL(origin); err != nil {
				return "", err
			}
			return origin, nil
		case "ssh":
			if u.Port() != "" {
				return "", ops.Newf(ops.CategoryInvalidInput, "origin %q uses a non-standard SSH port and cannot be rewritten to https://", origin).
					WithRemediation("pass the HTTPS clone URL with --repo instead")
			}
			host := strings.ToLower(u.Hostname())
			p := strings.TrimSuffix(strings.TrimRight(u.Path, "/"), ".git")
			if host == "" || strings.Trim(p, "/") == "" {
				return "", ops.Newf(ops.CategoryInvalidInput, "origin %q has no host or repository path", origin)
			}
			out := "https://" + host + "/" + strings.TrimLeft(p, "/")
			return out, ValidateURL(out)
		default:
			return "", ops.Newf(ops.CategoryInvalidInput, "origin %q uses %s://, which cannot be rewritten to https://", origin, u.Scheme).
				WithRemediation("only https:// and ssh:// origins are accepted; pass the HTTPS clone URL with --repo instead")
		}
	}
	if m := scpLikeRE.FindStringSubmatch(origin); m != nil {
		host := strings.ToLower(m[1])
		p := strings.TrimSuffix(strings.TrimRight(m[2], "/"), ".git")
		if strings.Trim(p, "/") == "" {
			return "", ops.Newf(ops.CategoryInvalidInput, "origin %q has no repository path", origin)
		}
		out := "https://" + host + "/" + strings.TrimLeft(p, "/")
		return out, ValidateURL(out)
	}
	return "", ops.Newf(ops.CategoryInvalidInput, "origin %q is a local path or an unknown form and cannot be rewritten to https://", origin).
		WithRemediation("local repositories are not transferred in this release (ADR-0015 P2); pass the HTTPS clone URL with --repo")
}

// ParseFlag parses one --repo value: `URL[#REF]` or `NAME=URL[#REF]`. The
// URL must be https; the name defaults to the last URL path segment.
func ParseFlag(value string) (Spec, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return Spec{}, ops.New(ops.CategoryInvalidInput, "--repo value is empty")
	}
	var spec Spec
	rest := value
	// A name prefix ends at the first '=' before the URL scheme; the URL
	// itself never contains '=' before "://".
	if i := strings.Index(rest, "="); i > 0 && !strings.Contains(rest[:i], "://") {
		spec.Name = rest[:i]
		rest = rest[i+1:]
		if !ValidName(spec.Name) {
			return Spec{}, ops.Newf(ops.CategoryInvalidInput, "repository name %q in --repo must match %s and not start with a dot", spec.Name, nameRE.String())
		}
	}
	if i := strings.LastIndex(rest, "#"); i >= 0 {
		spec.Ref = rest[i+1:]
		rest = rest[:i]
		if spec.Ref == "" || !ValidRef(spec.Ref) {
			return Spec{}, ops.Newf(ops.CategoryInvalidInput, "ref %q in --repo is not a branch or tag name git accepts", spec.Ref)
		}
	}
	if err := ValidateURL(rest); err != nil {
		return Spec{}, err
	}
	spec.URL = rest
	if spec.Name == "" {
		spec.Name = NameFromURL(rest)
		if !ValidName(spec.Name) {
			return Spec{}, ops.Newf(ops.CategoryInvalidInput, "repository name %q derived from %s is not usable as a directory name", spec.Name, rest).
				WithRemediation("give an explicit name with --repo NAME=URL")
		}
	}
	return spec, nil
}

// ParseFlags parses every --repo value in order and finalizes the list with
// the given primary name.
func ParseFlags(values []string, primary string) ([]Spec, error) {
	specs := make([]Spec, 0, len(values))
	for _, v := range values {
		s, err := ParseFlag(v)
		if err != nil {
			return nil, err
		}
		specs = append(specs, s)
	}
	return Finalize(specs, primary)
}

// Finalize validates a list: names and URLs are checked again, duplicate
// names are refused unless renamed with NAME=URL, and exactly one repository
// is primary (the named one, or the first when primary is empty and none is
// marked). It returns a copy; the input is not modified.
func Finalize(specs []Spec, primary string) ([]Spec, error) {
	if len(specs) == 0 {
		if primary != "" {
			return nil, ops.New(ops.CategoryInvalidInput, "--primary names a repository but no --repo was given")
		}
		return nil, nil
	}
	out := make([]Spec, 0, len(specs))
	seen := map[string]string{}
	for _, s := range specs {
		if !ValidName(s.Name) {
			return nil, ops.Newf(ops.CategoryInvalidInput, "repository name %q is not usable as a directory name", s.Name)
		}
		if err := ValidateURL(s.URL); err != nil {
			return nil, err
		}
		if s.Ref != "" && !ValidRef(s.Ref) {
			return nil, ops.Newf(ops.CategoryInvalidInput, "ref %q of repository %s is not a branch or tag name git accepts", s.Ref, s.Name)
		}
		if prev, dup := seen[s.Name]; dup {
			return nil, ops.Newf(ops.CategoryInvalidInput, "two repositories would land in /workspace/%s (%s and %s)", s.Name, prev, s.URL).
				WithRemediation("rename one of them with --repo NAME=URL")
		}
		seen[s.Name] = s.URL
		out = append(out, Spec{Name: s.Name, URL: s.URL, Ref: s.Ref, Primary: s.Primary})
	}
	marked := -1
	for i := range out {
		if out[i].Primary {
			if marked >= 0 {
				return nil, ops.Newf(ops.CategoryInvalidInput, "repositories %s and %s are both marked primary", out[marked].Name, out[i].Name)
			}
			marked = i
		}
	}
	if primary != "" {
		idx := -1
		for i := range out {
			if out[i].Name == primary {
				idx = i
			}
		}
		if idx < 0 {
			return nil, ops.Newf(ops.CategoryInvalidInput, "--primary %q does not name one of the repositories (%s)", primary, strings.Join(names(out), ", "))
		}
		if marked >= 0 && marked != idx {
			return nil, ops.Newf(ops.CategoryInvalidInput, "--primary %q conflicts with the repository already marked primary (%s)", primary, out[marked].Name)
		}
		marked = idx
	}
	if marked < 0 {
		marked = 0
	}
	for i := range out {
		out[i].Primary = i == marked
	}
	return out, nil
}

// Primary returns the primary repository of a finalized list, or nil.
func Primary(specs []Spec) *Spec {
	for i := range specs {
		if specs[i].Primary {
			return &specs[i]
		}
	}
	return nil
}

func names(specs []Spec) []string {
	out := make([]string, 0, len(specs))
	for _, s := range specs {
		out = append(out, s.Name)
	}
	return out
}

// Describe renders one repository for tables and inspect output.
func Describe(s Spec) string {
	out := s.URL
	if s.Ref != "" {
		out += "#" + s.Ref
	}
	return fmt.Sprintf("%s -> /workspace/%s", out, s.Name)
}

// Sorted returns the names of a list in a stable order, for messages.
func Sorted(specs []Spec) []string {
	n := names(specs)
	sort.Strings(n)
	return n
}
