package main

import (
	"context"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"github.com/darkodemic/smith/internal/controlapi"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/transfer"
)

// ---- put --------------------------------------------------------------------

// putSource is one LOCAL argument after inspection.
type putSource struct {
	local string
	base  string
	isDir bool
	tree  *transfer.Tree
	// file fields for a regular file source
	size   int64
	sha256 string
}

// putFile is one upload in the plan.
type putFile struct {
	local, remote string
	size          int64
	sha256        string
}

func (a *app) runPut(ctx context.Context, name string, locals []string, dest, modeFlag string, f transferFlags) error {
	if err := checkVia(f.via); err != nil {
		return err
	}
	mode := transfer.FileMode
	if modeFlag != "" {
		m, err := transfer.ParseMode(modeFlag)
		if err != nil {
			return err
		}
		mode = m
	}
	if dest == "" {
		return ops.New(ops.CategoryInvalidInput, "--dest is required: where in the sandbox the files go").
			WithRemediation("pass --dest PATH, relative to /workspace or absolute under /workspace or /home/dev")
	}
	target, err := transfer.ResolveRemote(dest)
	if err != nil {
		return err
	}
	sources, err := inspectPutSources(locals, f.recursive)
	if err != nil {
		return err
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

	// Preflight: what is at --dest and, if it is a directory, what is in
	// it; and the parents of every ancestor, so that a link anywhere on the
	// path is seen as a link.
	dirs := []string{target.Path}
	if !target.IsRoot() {
		dirs = append(dirs, target.Parent())
	}
	dirs = append(dirs, transfer.AncestorParents(target.Path)...)
	// A tree merged into an existing directory (--force) may land on links
	// inside that directory; every directory the tree would write into is
	// listed as well, under both places the tree may end up, so that a
	// link anywhere in it is seen before anything is written.
	if f.force {
		for _, src := range sources {
			if !src.isDir {
				continue
			}
			for _, prefix := range []string{target.Path, path.Join(target.Path, src.base)} {
				dirs = append(dirs, prefix)
				for _, d := range src.tree.Dirs {
					dirs = append(dirs, path.Join(prefix, d))
				}
			}
		}
	}
	listings, err := a.preflight(ctx, name, argv, dirs)
	if err != nil {
		return err
	}
	if linked := transfer.LinkedAncestor(listings, target.Path); linked != "" {
		return ops.New(ops.CategoryPrecondition, linked+" is a symbolic link in the sandbox; a transfer never writes through links").
			WithRemediation("choose a --dest that has no link on its path, or remove the link inside the sandbox")
	}
	plan, err := planPut(target, sources, listings, f.force)
	if err != nil {
		return err
	}
	script, err := plan.script(mode)
	if err != nil {
		return err
	}
	task := a.out().Begin(fmt.Sprintf("uploading to %s", name))
	var total, sent int64
	for _, pf := range plan.files {
		total += pf.size
	}
	started := 0
	onLine := func(line string) {
		if !strings.HasPrefix(line, "sftp> put ") {
			return
		}
		if started > 0 {
			sent += plan.files[started-1].size
		}
		started++
		task.Progress(sent, total, fmt.Sprintf("%d/%d files", started-1, len(plan.files)))
	}
	if _, stderr, err := a.sftp(ctx, argv, script, sftpLimits{OnLine: onLine}); err != nil {
		return task.End(ops.Coerce(err).WithRemediation("nothing was recorded; the sandbox may hold a partial upload: "+tail(string(stderr), 3)), "")
	}
	task.Discard()

	report := transferReport{Sandbox: name, Direction: controlapi.TransferDirectionPut, Transport: viaSSH}
	for _, src := range sources {
		report.Skipped = append(report.Skipped, src.skipped()...)
	}
	for _, pf := range plan.files {
		report.Items = append(report.Items, transferItem{LocalPath: pf.local, RemotePath: pf.remote, Bytes: pf.size, SHA256: pf.sha256})
	}
	return a.finishTransfer(ctx, &report)
}

func (s putSource) skipped() []string {
	if s.tree == nil {
		return nil
	}
	return s.tree.Skipped
}

// inspectPutSources checks every LOCAL argument before any connection: it
// must exist, be a regular file or (with --recursive) a directory, carry a
// name the batch grammar can hold, and the set must not collide by base
// name. File hashes are computed here too.
func inspectPutSources(locals []string, recursive bool) ([]putSource, error) {
	var out []putSource
	seen := map[string]string{}
	for _, l := range locals {
		abs, err := filepath.Abs(l)
		if err != nil {
			return nil, ops.Wrap(ops.CategoryInvalidInput, err, l+": "+err.Error())
		}
		if err := transfer.CheckPathText(abs); err != nil {
			return nil, err
		}
		info, err := os.Lstat(abs)
		if err != nil {
			return nil, ops.Wrap(ops.CategoryNotFound, err, "local path not found: "+l)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			// Followed for a file and silently skipped for a directory tree
			// before; neither is what the operator sees in `ls`.
			return nil, ops.New(ops.CategoryInvalidInput, l+" is a symbolic link; put does not follow links").
				WithRemediation("name the link's target instead: " + resolvedHint(abs))
		}
		src := putSource{local: abs, base: filepath.Base(abs)}
		if src.base == "/" || src.base == "." {
			return nil, ops.New(ops.CategoryInvalidInput, "cannot put the filesystem root")
		}
		switch {
		case info.IsDir():
			if !recursive {
				return nil, ops.New(ops.CategoryInvalidInput, l+" is a directory").WithRemediation("pass --recursive to upload a directory with its contents")
			}
			tree, err := transfer.WalkSource(abs)
			if err != nil {
				return nil, err
			}
			for i := range tree.Files {
				sum, n, err := transfer.SHA256File(tree.Files[i].Path)
				if err != nil {
					return nil, err
				}
				tree.Files[i].SHA256, tree.Files[i].Size = sum, n
			}
			src.isDir, src.tree = true, tree
		case info.Mode().IsRegular():
			sum, n, err := transfer.SHA256File(abs)
			if err != nil {
				return nil, err
			}
			src.size, src.sha256 = n, sum
		default:
			return nil, ops.New(ops.CategoryInvalidInput, l+" is neither a regular file nor a directory").
				WithRemediation("only regular files and directories are transferred; links are never followed")
		}
		if prev, dup := seen[src.base]; dup {
			return nil, ops.Newf(ops.CategoryInvalidInput, "%s and %s would land under the same name %s", prev, l, src.base)
		}
		seen[src.base] = l
		out = append(out, src)
	}
	return out, nil
}

// putPlan is the resolved set of remote operations of one put.
type putPlan struct {
	// mkdirs are created (existing ones are fine) before anything is
	// uploaded, parents first.
	mkdirs []string
	// treeDirs are the directories that belong to an uploaded tree; they
	// get DirMode. Ancestors of --dest that already existed are left as
	// they are.
	treeDirs []string
	files    []putFile
}

// planPut resolves where every source lands, so that the recorded remote
// paths are the ones the files really get. With one source, --dest names
// the target itself: a directory source becomes that directory (and merges
// into an existing one only with --force, so that a repeated put of the
// same tree is deterministic), while a file source lands inside --dest when
// that already is a directory, as sftp would do. With several sources or a
// trailing slash, --dest is the directory they go into. Symbolic links at
// any target are refused and an existing file needs --force.
func planPut(target transfer.RemotePath, sources []putSource, listings map[string]transfer.Listing, force bool) (*putPlan, error) {
	var destEntry transfer.Entry
	destExists := target.IsRoot()
	if !target.IsRoot() {
		if parent, ok := listings[target.Parent()]; ok {
			destEntry, destExists = parent.Lookup(target.Base())
		}
	}
	if target.IsRoot() {
		destEntry = transfer.Entry{Kind: transfer.KindDir}
	}
	asDir := target.DirIntent || len(sources) > 1
	if destExists && destEntry.Kind == transfer.KindSymlink {
		return nil, ops.New(ops.CategoryPrecondition, target.Path+" is a symbolic link in the sandbox; a transfer never writes through links").
			WithRemediation("choose another --dest or remove the link inside the sandbox")
	}
	if asDir && destExists && destEntry.Kind != transfer.KindDir {
		return nil, ops.New(ops.CategoryPrecondition, target.Path+" exists in the sandbox and is not a directory").
			WithRemediation("--dest names a directory here (trailing slash or several sources); pick another path or remove the file inside the sandbox")
	}
	plan := &putPlan{}
	var mkdirs []string
	for _, src := range sources {
		remote := target.Path
		entry, exists := destEntry, destExists
		into := asDir || (!src.isDir && destExists && destEntry.Kind == transfer.KindDir)
		if into {
			remote = path.Join(target.Path, src.base)
			entry, exists = transfer.Entry{}, false
			if inside, ok := listings[target.Path]; ok && inside.Exists() {
				entry, exists = inside.Lookup(src.base)
			}
		}
		if exists && entry.Kind == transfer.KindSymlink {
			return nil, ops.New(ops.CategoryPrecondition, remote+" is a symbolic link in the sandbox; a transfer never writes through links").
				WithRemediation("choose another --dest or remove the link inside the sandbox")
		}
		if exists && entry.Kind == transfer.KindOther {
			return nil, ops.New(ops.CategoryPrecondition, remote+" exists in the sandbox as a special file")
		}
		mkdirs = append(mkdirs, transfer.Ancestors(remote)...)
		if src.isDir {
			if exists && entry.Kind != transfer.KindDir {
				return nil, ops.New(ops.CategoryPrecondition, remote+" exists in the sandbox as a file; the source is a directory").
					WithRemediation("remove the file inside the sandbox or choose another --dest")
			}
			if exists && !force {
				return nil, ops.New(ops.CategoryConflict, remote+" already exists in the sandbox").
					WithRemediation("pass --force to merge the directory into it (files with the same name are overwritten)")
			}
			mkdirs = append(mkdirs, remote)
			plan.treeDirs = append(plan.treeDirs, remote)
			for _, d := range src.tree.Dirs {
				rd := path.Join(remote, d)
				if exists {
					if err := refuseLinkInTree(listings, rd); err != nil {
						return nil, err
					}
				}
				mkdirs = append(mkdirs, rd)
				plan.treeDirs = append(plan.treeDirs, rd)
			}
			for _, lf := range src.tree.Files {
				rf := path.Join(remote, lf.Rel)
				if exists {
					if err := refuseLinkInTree(listings, rf); err != nil {
						return nil, err
					}
				}
				plan.files = append(plan.files, putFile{local: lf.Path, remote: rf, size: lf.Size, sha256: lf.SHA256})
			}
			continue
		}
		if exists && entry.Kind == transfer.KindDir {
			return nil, ops.New(ops.CategoryPrecondition, remote+" is a directory in the sandbox; the source is a file").
				WithRemediation("name the file inside it, or pass --dest with a trailing slash to upload into the directory")
		}
		if exists && !force {
			return nil, ops.New(ops.CategoryConflict, remote+" already exists in the sandbox").
				WithRemediation("pass --force to overwrite it")
		}
		plan.files = append(plan.files, putFile{local: src.local, remote: remote, size: src.size, sha256: src.sha256})
	}
	plan.mkdirs = transfer.SortedUnique(mkdirs)
	sort.Strings(plan.treeDirs)
	return plan, nil
}

// refuseLinkInTree refuses a path a merged tree would write to when the
// listings show it, or an ancestor of it, as a symbolic link: the SFTP
// server would write wherever the link points (review finding E11).
func refuseLinkInTree(listings map[string]transfer.Listing, remote string) error {
	if linked := transfer.LinkedAncestor(listings, remote); linked != "" {
		return ops.New(ops.CategoryPrecondition, linked+" is a symbolic link in the sandbox; a transfer never writes through links").
			WithRemediation("remove the link inside the sandbox or choose another --dest")
	}
	if parent, ok := listings[path.Dir(remote)]; ok {
		if e, ok := parent.Lookup(path.Base(remote)); ok && e.Kind == transfer.KindSymlink {
			return ops.New(ops.CategoryPrecondition, remote+" is a symbolic link in the sandbox; a transfer never writes through links").
				WithRemediation("remove the link inside the sandbox or choose another --dest")
		}
	}
	return nil
}

// script renders the upload batch: directories first (a failing mkdir is an
// existing directory), tree directories get DirMode, then each file is put
// and given its mode straight away, so that an aborted batch never leaves a
// file with the mode bits it had on the host.
func (p *putPlan) script(mode os.FileMode) (string, error) {
	var s transfer.Script
	tree := map[string]bool{}
	for _, d := range p.treeDirs {
		tree[d] = true
	}
	for _, d := range p.mkdirs {
		if err := s.Mkdir(d); err != nil {
			return "", err
		}
		if tree[d] {
			if err := s.Chmod(transfer.DirMode, d); err != nil {
				return "", err
			}
		}
	}
	for _, f := range p.files {
		if err := s.Put(f.local, f.remote); err != nil {
			return "", err
		}
		if err := s.Chmod(mode, f.remote); err != nil {
			return "", err
		}
	}
	return s.String(), nil
}
