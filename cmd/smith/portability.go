package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/spf13/cobra"

	"github.com/darkodemic/smith/internal/cliout"
	"github.com/darkodemic/smith/internal/cliout/ui"
	"github.com/darkodemic/smith/internal/controlapi"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/sandbox"
)

func (a *app) exportCommand() *cobra.Command {
	var out string
	var includeCache, force bool
	cmd := &cobra.Command{
		Use:   "export NAME|N --out FILE",
		Short: "Write a portable archive of a stopped sandbox",
		Long: "The archive holds the workspace and the persistent home with the vendor authentication paths, key and credential files removed, plus a manifest with the conversation identity and the profiles the sandbox used.\n" +
			"Credentials, auth grants and host policy never travel with an export: the new host approves them again. An instruction or transcript may still hold text that was pasted into it, so review before sharing.",
		Args: exactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if out == "" {
				return ops.New(ops.CategoryInvalidInput, "--out FILE is required")
			}
			if _, err := os.Lstat(out); err == nil && !force {
				return ops.New(ops.CategoryPrecondition, out+" exists").
					WithRemediation("choose another --out FILE, or pass --force to replace it")
			}
			ctx := cmd.Context()
			name, err := a.sandboxArg(args[0])
			if err != nil {
				return err
			}
			cl, err := a.connect(ctx)
			if err != nil {
				return err
			}
			defer cl.close()
			var res controlapi.ExportResult
			t := a.out().Begin("exporting " + name)
			var size int64
			err = cl.call(ctx, controlapi.MethodSandboxExport, controlapi.ExportParams{Name: name, IncludeCache: includeCache, Download: true}, &res, a.progressPrinter(), lifecycleTimeout)
			switch {
			case err != nil && olderDaemon(err):
				// A daemon from before the blob transfers: the archive comes
				// in the result, which holds only a nearly empty sandbox.
				res = controlapi.ExportResult{}
				err = cl.call(ctx, controlapi.MethodSandboxExport, controlapi.ExportParams{Name: name, IncludeCache: includeCache}, &res, a.progressPrinter(), lifecycleTimeout)
				if err == nil {
					size = int64(len(res.Archive))
					err = writeArchive(out, force, func(w io.Writer) error {
						_, err := w.Write(res.Archive)
						return err
					})
				}
			case err == nil:
				if res.Download != nil {
					size = res.Download.Size
				}
				err = saveDownload(ctx, cl, res.Download, out, force, t)
			}
			if err := t.End(err, fmt.Sprintf("exported %s to %s (%s)", name, out, ui.Bytes(size))); err != nil {
				return err
			}
			if a.json {
				return cliout.WriteJSON(a.stdout, "export", map[string]any{"file": out, "bytes": size, "manifest": res.Manifest})
			}
			a.out().Note("credentials and grants are not in the archive, but an instruction or transcript may hold pasted text; review it before sharing")
			return nil
		},
	}
	cmd.Flags().StringVar(&out, "out", "", "archive file to write")
	cmd.Flags().BoolVar(&includeCache, "include-cache", false, "also archive the cache volume")
	cmd.Flags().BoolVar(&force, "force", false, "replace an existing --out FILE")
	return cmd
}

func (a *app) importCommand() *cobra.Command {
	var name, adapter, projectName string
	var dryRun bool
	var profile string
	cmd := &cobra.Command{
		Use:   "import FILE [--name NEW]",
		Short: "Create a sandbox from an export archive",
		Long:  "The new sandbox gets new identifiers, new volumes and no SSH grants. The conversation identity travels so the agent can continue it; auth profiles and configuration sources are approved again on this host.",
		Args:  exactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			src, err := os.Open(filepath.Clean(args[0]))
			if err != nil {
				return ops.Wrap(ops.CategoryInvalidInput, err, "cannot read "+args[0])
			}
			defer func() { _ = src.Close() }()
			st, err := src.Stat()
			if err != nil {
				return ops.Wrap(ops.CategoryInvalidInput, err, "cannot read "+args[0])
			}
			if st.Size() == 0 {
				return ops.New(ops.CategoryInvalidInput, args[0]+" is empty")
			}
			ctx := cmd.Context()
			cl, err := a.connect(ctx)
			if err != nil {
				return err
			}
			defer cl.close()
			var plan sandbox.ImportPlan
			running := "importing " + args[0]
			if dryRun {
				running = "checking " + args[0]
			}
			t := a.out().Begin(running)
			params := controlapi.ImportParams{Name: name, Adapter: adapter, Project: projectName, DryRun: dryRun, Profile: profile}
			uploadID, err := uploadBlob(ctx, cl, src, st.Size(), t)
			switch {
			case err != nil && olderDaemon(err):
				// A daemon from before the blob transfers: the archive goes
				// in the call, which holds only a nearly empty sandbox.
				if st.Size() > inlineArchiveBytes {
					return t.End(ops.Coerce(err), "")
				}
				data, rerr := io.ReadAll(io.NewSectionReader(src, 0, st.Size()))
				if rerr != nil {
					return t.End(ops.Wrap(ops.CategoryInvalidInput, rerr, "cannot read "+args[0]), "")
				}
				params.Archive = data
			case err != nil:
				return t.End(err, "")
			default:
				params.UploadID = uploadID
				// A dry run leaves the upload on the daemon for an import
				// that follows, and a call that failed before the daemon
				// took it leaves it too; this command does not follow with
				// another. After an import the upload is gone already.
				defer abortUpload(ctx, cl, uploadID)
			}
			err = cl.call(ctx, controlapi.MethodSandboxImport, params, &plan, a.progressPrinter(), lifecycleTimeout)
			if err != nil {
				return t.End(err, "")
			}
			t.Discard()
			if a.json {
				return cliout.WriteJSON(a.stdout, "import", plan)
			}
			u := a.out()
			pairs := [][2]string{{"sandbox", plan.Name}, {"agent", plan.Manifest.Sandbox.Adapter}, {"conversation", plan.Manifest.Sandbox.NativeSessionID},
				{"exported", plan.Manifest.ExportedAt.Local().Format("2006-01-02 15:04")}, {"volumes", fmt.Sprint(len(plan.Manifest.Volumes))}}
			u.KeyValues(pairs)
			for _, w := range plan.Warnings {
				u.Note(w)
			}
			if plan.Created {
				u.Step(ui.OK, "created sandbox "+plan.Name)
				a.next(ui.NextItem{Command: "smith project auth allow PROJECT ALIAS", What: "grant it an auth profile before starting the agent"},
					ui.NextItem{Command: "smith start " + plan.Name, What: "then start it"})
			} else {
				u.Info("dry run: the archive is valid and nothing was created")
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&name, "name", "", "sandbox name on this host (default: the exported name)")
	cmd.Flags().StringVar(&adapter, "agent", "", "agent adapter to bind (default: the exported one)")
	cmd.Flags().StringVar(&projectName, "project", "", "project of the imported sandbox, which decides its grants (default: the project the archive names)")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "validate the archive without creating anything")
	cmd.Flags().StringVar(&profile, "profile", "", "trust profile of the imported sandbox instead of the exported one (container-interactive, container-headless, vm-isolated or vm); vm moves a container sandbox to the VM backend (ADR-0037), which refuses an archive with a cache volume")
	return cmd
}
