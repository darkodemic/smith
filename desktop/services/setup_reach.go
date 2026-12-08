package services

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/darkodemic/smith/internal/client"
	"github.com/darkodemic/smith/internal/ops"
)

// What an agent setup gives the agent that gets it, for the questions of
// the calls that give one: binding it to a sandbox, making it the default
// of new sandboxes, and making it a project's default. A setup brings
// instructions, skills and MCP servers, and an MCP server with an OAuth
// grant acts with the person's account at the service it names. Giving a
// setup therefore widens what an agent can do, and is asked about natively
// like a grant of an auth profile (operator's decision, 30 November 2026).

// setupReach is what a setup gives an agent, as the daemon describes it.
type setupReach struct {
	name     string
	revision string
	// home are the entries it brings into the home directory of a sandbox,
	// where every agent reads what it knows to look for.
	home []string
	// servers are the MCP servers of the current revision.
	servers []string
	// grants are the OAuth grants the setup holds, as "server (address)":
	// they belong to the setup, not to a revision, so a sandbox pinned to
	// any revision acts with them.
	grants []string
	// settings are the keys of the agent settings it brings (hooks,
	// permissions and the like).
	settings     []string
	instructions bool
	skills       int
	agents       int
	plugins      int
	variables    int
}

// readSetupReach reads what the setup name gives an agent. A setup whose
// current revision or grants cannot be read is refused: a question that
// cannot say what it gives is not asked.
func readSetupReach(ctx context.Context, s *client.Session, name string) (setupReach, error) {
	d, err := client.ShowSetup(ctx, s, name, false)
	if err != nil {
		return setupReach{}, err
	}
	if d.Revision == "" {
		return setupReach{}, ops.Newf(ops.CategoryPrecondition, "setup %s has no published revision", name)
	}
	grants, err := client.ListSetupGrants(ctx, s, name)
	if err != nil {
		return setupReach{}, err
	}
	r := setupReach{name: d.Name, revision: d.Revision, home: list(d.Home), servers: list(d.MCPServers), instructions: d.CodexInstructions, variables: len(d.Secrets)}
	if c := d.Claude; c != nil {
		r.instructions = r.instructions || c.Instructions
		r.skills, r.agents, r.plugins = len(c.Skills), len(c.Agents), len(c.Plugins)
		r.settings = list(c.SettingsKeys)
	}
	for _, g := range grants {
		r.grants = append(r.grants, g.Server+" ("+g.URL+")")
	}
	slices.Sort(r.home)
	slices.Sort(r.settings)
	slices.Sort(r.servers)
	slices.Sort(r.grants)
	return r, nil
}

// same reports whether nothing the question said changed: the revision,
// its MCP servers and the setup's OAuth grants.
func (r setupReach) same(o setupReach) bool {
	return r.name == o.name && r.revision == o.revision && slices.Equal(r.home, o.home) && slices.Equal(r.servers, o.servers) && slices.Equal(r.grants, o.grants)
}

// words says what the setup gives a sandbox that follows its current
// revision, as one or more sentences that name the setup.
func (r setupReach) words() string {
	var parts []string
	if len(r.home) > 0 {
		parts = append(parts, "the home directory entries "+strings.Join(r.home, ", "))
	}
	if r.instructions {
		parts = append(parts, "instructions")
	}
	count := func(n int, one, many string) {
		if n > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", n, countOf(n, one, many)))
		}
	}
	count(r.skills, "skill", "skills")
	count(r.agents, "subagent", "subagents")
	count(r.plugins, "plugin", "plugins")
	if len(r.settings) > 0 {
		parts = append(parts, "the agent settings "+strings.Join(r.settings, ", "))
	}
	if len(r.servers) > 0 {
		parts = append(parts, "the MCP servers "+strings.Join(r.servers, ", "))
	}
	what := "nothing the workstation lists"
	if len(parts) > 0 {
		what = strings.Join(parts, ", ")
	}
	out := "The current revision " + shortRevision(r.revision) + " of " + r.name + " brings " + what + "."
	if len(r.grants) > 0 {
		out += " The agent acts with your account through the OAuth grants of " + r.name + ": " + strings.Join(r.grants, ", ") + "."
	}
	if r.variables > 0 {
		out += fmt.Sprintf(" Its MCP configuration gets the stored values of %d %s.", r.variables, countOf(r.variables, "variable", "variables"))
	}
	return out
}

// laterPublish is what a later publish of a setup does to the sandboxes
// that follow it (sandbox.refreshSetup).
func laterPublish(name string) string {
	return " A later publish of " + name + " reaches every sandbox that follows it, a running one at once."
}

// splitSetupRef splits NAME@REV into its name and revision.
func splitSetupRef(ref string) (name, revision string) {
	name, revision, _ = strings.Cut(strings.TrimSpace(ref), "@")
	return name, revision
}
