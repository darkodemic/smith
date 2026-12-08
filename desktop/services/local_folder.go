package services

import (
	"context"
	"path/filepath"
	"strings"
	"time"
	"unicode"

	"github.com/darkodemic/smith/internal/bindings"
	"github.com/darkodemic/smith/internal/client"
	"github.com/darkodemic/smith/internal/ops"
)

// A sandbox from a folder of the person's device, and what goes with it:
// the binding of a folder to a project, and bringing the agent's work
// back. All three are the `smith` command's of this device (`smith up`,
// `smith project use`, `smith fetch`): the snapshot of the checkouts, the
// push over SSH, the questions about files that look like credentials,
// the record of what was sent.
//
// The folder is chosen by the person in a dialog of the operating system
// and never named by the window. Each step is asked about natively: `up`
// sends the content of the folder to a workstation, `fetch` writes what
// an agent made into the person's checkouts, and a binding changes what
// commands run in a folder act on.

// ActionFetch brings the work of a sandbox that was made from a folder of
// this device back to that folder.
const ActionFetch = "fetch"

// FolderSandboxInput describes a sandbox to make from a folder. Project
// is the project the person expects the folder to be bound to; the call
// is refused when it is bound to none or to another. Empty takes the
// folder's own binding, and without one the command offers to set the
// folder up. Name is the sandbox's name; empty numbers it after the
// project.
type FolderSandboxInput struct {
	Project string `json:"project"`
	Name    string `json:"name"`
}

// FolderStarted says that `smith up` runs in the person's terminal for a
// folder, or that the person closed the dialog or declined.
type FolderStarted struct {
	Started bool   `json:"started"`
	Folder  string `json:"folder"`
	Command string `json:"command"`
}

// fetchTimeout bounds `smith fetch`, which may start the sandbox first.
const fetchTimeout = 15 * time.Minute

// inFolder wraps a command so that it runs in a folder. The line of the
// shell is this package's own; the folder and the command are its
// arguments, not part of it.
func inFolder(dir string, command []string) []string {
	return append([]string{"/bin/sh", "-c", `unset SMITH_PROJECT; cd -- "$1" && shift && exec "$@"`, "sh", dir}, command...)
}

// chosenFolder has the person choose a folder of this device, and returns
// it as the `smith` command will see it: absolute, with links resolved.
func (a *Actions) chosenFolder(title string) (string, error) {
	if a.files == nil {
		return "", ops.New(ops.CategoryUnsupported, "this build of the application has no dialog to choose a folder with")
	}
	dir, err := a.files.Folder(title)
	if err != nil {
		return "", ops.Wrap(ops.CategoryBackend, err, "the folder dialog did not open")
	}
	if dir == "" {
		return "", nil
	}
	if !filepath.IsAbs(dir) || strings.ContainsFunc(dir, func(r rune) bool { return !unicode.IsPrint(r) }) {
		return "", ops.New(ops.CategoryInvalidInput, "that is no folder of this device this application can name in a question")
	}
	canon, err := bindings.CanonicalDir(dir)
	if err != nil {
		return "", ops.New(ops.CategoryInvalidInput, "that is no folder of this device")
	}
	return canon, nil
}

// boundTo returns the binding that applies to a folder for a daemon: the
// folder's own or that of its closest bound folder above, as the `smith`
// command finds it.
func boundTo(dir, remote string) (bindings.Entry, bool, error) {
	f, err := bindings.Load(bindings.DefaultPath())
	if err != nil {
		return bindings.Entry{}, false, err
	}
	e, ok := f.Lookup(dir, remote)
	return e, ok, nil
}

// UpFromFolder makes a sandbox from a folder of this device: the person
// chooses the folder, and `smith up` runs in it, in the person's terminal.
// The command copies every git checkout of the folder into a new sandbox,
// asks there before files that look like credentials go, and attaches to
// the agent.
func (a *Actions) UpFromFolder(in FolderSandboxInput) (FolderStarted, error) {
	o := a.openers
	if o == nil {
		return FolderStarted{}, fail(ops.New(ops.CategoryUnsupported, "this build of the application starts no program of the device"))
	}
	if hostOS() == "windows" {
		return FolderStarted{}, fail(ops.New(ops.CategoryUnsupported, "a sandbox is not made from a folder by the application on Windows yet").
			WithRemediation("run `smith up` in the folder, in a terminal"))
	}
	in.Project, in.Name = strings.TrimSpace(in.Project), strings.TrimSpace(in.Name)
	if (in.Project != "" && !openName.MatchString(in.Project)) || (in.Name != "" && !openName.MatchString(in.Name)) {
		return FolderStarted{}, fail(ops.New(ops.CategoryInvalidInput, "a project and a sandbox are named with lowercase letters, digits and '-'"))
	}
	ctx, cancel := context.WithTimeout(context.Background(), callTimeout+2*confirmTimeout)
	defer cancel()
	remote, s, err := a.core.openNamed(ctx)
	if err != nil {
		return FolderStarted{}, fail(err)
	}
	defer s.Close()
	if _, err := client.Ping(ctx, s); err != nil {
		return FolderStarted{}, fail(err)
	}
	s.Release()
	command, err := o.smithBase("makes a sandbox from a folder", remote)
	if err != nil {
		return FolderStarted{}, fail(err)
	}
	// No --project: with it the command acts on the project and copies no
	// folder at all. The project is the folder's binding, checked below.
	command = append(command, "up")
	if in.Name != "" {
		command = append(command, in.Name)
	}
	dir, err := a.chosenFolder("Folder to make a sandbox from")
	if err != nil {
		return FolderStarted{}, fail(err)
	}
	if dir == "" {
		return FolderStarted{}, nil
	}
	// What `smith up` copies is the bound folder, which is the closest
	// bound folder at or above the one it runs in. The question is about
	// the chosen folder, so the two have to be the same.
	e, bound, err := boundTo(dir, remote)
	if err != nil {
		return FolderStarted{}, fail(err)
	}
	switch {
	case bound && e.Dir != dir:
		return FolderStarted{}, fail(ops.Newf(ops.CategoryPrecondition, "%s lies in %s, which is bound to the project %s: `smith up` there copies every git checkout under %s, not only the chosen folder", dir, e.Dir, e.Project, e.Dir).
			WithRemediation("choose " + e.Dir + " itself, or bind the chosen folder to a project of its own first"))
	case in.Project != "" && (!bound || e.Project != in.Project):
		return FolderStarted{}, fail(ops.Newf(ops.CategoryPrecondition, "%s is not bound to the project %s", dir, in.Project).
			WithRemediation("bind the folder to the project first, from the project's menu"))
	}
	// The terminal is settled for the question; what it is started with
	// is written only after the answer.
	_, emulator, err := o.terminalCommand(command)
	if err != nil {
		return FolderStarted{}, fail(err)
	}
	whose := "a new sandbox of the project " + e.Project + ", which the folder is bound to,"
	first := ""
	if !bound {
		whose = "a new sandbox"
		first = "The folder is bound to no project: the command offers to set one up in the terminal first (`smith init`), which binds the folder. "
	}
	ok, err := ask(a.confirm, Confirmation{
		Title: "Make a sandbox from " + filepath.Base(dir) + "?",
		Message: "On this device: `" + strings.Join(command, " ") + "` is started in " + emulator + ", in the folder " + dir + ". " + first + "It copies every git checkout under that folder into " + whose +
			" on " + whereOf(remote) + ", over SSH: all branches, uncommitted changes and untracked files; ignored files never. A folder without git is uploaded file by file. " +
			"The command asks in the terminal before files that look like credentials go, and attaches to the agent when the sandbox runs. " +
			"It also publishes every agent setup of this device that is in sync mode and whose files changed, as `smith up` always does.",
		Accept: "Open the terminal",
	})
	if err != nil {
		return FolderStarted{}, fail(err)
	}
	if !ok {
		return FolderStarted{}, nil
	}
	// The binding is read again: a folder bound above the chosen one
	// while the question was open would widen what is copied.
	if now, still, err := boundTo(dir, remote); err != nil || still != bound || now != e {
		return FolderStarted{}, fail(ops.New(ops.CategoryConflict, "the binding of the folder changed while the question was open; nothing was started").
			WithRemediation("repeat it"))
	}
	if err := o.paced("up\x00"+dir, "a sandbox from "+filepath.Base(dir)); err != nil {
		return FolderStarted{}, fail(err)
	}
	argv, _, err := o.terminalFor(dir, command)
	if err != nil {
		return FolderStarted{}, fail(err)
	}
	if err := o.start(argv); err != nil {
		return FolderStarted{}, fail(ops.Wrap(ops.CategoryBackend, err, "the terminal did not start"))
	}
	a.core.Wake()
	out := FolderStarted{Started: true, Folder: dir, Command: strings.Join(command, " ")}
	clean(&out)
	return out, nil
}

// BindFolder binds a folder of this device to a project: `smith project
// use NAME --dir FOLDER`. Commands run in the folder and below then act on
// the project. The binding is written to the configuration of this
// device, never into the folder. Done is false when the person closed the
// dialog or declined.
func (a *Actions) BindFolder(project string) (DeviceOutput, error) {
	o := a.openers
	if o == nil {
		return DeviceOutput{}, fail(ops.New(ops.CategoryUnsupported, "this build of the application starts no program of the device"))
	}
	project = strings.TrimSpace(project)
	if !openName.MatchString(project) {
		return DeviceOutput{}, fail(ops.New(ops.CategoryInvalidInput, "a project is named with lowercase letters, digits and '-'"))
	}
	ctx, cancel := context.WithTimeout(context.Background(), callTimeout+2*confirmTimeout+setupRun)
	defer cancel()
	remote, s, err := a.core.openNamed(ctx)
	if err != nil {
		return DeviceOutput{}, fail(err)
	}
	defer s.Close()
	if _, err := client.ShowProject(ctx, s, project); err != nil {
		return DeviceOutput{}, fail(err)
	}
	s.Release()
	base, err := o.smithBase("binds a folder", remote)
	if err != nil {
		return DeviceOutput{}, fail(err)
	}
	dir, err := a.chosenFolder("Folder to bind to " + project)
	if err != nil {
		return DeviceOutput{}, fail(err)
	}
	if dir == "" {
		return DeviceOutput{}, nil
	}
	argv := append(base, "--non-interactive", "project", "use", "--dir="+dir, project)
	e, bound, err := boundTo(dir, remote)
	if err != nil {
		return DeviceOutput{}, fail(err)
	}
	now := ""
	switch {
	case bound && e.Dir == dir && e.Project != project:
		now = " The folder is bound to the project " + e.Project + " now; that binding is replaced."
	case bound && e.Dir != dir:
		now = " The folder lies in " + e.Dir + ", which is bound to the project " + e.Project + "; the new binding takes its place for this folder and below."
	}
	ok, err := ask(a.confirm, Confirmation{
		Title: "Bind " + filepath.Base(dir) + " to the project " + project + "?",
		Message: "On this device: `" + strings.Join(argv, " ") + "` records in " + bindings.DefaultPath() + " that the folder " + dir + " and every folder below it belong to the project " + project +
			" on " + whereOf(remote) + "." + now + " smith commands run there then act on that project, and a later `smith up` in the folder or anywhere below it copies every git checkout under " + dir +
			" into a sandbox. Nothing is written into the folder.",
		Accept: "Bind the folder",
	})
	if err != nil {
		return DeviceOutput{}, fail(err)
	}
	if !ok {
		return DeviceOutput{}, nil
	}
	rctx, stop := context.WithTimeout(ctx, setupRun)
	out, err := o.run(rctx, argv)
	stop()
	if err != nil {
		return DeviceOutput{}, fail(commandProblem(strings.Join(argv, " "), out, err))
	}
	res := deviceOutput(argv, out)
	clean(&res)
	return res, nil
}

// fetch brings the work of a sandbox that was made from a folder of this
// device back to that folder: `smith fetch NAME`.
func (a *Actions) fetch(ctx context.Context, s *client.Session, rep *eventReporter, remote string, req ActionRequest, res *ActionResult) error {
	o := a.openers
	if o == nil {
		return ops.New(ops.CategoryUnsupported, "this build of the application starts no program of the device")
	}
	d, err := client.InspectSandbox(ctx, s, req.Sandbox, false)
	if err != nil {
		return err
	}
	name := d.Sandbox.Name
	checkouts, folders, ok := localRecord(d.Sandbox.ID)
	if !ok {
		return ops.Newf(ops.CategoryPrecondition, "%s was not made from a folder of this device; there is nothing to fetch it into", name).
			WithRemediation("copy files out of it on its Workspace tab")
	}
	argv, err := o.smith("brings a sandbox's work back", remote, name, "--non-interactive", "fetch")
	if err != nil {
		return err
	}
	// Where the work lands is this device's record of the sandbox, named
	// in the question as it is.
	into := ""
	if len(checkouts) > 0 {
		into += " In " + countOf(len(checkouts), "the checkout ", "the checkouts ") + strings.Join(checkouts, ", ") +
			" every branch of the sandbox is fetched into refs/remotes/smith-" + name + "/, and a ref there that the sandbox no longer has is deleted; no branch of yours moves."
	}
	for _, f := range folders {
		into += " The folder without git " + f + " is written next to itself, as " + f + ".smith-" + name + ", which is replaced when it is there."
	}
	s.Release()
	ok, err = ask(a.confirm, Confirmation{
		Title: "Fetch the work of " + name + " to this device?",
		Message: "On this device: `" + strings.Join(argv, " ") + "` brings back the work of the sandbox " + name + " (" + d.Sandbox.ID + ") on " + whereOf(remote) + "." + into +
			" What comes back was written by an agent: nothing of it is run or made executable. A sandbox that is stopped is started without its agent for the fetch and stopped again; one that is paused is unpaused and paused again.",
		Accept: "Fetch",
	})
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
	t := rep.Begin("fetching the work of " + name)
	rctx, cancel := context.WithTimeout(ctx, fetchTimeout)
	out, err := o.run(rctx, argv)
	cancel()
	if err != nil {
		t.End(client.StatusFailed, "")
		return commandProblem("smith fetch "+name, out, err)
	}
	done := "fetched the work of " + name
	t.End(client.StatusOK, done)
	res.Message = done
	// What the command says is where the work is: the refs, the folder,
	// and what could not travel.
	res.Notes = append(res.Notes, saidLines(out, 16)...)
	return nil
}
