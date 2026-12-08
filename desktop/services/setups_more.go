package services

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/darkodemic/smith/internal/client"
	"github.com/darkodemic/smith/internal/ops"
)

// What the Agent setup screen shows and removes beyond the list: what a
// setup holds, its revisions, the sandboxes that use it, and the OAuth
// grants of its MCP servers.

// SetupRevisionRow is one published revision of a setup.
type SetupRevisionRow struct {
	ID        string    `json:"id"`
	Files     int       `json:"files"`
	Bytes     int64     `json:"bytes"`
	CreatedAt time.Time `json:"createdAt"`
}

// SetupFileRow is one file of a setup's current revision.
type SetupFileRow struct {
	Path string `json:"path"`
	Size int64  `json:"size"`
}

// SetupGrantRow is the OAuth grant of one MCP server of a setup: where it
// is used and whether it still works. Nothing in it is a credential.
type SetupGrantRow struct {
	Server    string    `json:"server"`
	URL       string    `json:"url"`
	Issuer    string    `json:"issuer"`
	Scope     string    `json:"scope"`
	Status    string    `json:"status"`
	ExpiresAt time.Time `json:"expiresAt"`
	LastError string    `json:"lastError" redact:"secrets"`
}

// SetupDetailView is a setup with what its current revision holds.
type SetupDetailView struct {
	Setup SetupView `json:"setup"`
	// Home lists what the setup brings into the home directory of a
	// sandbox; the lists below say what is in it for each agent.
	Home               []string `json:"home"`
	McpServers         []string `json:"mcpServers"`
	ClaudeInstructions bool     `json:"claudeInstructions"`
	ClaudeSkills       []string `json:"claudeSkills"`
	ClaudeAgents       []string `json:"claudeAgents"`
	ClaudeSettings     []string `json:"claudeSettings"`
	ClaudePlugins      []string `json:"claudePlugins"`
	CodexInstructions  bool     `json:"codexInstructions"`
	// Variables are the names its MCP configuration refers to; their
	// values are set on the Agent setup screen and never shown.
	Variables []string           `json:"variables"`
	Requires  []string           `json:"requires"`
	Sandboxes []string           `json:"sandboxes"`
	History   []SetupRevisionRow `json:"history"`
	Files     []SetupFileRow     `json:"files"`
	Grants    []SetupGrantRow    `json:"grants"`
}

func list(in []string) []string { return append([]string{}, in...) }

// Show returns one setup with the files of its current revision and the
// OAuth grants of its MCP servers.
func (st *Setups) Show(name string) (SetupDetailView, error) {
	return with(st.core, func(ctx context.Context, s *client.Session) (SetupDetailView, error) {
		d, err := client.ShowSetup(ctx, s, name, true)
		if err != nil {
			return SetupDetailView{}, err
		}
		grants, err := client.ListSetupGrants(ctx, s, name)
		if err != nil {
			return SetupDetailView{}, err
		}
		v := d.AgentSetup
		out := SetupDetailView{
			Setup: SetupView{Name: v.Name, Mode: v.Mode, Owner: v.Owner, Origin: v.Origin, Revision: v.Revision, Files: v.Files, Bytes: v.Bytes,
				Revisions: v.Revisions, Sandboxes: len(d.SandboxNames), Default: v.Default, UpdatedAt: v.UpdatedAt},
			Home: list(d.Home), McpServers: list(d.MCPServers), CodexInstructions: d.CodexInstructions, Variables: list(d.Secrets),
			Requires: list(d.Requires), Sandboxes: list(d.SandboxNames), ClaudeSkills: []string{}, ClaudeAgents: []string{}, ClaudeSettings: []string{},
			ClaudePlugins: []string{}, History: make([]SetupRevisionRow, 0, len(d.History)), Files: make([]SetupFileRow, 0, len(d.FileList)),
			Grants: make([]SetupGrantRow, 0, len(grants)),
		}
		if c := d.Claude; c != nil {
			out.ClaudeInstructions, out.ClaudeSkills, out.ClaudeAgents, out.ClaudeSettings, out.ClaudePlugins = c.Instructions, list(c.Skills), list(c.Agents), list(c.SettingsKeys), list(c.Plugins)
		}
		for _, r := range d.History {
			if r != nil {
				out.History = append(out.History, SetupRevisionRow{ID: r.ID, Files: r.Files, Bytes: r.Bytes, CreatedAt: r.CreatedAt})
			}
		}
		for _, f := range d.FileList {
			out.Files = append(out.Files, SetupFileRow{Path: f.Path, Size: f.Size})
		}
		for _, g := range grants {
			out.Grants = append(out.Grants, SetupGrantRow{Server: g.Server, URL: g.URL, Issuer: g.Issuer, Scope: g.Scope, Status: g.Status, ExpiresAt: g.ExpiresAt, LastError: g.LastError})
		}
		sort.Slice(out.Grants, func(i, j int) bool { return out.Grants[i].Server < out.Grants[j].Server })
		return out, nil
	})
}

// SetupRemoved says how the removal of a setup ended.
type SetupRemoved struct {
	// Removed is false when the person declined.
	Removed bool `json:"removed"`
	// Notes are what the removal left to read: the sandboxes that lost the
	// setup, a revision whose variables could not be cleared.
	Notes []string `json:"notes" redact:"secrets"`
}

// setupUse is what the removal of a setup takes with it, as far as the
// daemon says.
type setupUse struct {
	revisions int
	// users are the sandboxes that use the setup, without a pinned
	// revision; count is how many there are, also when the names could not
	// be read.
	users     []string
	count     int
	isDefault bool
	// grants are the MCP servers the setup holds an OAuth grant for.
	grants []string
	// unread says why the setup's details could not be read, if so.
	unread string
}

// readSetupUse reads what a removal of the setup would take. A setup whose
// current revision cannot be read is still removable, so its row of the
// list stands in for the details then.
func readSetupUse(ctx context.Context, s *client.Session, name string) (setupUse, error) {
	var u setupUse
	d, err := client.ShowSetup(ctx, s, name, false)
	if err == nil {
		u.revisions, u.isDefault = d.Revisions, d.Default
		for _, n := range d.SandboxNames {
			n, _, _ = strings.Cut(n, "@")
			u.users = append(u.users, n)
		}
		u.count = len(u.users)
	} else {
		if ops.Coerce(err).Category == ops.CategoryNotFound {
			return u, err
		}
		rows, lerr := client.ListSetups(ctx, s)
		if lerr != nil {
			return u, err
		}
		found := false
		for _, r := range rows {
			if r.Name == name {
				u.revisions, u.count, u.isDefault, found = r.Revisions, r.Sandboxes, r.Default, true
			}
		}
		if !found {
			return u, err
		}
		u.unread = ops.Coerce(err).Message
	}
	grants, err := client.ListSetupGrants(ctx, s, name)
	if err != nil {
		return u, err
	}
	for _, g := range grants {
		u.grants = append(u.grants, g.Server)
	}
	sort.Strings(u.users)
	sort.Strings(u.grants)
	return u, nil
}

// grewSince reports what the setup takes with it now that the person was
// not asked about: a sandbox, a grant, or being the default.
func (u setupUse) grewSince(asked setupUse) bool {
	has := func(list []string, name string) bool {
		for _, n := range list {
			if n == name {
				return true
			}
		}
		return false
	}
	for _, n := range u.users {
		if !has(asked.users, n) {
			return true
		}
	}
	for _, g := range u.grants {
		if !has(asked.grants, g) {
			return true
		}
	}
	return u.count > asked.count || (u.isDefault && !asked.isDefault)
}

// Remove removes a setup and its revisions from the workstation, after a
// confirmation in a native dialog; the manifest on the device it was
// published from stays. Removed is false when the person declined.
//
// The question says everything the removal takes with it: the sandboxes
// that use the setup, the OAuth grants of its MCP servers, and that new
// sandboxes got it by default. While a sandbox uses the setup the removal
// is refused without force and nothing is asked; with force the sandboxes
// the question named are unbound. The daemon is told to unbind only when
// the question named a sandbox, and what the setup takes is read again
// after the answer: when it grew, nothing is removed.
func (st *Setups) Remove(name string, force bool) (SetupRemoved, error) {
	name = strings.TrimSpace(name)
	out := SetupRemoved{Notes: []string{}}
	var asked setupUse
	ok, err := confirmedAfter(st.core, st.confirm, func(ctx context.Context, s *client.Session, where string) (Confirmation, error) {
		u, err := readSetupUse(ctx, s, name)
		if err != nil {
			return Confirmation{}, err
		}
		if u.count > 0 && !force {
			users := sandboxWords(u.count)
			if len(u.users) > 0 {
				users = listed(u.users)
			}
			return Confirmation{}, ops.Newf(ops.CategoryConflict, "setup %s is used by %s", name, users).
				WithRemediation("bind them to another setup first, or remove it anyway; they start without a setup then")
		}
		asked = u
		q := Confirmation{
			Title: "Remove the agent setup " + name + "?",
			Message: "On " + where + ": the setup, its " + fmt.Sprint(u.revisions) + " revisions and the stored values of its variables are removed." +
				" The manifest on the device it was published from stays; publishing it again makes a new setup.",
			Accept: "Remove the setup",
		}
		switch {
		case len(u.users) > 0:
			q.Message += " " + sandboxWords(u.count) + " lose it and start without a setup from their next start: " + listed(u.users) + "."
		case u.count > 0:
			q.Message += " " + sandboxWords(u.count) + " lose it and start without a setup from their next start."
		}
		if len(u.grants) > 0 {
			q.Message += " The OAuth grants of its MCP servers are deleted with their tokens: " + listed(u.grants) + "."
		}
		if u.isDefault {
			q.Message += " It is the default setup: new sandboxes get none until another is made the default."
		}
		if u.unread != "" {
			q.Message += " What it holds could not be read (" + u.unread + ")."
		}
		return q, nil
	}, func(ctx context.Context, s *client.Session) error {
		now, err := readSetupUse(ctx, s, name)
		if err != nil {
			return err
		}
		if now.grewSince(asked) {
			return ops.Newf(ops.CategoryConflict, "setup %s is used by more than the question said; nothing was removed", name).
				WithRemediation("look at the setup again and repeat the removal")
		}
		if st.beforeRemove != nil {
			st.beforeRemove()
		}
		res, err := client.RemoveSetup(ctx, s, name, asked.count > 0)
		if err != nil {
			return err
		}
		if len(res.Unbound) > 0 {
			out.Notes = append(out.Notes, listed(res.Unbound)+" start without a setup from now on")
		}
		if n := len(res.Unread); n > 0 {
			revs := make([]string, n)
			for i, id := range res.Unread {
				revs[i] = shortRevision(id)
			}
			out.Notes = append(out.Notes, "of "+strings.Join(revs, ", ")+" the manifest could not be read; the values of variables only declared there may stay in the secret store")
		}
		return nil
	})
	if err != nil {
		return SetupRemoved{}, err
	}
	out.Removed = ok
	clean(&out)
	return out, nil
}

// shortRevision shortens a revision id the way the list shows it.
func shortRevision(id string) string {
	if len(id) > 12 {
		return id[:12]
	}
	return id
}

// RemoveGrant deletes the OAuth grant of an MCP server of a setup with its
// tokens, after a confirmation in a native dialog: agents lose access to
// the server at once, and getting it back takes a new login
// (`smith setup oauth login`). It returns false when the person declined.
//
// The question is about the grant the daemon holds, with the address its
// tokens are used at; a grant that is not there is refused before anything
// is asked.
func (st *Setups) RemoveGrant(setup, server string) (bool, error) {
	setup, server = strings.TrimSpace(setup), strings.TrimSpace(server)
	var asked string
	return confirmedAfter(st.core, st.confirm, func(ctx context.Context, s *client.Session, where string) (Confirmation, error) {
		grants, err := client.ListSetupGrants(ctx, s, setup)
		if err != nil {
			return Confirmation{}, err
		}
		for _, g := range grants {
			if g.Server != server {
				continue
			}
			asked = g.URL
			return Confirmation{
				Title: "Delete the OAuth grant of " + server + "?",
				Message: "On " + where + ": the grant of the MCP server " + server + " (" + g.URL + ") of the setup " + setup +
					" is deleted with its tokens. Agents lose access to the server at once; a new login brings it back.",
				Accept: "Delete the grant",
			}, nil
		}
		return Confirmation{}, ops.Newf(ops.CategoryNotFound, "setup %s has no OAuth grant for %s", setup, server)
	}, func(ctx context.Context, s *client.Session) error {
		// The grant is read again: one that was made anew under the
		// question, for another address, is not the one that was asked
		// about.
		grants, err := client.ListSetupGrants(ctx, s, setup)
		if err != nil {
			return err
		}
		for _, g := range grants {
			if g.Server == server && g.URL == asked {
				return client.RemoveSetupGrant(ctx, s, setup, server)
			}
		}
		return ops.Newf(ops.CategoryConflict, "the OAuth grant of %s for %s changed while the question was open; nothing was deleted", setup, server).
			WithRemediation("look at the setup again and repeat the deletion")
	})
}
