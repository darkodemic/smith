package services

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/darkodemic/smith/internal/client"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/redact"
	"github.com/darkodemic/smith/internal/transfer"
)

// Files into a sandbox and out of it, from the window. As with the
// terminal, the work is the `smith` command's of this device (`smith put`,
// `smith get`): the managed SSH configuration, the checks of the target,
// the size limit, the record with the daemon.
//
// A path of this device is never the window's to name: the files that go
// in and the folder that takes what comes out are chosen by the person in
// a native dialog. The window names the path inside the sandbox. Since
// that half is the page's, every transfer is asked about natively after
// the choice, with both halves in the question.

// ActionPut copies files of the device into a sandbox; ActionGet copies
// paths of a sandbox into a folder of the device.
const (
	ActionPut = "put"
	ActionGet = "get"
)

// FileChooser asks the person for paths of this device, in dialogs of the
// operating system. An empty answer is a dialog the person closed.
type FileChooser interface {
	// Files asks for one or more files.
	Files(title string) ([]string, error)
	// Folder asks for one folder, which may be made in the dialog.
	Folder(title string) (string, error)
	// File asks for one file.
	File(title string) (string, error)
	// SaveFile asks for the path of a new file, suggesting name.
	SaveFile(title, name string) (string, error)
}

// UseFileDialogs gives the Actions service the dialogs it chooses files
// with. It is a function and not a method: every exported method of a
// bound service is a call the page can make.
func UseFileDialogs(a *Actions, c FileChooser) { a.files = c }

// transferTimeout bounds a copy in either direction.
const transferTimeout = 30 * time.Minute

// maxSandboxPaths is how many paths one copy out of a sandbox may name:
// as many as its question names, each with where it lands.
const maxSandboxPaths = 12

// sandboxPath checks a path inside a sandbox the window named. Where it
// may point is the command's to decide (under /workspace or /home/dev);
// here it has to be a line of text that can be an argument and that a
// question shows as it is: no control character, no line or paragraph
// separator, nothing that prints as nothing, nothing that is drawn onto
// its neighbour or turns the direction of the line.
func sandboxPath(path string) (string, error) {
	path = strings.TrimSpace(path)
	if path == "" || len(path) > 1024 || strings.ContainsFunc(path, func(r rune) bool { return !plainRune(r) }) {
		return "", ops.New(ops.CategoryInvalidInput, "that is no path inside a sandbox this application can show in a question").
			WithRemediation("a path relative to /workspace, or an absolute one under /workspace or /home/dev; a path with marks or right-to-left letters is copied with `smith get` in a terminal")
	}
	return path, nil
}

// rightToLeft are the scripts whose letters turn the direction of a line.
var rightToLeft = []*unicode.RangeTable{unicode.Hebrew, unicode.Arabic, unicode.Syriac, unicode.Thaana, unicode.Nko, unicode.Samaritan, unicode.Mandaic, unicode.Adlam}

// plainRune reports whether a character of a name from the window is
// shown in a question where and as it is written: it prints, it is no
// combining mark, and it does not turn the direction of the line.
func plainRune(r rune) bool {
	return unicode.IsPrint(r) && !unicode.Is(unicode.M, r) && !unicode.IsOneOf(rightToLeft, r)
}

// sizeWords says a size for a sentence.
func sizeWords(n int64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.1f GiB", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MiB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.1f KiB", float64(n)/(1<<10))
	}
	return fmt.Sprintf("%d B", n)
}

// transfer copies files into a sandbox or out of it.
func (a *Actions) transfer(ctx context.Context, s *client.Session, rep *eventReporter, remote string, req ActionRequest, res *ActionResult) error {
	o := a.openers
	if o == nil || a.files == nil {
		return ops.New(ops.CategoryUnsupported, "this build of the application has no file dialog to choose with")
	}
	d, err := client.InspectSandbox(ctx, s, req.Sandbox, false)
	if err != nil {
		return err
	}
	name := d.Sandbox.Name
	where := "local"
	if remote != "" {
		where = remote
	}
	if !openName.MatchString(name) || !openName.MatchString(where) {
		return ops.New(ops.CategoryInvalidInput, "that name cannot be handed to a command")
	}
	if !strings.EqualFold(d.Sandbox.ObservedRuntimeState, "RUNNING") {
		return ops.Newf(ops.CategoryPrecondition, "%s is not running", name).WithRemediation("start it first; files are copied over SSH")
	}
	// The command is settled as for every other start; its words and the
	// paths follow it, behind a "--".
	base, err := o.smith("copies files", remote, name, "--non-interactive")
	if err != nil {
		return err
	}
	argv := base[:len(base)-1]
	var q Confirmation
	var running, done string
	// The connection is not held across the dialogs.
	s.Release()
	switch req.Kind {
	case ActionPut:
		dest, err := sandboxPath(req.Dest)
		if err != nil {
			return err
		}
		files, err := a.files.Files("Files to copy into " + name)
		if err != nil {
			return ops.Wrap(ops.CategoryBackend, err, "the file dialog did not open")
		}
		if len(files) == 0 {
			res.Cancelled = true
			return nil
		}
		names := make([]string, 0, len(files))
		var dirs []string
		var total int64
		for _, f := range files {
			// A link is refused here as the command refuses it: the question
			// would otherwise describe the file it points to.
			info, err := os.Lstat(f)
			if err != nil || !info.Mode().IsRegular() || !filepath.IsAbs(f) {
				return ops.Newf(ops.CategoryInvalidInput, "%s is not a file that can be copied", filepath.Base(f)).
					WithRemediation("choose regular files, not links; a folder is copied with `smith put --recursive`")
			}
			names = append(names, filepath.Base(f))
			if dir := filepath.Dir(f); !slices.Contains(dirs, dir) {
				dirs = append(dirs, dir)
			}
			total += info.Size()
		}
		// Files of one folder are named with it; a choice across folders
		// (a search, the recent files) names every file with its own.
		what := listed(names) + " (" + sizeWords(total) + ") from " + dirs[0]
		if len(dirs) > 1 {
			what = listed(files) + " (" + sizeWords(total) + ", from " + fmt.Sprint(len(dirs)) + " folders)"
		}
		q = Confirmation{
			Title: "Copy " + fmt.Sprint(len(files)) + " " + countOf(len(files), "file", "files") + " into " + name + "?",
			Message: "On this device: `smith put` copies " + what + " into the sandbox " +
				name + " (" + d.Sandbox.ID + ") on " + whereOf(remote) + ", to " + dest + ". A file that is already there is not overwritten.",
			Accept: "Copy into the sandbox",
		}
		argv = append(argv, "put", "--dest="+dest, "--", name)
		argv = append(argv, files...)
		running = "copying " + fmt.Sprint(len(files)) + " " + countOf(len(files), "file", "files") + " into " + name
		done = "copied " + fmt.Sprint(len(files)) + " " + countOf(len(files), "file", "files") + " into " + name + " at " + dest
	case ActionGet:
		if len(req.Paths) == 0 || len(req.Paths) > maxSandboxPaths {
			return ops.Newf(ops.CategoryInvalidInput, "a copy out of a sandbox names 1 to %d paths", maxSandboxPaths)
		}
		paths := make([]string, 0, len(req.Paths))
		for _, p := range req.Paths {
			clean, err := sandboxPath(p)
			if err != nil {
				return err
			}
			paths = append(paths, clean)
		}
		dir, err := a.files.Folder("Folder for the files from " + name)
		if err != nil {
			return ops.Wrap(ops.CategoryBackend, err, "the folder dialog did not open")
		}
		if dir == "" {
			res.Cancelled = true
			return nil
		}
		if info, err := os.Stat(dir); err != nil || !info.IsDir() || !filepath.IsAbs(dir) {
			return ops.New(ops.CategoryInvalidInput, "that is no folder of this device")
		}
		// Every path is named, with the name it gets in the folder: the
		// question is all the person sees of what the page asked for. The
		// name is the command's own reading of the path (a path that ends
		// in "/." lands under the name before it), so the two cannot differ.
		lands := make([]string, 0, len(paths))
		var hidden []string
		for _, p := range paths {
			r, err := transfer.ResolveRemote(p)
			if err != nil {
				return err
			}
			base := r.Base()
			lands = append(lands, r.Path+" as "+filepath.Join(dir, base))
			if strings.HasPrefix(base, ".") {
				hidden = append(hidden, base)
			}
		}
		with := ""
		if req.Recursive {
			with = " Folders are copied with everything in them."
		}
		dots := ""
		if len(hidden) > 0 {
			dots = " " + strings.Join(hidden, ", ") + " " + countOf(len(hidden), "is a hidden file", "are hidden files") +
				" by name: in a home folder, a shell or another program may read such a file by itself."
		}
		q = Confirmation{
			Title: "Copy from " + name + " to this device?",
			Message: "On this device: `smith get` copies out of the sandbox " + name + " (" + d.Sandbox.ID + ") on " + whereOf(remote) + ": " + strings.Join(lands, "; ") + "." + with +
				" What comes out of a sandbox is untrusted: this application runs and unpacks nothing of it, links are not followed, and a file that is already there is not overwritten." + dots,
			Accept: "Copy to this device",
		}
		argv = append(argv, "get", "--out="+dir)
		if req.Recursive {
			argv = append(argv, "--recursive")
		}
		argv = append(argv, "--", name)
		argv = append(argv, paths...)
		running = "copying out of " + name
		done = "copied " + fmt.Sprint(len(paths)) + " " + countOf(len(paths), "path", "paths") + " out of " + name + " into " + dir
	default:
		return ops.New(ops.CategoryInvalidInput, "unknown action "+req.Kind)
	}
	ok, err := ask(a.confirm, q)
	if err != nil {
		return err
	}
	if !ok {
		res.Cancelled = true
		return nil
	}
	if err := sameSandbox(ctx, s, name, d.Sandbox.ID); err != nil {
		return err
	}
	t := rep.Begin(running)
	rctx, cancel := context.WithTimeout(ctx, transferTimeout)
	out, err := o.run(rctx, argv)
	cancel()
	if err != nil {
		t.End(client.StatusFailed, "")
		return commandProblem("smith "+req.Kind, out, err)
	}
	t.End(client.StatusOK, done)
	res.Message = done
	// What the command said stays: what it left out, what it removed from a
	// copy, and what in a tree that came out a tool would run by itself.
	res.Notes = append(res.Notes, saidLines(out, 16)...)
	return nil
}

// saidLines is the end of what a command of the device printed, as lines
// without secrets, for the notes of an action.
func saidLines(out string, most int) []string {
	lines := strings.Split(strings.TrimSpace(redact.Secrets(out)), "\n")
	if len(lines) > most {
		lines = lines[len(lines)-most:]
	}
	said := make([]string, 0, len(lines))
	for _, line := range lines {
		if line = strings.TrimSpace(line); line != "" {
			said = append(said, line)
		}
	}
	return said
}
