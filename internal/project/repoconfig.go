// Package project holds trusted host-side projects (ADR-0012): the operator
// registers a project, grants auth profiles to it and approves a snapshot of
// the repo's `.smith.yaml`. The repo may request and narrow; only the host
// grants.
package project

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"regexp"
	"sort"

	"gopkg.in/yaml.v3"

	"github.com/darkodemic/smith/internal/agentsetup"
	"github.com/darkodemic/smith/internal/auth"
	"github.com/darkodemic/smith/internal/ops"
)

// MaxRepoConfigBytes bounds `.smith.yaml`.
const MaxRepoConfigBytes = 64 << 10

// RepoConfigFile is the versioned repo file name.
const RepoConfigFile = ".smith.yaml"

// RepoConfig is schema version 1 of `.smith.yaml`: no secrets, no paths.
type RepoConfig struct {
	SchemaVersion int                  `yaml:"schema_version"`
	Agents        map[string]AgentAuth `yaml:"agents"`
	// AgentConfig is the retired ACP-1.0 request namespace. Agent setups
	// (ADR-0025) replaced it; a file that still has it parses and the
	// namespace is ignored, so an approved .smith.yaml keeps working.
	AgentConfig yaml.Node `yaml:"agent_config"`
	// Setup suggests the agent setup sandboxes of the project get when the
	// operator named none (ADR-0025 D8). It names one of the operator's own
	// published setups and grants nothing.
	Setup string `yaml:"setup"`
}

// AgentAuth is the per-agent request of the repo.
type AgentAuth struct {
	AuthProfile         string   `yaml:"auth_profile"`
	AllowedAuthProfiles []string `yaml:"allowed_auth_profiles"`
	SwitchCandidates    []string `yaml:"switch_candidates"`
	// restricted records whether allowed_auth_profiles was present at all;
	// an explicit empty list allows nothing (C10).
	restricted bool
}

var agentNameRE = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)

// ParseRepoConfig parses strictly: schema version 1, known fields only, no
// duplicate keys, no anchors, aliases or custom tags, bounded size, valid
// aliases. Unknown fields such as `auto_fallback` are errors, never ignored.
func ParseRepoConfig(data []byte) (*RepoConfig, error) {
	if len(data) > MaxRepoConfigBytes {
		return nil, ops.Newf(ops.CategoryInvalidInput, "%s exceeds %d bytes", RepoConfigFile, MaxRepoConfigBytes)
	}
	if bytes.ContainsRune(data, 0) {
		return nil, ops.Newf(ops.CategoryInvalidInput, "%s contains a NUL byte", RepoConfigFile)
	}
	var root yaml.Node
	if err := yaml.Unmarshal(data, &root); err != nil {
		return nil, ops.Wrap(ops.CategoryInvalidInput, err, RepoConfigFile+" does not parse")
	}
	if err := checkNode(&root); err != nil {
		return nil, err
	}
	var cfg RepoConfig
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&cfg); err != nil {
		return nil, ops.Wrap(ops.CategoryInvalidInput, err, RepoConfigFile+" has unknown or malformed fields")
	}
	if cfg.SchemaVersion != 1 {
		return nil, ops.Newf(ops.CategoryUnsupported, "%s schema_version %d is not supported (expected 1)", RepoConfigFile, cfg.SchemaVersion)
	}
	if cfg.Setup != "" && !agentsetup.ValidName(cfg.Setup) {
		return nil, ops.Newf(ops.CategoryInvalidInput, "%s: setup %q is not a setup name", RepoConfigFile, cfg.Setup)
	}
	// Recover which agents listed allowed_auth_profiles at all.
	present := allowedPresent(&root)
	for name, a := range cfg.Agents {
		if !agentNameRE.MatchString(name) {
			return nil, ops.Newf(ops.CategoryInvalidInput, "%s: agent name %q is not valid", RepoConfigFile, name)
		}
		if a.AuthProfile != "" && !auth.ValidAlias(a.AuthProfile) {
			return nil, ops.Newf(ops.CategoryInvalidInput, "%s: agents.%s.auth_profile %q is not a valid alias", RepoConfigFile, name, a.AuthProfile)
		}
		for _, list := range [][]string{a.AllowedAuthProfiles, a.SwitchCandidates} {
			for _, alias := range list {
				if !auth.ValidAlias(alias) {
					return nil, ops.Newf(ops.CategoryInvalidInput, "%s: agents.%s lists an invalid alias %q", RepoConfigFile, name, alias)
				}
			}
		}
		a.restricted = present[name]
		if a.restricted && a.AllowedAuthProfiles == nil {
			// Present and empty (`allowed_auth_profiles:` or `~`) allows
			// nothing, and says so in what is shown: an empty list, not
			// none.
			a.AllowedAuthProfiles = []string{}
		}
		cfg.Agents[name] = a
	}
	return &cfg, nil
}

// checkNode rejects aliases, anchors and non-standard tags anywhere.
func checkNode(n *yaml.Node) error {
	if n == nil {
		return nil
	}
	if n.Kind == yaml.AliasNode || n.Anchor != "" {
		return ops.New(ops.CategoryInvalidInput, RepoConfigFile+" must not use YAML anchors or aliases")
	}
	switch n.Tag {
	case "", "!!str", "!!int", "!!bool", "!!map", "!!seq", "!!null", "!!float":
	default:
		return ops.Newf(ops.CategoryInvalidInput, "%s must not use YAML tag %s", RepoConfigFile, n.Tag)
	}
	for _, c := range n.Content {
		if err := checkNode(c); err != nil {
			return err
		}
	}
	return nil
}

// allowedPresent reports, per agent, whether allowed_auth_profiles appears.
func allowedPresent(root *yaml.Node) map[string]bool {
	out := map[string]bool{}
	if root.Kind != yaml.DocumentNode || len(root.Content) == 0 {
		return out
	}
	doc := root.Content[0]
	for i := 0; i+1 < len(doc.Content); i += 2 {
		if doc.Content[i].Value != "agents" || doc.Content[i+1].Kind != yaml.MappingNode {
			continue
		}
		agents := doc.Content[i+1]
		for j := 0; j+1 < len(agents.Content); j += 2 {
			name := agents.Content[j].Value
			body := agents.Content[j+1]
			for k := 0; k+1 < len(body.Content); k += 2 {
				if body.Content[k].Value == "allowed_auth_profiles" {
					out[name] = true
				}
			}
		}
	}
	return out
}

// Restricted reports whether the repo narrowed the allowed set.
func (a AgentAuth) Restricted() bool { return a.restricted }

// RepoAuthFor converts the request of one agent for the resolver.
func (c *RepoConfig) RepoAuthFor(agent string) *auth.RepoAuth {
	if c == nil {
		return nil
	}
	a, ok := c.Agents[agent]
	if !ok {
		return nil
	}
	allowed := append([]string{}, a.AllowedAuthProfiles...)
	sort.Strings(allowed)
	return &auth.RepoAuth{Default: a.AuthProfile, Allowed: allowed, Restricted: a.restricted, SwitchCandidates: append([]string{}, a.SwitchCandidates...)}
}

// Digest identifies a repo config snapshot.
func Digest(data []byte) string {
	sum := sha256.Sum256(data)
	return "sha256:" + hex.EncodeToString(sum[:])
}

func (c *RepoConfig) String() string {
	return fmt.Sprintf("schema %d, %d agents", c.SchemaVersion, len(c.Agents))
}
