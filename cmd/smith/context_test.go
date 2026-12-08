package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/darkodemic/smith/internal/bindings"
	"github.com/darkodemic/smith/internal/sandbox"
)

// contextSeams gives a test its own bindings file, working directory and
// terminal answer, and restores the package seams afterwards.
func contextSeams(t *testing.T, dir string, terminal bool) {
	t.Helper()
	t.Setenv("SMITH_BINDINGS", filepath.Join(t.TempDir(), "bindings.yaml"))
	t.Setenv("SMITH_PROJECT", "")
	oldWD, oldTTY := workingDir, interactiveTerminal
	workingDir = func() (string, error) { return dir, nil }
	interactiveTerminal = func() bool { return terminal }
	t.Cleanup(func() { workingDir, interactiveTerminal = oldWD, oldTTY })
}

func setWorkingDir(dir string) { workingDir = func() (string, error) { return dir, nil } }

// execIn runs the CLI with stdin and captures what it would exec.
func (h *cliHarness) execIn(stdin string, args ...string) (string, string, [][]string, error) {
	h.t.Helper()
	var out, errOut bytes.Buffer
	app := newApp(&out, &errOut)
	app.stdin = strings.NewReader(stdin)
	var argv [][]string
	app.execFn = func(a []string) error { argv = append(argv, a); return nil }
	root := app.rootCommand()
	root.SetArgs(append([]string{"--config", h.configPath}, args...))
	err := root.Execute()
	return out.String(), errOut.String(), argv, err
}

func (h *cliHarness) mustFail(want string, args ...string) string {
	h.t.Helper()
	out, errOut, code := h.run(args...)
	if code == 0 || !strings.Contains(errOut+out, want) {
		h.t.Fatalf("smith %s: exit %d, want failure with %q\nstdout: %s\nstderr: %s", strings.Join(args, " "), code, want, out, errOut)
	}
	return errOut
}

// TestProjectContextEndToEnd covers ADR-0018 D1, D2, D3, D6 and D7 through
// the CLI: binding, defaults, numbered names, numbers and omitted names,
// and the filtered list.
func TestProjectContextEndToEnd(t *testing.T) {
	h := newCLIHarness(t)
	work := filepath.Join(h.home, "Projects", "my-project")
	if err := os.MkdirAll(filepath.Join(work, "services", "api"), 0o700); err != nil {
		t.Fatal(err)
	}
	contextSeams(t, work, false)

	// Binding a project that does not exist is refused before any write.
	h.mustFail("not registered", "project", "use", "my-project")
	if _, err := os.Stat(os.Getenv("SMITH_BINDINGS")); !os.IsNotExist(err) {
		t.Fatal("a refused binding must not write the file")
	}
	h.mustRun("project", "add", "my-project")
	if out := h.mustRunAll("project", "use", "my-project"); !strings.Contains(out, "✓ bound ~/Projects/my-project to project my-project\n") || !strings.Contains(out, "Next\n  smith up ") {
		t.Fatalf("use = %s", out)
	}
	f, err := bindings.Load(os.Getenv("SMITH_BINDINGS"))
	canon, _ := bindings.CanonicalDir(work)
	if err != nil || len(f.Bindings) != 1 || f.Bindings[0].Dir != canon || f.Bindings[0].Project != "my-project" || f.Bindings[0].Remote != "" {
		t.Fatalf("bindings = %+v %v", f, err)
	}
	// The binding applies in subfolders; `project use` explains itself.
	setWorkingDir(filepath.Join(work, "services", "api"))
	if out := h.mustRun("project", "use"); out != "project:  my-project\nsource:   binding ~/Projects/my-project\n" {
		t.Fatalf("use without args = %q", out)
	}
	setWorkingDir(work)

	// Defaults: the agent is validated against the daemon's adapters.
	h.mustFail("not available", "project", "set", "my-project", "--agent", "nope")
	h.mustFail("a setting is required and there is no terminal to ask on", "project", "set", "my-project")
	if out := h.mustRun("-v", "project", "set", "my-project", "--agent", "fake", "--memory-max", "1GiB"); !strings.Contains(out, "create defaults") || !strings.Contains(out, "agent fake, memory-max 1GiB") {
		t.Fatalf("set = %s", out)
	}

	// Nameless creates take the project's numbers and its default agent.
	var info sandbox.SandboxInfo
	h.runJSON(&info, "create")
	if info.Sandbox.Name != "my-project-1" || info.Sandbox.Project != "my-project" {
		t.Fatalf("first create = %+v", info.Sandbox)
	}
	_, errOut, code := h.run("create")
	if code != 0 || !strings.Contains(errOut, "smith create · project my-project (binding ~/Projects/my-project)") {
		t.Fatalf("second create: %d %s", code, errOut)
	}
	// An explicit --project wins over the binding.
	h.runJSON(&info, "create", "--project", "zeta", "--agent", "fake")
	if info.Sandbox.Name != "zeta-1" {
		t.Fatalf("zeta create = %+v", info.Sandbox)
	}

	// The list is the project's, with numbers; --all shows everything.
	list := h.mustRun("list")
	if !strings.Contains(list, "my-project-1") || !strings.Contains(list, "my-project-2") || strings.Contains(list, "zeta-1") || !strings.HasPrefix(list, "N ") {
		t.Fatalf("list = %s", list)
	}
	var rows []sandbox.Summary
	h.runJSON(&rows, "list")
	if len(rows) != 2 || rows[0].Project != "my-project" {
		t.Fatalf("list json = %+v", rows)
	}
	if all := h.mustRun("list", "--all"); !strings.Contains(all, "zeta-1") {
		t.Fatalf("list --all = %s", all)
	}
	h.runJSON(&rows, "list", "--project", "zeta")
	if len(rows) != 1 || rows[0].Name != "zeta-1" {
		t.Fatalf("list --project zeta = %+v", rows)
	}

	// A number names a sandbox of the project; an omitted name needs a
	// project with exactly one.
	h.runJSON(&info, "inspect", "2")
	if info.Sandbox.Name != "my-project-2" {
		t.Fatalf("inspect 2 = %s", info.Sandbox.Name)
	}
	h.mustFail("has 2 sandboxes: my-project-1, my-project-2", "inspect")
	// destroy needs its argument, even in a context, when no terminal can ask.
	h.mustFail("the sandbox is required and there is no terminal to ask on", "destroy")
	h.mustRun("destroy", "2", "--purge", "--yes")
	h.runJSON(&info, "inspect")
	if info.Sandbox.Name != "my-project-1" {
		t.Fatalf("inspect without a name = %s", info.Sandbox.Name)
	}
	// The purged number is free again.
	h.runJSON(&info, "create")
	if info.Sandbox.Name != "my-project-2" {
		t.Fatalf("reused number = %s", info.Sandbox.Name)
	}

	// Clearing the binding ends the context: a number is a literal name.
	if out := h.mustRunAll("project", "use", "--clear"); !strings.Contains(out, "✓ removed the binding of ~/Projects/my-project to project my-project") {
		t.Fatalf("clear = %s", out)
	}
	h.mustFail("sandbox 1 not found", "inspect", "1")
	h.mustFail("no project context", "inspect")
	h.mustFail("has no binding of its own", "project", "use", "--clear")
	if all := h.mustRun("list"); !strings.Contains(all, "zeta-1") {
		t.Fatalf("list outside a context = %s", all)
	}
	// SMITH_PROJECT is a context of its own.
	t.Setenv("SMITH_PROJECT", "my-project")
	h.runJSON(&info, "inspect", "1")
	if info.Sandbox.Name != "my-project-1" {
		t.Fatalf("SMITH_PROJECT inspect = %s", info.Sandbox.Name)
	}
}

// TestCreateWithoutAgentOrProject keeps the old early refusal: without a
// project nothing can supply the agent, so nothing connects.
func TestCreateWithoutAgentOrProject(t *testing.T) {
	h := newCLIHarness(t)
	contextSeams(t, t.TempDir(), false)
	// The remediation names the two ways to give the create a project,
	// so that a freshly set project default is not read as broken.
	noProject := h.mustFail("--agent is required", "create", "x")
	for _, want := range []string{"this one has none", "--project NAME", "smith project use NAME"} {
		if !strings.Contains(noProject, want) {
			t.Fatalf("remediation lacks %q:\n%s", want, noProject)
		}
	}
	h.mustFail("a sandbox needs a NAME, or a project", "create")
	// A registered project without a default agent: the daemon answers
	// and names both ways out.
	h.mustRun("project", "add", "bare")
	errOut := h.mustFail("no agent chosen", "create", "--project", "bare")
	if !strings.Contains(errOut, "smith project set bare --agent claude") {
		t.Fatalf("remediation = %s", errOut)
	}
}

// TestUpWithoutATerminal covers ADR-0018 D4 in scripts: no attach, a hint,
// the warning from three running sandboxes on, and the refusals.
func TestUpWithoutATerminal(t *testing.T) {
	h := newCLIHarness(t)
	work := filepath.Join(h.home, "Projects", "app")
	if err := os.MkdirAll(work, 0o700); err != nil {
		t.Fatal(err)
	}
	contextSeams(t, work, false)
	h.mustFail("no project is bound to ~/Projects/app", "up")
	h.mustRun("project", "add", "app")
	h.mustRun("project", "use", "app")
	h.mustRun("project", "set", "app", "--agent", "fake")
	task := filepath.Join(t.TempDir(), "task.md")
	if err := os.WriteFile(task, []byte("fix it"), 0o600); err != nil {
		t.Fatal(err)
	}
	h.mustFail("exclusive", "up", "--task", "fix it", "--task-file", task)
	// The argument is the name; a task typed there out of habit is told
	// where it goes, and nothing is created.
	h.mustFail("a task goes into --task", "up", "fix the flaky test")
	h.mustFail("bare number", "up", "7")
	h.mustFail("--on-mismatch", "up", "--on-mismatch", "maybe")

	out, errOut, code := h.run("up", "--task", "fix the flaky test")
	if code != 0 {
		t.Fatalf("up: %d\n%s\n%s", code, out, errOut)
	}
	if !strings.Contains(errOut, "created app-1") || !strings.Contains(errOut, "started app-1 (fake, new conversation, task handed over)") {
		t.Fatalf("up output = %s", errOut)
	}
	if !strings.Contains(errOut, "smith attach 1    back to this sandbox later") || strings.Contains(errOut, "attaching") {
		t.Fatalf("up must not attach without a terminal: %s", errOut)
	}
	var info sandbox.SandboxInfo
	h.runJSON(&info, "inspect", "1")
	if info.Sandbox.ObservedRuntimeState != string(sandbox.RuntimeRunning) || info.Task == nil || info.Task.Bytes != len("fix the flaky test") {
		t.Fatalf("after up: state %s task %+v", info.Sandbox.ObservedRuntimeState, info.Task)
	}
	for range 2 {
		h.mustRun("up", "--no-attach")
	}
	_, errOut, code = h.run("up", "--no-attach")
	if code != 0 || !strings.Contains(errOut, "! project app already has 3 running sandboxes (app-1, app-2, app-3)") {
		t.Fatalf("fourth up: %d %s", code, errOut)
	}
	// JSON mode prints the sandbox envelope and never attaches.
	h.runJSON(&info, "up", "--project", "app")
	if info.Sandbox.Name != "app-5" {
		t.Fatalf("json up = %s", info.Sandbox.Name)
	}
	// A NAME names the sandbox in the project; without --task the agent
	// starts with no prompt, and a taken name is refused.
	var named sandbox.SandboxInfo
	h.runJSON(&named, "up", "review-x")
	if named.Sandbox.Name != "review-x" || named.Sandbox.Project != "app" || named.Task != nil {
		t.Fatalf("named up = %s project %s task %+v", named.Sandbox.Name, named.Sandbox.Project, named.Task)
	}
	h.mustFail("smith attach review-x", "up", "review-x", "--no-attach")
}

// TestUpAttachesOnATerminal: on a terminal up hands the terminal over, and
// attach later resumes a stopped sandbox before attaching.
func TestUpAttachesOnATerminal(t *testing.T) {
	h := newCLIHarness(t)
	sshDir := filepath.Join(h.home, ".ssh")
	pub := writeDeviceKey(t, sshDir, "id_ed25519_smith")
	work := filepath.Join(h.home, "Projects", "app")
	if err := os.MkdirAll(work, 0o700); err != nil {
		t.Fatal(err)
	}
	contextSeams(t, work, true)
	h.mustRun("project", "add", "app")
	h.mustRun("project", "use", "app")
	h.mustRun("project", "set", "app", "--agent", "fake")
	h.mustRun("access", "key", "add", "laptop", pub, "--all-sandboxes")

	_, errOut, argv, err := h.execIn("", "up", "--ssh")
	if err != nil {
		t.Fatalf("up: %v\n%s", err, errOut)
	}
	if len(argv) != 1 || !strings.Contains(strings.Join(argv[0], " "), "-- smith-app-1 /usr/local/bin/herdr") {
		t.Fatalf("up argv = %v\n%s", argv, errOut)
	}

	h.mustRun("stop", "1")
	// --no-resume leaves the sandbox stopped and fails like before.
	if _, errOut, _, err := h.execIn("", "attach", "--no-resume", "--ssh"); err == nil || !strings.Contains(err.Error()+errOut, "not running") {
		t.Fatalf("attach --no-resume on a stopped sandbox = %v %s", err, errOut)
	}
	_, errOut, argv, err = h.execIn("", "attach", "--ssh")
	if err != nil {
		t.Fatalf("attach: %v\n%s", err, errOut)
	}
	if !strings.Contains(errOut, "✓ resumed app-1, same conversation") || len(argv) != 1 {
		t.Fatalf("attach after stop: argv %v\n%s", argv, errOut)
	}
	h.mustRun("pause", "1")
	_, errOut, _, err = h.execIn("", "attach", "1", "--ssh")
	if err != nil || !strings.Contains(errOut, "✓ unpaused app-1") {
		t.Fatalf("attach after pause: %v\n%s", err, errOut)
	}
}

// TestUpOffersInitAndInitYes covers ADR-0018 D5: init registers the project
// with the scanned repositories, records the agent, grants the default
// profile and the matching git-forge profile, and binds the folder; up in an
// unbound folder offers it on a terminal.
func TestUpOffersInitAndInitYes(t *testing.T) {
	h := newCLIHarness(t)
	work := filepath.Join(h.home, "Projects", "My Shop")
	api := mkClone(t, work, "api")
	web := mkClone(t, work, "web")
	_, _ = gitForgeSeams(t, map[string]string{api: "git@github.com:acme/api.git", web: "https://github.com/acme/web"})
	contextSeams(t, work, false)

	// Without a terminal init needs --yes.
	h.mustFail("pass --yes", "init")

	h.mustRunStdin("sk-ant-oat01-FAKE\n", "auth", "add", "claude-alice", "--credential", "setup-token", "--secret-stdin")
	h.mustRun("auth", "default", "set", "claude", "--profile", "claude-alice")
	h.mustRunStdin("github_pat_FAKE\n", "auth", "add", "gh-work", "--type", "git-forge", "--repo", "https://github.com/acme/api", "--secret-stdin", "--no-open")
	h.mustRunStdin("glpat-FAKE\n", "auth", "add", "gl-other", "--type", "git-forge", "--host", "gitlab", "--secret-stdin", "--no-open")

	var rep initReport
	h.runJSON(&rep, "init", "--yes")
	if rep.Project != "my-shop" || !rep.Created || strings.Join(rep.Repos, ",") != "api,web" || rep.Agent != "claude" ||
		strings.Join(rep.Granted, ",") != "claude-alice,gh-work" {
		t.Fatalf("init report = %+v", rep)
	}
	show := h.mustRun("project", "show", "my-shop")
	if !strings.Contains(show, "agent claude") || !strings.Contains(show, "claude-alice") || !strings.Contains(show, "gh-work") || strings.Contains(show, "gl-other") {
		t.Fatalf("show after init = %s", show)
	}
	if out := h.mustRun("project", "use"); !strings.HasPrefix(out, "project:  my-shop\n") {
		t.Fatalf("binding after init = %s", out)
	}
	// A second init changes nothing and offers nothing.
	h.runJSON(&rep, "init", "--yes")
	if rep.Created || len(rep.Granted) != 0 {
		t.Fatalf("second init = %+v", rep)
	}

	// On a terminal, up in an unbound folder offers init, which asks.
	other := filepath.Join(h.home, "Projects", "tool")
	if err := os.MkdirAll(other, 0o700); err != nil {
		t.Fatal(err)
	}
	setWorkingDir(other)
	interactiveTerminal = func() bool { return true }
	// Answers: run init? yes; name: default; register? yes; agent: 3 (fake,
	// chosen from the list); then up continues without asking for grants
	// (fake has none). --no-attach keeps the test off ssh.
	out, errOut, _, err := h.execIn("\n\n\n3\n", "up", "--no-attach")
	if err != nil {
		t.Fatalf("up with init: %v\n%s\n%s", err, out, errOut)
	}
	if !strings.Contains(errOut, "? No project is bound to ~/Projects/tool. Run smith init here now? [Y/n]") || !strings.Contains(errOut, "✓ registered project tool") ||
		!strings.Contains(errOut, "→ ~/Projects/tool holds no git repository: `smith up` in this folder copies its files into each new sandbox over SSH") ||
		!strings.Contains(errOut, "? Register project tool? [Y/n]") ||
		!strings.Contains(errOut, "✓ bound ~/Projects/tool to project tool") || !strings.Contains(errOut, "smith attach 1") ||
		strings.Contains(errOut, "smith up    a new sandbox") || !strings.Contains(errOut, "· nothing to transfer") {
		t.Fatalf("up with init:\nstdout: %s\nstderr: %s", out, errOut)
	}
	// Declining the offer stops with the explanation.
	setWorkingDir(t.TempDir())
	if _, errOut, _, err := h.execIn("n\n", "up", "--no-attach"); err == nil || !strings.Contains(err.Error(), "no project is bound") {
		t.Fatalf("declined init = %v %s", err, errOut)
	}
}

// TestInitSaysWhatTravelsWithUp: a checkout without origin is no project
// repository, so init says that `smith up` copies it instead of offering a
// project "without repositories"; next to checkouts with an origin, both
// are named for what they are.
func TestInitSaysWhatTravelsWithUp(t *testing.T) {
	h := newCLIHarness(t)
	alone := mkClone(t, filepath.Join(h.home, "Projects"), "trial")
	mixed := filepath.Join(h.home, "Projects", "shop")
	api := mkClone(t, mixed, "api")
	mkClone(t, mixed, "tool")
	_, _ = gitForgeSeams(t, map[string]string{api: "https://github.com/acme/api"})
	contextSeams(t, alone, true)

	// Answers: name: default; register? yes; agent: 3 (fake, from the list).
	_, errOut, _, err := h.execIn("\n\n3\n", "init")
	if err != nil {
		t.Fatalf("init: %v\n%s", err, errOut)
	}
	for _, want := range []string{
		"→ ~/Projects/trial is a git repository without origin: `smith up` in this folder copies it into each new sandbox over SSH, with its history and uncommitted files",
		"? Register project trial? [Y/n]",
		"✓ registered project trial",
	} {
		if !strings.Contains(errOut, want) {
			t.Fatalf("init lacks %q:\n%s", want, errOut)
		}
	}
	if strings.Contains(errOut, "without repositories") || strings.Contains(errOut, "no git checkouts") {
		t.Fatalf("init calls a local repository no repository:\n%s", errOut)
	}

	setWorkingDir(mixed)
	_, errOut, _, err = h.execIn("\n\n3\n", "init")
	if err != nil {
		t.Fatalf("init: %v\n%s", err, errOut)
	}
	for _, want := range []string{
		"→ repositories with an origin under ~/Projects/shop, recorded in the project:",
		"api                  https://github.com/acme/api",
		"→ ~/Projects/shop/tool is a git repository without origin: `smith up` in this folder copies it",
		"? Register project shop with 1 repository? [Y/n]",
	} {
		if !strings.Contains(errOut, want) {
			t.Fatalf("init lacks %q:\n%s", want, errOut)
		}
	}
}

// TestInitAsksNoForSeveralRepositories: a scan that found more than one
// repository with an origin is offered with no as the default, so a folder
// of many projects is not registered on Enter; --yes still accepts it.
func TestInitAsksNoForSeveralRepositories(t *testing.T) {
	h := newCLIHarness(t)
	shop := filepath.Join(h.home, "Projects", "shop")
	api := mkClone(t, shop, "api")
	web := mkClone(t, shop, "web")
	_, _ = gitForgeSeams(t, map[string]string{api: "https://github.com/acme/api", web: "https://github.com/acme/web"})
	contextSeams(t, shop, true)

	// Answers: name: default; register? Enter.
	_, errOut, _, err := h.execIn("\n\n", "init")
	if err == nil || !strings.Contains(errOut, "? Found 2 git repositories. Register project shop with all 2? [y/N]") || !strings.Contains(err.Error(), "project not registered") {
		t.Fatalf("Enter on two repositories = %v\n%s", err, errOut)
	}
	// Answers: name: default; register? y; agent: 3 (fake, from the list).
	if _, errOut, _, err = h.execIn("\ny\n3\n", "init"); err != nil || !strings.Contains(errOut, "✓ registered project shop") {
		t.Fatalf("yes on two repositories = %v\n%s", err, errOut)
	}
}

func TestSuggestProjectName(t *testing.T) {
	for in, want := range map[string]string{
		"my-project": "my-project", "My Shop": "my-shop", "__x__": "x", "API_v2.1": "api-v2-1", "...": "",
		strings.Repeat("a", 60): strings.Repeat("a", 48),
	} {
		if got := suggestProjectName(in); got != want {
			t.Errorf("suggestProjectName(%q) = %q, want %q", in, got, want)
		}
	}
	if numberOf("app-12", "app") != "12" || numberOf("app-x", "app") != "" || numberOf("apps-1", "app") != "" || numberOf("app-1", "") != "" {
		t.Fatal("numberOf")
	}
	if !isNumber("7") || isNumber("") || isNumber("7a") || isNumber("1234567890") {
		t.Fatal("isNumber")
	}
}
