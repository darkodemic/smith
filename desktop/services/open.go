package services

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/darkodemic/smith/internal/client"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/redact"
)

// Into a sandbox from the window, without a terminal in the window: the
// person's own terminal on the agent's terminal of the sandbox, and VS Code
// on its workspace.
//
// Both are what the `smith` command of this device does (`smith attach`,
// `smith code`): the managed SSH configuration, the choice of the terminal
// client, the version checks. The application does not repeat any of it.
// It starts that command, in the person's terminal emulator for an attach,
// and the command does the rest. The command, its arguments and the
// terminal are settled here: the window names a sandbox and nothing else,
// the name is the daemon's, and it is one of letters, digits and dashes.
//
// A program of the device is started for the person only after they
// agreed, in a native dialog, once per sandbox and purpose in a run of the
// application.

// ActionTerminal opens the person's terminal on a sandbox; ActionEditor
// opens its workspace in VS Code.
const (
	ActionTerminal = "terminal"
	ActionEditor   = "editor"
)

// openers is what the application starts programs of the device with; a
// test puts stand-ins in.
type openers struct {
	// look finds a program of the device by its name.
	look func(name string) (string, error)
	// start starts a program and does not wait for it.
	start func(argv []string) error
	// run runs a program to its end and returns what it printed.
	run func(ctx context.Context, argv []string) (string, error)
	// whole runs a program to its end and returns all it printed, up to a
	// limit, and whether there was more: for output that is shown whole
	// or not at all. run keeps only the end of what a program prints.
	whole func(ctx context.Context, argv []string, limit int) (out string, more bool, err error)
	// hold starts a program and keeps it running until it is stopped.
	hold func(argv []string) (held, error)
	// env reads a variable of the person's environment.
	env func(name string) string
	// runDir returns the application's own directory for one kind of run
	// file; without it nothing is written to the device.
	runDir func(kind string) (string, error)
	// config is the host configuration file the application reads the
	// local daemon from, when it is not the default one. A command that is
	// started is handed it, so that it means the daemon the window shows
	// whatever environment the terminal gives it.
	config string

	mu     sync.Mutex
	agreed map[string]bool
	// opened is when a program was last started for a sandbox and a
	// purpose, and pause how long the same thing is not started again: a
	// page cannot open windows faster than a person would.
	opened map[string]time.Time
	pause  time.Duration
}

func newOpeners(config string) *openers {
	return &openers{look: findProgram, start: startDetached, run: runToEnd, whole: runWhole, hold: holdCommand, env: os.Getenv, runDir: client.RunDir, config: config,
		agreed: map[string]bool{}, opened: map[string]time.Time{}, pause: openPause}
}

// agreementKey names what an agreement is about: a purpose, the daemon the
// window shows, and a sandbox or a setup of it. An agreement for one
// daemon is none for another.
func agreementKey(kind, remote, what string) string { return kind + "\x00" + remote + "\x00" + what }

// agreedTo reports whether the person agreed to a purpose in this run.
func (o *openers) agreedTo(kind, remote, what string) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.agreed[agreementKey(kind, remote, what)]
}

// agree records an agreement for the rest of this run.
func (o *openers) agree(kind, remote, what string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.agreed == nil {
		o.agreed = map[string]bool{}
	}
	o.agreed[agreementKey(kind, remote, what)] = true
}

// openPause is how long after a start the same thing is not started again.
const openPause = 3 * time.Second

// paced refuses a second start of the same thing right after the first.
func (o *openers) paced(key, what string) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.opened == nil {
		o.opened = map[string]time.Time{}
	}
	if last, ok := o.opened[key]; ok && time.Since(last) < o.pause {
		return ops.New(ops.CategoryConflict, what+" was started a moment ago").WithRemediation("wait a few seconds before the next one")
	}
	o.opened[key] = time.Now()
	return nil
}

// smith finds the `smith` command of this device and settles its
// invocation for a sandbox on the daemon the window shows. what says what
// the command is needed for, for the message when it is not there.
func (o *openers) smith(what, remote, sandbox string, words ...string) ([]string, error) {
	base, err := o.smithBase(what, remote)
	if err != nil {
		return nil, err
	}
	if !openName.MatchString(sandbox) {
		return nil, ops.New(ops.CategoryInvalidInput, "that name cannot be handed to a command")
	}
	return append(append(base, words...), sandbox), nil
}

// smithBase is the start of every `smith` invocation: the command of this
// device, the configuration file that names the local daemon when the
// application has one of its own, and the daemon the window shows.
func (o *openers) smithBase(what, remote string) ([]string, error) {
	path, err := o.look("smith")
	if err != nil {
		if e, ok := ops.As(err); ok {
			// Found, and not to be trusted: said as that.
			return nil, e
		}
		return nil, ops.New(ops.CategoryPrecondition, "the `smith` command was not found on this device, and it is what "+what).
			WithRemediation("install the smith client on this device, or make sure it is on the PATH the application runs with")
	}
	config := ""
	if remote == "" {
		// The configuration file names the local daemon; a remote is
		// named by the registry of the device.
		config = o.config
	}
	argv, err := smithCommand(path, config, remote, "x")
	if err != nil {
		return nil, err
	}
	return argv[:len(argv)-1], nil
}

// findProgram finds a program of the device: beside this application's own
// binary, where the `smith` of the same installation is, then where the
// person's commands are. A program that another user of the device could
// have put there or can change is not started: the file and its directory
// have to belong to the person or to the system, and so does every
// directory above it, with nobody else able to write to them
// (trustedProgram).
func findProgram(name string) (string, error) {
	var found string
	if self, err := os.Executable(); err == nil {
		if path, err := exec.LookPath(filepath.Join(filepath.Dir(self), name)); err == nil {
			found = path
		}
	}
	if found == "" {
		path, err := client.FindLoginProgram(name)
		if err != nil {
			return "", err
		}
		found = path
	}
	if err := trustedProgram(found); err != nil {
		return "", err
	}
	return found, nil
}

func startDetached(argv []string) error {
	// The program and every argument are settled by terminalCommand and
	// smithCommand, from names that were checked.
	cmd := exec.Command(argv[0], argv[1:]...)
	if err := cmd.Start(); err != nil {
		return err
	}
	// The program is the person's from here on; it is only waited for so
	// that it does not stay behind as a zombie.
	go func() { _ = cmd.Wait() }()
	return nil
}

// runGrace is how long a command that ended, or was stopped, is waited for
// while something it started still holds its output open.
const runGrace = 3 * time.Second

// runToEnd runs a command to its end and returns what it printed. The end
// is the command's own: a program it started that keeps the output open
// (an editor a wrapper leaves running) is not waited for beyond a moment.
// A command that did not end in its time is reported as that, whatever
// the kill that ended it is called.
func runToEnd(ctx context.Context, argv []string) (string, error) {
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	out := &tail{}
	cmd.Stdout, cmd.Stderr = out, out
	// A command that runs out of its time is asked to end, so that it ends
	// what it started (the ssh and sftp of a copy) and cleans up after
	// itself; it is killed only when it does not, after the grace.
	cmd.Cancel = func() error { return interrupt(cmd.Process) }
	cmd.WaitDelay = runGrace
	err := cmd.Run()
	if ctx.Err() != nil {
		return out.String(), ctx.Err()
	}
	if errors.Is(err, exec.ErrWaitDelay) {
		// The command itself ended well; only its output stayed open.
		err = nil
	}
	return out.String(), err
}

// head keeps the beginning of what a command prints, up to a limit, and
// notes that there was more.
type head struct {
	mu    sync.Mutex
	buf   []byte
	limit int
	more  bool
}

func (h *head) Write(p []byte) (int, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if room := h.limit - len(h.buf); len(p) > room {
		h.more = true
		h.buf = append(h.buf, p[:max(room, 0)]...)
	} else {
		h.buf = append(h.buf, p...)
	}
	return len(p), nil
}

// runWhole is runToEnd for output that has to be whole: it returns what
// the command printed from its first byte, at most limit bytes, and says
// when the command printed more than that.
func runWhole(ctx context.Context, argv []string, limit int) (string, bool, error) {
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	out := &head{limit: limit}
	cmd.Stdout, cmd.Stderr = out, out
	cmd.Cancel = func() error { return interrupt(cmd.Process) }
	cmd.WaitDelay = runGrace
	err := cmd.Run()
	out.mu.Lock()
	text, more := string(out.buf), out.more
	out.mu.Unlock()
	if ctx.Err() != nil {
		return text, more, ctx.Err()
	}
	if errors.Is(err, exec.ErrWaitDelay) {
		err = nil
	}
	return text, more, err
}

// all runs a command for output that has to be whole. Without a way to
// tell that there was more, nothing counts as whole.
func (o *openers) all(ctx context.Context, argv []string, limit int) (string, bool, error) {
	if o.whole == nil {
		return "", true, nil
	}
	return o.whole(ctx, argv, limit)
}

// openName is what a sandbox or a remote may be called to become an
// argument of a command.
var openName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)

// smithCommand is the `smith` invocation for a sandbox on the daemon the
// window shows: the words of the command, which are this package's own,
// and then the sandbox. The daemon is named in it, so that the command
// acts on the same one whatever the device's own choice is when it runs,
// and with config the configuration file that names the local daemon.
// The sandbox and the remote are the only words that come from outside,
// and each has to be a plain name.
func smithCommand(smith, config, remote, sandbox string, words ...string) ([]string, error) {
	where := "local"
	if remote != "" {
		where = remote
	}
	if !openName.MatchString(where) || !openName.MatchString(sandbox) {
		return nil, ops.New(ops.CategoryInvalidInput, "that name cannot be handed to a command")
	}
	argv := []string{smith}
	if config != "" {
		argv = append(argv, "--config", config)
	}
	argv = append(append(argv, "--remote", where), words...)
	return append(argv, sandbox), nil
}

// terminals are the terminal emulators the application knows how to start
// a command in, in the order they are looked for, each with what goes
// before the command.
var terminals = []struct {
	program string
	before  []string
}{
	{"ghostty", []string{"-e"}},
	{"kitty", nil},
	{"alacritty", []string{"-e"}},
	{"foot", nil},
	{"wezterm", []string{"start", "--"}},
	{"ptyxis", []string{"--"}},
	{"kgx", []string{"-e"}},
	{"gnome-terminal", []string{"--"}},
	{"konsole", []string{"-e"}},
	{"xfce4-terminal", []string{"-x"}},
	{"x-terminal-emulator", []string{"-e"}},
	{"xterm", []string{"-e"}},
}

// terminalCommand wraps a command so that it runs in the person's terminal
// emulator, and names the emulator. The person's own choice comes first:
// the launcher of the desktop (xdg-terminal-exec), then TERMINAL, then the
// first emulator that is installed.
func (o *openers) terminalCommand(command []string) (argv []string, name string, err error) {
	switch hostOS() {
	case "darwin":
		// Terminal runs a line of the shell; every word of it is quoted
		// for the shell, and the line for AppleScript.
		words := make([]string, len(command))
		for i, w := range command {
			words[i] = "'" + strings.ReplaceAll(w, "'", `'\''`) + "'"
		}
		line := strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(strings.Join(words, " "))
		return []string{"/usr/bin/osascript", "-e", `tell application "Terminal" to do script "` + line + `"`, "-e", `tell application "Terminal" to activate`}, "Terminal", nil
	case "windows":
		wt, err := o.look("wt.exe")
		if err != nil {
			return nil, "", ops.New(ops.CategoryUnsupported, "Windows Terminal (wt.exe) was not found, and it is the terminal this application starts on Windows").
				WithRemediation("run the command in a terminal yourself: " + strings.Join(command, " "))
		}
		return append([]string{wt}, command...), "Windows Terminal", nil
	}
	// An emulator that is there and is not started, because others can
	// change it, is said as that, not as an emulator that is missing.
	var refused error
	find := func(name string) (string, bool) {
		path, err := o.look(name)
		if err == nil {
			return path, true
		}
		if e, ok := ops.As(err); ok && refused == nil {
			refused = e
		}
		return "", false
	}
	if path, ok := find("xdg-terminal-exec"); ok {
		return append([]string{path}, command...), "your default terminal", nil
	}
	if own := strings.TrimSpace(o.env("TERMINAL")); own != "" && !strings.ContainsAny(own, " \t") {
		if path, ok := find(own); ok {
			// An emulator the table knows gets what it wants before the
			// command; any other the usual -e.
			before := []string{"-e"}
			for _, t := range terminals {
				if t.program == filepath.Base(path) {
					before = t.before
				}
			}
			return append(append([]string{path}, before...), command...), filepath.Base(path), nil
		}
	}
	for _, t := range terminals {
		if path, ok := find(t.program); ok {
			return append(append([]string{path}, t.before...), command...), t.program, nil
		}
	}
	if refused != nil {
		return nil, "", refused
	}
	return nil, "", ops.New(ops.CategoryPrecondition, "no terminal emulator this application knows was found on this device").
		WithRemediation("set TERMINAL to yours, or run the command in a terminal yourself: " + strings.Join(command, " "))
}

// plainWord is a word every terminal emulator hands on as it is, whether
// it starts its command itself or has a shell read it as one line.
var plainWord = regexp.MustCompile(`^[A-Za-z0-9._/@+,:=-]+$`)

// shellWord quotes a word for a line of the shell.
func shellWord(w string) string { return "'" + strings.ReplaceAll(w, "'", `'\''`) + "'" }

// scriptPrefix names the private directories of the scripts a terminal
// is started with; scriptMax is how long one that never ran is kept.
const (
	scriptPrefix = "smith-desktop-run-"
	scriptMax    = 10 * time.Minute
	// scriptsMax bounds the scripts that wait for their terminal.
	scriptsMax = 16
)

// terminalFor wraps a command so that it runs in the person's terminal
// emulator, in a folder when one is named, and names the emulator.
//
// Emulators differ in how they take a command: some start it as it is,
// some join its words into a line and have a shell read it. A word that is
// not plain (a folder with a space or a quote in its name) would be read
// by that shell as something else, so such a command never travels as
// arguments: it is written into a script in a private directory, with
// every word quoted by this package, and the emulator is handed the shell
// and the script's path, two plain words. The script removes itself when
// it runs. On macOS the line Terminal runs is quoted here as well.
func (o *openers) terminalFor(dir string, command []string) (argv []string, name string, err error) {
	if err := terminalPossible(dir, command); err != nil {
		return nil, "", err
	}
	switch {
	case plainCommand(dir, command):
		return o.terminalCommand(command)
	case hostOS() == "darwin":
		if dir != "" {
			command = inFolder(dir, command)
		}
		return o.terminalCommand(command)
	}
	// The emulator is settled first: no script is written for a start
	// that cannot happen.
	if _, _, err := o.terminalCommand([]string{"x"}); err != nil {
		return nil, "", err
	}
	script, err := o.script(dir, command)
	if err != nil {
		return nil, "", err
	}
	// The shell reads the script: it needs no permission to be run as a
	// program, which a runtime directory may not give, and its path is an
	// argument of the shell, whatever it begins with.
	return o.terminalCommand([]string{"/bin/sh", script})
}

// plainCommand reports whether a command reaches a terminal as it is: no
// folder to enter, and every word plain.
func plainCommand(dir string, command []string) bool {
	plain := dir == ""
	for _, w := range command {
		plain = plain && plainWord.MatchString(w)
	}
	return plain
}

// terminalPossible says, before anybody is asked and without writing
// anything, whether this application can start a command in a terminal:
// on Windows only a command of plain words, without a folder.
func terminalPossible(dir string, command []string) error {
	if hostOS() == "windows" && !plainCommand(dir, command) {
		return ops.New(ops.CategoryUnsupported, "this command is not started in a terminal by the application on Windows yet").
			WithRemediation("run it in a terminal yourself: " + strings.Join(command, " "))
	}
	return nil
}

// script writes the script a terminal is started with and returns its
// path. Scripts live in a run directory of the application's own
// (client.RunDir), never in a directory shared with anything else; one
// whose terminal never ran it is removed from there by the next start.
func (o *openers) script(dir string, command []string) (string, error) {
	if o.runDir == nil {
		return "", ops.New(ops.CategoryUnsupported, "this build of the application has no place to keep a script for the terminal").
			WithRemediation("run the command in a terminal yourself: " + strings.Join(command, " "))
	}
	base, err := o.runDir("scripts")
	if err != nil {
		return "", err
	}
	client.SweepRunDir("scripts", scriptPrefix, scriptMax)
	// What a page could start in a loop is bounded: a script lasts until
	// its terminal reads it, or until a later start sweeps it away.
	if client.CountRunDir("scripts", scriptPrefix) >= scriptsMax {
		return "", ops.Newf(ops.CategoryConflict, "%d terminals were started in the last minutes and have not read their scripts", scriptsMax).
			WithRemediation("wait a few minutes before the next one")
	}
	private, err := os.MkdirTemp(base, scriptPrefix)
	if err != nil {
		return "", ops.Wrap(ops.CategoryBackend, err, "the script for the terminal could not be written")
	}
	path := filepath.Join(private, "run")
	if !filepath.IsAbs(path) || !plainWord.MatchString(path) {
		_ = os.RemoveAll(private)
		return "", ops.New(ops.CategoryPrecondition, "the directory this application keeps its run files in has a name a terminal cannot be handed: "+base).
			WithRemediation("run the command in a terminal yourself: " + strings.Join(command, " "))
	}
	words := make([]string, len(command))
	for i, w := range command {
		words[i] = shellWord(w)
	}
	body := "# Written by smith-desktop for one start of a terminal; read by /bin/sh.\nrm -rf -- " + shellWord(private) + "\n" + folderLine
	if dir != "" {
		body += "cd -- " + shellWord(dir) + " || exit 1\n"
	}
	body += "exec " + strings.Join(words, " ") + "\n"
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		_ = os.RemoveAll(private)
		return "", ops.Wrap(ops.CategoryBackend, err, "the script for the terminal could not be written")
	}
	return path, nil
}

// folderLine takes out of the environment what would make the command
// act on another project than the folder's own.
const folderLine = "unset SMITH_PROJECT\n"

// openTimeout bounds `smith code`, which writes the managed SSH
// configuration and hands over to VS Code.
const openTimeout = 90 * time.Second

// open starts the person's terminal on a sandbox, or VS Code on its
// workspace.
func (a *Actions) open(ctx context.Context, s *client.Session, rep *eventReporter, remote string, req ActionRequest, res *ActionResult) error {
	o := a.openers
	if o == nil {
		return ops.New(ops.CategoryUnsupported, "this build of the application starts no program of the device")
	}
	d, err := client.InspectSandbox(ctx, s, req.Sandbox, false)
	if err != nil {
		return err
	}
	name := d.Sandbox.Name
	if !strings.EqualFold(d.Sandbox.ObservedRuntimeState, "RUNNING") {
		return ops.Newf(ops.CategoryPrecondition, "%s is not running", name).WithRemediation("start it first")
	}
	var argv, terminal []string
	var q Confirmation
	var running, done string
	// A terminal is asked about once per sandbox in a run of the
	// application; VS Code every time, since what it opens (the workspace,
	// which an agent writes) may have changed since the last answer.
	once := false
	switch req.Kind {
	case ActionTerminal:
		// The attach never starts or unpauses anything: bringing a sandbox
		// up is an action of its own.
		command, err := o.smith("goes into a sandbox", remote, name, "attach", "--no-resume")
		if err != nil {
			return err
		}
		// The emulator is named for the question; what it is started with
		// is settled after the answer, so that nothing is written for a
		// start that is refused.
		if err := terminalPossible("", command); err != nil {
			return err
		}
		var emulator string
		if _, emulator, err = o.terminalCommand(command); err != nil {
			return err
		}
		terminal = command
		once = true
		q = Confirmation{
			Title: "Open a terminal on " + name + "?",
			Message: "On this device: `" + strings.Join(command, " ") + "` is started in " + emulator + ". It attaches to the terminal of the agent in the sandbox " +
				name + " (" + d.Sandbox.ID + ") on " + whereOf(remote) + ", over SSH with the key of this device. What the sandbox prints reaches your terminal as it is. " +
				"Before it attaches, the command publishes every agent setup of this device that is in sync mode and whose files changed, as `smith attach` always does. " +
				"You are asked once for this sandbox: further terminals on it open without a question until the application is closed.",
			Accept: "Open the terminal",
		}
		running, done = "opening a terminal on "+name, "opened a terminal on "+name+" in "+emulator
	case ActionEditor:
		var err error
		if argv, err = o.smith("goes into a sandbox", remote, name, "--non-interactive", "code"); err != nil {
			return err
		}
		q = Confirmation{
			Title: "Open " + name + " in VS Code?",
			Message: "On this device: `" + strings.Join(argv, " ") + "` writes the managed SSH configuration (~/.ssh/smith.conf) and starts VS Code on the workspace of the sandbox " +
				name + " (" + d.Sandbox.ID + ") on " + whereOf(remote) + " through Remote-SSH. VS Code installs its server inside the sandbox, reads what the workspace holds, which the agent writes, and by default forwards ports the sandbox listens on to this device.",
			Accept: "Open VS Code",
		}
		running, done = "opening "+name+" in VS Code", "opened "+name+" in VS Code"
	default:
		return ops.New(ops.CategoryInvalidInput, "unknown action "+req.Kind)
	}
	key := agreementKey(req.Kind, remote, d.Sandbox.ID)
	if !once || !o.agreedTo(req.Kind, remote, d.Sandbox.ID) {
		s.Release()
		ok, err := ask(a.confirm, q)
		if err != nil {
			return err
		}
		if !ok {
			res.Cancelled = true
			return nil
		}
		if once {
			o.agree(req.Kind, remote, d.Sandbox.ID)
		}
	}
	// The name is checked against the sandbox the agreement is about on
	// every start, asked or not.
	if err := sameSandbox(ctx, s, name, d.Sandbox.ID); err != nil {
		return err
	}
	if err := o.paced(key, strings.TrimPrefix(running, "opening ")); err != nil {
		return err
	}
	if req.Kind == ActionTerminal {
		if argv, _, err = o.terminalFor("", terminal); err != nil {
			return err
		}
	}
	t := rep.Begin(running)
	if req.Kind == ActionTerminal {
		if err := o.start(argv); err != nil {
			t.End(client.StatusFailed, "")
			return ops.Wrap(ops.CategoryBackend, err, "the terminal did not start")
		}
	} else {
		rctx, cancel := context.WithTimeout(ctx, openTimeout)
		out, err := o.run(rctx, argv)
		cancel()
		if err != nil {
			t.End(client.StatusFailed, "")
			return commandProblem("smith code "+name, out, err)
		}
	}
	t.End(client.StatusOK, done)
	res.Message = done
	return nil
}

// commandProblem says why a `smith` command the application ran failed,
// with the end of what it printed: that is where it names what is missing
// or refused.
func commandProblem(command, out string, err error) error {
	if errors.Is(err, context.DeadlineExceeded) {
		return ops.Newf(ops.CategoryBackend, "`%s` did not finish in time", command).WithRemediation("run it in a terminal to see what it waits for")
	}
	lines := strings.Split(strings.TrimSpace(redact.Secrets(out)), "\n")
	if len(lines) > 4 {
		lines = lines[len(lines)-4:]
	}
	said := strings.TrimSpace(strings.Join(lines, " / "))
	if len(said) > 400 {
		said = said[len(said)-400:]
	}
	if said == "" {
		said = err.Error()
	}
	return ops.Newf(ops.CategoryBackend, "`%s` failed: %s", command, said).WithRemediation("run it in a terminal to see all of it")
}
