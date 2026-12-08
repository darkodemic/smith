// Package gitident is the git identity of commits made in a sandbox
// (ADR-0021): which name and email a repository's commits carry, decided
// from the git-forge profiles of the sandbox's project and the operator's
// own git configuration, and the git configuration files smithd writes so
// that every repository gets the identity of the profile serving its remote.
package gitident

import (
	"fmt"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/darkodemic/smith/internal/gitsign"
	"github.com/darkodemic/smith/internal/gitsign/keydoc"
	"github.com/darkodemic/smith/internal/ops"
)

// Limits of an identity. git itself accepts longer values, but nothing
// sensible needs them and they end up in every commit.
const (
	MaxNameRunes = 200
	MaxEmailLen  = 254
)

// Identity is the name and email of a commit's author and committer.
type Identity struct {
	Name  string `json:"name"`
	Email string `json:"email"`
}

// String renders the identity the way git shows it: "Name <email>".
func (i Identity) String() string { return i.Name + " <" + i.Email + ">" }

// New builds an identity from its two parts: nil when both are empty, an
// error when only one is given or either is not valid.
func New(name, email string) (*Identity, error) {
	name, email = strings.TrimSpace(name), strings.TrimSpace(email)
	if name == "" && email == "" {
		return nil, nil
	}
	if name == "" || email == "" {
		return nil, ops.New(ops.CategoryInvalidInput, "a git identity needs both a name and an email").
			WithRemediation("pass --git-name and --git-email together")
	}
	id := &Identity{Name: name, Email: email}
	if err := id.Validate(); err != nil {
		return nil, err
	}
	return id, nil
}

// Parse reads "Name <email>".
func Parse(s string) (*Identity, error) {
	s = strings.TrimSpace(s)
	open := strings.LastIndex(s, "<")
	if open < 0 || !strings.HasSuffix(s, ">") {
		return nil, ops.Newf(ops.CategoryInvalidInput, "%q is not a git identity", s).
			WithRemediation(`write it as Name <email>, for example "Ana Anić <ana@example.com>"`)
	}
	return New(s[:open], s[open+1:len(s)-1])
}

// Validate checks that the identity can be written into a git configuration
// file and a commit unchanged.
func (i Identity) Validate() error {
	if i.Name == "" || utf8.RuneCountInString(i.Name) > MaxNameRunes || !utf8.ValidString(i.Name) ||
		strings.ContainsAny(i.Name, "<>") || hasControl(i.Name) || strings.TrimSpace(i.Name) != i.Name {
		return ops.Newf(ops.CategoryInvalidInput, "git name %q is not valid", i.Name).
			WithRemediation(fmt.Sprintf("use 1 to %d characters without '<', '>' or control characters", MaxNameRunes))
	}
	local, domain, ok := strings.Cut(i.Email, "@")
	if !ok || local == "" || domain == "" || strings.Contains(domain, "@") || len(i.Email) > MaxEmailLen ||
		!utf8.ValidString(i.Email) || strings.ContainsAny(i.Email, "<>\"\\") || hasControl(i.Email) || strings.IndexFunc(i.Email, unicode.IsSpace) >= 0 {
		return ops.Newf(ops.CategoryInvalidInput, "git email %q is not valid", i.Email).
			WithRemediation(fmt.Sprintf("use one address with a single '@', no spaces, up to %d characters", MaxEmailLen))
	}
	return nil
}

func hasControl(s string) bool {
	return strings.IndexFunc(s, func(r rune) bool { return unicode.IsControl(r) || unicode.Is(unicode.Cf, r) }) >= 0
}

// Sources of a sandbox's default identity.
const (
	// SourceProject is the identity every git-forge profile of the project
	// that has one shares.
	SourceProject = "project"
	// SourceHost is the operator's git identity the CLI sent when the
	// sandbox was created.
	SourceHost = "host"
)

// HostIdentity is the identity of the git-forge profile that serves a host.
type HostIdentity struct {
	Host    string `json:"host"`
	Profile string `json:"profile"`
	Identity
}

// States of commit signing on a forge host (ADR-0035 D6).
const (
	// SigningNone: the profile serving the host has no signing key.
	SigningNone = "none"
	// SigningSigned: the key and the git configuration that signs with it
	// are staged in the running runtime.
	SigningSigned = "signed"
	// SigningNotStaged: the profile has a key, but the running runtime does
	// not hold it, so commits there are not signed.
	SigningNotStaged = "not staged"
)

// HostSigning is commit signing on one forge host: the key of the git-forge
// profile that serves the host, and whether the sandbox signs with it.
type HostSigning struct {
	Host    string `json:"host"`
	Profile string `json:"profile"`
	// Fingerprint and PublicKey are empty when the profile has no key.
	Fingerprint string `json:"fingerprint,omitempty"`
	PublicKey   string `json:"public_key,omitempty"`
	// State is one of the Signing constants. For a profile with a key it
	// is observed in the running runtime, and only a start and an explicit
	// inspect observe it: it is empty in every other view and for a
	// sandbox that does not run, where the key is staged at the start.
	State string `json:"state,omitempty"`
}

// HasKey reports whether the profile serving the host has a signing key.
func (h HostSigning) HasKey() bool { return h.PublicKey != "" }

// Plan is the identity of a sandbox: one per forge host, applied to the
// repositories with a remote on that host, and a default for the others.
type Plan struct {
	Default *Identity `json:"default,omitempty"`
	// DefaultSource is SourceProject or SourceHost; DefaultProfiles names
	// the profiles a project default comes from.
	DefaultSource   string         `json:"default_source,omitempty"`
	DefaultProfiles []string       `json:"default_profiles,omitempty"`
	Hosts           []HostIdentity `json:"hosts,omitempty"`
	// Signing is commit signing per forge host that supports it (ADR-0035),
	// sorted by host. The file of a host with a key includes the signing
	// configuration that is staged with the key; the state plays no part in
	// what is written.
	Signing []HostSigning `json:"signing,omitempty"`
}

// Empty reports whether the plan sets no identity at all.
func (p Plan) Empty() bool { return p.Default == nil && len(p.Hosts) == 0 }

// HostIdentityOf is the identity of the profile serving host, nil when
// that profile has none.
func (p Plan) HostIdentityOf(host string) *Identity {
	for _, h := range p.Hosts {
		if h.Host == host {
			id := h.Identity
			return &id
		}
	}
	return nil
}

// WithSigning returns the plan with its signing entries, sorted by host.
func (p Plan) WithSigning(signing []HostSigning) Plan {
	p.Signing = append([]HostSigning(nil), signing...)
	sort.Slice(p.Signing, func(i, j int) bool { return p.Signing[i].Host < p.Signing[j].Host })
	return p
}

// Decide applies ADR-0021 D3: every profile with an identity covers its
// host; the default is the identity those profiles share, else the host
// identity, else none.
func Decide(profiles []HostIdentity, host *Identity) Plan {
	var p Plan
	p.Hosts = append(p.Hosts, profiles...)
	sort.Slice(p.Hosts, func(i, j int) bool { return p.Hosts[i].Host < p.Hosts[j].Host })
	if len(p.Hosts) > 0 {
		shared := p.Hosts[0].Identity
		same := true
		for _, h := range p.Hosts[1:] {
			same = same && h.Identity == shared
		}
		if same {
			p.Default, p.DefaultSource = &shared, SourceProject
			for _, h := range p.Hosts {
				p.DefaultProfiles = append(p.DefaultProfiles, h.Profile)
			}
			return p
		}
	}
	if host != nil {
		id := *host
		p.Default, p.DefaultSource = &id, SourceHost
	}
	return p
}

// File names below the sandbox user's git configuration directory
// (~/.config/git): the configuration git reads as the user's XDG global
// file, the directory of the per-host files it includes, and the allowed
// signers file below that directory.
const (
	ConfigFile         = "config"
	HostDir            = "smith"
	AllowedSignersFile = "allowed_signers"
)

// UserFileComment is the content smithd gives ~/.gitconfig when it does not
// exist yet: git writes `git config --global` there only when the file
// exists, otherwise into the XDG file, which smithd rewrites on every start.
const UserFileComment = "# Your git settings in this sandbox. They override ~/.config/git/config,\n" +
	"# which smithd writes on every start (ADR-0021).\n"

// Files renders the configuration smithd owns: the XDG global file, and the
// files below the host directory, keyed by their path relative to the
// configuration directory: one per host with an identity or a signing key,
// and the allowed signers file. The allowed signers file is written
// whenever a host could sign, with or without a key, so a key removed
// since the last start leaves it too.
//
// A host with a key does not get the signing block itself. These files
// live in the sandbox user's persistent home and the key on a tmpfs: a
// block here would outlive the key, and git refuses every commit when
// user.signingkey names a missing file. The host's file includes the
// configuration the supervisor stages next to the key (keydoc.GitConfig);
// git skips an include that is not there, so a sandbox without the key
// commits unsigned.
func (p Plan) Files() (config []byte, hosts map[string][]byte) {
	var b strings.Builder
	b.WriteString("# Written by smithd on every start (ADR-0021). Your own settings go in\n")
	b.WriteString("# ~/.gitconfig or in a repository, which override this file.\n")
	if p.Default != nil {
		writeUser(&b, *p.Default)
	}
	type hostFile struct {
		host     string
		identity *HostIdentity
		signing  *HostSigning
	}
	var files []*hostFile
	byHost := map[string]*hostFile{}
	file := func(host string) *hostFile {
		f := byHost[host]
		if f == nil {
			f = &hostFile{host: host}
			byHost[host] = f
			files = append(files, f)
		}
		return f
	}
	for i := range p.Hosts {
		file(p.Hosts[i].Host).identity = &p.Hosts[i]
	}
	for i := range p.Signing {
		if sg := &p.Signing[i]; sg.HasKey() && keydoc.ValidHost(sg.Host) == nil {
			file(sg.Host).signing = sg
		}
	}
	sort.SliceStable(files, func(i, j int) bool { return files[i].host < files[j].host })
	hosts = map[string][]byte{}
	var signers strings.Builder
	signers.WriteString("# Written by smithd on every start (ADR-0035): the keys this sandbox signs\n")
	signers.WriteString("# commits with, so that git verifies its own signatures.\n")
	for _, f := range files {
		rel := HostDir + "/" + f.host + ".gitconfig"
		var hb strings.Builder
		profile := ""
		switch {
		case f.identity != nil:
			profile = f.identity.Profile
		case f.signing != nil:
			profile = f.signing.Profile
		}
		fmt.Fprintf(&hb, "# Written by smithd (ADR-0021): commits in repositories with a remote on %s,\n", f.host)
		fmt.Fprintf(&hb, "# through the git-forge profile %s.\n", profile)
		if f.identity != nil {
			writeUser(&hb, f.identity.Identity)
		}
		if f.signing != nil {
			fmt.Fprintf(&hb, "[include]\n\tpath = %s\n", quote(keydoc.ConfigPath(f.host)))
			if f.identity != nil && signerPrincipal(f.identity.Email) {
				signers.WriteString(gitsign.AllowedSigner(f.identity.Email, f.signing.PublicKey) + "\n")
			}
		}
		hosts[rel] = []byte(hb.String())
		for _, pattern := range remotePatterns(f.host) {
			fmt.Fprintf(&b, "[includeIf %s]\n\tpath = %s\n", quote("hasconfig:remote.*.url:"+pattern), quote(rel))
		}
	}
	if len(p.Signing) > 0 {
		hosts[HostDir+"/"+AllowedSignersFile] = []byte(signers.String())
	}
	return []byte(b.String()), hosts
}

// SigningNote is what an agent in a sandbox is told about signing
// (ADR-0035 D3): which repositories git signs in, and how a tag is made now
// that every new tag is a signed one. hosts are the forge hosts whose key is
// staged; without any there is nothing to tell and the note is empty. It is
// a description of the sandbox, not a policy: the agent's own git
// configuration stays above Smith's.
func SigningNote(hosts []string) string {
	var valid []string
	for _, h := range hosts {
		if keydoc.ValidHost(h) == nil {
			valid = append(valid, h)
		}
	}
	if len(valid) == 0 {
		return ""
	}
	sort.Strings(valid)
	on := valid[0]
	if n := len(valid); n > 1 {
		on = strings.Join(valid[:n-1], ", ") + " or " + valid[n-1]
	}
	return "## Git signing\n\n" +
		"In a repository whose remote is on " + on + ", git signs every commit and every new tag with an SSH key that Smith staged for this sandbox. A commit needs nothing from you. A signed tag carries a message:\n\n" +
		"- `git tag NAME -m \"MESSAGE\"` makes a signed tag. `-m \"\"` is accepted when there is nothing to say.\n" +
		"- `git tag NAME` without `-m` is refused by git, which asks for a message. Give `-m`.\n" +
		"- `git tag --no-sign NAME` makes a lightweight tag without a signature, for a tool that needs one.\n\n" +
		"Listing, deleting and pushing tags work as always. Repositories with another remote are not signed.\n"
}

// signerPrincipal reports whether an email can stand as the principal of
// an allowed signers line unchanged: the field is a pattern list, where
// these characters mean something else.
func signerPrincipal(email string) bool { return !strings.ContainsAny(email, "*?!,") }

// remotePatterns are the remote URL forms of a host: HTTPS, which smith
// sets up, and the two SSH forms an agent might add. In git's glob "**"
// crosses "/" only as a whole path component, so the scp-like form needs
// "*/**" for owner/name.
func remotePatterns(host string) []string {
	return []string{"https://" + host + "/**", "git@" + host + ":*/**", "ssh://git@" + host + "/**"}
}

func writeUser(b *strings.Builder, id Identity) {
	fmt.Fprintf(b, "[user]\n\tname = %s\n\temail = %s\n", quote(id.Name), quote(id.Email))
}

// quote renders a git configuration value or subsection name in double
// quotes; Validate already refused newlines and control characters.
func quote(s string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s) + `"`
}
