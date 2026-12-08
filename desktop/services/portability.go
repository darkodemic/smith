package services

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/darkodemic/smith/internal/client"
	"github.com/darkodemic/smith/internal/controlapi"
	"github.com/darkodemic/smith/internal/ops"
)

// Export and import of a sandbox (ADR-0016, finding #86), from the window.
// The archive moves between this device and the daemon in chunks, through
// the client core, as from `smith export` and `smith import`.
//
// As with a copy of files, a path of this device is never the window's to
// name: the file an export writes and the archive an import reads are
// chosen by the person in a native dialog. What the window names (the
// sandbox, whether the cache goes along, the new name and the project of
// an import) is in the native question that follows the choice.

// ActionExport writes an archive of a stopped sandbox to a new file of
// this device.
const ActionExport = "export"

// archiveTimeout bounds an export or an import: the archive can be large.
const archiveTimeout = 2 * time.Hour

// ImportRequest is an import of an archive the person chooses in a native
// dialog.
type ImportRequest struct {
	// ID is chosen by the window; the Progress events of the import carry
	// it.
	ID string `json:"id"`
	// Name is the name of the new sandbox; empty keeps the archive's.
	Name string `json:"name"`
	// Project is the project the new sandbox belongs to, which decides the
	// grants its agent runs under; empty keeps the archive's.
	Project string `json:"project"`
}

// importing is held while an import runs: there is one at a time, as
// there is one file dialog at a time.
var importing sync.Mutex

// archiveProgress shows the progress of an archive transfer on t's line,
// about once per MiB of a phase and at its end.
func archiveProgress(t client.Task) client.ArchiveProgress {
	shown := map[string]int64{}
	return func(phase string, done, total int64) {
		if done-shown[phase] < 1<<20 && done != total {
			return
		}
		shown[phase] = done
		t.Status(fmt.Sprintf("%s %s of %s", phase, sizeWords(done), sizeWords(total)))
	}
}

// export writes an archive of a stopped sandbox to a file the person
// chooses, after a native question that names the sandbox, the file and
// what the archive holds.
func (a *Actions) export(ctx context.Context, s *client.Session, rep *eventReporter, remote string, req ActionRequest, res *ActionResult) error {
	if a.files == nil {
		return ops.New(ops.CategoryUnsupported, "this build of the application has no file dialog to choose with")
	}
	d, err := client.InspectSandbox(ctx, s, req.Sandbox, false)
	if err != nil {
		return err
	}
	name := d.Sandbox.Name
	if !openName.MatchString(name) {
		return ops.New(ops.CategoryInvalidInput, "that name cannot be named in a question")
	}
	if strings.EqualFold(d.Sandbox.ObservedRuntimeState, "RUNNING") {
		return ops.Newf(ops.CategoryPrecondition, "%s is running", name).WithRemediation("stop it first; only a stopped sandbox is exported")
	}
	// The connection is not held across the dialogs.
	s.Release()
	out, err := a.files.SaveFile("Export "+name+" to a file", name+".tar")
	if err != nil {
		return ops.Wrap(ops.CategoryBackend, err, "the file dialog did not open")
	}
	if out == "" {
		res.Cancelled = true
		return nil
	}
	if err := newFile(out); err != nil {
		return err
	}
	cache := ""
	if req.IncludeCache {
		cache = ", and its cache volume"
	}
	q := Confirmation{
		Title: "Export " + name + " to a file?",
		Message: "On this device: an archive of the sandbox " + name + " (" + d.Sandbox.ID + ") on " + whereOf(remote) + " is written to " + out + ". " +
			"It holds the workspace and the home of the sandbox" + cache + ", without the vendor's authentication paths, key and credential files. " +
			"Credentials and grants are not in it, but its settings are, its environment variables, repository addresses, git identity and model among them, and an instruction or a transcript may hold text that was pasted into it: look through it before you give it to anyone.",
		Accept: "Export",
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
	t := rep.Begin("exporting " + name)
	size, err := client.ExportTo(ctx, s, name, req.IncludeCache, out, archiveProgress(t), client.ProgressTo(t))
	done := "exported " + name + " to " + out + " (" + sizeWords(size) + ")"
	if err := client.EndTask(t, archiveExists(err), done); err != nil {
		return err
	}
	res.Message = done
	res.Notes = append(res.Notes, "credentials and grants are not in the archive, but an instruction or transcript may hold pasted text; look through it before sharing it")
	return nil
}

// newFile checks the answer of a save dialog: an absolute path in a folder
// of this device, where no file is yet. The archive never replaces one.
func newFile(path string) error {
	if !filepath.IsAbs(path) {
		return ops.New(ops.CategoryInvalidInput, "that is no path of this device")
	}
	if info, err := os.Stat(filepath.Dir(path)); err != nil || !info.IsDir() {
		return ops.New(ops.CategoryInvalidInput, "that is no folder of this device")
	}
	if _, err := os.Lstat(path); err == nil {
		return archiveExists(ops.New(ops.CategoryPrecondition, path+" exists").WithCode(client.CodeArchiveExists))
	}
	return nil
}

// archiveExists words the refusal to replace a file for this window.
func archiveExists(err error) error {
	if e := ops.Coerce(err); err != nil && e.Code == client.CodeArchiveExists {
		return e.WithRemediation("choose a name no file has; an export never replaces a file")
	}
	return err
}

// Import creates a sandbox from an archive of this device. The person
// chooses the archive in a native dialog; it goes to the daemon once,
// which checks it without creating anything, and the native question
// says what that check found: the sandbox it was made from, its agent,
// the project the new sandbox belongs to and whether that project is
// registered here, which decides the grants its agent runs under; what
// else the daemon noticed is in the notes of the result. The
// import that follows uses the same upload, so it creates what the
// question described, whatever happened to the file meanwhile. Nothing
// is started.
func (a *Actions) Import(req ImportRequest) (ActionResult, error) {
	res, err := a.importArchive(req)
	if err != nil {
		return ActionResult{}, fail(err)
	}
	clean(&res)
	return res, nil
}

func (a *Actions) importArchive(req ImportRequest) (ActionResult, error) {
	res := ActionResult{Kind: "import", Notes: []string{}}
	if a.files == nil {
		return res, ops.New(ops.CategoryUnsupported, "this build of the application has no file dialog to choose with")
	}
	name, project := strings.TrimSpace(req.Name), strings.TrimSpace(req.Project)
	for _, v := range []string{name, project} {
		if v != "" && !openName.MatchString(v) {
			return res, ops.Newf(ops.CategoryInvalidInput, "%q is not a name of a sandbox or a project", v)
		}
	}
	if !importing.TryLock() {
		return res, ops.New(ops.CategoryConflict, "another import runs").WithRemediation("wait for it to end, then repeat the import")
	}
	defer importing.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 2*confirmTimeout+archiveTimeout+callTimeout)
	defer cancel()
	rep := &eventReporter{emit: a.core.opts.Emit, req: ActionRequest{ID: req.ID, Kind: "import", Sandbox: name}}

	// The daemon is settled first: the dialog says where the archive goes,
	// before a byte of the chosen file is sent to it.
	remote, s, err := a.core.openNamed(ctx)
	if err != nil {
		return res, err
	}
	defer s.Close()
	s.Release()
	path, err := a.files.File("Archive to import into a sandbox on " + whereOf(remote))
	if err != nil {
		return res, ops.Wrap(ops.CategoryBackend, err, "the file dialog did not open")
	}
	if path == "" {
		res.Cancelled = true
		return res, nil
	}
	src, size, err := openArchive(path)
	if err != nil {
		return res, err
	}
	defer func() { _ = src.Close() }()
	t := rep.Begin("checking " + filepath.Base(path))
	up, err := client.UploadForImport(ctx, s, src, size, archiveProgress(t))
	if err != nil {
		_ = client.EndTask(t, err, "")
		return res, err
	}
	defer up.Drop(ctx, s)
	params := controlapi.ImportParams{Name: name, Project: project, DryRun: true}
	plan, err := client.Import(ctx, s, up, params, client.ProgressTo(t))
	if err := client.EndTask(t, err, "checked "+filepath.Base(path)); err != nil {
		return res, err
	}
	m := plan.Manifest.Sandbox
	if project == "" {
		project = m.Project
	}
	for _, v := range []string{plan.Name, project, m.Name, m.Adapter} {
		if v != "" && !openName.MatchString(v) {
			return res, ops.New(ops.CategoryInvalidInput, "the archive names something this application cannot show in a question").
				WithRemediation("import it with `smith import` in a terminal")
		}
	}
	what, err := createdWith(plan)
	if err != nil {
		return res, err
	}
	into, err := readProject(ctx, s, project)
	if err != nil {
		return res, err
	}
	s.Release()
	q := Confirmation{
		Title:   "Import " + filepath.Base(path) + " as " + plan.Name + "?",
		Message: importQuestion(path, size, remote, plan, project, into, what),
		Accept:  "Import",
	}
	ok, err := ask(a.confirm, q)
	if err != nil {
		return res, err
	}
	if !ok {
		res.Cancelled = true
		return res, nil
	}
	// The project is what the question said: registered as it was, with
	// the grants, defaults and repositories it had, or not registered.
	now, err := readProject(ctx, s, project)
	if err != nil {
		return res, err
	}
	if projectState(now) != projectState(into) {
		return res, ops.Newf(ops.CategoryConflict, "project %s changed while the question was open; nothing was imported", project).
			WithRemediation("repeat the import")
	}
	// The same upload, so the same archive the question described.
	params.DryRun = false
	t = rep.Begin("importing " + plan.Name)
	made, err := client.Import(ctx, s, up, params, client.ProgressTo(t))
	done := "created sandbox " + plan.Name + " from " + filepath.Base(path)
	if err := client.EndTask(t, err, done); err != nil {
		return res, err
	}
	a.core.Wake()
	res.Sandbox, res.Message = made.Name, done
	res.Notes = append(res.Notes, made.Warnings...)
	res.Notes = append(res.Notes, "nothing runs in it yet; its agent needs a granted auth profile before it starts")
	return res, nil
}

// openArchive opens the file the person chose: a regular file, not a
// link, and the same file that was looked at, so that what goes to the
// daemon is what was chosen.
func openArchive(path string) (*os.File, int64, error) {
	refused := ops.New(ops.CategoryInvalidInput, filepath.Base(path)+" is not a file that can be imported").
		WithRemediation("choose an archive made by an export, not a link to one")
	if !filepath.IsAbs(path) {
		return nil, 0, refused
	}
	// Its name goes into the question: a name that cannot be shown as it
	// is written could add sentences to it, or turn the line around.
	if base := filepath.Base(path); len(base) > 120 || strings.ContainsFunc(base, func(r rune) bool { return !plainRune(r) }) {
		return nil, 0, ops.New(ops.CategoryInvalidInput, "the name of that file cannot be shown in a question").
			WithRemediation("rename it to plain letters and digits, or import it with `smith import` in a terminal")
	}
	// What the name is now, without following a link, and what was opened
	// are one regular file: a link, or a file put in its place, is not it.
	// A pipe or a device is refused before it is opened, which could wait
	// for a writer for good.
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return nil, 0, refused
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, 0, ops.Wrap(ops.CategoryInvalidInput, err, "cannot read "+filepath.Base(path))
	}
	opened, err := f.Stat()
	if err != nil || !os.SameFile(info, opened) || !opened.Mode().IsRegular() {
		_ = f.Close()
		return nil, 0, refused
	}
	if opened.Size() == 0 {
		_ = f.Close()
		return nil, 0, ops.New(ops.CategoryInvalidInput, filepath.Base(path)+" is empty")
	}
	return f, opened.Size(), nil
}

// readProject reads the project name, or nil for a name that is not
// registered (or none).
func readProject(ctx context.Context, s *client.Session, name string) (*client.Project, error) {
	if name == "" {
		return nil, nil
	}
	p, err := client.ShowProject(ctx, s, name)
	if ops.CategoryOf(err) == ops.CategoryNotFound {
		return nil, nil
	}
	return p, err
}

// projectState is what of a project an import's question says or depends
// on: which project it is, its grants (by the policy revision), its
// defaults and rotation, and its repositories; "" for none.
func projectState(p *client.Project) string {
	if p == nil {
		return ""
	}
	return fmt.Sprintf("%s|%d|%+v|%+v", p.ID, p.PolicyRevision, client.SettingsOf(p), p.Repos)
}

// imageRef is what an image reference the question names may look like.
var imageRef = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._:/@+-]{0,250}$`)

// trustProfiles are the trust profiles the question names, in its words.
var trustProfiles = map[string]string{
	"container-interactive": "an interactive container",
	"container-headless":    "a headless container",
	"vm-isolated":           "a virtual machine",
}

// createdWith says what the archive decides of the new sandbox: its trust
// profile and its image. A daemon that does not say them is refused: the
// question could not either.
func createdWith(plan *client.ImportPlan) (string, error) {
	kind, ok := trustProfiles[plan.Profile]
	if !ok || (plan.Network != "" && !openName.MatchString(plan.Network)) {
		return "", ops.New(ops.CategoryPrecondition, "the daemon did not say what the import creates in words this application can show").
			WithRemediation("import it with `smith import` in a terminal, or update the daemon")
	}
	what := "It is created as " + kind + " (" + plan.Profile + ")"
	switch {
	case plan.Image == "" || plan.Image == plan.HostImage:
		what += ", on this host's default image."
	case imageRef.MatchString(plan.Image) && (plan.HostImage == "" || imageRef.MatchString(plan.HostImage)):
		what += ", on the image " + plan.Image + ", which the archive names and which is not this host's default (" + orNone(plan.HostImage) + "); the host uses the image of that name it has."
	default:
		return "", ops.New(ops.CategoryInvalidInput, "the archive names an image this application cannot show in a question").
			WithRemediation("import it with `smith import` in a terminal")
	}
	return what, nil
}

// importQuestion says what an import creates, from the daemon's check of
// the archive: the archive's own words are named as the archive's.
func importQuestion(path string, size int64, remote string, plan *client.ImportPlan, project string, into *client.Project, what string) string {
	m := plan.Manifest
	var b strings.Builder
	fmt.Fprintf(&b, "On %s: a new sandbox %s is created from %s (%s).", whereOf(remote), plan.Name, path, sizeWords(size))
	from := "The archive says it was made from the sandbox " + orNone(m.Sandbox.Name)
	if !m.ExportedAt.IsZero() {
		from += " on " + m.ExportedAt.Local().Format("2006-01-02 15:04")
	}
	fmt.Fprintf(&b, " %s, with the agent %s and %d %s.", from, orNone(m.Sandbox.Adapter), len(m.Volumes), countOf(len(m.Volumes), "volume", "volumes"))
	b.WriteString(" " + what)
	switch {
	case project == "":
		b.WriteString(" It belongs to no project: its agent has no auth profile until one is granted.")
	case into != nil:
		fmt.Fprintf(&b, " It belongs to the project %s of this host: when it is started, its agent runs under the auth profiles %s is granted, on the files of the archive.", project, project)
		d := into.Defaults
		fmt.Fprintf(&b, " It gets the defaults of %s as a new sandbox does: the agent setup %s, egress %s", project, orNone(d.Setup), egressNow(d.Egress))
		if n := len(into.Repos); n > 0 {
			fmt.Fprintf(&b, ", and its %d %s, cloned into the workspace at the first start", n, countOf(n, "repository", "repositories"))
		}
		b.WriteString(".")
	default:
		fmt.Fprintf(&b, " The project %s is not registered here; the name is kept as a label, and its agent has no auth profile until one is granted.", project)
	}
	// The daemon's warnings quote the archive's words; they are notes of
	// the result, not sentences of this question.
	b.WriteString(" A default agent setup of this host or of an approved configuration, where one is set, is bound to it as to any new sandbox.")
	b.WriteString(" The files of an archive are untrusted: an instruction or a setting in them steers the agent once it runs. Nothing is started now.")
	return b.String()
}
