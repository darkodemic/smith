package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"github.com/darkodemic/smith/internal/cliout/ui"
	"github.com/darkodemic/smith/internal/credpaths"
	"github.com/darkodemic/smith/internal/localrepo"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/transfer"
)

// A bound folder without git travels as plain files over SFTP, through the
// same alias, relay and pinned host key as `smith put`, and comes back with
// `smith fetch` into a directory next to it (ADR-0019 section 9, B-b).

// Modes in the sandbox for a folder transfer: what a git checkout gets
// under umask 022, so the project's scripts stay executable. This is the
// one exception to the 0600 rule of `smith put` (ADR-0016).
const (
	folderFileMode = os.FileMode(0o644)
	folderExecMode = os.FileMode(0o755)
)

// uploadFolder sends the files of a folder without git into the running
// sandbox, with a progress bar, and returns the record of what arrived.
func (a *app) uploadFolder(ctx context.Context, t *localTarget, src *localSources) (*localrepo.Folder, error) {
	snap, name := src.folder, src.folderName
	u := a.out()
	if home, err := os.UserHomeDir(); err == nil && samePath(snap.Dir, home) {
		return nil, ops.New(ops.CategoryPolicy, "the bound folder is your home directory; it is never transferred as a whole").
			WithRemediation("bind a project folder below it (`smith project use` there) and run `smith up` from that folder")
	}
	files := snap.Files
	// Credential locations never travel, whatever their names look like.
	var kept []localrepo.FolderFile
	for _, f := range files {
		if what, bad := credpaths.Forbidden(f.Rel); bad {
			u.Detail("kept local: " + f.Rel + " (" + what + " holds credentials or history)")
			continue
		}
		kept = append(kept, f)
	}
	files = kept
	files, err := a.confirmHidden(name, files)
	if err != nil {
		return nil, err
	}
	rels := make([]string, len(files))
	for i, f := range files {
		rels[i] = f.Rel
	}
	_, secret := splitSecrets(rels)
	ok, err := a.confirmSecrets(name, secret)
	if err != nil {
		return nil, err
	}
	if !ok && len(secret) > 0 {
		skip := map[string]bool{}
		for _, s := range secret {
			skip[s] = true
		}
		kept := files[:0:0]
		for _, f := range files {
			if !skip[f.Rel] {
				kept = append(kept, f)
			}
		}
		files = kept
	}
	argv, err := a.sftpArgv(t)
	if err != nil {
		return nil, err
	}
	root := path.Join(t.workspace, name)
	var script transfer.Script
	if err := script.Mkdir(root); err != nil {
		return nil, err
	}
	dirs := map[string]bool{}
	for _, f := range files {
		for d := path.Dir(f.Rel); d != "." && !dirs[d]; d = path.Dir(d) {
			dirs[d] = true
		}
	}
	sortedDirs := make([]string, 0, len(dirs))
	for d := range dirs {
		sortedDirs = append(sortedDirs, d)
	}
	// Sorting by depth first creates every parent before its children.
	sort.Slice(sortedDirs, func(i, j int) bool {
		di, dj := strings.Count(sortedDirs[i], "/"), strings.Count(sortedDirs[j], "/")
		if di != dj {
			return di < dj
		}
		return sortedDirs[i] < sortedDirs[j]
	})
	for _, d := range sortedDirs {
		if err := script.Mkdir(path.Join(root, d)); err != nil {
			return nil, err
		}
	}
	var total int64
	for _, f := range files {
		remote := path.Join(root, f.Rel)
		if err := script.Put(filepath.Join(snap.Dir, filepath.FromSlash(f.Rel)), remote); err != nil {
			return nil, err
		}
		mode := folderFileMode
		if f.Exec {
			mode = folderExecMode
		}
		if err := script.Chmod(mode, remote); err != nil {
			return nil, err
		}
		total += f.Size
	}
	task := u.Begin("transferring " + name)
	var started int
	var sent int64
	progress := func(line string) {
		if !strings.HasPrefix(line, "sftp> put ") {
			return
		}
		// The echo comes before the command runs: every earlier put is done.
		if started > 0 {
			sent += files[started-1].Size
		}
		started++
		task.Progress(sent, total, fmt.Sprintf("%d/%d files", started-1, len(files)))
	}
	task.Progress(0, total, fmt.Sprintf("0/%d files", len(files)))
	_, stderr, err := a.sftp(ctx, argv, script.String(), sftpLimits{OnLine: progress})
	if err != nil {
		return nil, task.End(ops.Coerce(err).WithRemediation("the folder "+name+" did not arrive completely ("+tail(string(stderr), 3)+")"), "")
	}
	task.Done(fmt.Sprintf("transferred %s (%d files, %s)", name, len(files), ui.Bytes(total)))
	u.Detail("folder without git " + u.ErrStyle().Bullet() + " from " + tildePath(snap.Dir))
	for _, s := range snap.Skipped {
		u.Detail("left out: " + s)
	}
	base := make(map[string]string, len(files))
	for _, f := range files {
		base[f.Rel] = f.ID
	}
	return &localrepo.Folder{Name: name, Dir: snap.Dir, Base: base}, nil
}

// fetchFolder writes the sandbox's state of a folder without git to
// <folder>.smith-<sandbox>/ next to it: files whose content the original
// already has are copied locally, the others are downloaded with the rules
// of `smith get` (no links, 0600 files, 0700 directories, a size cap). The
// directory a previous fetch wrote is replaced; anything else at that path
// is refused. now is the sandbox state checkLocal just read.
func (a *app) fetchFolder(ctx context.Context, t *localTarget, sandboxName string, fo *localrepo.Folder, now map[string]string) (fetchedFolder, error) {
	u := a.out()
	res := fetchedFolder{Name: fo.Name, Dir: fo.Dir, Changed: []string{}, Added: []string{}, Deleted: []string{}}
	changes := localrepo.CompareFolder(fo.Base, now)
	res.Changed, res.Added, res.Deleted = nonNil(changes.Changed), nonNil(changes.Added), nonNil(changes.Deleted)
	dest := filepath.Join(filepath.Dir(fo.Dir), filepath.Base(fo.Dir)+".smith-"+sandboxName)
	if changes.Empty() {
		where := "since the transfer"
		if fo.FetchedTo != "" {
			where = "since the last fetch (" + tildePath(fo.FetchedTo) + ")"
		}
		u.Info(fo.Name + ": no changes " + where)
		res.FetchedTo = fo.FetchedTo
		return res, nil
	}
	if _, err := os.Lstat(dest); err == nil && fo.FetchedTo != dest {
		return res, ops.Newf(ops.CategoryPrecondition, "%s exists and was not written by smith fetch", tildePath(dest)).
			WithRemediation("move it away; smith fetch writes the sandbox's state of " + tildePath(fo.Dir) + " there")
	}
	task := u.Begin("fetching " + fo.Name)
	staging, err := os.MkdirTemp(filepath.Dir(fo.Dir), "."+filepath.Base(fo.Dir)+".smith-fetch-")
	if err != nil {
		return res, task.End(ops.Wrap(ops.CategoryBackend, err, "cannot create a staging directory next to "+tildePath(fo.Dir)), "")
	}
	defer func() { _ = os.RemoveAll(staging) }()
	if err := os.Chmod(staging, transfer.DirMode); err != nil {
		return res, task.End(ops.Wrap(ops.CategoryBackend, err, "cannot protect the staging directory"), "")
	}
	rels := make([]string, 0, len(now))
	for p := range now {
		rels = append(rels, p)
	}
	sort.Strings(rels)
	local, err := localrepo.HashFiles(ctx, a.git(), fo.Dir, rels)
	if err != nil {
		return res, task.End(err, "")
	}
	var download []string
	for _, p := range rels {
		if err := os.MkdirAll(filepath.Join(staging, filepath.Dir(filepath.FromSlash(p))), transfer.DirMode); err != nil {
			return res, task.End(ops.Wrap(ops.CategoryBackend, err, "cannot prepare "+p), "")
		}
		if local[p] == now[p] {
			if err := copyLocalFile(filepath.Join(fo.Dir, filepath.FromSlash(p)), filepath.Join(staging, filepath.FromSlash(p))); err != nil {
				return res, task.End(err, "")
			}
			continue
		}
		download = append(download, p)
	}
	if len(download) > 0 {
		if err := a.downloadFolderFiles(ctx, t, fo.Name, staging, download, task); err != nil {
			return res, task.End(err, "")
		}
	}
	clean, err := transfer.Sanitize(staging, maxFolderBytes)
	if err != nil {
		return res, task.End(err, "")
	}
	got := make([]string, 0, len(clean.Files))
	for _, f := range clean.Files {
		got = append(got, f.Rel)
	}
	base, err := localrepo.HashFiles(ctx, a.git(), staging, got)
	if err != nil {
		return res, task.End(err, "")
	}
	if fo.FetchedTo == dest {
		if err := os.RemoveAll(dest); err != nil {
			return res, task.End(ops.Wrap(ops.CategoryBackend, err, "cannot replace "+tildePath(dest)), "")
		}
	}
	if err := os.Rename(staging, dest); err != nil {
		return res, task.End(ops.Wrap(ops.CategoryBackend, err, "cannot place "+tildePath(dest)), "")
	}
	fo.Base, fo.FetchedTo = base, dest
	res.FetchedTo = dest
	task.Done("fetched " + fo.Name + " into " + tildePath(dest))
	u.Detail(changes.String() + " " + u.ErrStyle().Bullet() + " " + fmt.Sprintf("%d downloaded, %d copied locally", len(download), len(rels)-len(download)))
	for _, r := range clean.Removed {
		u.Note("removed " + r + ": links and special files never leave the sandbox")
	}
	return res, nil
}

// downloadFolderFiles gets the given files of a sandbox folder into staging
// in one sftp batch, under the size cap of a folder transfer.
func (a *app) downloadFolderFiles(ctx context.Context, t *localTarget, name, staging string, rels []string, task *ui.Task) error {
	argv, err := a.sftpArgv(t)
	if err != nil {
		return err
	}
	root := path.Join(t.workspace, name)
	var script transfer.Script
	for _, p := range rels {
		if err := script.Get(path.Join(root, p), filepath.Join(staging, filepath.FromSlash(p)), false); err != nil {
			return err
		}
	}
	done := 0
	progress := func(line string) {
		if strings.HasPrefix(line, "sftp> get ") {
			task.Progress(int64(done), int64(len(rels)), fmt.Sprintf("%d/%d files", done, len(rels)))
			done++
		}
	}
	_, stderr, err := a.sftp(ctx, argv, script.String(), sftpLimits{MaxBytes: maxFolderBytes, WatchDir: staging, OnLine: progress})
	if err != nil {
		return ops.Coerce(err).WithRemediation("the files of " + name + " could not be downloaded (" + tail(string(stderr), 3) + ")")
	}
	return nil
}

// copyLocalFile copies a regular file without following a link at either
// end; the copy is private like every download.
func copyLocalFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return ops.Wrap(ops.CategoryBackend, err, "cannot read "+src)
	}
	defer func() { _ = in.Close() }()
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, transfer.FileMode)
	if err != nil {
		return ops.Wrap(ops.CategoryBackend, err, "cannot write "+dst)
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return ops.Wrap(ops.CategoryBackend, err, "cannot copy "+src)
	}
	return out.Close()
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

// samePath reports whether two paths name the same directory.
func samePath(a, b string) bool {
	ra, err1 := filepath.EvalSymlinks(a)
	rb, err2 := filepath.EvalSymlinks(b)
	if err1 != nil || err2 != nil {
		return filepath.Clean(a) == filepath.Clean(b)
	}
	return ra == rb
}

// confirmHidden asks before hidden top-level directories of a folder (tool
// state, caches, dotfiles) travel into the sandbox; without a terminal they
// stay local, which is the safe side of a folder bound by mistake.
func (a *app) confirmHidden(label string, files []localrepo.FolderFile) ([]localrepo.FolderFile, error) {
	hidden := map[string]bool{}
	for _, f := range files {
		first := strings.SplitN(f.Rel, "/", 2)[0]
		if strings.HasPrefix(first, ".") && strings.Contains(f.Rel, "/") {
			hidden[first] = true
		}
	}
	if len(hidden) == 0 {
		return files, nil
	}
	names := make([]string, 0, len(hidden))
	for n := range hidden {
		names = append(names, n)
	}
	sort.Strings(names)
	list := strings.Join(names, ", ")
	keep := false
	if a.interactive() {
		ok, err := a.prompter(a.stdin).Confirm(fmt.Sprintf("%s: the hidden directories %s are part of the folder. Transfer them into the sandbox too?", label, list), false)
		if err != nil {
			return nil, err
		}
		keep = ok
	}
	if keep {
		return files, nil
	}
	why := "no terminal to confirm"
	if a.interactive() {
		why = "answered no"
	}
	a.out().Note(fmt.Sprintf("%s: hidden directories %s stay local (%s)", label, list, why))
	out := files[:0:0]
	for _, f := range files {
		if !hidden[strings.SplitN(f.Rel, "/", 2)[0]] {
			out = append(out, f)
		}
	}
	return out, nil
}
