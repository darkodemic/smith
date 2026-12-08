package main

import (
	"context"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"

	core "github.com/darkodemic/smith/internal/client"

	"github.com/spf13/cobra"

	"github.com/darkodemic/smith/internal/agentsetup"
	"github.com/darkodemic/smith/internal/agentsetup/collect"
	"github.com/darkodemic/smith/internal/cliout"
	"github.com/darkodemic/smith/internal/cliout/ui"
	"github.com/darkodemic/smith/internal/controlapi"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/sandbox"
)

func (a *app) agentSetupListCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "List the setups of the workstation and the manifests of this device",
		Args:  noArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			cl, err := a.connect(ctx)
			if err != nil {
				return err
			}
			defer cl.close()
			var views []agentsetup.View
			if err := core.ListSetupsInto(ctx, cl.Session, &views); err != nil {
				return err
			}
			local := map[string]bool{}
			for _, n := range localSetupNames() {
				local[n] = true
			}
			if a.json {
				type row struct {
					agentsetup.View
					LocalManifest bool `json:"local_manifest"`
				}
				rows := []row{}
				seen := map[string]bool{}
				for _, v := range views {
					rows = append(rows, row{View: v, LocalManifest: local[v.Name]})
					seen[v.Name] = true
				}
				for n := range local {
					if !seen[n] {
						rows = append(rows, row{View: agentsetup.View{Name: n}, LocalManifest: true})
					}
				}
				return cliout.WriteJSON(a.stdout, "agent_setups", rows)
			}
			rows := [][]string{}
			seen := map[string]bool{}
			for _, v := range views {
				def := ""
				if v.Default {
					def = "default"
				}
				here := "-"
				if local[v.Name] {
					here = "yes"
				}
				rows = append(rows, []string{v.Name, v.Mode, shortRev(v.Revision), fmt.Sprint(v.Files), humanBytes(v.Bytes), fmt.Sprint(v.Sandboxes), a.timeCell(v.UpdatedAt, time.Now()), here, def})
				seen[v.Name] = true
			}
			for _, n := range localSetupNames() {
				if !seen[n] {
					rows = append(rows, []string{n, "-", "not published", "-", "-", "-", "-", "yes", ""})
				}
			}
			if len(rows) == 0 {
				a.out().Info("no setups yet")
				a.next(ui.NextItem{Command: "smith setup init NAME", What: "write a manifest from what this device has"})
				return nil
			}
			st := a.out().OutStyle()
			a.out().Table([]string{"SETUP", "MODE", "REVISION", "FILES", "SIZE", "SANDBOXES", "UPDATED", "MANIFEST HERE", "DEFAULT"}, rows, func(_, col int, cell string) string {
				switch {
				case col == 0:
					return st.Cyan(cell)
				case cell == "not published" || cell == "-":
					return st.Dim(cell)
				}
				return cell
			}, ui.TableOptions{DropFirst: []int{7, 3, 4}})
			return nil
		},
	}
}

func (a *app) agentSetupShowCommand() *cobra.Command {
	var files bool
	cmd := &cobra.Command{
		Use:   "show NAME [--files]",
		Short: "Show a setup: its current revision, what it holds and its history",
		Args:  exactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			cl, err := a.connect(ctx)
			if err != nil {
				return err
			}
			defer cl.close()
			var d agentsetup.Detail
			if err := cl.call(ctx, controlapi.MethodSetupShow, controlapi.SetupShowParams{Name: args[0], Files: files}, &d, nil, time.Minute); err != nil {
				return err
			}
			if a.json {
				return cliout.WriteJSON(a.stdout, "agent_setup", d)
			}
			w := a.stdout
			st := a.out().OutStyle()
			kv := func(k, v string) { fmt.Fprintf(w, "%-14s %s\n", k+":", v) }
			kv("setup", st.Cyan(d.Name))
			kv("mode", d.Mode)
			kv("revision", orDashStr(d.Revision))
			kv("content", fmt.Sprintf("%d %s, %s", d.Files, plural(d.Files, "file", "files"), humanBytes(d.Bytes)))
			kv("owner", d.Owner+" from "+d.Origin)
			kv("default", map[bool]string{true: "yes, for new sandboxes", false: "no"}[d.Default])
			kv("sandboxes", orDash(d.Sandboxes))
			if len(d.Home) > 0 {
				home := make([]string, 0, len(d.Home))
				for _, h := range d.Home {
					home = append(home, "~/"+h)
				}
				kv("home", strings.Join(home, ", "))
			}
			if c := d.Claude; c != nil {
				kv("claude md", map[bool]string{true: "yes", false: "no"}[c.Instructions])
				kv("skills", orDash(c.Skills))
				kv("agents", orDash(c.Agents))
				kv("settings", orDash(c.SettingsKeys))
				kv("plugins", orDash(c.Plugins))
			}
			kv("codex md", map[bool]string{true: "yes", false: "no"}[d.CodexInstructions])
			kv("mcp", orDash(d.MCPServers))
			kv("secrets", orDash(d.Secrets))
			kv("requires", orDash(d.Requires))
			fmt.Fprintln(w)
			fmt.Fprintln(w, "History:")
			for _, h := range d.History {
				mark := " "
				if h.ID == d.Revision {
					mark = "*"
				}
				fmt.Fprintf(w, "  %s %s  %s  %d %s, %s\n", mark, shortRev(h.ID), h.CreatedAt.Local().Format("2006-01-02 15:04"), h.Files, plural(h.Files, "file", "files"), humanBytes(h.Bytes))
			}
			if files {
				fmt.Fprintln(w)
				fmt.Fprintln(w, "Files:")
				for _, f := range d.FileList {
					fmt.Fprintf(w, "  %o  %8s  %s\n", f.Mode, humanBytes(f.Size), f.Path)
				}
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&files, "files", false, "list every file of the current revision")
	return cmd
}

func (a *app) agentSetupDiffCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "diff NAME",
		Short: "Show what this device's files would change in the setup's current revision; publishes nothing",
		Args:  exactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			m, err := loadSetupManifest(args[0])
			if err != nil {
				return err
			}
			home, err := os.UserHomeDir()
			if err != nil {
				return ops.Wrap(ops.CategoryPrecondition, err, "cannot determine the home directory")
			}
			res, err := collect.Collect(m, collect.Options{Home: home, Cache: collect.LoadCache(setupCachePath(m.Name))})
			if err != nil {
				return err
			}
			ctx := cmd.Context()
			cl, err := a.connect(ctx)
			if err != nil {
				return err
			}
			defer cl.close()
			var d agentsetup.Detail
			err = cl.call(ctx, controlapi.MethodSetupShow, controlapi.SetupShowParams{Name: m.Name, Files: true}, &d, nil, time.Minute)
			if ops.CategoryOf(err) == ops.CategoryNotFound {
				return ops.Newf(ops.CategoryNotFound, "setup %s is not published on this workstation yet", m.Name).
					WithRemediation("smith setup push " + m.Name + " --dry-run shows everything it would take")
			}
			if err != nil {
				return err
			}
			before := map[string]agentsetup.FileEntry{}
			for _, f := range d.FileList {
				before[f.Path] = f
			}
			var added, changed, removed []string
			for _, f := range res.Revision.Files {
				old, ok := before[f.Path]
				switch {
				case !ok:
					added = append(added, f.Path)
				case old.SHA256 != f.SHA256 || old.Mode != f.Mode:
					changed = append(changed, f.Path)
				}
				delete(before, f.Path)
			}
			for p := range before {
				removed = append(removed, p)
			}
			sort.Strings(removed)
			if a.json {
				return cliout.WriteJSON(a.stdout, "agent_setup_diff", map[string]any{"setup": m.Name, "revision": d.Revision, "candidate": res.RevisionID,
					"added": added, "changed": changed, "removed": removed, "same": res.RevisionID == d.Revision})
			}
			if res.RevisionID == d.Revision {
				a.out().Step(ui.OK, fmt.Sprintf("setup %s matches its current revision %s", m.Name, shortRev(d.Revision)))
				return nil
			}
			st := a.out().OutStyle()
			for _, p := range added {
				fmt.Fprintln(a.stdout, st.Green("+ "+p))
			}
			for _, p := range changed {
				fmt.Fprintln(a.stdout, st.Yellow("~ "+p))
			}
			for _, p := range removed {
				fmt.Fprintln(a.stdout, st.Red("- "+p))
			}
			if len(added)+len(changed)+len(removed) == 0 {
				a.out().Info("the files are the same; the settings, MCP or other projections changed")
			}
			a.next(ui.NextItem{Command: "smith setup push " + m.Name, What: "publish these changes"})
			return nil
		},
	}
}

// setupLine renders a sandbox's setup for inspect: name, the revision it
// mounts and how it was chosen.
func setupLine(s *sandbox.SetupInfo) string {
	line := s.Setup
	switch {
	case s.Pinned != "":
		line += " pinned at " + shortRev(s.Pinned)
	case s.Applied != "":
		line += " at " + shortRev(s.Applied)
		if s.Current != "" && s.Current != s.Applied {
			line += ", " + shortRev(s.Current) + " from the next start"
		}
	default:
		line += ", from the next start"
	}
	return line + " (" + s.Source + ")"
}

// chooseSetup offers the published setups and "none"; it returns the name,
// or "" for none (ADR-0030 D3). command is the command line prefix of the
// equivalent invocation.
func (a *app) chooseSetup(ctx context.Context, question, command string) (string, error) {
	if !a.interactive() {
		return "", a.needInput("the setup", "its name, or --none")
	}
	var views []agentsetup.View
	if err := a.callOnce(ctx, controlapi.MethodSetupList, nil, &views); err != nil {
		return "", err
	}
	opts := setupOptions(views, true)
	i, err := a.choose(question, opts, min(1, len(opts)-1))
	if err != nil {
		return "", err
	}
	argv := strings.Fields(command)
	if i == 0 {
		a.sameAs(append(argv, "--none")...)
		return "", nil
	}
	a.sameAs(append(argv, opts[i].Label)...)
	return opts[i].Label, nil
}
