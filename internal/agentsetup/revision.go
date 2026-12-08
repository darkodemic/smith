package agentsetup

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/darkodemic/smith/internal/ops"
)

var (
	hashRE       = regexp.MustCompile(`^[a-f0-9]{64}$`)
	mcpServerRE  = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)
	skillNameRE  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
	pluginNameRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
)

// ValidHash reports whether s is a lower-case hex SHA-256.
func ValidHash(s string) bool { return hashRE.MatchString(s) }

// HashBytes is the hex SHA-256 of b.
func HashBytes(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// Normalize sorts every list of a revision so that equal content has one
// canonical form.
func (r *Revision) Normalize() {
	sort.Slice(r.Files, func(i, j int) bool { return r.Files[i].Path < r.Files[j].Path })
	sort.Strings(r.Home)
	sort.Strings(r.Secrets)
	sort.Strings(r.Requires)
	sort.Strings(r.MCPServers)
	if r.Home == nil {
		r.Home = []string{}
	}
	if r.Files == nil {
		r.Files = []FileEntry{}
	}
	if c := r.Claude; c != nil {
		sort.Strings(c.Skills)
		sort.Strings(c.Agents)
		sort.Strings(c.Plugins)
	}
	for name, o := range r.OAuthMCP {
		sort.Strings(o.Tools)
		r.OAuthMCP[name] = o
	}
}

// Canonical is the JSON form the revision ID is computed over.
func (r *Revision) Canonical() ([]byte, error) {
	cp := *r
	cp.Files = append([]FileEntry(nil), r.Files...)
	cp.Home = append([]string(nil), r.Home...)
	cp.Secrets = append([]string(nil), r.Secrets...)
	cp.Requires = append([]string(nil), r.Requires...)
	cp.MCPServers = append([]string(nil), r.MCPServers...)
	if r.Codex != nil {
		c := *r.Codex
		cp.Codex = &c
	}
	if r.OAuthMCP != nil {
		cp.OAuthMCP = make(map[string]OAuthServer, len(r.OAuthMCP))
		for name, o := range r.OAuthMCP {
			cp.OAuthMCP[name] = OAuthServer{URL: o.URL, Tools: append([]string(nil), o.Tools...)}
		}
	}
	if r.Claude != nil {
		c := *r.Claude
		c.Skills = append([]string(nil), c.Skills...)
		c.Agents = append([]string(nil), c.Agents...)
		c.Plugins = append([]string(nil), c.Plugins...)
		cp.Claude = &c
	}
	cp.Normalize()
	return json.Marshal(&cp)
}

// ID is the revision's content address.
func (r *Revision) ID() (string, error) {
	b, err := r.Canonical()
	if err != nil {
		return "", ops.Wrap(ops.CategoryInternal, err, "revision is not serializable")
	}
	return HashBytes(b), nil
}

// Validate checks a revision as the daemon receives it: structure, paths,
// limits and the consistency of the projections with the file list. It
// never trusts the client's view of what is allowed.
func (r *Revision) Validate() error {
	fail := func(format string, args ...any) error {
		return ops.Newf(ops.CategoryInvalidInput, "setup revision: "+format, args...)
	}
	if r.Contract != Contract {
		return fail("contract %q is not %s; client and daemon versions differ", r.Contract, Contract)
	}
	if !ValidName(r.Setup) {
		return fail("setup name %q is not valid", r.Setup)
	}
	if len(r.Files) > MaxFiles {
		return fail("%d files exceed the limit of %d", len(r.Files), MaxFiles)
	}
	homes := map[string]bool{}
	for _, h := range r.Home {
		if err := ValidateHomeEntry(h); err != nil {
			return fail("home entry %q: %v", h, err)
		}
		if homes[h] {
			return fail("home entry %s is listed twice", h)
		}
		homes[h] = true
	}
	if err := checkOverlap(r.Home); err != nil {
		return fail("home entries: %v", err)
	}
	var total int64
	paths := map[string]bool{}
	for _, f := range r.Files {
		if len(f.Path) > MaxPathBytes {
			return fail("path is longer than %d bytes", MaxPathBytes)
		}
		if err := cleanRel(f.Path); err != nil {
			return fail("path %q: %v", f.Path, err)
		}
		if !ValidHash(f.SHA256) {
			return fail("%s: hash is not a SHA-256", f.Path)
		}
		if f.Size < 0 || f.Size > MaxFileBytes {
			return fail("%s: size %d is outside 0..%d", f.Path, f.Size, MaxFileBytes)
		}
		if f.Mode != 0o644 && f.Mode != 0o755 {
			return fail("%s: mode %o must be 644 or 755", f.Path, f.Mode)
		}
		if paths[f.Path] {
			return fail("%s is listed twice", f.Path)
		}
		paths[f.Path] = true
		total += f.Size
		if err := r.placed(f.Path, homes); err != nil {
			return fail("%s: %v", f.Path, err)
		}
	}
	if total > MaxRevisionBytes {
		return fail("%d bytes exceed the limit of %d", total, MaxRevisionBytes)
	}
	// A path must not be both a file and the directory of another file.
	for p := range paths {
		for dir := parentDir(p); dir != ""; dir = parentDir(dir) {
			if paths[dir] {
				return fail("%s is a file and a directory", dir)
			}
		}
	}
	for _, h := range r.Home {
		if !paths[TreeHome+"/"+h] && !hasPrefix(paths, TreeHome+"/"+h+"/") {
			return fail("home entry %s has no files", h)
		}
	}
	if r.MCP != paths[SetupMCP] {
		return fail("mcp flag does not match %s", SetupMCP)
	}
	if !r.MCP && len(r.MCPServers) > 0 {
		return fail("MCP servers are listed without %s", SetupMCP)
	}
	for _, s := range r.MCPServers {
		if !mcpServerRE.MatchString(s) {
			return fail("MCP server name %q is not valid", s)
		}
	}
	for name, o := range r.OAuthMCP {
		if !contains(r.MCPServers, name) {
			return fail("OAuth MCP server %s has no entry in %s", name, SetupMCP)
		}
		if err := checkOAuthServer(o.URL, o.Tools); err != nil {
			return fail("OAuth MCP server %s: %v", name, err)
		}
	}
	codexInstructions := r.Codex != nil && r.Codex.Instructions
	if codexInstructions != paths[CodexInstructions] {
		return fail("codex instructions flag does not match %s", CodexInstructions)
	}
	if err := r.validateClaude(paths); err != nil {
		return fail("%v", err)
	}
	for _, v := range r.Secrets {
		if !ValidSecretVar(v) {
			return fail("secret %q is not a variable name", v)
		}
		if err := checkSecretVar(v); err != nil {
			return fail("%v", err)
		}
	}
	for _, t := range r.Requires {
		if !toolRE.MatchString(t) {
			return fail("requirement %q is not a tool name", t)
		}
	}
	return nil
}

// placed checks that a file path lies under a declared part of the tree.
func (r *Revision) placed(p string, homes map[string]bool) error {
	switch {
	case strings.HasPrefix(p, TreeHome+"/"):
		rel := strings.TrimPrefix(p, TreeHome+"/")
		for h := range homes {
			if rel == h || strings.HasPrefix(rel, h+"/") {
				return nil
			}
		}
		return fmt.Errorf("lies under home/ but under no home entry")
	case p == ClaudeInstructions || p == SetupMCP || p == CodexInstructions:
		return nil
	case strings.HasPrefix(p, ClaudeSkillsDir+"/"), strings.HasPrefix(p, ClaudeAgentsDir+"/"), strings.HasPrefix(p, ClaudePluginsDir+"/"):
		return nil
	}
	return fmt.Errorf("is outside the parts of a setup (home/, mcp.json, claude/CLAUDE.md, claude/.claude/skills, claude/.claude/agents, claude/plugins, codex/AGENTS.md)")
}

func (r *Revision) validateClaude(paths map[string]bool) error {
	c := r.Claude
	if c == nil {
		for p := range paths {
			if strings.HasPrefix(p, TreeClaude+"/") {
				return fmt.Errorf("%s belongs to the claude part, which the revision does not declare", p)
			}
		}
		return nil
	}
	if c.Instructions != paths[ClaudeInstructions] {
		return fmt.Errorf("claude instructions flag does not match %s", ClaudeInstructions)
	}
	if c.PermissionMode != "" && !contains(PermissionModes, c.PermissionMode) {
		return fmt.Errorf("permission mode %q is not one Claude Code documents", c.PermissionMode)
	}
	skills := map[string]bool{}
	for _, s := range c.Skills {
		if !skillNameRE.MatchString(s) {
			return fmt.Errorf("skill name %q is not valid", s)
		}
		if !paths[ClaudeSkillsDir+"/"+s+"/SKILL.md"] {
			return fmt.Errorf("skill %s has no SKILL.md", s)
		}
		skills[s] = true
	}
	plugins := map[string]bool{}
	for _, p := range c.Plugins {
		if !pluginNameRE.MatchString(p) {
			return fmt.Errorf("plugin name %q is not valid", p)
		}
		if !hasPrefix(paths, ClaudePluginsDir+"/"+p+"/") {
			return fmt.Errorf("plugin %s has no files", p)
		}
		plugins[p] = true
	}
	agents := map[string]bool{}
	for _, a := range c.Agents {
		if !paths[ClaudeAgentsDir+"/"+a] || !strings.HasSuffix(a, ".md") {
			return fmt.Errorf("agent %s is not a Markdown file of the revision", a)
		}
		agents[a] = true
	}
	for p := range paths {
		switch {
		case strings.HasPrefix(p, ClaudeSkillsDir+"/"):
			if name := strings.SplitN(strings.TrimPrefix(p, ClaudeSkillsDir+"/"), "/", 2)[0]; !skills[name] {
				return fmt.Errorf("%s belongs to no declared skill", p)
			}
		case strings.HasPrefix(p, ClaudePluginsDir+"/"):
			if name := strings.SplitN(strings.TrimPrefix(p, ClaudePluginsDir+"/"), "/", 2)[0]; !plugins[name] {
				return fmt.Errorf("%s belongs to no declared plugin", p)
			}
		case strings.HasPrefix(p, ClaudeAgentsDir+"/"):
			if !agents[strings.TrimPrefix(p, ClaudeAgentsDir+"/")] {
				return fmt.Errorf("%s is not a declared agent", p)
			}
		}
	}
	for k, v := range c.Settings {
		if !settingKeyRE.MatchString(k) || contains(DeniedSettingsKeys, k) {
			return fmt.Errorf("settings key %q is not allowed", k)
		}
		if !json.Valid(v) {
			return fmt.Errorf("settings key %s holds invalid JSON", k)
		}
	}
	return nil
}

func parentDir(p string) string {
	i := strings.LastIndex(p, "/")
	if i <= 0 {
		return ""
	}
	return p[:i]
}

func hasPrefix(paths map[string]bool, prefix string) bool {
	for p := range paths {
		if strings.HasPrefix(p, prefix) {
			return true
		}
	}
	return false
}
