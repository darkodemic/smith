// Package collect reads an operator's setup on the client, as the operator,
// and turns a manifest into a revision: the file list with hashes, the
// projections the daemon needs, and a preview of what leaves the device.
// It follows symbolic links (ADR-0025 D1 amendment) and refuses targets that
// hold keys or credentials, files whose names look like secrets, settings
// keys that carry a route or a credential helper, and MCP configuration with
// literal secrets. Nothing is executed and nothing is sent from here.
package collect

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"syscall"

	"github.com/darkodemic/smith/internal/agentsetup"
	"github.com/darkodemic/smith/internal/credpaths"
	"github.com/darkodemic/smith/internal/localrepo"
	"github.com/darkodemic/smith/internal/ops"
)

// Blob is where the content of one hash can be read again for the upload:
// a file on disk or bytes the collector produced (the normalized MCP file).
type Blob struct {
	Path string
	Data []byte
}

// Link is a symbolic link the collector followed, shown in the preview.
type Link struct {
	From string `json:"from"`
	To   string `json:"to"`
}

// Preview is what the operator sees before content leaves the device:
// metadata only, never file content.
type Preview struct {
	Files             int      `json:"files"`
	Bytes             int64    `json:"bytes"`
	Home              []string `json:"home,omitempty"`
	Instructions      bool     `json:"instructions,omitempty"`
	Skills            []string `json:"skills,omitempty"`
	Agents            []string `json:"agents,omitempty"`
	SettingsKeys      []string `json:"settings_keys,omitempty"`
	MCPServers        []string `json:"mcp_servers,omitempty"`
	OAuthMCP          []string `json:"oauth_mcp,omitempty"`
	Plugins           []string `json:"plugins,omitempty"`
	CodexInstructions bool     `json:"codex_instructions,omitempty"`
	Secrets           []string `json:"secrets,omitempty"`
	Requires          []string `json:"requires,omitempty"`
	Links             []Link   `json:"links,omitempty"`
	Warnings          []string `json:"warnings,omitempty"`
}

// Result is a collected revision with the means to upload it.
type Result struct {
	Revision   *agentsetup.Revision
	RevisionID string
	Blobs      map[string]Blob
	Preview    Preview
	// Cache is the refreshed hash cache to save after a successful publish.
	Cache *Cache
}

// Options control one collection.
type Options struct {
	// Home is the operator's home directory, absolute.
	Home string
	// Cache holds hashes from the previous run; nil hashes everything.
	Cache *Cache
}

// Collect reads what the manifest selects.
func Collect(m *agentsetup.Manifest, opt Options) (*Result, error) {
	if !filepath.IsAbs(opt.Home) {
		return nil, ops.New(ops.CategoryInternal, "the home directory must be absolute")
	}
	realHome, err := filepath.EvalSymlinks(opt.Home)
	if err != nil {
		return nil, ops.Wrap(ops.CategoryPrecondition, err, "the home directory cannot be resolved")
	}
	c := &collector{
		home:     filepath.Clean(opt.Home),
		realHome: filepath.Clean(realHome),
		old:      opt.Cache,
		cache:    NewCache(),
		files:    map[string]agentsetup.FileEntry{},
		blobs:    map[string]Blob{},
		allowed:  map[string]bool{},
		rev:      &agentsetup.Revision{Contract: agentsetup.Contract, Setup: m.Name},
	}
	for _, p := range m.AllowSecretLike {
		rel, _ := agentsetup.HomeRel(p)
		c.allowed[rel] = true
	}
	for _, p := range m.Include {
		rel, err := agentsetup.HomeRel(p)
		if err != nil {
			return nil, err
		}
		if err := c.addTree(filepath.Join(c.home, rel), agentsetup.TreeHome+"/"+rel, treeAll, nil); err != nil {
			return nil, err
		}
		c.rev.Home = append(c.rev.Home, rel)
	}
	if m.Claude != nil {
		if err := c.collectClaude(m); err != nil {
			return nil, err
		}
	}
	if m.MCP != "" || len(m.OAuthMCP) > 0 {
		if err := c.collectMCP(m); err != nil {
			return nil, err
		}
	}
	if m.Codex != nil && m.Codex.Instructions != "" {
		rel, _ := agentsetup.HomeRel(m.Codex.Instructions)
		logical := filepath.Join(c.home, rel)
		real, info, err := c.resolve(logical)
		if err != nil {
			return nil, err
		}
		if !info.Mode().IsRegular() {
			return nil, ops.Newf(ops.CategoryInvalidInput, "codex.instructions %s is not a file", m.Codex.Instructions)
		}
		if err := c.addFile(logical, real, info, agentsetup.CodexInstructions); err != nil {
			return nil, err
		}
		c.rev.Codex = &agentsetup.CodexPart{Instructions: true}
	}
	c.rev.Secrets = append([]string(nil), m.Secrets...)
	c.rev.Requires = append([]string(nil), m.Requires...)
	for _, f := range c.files {
		c.rev.Files = append(c.rev.Files, f)
	}
	c.rev.Normalize()
	if err := c.rev.Validate(); err != nil {
		return nil, err
	}
	id, err := c.rev.ID()
	if err != nil {
		return nil, err
	}
	c.preview.Files = len(c.rev.Files)
	c.preview.Bytes = c.rev.TotalBytes()
	c.preview.Home = c.rev.Home
	c.preview.Secrets = c.rev.Secrets
	c.preview.Requires = c.rev.Requires
	c.preview.MCPServers = c.rev.MCPServers
	for name := range c.rev.OAuthMCP {
		c.preview.OAuthMCP = append(c.preview.OAuthMCP, name)
	}
	sort.Strings(c.preview.OAuthMCP)
	c.preview.CodexInstructions = c.rev.Codex != nil && c.rev.Codex.Instructions
	if cl := c.rev.Claude; cl != nil {
		c.preview.Instructions = cl.Instructions
		c.preview.Skills = cl.Skills
		c.preview.Agents = cl.Agents
		c.preview.Plugins = cl.Plugins
		for k := range cl.Settings {
			c.preview.SettingsKeys = append(c.preview.SettingsKeys, k)
		}
		sort.Strings(c.preview.SettingsKeys)
	}
	sort.Slice(c.preview.Links, func(i, j int) bool { return c.preview.Links[i].From < c.preview.Links[j].From })
	return &Result{Revision: c.rev, RevisionID: id, Blobs: c.blobs, Preview: c.preview, Cache: c.cache}, nil
}

// treeFilter selects files inside a walked tree.
type treeFilter int

const (
	treeAll treeFilter = iota
	treeMarkdown
)

type collector struct {
	// home is the operator's home as given; realHome is where it really
	// lives, with every link in its path followed. Resolved file paths are
	// compared against realHome: on a host whose /home is a link (Fedora
	// Silverblue, a home on a linked mount) nothing would otherwise start
	// with home, and the credential list would never match.
	home     string
	realHome string
	old      *Cache
	cache    *Cache
	files    map[string]agentsetup.FileEntry
	blobs    map[string]Blob
	allowed  map[string]bool
	rev      *agentsetup.Revision
	preview  Preview
	total    int64
}

func (c *collector) claudePart() *agentsetup.ClaudePart {
	if c.rev.Claude == nil {
		c.rev.Claude = &agentsetup.ClaudePart{}
	}
	return c.rev.Claude
}

// tilde shortens a path under the home directory for messages.
func (c *collector) tilde(p string) string {
	if p == c.home {
		return "~"
	}
	if strings.HasPrefix(p, c.home+"/") {
		return "~/" + strings.TrimPrefix(p, c.home+"/")
	}
	return p
}

// resolve follows symbolic links and records the link in the preview.
func (c *collector) resolve(logical string) (string, os.FileInfo, error) {
	real, err := filepath.EvalSymlinks(logical)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return "", nil, ops.Newf(ops.CategoryNotFound, "%s does not exist (or a link on the way points nowhere)", c.tilde(logical))
		}
		return "", nil, ops.Wrap(ops.CategoryPrecondition, err, "cannot resolve "+c.tilde(logical))
	}
	// Only the link itself goes into the preview, not every path below a
	// linked directory.
	if li, err := os.Lstat(logical); err == nil && li.Mode()&os.ModeSymlink != 0 {
		c.preview.Links = append(c.preview.Links, Link{From: c.tilde(logical), To: c.tilde(real)})
	}
	if err := c.forbidden(real); err != nil {
		return "", nil, ops.Newf(ops.CategoryPolicy, "%s: %v", c.tilde(logical), err)
	}
	info, err := os.Stat(real)
	if err != nil {
		return "", nil, ops.Wrap(ops.CategoryPrecondition, err, "cannot read "+c.tilde(logical))
	}
	return real, info, nil
}

// forbiddenUnderHome are real locations no setup reads, wherever a link
// points from.
var forbiddenUnderHome = []string{
	".ssh", ".gnupg", ".aws", ".kube", ".docker", ".password-store", ".local/share/keyrings",
	".config/gcloud", ".config/gh", ".config/smith", ".netrc", ".git-credentials",
	".claude.json", ".claude/.credentials.json", ".codex/auth.json",
}

// forbidden refuses a resolved path that holds keys or credentials, or lies
// in the state part of an agent home.
func (c *collector) forbidden(real string) error {
	if !strings.HasPrefix(real, c.realHome+"/") {
		// A setup carries the operator's own configuration, which lives in
		// the home. A link that leaves it (a plugin tree from a marketplace
		// pointing at /etc, /srv or /proc, a skill repository elsewhere)
		// is refused rather than followed into the rest of the host.
		return fmt.Errorf("resolves to %s, outside the home directory; a setup carries only files under the home", real)
	}
	rel := strings.TrimPrefix(real, c.realHome+"/")
	// The setup manifests and the MCP files next to them are the operator's
	// own setup; the rest of the client's Smith configuration is not.
	if strings.HasPrefix(rel, ".config/smith/setups/") {
		return nil
	}
	if f, bad := credpaths.Forbidden(rel); bad {
		return fmt.Errorf("resolves to ~/%s, which holds keys, credentials or history and never enters a sandbox", f)
	}
	for _, f := range forbiddenUnderHome {
		if rel == f || strings.HasPrefix(rel, f+"/") {
			return fmt.Errorf("resolves to ~/%s, which holds keys or credentials and never enters a sandbox", f)
		}
	}
	for dir, allowed := range map[string][]string{
		".claude": {"CLAUDE.md", "hooks", "rules", "commands", "output-styles", "skills", "agents", "plugins"},
		".codex":  {"AGENTS.md", "skills", "prompts", "rules"},
	} {
		if strings.HasPrefix(rel, dir+"/") {
			first := strings.SplitN(strings.TrimPrefix(rel, dir+"/"), "/", 2)[0]
			allowedHere := false
			for _, a := range allowed {
				if a == first {
					allowedHere = true
				}
			}
			if !allowedHere {
				return fmt.Errorf("resolves to ~/%s, part of the agent's history and state", rel)
			}
		}
	}
	return nil
}

// addTree adds a file or a directory tree read from logical to the revision
// under dst. stack holds the directories being walked, to stop link cycles.
func (c *collector) addTree(logical, dst string, filter treeFilter, stack map[string]bool) error {
	real, info, err := c.resolve(logical)
	if err != nil {
		return err
	}
	if info.Mode().IsRegular() {
		return c.addFile(logical, real, info, dst)
	}
	if !info.IsDir() {
		c.preview.Warnings = append(c.preview.Warnings, c.tilde(logical)+" is not a regular file or directory; skipped")
		return nil
	}
	if stack == nil {
		stack = map[string]bool{}
	}
	if stack[real] {
		return ops.Newf(ops.CategoryInvalidInput, "%s links back to a directory it is inside of (%s)", c.tilde(logical), c.tilde(real))
	}
	stack[real] = true
	defer delete(stack, real)
	entries, err := os.ReadDir(real)
	if err != nil {
		return ops.Wrap(ops.CategoryPrecondition, err, "cannot list "+c.tilde(logical))
	}
	for _, e := range entries {
		name := e.Name()
		if skipName(name) {
			continue
		}
		child := filepath.Join(logical, name)
		if filter == treeMarkdown {
			ci, err := os.Stat(child)
			if err == nil && ci.Mode().IsRegular() && !strings.HasSuffix(name, ".md") {
				continue
			}
		}
		if err := c.addTree(child, dst+"/"+name, filter, stack); err != nil {
			return err
		}
	}
	return nil
}

// skipName leaves out version control metadata and desktop litter.
func skipName(name string) bool {
	switch name {
	case ".git", ".hg", ".svn", ".DS_Store", "__pycache__":
		return true
	}
	return false
}

// addFile hashes one regular file (from the cache when it did not change)
// and records it under dst.
func (c *collector) addFile(logical, real string, info os.FileInfo, dst string) error {
	if _, dup := c.files[dst]; dup {
		return ops.Newf(ops.CategoryInvalidInput, "%s would be written twice (from %s)", dst, c.tilde(logical))
	}
	if c.secretLike(logical) || c.secretLike(real) {
		rel := strings.TrimPrefix(logical, c.home+"/")
		if !c.allowed[rel] {
			return ops.Newf(ops.CategoryPolicy, "%s looks like a credential by its name; it does not enter a sandbox", c.tilde(logical)).
				WithRemediation("if it is not one, list it under allow_secret_like in the setup manifest")
		}
	}
	size := info.Size()
	if size > agentsetup.MaxFileBytes {
		return ops.Newf(ops.CategoryInvalidInput, "%s is %d bytes; a setup file may have at most %d", c.tilde(logical), size, agentsetup.MaxFileBytes)
	}
	c.total += size
	if c.total > agentsetup.MaxRevisionBytes {
		return ops.Newf(ops.CategoryInvalidInput, "the setup exceeds %d bytes at %s", agentsetup.MaxRevisionBytes, c.tilde(logical))
	}
	if len(c.files) >= agentsetup.MaxFiles {
		return ops.Newf(ops.CategoryInvalidInput, "the setup exceeds %d files at %s", agentsetup.MaxFiles, c.tilde(logical))
	}
	key := cacheKey(real, info)
	sum, ok := c.old.lookup(real, key)
	if !ok {
		var err error
		if sum, err = hashFile(real); err != nil {
			return ops.Wrap(ops.CategoryPrecondition, err, "cannot read "+c.tilde(logical))
		}
	}
	c.cache.put(real, key, sum)
	mode := uint32(0o644)
	if info.Mode().Perm()&0o111 != 0 {
		mode = 0o755
	}
	c.files[dst] = agentsetup.FileEntry{Path: dst, SHA256: sum, Size: size, Mode: mode}
	if _, have := c.blobs[sum]; !have {
		c.blobs[sum] = Blob{Path: real}
	}
	return nil
}

// addBytes records content the collector produced itself.
func (c *collector) addBytes(dst string, data []byte) {
	sum := agentsetup.HashBytes(data)
	c.files[dst] = agentsetup.FileEntry{Path: dst, SHA256: sum, Size: int64(len(data)), Mode: 0o644}
	c.blobs[sum] = Blob{Data: data}
	c.total += int64(len(data))
}

// secretLike is the ADR-0019 name rule, except that documentation is never a
// credential by name: a skill's references/credentials.md explains them.
func (c *collector) secretLike(p string) bool {
	switch strings.ToLower(path.Ext(p)) {
	case ".md", ".markdown", ".txt", ".rst", ".html":
		return false
	}
	return localrepo.SecretLike(p)
}

func hashFile(p string) (string, error) {
	f, err := os.Open(p)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	h := newHasher()
	if _, err := io.Copy(h, io.LimitReader(f, agentsetup.MaxFileBytes+1)); err != nil {
		return "", err
	}
	return h.sum(), nil
}

// ReadBlob returns the content of a blob for the upload and checks that it
// still has the hash the revision names.
func ReadBlob(b Blob, sum string) ([]byte, error) {
	data := b.Data
	if b.Path != "" {
		var err error
		if data, err = os.ReadFile(b.Path); err != nil {
			return nil, ops.Wrap(ops.CategoryPrecondition, err, "cannot read "+b.Path)
		}
	}
	if agentsetup.HashBytes(data) != sum {
		return nil, ops.Newf(ops.CategoryConflict, "%s changed while the setup was being published", b.Path).
			WithRemediation("push again")
	}
	return data, nil
}

// cacheKey identifies the version of a file the cache may trust: size,
// modification time and inode.
func cacheKey(real string, info os.FileInfo) CacheEntry {
	e := CacheEntry{Size: info.Size(), ModTimeNS: info.ModTime().UnixNano()}
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		e.Inode = st.Ino
		// The change time cannot be set by user tools: a file rewritten
		// with the same size and a preserved mtime (cp -p, rsync -t, a
		// dotfiles tool restoring timestamps) still gets a new ctime, so
		// its old hash is not trusted.
		e.CTimeNS = changeTimeNS(st)
	}
	_ = real
	return e
}

// importRE finds @~/ references in instruction Markdown.
var importRE = regexp.MustCompile(`(^|[\s(])@(~/[^\s)]+)`)

// homeCovered reports whether a home-relative path lies under an include.
func (c *collector) homeCovered(rel string) bool {
	for _, h := range c.rev.Home {
		if rel == h || strings.HasPrefix(rel, h+"/") {
			return true
		}
	}
	return false
}

// readJSON reads a JSON object from the operator's home.
func readJSON(p string) (map[string]json.RawMessage, error) {
	data, err := os.ReadFile(p)
	if err != nil {
		return nil, err
	}
	var out map[string]json.RawMessage
	if err := json.Unmarshal(data, &out); err != nil {
		return nil, fmt.Errorf("%s is not a JSON object: %w", p, err)
	}
	return out, nil
}
