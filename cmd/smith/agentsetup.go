package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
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
)

func (a *app) agentSetupCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "setup",
		Short: "Agent setups: your instructions, skills, agents, hooks and MCP servers in every sandbox",
		Long: `An agent setup (ADR-0025) is a named bundle of your agent configuration, described by a
manifest in ~/.config/smith/setups/NAME.yaml. smith setup push reads what the
manifest selects, as you, and publishes it to the workstation as an immutable
revision; sandboxes see the setup read-only. A setup in mode sync is pushed again
by smith up, create, start, resume and attach whenever the host files changed; a
snapshot setup changes only with an explicit push. Credentials never enter a
setup: secrets are referenced as ${VAR} and kept in Smith's secret store.`,
	}
	cmd.AddCommand(a.agentSetupInitCommand(), a.agentSetupPushCommand(), a.agentSetupListCommand(), a.agentSetupShowCommand(),
		a.agentSetupDiffCommand(), a.agentSetupDefaultCommand(), a.agentSetupBindCommand(), a.agentSetupSecretCommand(), a.agentSetupOAuthCommand(), a.agentSetupRemoveCommand())
	return cmd
}

// publishOptions control one publish.
type publishOptions struct {
	dryRun bool
	// skipUnchanged trusts the device's cache: a setup whose content matches
	// the revision this device last published is not sent to the daemon.
	skipUnchanged bool
	// confirmNew is asked before a setup that the workstation does not know
	// yet is published; nil publishes without asking.
	confirmNew func(*collect.Result) (bool, error)
}

// publishOutcome is what one publish did.
type publishOutcome struct {
	Setup         string   `json:"setup"`
	State         string   `json:"state"`
	RevisionID    string   `json:"revision"`
	Previous      string   `json:"previous,omitempty"`
	Files         int      `json:"files"`
	Bytes         int64    `json:"bytes"`
	Uploaded      int      `json:"uploaded_files"`
	UploadedBytes int64    `json:"uploaded_bytes"`
	Created       bool     `json:"created"`
	Refreshed     []string `json:"refreshed,omitempty"`
	NeedsRestart  []string `json:"needs_restart,omitempty"`
	// Unread names the revisions, of any setup, that the workstation could
	// not read; unused content stays there while they exist.
	Unread  []agentsetup.UnreadRevision `json:"unread_revisions,omitempty"`
	Preview *collect.Preview            `json:"preview,omitempty"`
}

// Publish states.
const (
	publishPublished = "published"
	publishUnchanged = "unchanged"
	publishDryRun    = "dry-run"
	publishDeclined  = "declined"
)

// publishSetup collects a manifest and publishes it when it changed.
func (a *app) publishSetup(ctx context.Context, cl *client, m *agentsetup.Manifest, opt publishOptions) (*publishOutcome, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, ops.Wrap(ops.CategoryPrecondition, err, "cannot determine the home directory")
	}
	cachePath := setupCachePath(m.Name)
	cache := collect.LoadCache(cachePath)
	res, err := collect.Collect(m, collect.Options{Home: home, Cache: cache})
	if err != nil {
		return nil, err
	}
	out := &publishOutcome{Setup: m.Name, RevisionID: res.RevisionID, Files: len(res.Revision.Files), Bytes: res.Revision.TotalBytes(), Preview: &res.Preview}
	if opt.skipUnchanged && cache.Revision == res.RevisionID {
		out.State = publishUnchanged
		return out, nil
	}
	origin, err := clientOrigin()
	if err != nil {
		return nil, err
	}
	revJSON, err := json.Marshal(res.Revision)
	if err != nil {
		return nil, ops.Wrap(ops.CategoryInternal, err, "revision is not serializable")
	}
	params := controlapi.SetupPublishParams{Origin: origin, Mode: m.Mode, Revision: revJSON}
	var begin agentsetup.BeginResult
	if err := cl.call(ctx, controlapi.MethodSetupPublishBegin, params, &begin, nil, time.Minute); err != nil {
		return nil, err
	}
	out.Created = begin.New
	if begin.Current {
		res.Cache.Revision = res.RevisionID
		_ = res.Cache.Save(cachePath)
		out.State = publishUnchanged
		return out, nil
	}
	if opt.dryRun {
		out.State = publishDryRun
		return out, nil
	}
	if begin.New && opt.confirmNew != nil {
		ok, err := opt.confirmNew(res)
		if err != nil {
			return nil, err
		}
		if !ok {
			out.State = publishDeclined
			return out, nil
		}
	}
	if out.Uploaded, out.UploadedBytes, err = uploadSetupBlobs(ctx, cl, res, begin.Missing); err != nil {
		return nil, err
	}
	var commit agentsetup.CommitResult
	if err := cl.call(ctx, controlapi.MethodSetupPublishCommit, params, &commit, nil, time.Minute); err != nil {
		return nil, err
	}
	res.Cache.Revision = commit.RevisionID
	if err := res.Cache.Save(cachePath); err != nil {
		a.out().Note("the setup cache could not be saved (" + err.Error() + "); the next check reads every file again")
	}
	out.State, out.Previous = publishPublished, commit.Previous
	out.Refreshed, out.NeedsRestart, out.Unread = commit.Refreshed, commit.NeedsRestart, commit.Unread
	return out, nil
}

// uploadSetupBlobs sends the missing content in requests of at most
// agentsetup.BlobBatchBytes, splitting large files into pieces.
func uploadSetupBlobs(ctx context.Context, cl *client, res *collect.Result, missing []string) (int, int64, error) {
	var batch []controlapi.SetupBlobPiece
	size := 0
	flush := func() error {
		if len(batch) == 0 {
			return nil
		}
		var progress []agentsetup.BlobProgress
		if err := cl.call(ctx, controlapi.MethodSetupBlobPut, controlapi.SetupBlobParams{Pieces: batch}, &progress, nil, 2*time.Minute); err != nil {
			return err
		}
		batch, size = nil, 0
		return nil
	}
	var bytes int64
	for _, sum := range missing {
		blob, ok := res.Blobs[sum]
		if !ok {
			return 0, 0, ops.Newf(ops.CategoryInternal, "the daemon asked for %s, which this setup does not have", sum)
		}
		data, err := collect.ReadBlob(blob, sum)
		if err != nil {
			return 0, 0, err
		}
		bytes += int64(len(data))
		off := 0
		for {
			if size >= agentsetup.BlobBatchBytes {
				if err := flush(); err != nil {
					return 0, 0, err
				}
			}
			n := min(agentsetup.BlobBatchBytes-size, len(data)-off)
			batch = append(batch, controlapi.SetupBlobPiece{SHA256: sum, Size: int64(len(data)), Offset: int64(off), Data: data[off : off+n]})
			size += n
			off += n
			if off >= len(data) {
				break
			}
		}
	}
	if err := flush(); err != nil {
		return 0, 0, err
	}
	return len(missing), bytes, nil
}

// renderSetupPreview shows what a setup takes from this device.
func (a *app) renderSetupPreview(name, mode string, p *collect.Preview) {
	u := a.out()
	u.Step(ui.Pointer, fmt.Sprintf("setup %s (%s): %d %s, %s", name, mode, p.Files, plural(p.Files, "file", "files"), humanBytes(p.Bytes)))
	if len(p.Home) > 0 {
		home := make([]string, 0, len(p.Home))
		for _, h := range p.Home {
			home = append(home, "~/"+h)
		}
		u.Detail("home:      " + strings.Join(home, ", ") + " (same place under the sandbox home)")
	}
	var claude []string
	if p.Instructions {
		claude = append(claude, "instructions")
	}
	if len(p.Skills) > 0 {
		claude = append(claude, fmt.Sprintf("%d %s", len(p.Skills), plural(len(p.Skills), "skill", "skills")))
	}
	if len(p.Agents) > 0 {
		claude = append(claude, fmt.Sprintf("%d %s", len(p.Agents), plural(len(p.Agents), "agent", "agents")))
	}
	if len(claude) > 0 {
		u.Detail("claude:    " + strings.Join(claude, ", "))
	}
	if len(p.SettingsKeys) > 0 {
		u.Detail("settings:  " + strings.Join(p.SettingsKeys, ", "))
	}
	if p.CodexInstructions {
		u.Detail("codex:     instructions (AGENTS.md)")
	}
	if len(p.MCPServers) > 0 {
		u.Detail("mcp:       " + strings.Join(p.MCPServers, ", "))
	}
	if len(p.OAuthMCP) > 0 {
		u.Detail("oauth mcp: " + strings.Join(p.OAuthMCP, ", ") + " (through smithd's gateway; grant with smith setup oauth login)")
	}
	if len(p.Plugins) > 0 {
		u.Detail("plugins:   " + strings.Join(p.Plugins, ", "))
	}
	if len(p.Secrets) > 0 {
		u.Detail("secrets:   " + strings.Join(p.Secrets, ", ") + " (values stay in Smith's secret store)")
	}
	if len(p.Requires) > 0 {
		u.Detail("requires:  " + strings.Join(p.Requires, ", "))
	}
	if len(p.Links) > 0 {
		shown := p.Links
		if !u.Verbose() && len(shown) > 8 {
			shown = shown[:8]
		}
		u.Detail(fmt.Sprintf("links:     %d followed", len(p.Links)))
		for _, l := range shown {
			u.Detail("  " + l.From + " -> " + l.To)
		}
		if len(shown) < len(p.Links) {
			u.Detail(fmt.Sprintf("  and %d more (-v lists them all)", len(p.Links)-len(shown)))
		}
	}
	for _, w := range p.Warnings {
		u.Note(w)
	}
}

func (a *app) agentSetupPushCommand() *cobra.Command {
	var dryRun, yes bool
	cmd := &cobra.Command{
		Use:   "push [NAME] [--dry-run] [--yes]",
		Short: "Read a setup from this device and publish it to the workstation when it changed",
		Long:  "push collects what the manifest selects and publishes a new revision when the content differs from the workstation's; only content the workstation does not have yet is sent. The first push of a setup shows what leaves this device and asks before publishing (--yes skips the question). Without NAME every manifest of this device is pushed. Sandboxes of a sync setup see a new revision without a restart for skills, agents and settings keys; instructions, MCP servers and plugins apply at the next agent start.",
		Args:  optionalArg,
		RunE: func(cmd *cobra.Command, args []string) error {
			names := args
			if len(names) == 0 {
				if names = localSetupNames(); len(names) == 0 {
					return ops.New(ops.CategoryNotFound, "this device has no setup manifest").WithRemediation("write one with `smith setup init NAME`")
				}
			}
			ctx := cmd.Context()
			cl, err := a.connect(ctx)
			if err != nil {
				return err
			}
			defer cl.close()
			var outcomes []*publishOutcome
			for _, name := range names {
				m, err := loadSetupManifest(name)
				if err != nil {
					return err
				}
				opt := publishOptions{dryRun: dryRun}
				if !yes {
					opt.confirmNew = func(res *collect.Result) (bool, error) {
						a.renderSetupPreview(m.Name, m.Mode, &res.Preview)
						if !a.interactive() {
							return false, ops.Newf(ops.CategoryInvalidInput, "setup %s is new on this workstation; its first push needs a confirmation", m.Name).
								WithRemediation("run it at a terminal, or pass --yes after `smith setup push " + m.Name + " --dry-run`")
						}
						// The answer may take a while; the publish after it
						// dials again (client.release).
						cl.release()
						return a.prompter(a.stdin).Confirm(fmt.Sprintf("Publish setup %s to this workstation?", m.Name), false)
					}
				}
				out, err := a.publishSetup(ctx, cl, m, opt)
				if err != nil {
					return err
				}
				outcomes = append(outcomes, out)
				if a.json {
					continue
				}
				switch out.State {
				case publishDryRun:
					a.renderSetupPreview(m.Name, m.Mode, out.Preview)
					a.out().Info("dry run: nothing was published")
				case publishUnchanged:
					a.out().Step(ui.OK, fmt.Sprintf("setup %s is up to date (revision %s)", m.Name, shortRev(out.RevisionID)))
				case publishDeclined:
					a.out().Info("setup " + m.Name + " was not published")
				case publishPublished:
					for _, w := range out.Preview.Warnings {
						if !out.Created {
							a.out().Note(w)
						}
					}
					a.out().Step(ui.OK, fmt.Sprintf("setup %s published: revision %s, %d %s (%s), %d new %s sent (%s)", m.Name, shortRev(out.RevisionID),
						out.Files, plural(out.Files, "file", "files"), humanBytes(out.Bytes), out.Uploaded, plural(out.Uploaded, "file", "files"), humanBytes(out.UploadedBytes)))
					a.renderPublishEffects(out)
				}
			}
			if a.json {
				return cliout.WriteJSON(a.stdout, "agent_setup_push", outcomes)
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "show what the setup takes from this device without publishing")
	cmd.Flags().BoolVar(&yes, "yes", false, "publish a setup that is new on the workstation without asking")
	return cmd
}

func shortRev(id string) string {
	if len(id) > 12 {
		return id[:12]
	}
	return id
}

// checkSyncSetups publishes every sync setup of this device that the
// workstation knows and whose files changed. It runs before up, create,
// start, resume and attach, never fails the command and stays silent when
// nothing changed.
func (a *app) checkSyncSetups(ctx context.Context, cl *client) {
	if a.setupsChecked {
		return
	}
	a.setupsChecked = true
	names := localSetupNames()
	if len(names) == 0 {
		return
	}
	var views []agentsetup.View
	if err := core.ListSetupsInto(ctx, cl.Session, &views); err != nil {
		return
	}
	known := map[string]bool{}
	for _, v := range views {
		known[v.Name] = true
	}
	for _, name := range names {
		if !known[name] {
			continue
		}
		m, err := loadSetupManifest(name)
		if err != nil {
			a.out().Note("setup " + name + " was not checked: " + ops.Coerce(err).Message)
			continue
		}
		if m.Mode != agentsetup.ModeSync {
			continue
		}
		out, err := a.publishSetup(ctx, cl, m, publishOptions{skipUnchanged: true})
		if err != nil {
			a.out().Note("setup " + name + " was not published: " + ops.Coerce(err).Message)
			continue
		}
		if out.State == publishPublished {
			a.out().Step(ui.OK, fmt.Sprintf("setup %s published: revision %s, %d new %s sent", name, shortRev(out.RevisionID), out.Uploaded, plural(out.Uploaded, "file", "files")))
			a.renderPublishEffects(out)
		}
	}
}

// renderPublishEffects says which running sandboxes got a new revision at
// once and what their agents read only at the next start.
func (a *app) renderPublishEffects(out *publishOutcome) {
	u := a.out()
	if len(out.Refreshed) > 0 {
		u.Detail("running now with it: " + strings.Join(out.Refreshed, ", "))
	}
	if len(out.NeedsRestart) > 0 && len(out.Refreshed) > 0 {
		u.Note(strings.Join(out.NeedsRestart, ", ") + " changed; a running agent reads them when it starts again (smith agent stop NAME, then smith agent resume NAME)")
	}
	a.renderUnreadRevisions(out.Unread)
}

// renderUnreadRevisions names the revisions the workstation could not read.
// Content no setup uses is kept while they exist, because what they use is
// unknown; a revision goes when it is pruned or its setup is removed.
func (a *app) renderUnreadRevisions(unread []agentsetup.UnreadRevision) {
	if len(unread) == 0 {
		return
	}
	u := a.out()
	for _, r := range unread {
		u.Note(fmt.Sprintf("revision %s of setup %s could not be read; content no setup uses stays on the workstation until it is gone", shortRev(r.Revision), r.Setup))
	}
	setups := map[string]bool{}
	for _, r := range unread {
		if setups[r.Setup] {
			continue
		}
		setups[r.Setup] = true
		u.Detail(fmt.Sprintf("a revision of %s goes when %d newer ones are pushed, or with `smith setup remove %s`", r.Setup, agentsetup.KeepRevisions, r.Setup))
	}
}
