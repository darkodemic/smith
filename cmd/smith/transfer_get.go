package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/darkodemic/smith/internal/config"
	"github.com/darkodemic/smith/internal/controlapi"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/transfer"
)

// ---- get --------------------------------------------------------------------

// getItem is one PATH argument resolved against the preflight listing.
type getItem struct {
	remote transfer.RemotePath
	staged string
	final  string
	isDir  bool
}

func (a *app) runGet(ctx context.Context, name string, paths []string, out, maxBytesFlag string, f transferFlags) error {
	if err := checkVia(f.via); err != nil {
		return err
	}
	maxBytes, err := config.ParseByteSize(maxBytesFlag)
	if err != nil || maxBytes <= 0 {
		return ops.New(ops.CategoryInvalidInput, "--max-bytes must be a positive size such as 500MiB or 2GiB")
	}
	if out == "" {
		return ops.New(ops.CategoryInvalidInput, "--out is required: the local directory the files are written into").
			WithRemediation("pass --out DIR; it is created with mode 0700 when missing and nothing outside it is touched")
	}
	items, err := resolveGetPaths(paths)
	if err != nil {
		return err
	}
	outDir, err := transfer.EnsureOutDir(out)
	if err != nil {
		return err
	}
	for i := range items {
		items[i].final = filepath.Join(outDir, items[i].remote.Base())
		if _, err := os.Lstat(items[i].final); err == nil && !f.force {
			return ops.New(ops.CategoryConflict, "local path "+items[i].final+" already exists").
				WithRemediation("pass --force to replace a file or merge into a directory, or choose another --out directory")
		}
	}
	res, alias, err := a.transferTarget(ctx, name, f.export)
	if err != nil {
		return err
	}
	sftpPath, err := lookSFTP()
	if err != nil {
		return err
	}
	argv := transfer.Argv(sftpPath, res.ConfigFile, alias)

	// Preflight: every path is looked up in its parent's listing, which is
	// the one view that shows a symbolic link as a link; the parents of its
	// ancestors too, so that a link higher on the path is seen as well.
	var parents []string
	for _, it := range items {
		parents = append(parents, it.remote.Parent())
		parents = append(parents, transfer.AncestorParents(it.remote.Path)...)
	}
	listings, err := a.preflight(ctx, name, argv, parents)
	if err != nil {
		return err
	}
	for _, it := range items {
		if linked := transfer.LinkedAncestor(listings, it.remote.Path); linked != "" {
			return ops.New(ops.CategoryPrecondition, linked+" is a symbolic link in the sandbox and was refused; links are never followed out of a sandbox").
				WithRemediation("name a path that has no link on it")
		}
	}
	var known int64
	for i := range items {
		it := &items[i]
		parent, ok := listings[it.remote.Parent()]
		if !ok || !parent.Exists() {
			return ops.New(ops.CategoryNotFound, it.remote.Path+" does not exist in the sandbox")
		}
		entry, ok := parent.Lookup(it.remote.Base())
		if !ok {
			return ops.New(ops.CategoryNotFound, it.remote.Path+" does not exist in the sandbox")
		}
		switch entry.Kind {
		case transfer.KindSymlink:
			return ops.New(ops.CategoryPrecondition, it.remote.Path+" is a symbolic link in the sandbox and was refused; links are never followed out of a sandbox").
				WithRemediation("name the real file instead")
		case transfer.KindOther:
			return ops.New(ops.CategoryPrecondition, it.remote.Path+" is a special file in the sandbox and was refused")
		case transfer.KindDir:
			if !f.recursive {
				return ops.New(ops.CategoryInvalidInput, it.remote.Path+" is a directory").WithRemediation("pass --recursive to download a directory with its contents")
			}
			it.isDir = true
		default:
			known += entry.Size
		}
	}
	if known > int64(maxBytes) {
		return ops.Newf(ops.CategoryPrecondition, "the requested files hold %d bytes, more than the --max-bytes limit of %d", known, int64(maxBytes)).
			WithRemediation("raise --max-bytes if the size is expected; nothing was downloaded")
	}

	staging, err := transfer.StagingDir(outDir)
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(staging) }()
	var script transfer.Script
	for i := range items {
		items[i].staged = filepath.Join(staging, items[i].remote.Base())
		if err := script.Get(items[i].remote.Path, items[i].staged, items[i].isDir); err != nil {
			return err
		}
	}
	task := a.out().Begin(fmt.Sprintf("downloading from %s", name))
	done := 0
	onLine := func(line string) {
		if strings.HasPrefix(line, "sftp> get ") {
			task.Progress(int64(done), int64(len(items)), fmt.Sprintf("%d/%d paths", done, len(items)))
			done++
		}
	}
	_, stderr, err := a.sftp(ctx, argv, script.String(), sftpLimits{MaxBytes: int64(maxBytes), WatchDir: staging, OnLine: onLine})
	if err != nil {
		task.Fail("")
	} else {
		task.Discard()
	}
	if err != nil {
		if errors.Is(err, errSizeCap) {
			return ops.Newf(ops.CategoryPrecondition, "download stopped: it exceeded the --max-bytes limit of %d", int64(maxBytes)).
				WithRemediation("raise --max-bytes if the size is expected; the partial download was removed")
		}
		return ops.Coerce(err).WithRemediation("nothing was kept in " + outDir + ": " + tail(string(stderr), 3))
	}

	// What came out is untrusted input: check it before it leaves staging.
	report := transferReport{Sandbox: name, Direction: controlapi.TransferDirectionGet, Transport: viaSSH}
	var total int64
	type staged struct {
		item  getItem
		files []transfer.LocalFile
	}
	var checked []staged
	for _, it := range items {
		san, err := transfer.Sanitize(it.staged, int64(maxBytes))
		if err != nil {
			return err
		}
		report.Removed = append(report.Removed, san.Removed...)
		total += san.Total
		if total > int64(maxBytes) {
			return ops.Newf(ops.CategoryPrecondition, "downloaded %d bytes, more than the --max-bytes limit of %d", total, int64(maxBytes)).
				WithRemediation("raise --max-bytes if the size is expected; nothing was kept")
		}
		if len(san.Files) == 0 && !it.isDir {
			return ops.New(ops.CategoryPrecondition, it.remote.Path+" was not a regular file after download and was removed")
		}
		checked = append(checked, staged{item: it, files: san.Files})
		report.Warnings = append(report.Warnings, vcsWarnings(it.remote.Path, san.Files)...)
	}
	// Every final destination is checked before the first move: with
	// several PATHs a refusal on the second must not leave the first one
	// placed and unrecorded.
	for _, c := range checked {
		if err := transfer.PlanMove(c.item.staged, c.item.final, f.force); err != nil {
			return err
		}
	}
	for _, c := range checked {
		if _, err := transfer.Move(c.item.staged, c.item.final, f.force); err != nil {
			return err
		}
		for _, lf := range c.files {
			remote := c.item.remote.Path
			local := c.item.final
			if lf.Rel != "" {
				remote = path.Join(remote, lf.Rel)
				local = filepath.Join(local, filepath.FromSlash(lf.Rel))
			}
			report.Items = append(report.Items, transferItem{LocalPath: local, RemotePath: remote, Bytes: lf.Size, SHA256: lf.SHA256})
		}
	}
	if !a.json {
		for _, w := range report.Warnings {
			a.out().Note(w)
		}
	}
	return a.finishTransfer(ctx, &report)
}

// resolveGetPaths validates every PATH before any connection and refuses
// two paths that would land under the same local name.
func resolveGetPaths(paths []string) ([]getItem, error) {
	var items []getItem
	seen := map[string]string{}
	for _, p := range paths {
		r, err := transfer.ResolveRemote(p)
		if err != nil {
			return nil, err
		}
		if r.IsRoot() {
			return nil, ops.New(ops.CategoryInvalidInput, r.Path+" is a root directory; name what you want out of it").
				WithRemediation("for example `smith get NAME build --out DIR --recursive`")
		}
		if r.Path == agentStateRoot || strings.HasPrefix(r.Path, agentStateRoot+"/") {
			// The agent's own state: its credentials, transcripts and
			// settings. They stay in the sandbox; the operator reads them
			// there if need be.
			return nil, ops.New(ops.CategoryPolicy, r.Path+" is the agent's state directory, which holds its credentials; get does not copy it out").
				WithRemediation("read it in place with `smith ssh`, or get a specific file below it that is not a credential by naming the project workspace instead")
		}
		if prev, dup := seen[r.Base()]; dup {
			return nil, ops.Newf(ops.CategoryInvalidInput, "%s and %s would land under the same local name %s", prev, p, r.Base())
		}
		seen[r.Base()] = p
		items = append(items, getItem{remote: r})
	}
	return items, nil
}
