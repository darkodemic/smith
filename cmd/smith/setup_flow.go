package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/darkodemic/smith/internal/cliout/prompt"
	"github.com/darkodemic/smith/internal/cliout/ui"
	"github.com/darkodemic/smith/internal/control"
	"github.com/darkodemic/smith/internal/controlapi"
	"github.com/darkodemic/smith/internal/doctor"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/setup"
)

// The orchestrated setup (ADR-0018 D9). The host step has to run as root;
// the client step and the image build have to run as the operator: the key
// and ~/.ssh/config belong to the operator, the passphrase prompt and the
// SSH agent live in the operator's session, and the image is built in the
// operator's own rootless daemon (ADR-0017 D5). So root cannot continue
// with the client, but the operator can ask for root once: `smith install`
// runs as the operator and calls sudo only for the host step.

// setupPhase names one part of the orchestrated setup.
type setupPhase string

const (
	phaseHost   setupPhase = "host"
	phaseClient setupPhase = "client"
	phaseImage  setupPhase = "image"
)

// allPhases is the fixed order of the chain; doctor always closes it.
var allPhases = []setupPhase{phaseHost, phaseClient, phaseImage}

// phaseSet is the selection of --only; nil means every phase.
type phaseSet map[setupPhase]bool

func (s phaseSet) has(p setupPhase) bool { return s == nil || s[p] }

// only reports whether the selection is exactly the one phase p.
func (s phaseSet) only(p setupPhase) bool { return len(s) == 1 && s[p] }

// parsePhases reads --only (repeatable and comma separated) together with
// the older --client, which means --only client. Nothing selected means the
// whole chain.
func parsePhases(values []string, client bool) (phaseSet, error) {
	if len(values) == 0 && !client {
		return nil, nil
	}
	set := phaseSet{}
	if client {
		set[phaseClient] = true
	}
	for _, v := range values {
		for _, part := range strings.Split(v, ",") {
			part = strings.ToLower(strings.TrimSpace(part))
			switch setupPhase(part) {
			case phaseHost, phaseClient, phaseImage:
				set[setupPhase(part)] = true
			case "":
			default:
				return nil, ops.Newf(ops.CategoryInvalidInput, "--only accepts host, client and image, got %q", part)
			}
		}
	}
	if len(set) == 0 {
		return nil, ops.New(ops.CategoryInvalidInput, "--only needs at least one of host, client and image")
	}
	return set, nil
}

// remainingAfter lists the selected phases that come after p, in order.
func (s phaseSet) remainingAfter(p setupPhase) []setupPhase {
	var out []setupPhase
	seen := false
	for _, q := range allPhases {
		if q == p {
			seen = true
			continue
		}
		if seen && s.has(q) {
			out = append(out, q)
		}
	}
	return out
}

func joinPhases(ps []setupPhase) string {
	parts := make([]string, len(ps))
	for i, p := range ps {
		parts[i] = string(p)
	}
	return strings.Join(parts, ",")
}

// orchestrated reports whether this invocation runs the chained setup. Any
// flag that asks for a specific, non-interactive result keeps today's
// behaviour, so scripts and automation see no change: the chain needs the
// operator (never root) at a terminal, and no --json, --diff,
// --non-interactive, --apply or explicit --plan.
func orchestrated(f setupFlags, jsonOut bool, euid int, terminal bool) bool {
	return euid != 0 && terminal && !jsonOut && !f.diff && !f.nonInteractive && !f.apply && !f.planExplicit
}

// reapplyAllowed checks the flags --reapply (ADR-0018 §11) can run with: it
// is the orchestrated install with the host phase and without answer flags,
// since the answers are the reviewed plan's.
func reapplyAllowed(f setupFlags, orch bool, phases phaseSet) error {
	if !orch {
		return ops.New(ops.CategoryInvalidInput, "--reapply runs the orchestrated install, which needs the operator (not root) at a terminal and no --json, --diff, --non-interactive, --apply or --plan").
			WithRemediation("for automation use `sudo smith install --apply --approved HASH` with the hash of the reviewed plan")
	}
	if !phases.has(phaseHost) {
		return ops.New(ops.CategoryInvalidInput, "--reapply repeats the reviewed plan, which is the host phase; --only has to include host").
			WithRemediation("drop --reapply, or use `smith install --reapply --only host,...`")
	}
	if f.remoteAccess != "" || f.iface != "" || f.gatewayHost != "" || f.herdr != "" || f.adapters != "" {
		return ops.New(ops.CategoryInvalidInput, "--reapply takes the answers from the reviewed plan; it excludes --remote-access, --interface, --gateway-host, --herdr and --adapters").
			WithRemediation("drop the answer flags, or run `smith install` with them to review a new plan")
	}
	return nil
}

// reapplyUnchanged refuses a --reapply whose plan is not the reviewed one.
// The hash is the authority; the sections only name what moved, so the
// operator knows what the review they are sent to will show.
func reapplyUnchanged(saved *reviewedPlan, plan *setup.Plan) error {
	if saved.Hash == plan.Hash() {
		return nil
	}
	msg := "the plan changed since it was reviewed, so --reapply cannot repeat it"
	if changed := setup.ChangedSections(saved.Sections, plan.Sections()); len(changed) > 0 {
		msg += ": " + strings.Join(changed, " and ") + " changed"
	}
	return ops.New(ops.CategoryPrecondition, msg).
		WithRemediation("run `smith install` without --reapply, review the new plan and approve it")
}

// setupEnv holds the side effects of the orchestrated setup. Tests replace
// it; nil fields fall back to the real implementations.
type setupEnv struct {
	euid     func() int
	terminal func() bool
	self     func() (string, error)
	hostname func() (string, error)
	lookPath func(string) (string, error)
	// runTerminal runs a child that reads the terminal (sudo for its
	// password, sg for the rest of the chain) in dir. Its output goes to
	// out, or straight to the terminal when out is nil.
	runTerminal func(ctx context.Context, argv []string, dir string, out io.Writer) error
	// runBuild runs smith-imagebuild in dir with its output going to out.
	runBuild func(ctx context.Context, argv []string, dir string, out io.Writer) error
	// runOutput runs smith-imagebuild in dir and returns what it printed
	// on stdout; its stderr goes to errOut.
	runOutput func(ctx context.Context, argv []string, dir string, errOut io.Writer) ([]byte, error)
	// builder probes the operator's rootless daemon, like doctor's
	// image-builder row.
	builder func(ctx context.Context) (doctor.BuilderDaemon, error)
	// dial checks that the control socket accepts this process and that
	// smithd has finished starting up: until its sandboxes are reconciled a
	// ping answers with Starting set (an older daemon refuses it with
	// control.CodeStartingUp instead), and dial reports both the same way.
	dial func(ctx context.Context) error
	// importImage moves ref from the operator's daemon at endpoint into the
	// runtime daemon.
	importImage func(ctx context.Context, ref, endpoint string) error
	// doctor runs the doctor checks and prints them.
	doctor func(ctx context.Context, statePath string) error
	// waitTimeout bounds the wait for smithd after the host step.
	waitTimeout, pollInterval time.Duration
	// readyTimeout bounds the wait once smithd answers but is still
	// reconciling; after a reboot that waits for every sandbox's relay.
	readyTimeout time.Duration
}

// env returns the effective setup environment.
func (a *app) env() *setupEnv {
	e := setupEnv{}
	if a.setupEnv != nil {
		e = *a.setupEnv
	}
	if e.euid == nil {
		e.euid = os.Geteuid
	}
	if e.terminal == nil {
		e.terminal = interactiveTerminal
	}
	if e.self == nil {
		e.self = os.Executable
	}
	if e.hostname == nil {
		e.hostname = os.Hostname
	}
	if e.lookPath == nil {
		e.lookPath = exec.LookPath
	}
	if e.runTerminal == nil {
		e.runTerminal = func(ctx context.Context, argv []string, dir string, out io.Writer) error {
			c := exec.CommandContext(ctx, argv[0], argv[1:]...)
			c.Dir = dir
			c.Stdin = os.Stdin
			c.Stdout, c.Stderr = a.terminalStreams()
			if out != nil {
				c.Stdout, c.Stderr = out, out
			}
			return c.Run()
		}
	}
	if e.runBuild == nil {
		e.runBuild = func(ctx context.Context, argv []string, dir string, out io.Writer) error {
			c := exec.CommandContext(ctx, argv[0], argv[1:]...)
			c.Dir = dir
			c.Stdout, c.Stderr = out, out
			return c.Run()
		}
	}
	if e.runOutput == nil {
		e.runOutput = func(ctx context.Context, argv []string, dir string, errOut io.Writer) ([]byte, error) {
			c := exec.CommandContext(ctx, argv[0], argv[1:]...)
			c.Dir = dir
			c.Stderr = errOut
			return c.Output()
		}
	}
	if e.builder == nil {
		e.builder = imageBuilder
	}
	if e.dial == nil {
		e.dial = func(ctx context.Context) error {
			cl, err := a.connect(ctx)
			if err != nil {
				return err
			}
			defer cl.close()
			var res controlapi.PingResult
			if err := cl.call(ctx, controlapi.MethodPing, nil, &res, nil, 10*time.Second); err != nil {
				return err
			}
			return startingUp(res)
		}
	}
	if e.importImage == nil {
		e.importImage = a.importFromDocker
	}
	if e.doctor == nil {
		e.doctor = func(ctx context.Context, statePath string) error { return a.runDoctor(ctx, statePath, "", false) }
	}
	if e.waitTimeout <= 0 {
		e.waitTimeout = 60 * time.Second
	}
	if e.pollInterval <= 0 {
		e.pollInterval = 500 * time.Millisecond
	}
	if e.readyTimeout <= 0 {
		e.readyTimeout = 5 * time.Minute
	}
	return &e
}

// prompter returns the one terminal prompter of this invocation. Every
// question reads through the same buffered reader, so an answer typed ahead
// is never swallowed by a reader that is thrown away.
func (a *app) prompter(stdin io.Reader) *prompt.Prompter {
	if a.prompt == nil || a.promptIn != stdin {
		a.prompt = prompt.New(a.out(), stdin, prompt.Options{})
		a.promptIn = stdin
	}
	return a.prompt
}

// errSetupStopped ends the chain on the operator's own decision; the command
// still succeeds, the next command has been printed.
var errSetupStopped = errors.New("setup stopped by the operator")

// chainText names the phases one run of the chain goes through, for its
// header: "host, client, image, then doctor".
func chainText(s phaseSet) string {
	var parts []string
	for _, p := range allPhases {
		if s.has(p) {
			parts = append(parts, string(p))
		}
	}
	return strings.Join(parts, ", ") + ", then doctor"
}

// closeChain ends every run of the chain: doctor, then what to do next.
// later holds the commands a skipped phase left for the operator.
func (a *app) closeChain(ctx context.Context, f setupFlags, later []ui.NextItem) error {
	a.out().Section("Doctor", "checking the host")
	if err := a.env().doctor(ctx, f.statePath); err != nil {
		return err
	}
	a.next(append(later, ui.NextItem{Command: "smith up", What: "in a project folder: create, start and attach a sandbox"})...)
	return nil
}

// resumeHint is the command that continues the chain from phase p.
func resumeHint(s phaseSet, p setupPhase) string {
	rest := append([]setupPhase{p}, s.remainingAfter(p)...)
	return "smith install --only " + joinPhases(rest)
}

// sudoApplyArgv is the root step the operator approves: this very binary
// (sudo's secure_path would otherwise pick whatever smith is installed),
// the reviewed hash, and the two paths the saved plan does not carry.
func sudoApplyArgv(self, hash string, f setupFlags, configPath string) []string {
	argv := []string{"sudo", self, "install", "--apply", "--approved", hash}
	if f.configExplicit {
		argv = append(argv, "--config", configPath)
	}
	if f.statePath != "" && f.statePath != setup.DefaultStatePath {
		argv = append(argv, "--state", f.statePath)
	}
	return argv
}

// continueArgv is the rest of the chain, run again through `sg` when this
// process cannot see the smith-control group setup just added it to.
func continueArgv(self string, rest []setupPhase, f setupFlags, configPath string) []string {
	argv := []string{self, "install", "--only", joinPhases(rest)}
	if f.configExplicit {
		argv = append(argv, "--config", configPath)
	}
	if f.statePath != "" && f.statePath != setup.DefaultStatePath {
		argv = append(argv, "--state", f.statePath)
	}
	if f.lockPath != "" {
		argv = append(argv, "--lock", f.lockPath)
	}
	if f.allowUnpinned {
		argv = append(argv, "--allow-unpinned-helpers")
	}
	if f.device != "" {
		argv = append(argv, "--device", f.device)
	}
	if f.registerKey != "" {
		argv = append(argv, "--register-key", f.registerKey)
	}
	if f.shellCompletion != "" {
		argv = append(argv, "--shell-completion", f.shellCompletion)
	}
	return argv
}

// quoteAll renders argv as one shell word list for `sg GROUP -c`, quoting
// every word so that no path can be read as shell syntax.
func quoteAll(argv []string) string {
	parts := make([]string, len(argv))
	for i, a := range argv {
		parts[i] = "'" + strings.ReplaceAll(a, "'", `'\''`) + "'"
	}
	return strings.Join(parts, " ")
}

// controlGroup is the group setup adds the operator to; the control socket
// accepts its members (internal/setup, plan.go).
const controlGroup = "smith-control"

// hostPhase offers to apply the reviewed plan through sudo and waits for
// smithd afterwards. It returns errSetupStopped when the operator declines
// or the chain continues in another process.
func (a *app) hostPhase(ctx context.Context, f setupFlags, phases phaseSet, plan *setup.Plan, previous *setup.State, saveErr error, stdin io.Reader) error {
	env := a.env()
	u := a.out()
	if len(plan.Blockers) > 0 {
		return ops.New(ops.CategoryPrecondition, "the plan has blockers (listed above), so it cannot be applied").
			WithRemediation("fix them and run `smith install` again")
	}
	if previous != nil && !previous.Partial && previous.PlanHash == plan.Hash() {
		// The plan names the binaries by path, so a rebuilt smithd leaves the
		// hash alone; only the files themselves say whether the host is
		// really up to date.
		stale := staleCopies(plan)
		drifted := driftedFiles(plan)
		applied := previous.UpdatedAt.Local().Format("2006-01-02 15:04")
		if len(stale) == 0 && len(drifted) == 0 {
			u.Info("the host already matches this plan (applied " + applied + "), the installed binaries are these and the rendered files are in place; nothing to apply")
			return nil
		}
		if len(stale) > 0 {
			u.Note("this plan was applied " + applied + ", but the installed copies differ from this build: " + strings.Join(stale, ", "))
		}
		if len(drifted) > 0 {
			u.Note("this plan was applied " + applied + ", but these files no longer hold what it wrote: " + strings.Join(drifted, ", "))
		}
	}
	self, err := env.self()
	if err != nil {
		return ops.Wrap(ops.CategoryInternal, err, "cannot locate this smith binary")
	}
	argv := sudoApplyArgv(self, plan.Hash(), f, a.configPath)
	rest := phases.remainingAfter(phaseHost)
	next := ui.NextItem{Command: "smith doctor", What: "then check the host"}
	if len(rest) > 0 {
		next = ui.NextItem{Command: "smith install --only " + joinPhases(rest), What: "then continue the setup"}
	}
	if saveErr != nil {
		return ops.New(ops.CategoryPrecondition, "the reviewed plan could not be saved, so the root step cannot read its answers").
			WithRemediation("apply it by hand with the answer flags: " + strings.Join(argv, " ") + " --remote-access ..., then run " + next.Command)
	}
	// --reapply is the approval: the plan is the reviewed one, unchanged,
	// and sudo's password prompt is the second step. The command still
	// shows, so the operator sees what the password is for.
	if f.reapply {
		u.Info("running " + strings.Join(argv, " "))
	} else {
		ok, err := a.prompter(stdin).Confirm("Apply this plan now? It runs: "+strings.Join(argv, " "), false)
		if err != nil {
			return err
		}
		if !ok {
			u.Instruction("not applied; apply it later as root", strings.Join(argv, " "))
			a.next(next)
			return errSetupStopped
		}
	}
	// sudo asks for the password on the terminal itself, so nothing is
	// animated while it waits for it. The root step then sends its steps
	// as events, and they render here as this command's own; only what
	// sudo or a package manager prints by itself shows behind the gutter.
	// The shown command stays the one to type by hand, without the flag.
	u.Stop()
	started := time.Now()
	out := a.eventChildWriter()
	err = env.runTerminal(ctx, append(append([]string(nil), argv...), uiEventsFlag), "", out)
	out.Close(err != nil)
	if err != nil {
		msg := "the root step failed: " + strings.Join(argv, " ")
		fix := "fix the cause shown above and run `smith install` again; the plan repairs a partial install"
		if out.errored() {
			// The root step explained itself above; its exit status adds
			// nothing to that.
			return ops.New(ops.CategoryBackend, msg).WithRemediation(fix)
		}
		// It did not get that far (sudo refused, the binary did not start):
		// the exit status is all there is.
		return ops.Wrap(ops.CategoryBackend, err, msg).WithRemediation(fix)
	}
	u.Step(ui.OK, "root step applied", ui.Elapsed(time.Since(started)))
	// The first apply writes the system configuration; a fallback path
	// chosen before it existed is replaced by the real one.
	if !f.configExplicit {
		a.configPath = defaultConfigPath()
	}
	if len(rest) == 0 {
		return nil
	}
	return a.waitForDaemon(ctx, f, rest, stdin)
}

// startingUp turns a ping answered during the daemon's start-up into the
// refusal every other call would get, so that waitForDaemon keeps waiting
// for the reconcile to end instead of letting the client phase run into it.
func startingUp(res controlapi.PingResult) error {
	if !res.Starting {
		return nil
	}
	return ops.New(ops.CategoryPrecondition, "smithd is starting up and still reconciling sandboxes").WithCode(control.CodeStartingUp).
		WithRemediation("retry in a moment; `smith info` answers already and confirms the daemon is up")
}

// waitForDaemon waits, bounded, until the control socket accepts this
// process and smithd has finished starting up. smithd binds the socket
// before it reconciles its sandboxes and refuses calls until then, so a
// socket that merely accepts is not enough for the phases that follow.
// A socket that refuses this process means the operator was just added to
// smith-control and this process still runs with the old groups: the rest
// of the chain then continues through `sg smith-control`, which reads the
// new membership, or the operator is told how to continue by hand.
func (a *app) waitForDaemon(ctx context.Context, f setupFlags, rest []setupPhase, stdin io.Reader) error {
	env := a.env()
	deadline := time.Now().Add(env.waitTimeout)
	reconciling := false
	t := a.out().Begin("waiting for smithd to accept connections")
	var last error
	for {
		last = env.dial(ctx)
		if last == nil {
			t.Done("smithd is ready")
			return nil
		}
		if ops.CategoryOf(last) == ops.CategoryUnauthorized {
			t.Discard()
			return a.continueInGroup(ctx, f, rest, stdin)
		}
		if ops.CodeOf(last) == control.CodeStartingUp && !reconciling {
			reconciling = true
			deadline = time.Now().Add(env.readyTimeout)
			t.Update("waiting for smithd to finish reconciling sandboxes")
		}
		if time.Now().After(deadline) {
			if reconciling {
				return t.End(ops.Wrap(ops.CategoryPrecondition, last, "smithd was still reconciling sandboxes "+env.readyTimeout.String()+" after it started answering").
					WithRemediation("check `journalctl -u smithd.service`, then continue with `smith install --only "+joinPhases(rest)+"`"), "")
			}
			return t.End(ops.Wrap(ops.CategoryPrecondition, last, "smithd did not accept connections within "+env.waitTimeout.String()+" after the root step").
				WithRemediation("check `systemctl status smithd.service`, then continue with `smith install --only "+joinPhases(rest)+"`"), "")
		}
		select {
		case <-ctx.Done():
			return t.End(ctx.Err(), "")
		case <-time.After(env.pollInterval):
		}
	}
}

func (a *app) continueInGroup(ctx context.Context, f setupFlags, rest []setupPhase, stdin io.Reader) error {
	env := a.env()
	u := a.out()
	resume := "smith install --only " + joinPhases(rest)
	manual := fmt.Sprintf("open a new login (or run `newgrp %s`) and run `%s`", controlGroup, resume)
	// Continuing by hand needs a shell with the new group first.
	later := func() {
		u.Instruction("open a new login, or start a shell with the new group", "newgrp "+controlGroup)
		a.next(ui.NextItem{Command: resume, What: "then continue the setup there"})
	}
	u.Note("you were added to the " + controlGroup + " group, which opens the control socket; this process still runs with your old groups")
	sg, err := env.lookPath("sg")
	if err != nil {
		later()
		return errSetupStopped
	}
	self, err := env.self()
	if err != nil {
		return ops.Wrap(ops.CategoryInternal, err, "cannot locate this smith binary")
	}
	inner := continueArgv(self, rest, f, a.configPath)
	ok, err := a.prompter(stdin).Confirm(fmt.Sprintf("Continue now through `sg %s` (no new login needed)?", controlGroup), true)
	if err != nil {
		return err
	}
	if !ok {
		later()
		return errSetupStopped
	}
	// The rest of the chain is a smith of its own, with its own steps and
	// questions, so it gets the terminal itself.
	u.Info("continuing in a new process under sg " + controlGroup)
	if err := env.runTerminal(ctx, []string{sg, controlGroup, "-c", quoteAll(inner)}, "", nil); err != nil {
		return ops.Wrap(ops.CategoryBackend, err, "the rest of the setup failed under sg "+controlGroup).
			WithRemediation(manual)
	}
	return errSetupStopped
}

// runChain runs the phases after the host step, then doctor. The host step
// itself runs inside runSetup, where the plan is built and shown.
func (a *app) runChain(ctx context.Context, f setupFlags, phases phaseSet, stdin io.Reader) error {
	u := a.out()
	var later []ui.NextItem
	if phases.has(phaseClient) {
		u.Section("Client", "SSH key, ~/.ssh/config Include and key registration")
		if err := a.setupClient(ctx, f, stdin); err != nil {
			return withResume(err, phases, phaseClient)
		}
	}
	if phases.has(phaseImage) {
		u.Section("Image", "runtime image on the runtime account's daemon")
		pending, err := a.imagePhase(ctx, f)
		if err != nil {
			return withResume(err, phases, phaseImage)
		}
		later = append(later, pending...)
	}
	return a.closeChain(ctx, f, later)
}

// withResume adds the command that continues the chain to a phase failure,
// unless the error already carries a more specific next step.
func withResume(err error, phases phaseSet, p setupPhase) error {
	e := ops.Coerce(err)
	if e.Remediation != "" {
		return e
	}
	return e.WithRemediation("fix the cause and continue with `" + resumeHint(phases, p) + "`")
}
