package agentsetup

import (
	"bytes"
	"fmt"
	"net/url"
	"path"
	"regexp"
	"strings"
	"unicode/utf8"

	"gopkg.in/yaml.v3"

	"github.com/darkodemic/smith/internal/mcpoauth"
	"github.com/darkodemic/smith/internal/network/egress"
	"github.com/darkodemic/smith/internal/ops"
)

var (
	nameRE       = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)
	secretVarRE  = regexp.MustCompile(`^[A-Z_][A-Z0-9_]{0,63}$`)
	toolRE       = regexp.MustCompile(`^[a-z0-9][a-z0-9._+-]{0,63}$`)
	settingKeyRE = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]{0,63}$`)
	pluginRefRE  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}@[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
)

// ValidName reports whether s is an acceptable setup name.
func ValidName(s string) bool { return nameRE.MatchString(s) }

// ValidSecretVar reports whether s is an acceptable secret variable name.
func ValidSecretVar(s string) bool { return secretVarRE.MatchString(s) }

// DeniedSettingsKeys never leave the host: they carry a route, a credential
// helper or a plugin installation that the setup handles another way.
var DeniedSettingsKeys = []string{
	"env", "apiKeyHelper", "awsAuthRefresh", "awsCredentialExport", "otelHeadersHelper",
	"forceLoginMethod", "forceLoginOrgUUID", "enabledPlugins", "extraKnownMarketplaces",
}

// deniedHome are home-relative paths a setup may not map into a sandbox:
// Smith's own state, keys, and files Smith writes itself.
var deniedHome = []string{
	".smith", ".ssh", ".gnupg", ".aws", ".kube", ".docker", ".netrc", ".git-credentials",
	".config/git", ".config/herdr", ".config/gcloud", ".config/gh", ".local/bin",
	".claude.json", ".bashrc", ".zshrc", ".zshenv", ".profile", ".bash_profile",
}

// allowedUnderAgentHomes lists what may be mapped from inside ~/.claude and
// ~/.codex: those directories mostly hold state, history and credentials.
var allowedUnderAgentHomes = map[string][]string{
	".claude": {"CLAUDE.md", "hooks", "rules", "commands", "output-styles", "skills", "agents"},
	".codex":  {"AGENTS.md", "skills", "prompts", "rules"},
}

// ParseManifest parses and validates a client-side setup manifest.
func ParseManifest(data []byte) (*Manifest, error) {
	var m Manifest
	if err := strictDecode(data, "setup manifest", &m); err != nil {
		return nil, err
	}
	if err := m.Validate(); err != nil {
		return nil, err
	}
	return &m, nil
}

// Validate checks a manifest's semantics without touching the file system.
func (m *Manifest) Validate() error {
	fail := func(format string, args ...any) error {
		return ops.Newf(ops.CategoryInvalidInput, "setup manifest: "+format, args...)
	}
	if m.SchemaVersion != SchemaVersion || m.Kind != KindSetup {
		return fail("schema_version must be %d and kind %s", SchemaVersion, KindSetup)
	}
	if !ValidName(m.Name) {
		return fail("name %q must be lowercase letters, digits and dashes, starting with a letter (at most 32)", m.Name)
	}
	if m.Mode != ModeSync && m.Mode != ModeSnapshot {
		return fail("mode must be %s or %s, got %q", ModeSync, ModeSnapshot, m.Mode)
	}
	seen := map[string]bool{}
	var homes []string
	for _, p := range m.Include {
		rel, err := HomeRel(p)
		if err != nil {
			return fail("include %q: %v", p, err)
		}
		if err := ValidateHomeEntry(rel); err != nil {
			return fail("include %q: %v", p, err)
		}
		if seen[rel] {
			return fail("include lists %s twice", p)
		}
		seen[rel] = true
		homes = append(homes, rel)
	}
	if err := checkOverlap(homes); err != nil {
		return fail("include: %v", err)
	}
	if c := m.Claude; c != nil {
		if c.Instructions != "" {
			if _, err := HomeRel(c.Instructions); err != nil {
				return fail("claude.instructions %q: %v", c.Instructions, err)
			}
		}
		for _, list := range [][]string{c.Skills, c.Agents} {
			for _, p := range list {
				if _, err := HomeRel(p); err != nil {
					return fail("claude: %q: %v", p, err)
				}
			}
		}
		keys := map[string]bool{}
		for _, k := range c.SettingsKeys {
			if !settingKeyRE.MatchString(k) {
				return fail("claude.settings_keys: %q is not a settings key", k)
			}
			if contains(DeniedSettingsKeys, k) {
				return fail("claude.settings_keys: %s never leaves the host (route, credential helper or plugin installation)", k)
			}
			if keys[k] {
				return fail("claude.settings_keys lists %s twice", k)
			}
			keys[k] = true
		}
		if c.PermissionMode != "" && !contains(PermissionModes, c.PermissionMode) {
			return fail("claude.permission_mode %q must be one of %s", c.PermissionMode, strings.Join(PermissionModes, ", "))
		}
		plugins := map[string]bool{}
		for _, p := range c.Plugins {
			if !pluginRefRE.MatchString(p) {
				return fail("claude.plugins: %q must be name@marketplace", p)
			}
			name := strings.SplitN(p, "@", 2)[0]
			if plugins[name] {
				return fail("claude.plugins: two plugins are named %s", name)
			}
			plugins[name] = true
		}
	}
	if m.MCP != "" {
		if _, err := HomeRel(m.MCP); err != nil {
			return fail("mcp %q: %v", m.MCP, err)
		}
	}
	for name, o := range m.OAuthMCP {
		if !mcpServerRE.MatchString(name) {
			return fail("oauth_mcp: %q must be letters, digits, '-' or '_'", name)
		}
		if err := checkOAuthServer(o.URL, o.Tools); err != nil {
			return fail("oauth_mcp.%s: %v", name, err)
		}
	}
	if c := m.Codex; c != nil && c.Instructions != "" {
		if _, err := HomeRel(c.Instructions); err != nil {
			return fail("codex.instructions %q: %v", c.Instructions, err)
		}
	}
	vars := map[string]bool{}
	for _, v := range m.Secrets {
		if !ValidSecretVar(v) {
			return fail("secrets: %q must be an upper-case variable name", v)
		}
		if err := checkSecretVar(v); err != nil {
			return fail("secrets: %v", err)
		}
		if vars[v] {
			return fail("secrets lists %s twice", v)
		}
		vars[v] = true
	}
	for _, t := range m.Requires {
		if !toolRE.MatchString(t) {
			return fail("requires: %q is not a tool name", t)
		}
	}
	for _, p := range m.AllowSecretLike {
		if _, err := HomeRel(p); err != nil {
			return fail("allow_secret_like %q: %v", p, err)
		}
	}
	return nil
}

// HomeRel turns a manifest path (~/x/y) into the clean home-relative path
// x/y. The home directory itself is refused.
func HomeRel(p string) (string, error) {
	if !strings.HasPrefix(p, "~/") {
		return "", fmt.Errorf("must start with ~/ (a path in your home directory)")
	}
	rel := strings.TrimSuffix(strings.TrimPrefix(p, "~/"), "/")
	if rel == "" || rel == "." {
		return "", fmt.Errorf("names the whole home directory")
	}
	if err := cleanRel(rel); err != nil {
		return "", err
	}
	return rel, nil
}

// ValidateHomeEntry checks a home-relative include entry against the paths a
// sandbox must keep for itself and the allowlist inside agent homes.
func ValidateHomeEntry(rel string) error {
	if err := cleanRel(rel); err != nil {
		return err
	}
	for _, d := range deniedHome {
		if rel == d || strings.HasPrefix(rel, d+"/") || strings.HasPrefix(d, rel+"/") {
			return fmt.Errorf("~/%s is reserved in a sandbox (Smith state, keys or a file Smith writes)", d)
		}
	}
	for dir, allowed := range allowedUnderAgentHomes {
		if rel == dir {
			return fmt.Errorf("~/%s holds history, state and credentials; include only %s inside it", dir, listUnder(dir, allowed))
		}
		if strings.HasPrefix(rel, dir+"/") {
			first := strings.SplitN(strings.TrimPrefix(rel, dir+"/"), "/", 2)[0]
			if !contains(allowed, first) {
				return fmt.Errorf("~/%s/%s is not shareable; inside ~/%s only %s can be included", dir, first, dir, listUnder(dir, allowed))
			}
		}
	}
	return nil
}

func listUnder(dir string, names []string) string {
	out := make([]string, 0, len(names))
	for _, n := range names {
		out = append(out, "~/"+dir+"/"+n)
	}
	return strings.Join(out, ", ")
}

// cleanRel accepts a clean relative path without traversal or control
// characters.
func cleanRel(rel string) error {
	if strings.ContainsAny(rel, "\x00\n\r\\") || !utf8.ValidString(rel) {
		return fmt.Errorf("contains control characters or a backslash")
	}
	if strings.HasPrefix(rel, "/") || path.Clean(rel) != rel {
		return fmt.Errorf("must be a clean relative path")
	}
	for _, c := range strings.Split(rel, "/") {
		if c == ".." || c == "." || c == "" {
			return fmt.Errorf("must not contain '..' or empty components")
		}
	}
	return nil
}

// checkOverlap refuses an entry that lies inside another one.
func checkOverlap(entries []string) error {
	for i, a := range entries {
		for j, b := range entries {
			if i != j && strings.HasPrefix(b, a+"/") {
				return fmt.Errorf("~/%s lies inside ~/%s; list one of them", b, a)
			}
		}
	}
	return nil
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// strictDecode parses YAML with known fields only, no anchors, aliases or
// custom tags, and a document size bound.
func strictDecode(data []byte, what string, out any) error {
	if len(data) > MaxManifestBytes {
		return ops.Newf(ops.CategoryInvalidInput, "%s exceeds %d bytes", what, MaxManifestBytes)
	}
	if bytes.ContainsRune(data, 0) || !utf8.Valid(data) {
		return ops.Newf(ops.CategoryInvalidInput, "%s is not valid UTF-8 text", what)
	}
	var root yaml.Node
	if err := yaml.Unmarshal(data, &root); err != nil {
		return ops.Wrap(ops.CategoryInvalidInput, err, what+" does not parse")
	}
	if err := checkNode(&root, what); err != nil {
		return err
	}
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(out); err != nil {
		return ops.Wrap(ops.CategoryInvalidInput, err, what+" has unknown or malformed fields")
	}
	return nil
}

func checkNode(n *yaml.Node, what string) error {
	if n == nil {
		return nil
	}
	if n.Kind == yaml.AliasNode || n.Anchor != "" {
		return ops.New(ops.CategoryInvalidInput, what+" must not use YAML anchors or aliases")
	}
	switch n.Tag {
	case "", "!!str", "!!int", "!!bool", "!!map", "!!seq", "!!null", "!!float":
	default:
		return ops.Newf(ops.CategoryInvalidInput, "%s must not use YAML tag %s", what, n.Tag)
	}
	for _, c := range n.Content {
		if err := checkNode(c, what); err != nil {
			return err
		}
	}
	return nil
}

// toolNameRE is the MCP tool name alphabet.
var toolNameRE = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,128}$`)

// checkOAuthServer validates an MCP server behind the gateway: an https URL
// (plain http only on loopback, for tests) that is not the gateway itself,
// and a tool allowlist of MCP tool names.
func checkOAuthServer(raw string, tools []string) error {
	if err := mcpoauth.CheckEndpoint("url", raw); err != nil {
		return err
	}
	u, _ := url.Parse(raw)
	if strings.EqualFold(u.Hostname(), egress.GatewayHost) {
		return fmt.Errorf("url %q names the gateway itself", raw)
	}
	seen := map[string]bool{}
	for _, t := range tools {
		if !toolNameRE.MatchString(t) {
			return fmt.Errorf("tool %q is not an MCP tool name", t)
		}
		if seen[t] {
			return fmt.Errorf("tools lists %s twice", t)
		}
		seen[t] = true
	}
	return nil
}

// PermissionModes are the values Claude Code documents for
// permissions.defaultMode.
var PermissionModes = []string{"default", "acceptEdits", "plan", "auto", "dontAsk", "bypassPermissions"}

// deniedSecretPrefixes keep a setup secret from overriding the variables
// that route or authenticate the agent itself, or the sandbox's own ones.
var deniedSecretPrefixes = []string{"ANTHROPIC_", "CLAUDE_", "OPENAI_", "CODEX_", "SMITH_", "AWS_", "GH_", "GITHUB_", "GIT_"}

// deniedSecretNames are variables of the process environment a secret must
// not replace.
var deniedSecretNames = []string{"HOME", "USER", "PATH", "SHELL", "TERM", "HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY", "http_proxy", "https_proxy", "no_proxy"}

// checkSecretVar refuses a secret name that would shadow the agent's route,
// credential or process environment.
func checkSecretVar(v string) error {
	for _, p := range deniedSecretPrefixes {
		if strings.HasPrefix(v, p) {
			return fmt.Errorf("%s starts with %s, which belongs to the agent's own route and credentials", v, p)
		}
	}
	if contains(deniedSecretNames, v) {
		return fmt.Errorf("%s is part of the sandbox's process environment", v)
	}
	return nil
}
