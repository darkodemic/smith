package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/spf13/cobra"

	"github.com/darkodemic/smith/internal/agentsetup"
	"github.com/darkodemic/smith/internal/atomicfile"
	"github.com/darkodemic/smith/internal/cliout"
	"github.com/darkodemic/smith/internal/cliout/ui"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/paths"
)

// setupManifestDir holds the client-side setup manifests (ADR-0025 D1).
func setupManifestDir() (string, error) {
	dir, err := clientConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "setups"), nil
}

// setupCachePath is the hash cache of one setup on this device.
func setupCachePath(name string) string {
	base := os.Getenv("XDG_STATE_HOME")
	if base == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return ""
		}
		base = filepath.Join(home, ".local", "state")
	}
	return filepath.Join(base, paths.DirName, "setups", name+".json")
}

// loadSetupManifest reads ~/.config/smith/setups/NAME.yaml.
func loadSetupManifest(name string) (*agentsetup.Manifest, error) {
	if !agentsetup.ValidName(name) {
		return nil, ops.Newf(ops.CategoryInvalidInput, "setup name %q must be lowercase letters, digits and dashes", name)
	}
	dir, err := setupManifestDir()
	if err != nil {
		return nil, err
	}
	p := filepath.Join(dir, name+".yaml")
	data, err := os.ReadFile(p)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, ops.Newf(ops.CategoryNotFound, "no setup manifest at %s", tildePath(p)).
				WithRemediation("write one with `smith setup init " + name + "`")
		}
		return nil, ops.Wrap(ops.CategoryPrecondition, err, "cannot read "+tildePath(p))
	}
	m, err := agentsetup.ParseManifest(data)
	if err != nil {
		return nil, err
	}
	if m.Name != name {
		return nil, ops.Newf(ops.CategoryInvalidInput, "%s declares the name %s; the file name and the name must match", tildePath(p), m.Name)
	}
	return m, nil
}

// localSetupNames lists the manifests of this device.
func localSetupNames() []string {
	dir, err := setupManifestDir()
	if err != nil {
		return nil
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range entries {
		name, ok := strings.CutSuffix(e.Name(), ".yaml")
		if ok && agentsetup.ValidName(name) && !e.IsDir() {
			out = append(out, name)
		}
	}
	sort.Strings(out)
	return out
}

func (a *app) agentSetupInitCommand() *cobra.Command {
	var mode string
	var force bool
	cmd := &cobra.Command{
		Use:   "init NAME [--mode sync|snapshot] [--force]",
		Short: "Write a setup manifest from what this device has; nothing is published",
		Long:  "init looks for ~/.agents, ~/.claude/CLAUDE.md, ~/.claude/skills, ~/.claude/agents, ~/.claude/hooks, the portable keys of ~/.claude/settings.json, the enabled Claude plugins and ~/.codex/AGENTS.md, and writes ~/.config/smith/setups/NAME.yaml with what it finds. Review and edit the file, then run smith setup push NAME --dry-run.",
		Args:  exactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			name := args[0]
			if !agentsetup.ValidName(name) {
				return ops.Newf(ops.CategoryInvalidInput, "setup name %q must be lowercase letters, digits and dashes, starting with a letter", name)
			}
			if mode != agentsetup.ModeSync && mode != agentsetup.ModeSnapshot {
				return ops.Newf(ops.CategoryInvalidInput, "--mode must be %s or %s", agentsetup.ModeSync, agentsetup.ModeSnapshot)
			}
			dir, err := setupManifestDir()
			if err != nil {
				return err
			}
			p := filepath.Join(dir, name+".yaml")
			if _, err := os.Stat(p); err == nil && !force {
				return ops.Newf(ops.CategoryConflict, "%s already exists", tildePath(p)).WithRemediation("edit it, or pass --force to write it again")
			}
			home, err := os.UserHomeDir()
			if err != nil {
				return ops.Wrap(ops.CategoryPrecondition, err, "cannot determine the home directory")
			}
			doc := detectSetupManifest(home, name, mode)
			if _, err := agentsetup.ParseManifest([]byte(doc)); err != nil {
				return ops.Wrap(ops.CategoryInternal, err, "the detected manifest does not validate")
			}
			if err := os.MkdirAll(dir, 0o700); err != nil {
				return ops.Wrap(ops.CategoryPrecondition, err, "cannot create "+tildePath(dir))
			}
			if err := atomicfile.Write(p, []byte(doc), 0o600); err != nil {
				return err
			}
			if a.json {
				return cliout.WriteJSON(a.stdout, "agent_setup_init", map[string]string{"setup": name, "manifest": p})
			}
			a.out().Step(ui.OK, "wrote "+tildePath(p))
			a.out().Detail("nothing was read beyond names and nothing was published")
			a.next(ui.NextItem{Command: "smith setup push " + name + " --dry-run", What: "see what the setup takes from this device"},
				ui.NextItem{Command: "smith setup push " + name, What: "publish it to the workstation"})
			return nil
		},
	}
	cmd.Flags().StringVar(&mode, "mode", agentsetup.ModeSync, "sync (pushed again when the host changes) or snapshot (only an explicit push)")
	cmd.Flags().BoolVar(&force, "force", false, "write the manifest again although it exists")
	return cmd
}

// portableSettingsKeys are the settings init proposes when the host sets
// them; everything else stays out until the operator adds it.
var portableSettingsKeys = []string{"model", "effortLevel", "outputStyle", "hooks", "permissions", "attribution", "includeCoAuthoredBy", "statusLine", "alwaysThinkingEnabled", "language"}

// detectSetupManifest renders a manifest for what exists on this device.
func detectSetupManifest(home, name, mode string) string {
	exists := func(rel string) bool {
		_, err := os.Stat(filepath.Join(home, rel))
		return err == nil
	}
	var b strings.Builder
	fmt.Fprintf(&b, "# Agent setup %s (ADR-0025). Written by smith setup init; edit freely.\n", name)
	b.WriteString("# Every path starts with ~/ and is read as you when you run smith setup push.\n")
	b.WriteString("schema_version: 1\nkind: AgentSetup\n")
	fmt.Fprintf(&b, "name: %s\n", name)
	b.WriteString("# sync: smith up, create, start, resume and attach push it again when these files change.\n")
	b.WriteString("# snapshot: only an explicit smith setup push changes it.\n")
	fmt.Fprintf(&b, "mode: %s\n", mode)
	b.WriteString("# Files and directories that keep their place under the sandbox home.\n")
	b.WriteString("include:\n")
	includes := 0
	for _, rel := range []string{".agents", ".claude/hooks"} {
		if exists(rel) {
			fmt.Fprintf(&b, "  - ~/%s\n", rel)
			includes++
		}
	}
	if includes == 0 {
		b.WriteString("  []\n")
	}
	b.WriteString("claude:\n")
	if exists(".claude/CLAUDE.md") {
		b.WriteString("  instructions: ~/.claude/CLAUDE.md\n")
	}
	if exists(".claude/skills") {
		b.WriteString("  skills: [~/.claude/skills]\n")
	}
	if exists(".claude/agents") {
		b.WriteString("  agents: [~/.claude/agents]\n")
	}
	var keys, plugins []string
	if doc, err := readSettingsJSON(filepath.Join(home, ".claude", "settings.json")); err == nil {
		for _, k := range portableSettingsKeys {
			if _, ok := doc[k]; ok {
				keys = append(keys, k)
			}
		}
		var enabled map[string]bool
		if raw, ok := doc["enabledPlugins"]; ok && json.Unmarshal(raw, &enabled) == nil {
			for ref, on := range enabled {
				if on {
					plugins = append(plugins, ref)
				}
			}
			sort.Strings(plugins)
		}
	}
	b.WriteString("  # Keys copied from ~/.claude/settings.json; env and credential helpers never leave the host.\n")
	fmt.Fprintf(&b, "  settings_keys: [%s]\n", strings.Join(keys, ", "))
	b.WriteString("  # Installed Claude plugins as name@marketplace, copied from the plugin cache.\n")
	fmt.Fprintf(&b, "  plugins: [%s]\n", strings.Join(plugins, ", "))
	if exists(".codex/AGENTS.md") {
		b.WriteString("codex:\n  instructions: ~/.codex/AGENTS.md\n")
	}
	b.WriteString("# MCP servers for every agent: a JSON file with mcpServers; credentials only as ${VAR} listed under secrets.\n")
	b.WriteString("# mcp: ~/.config/smith/setups/" + name + ".mcp.json\n")
	b.WriteString("secrets: []\nrequires: []\n")
	return b.String()
}

func readSettingsJSON(p string) (map[string]json.RawMessage, error) {
	data, err := os.ReadFile(p)
	if err != nil {
		return nil, err
	}
	var doc map[string]json.RawMessage
	return doc, json.Unmarshal(data, &doc)
}
