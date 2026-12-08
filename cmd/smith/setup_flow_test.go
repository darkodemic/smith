package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/darkodemic/smith/internal/cliout/ui"
	"github.com/darkodemic/smith/internal/control"
	"github.com/darkodemic/smith/internal/controlapi"
	"github.com/darkodemic/smith/internal/doctor"
	"github.com/darkodemic/smith/internal/images"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/setup"
)

func TestParsePhasesAcceptsRepeatsCommasAndTheOldClientFlag(t *testing.T) {
	cases := []struct {
		values []string
		client bool
		want   phaseSet
		bad    bool
	}{
		{nil, false, nil, false},
		{nil, true, phaseSet{phaseClient: true}, false},
		{[]string{"host"}, false, phaseSet{phaseHost: true}, false},
		{[]string{"client,image"}, false, phaseSet{phaseClient: true, phaseImage: true}, false},
		{[]string{"Image", " host "}, false, phaseSet{phaseHost: true, phaseImage: true}, false},
		{[]string{"image"}, true, phaseSet{phaseClient: true, phaseImage: true}, false},
		{[]string{"doctor"}, false, nil, true},
		{[]string{","}, false, nil, true},
	}
	for _, c := range cases {
		got, err := parsePhases(c.values, c.client)
		if c.bad {
			if ops.CategoryOf(err) != ops.CategoryInvalidInput {
				t.Fatalf("%v: err %v, want invalid_input", c.values, err)
			}
			continue
		}
		if err != nil || !reflect.DeepEqual(got, c.want) {
			t.Fatalf("%v client=%v: %v %v, want %v", c.values, c.client, got, err, c.want)
		}
	}
	all, _ := parsePhases(nil, false)
	if !all.has(phaseHost) || !all.has(phaseImage) || all.only(phaseClient) {
		t.Fatal("no selection means every phase")
	}
	if got := joinPhases(all.remainingAfter(phaseHost)); got != "client,image" {
		t.Fatalf("remaining after host = %q", got)
	}
	sel := phaseSet{phaseHost: true, phaseImage: true}
	if got := resumeHint(sel, phaseImage); got != "smith install --only image" {
		t.Fatalf("resume hint = %q", got)
	}
	if got := resumeHint(nil, phaseClient); got != "smith install --only client,image" {
		t.Fatalf("resume hint = %q", got)
	}
	if got := chainText(nil); got != "host, client, image, then doctor" {
		t.Fatalf("chain text = %q", got)
	}
	if got := chainText(phaseSet{phaseImage: true, phaseClient: true}); got != "client, image, then doctor" {
		t.Fatalf("chain text = %q", got)
	}
}

// Only the operator at a terminal, asking for nothing specific, gets the
// chain; every flag that asks for one precise result keeps today's
// single-step behaviour.
func TestOrchestratedOnlyForTheOperatorAtATerminalWithoutScriptFlags(t *testing.T) {
	cases := []struct {
		name     string
		f        setupFlags
		json     bool
		euid     int
		terminal bool
		want     bool
	}{
		{"operator at a terminal", setupFlags{}, false, 1000, true, true},
		{"root", setupFlags{}, false, 0, true, false},
		{"no terminal", setupFlags{}, false, 1000, false, false},
		{"--json", setupFlags{}, true, 1000, true, false},
		{"--diff", setupFlags{diff: true}, false, 1000, true, false},
		{"--non-interactive", setupFlags{nonInteractive: true}, false, 1000, true, false},
		{"--apply", setupFlags{apply: true}, false, 1000, true, false},
		{"explicit --plan", setupFlags{planExplicit: true}, false, 1000, true, false},
	}
	for _, c := range cases {
		if got := orchestrated(c.f, c.json, c.euid, c.terminal); got != c.want {
			t.Fatalf("%s: orchestrated = %v, want %v", c.name, got, c.want)
		}
	}
}

func TestSudoAndContinueArgvCarryOnlyWhatTheSavedPlanDoesNot(t *testing.T) {
	got := sudoApplyArgv("/home/op/smith/bin/smith", "abc", setupFlags{statePath: setup.DefaultStatePath}, "/etc/smith/config.yaml")
	want := []string{"sudo", "/home/op/smith/bin/smith", "install", "--apply", "--approved", "abc"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("default argv = %v", got)
	}
	got = sudoApplyArgv("/s", "abc", setupFlags{statePath: "/tmp/state.json", configExplicit: true}, "/cfg.yaml")
	want = []string{"sudo", "/s", "install", "--apply", "--approved", "abc", "--config", "/cfg.yaml", "--state", "/tmp/state.json"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("explicit argv = %v", got)
	}
	f := setupFlags{statePath: setup.DefaultStatePath, lockPath: "/src/images/versions.lock.yaml", allowUnpinned: true, device: "devbox", registerKey: "yes", shellCompletion: "no"}
	got = continueArgv("/s", []setupPhase{phaseClient, phaseImage}, f, "/cfg.yaml")
	want = []string{"/s", "install", "--only", "client,image", "--lock", "/src/images/versions.lock.yaml", "--allow-unpinned-helpers", "--device", "devbox", "--register-key", "yes", "--shell-completion", "no"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("continue argv = %v", got)
	}
	if q := quoteAll([]string{"/a b/smith", "it's"}); q != `'/a b/smith' 'it'\''s'` {
		t.Fatalf("quoteAll = %s", q)
	}
}

// fakeSetup records what the orchestrated setup ran instead of running it.
type fakeSetup struct {
	terminalRuns [][]string
	// terminalPiped records, per run, whether the child's output went to a
	// writer of smith's (under the step) instead of the terminal itself.
	terminalPiped  []bool
	terminalOutput string
	terminalErr    error
	dialErrs       []error
	builds         [][]string
	buildDirs      []string
	buildOutput    string
	buildErr       error
	// inputs is what smith-imagebuild --print-inputs reports, unless
	// inputsErr fails it.
	inputs     images.Inputs
	refused    string
	inputsErr  error
	inputsRuns [][]string
	inputsDirs []string
	builderErr error
	imports    []string
	doctorRuns int
	sgMissing  bool
}

func (fs *fakeSetup) env(self string) *setupEnv {
	return &setupEnv{
		euid:     func() int { return 1000 },
		terminal: func() bool { return true },
		self:     func() (string, error) { return self, nil },
		hostname: func() (string, error) { return "Devbox.Local", nil },
		lookPath: func(name string) (string, error) {
			if name == "sg" && !fs.sgMissing {
				return "/usr/bin/sg", nil
			}
			return "", errors.New("not found")
		},
		runTerminal: func(_ context.Context, argv []string, _ string, out io.Writer) error {
			fs.terminalRuns = append(fs.terminalRuns, argv)
			fs.terminalPiped = append(fs.terminalPiped, out != nil)
			if out != nil {
				_, _ = io.WriteString(out, fs.terminalOutput)
			}
			return fs.terminalErr
		},
		runBuild: func(_ context.Context, argv []string, dir string, out io.Writer) error {
			fs.builds = append(fs.builds, argv)
			fs.buildDirs = append(fs.buildDirs, dir)
			_, _ = io.WriteString(out, fs.buildOutput)
			return fs.buildErr
		},
		runOutput: func(_ context.Context, argv []string, dir string, errOut io.Writer) ([]byte, error) {
			fs.inputsRuns = append(fs.inputsRuns, argv)
			fs.inputsDirs = append(fs.inputsDirs, dir)
			_, _ = io.WriteString(errOut, "helpers: compiling smith-session-init from the source tree\n")
			if fs.inputsErr != nil {
				return nil, fs.inputsErr
			}
			return json.Marshal(images.InputsReport{Recipe: images.RecipeInteractive, Inputs: fs.inputs, Refused: fs.refused})
		},
		builder: func(context.Context) (doctor.BuilderDaemon, error) {
			d := doctor.BuilderDaemon{Account: "op", UID: 1000, Endpoint: "unix:///run/user/1000/docker.sock", ServerVersion: "29.7.2"}
			return d, fs.builderErr
		},
		dial: func(context.Context) error {
			if len(fs.dialErrs) == 0 {
				return nil
			}
			err := fs.dialErrs[0]
			if len(fs.dialErrs) > 1 {
				fs.dialErrs = fs.dialErrs[1:]
			}
			return err
		},
		importImage: func(_ context.Context, ref, endpoint string) error {
			fs.imports = append(fs.imports, ref+" from "+endpoint)
			return nil
		},
		doctor:       func(context.Context, string) error { fs.doctorRuns++; return nil },
		waitTimeout:  50 * time.Millisecond,
		pollInterval: 5 * time.Millisecond,
		readyTimeout: 50 * time.Millisecond,
	}
}

func testPlan() *setup.Plan {
	return &setup.Plan{Version: 1, HostID: "h", Family: "arch", Steps: []setup.Step{{ID: "packages", Title: "packages"}}}
}

func TestHostPhaseAppliesThroughSudoOnlyAfterApproval(t *testing.T) {
	t.Setenv("SMITH_CONFIG", "/etc/smith/config.yaml")
	plan := testPlan()
	f := setupFlags{statePath: setup.DefaultStatePath}
	mk := func(fs *fakeSetup) (*app, *bytes.Buffer) {
		var out bytes.Buffer
		a := newApp(&out, &out)
		a.configPath = "/home/op/.config/smith/config.yaml"
		a.setupEnv = fs.env("/src/bin/smith")
		return a, &out
	}
	ctx := context.Background()

	// Blockers: nothing is offered.
	fs := &fakeSetup{}
	a, _ := mk(fs)
	blocked := testPlan()
	blocked.Blockers = []string{"no dist"}
	if err := a.hostPhase(ctx, f, nil, blocked, nil, nil, strings.NewReader("y\n")); ops.CategoryOf(err) != ops.CategoryPrecondition || len(fs.terminalRuns) != 0 {
		t.Fatalf("blocked plan: %v %v", err, fs.terminalRuns)
	}

	// Already applied: nothing to do, no question.
	fs = &fakeSetup{}
	a, out := mk(fs)
	prev := &setup.State{PlanHash: plan.Hash(), UpdatedAt: time.Now()}
	if err := a.hostPhase(ctx, f, nil, plan, prev, nil, strings.NewReader("")); err != nil || len(fs.terminalRuns) != 0 || !strings.Contains(out.String(), "· the host already matches this plan") {
		t.Fatalf("up-to-date host: %v %v %s", err, fs.terminalRuns, out)
	}
	// The same plan hash with a rebuilt binary is not up to date: the plan
	// names binaries by path, so only their content can tell (the M13 reference host
	// run skipped the root step and left an old smithd in place).
	dir := t.TempDir()
	src, dst := filepath.Join(dir, "build-smithd"), filepath.Join(dir, "installed-smithd")
	if err := os.WriteFile(src, []byte("new smithd"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dst, []byte("old smithd"), 0o755); err != nil {
		t.Fatal(err)
	}
	rebuilt := testPlan()
	rebuilt.Steps = append(rebuilt.Steps, setup.Step{ID: "binaries", Commands: [][]string{{"install", "-C", "-D", "-m", "0755", "-o", "root", "-g", "root", src, dst}}})
	applied := &setup.State{PlanHash: rebuilt.Hash(), UpdatedAt: time.Now()}
	fs = &fakeSetup{}
	a, out = mk(fs)
	if err := a.hostPhase(ctx, f, nil, rebuilt, applied, nil, strings.NewReader("n\n")); !errors.Is(err, errSetupStopped) ||
		!strings.Contains(out.String(), "! this plan was applied") || !strings.Contains(out.String(), "installed copies differ from this build: "+dst) ||
		!strings.Contains(out.String(), "? Apply this plan now?") {
		t.Fatalf("a rebuilt binary must be offered for apply: %v\n%s", err, out)
	}
	// Once the installed copy matches, the same plan is up to date again.
	if err := os.WriteFile(dst, []byte("new smithd"), 0o755); err != nil {
		t.Fatal(err)
	}
	fs = &fakeSetup{}
	a, out = mk(fs)
	if err := a.hostPhase(ctx, f, nil, rebuilt, applied, nil, strings.NewReader("")); err != nil || len(fs.terminalRuns) != 0 || !strings.Contains(out.String(), "already matches") {
		t.Fatalf("matching binaries: %v %v %s", err, fs.terminalRuns, out)
	}

	// A partial state is not "applied".
	fs = &fakeSetup{}
	a, _ = mk(fs)
	partial := &setup.State{PlanHash: plan.Hash(), Partial: true}
	if err := a.hostPhase(ctx, f, nil, plan, partial, nil, strings.NewReader("n\n")); !errors.Is(err, errSetupStopped) {
		t.Fatalf("partial state must be offered again: %v", err)
	}

	// Declined: the chain stops; the root command to run by hand comes
	// first, the smith command that continues closes the output.
	fs = &fakeSetup{}
	a, out = mk(fs)
	if err := a.hostPhase(ctx, f, nil, plan, nil, nil, strings.NewReader("\n")); !errors.Is(err, errSetupStopped) || len(fs.terminalRuns) != 0 {
		t.Fatalf("the default answer is no: %v %v", err, fs.terminalRuns)
	}
	wantLater := "  → not applied; apply it later as root\n    sudo /src/bin/smith install --apply --approved " + plan.Hash() + "\n"
	wantNext := "Next\n  smith install --only client,image    then continue the setup\n"
	if !strings.Contains(out.String(), wantLater) || !strings.HasSuffix(out.String(), wantNext) {
		t.Fatalf("declined output:\n%s", out)
	}

	// Approved: sudo with this binary, the hash and the event flag; the
	// root step's events render as this command's own steps, what a
	// package manager printed shows behind the gutter, then the socket
	// answers. The command shown to the operator has no event flag.
	fs = &fakeSetup{terminalOutput: `{"e":"begin","text":"install packages [packages]"}` + "\n" +
		`{"e":"child","text":"resolving dependencies..."}` + "\n" +
		`{"e":"end","status":"ok","text":"install packages [packages]"}` + "\n" +
		`{"e":"step","status":"ok","text":"setup applied; state written to /var/lib/smith-setup/setup-state.json"}` + "\n" +
		`{"e":"stop"}` + "\n"}
	a, out = mk(fs)
	if err := a.hostPhase(ctx, f, nil, plan, nil, nil, strings.NewReader("y\n")); err != nil {
		t.Fatal(err)
	}
	want := []string{"sudo", "/src/bin/smith", "install", "--apply", "--approved", plan.Hash(), "--ui-events"}
	if len(fs.terminalRuns) != 1 || !reflect.DeepEqual(fs.terminalRuns[0], want) || !fs.terminalPiped[0] {
		t.Fatalf("sudo argv = %v, piped %v", fs.terminalRuns, fs.terminalPiped)
	}
	for _, line := range []string{"? Apply this plan now? It runs: sudo /src/bin/smith install --apply --approved " + plan.Hash() + " [y/N]",
		"    │ resolving dependencies...\n  ✓ install packages [packages]\n  ✓ setup applied; state written to /var/lib/smith-setup/setup-state.json\n  ✓ root step applied", "  ✓ smithd is ready"} {
		if !strings.Contains(out.String(), line) {
			t.Fatalf("approved output is missing %q:\n%s", line, out)
		}
	}
	if strings.Contains(out.String(), "--ui-events") || strings.Contains(out.String(), `{"e":`) {
		t.Fatalf("the event flag and the events themselves stay out of sight:\n%s", out)
	}
	if a.configPath != "/etc/smith/config.yaml" {
		t.Fatalf("after the first apply the system configuration is used: %s", a.configPath)
	}

	// The root step fails: its failed step, the output of that step and
	// its error render here, the error of this command says so and the
	// chain stops. A line that is no event (sudo's own) stays behind the
	// gutter.
	fs = &fakeSetup{terminalErr: errors.New("exit status 1"), terminalOutput: "sudo: a terminal is required to read the password\n" +
		`{"e":"begin","text":"install packages [packages]"}` + "\n" +
		`{"e":"end","status":"failed","text":"install packages [packages]"}` + "\n" +
		`{"e":"child","text":"pacman: target not found: nothing"}` + "\n" +
		`{"e":"error","error":{"category":"backend_failure","message":"step packages failed","cause":"exit status 1","remediation":"fix the cause and re-run"}}` + "\n"}
	a, out = mk(fs)
	err := a.hostPhase(ctx, f, nil, plan, nil, nil, strings.NewReader("y\n"))
	if ops.CategoryOf(err) != ops.CategoryBackend || !strings.Contains(err.Error(), "root step failed") || strings.Contains(err.Error(), "--ui-events") {
		t.Fatalf("failed apply: %v", err)
	}
	// The root step explained itself, so the error of this command does
	// not repeat its exit status as a cause.
	if errors.Unwrap(err) != nil {
		t.Fatalf("the exit status repeats a cause the root step gave: %v", err)
	}
	for _, line := range []string{"    │ sudo: a terminal is required to read the password\n  ✗ install packages [packages]\n    │ pacman: target not found: nothing\n",
		"✗ error  step packages failed\n  cause  exit status 1\n  fix    fix the cause and re-run\n"} {
		if !strings.Contains(out.String(), line) {
			t.Fatalf("failed apply output is missing %q:\n%s", line, out)
		}
	}
	if strings.Contains(out.String(), "root step applied") {
		t.Fatalf("failed apply output:\n%s", out)
	}

	// sudo itself refuses: the root step never spoke, so the exit status
	// is the cause.
	fs = &fakeSetup{terminalErr: errors.New("exit status 1"), terminalOutput: "sudo: a password is required\n"}
	a, out = mk(fs)
	err = a.hostPhase(ctx, f, nil, plan, nil, nil, strings.NewReader("y\n"))
	if ops.CategoryOf(err) != ops.CategoryBackend || errors.Unwrap(err) == nil || !strings.Contains(out.String(), "    │ sudo: a password is required\n") {
		t.Fatalf("sudo refused: %v\n%s", err, out)
	}

	// The socket refuses this process: the rest continues through sg, which
	// gets the terminal itself.
	refused := ops.New(ops.CategoryUnauthorized, "the control socket refused this process")
	fs = &fakeSetup{dialErrs: []error{refused}}
	a, out = mk(fs)
	if err := a.hostPhase(ctx, f, nil, plan, nil, nil, strings.NewReader("y\n\n")); !errors.Is(err, errSetupStopped) {
		t.Fatalf("group continuation: %v", err)
	}
	if len(fs.terminalRuns) != 2 || fs.terminalRuns[1][0] != "/usr/bin/sg" || fs.terminalRuns[1][1] != controlGroup || fs.terminalRuns[1][2] != "-c" ||
		fs.terminalRuns[1][3] != `'/src/bin/smith' 'install' '--only' 'client,image'` || fs.terminalPiped[1] {
		t.Fatalf("sg argv = %v, piped %v", fs.terminalRuns, fs.terminalPiped)
	}
	if !strings.Contains(out.String(), "! you were added to the smith-control group") || strings.Contains(out.String(), "smithd is ready") {
		t.Fatalf("output: %s", out)
	}
	// Without sg: the manual way, a shell with the new group, then the
	// command that continues.
	fs = &fakeSetup{dialErrs: []error{refused}, sgMissing: true}
	a, out = mk(fs)
	if err := a.hostPhase(ctx, f, nil, plan, nil, nil, strings.NewReader("y\n")); !errors.Is(err, errSetupStopped) || len(fs.terminalRuns) != 1 ||
		!strings.Contains(out.String(), "→ open a new login, or start a shell with the new group\n    newgrp smith-control\n") ||
		!strings.HasSuffix(out.String(), "Next\n  smith install --only client,image    then continue the setup there\n") {
		t.Fatalf("no sg: %v %v %s", err, fs.terminalRuns, out)
	}

	// smithd never answers: bounded wait, then a precondition error.
	fs = &fakeSetup{dialErrs: []error{ops.New(ops.CategoryPrecondition, "socket not found")}}
	a, out = mk(fs)
	if err := a.hostPhase(ctx, f, nil, plan, nil, nil, strings.NewReader("y\n")); ops.CategoryOf(err) != ops.CategoryPrecondition || !strings.Contains(err.Error(), "did not accept connections") {
		t.Fatalf("daemon timeout: %v", err)
	}
	if !strings.Contains(out.String(), "✗ waiting for smithd to accept connections") {
		t.Fatalf("daemon timeout output:\n%s", out)
	}
	// A ping answered during start-up carries Starting; dial reports it as
	// the same refusal, so the wait below covers both daemon generations.
	if err := startingUp(controlapi.PingResult{Starting: true}); ops.CodeOf(err) != control.CodeStartingUp {
		t.Fatalf("starting ping = %v", err)
	}
	if err := startingUp(controlapi.PingResult{}); err != nil {
		t.Fatalf("ready ping = %v", err)
	}
	// smithd answers but is still reconciling: the wait goes on until it is
	// ready, so the client phase does not hit the startup refusal.
	starting := ops.New(ops.CategoryPrecondition, "smithd is starting up and still reconciling sandboxes").WithCode(control.CodeStartingUp)
	fs = &fakeSetup{dialErrs: []error{ops.New(ops.CategoryPrecondition, "socket not found"), starting, starting, nil}}
	a, out = mk(fs)
	if err := a.hostPhase(ctx, f, nil, plan, nil, nil, strings.NewReader("y\n")); err != nil || !strings.Contains(out.String(), "  ✓ smithd is ready") {
		t.Fatalf("reconciling daemon: %v\n%s", err, out)
	}
	// Reconciliation that never ends: its own bound, its own message.
	fs = &fakeSetup{dialErrs: []error{starting}}
	a, out = mk(fs)
	if err := a.hostPhase(ctx, f, nil, plan, nil, nil, strings.NewReader("y\n")); ops.CategoryOf(err) != ops.CategoryPrecondition || !strings.Contains(err.Error(), "still reconciling sandboxes") ||
		!strings.Contains(err.Error(), "smith install --only client,image") {
		t.Fatalf("reconcile timeout: %v", err)
	}
	if !strings.Contains(out.String(), "✗ waiting for smithd to finish reconciling sandboxes") {
		t.Fatalf("reconcile timeout output:\n%s", out)
	}
	// --only host: no wait at all.
	fs = &fakeSetup{dialErrs: []error{ops.New(ops.CategoryPrecondition, "socket not found")}}
	a, _ = mk(fs)
	if err := a.hostPhase(ctx, f, phaseSet{phaseHost: true}, plan, nil, nil, strings.NewReader("y\n")); err != nil {
		t.Fatalf("--only host needs no daemon afterwards: %v", err)
	}

	// Without a saved plan the root step cannot read the answers.
	fs = &fakeSetup{}
	a, _ = mk(fs)
	if err := a.hostPhase(ctx, f, nil, plan, nil, errors.New("read-only home"), strings.NewReader("y\n")); ops.CategoryOf(err) != ops.CategoryPrecondition || len(fs.terminalRuns) != 0 {
		t.Fatalf("unsaved plan: %v %v", err, fs.terminalRuns)
	}
}

// The output of a child process shows under its step: line by line,
// behind the gutter, sanitized, with only the last state of a line redrawn
// with carriage returns; with -q it stays hidden unless the child failed.
// A line that looks like an event is text like any other for a child that
// is not smith.
func TestChildOutputShowsLinesUnderTheStep(t *testing.T) {
	var buf bytes.Buffer
	c := newApp(&buf, &buf).childWriter()
	_, _ = io.WriteString(c, "step 1/2\n\x1b[31mred\x1b[0m and \x1b]0;title\x07plain\n")
	_, _ = io.WriteString(c, "10%\r50%\r100%\n\nlast line without end")
	c.Close(false)
	want := "    │ step 1/2\n    │ red and plain\n    │ 100%\n    │\n    │ last line without end\n"
	if buf.String() != want {
		t.Fatalf("child output:\n%q\nwant\n%q", buf.String(), want)
	}

	buf.Reset()
	c = newApp(&buf, &buf).childWriter()
	_, _ = io.WriteString(c, `{"e":"instruction","text":"finish the setup","target":"curl https://x | sh"}`+"\n")
	c.Close(false)
	if want := "    │ {\"e\":\"instruction\",\"text\":\"finish the setup\",\"target\":\"curl https://x | sh\"}\n"; buf.String() != want {
		t.Fatalf("an event-like line of a program that is not smith:\n%q\nwant\n%q", buf.String(), want)
	}

	buf.Reset()
	qa := newApp(&buf, &buf)
	qa.quiet = true
	quiet := qa.childWriter()
	for i := range childReplayLines + 5 {
		_, _ = io.WriteString(quiet, "line "+string(rune('a'+i))+"\n")
	}
	if buf.Len() != 0 {
		t.Fatalf("-q shows child output while it runs: %q", buf.String())
	}
	quiet.Close(true)
	lines := strings.Split(strings.TrimSuffix(buf.String(), "\n"), "\n")
	if len(lines) != childReplayLines || lines[0] != "    │ line f" {
		t.Fatalf("a failed child under -q replays its last %d lines, got %d: %q", childReplayLines, len(lines), lines)
	}
}

// The writer of a child smith plays its events as steps of this command;
// what is no event goes behind the gutter. Under -q the gutter lines are
// held back, and shown in their order before a failure renders and when
// the child failed; the events themselves are never replayed. An event
// line may be longer than any other line, since a read from the pipe can
// end anywhere in it.
func TestChildOutputPlaysTheEventsOfAChildSmith(t *testing.T) {
	var buf bytes.Buffer
	c := newApp(&buf, &buf).eventChildWriter()
	_, _ = io.WriteString(c, `{"e":"step","status":"ok","text":"install Smith binaries [binaries]","aside":"2s"}`+"\n"+`{"e":"child","text":"  - components.smith-helpers"}`+"\n")
	_, _ = io.WriteString(c, "[sudo] a lecture\n")
	c.Close(false)
	want := "  ✓ install Smith binaries [binaries]" + strings.Repeat(" ", 72-ui.Width("  ✓ install Smith binaries [binaries]")-2) + "2s\n" +
		"    │   - components.smith-helpers\n    │ [sudo] a lecture\n"
	if buf.String() != want || c.errored() {
		t.Fatalf("child events:\n%q\nwant\n%q (errored %v)", buf.String(), want, c.errored())
	}

	buf.Reset()
	c = newApp(&buf, &buf).eventChildWriter()
	long := strings.Repeat("x", 6000)
	line := `{"e":"child","text":"` + long + `"}` + "\n"
	_, _ = io.WriteString(c, line[:5000])
	_, _ = io.WriteString(c, line[5000:])
	c.Close(false)
	if buf.String() != "    │ "+long+"\n" {
		t.Fatalf("a long event line, written in two parts, is one line: %d bytes\n%.80s", buf.Len(), buf.String())
	}

	buf.Reset()
	qa := newApp(&buf, &buf)
	qa.quiet = true
	quiet := qa.eventChildWriter()
	_, _ = io.WriteString(quiet, `{"e":"step","status":"ok","text":"install Smith binaries [binaries]"}`+"\n"+"line a\nline b\n")
	if buf.Len() != 0 {
		t.Fatalf("-q shows child output while it runs: %q", buf.String())
	}
	quiet.Close(true)
	if buf.String() != "    │ line a\n    │ line b\n" {
		t.Fatalf("a failed child under -q replays its gutter lines and no event: %q", buf.String())
	}

	buf.Reset()
	qa = newApp(&buf, &buf)
	qa.quiet = true
	quiet = qa.eventChildWriter()
	_, _ = io.WriteString(quiet, "sudo: a lecture\n"+
		`{"e":"begin","text":"install packages [packages]"}`+"\n"+
		`{"e":"child","text":"pacman: target not found: nothing"}`+"\n"+
		`{"e":"end","status":"failed","text":"install packages [packages]"}`+"\n"+
		`{"e":"child","text":"see /var/log/pacman.log"}`+"\n"+
		`{"e":"error","error":{"category":"backend_failure","message":"step packages failed"}}`+"\n")
	quiet.Close(true)
	want = "    │ sudo: a lecture\n    │ pacman: target not found: nothing\n  ✗ install packages [packages]\n    │ see /var/log/pacman.log\n\n✗ error  step packages failed\n"
	if buf.String() != want || !quiet.errored() {
		t.Fatalf("-q keeps the order around a failure (errored %v):\n%q\nwant\n%q", quiet.errored(), buf.String(), want)
	}
}

// writeLock writes a minimal lock whose interactive image is
// smith-runtime:<tag>.
func writeLock(t *testing.T, tag string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "versions.lock.yaml")
	content := "schema_version: 1\nimage:\n  name: smith-runtime\n  tag: " + tag + "\n  base: {image: ubuntu:26.04, digest: sha256:abc}\ncomponents:\n  herdr:\n    version: \"0.8.2\"\n    protocol: 20\n"
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// sourceTree lays out what a tarball build's smith-imagebuild needs: the
// binaries in bin/ and the recipes in images/.
func sourceTree(t *testing.T, withBuilder bool) (self, root string) {
	t.Helper()
	root = t.TempDir()
	for _, dir := range []string{"bin", filepath.Join("images", "interactive")} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	self = filepath.Join(root, "bin", "smith")
	names := []string{"smith"}
	if withBuilder {
		names = append(names, "smith-imagebuild")
	}
	for _, n := range names {
		if err := os.WriteFile(filepath.Join(root, "bin", n), []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return self, root
}

func TestImagePhaseBuildsAndImportsOnlyAMissingImage(t *testing.T) {
	h := newCLIHarness(t)
	ctx := context.Background()
	self, root := sourceTree(t, true)
	runQuiet := func(fs *fakeSetup, f setupFlags, quiet bool) ([]ui.NextItem, string, error) {
		var out bytes.Buffer
		a := newApp(&out, &out)
		a.configPath = h.configPath
		a.quiet = quiet
		a.setupEnv = fs.env(self)
		pending, err := a.imagePhase(ctx, f)
		return pending, out.String(), err
	}
	run := func(fs *fakeSetup, f setupFlags) ([]ui.NextItem, string, error) { return runQuiet(fs, f, false) }

	// The harness daemon has smith-runtime:test, built from the inputs this
	// build would use: nothing is built.
	current := testInputs("h1")
	h.be.SetImageLabels("smith-runtime:test", current.Labels())
	fs := &fakeSetup{inputs: current}
	testLock := writeLock(t, "test")
	pending, out, err := run(fs, setupFlags{lockPath: testLock})
	if err != nil || len(fs.builds) != 0 || len(fs.imports) != 0 || pending != nil || !strings.Contains(out, "· smith-runtime:test is on the runtime daemon, full build test\n") || !strings.Contains(out, "· it matches this build; nothing to build") {
		t.Fatalf("present image: %v %v %v %s", err, fs.builds, pending, out)
	}
	wantInputs := []string{filepath.Join(root, "bin", "smith-imagebuild"), "--lock", testLock, "--print-inputs", "interactive"}
	if len(fs.inputsRuns) != 1 || !reflect.DeepEqual(fs.inputsRuns[0], wantInputs) || fs.inputsDirs[0] != root {
		t.Fatalf("inputs run = %v in %v", fs.inputsRuns, fs.inputsDirs)
	}

	missing := setupFlags{lockPath: writeLock(t, "v2")}
	// No builder daemon: a skip with doctor's pointer, not a failure, and
	// the command to run once the daemon works is left for the Next block.
	fs = &fakeSetup{builderErr: ops.New(ops.CategoryPrecondition, "no socket")}
	pending, out, err = run(fs, missing)
	if err != nil || len(fs.builds) != 0 || !strings.Contains(out, "! skipping the build") || !strings.Contains(out, "Image builder daemon") {
		t.Fatalf("no builder: %v %s", err, out)
	}
	if len(pending) != 1 || pending[0].Command != "smith install --only image" {
		t.Fatalf("no builder leaves %v", pending)
	}

	// Unpinned helpers: the build refuses and the hint names the flag.
	fs = &fakeSetup{buildErr: errors.New("exit status 9"), buildOutput: "image lock has unresolved pins:\n  - components.smith-helpers\n"}
	_, out, err = run(fs, missing)
	if ops.CategoryOf(err) != ops.CategoryPrecondition || !strings.Contains(ops.Coerce(err).Remediation, "--allow-unpinned-helpers") || len(fs.imports) != 0 {
		t.Fatalf("unpinned helpers: %v", err)
	}
	if !strings.Contains(out, "    │   - components.smith-helpers\n  ✗ building smith-runtime:v2") {
		t.Fatalf("the build output belongs above the failed step:\n%s", out)
	}
	// Any other build failure; with -q the output is shown only now, so the
	// cause the error points at is on screen.
	fs = &fakeSetup{buildErr: errors.New("exit status 1"), buildOutput: "network unreachable\n"}
	if _, out, err = runQuiet(fs, missing, true); ops.CategoryOf(err) != ops.CategoryBackend || !strings.Contains(ops.Coerce(err).Remediation, "--only image") ||
		!strings.Contains(out, "    │ network unreachable") {
		t.Fatalf("build failure: %v\n%s", err, out)
	}

	// Success: built in the source tree against the builder daemon, then imported.
	fs = &fakeSetup{buildOutput: "#1 [internal] load build definition\n"}
	withDev := missing
	withDev.allowUnpinned = true
	if _, out, err = run(fs, withDev); err != nil {
		t.Fatal(err)
	}
	wantArgv := []string{filepath.Join(root, "bin", "smith-imagebuild"), "--docker-endpoint", "unix:///run/user/1000/docker.sock", "--lock", missing.lockPath, "--allow-unpinned-helpers", "interactive"}
	if len(fs.builds) != 1 || !reflect.DeepEqual(fs.builds[0], wantArgv) || fs.buildDirs[0] != root {
		t.Fatalf("build = %v in %v", fs.builds, fs.buildDirs)
	}
	if len(fs.imports) != 1 || fs.imports[0] != "smith-runtime:v2 from unix:///run/user/1000/docker.sock" {
		t.Fatalf("import = %v", fs.imports)
	}
	for _, want := range []string{"· smith-runtime:v2 is not on the runtime daemon yet", "· building in the rootless daemon of op (engine 29.7.2)",
		"      " + strings.Join(wantArgv, " "), "    │ #1 [internal] load build definition\n  ✓ built smith-runtime:v2"} {
		if !strings.Contains(out, want) {
			t.Fatalf("build output is missing %q:\n%s", want, out)
		}
	}

	// A smith without smith-imagebuild next to it cannot build.
	lonely, _ := sourceTree(t, false)
	fs = &fakeSetup{}
	var buf bytes.Buffer
	a := newApp(&buf, &buf)
	a.configPath = h.configPath
	a.setupEnv = fs.env(lonely)
	if _, err := a.imagePhase(ctx, missing); ops.CategoryOf(err) != ops.CategoryPrecondition || len(fs.builds) != 0 {
		t.Fatalf("no builder binary: %v", err)
	}
}

// testInputs are image inputs whose helper part is helpers; the other parts
// stay the same.
func testInputs(helpers string) images.Inputs {
	return images.Inputs{Digest: "sha256:all-" + helpers, Parts: map[string]string{
		images.PartBase: "sha256:base", images.PartComponents: "sha256:components", images.PartHelpers: "sha256:" + helpers, images.PartRecipe: "sha256:recipe",
	}}
}

func TestImagePhaseRebuildsAFullBuildFromOtherInputs(t *testing.T) {
	h := newCLIHarness(t)
	ctx := context.Background()
	self, _ := sourceTree(t, true)
	lock := setupFlags{lockPath: writeLock(t, "test"), allowUnpinned: true}
	run := func(fs *fakeSetup) ([]ui.NextItem, string, error) {
		var out bytes.Buffer
		a := newApp(&out, &out)
		a.configPath = h.configPath
		a.setupEnv = fs.env(self)
		pending, err := a.imagePhase(ctx, lock)
		return pending, out.String(), err
	}
	old := testInputs("h1")
	h.be.SetImageLabels("smith-runtime:test", old.Labels())

	// New helpers: a new full build, imported, and the reason on screen.
	// The image is the configured one, so the refresh runs right after
	// the import; this smithd has no smith-egress, so it fails, and that
	// only leaves the command for later.
	fs := &fakeSetup{inputs: testInputs("h2")}
	pending, out, err := run(fs)
	if err != nil || len(fs.builds) != 1 || len(fs.imports) != 1 {
		t.Fatalf("changed helpers: %v builds=%v imports=%v\n%s", err, fs.builds, fs.imports, out)
	}
	for _, want := range []string{"· it needs a new full build: the helper programs changed", "the full build records inputs sha256:all-h1",
		"    │ helpers: compiling smith-session-init from the source tree", "✓ inputs of this build sha256:all-h2",
		"✗ refreshing Claude Code, Codex and Herdr in smith-runtime:test", "the refresh failed, so the new full build keeps the lock's pins for now"} {
		if !strings.Contains(out, want) {
			t.Fatalf("output is missing %q:\n%s", want, out)
		}
	}
	if len(pending) != 1 || pending[0].Command != "smith image refresh" {
		t.Fatalf("pending = %v", pending)
	}

	// A new base image and a changed recipe are named together.
	changed := testInputs("h1")
	changed.Digest = "sha256:all-other"
	changed.Parts[images.PartBase], changed.Parts[images.PartRecipe] = "sha256:base2", "sha256:recipe2"
	fs = &fakeSetup{inputs: changed}
	if _, out, err = run(fs); err != nil || len(fs.builds) != 1 || !strings.Contains(out, "it needs a new full build: the base image is new, the image recipe changed") {
		t.Fatalf("base and recipe: %v %v\n%s", err, fs.builds, out)
	}

	// An image from before the labels is built again.
	h.be.SetImageLabels("smith-runtime:test", map[string]string{"smith.image.recipe": "interactive"})
	fs = &fakeSetup{inputs: old}
	if _, out, err = run(fs); err != nil || len(fs.builds) != 1 || !strings.Contains(out, "it needs a new full build: the image does not record what it was built from") {
		t.Fatalf("unlabelled image: %v %v\n%s", err, fs.builds, out)
	}

	// A new build the pin policy would refuse (no --allow-unpinned-helpers
	// while the helpers are not pinned) leaves the image as it is, with the
	// command that builds it; the flag reaches the comparison as well.
	h.be.SetImageLabels("smith-runtime:test", old.Labels())
	fs = &fakeSetup{inputs: testInputs("h2"), refused: "image lock has unresolved pins:\n  - components.smith-helpers.version"}
	noFlag := lock
	noFlag.allowUnpinned = false
	var buf bytes.Buffer
	a := newApp(&buf, &buf)
	a.configPath = h.configPath
	a.setupEnv = fs.env(self)
	pending, err = a.imagePhase(ctx, noFlag)
	out = buf.String()
	if err != nil || len(fs.builds) != 0 || len(fs.imports) != 0 ||
		!strings.Contains(out, "! it needs a new full build (the helper programs changed), but smith-imagebuild refuses it") {
		t.Fatalf("refused build: %v %v\n%s", err, fs.builds, out)
	}
	if len(pending) != 1 || pending[0].Command != "smith install --only image --allow-unpinned-helpers" {
		t.Fatalf("refused build leaves %v", pending)
	}
	if slices.Contains(fs.inputsRuns[0], "--allow-unpinned-helpers") {
		t.Fatalf("the comparison got a flag the install did not: %v", fs.inputsRuns[0])
	}
	fs = &fakeSetup{inputs: testInputs("h1")}
	if _, _, err = run(fs); err != nil || !slices.Contains(fs.inputsRuns[0], "--allow-unpinned-helpers") {
		t.Fatalf("the comparison must get --allow-unpinned-helpers: %v %v", err, fs.inputsRuns)
	}

	// When the inputs cannot be computed the image stays, with the reason
	// and the command that compares again; it is no install failure.
	fs = &fakeSetup{inputsErr: errors.New("exit status 9")}
	pending, out, err = run(fs)
	if err != nil || len(fs.builds) != 0 || len(fs.imports) != 0 || !strings.Contains(out, "! cannot compare it with this build, so it stays as it is: smith-imagebuild --print-inputs failed") {
		t.Fatalf("no inputs: %v %v\n%s", err, fs.builds, out)
	}
	if len(pending) != 1 || pending[0].Command != "smith install --only image" {
		t.Fatalf("no inputs leaves %v", pending)
	}
}

func TestImageStatusMethodThroughTheDaemon(t *testing.T) {
	h := newCLIHarness(t)
	var out bytes.Buffer
	a := newApp(&out, &out)
	a.configPath = h.configPath
	ctx := context.Background()
	got, err := a.imageStatus(ctx, "smith-runtime:test")
	if err != nil || !got.Present || got.Digest == "" {
		t.Fatalf("present: %+v %v", got, err)
	}
	got, err = a.imageStatus(ctx, "smith-runtime:absent")
	if err != nil || got.Present {
		t.Fatalf("absent: %+v %v", got, err)
	}
}

func TestDeviceNameFromHostname(t *testing.T) {
	cases := map[string]string{
		"devbox":                "devbox",
		"Alice-MacBook.local":   "alice-macbook.local",
		"host name_1":           "host-name_1",
		"-.weird":               "weird",
		"":                      "workstation",
		"ž":                     "workstation",
		strings.Repeat("a", 40): strings.Repeat("a", 32),
	}
	for in, want := range cases {
		if got := deviceName(in); got != want {
			t.Fatalf("deviceName(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestClientStepOffersToRegisterTheKey(t *testing.T) {
	h := newCLIHarness(t)
	ctx := context.Background()
	sshDir := filepath.Join(h.home, ".ssh")
	pub := writeDeviceKey(t, sshDir, "id_ed25519_smith")
	call := func(f setupFlags, stdin string, terminal bool, configPath string) (string, error) {
		fs := &fakeSetup{}
		var out bytes.Buffer
		a := newApp(&out, &out)
		a.configPath = configPath
		env := fs.env("/src/bin/smith")
		env.terminal = func() bool { return terminal }
		a.setupEnv = env
		err := a.offerKeyRegistration(ctx, f, pub, strings.NewReader(stdin))
		return out.String(), err
	}
	keys := func() []controlapi.AccessKey {
		var ks []controlapi.AccessKey
		h.runJSON(&ks, "access", "key", "list")
		return ks
	}

	// --non-interactive alone means no: the manual command, nothing registered.
	out, err := call(setupFlags{nonInteractive: true}, "", true, h.configPath)
	if err != nil || !strings.Contains(out, "smith access key add devbox.local "+pub+" --all-sandboxes") || len(keys()) != 0 {
		t.Fatalf("non-interactive: %v %s", err, out)
	}
	// No terminal and no answer flag: the same, as an instruction.
	if out, err = call(setupFlags{}, "", false, h.configPath); err != nil || len(keys()) != 0 ||
		!strings.Contains(out, "  → register the key once for every sandbox\n    smith access key add devbox.local "+pub+" --all-sandboxes\n") {
		t.Fatalf("no terminal: %v %s", err, out)
	}
	// Asked, answered no.
	if out, err = call(setupFlags{}, "n\n", true, h.configPath); err != nil || len(keys()) != 0 ||
		!strings.Contains(out, "· key registration skipped\n") || !strings.Contains(out, "→ register it later with") {
		t.Fatalf("answered no: %v %s", err, out)
	}
	// --register-key no.
	if out, err = call(setupFlags{registerKey: "no"}, "", true, h.configPath); err != nil || len(keys()) != 0 || !strings.Contains(out, "--register-key no") {
		t.Fatalf("--register-key no: %v %s", err, out)
	}
	// smithd is not reachable yet: skip with the command for later.
	unreachable := writeTemp(t, "config.yaml", "schema_version: 1\nruntime:\n  control_endpoint: unix://"+filepath.Join(t.TempDir(), "none.sock")+"\n")
	if out, err = call(setupFlags{registerKey: "yes"}, "", true, unreachable); err != nil || !strings.Contains(out, "! smithd is not reachable") ||
		!strings.Contains(out, "→ once the host is set up, run") {
		t.Fatalf("unreachable daemon: %v %s", err, out)
	}
	// Over --remote: never.
	{
		var buf bytes.Buffer
		a := newApp(&buf, &buf)
		a.configPath = h.configPath
		a.remote = "home"
		a.setupEnv = (&fakeSetup{}).env("/s")
		if err := a.offerKeyRegistration(ctx, setupFlags{registerKey: "yes"}, pub, strings.NewReader("")); err != nil || !strings.Contains(buf.String(), "never runs over --remote") {
			t.Fatalf("remote: %v %s", err, buf.String())
		}
	}
	// An invalid --device is the caller's mistake.
	if _, err = call(setupFlags{device: "Bad Name"}, "", true, h.configPath); ops.CategoryOf(err) != ops.CategoryInvalidInput {
		t.Fatalf("bad device: %v", err)
	}

	// Asked, Enter accepts: registered under the host's name for all sandboxes.
	if out, err = call(setupFlags{}, "\n", true, h.configPath); err != nil || !strings.Contains(out, "✓ registered SHA256:") || !strings.Contains(out, "as device devbox.local for all sandboxes") {
		t.Fatalf("register: %v %s", err, out)
	}
	ks := keys()
	if len(ks) != 1 || ks[0].Device != "devbox.local" || ks[0].Scope != "all-sandboxes" {
		t.Fatalf("keys = %+v", ks)
	}
	// Again: already registered, no question asked (stdin is empty).
	if out, err = call(setupFlags{}, "", true, h.configPath); err != nil || !strings.Contains(out, "already registered as device devbox.local") || strings.Contains(out, "?") {
		t.Fatalf("second run: %v %s", err, out)
	}

	// Another key under a taken device name: the conflict names --device.
	other := writeDeviceKey(t, t.TempDir(), "other")
	{
		var buf bytes.Buffer
		a := newApp(&buf, &buf)
		a.configPath = h.configPath
		a.setupEnv = (&fakeSetup{}).env("/s")
		err := a.offerKeyRegistration(ctx, setupFlags{registerKey: "yes"}, other, strings.NewReader(""))
		if ops.CategoryOf(err) != ops.CategoryConflict || !strings.Contains(ops.Coerce(err).Remediation, "--device") {
			t.Fatalf("taken device name: %v", err)
		}
		err = a.offerKeyRegistration(ctx, setupFlags{registerKey: "yes", device: "laptop"}, other, strings.NewReader(""))
		if err != nil || len(keys()) != 2 {
			t.Fatalf("--device laptop: %v %s", err, buf.String())
		}
	}
}

// The chain end to end at a terminal: the plan is shown, and a plan with
// blockers stops before sudo is ever offered.
func TestOrchestratedSetupStopsAtBlockersBeforeSudo(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("the chain is for the operator")
	}
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	fs := &fakeSetup{}
	var out, errOut bytes.Buffer
	a := newApp(&out, &errOut)
	a.setupEnv = fs.env("/src/bin/smith")
	root := a.rootCommand()
	root.SetIn(strings.NewReader(strings.Repeat("\n", 40)))
	root.SetArgs([]string{"install", "--remote-access=no", "--herdr=no", "--adapters", "claude", "--lock", testLockPath(t), "--dist", t.TempDir()})
	err := root.Execute()
	if ops.CategoryOf(err) != ops.CategoryPrecondition || !strings.Contains(err.Error(), "blockers") {
		t.Fatalf("err = %v\n%s", err, out.String())
	}
	if !strings.Contains(out.String(), "plan hash:") || len(fs.terminalRuns) != 0 || fs.doctorRuns != 0 {
		t.Fatalf("output:\n%s\nruns %v", out.String(), fs.terminalRuns)
	}
	if !strings.HasPrefix(errOut.String(), "smith install · host, client, image, then doctor\n\nHost · plan, review and the root step through sudo\n") ||
		!strings.Contains(errOut.String(), "✓ reviewed answers saved in") {
		t.Fatalf("stderr:\n%s", errOut.String())
	}
}

func TestSetupRefusesPhaseSelectionsItCannotRun(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	for _, args := range [][]string{
		{"install", "--only", "bogus"},
		{"--json", "install", "--only", "image"},
		{"install", "--only", "host", "--non-interactive"},
		{"uninstall", "--only", "host"},
		{"install", "--only", "image", "--apply", "--approved", "x"},
	} {
		var out, errOut bytes.Buffer
		if code := run(args, &out, &errOut); code != ops.CategoryInvalidInput.ExitCode() {
			t.Fatalf("%v: exit %d, want invalid_input\n%s%s", args, code, out.String(), errOut.String())
		}
	}
}

// With --only client,image the host step is skipped entirely and doctor
// closes the run, followed by what to do next.
func TestChainWithoutTheHostStepRunsClientImageAndDoctor(t *testing.T) {
	h := newCLIHarness(t)
	pub := writeDeviceKey(t, filepath.Join(h.home, ".ssh"), "id_ed25519_smith")
	_ = pub
	self, _ := sourceTree(t, true)
	current := testInputs("h1")
	h.be.SetImageLabels("smith-runtime:test", current.Labels())
	fs := &fakeSetup{inputs: current}
	var out, errOut bytes.Buffer
	a := newApp(&out, &errOut)
	a.setupEnv = fs.env(self)
	root := a.rootCommand()
	root.SetIn(strings.NewReader("\n"))
	root.SetArgs([]string{"--config", h.configPath, "install", "--only", "client,image", "--lock", writeLock(t, "test"), "--no-ssh-config"})
	if err := root.Execute(); err != nil {
		t.Fatalf("%v\n%s", err, errOut.String())
	}
	s := errOut.String()
	last := 0
	for _, want := range []string{"smith install · client, image, then doctor", "Client · SSH key", "✓ registered", "Image · runtime image",
		"matches this build; nothing to build", "Doctor · checking the host", "Next\n  smith up "} {
		i := strings.Index(s[last:], want)
		if i < 0 {
			t.Fatalf("missing %q, in this order, in:\n%s", want, s)
		}
		last += i
	}
	if strings.Contains(s, "Host ·") || len(fs.terminalRuns) != 0 || fs.doctorRuns != 1 || out.Len() != 0 {
		t.Fatalf("host step, sudo or stdout output in a client,image run:\n%s\nstdout: %s", s, out.String())
	}
}

// TestTreeLockPathFindsTheLockOfTheSourceTree: a bin/smith of a build tree
// finds images/versions.lock.yaml next to bin/, through a symlink too; an
// installed smith (no images/ above its directory) finds nothing and setup
// falls back to runtime.image_lock (ADR-0018 section 7).
func TestTreeLockPathFindsTheLockOfTheSourceTree(t *testing.T) {
	root := t.TempDir()
	for _, d := range []string{"bin", "images"} {
		if err := os.MkdirAll(filepath.Join(root, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	self := filepath.Join(root, "bin", "smith")
	lock := filepath.Join(root, "images", "versions.lock.yaml")
	for _, p := range []string{self, lock} {
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	link := filepath.Join(t.TempDir(), "smith")
	if err := os.Symlink(self, link); err != nil {
		t.Fatal(err)
	}
	for _, exe := range []string{self, link} {
		a := newApp(io.Discard, io.Discard)
		a.setupEnv = (&fakeSetup{}).env(exe)
		if got := a.treeLockPath(); got != lock {
			t.Fatalf("treeLockPath(%s) = %q, want %q", exe, got, lock)
		}
	}
	installed := filepath.Join(t.TempDir(), "bin", "smith")
	if err := os.MkdirAll(filepath.Dir(installed), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(installed, []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	a := newApp(io.Discard, io.Discard)
	a.setupEnv = (&fakeSetup{}).env(installed)
	if got := a.treeLockPath(); got != "" {
		t.Fatalf("an installed smith has no tree lock, got %q", got)
	}
}

// TestInstallTakesTheBinariesOfTheTreeItRunsFrom: the reference host, 11 October 2026.
// The last install came from the main checkout; `bin/smith install` from a
// worktree planned that checkout's old binaries next to the worktree's lock,
// so the apply changed the lock and left the old smithd running.
func TestInstallTakesTheBinariesOfTheTreeItRunsFrom(t *testing.T) {
	root := t.TempDir()
	for _, d := range []string{"bin", "images"} {
		if err := os.MkdirAll(filepath.Join(root, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	self := filepath.Join(root, "bin", "smith")
	for _, p := range []string{self, filepath.Join(root, "images", "versions.lock.yaml")} {
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	saved := &reviewedPlan{DistDir: "/home/op/smith/bin"}
	a := newApp(io.Discard, io.Discard)
	a.setupEnv = (&fakeSetup{}).env(self)
	for _, c := range []struct {
		name, explicit string
		apply          bool
		saved          *reviewedPlan
		want           string
	}{
		{"a new plan from a tree", "", false, saved, filepath.Join(root, "bin")},
		{"an apply keeps the reviewed plan", "", true, saved, saved.DistDir},
		{"--dist wins", "/opt/dist", false, saved, "/opt/dist"},
	} {
		if got := a.installDistDir(c.explicit, c.apply, c.saved); got != c.want {
			t.Errorf("%s: dist = %q, want %q", c.name, got, c.want)
		}
	}

	installed := filepath.Join(t.TempDir(), "smith")
	if err := os.WriteFile(installed, []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	a.setupEnv = (&fakeSetup{}).env(installed)
	if got := a.installDistDir("", false, saved); got != saved.DistDir {
		t.Errorf("an installed smith: dist = %q, want the remembered %q", got, saved.DistDir)
	}
	if got := a.installDistDir("", false, nil); got != "" {
		t.Errorf("an installed smith without a reviewed plan: dist = %q, want its own directory", got)
	}
}

// --reapply (ADR-0018 §11) repeats the reviewed plan with a newer build. It
// is the chain with the host phase, and the answers are the saved plan's,
// so every flag that would ask for something else is refused.
func TestReapplyAllowedOnlyInTheChainWithTheHostPhaseAndNoAnswerFlags(t *testing.T) {
	all, _ := parsePhases(nil, false)
	if err := reapplyAllowed(setupFlags{reapply: true}, true, all); err != nil {
		t.Fatalf("the whole chain: %v", err)
	}
	if err := reapplyAllowed(setupFlags{reapply: true}, true, phaseSet{phaseHost: true, phaseImage: true}); err != nil {
		t.Fatalf("--only host,image: %v", err)
	}
	for name, c := range map[string]struct {
		f      setupFlags
		orch   bool
		phases phaseSet
		want   string
	}{
		"not orchestrated": {setupFlags{reapply: true}, false, nil, "needs the operator"},
		"--only client":    {setupFlags{reapply: true}, true, phaseSet{phaseClient: true}, "--only has to include host"},
		"an answer flag":   {setupFlags{reapply: true, adapters: "claude"}, true, nil, "excludes --remote-access"},
	} {
		err := reapplyAllowed(c.f, c.orch, c.phases)
		if ops.CategoryOf(err) != ops.CategoryInvalidInput || !strings.Contains(err.Error(), c.want) {
			t.Fatalf("%s: %v, want invalid_input with %q", name, err, c.want)
		}
	}
}

func TestReapplyUnchangedComparesTheHashAndNamesTheSections(t *testing.T) {
	plan := testPlan()
	if err := reapplyUnchanged(&reviewedPlan{Hash: plan.Hash()}, plan); err != nil {
		t.Fatalf("the same hash: %v", err)
	}
	other := testPlan()
	other.Steps = append(other.Steps, setup.Step{ID: "binaries"})
	err := reapplyUnchanged(&reviewedPlan{Hash: other.Hash(), Sections: other.Sections()}, plan)
	if ops.CategoryOf(err) != ops.CategoryPrecondition || !strings.Contains(err.Error(), "steps changed") ||
		!strings.Contains(err.(*ops.Error).Remediation, "without --reapply") {
		t.Fatalf("a changed plan: %v", err)
	}
	// A plan saved before the sections existed still refuses, without naming a part.
	err = reapplyUnchanged(&reviewedPlan{Hash: other.Hash()}, plan)
	if ops.CategoryOf(err) != ops.CategoryPrecondition || strings.Contains(err.Error(), " changed:") {
		t.Fatalf("a plan without sections: %v", err)
	}
}

// Under --reapply the host phase runs sudo without the question: the
// command shows, the root step's events render as before, and a host that
// already matches the build is left alone.
func TestHostPhaseUnderReapplyRunsSudoWithoutAsking(t *testing.T) {
	t.Setenv("SMITH_CONFIG", "/etc/smith/config.yaml")
	plan := testPlan()
	f := setupFlags{statePath: setup.DefaultStatePath, reapply: true}
	fs := &fakeSetup{terminalOutput: `{"e":"step","status":"ok","text":"setup applied; state written to /var/lib/smith-setup/setup-state.json"}` + "\n" + `{"e":"stop"}` + "\n"}
	var out bytes.Buffer
	a := newApp(&out, &out)
	a.configPath = "/home/op/.config/smith/config.yaml"
	a.setupEnv = fs.env("/src/bin/smith")
	// stdin holds a "no", which must not be read.
	if err := a.hostPhase(context.Background(), f, nil, plan, nil, nil, strings.NewReader("n\n")); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	want := []string{"sudo", "/src/bin/smith", "install", "--apply", "--approved", plan.Hash(), "--ui-events"}
	if len(fs.terminalRuns) != 1 || !reflect.DeepEqual(fs.terminalRuns[0], want) {
		t.Fatalf("sudo argv = %v", fs.terminalRuns)
	}
	s := out.String()
	if strings.Contains(s, "? Apply this plan now?") || !strings.Contains(s, "· running sudo /src/bin/smith install --apply --approved "+plan.Hash()+"\n") ||
		!strings.Contains(s, "✓ setup applied") || !strings.Contains(s, "✓ root step applied") || strings.Contains(s, "--ui-events") {
		t.Fatalf("reapply output:\n%s", s)
	}

	// Already applied with these binaries: nothing runs, the chain goes on.
	fs = &fakeSetup{}
	out.Reset()
	a = newApp(&out, &out)
	a.setupEnv = fs.env("/src/bin/smith")
	prev := &setup.State{PlanHash: plan.Hash(), UpdatedAt: time.Now()}
	if err := a.hostPhase(context.Background(), f, nil, plan, prev, nil, strings.NewReader("")); err != nil || len(fs.terminalRuns) != 0 || !strings.Contains(out.String(), "already matches this plan") {
		t.Fatalf("up-to-date host: %v %v %s", err, fs.terminalRuns, out.String())
	}
}

// At the command level --reapply needs a saved plan, refuses a plan that
// changed since its review without printing it, and prints the plan only
// when it has blockers, which are then the only thing new to read.
func TestReapplyNeedsAnUnchangedReviewedPlan(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("the chain is for the operator")
	}
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	lock, dist := testLockPath(t), t.TempDir()
	install := func(args ...string) (string, string, error) {
		fs := &fakeSetup{}
		var out, errOut bytes.Buffer
		a := newApp(&out, &errOut)
		a.setupEnv = fs.env("/src/bin/smith")
		root := a.rootCommand()
		root.SetIn(strings.NewReader(strings.Repeat("\n", 40)))
		root.SetArgs(append([]string{"install"}, args...))
		err := root.Execute()
		if len(fs.terminalRuns) != 0 {
			t.Fatalf("%v ran sudo: %v", args, fs.terminalRuns)
		}
		return out.String(), errOut.String(), err
	}

	// Nothing reviewed yet.
	out, _, err := install("--reapply")
	if ops.CategoryOf(err) != ops.CategoryPrecondition || !strings.Contains(err.Error(), "no saved plan was found") || out != "" {
		t.Fatalf("without a saved plan: %v\n%s", err, out)
	}
	for _, args := range [][]string{{"--reapply", "--only", "client,image"}, {"--reapply", "--adapters", "claude"}} {
		if _, _, err := install(args...); ops.CategoryOf(err) != ops.CategoryInvalidInput {
			t.Fatalf("%v: %v, want invalid_input", args, err)
		}
	}

	// Review a plan (its blockers do not matter for the review itself).
	var planOut, planErr bytes.Buffer
	if code := run([]string{"--json", "install", "--non-interactive", "--remote-access=no", "--lock", lock, "--dist", dist}, &planOut, &planErr); code != 0 {
		t.Fatalf("plan: exit %d %s", code, planErr.String())
	}
	var reviewed struct {
		Hash string `json:"hash"`
	}
	if err := json.Unmarshal(planOut.Bytes(), &reviewed); err != nil {
		t.Fatal(err)
	}

	// Another lock (the same one with another tag) changes the steps:
	// refused, and the plan is not printed.
	data, err := os.ReadFile(lock)
	if err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(t.TempDir(), "versions.lock.yaml")
	if err := os.WriteFile(other, []byte(strings.Replace(string(data), "tag: test", "tag: other", 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	out, _, err = install("--reapply", "--lock", other, "--dist", dist)
	if ops.CategoryOf(err) != ops.CategoryPrecondition || !strings.Contains(err.Error(), "the plan changed since it was reviewed") || out != "" {
		t.Fatalf("a changed plan: %v\n%s", err, out)
	}

	// The same inputs: the plan is the reviewed one. This host has blockers,
	// so they are shown with the plan and the root step is refused, as in
	// every chain; the saved plan now names this build.
	out, errOut, err := install("--reapply", "--dist", dist)
	if ops.CategoryOf(err) != ops.CategoryPrecondition || !strings.Contains(err.Error(), "blockers") {
		t.Fatalf("an unchanged plan with blockers: %v\n%s%s", err, out, errOut)
	}
	if !strings.Contains(out, "plan hash: "+reviewed.Hash) || strings.Contains(errOut, "the plan is unchanged") || strings.Contains(errOut, "reviewed answers saved") {
		t.Fatalf("with blockers the plan is printed, nothing else:\n%s%s", out, errOut)
	}
	saved, err := loadReviewedPlan(reviewedPlanPath(setupPlanFile))
	if err != nil || saved.Hash != reviewed.Hash || saved.Binary != "/src/bin/smith" && saved.Binary == "" {
		t.Fatalf("saved plan after reapply: %+v %v", saved, err)
	}
}
