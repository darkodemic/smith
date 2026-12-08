package collect

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/darkodemic/smith/internal/agentsetup"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/redact"
)

// collectClaude reads the claude part of a manifest.
func (c *collector) collectClaude(m *agentsetup.Manifest) error {
	in := m.Claude
	part := c.claudePart()
	part.PermissionMode = in.PermissionMode
	if in.Instructions != "" {
		rel, _ := agentsetup.HomeRel(in.Instructions)
		logical := filepath.Join(c.home, rel)
		real, info, err := c.resolve(logical)
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return ops.Newf(ops.CategoryInvalidInput, "claude.instructions %s is not a file", in.Instructions)
		}
		if err := c.addFile(logical, real, info, agentsetup.ClaudeInstructions); err != nil {
			return err
		}
		part.Instructions = true
		c.checkImports(real, in.Instructions)
	}
	if err := c.collectSkills(in.Skills, part); err != nil {
		return err
	}
	if err := c.collectAgents(in.Agents, part); err != nil {
		return err
	}
	if len(in.SettingsKeys) > 0 {
		if err := c.collectSettings(in.SettingsKeys, part); err != nil {
			return err
		}
	}
	if err := c.collectPlugins(in.Plugins, part); err != nil {
		return err
	}
	return nil
}

// checkImports warns about @~/ imports of the instructions that no include
// brings along: in a sandbox they would point at nothing.
func (c *collector) checkImports(real, label string) {
	data, err := os.ReadFile(real)
	if err != nil {
		return
	}
	inFence := false
	sc := bufio.NewScanner(bytes.NewReader(data))
	for sc.Scan() {
		line := sc.Text()
		if strings.HasPrefix(strings.TrimSpace(line), "```") {
			inFence = !inFence
			continue
		}
		if inFence {
			continue
		}
		for _, m := range importRE.FindAllStringSubmatch(line, -1) {
			rel := strings.TrimPrefix(m[2], "~/")
			if !c.homeCovered(rel) {
				c.preview.Warnings = append(c.preview.Warnings, fmt.Sprintf("%s imports %s, which no include brings into the sandbox", label, m[2]))
			}
		}
	}
}

// collectSkills adds skill directories. A listed path is either one skill
// (it holds SKILL.md) or a directory of skills; hidden entries and entries
// without SKILL.md are skipped.
func (c *collector) collectSkills(sources []string, part *agentsetup.ClaudePart) error {
	from := map[string]string{}
	for _, src := range sources {
		rel, _ := agentsetup.HomeRel(src)
		logical := filepath.Join(c.home, rel)
		real, info, err := c.resolve(logical)
		if err != nil {
			return err
		}
		if !info.IsDir() {
			return ops.Newf(ops.CategoryInvalidInput, "claude.skills %s is not a directory", src)
		}
		var candidates []string
		if isFile(filepath.Join(real, "SKILL.md")) {
			candidates = []string{logical}
		} else {
			entries, err := os.ReadDir(real)
			if err != nil {
				return ops.Wrap(ops.CategoryPrecondition, err, "cannot list "+src)
			}
			for _, e := range entries {
				if strings.HasPrefix(e.Name(), ".") {
					continue
				}
				child := filepath.Join(logical, e.Name())
				if !isFile(filepath.Join(child, "SKILL.md")) {
					c.preview.Warnings = append(c.preview.Warnings, c.tilde(child)+" has no SKILL.md; skipped")
					continue
				}
				candidates = append(candidates, child)
			}
		}
		for _, cand := range candidates {
			name := filepath.Base(cand)
			if prev, dup := from[name]; dup {
				return ops.Newf(ops.CategoryInvalidInput, "two skills are named %s: %s and %s", name, prev, c.tilde(cand))
			}
			from[name] = c.tilde(cand)
			if err := c.addTree(cand, agentsetup.ClaudeSkillsDir+"/"+name, treeAll, nil); err != nil {
				return err
			}
			part.Skills = append(part.Skills, name)
		}
	}
	return nil
}

// collectAgents adds subagent definitions: a Markdown file, or every
// Markdown file below a directory with its relative path kept.
func (c *collector) collectAgents(sources []string, part *agentsetup.ClaudePart) error {
	for _, src := range sources {
		rel, _ := agentsetup.HomeRel(src)
		logical := filepath.Join(c.home, rel)
		_, info, err := c.resolve(logical)
		if err != nil {
			return err
		}
		if info.Mode().IsRegular() {
			if !strings.HasSuffix(logical, ".md") {
				return ops.Newf(ops.CategoryInvalidInput, "claude.agents %s is not a Markdown file", src)
			}
			if err := c.addTree(logical, agentsetup.ClaudeAgentsDir+"/"+filepath.Base(logical), treeAll, nil); err != nil {
				return err
			}
			continue
		}
		if err := c.addTree(logical, agentsetup.ClaudeAgentsDir, treeMarkdown, nil); err != nil {
			return err
		}
	}
	for p := range c.files {
		if strings.HasPrefix(p, agentsetup.ClaudeAgentsDir+"/") {
			part.Agents = append(part.Agents, strings.TrimPrefix(p, agentsetup.ClaudeAgentsDir+"/"))
		}
	}
	sort.Strings(part.Agents)
	return nil
}

// collectSettings projects the listed keys of ~/.claude/settings.json and
// checks every command they run.
func (c *collector) collectSettings(keys []string, part *agentsetup.ClaudePart) error {
	p := filepath.Join(c.home, ".claude", "settings.json")
	doc, err := readJSON(p)
	if err != nil {
		return ops.Wrap(ops.CategoryPrecondition, err, "claude.settings_keys needs ~/.claude/settings.json")
	}
	part.Settings = map[string]json.RawMessage{}
	for _, k := range keys {
		v, ok := doc[k]
		if !ok {
			c.preview.Warnings = append(c.preview.Warnings, "settings key "+k+" is not set in ~/.claude/settings.json")
			continue
		}
		if k == "hooks" || k == "statusLine" {
			if v, err = c.rewriteCommands(v, "settings key "+k); err != nil {
				return err
			}
		}
		compact := &bytes.Buffer{}
		if err := json.Compact(compact, v); err != nil {
			return ops.Wrap(ops.CategoryInvalidInput, err, "settings key "+k)
		}
		part.Settings[k] = json.RawMessage(compact.Bytes())
	}
	return nil
}

// rewriteCommands walks a JSON value and rewrites and checks every
// "command" string (see sandboxCommand).
func (c *collector) rewriteCommands(v json.RawMessage, where string) (json.RawMessage, error) {
	var node any
	if err := json.Unmarshal(v, &node); err != nil {
		return nil, ops.Wrap(ops.CategoryInvalidInput, err, where)
	}
	var walk func(any) error
	walk = func(n any) error {
		switch t := n.(type) {
		case map[string]any:
			for k, x := range t {
				if s, ok := x.(string); ok && k == "command" {
					out, err := c.sandboxCommand(s, where)
					if err != nil {
						return err
					}
					t[k] = out
					continue
				}
				if err := walk(x); err != nil {
					return err
				}
			}
		case []any:
			for _, x := range t {
				if err := walk(x); err != nil {
					return err
				}
			}
		}
		return nil
	}
	if err := walk(node); err != nil {
		return nil, err
	}
	out, err := json.Marshal(node)
	if err != nil {
		return nil, ops.Wrap(ops.CategoryInternal, err, where)
	}
	return out, nil
}

// homeRefRE finds home references in a command line: ~/x, $HOME/x,
// ${HOME}/x and the sandbox home written out.
var homeRefRE = regexp.MustCompile(`(?:^|[\s'"=:])(?:~|\$HOME|\$\{HOME\}|` + regexp.QuoteMeta(agentsetup.SandboxHome) + `)/([^\s'";|&)]+)`)

// sandboxCommand turns a host command line into the one the sandbox runs:
// the operator's home directory becomes the sandbox home, because a hook
// often names its script by an absolute path, quoted where ~ does not
// expand. Every home path the command then uses must come along with the
// setup through an include.
func (c *collector) sandboxCommand(cmd, where string) (string, error) {
	out := strings.ReplaceAll(cmd, c.home+"/", agentsetup.SandboxHome+"/")
	for _, m := range homeRefRE.FindAllStringSubmatch(out, -1) {
		rel := strings.TrimSuffix(m[1], "/")
		if !c.homeCovered(rel) {
			return "", ops.Newf(ops.CategoryInvalidInput, "%s runs ~/%s, which no include of the setup brings along", where, rel).
				WithRemediation("add ~/" + rel + " or a directory above it to include")
		}
	}
	return out, nil
}

// varRE finds ${VAR} and ${VAR:-default} references.
var varRE = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)(?::-[^}]*)?\}`)

// secretNameRE marks env and header names whose values are credentials.
var secretNameRE = regexp.MustCompile(`(?i)(auth|token|secret|key|pass|cookie|credential|bearer|session)`)

// runtimeVars may be referenced without being declared as secrets.
var runtimeVars = map[string]bool{"HOME": true, "USER": true, "PATH": true, "CLAUDE_CONFIG_DIR": true, "CLAUDE_PROJECT_DIR": true}

// collectMCP validates the MCP configuration, adds an entry for each MCP
// server behind the gateway, and stores the result normalized.
func (c *collector) collectMCP(m *agentsetup.Manifest) error {
	servers := map[string]map[string]any{}
	if m.MCP != "" {
		var err error
		if servers, err = c.readMCPFile(m.MCP, m.Secrets); err != nil {
			return err
		}
	}
	for name, o := range m.OAuthMCP {
		if _, dup := servers[name]; dup {
			return ops.Newf(ops.CategoryInvalidInput, "oauth_mcp.%s: %s already has an MCP server of that name", name, m.MCP)
		}
		servers[name] = agentsetup.GatewayEntry(name)
		if u, err := url.Parse(o.URL); err == nil && u.Port() != "" && u.Port() != "443" {
			c.preview.Warnings = append(c.preview.Warnings, fmt.Sprintf("oauth_mcp.%s uses port %s: the gateway reaches it only when the egress allowlist lists %s with that port", name, u.Port(), u.Hostname()))
		}
		if c.rev.OAuthMCP == nil {
			c.rev.OAuthMCP = map[string]agentsetup.OAuthServer{}
		}
		c.rev.OAuthMCP[name] = agentsetup.OAuthServer{URL: o.URL, Tools: append([]string(nil), o.Tools...)}
	}
	names := make([]string, 0, len(servers))
	for name := range servers {
		names = append(names, name)
	}
	sort.Strings(names)
	norm, err := json.MarshalIndent(map[string]any{"mcpServers": servers}, "", "  ")
	if err != nil {
		return ops.Wrap(ops.CategoryInternal, err, "MCP configuration is not serializable")
	}
	c.addBytes(agentsetup.SetupMCP, append(norm, '\n'))
	c.rev.MCP = true
	c.rev.MCPServers = names
	return nil
}

// readMCPFile reads and checks the operator's MCP file.
func (c *collector) readMCPFile(src string, secrets []string) (map[string]map[string]any, error) {
	rel, _ := agentsetup.HomeRel(src)
	logical := filepath.Join(c.home, rel)
	real, info, err := c.resolve(logical)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, ops.Newf(ops.CategoryInvalidInput, "mcp %s is not a file", src)
	}
	data, err := os.ReadFile(real)
	if err != nil {
		return nil, ops.Wrap(ops.CategoryPrecondition, err, "cannot read "+src)
	}
	var doc struct {
		Servers map[string]map[string]any `json:"mcpServers"`
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	if err := dec.Decode(&doc); err != nil {
		return nil, ops.Wrap(ops.CategoryInvalidInput, err, "mcp "+src+" must be a JSON object with mcpServers")
	}
	if len(doc.Servers) == 0 {
		return nil, ops.Newf(ops.CategoryInvalidInput, "mcp %s declares no mcpServers", src)
	}
	declared := map[string]bool{}
	for _, s := range secrets {
		declared[s] = true
	}
	for name, srv := range doc.Servers {
		where := "MCP server " + name
		if !regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`).MatchString(name) {
			return nil, ops.Newf(ops.CategoryInvalidInput, "%s: the name must be letters, digits, '-' or '_'", where)
		}
		if err := c.checkMCPServer(where, srv, declared); err != nil {
			return nil, err
		}
	}
	return doc.Servers, nil
}

func (c *collector) checkMCPServer(where string, srv map[string]any, declared map[string]bool) error {
	checkVars := func(field, s string) error {
		for _, m := range varRE.FindAllStringSubmatch(s, -1) {
			if !declared[m[1]] && !runtimeVars[m[1]] {
				return ops.Newf(ops.CategoryInvalidInput, "%s: %s uses ${%s}, which the setup does not declare under secrets", where, field, m[1]).
					WithRemediation("add " + m[1] + " to secrets and store its value with smith setup secret set")
			}
		}
		return nil
	}
	if cmd, ok := srv["command"].(string); ok {
		out, err := c.sandboxCommand(cmd, where+" command")
		if err != nil {
			return err
		}
		if err := checkVars("command", out); err != nil {
			return err
		}
		srv["command"] = out
	}
	if args, ok := srv["args"].([]any); ok {
		for i, a := range args {
			if s, ok := a.(string); ok {
				out, err := c.sandboxCommand(s, where+" args")
				if err != nil {
					return err
				}
				if err := checkVars("args", out); err != nil {
					return err
				}
				if err := literalSecret(where, "args", out); err != nil {
					return err
				}
				args[i] = out
			}
		}
	}
	if u, ok := srv["url"].(string); ok {
		if err := checkVars("url", u); err != nil {
			return err
		}
		if parsed, err := url.Parse(u); err == nil && parsed.User != nil {
			return ops.Newf(ops.CategoryPolicy, "%s: url carries a user name or password; credentials never enter a setup", where).
				WithRemediation("take the credential out of the URL and pass it as a header or ${VAR} variable the setup declares under secrets")
		}
	}
	for _, field := range []string{"env", "headers"} {
		m, ok := srv[field].(map[string]any)
		if !ok {
			continue
		}
		for k, v := range m {
			s, ok := v.(string)
			if !ok {
				return ops.Newf(ops.CategoryInvalidInput, "%s: %s.%s must be a string", where, field, k)
			}
			if err := checkVars(field+"."+k, s); err != nil {
				return err
			}
			if secretNameRE.MatchString(k) && !varRE.MatchString(s) {
				return ops.Newf(ops.CategoryPolicy, "%s: %s.%s holds a literal value; credentials never enter a setup", where, field, k).
					WithRemediation("write it as ${VAR}, list VAR under secrets and store the value with smith setup secret set")
			}
			if err := literalSecret(where, field+"."+k, s); err != nil {
				return err
			}
		}
	}
	return nil
}

// literalSecretRE is the shape of a value that is a credential whatever
// its key is called: a connection URL with a password, a token flag.
var literalSecretRE = regexp.MustCompile(`(?i)^--?(token|api[_-]?key|password|passwd|secret|auth|bearer)=|^[a-z][a-z0-9+.-]*://[^/\s:@]+:[^/\s@]+@`)

// literalSecret refuses a value that carries a credential by its shape
// (redact.Secrets recognises it, a URL has a password in it, a flag names a
// token), whatever the key or field it sits in. The key-name rule above
// catches the usual spellings; this one catches DATABASE_URL and --token=.
func literalSecret(where, what, value string) error {
	if varRE.MatchString(value) {
		return nil
	}
	if redact.Secrets(value) != value || literalSecretRE.MatchString(value) {
		return ops.Newf(ops.CategoryPolicy, "%s: %s holds what looks like a credential; credentials never enter a setup", where, what).
			WithRemediation("write it as ${VAR}, list VAR under secrets and store the value with smith setup secret set")
	}
	return nil
}

// collectPlugins copies the installed version of each listed plugin from
// Claude Code's plugin cache.
func (c *collector) collectPlugins(refs []string, part *agentsetup.ClaudePart) error {
	if len(refs) == 0 {
		return nil
	}
	p := filepath.Join(c.home, ".claude", "plugins", "installed_plugins.json")
	data, err := os.ReadFile(p)
	if err != nil {
		return ops.Wrap(ops.CategoryPrecondition, err, "claude.plugins needs ~/.claude/plugins/installed_plugins.json")
	}
	var reg struct {
		Plugins map[string][]struct {
			InstallPath string `json:"installPath"`
			Scope       string `json:"scope"`
			Version     string `json:"version"`
		} `json:"plugins"`
	}
	if err := json.Unmarshal(data, &reg); err != nil {
		return ops.Wrap(ops.CategoryPrecondition, err, "~/.claude/plugins/installed_plugins.json does not parse")
	}
	cacheRoot := filepath.Join(c.home, ".claude", "plugins", "cache") + "/"
	for _, ref := range refs {
		installs := reg.Plugins[ref]
		if len(installs) == 0 {
			return ops.Newf(ops.CategoryNotFound, "plugin %s is not installed on this host", ref).
				WithRemediation("install it with Claude Code first, or drop it from claude.plugins")
		}
		inst := installs[0]
		for _, i := range installs {
			if i.Scope == "user" {
				inst = i
			}
		}
		if !strings.HasPrefix(filepath.Clean(inst.InstallPath)+"/", cacheRoot) {
			return ops.Newf(ops.CategoryPolicy, "plugin %s is installed at %s, outside ~/.claude/plugins/cache", ref, inst.InstallPath)
		}
		name := strings.SplitN(ref, "@", 2)[0]
		if err := c.addTree(filepath.Clean(inst.InstallPath), agentsetup.ClaudePluginsDir+"/"+name, treeAll, nil); err != nil {
			return err
		}
		part.Plugins = append(part.Plugins, name)
	}
	return nil
}

func isFile(p string) bool {
	info, err := os.Stat(p)
	return err == nil && info.Mode().IsRegular()
}
