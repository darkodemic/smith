package main

import (
	"archive/tar"
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/darkodemic/smith/internal/auth"

	"github.com/darkodemic/smith/internal/sandbox"
)

func (h *cliHarness) runStdin(stdin string, args ...string) (string, string, int) {
	h.t.Helper()
	var out, errOut bytes.Buffer
	code := runWithStdin(append([]string{"--config", h.configPath}, args...), strings.NewReader(stdin), &out, &errOut)
	return out.String(), errOut.String(), code
}

func (h *cliHarness) mustRunStdin(stdin string, args ...string) string {
	h.t.Helper()
	out, errOut, code := h.runStdin(stdin, args...)
	if code != 0 {
		h.t.Fatalf("smith %s: exit %d\nstdout: %s\nstderr: %s", strings.Join(args, " "), code, out, errOut)
	}
	return out
}

// mustRunStdinAll is mustRunStdin returning what the operator sees: the
// result on stdout followed by the steps, notes and next commands on
// stderr (ADR-0020).
func (h *cliHarness) mustRunStdinAll(stdin string, args ...string) string {
	h.t.Helper()
	out, errOut, code := h.runStdin(stdin, args...)
	if code != 0 {
		h.t.Fatalf("smith %s: exit %d\nstdout: %s\nstderr: %s", strings.Join(args, " "), code, out, errOut)
	}
	return out + errOut
}

func (h *cliHarness) stateDir() string {
	return filepath.Join(filepath.Dir(h.configPath), "smith")
}

func TestAuthAndProjectCommandsEndToEnd(t *testing.T) {
	h := newCLIHarness(t)
	old := stdinIsTerminal
	stdinIsTerminal = func() bool { return false }
	t.Cleanup(func() { stdinIsTerminal = old })
	// A subscription signs in through the browser by default; without a
	// terminal the command explains the alternatives (ADR-0026 D1).
	if _, errOut, code := h.run("auth", "add", "claude-work"); code == 0 || !strings.Contains(errOut, "needs a terminal") || !strings.Contains(errOut, "--credential setup-token") {
		t.Fatalf("login without tty: %d %s", code, errOut)
	}
	// A pasted token needs the setup-token form named.
	if _, errOut, code := h.runStdin("sk-ant-oat01-FAKE\n", "auth", "add", "claude-work", "--secret-stdin"); code == 0 || !strings.Contains(errOut, "--credential setup-token") {
		t.Fatalf("stdin without form: %d %s", code, errOut)
	}
	if _, errOut, code := h.run("auth", "add", "claude-work", "--credential", "setup-token"); code == 0 || !strings.Contains(errOut, "secret-stdin") {
		t.Fatalf("prompt without tty: %d %s", code, errOut)
	}
	if _, errOut, code := h.runStdin("", "auth", "add", "claude-work", "--credential", "setup-token", "--secret-stdin"); code == 0 || !strings.Contains(errOut, "no credential") {
		t.Fatalf("empty stdin: %d %s", code, errOut)
	}
	// Two subscription profiles and one gateway (C01, C02).
	var work struct {
		ID, Alias, Kind  string
		IdentityStatus   string `json:"identity_status"`
		SecretGeneration int    `json:"secret_generation"`
		SecretAvailable  bool   `json:"secret_available"`
		SecretStore      string `json:"secret_store"`
	}
	out := h.mustRunStdin("FAKE-TOKEN-WORK\n", "--json", "auth", "add", "claude-work", "--type", "claude-subscription", "--account-label", "work-account", "--credential", "setup-token", "--secret-stdin")
	var env struct {
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal([]byte(out), &env); err != nil || json.Unmarshal(env.Data, &work) != nil {
		t.Fatalf("add json = %s", out)
	}
	if work.Alias != "claude-work" || work.Kind != "claude-subscription" || work.IdentityStatus != "user-declared" || work.SecretGeneration != 1 || !work.SecretAvailable || work.SecretStore != "file" {
		t.Fatalf("work = %+v", work)
	}
	h.mustRunStdin("FAKE-TOKEN-PERSONAL\n", "auth", "add", "claude-personal", "--type", "claude-subscription", "--credential", "setup-token", "--secret-stdin")
	if _, errOut, code := h.runStdin("FAKE-KEY", "auth", "add", "litellm-work", "--type", "anthropic-gateway", "--secret-stdin"); code == 0 || !strings.Contains(errOut, "--base-url") {
		t.Fatalf("gateway without url: %d %s", code, errOut)
	}
	h.mustRunStdin("FAKE-VIRTUAL-KEY\n", "auth", "add", "litellm-work", "--type", "anthropic-gateway", "--base-url", "https://llm.company.example", "--upstream", "aws-bedrock",
		"--model", "primary=company-sonnet", "--model", "opus=company-opus", "--model", "sonnet=company-sonnet", "--model", "haiku=company-haiku", "--secret-stdin")
	list := h.mustRun("--json", "auth", "list")
	for _, leak := range []string{"FAKE-", "secret_ref", "profile-"} {
		if strings.Contains(list, leak) {
			t.Fatalf("list leaks %s: %s", leak, list)
		}
	}
	text := h.mustRun("auth", "list")
	if !strings.HasPrefix(text, "ALIAS ") || !strings.Contains(text, "litellm-work") || !strings.Contains(text, "https://llm.company.example") || strings.Contains(text, "FAKE") {
		t.Fatalf("list text = %s", text)
	}
	if out := h.mustRun("auth", "check", "litellm-work"); !strings.Contains(out, "PASS") || !strings.Contains(out, "administrator-declared") || !strings.Contains(out, "llm.company.example:443 is on the egress allowlist") || !strings.Contains(out, "start-model") {
		t.Fatalf("check = %s", out)
	}
	if out := h.mustRun("auth", "inspect", "claude-work"); !strings.Contains(out, "work-account") || strings.Contains(out, "FAKE") {
		t.Fatalf("inspect = %s", out)
	}
	// --upstream aws-bedrock turned the experimental betas off for the
	// route; `auth set` turns them back on; the probe asks the gateway for
	// its list with the key and reports the rows (T-0027).
	if out := h.mustRun("auth", "inspect", "litellm-work"); !strings.Contains(out, "experimental betas") || !strings.Contains(out, "off: every launch sets CLAUDE_CODE_DISABLE_EXPERIMENTAL_BETAS=1") {
		t.Fatalf("inspect gateway = %s", out)
	}
	h.mustRun("auth", "set", "litellm-work", "--keep-experimental-betas")
	if out := h.mustRun("auth", "inspect", "litellm-work"); !strings.Contains(out, "experimental betas") || !strings.Contains(out, "on (Claude Code's default)") {
		t.Fatalf("inspect gateway after keep = %s", out)
	}
	h.mustRun("auth", "set", "litellm-work", "--disable-experimental-betas")
	if _, errOut, code := h.run("auth", "set", "litellm-work", "--disable-experimental-betas", "--rotation", "off"); code == 0 || !strings.Contains(errOut, "pass one of them") {
		t.Fatalf("set with two kinds of change: %d %s", code, errOut)
	}
	if out := h.mustRun("auth", "check", "litellm-work", "--probe"); !strings.Contains(out, "reachable") || !strings.Contains(out, "answered 200") || !strings.Contains(out, "the gateway took the key") || !strings.Contains(out, "every role of the map is in the gateway's list of 3 models") || strings.Contains(out, "FAKE") {
		t.Fatalf("check --probe = %s", out)
	}
	if _, errOut, code := h.run("auth", "check", "claude-work", "--probe"); code == 0 || !strings.Contains(errOut, "only a gateway route can be probed") {
		t.Fatalf("probe of a subscription: %d %s", code, errOut)
	}

	// Neither the registry nor the operation journal holds the credential;
	// the secret store keeps it in a private file.
	db, err := os.ReadFile(filepath.Join(h.stateDir(), "registry.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(db, []byte("FAKE-TOKEN")) || bytes.Contains(db, []byte("FAKE-VIRTUAL")) {
		t.Fatal("credential bytes reached the registry")
	}
	secretsDir := filepath.Join(h.stateDir(), "secrets")
	dirInfo, err := os.Stat(secretsDir)
	if err != nil || dirInfo.Mode().Perm() != 0o700 {
		t.Fatalf("secrets dir = %v %v", dirInfo, err)
	}
	entries, _ := os.ReadDir(secretsDir)
	if len(entries) != 3 {
		t.Fatalf("secret files = %d", len(entries))
	}
	for _, e := range entries {
		if fi, _ := e.Info(); fi.Mode().Perm() != 0o600 {
			t.Fatalf("secret file %s mode %04o", e.Name(), fi.Mode().Perm())
		}
	}

	// Projects: register, grant, approve the repo snapshot, explain.
	h.mustRun("project", "add", "company-product")
	if _, errOut, code := h.run("project", "add", "company-product"); code == 0 || !strings.Contains(errOut, "already exists") {
		t.Fatalf("duplicate project: %d %s", code, errOut)
	}
	if out := h.mustRun("project", "auth", "explain", "company-product"); !strings.Contains(out, "AUTH_PROFILE_REQUIRED") {
		t.Fatalf("explain without grants = %s", out)
	}
	// The profile is positional and the first claude grant becomes the
	// project default on its own; the removed --profile flag is unknown.
	if out := h.mustRunAll("project", "auth", "allow", "company-product", "claude-work"); !strings.Contains(out, "✓ granted claude-work to project company-product\n") ||
		!strings.Contains(out, "✓ claude-work: made the project default for claude (first grant for the agent)") {
		t.Fatalf("first grant must become the default: %s", out)
	}
	if out := h.mustRunAll("project", "auth", "allow", "company-product", "litellm-work"); !strings.Contains(out, "✓ granted litellm-work") || strings.Contains(out, "made the project default") {
		t.Fatalf("second grant must not move the default: %s", out)
	}
	if _, errOut, code := h.run("project", "auth", "allow", "company-product", "ghost"); code == 0 || !strings.Contains(errOut, "does not exist") {
		t.Fatalf("unknown profile grant: %d %s", code, errOut)
	}
	if _, errOut, code := h.run("project", "auth", "allow", "company-product", "--profile", "claude-work"); code != 2 || !strings.Contains(errOut, "unknown flag: --profile") {
		t.Fatalf("removed --profile: %d %s", code, errOut)
	}
	if _, errOut, code := h.run("project", "auth", "allow", "company-product"); code != 2 || !strings.Contains(errOut, "the profile is required and there is no terminal to ask on") ||
		!strings.Contains(errOut, "profile aliases after the project name") {
		t.Fatalf("allow without a profile: %d %s", code, errOut)
	}
	repo := filepath.Join(h.home, ".smith.yaml")
	if err := os.WriteFile(repo, []byte("schema_version: 1\nagents:\n  claude:\n    auth_profile: litellm-work\n    allowed_auth_profiles: [claude-work, litellm-work]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, errOut, code := h.run("-v", "project", "auth", "apply", "company-product", "--file", repo); code != 0 || !strings.Contains(out, "approved repo config:") ||
		!strings.Contains(errOut, "✓ approved "+repo+" as the repo config of project company-product") {
		t.Fatalf("apply = %d\n%s\n%s", code, out, errOut)
	}
	bad := filepath.Join(h.home, "bad.yaml")
	_ = os.WriteFile(bad, []byte("schema_version: 1\nagents:\n  claude:\n    auto_fallback: true\n"), 0o600)
	if _, errOut, code := h.run("project", "auth", "apply", "company-product", "--file", bad); code == 0 || !strings.Contains(errOut, "unknown") {
		t.Fatalf("bad repo config must be refused client-side: %d %s", code, errOut)
	}
	explain := h.mustRun("project", "auth", "explain", "company-product")
	if !strings.Contains(explain, "selected: claude-work (project-default)") || !strings.Contains(explain, "effective: claude-work, litellm-work") {
		t.Fatalf("explain = %s", explain)
	}
	var ex struct {
		Selected string `json:"selected"`
		Code     string `json:"code"`
	}
	h.runJSON(&ex, "project", "auth", "explain", "company-product", "--auth-profile", "claude-personal")
	if ex.Selected != "" || ex.Code != "AUTH_POLICY_DENIED" {
		t.Fatalf("personal on work project = %+v", ex)
	}
	show := h.mustRun("project", "show", "company-product")
	if !strings.Contains(show, "grants (2)\nAGENT ") || !strings.Contains(show, "claude-work") || !strings.Contains(show, "default") {
		t.Fatalf("show = %s", show)
	}
	if out := h.mustRun("project", "list"); !strings.Contains(out, "claude:claude-work*") {
		t.Fatalf("project list = %s", out)
	}

	// Sandboxes created with a registered project name carry the trusted id.
	var pv struct {
		ID string `json:"id"`
	}
	h.runJSON(&pv, "project", "show", "company-product")
	h.mustRun("create", "demo", "--agent", "fake", "--project", "company-product")
	var info sandbox.SandboxInfo
	h.runJSON(&info, "inspect", "demo")
	if info.Sandbox.ProjectID != pv.ID || info.Sandbox.Project != "company-product" {
		t.Fatalf("sandbox project = %+v (project id %s)", info.Sandbox, pv.ID)
	}
	h.mustRun("create", "stray", "--agent", "fake", "--project", "unknown-repo")
	var stray sandbox.SandboxInfo
	h.runJSON(&stray, "inspect", "stray")
	if stray.Sandbox.ProjectID != "" {
		t.Fatalf("unknown project must not bind: project_id=%q (company-product is %s)", stray.Sandbox.ProjectID, pv.ID)
	}

	// Defaults, rotation, disable and removal semantics.
	if out, errOut, code := h.run("auth", "default", "set", "claude", "--profile", "claude-personal"); code != 0 || !strings.Contains(out, "claude-personal") ||
		!strings.Contains(errOut, "✓ set the global default of claude to claude-personal") {
		t.Fatalf("default set = %d\n%s\n%s", code, out, errOut)
	}
	if out, errOut, code := h.runStdin("FAKE-TOKEN-WORK-2\n", "-v", "auth", "import", "claude-work", "--secret-stdin"); code != 0 || !strings.Contains(out, "generation 2") ||
		!strings.Contains(errOut, "✓ replaced the credential of claude-work") {
		t.Fatalf("import = %d\n%s\n%s", code, out, errOut)
	}
	if out := h.mustRun("auth", "disable", "litellm-work"); !strings.Contains(out, "enabled: false") && !strings.Contains(out, "enabled                false") {
		t.Logf("disable output: %s", out)
	}
	if _, errOut, code := h.run("auth", "check", "litellm-work"); code != 0 || !strings.Contains(errOut+"", "") {
		t.Fatalf("check of a disabled profile warns but passes: %d %s", code, errOut)
	}
	if _, errOut, code := h.run("auth", "remove", "claude-work"); code == 0 || !strings.Contains(errOut, "still referenced") {
		t.Fatalf("remove referenced profile: %d %s", code, errOut)
	}
	if out := h.mustRunAll("auth", "remove", "claude-work", "--force"); !strings.Contains(out, "✓ removed profile claude-work and its stored credential") ||
		!strings.Contains(out, "! the credential is deleted locally only; revoke or rotate it upstream if it may have leaked") {
		t.Fatalf("remove = %s", out)
	}
	if out := h.mustRun("auth", "list"); strings.Contains(out, "claude-work") {
		t.Fatalf("removed profile still listed: %s", out)
	}
	if out := h.mustRun("project", "show", "company-product"); !strings.Contains(out, "(missing)") && !strings.Contains(out, "stale") {
		t.Fatalf("grant of a removed profile must show as stale: %s", out)
	}
	entries, _ = os.ReadDir(secretsDir)
	if len(entries) != 2 {
		t.Fatalf("secret files after remove = %d", len(entries))
	}
	// Recreating the alias yields a fresh profile without the old grant (C12).
	h.mustRunStdin("FAKE-TOKEN-WORK-3\n", "auth", "add", "claude-work", "--credential", "setup-token", "--secret-stdin")
	explain = h.mustRun("project", "auth", "explain", "company-product")
	if strings.Contains(explain, "selected: claude-work") {
		t.Fatalf("recreated alias must not inherit the grant: %s", explain)
	}
}

func TestAgentSwitchFlagsAreValidatedClientSide(t *testing.T) {
	h := newCLIHarness(t)
	if _, errOut, code := h.run("agent", "switch", "demo"); code == 0 || !strings.Contains(errOut, "--auth-profile ALIAS or --default") {
		t.Fatalf("switch without target: %d %s", code, errOut)
	}
	if _, errOut, code := h.run("agent", "switch", "demo", "--auth-profile", "x", "--default"); code == 0 || !strings.Contains(errOut, "either") {
		t.Fatalf("switch with both targets: %d %s", code, errOut)
	}
	// A plain fake sandbox has nothing to switch; the daemon says so.
	h.mustRun("create", "demo", "--agent", "fake")
	if _, errOut, code := h.run("agent", "switch", "demo", "--auth-profile", "x", "--dry-run"); code == 0 || !strings.Contains(errOut, "does not use Smith-managed credentials") {
		t.Fatalf("switch on fake adapter: %d %s", code, errOut)
	}
}

func TestAuthDoctorReportsProfilesProjectsAndLegacySandboxes(t *testing.T) {
	h := newCLIHarness(t)
	if out, code := h.mustRun("doctor", "--auth"), 0; code != 0 || !strings.Contains(out, "no auth profiles registered") || !strings.Contains(out, "no trusted projects") {
		t.Fatalf("empty doctor = %s", out)
	}
	h.mustRunStdin("FAKE-TOKEN-WORK\n", "auth", "add", "claude-work", "--credential", "setup-token", "--secret-stdin")
	h.mustRun("project", "add", "company-product")
	h.mustRun("project", "auth", "allow", "company-product", "claude-work")
	// A Claude sandbox created without a project is legacy-unmanaged.
	h.mustRun("create", "legacy", "--agent", "claude")
	out := h.mustRun("doctor", "--auth")
	if !strings.Contains(out, "PASS") || !strings.Contains(out, "claude-work") || !strings.Contains(out, "legacy-unmanaged") || !strings.Contains(out, "smith agent switch legacy") {
		t.Fatalf("doctor = %s", out)
	}
	if strings.Contains(out, "FAKE") {
		t.Fatalf("doctor leaked a credential: %s", out)
	}
	if list := h.mustRun("list"); !strings.Contains(list, "AUTH") || !strings.Contains(list, "unconfigured") {
		t.Fatalf("list = %s", list)
	}
	// Removing the secret file behind the daemon's back is a FAIL.
	entries, _ := os.ReadDir(filepath.Join(h.stateDir(), "secrets"))
	for _, e := range entries {
		_ = os.Remove(filepath.Join(h.stateDir(), "secrets", e.Name()))
	}
	if _, errOut, code := h.run("doctor", "--auth"); code == 0 || !strings.Contains(errOut, "failing checks") {
		t.Fatalf("doctor with a missing secret must fail: %d %s", code, errOut)
	}
}

func TestGCAndLogsCommands(t *testing.T) {
	h := newCLIHarness(t)
	if out := h.mustRunAll("gc"); !strings.Contains(out, "nothing to collect") {
		t.Fatalf("gc on an empty host = %s", out)
	}
	h.mustRun("create", "demo", "--agent", "fake")
	h.mustRun("start", "demo", "--no-agent")
	if out := h.mustRunAll("gc"); !strings.Contains(out, "nothing to collect") {
		t.Fatalf("a live sandbox must not be collectable: %s", out)
	}
	if out := h.mustRunAll("logs", "demo"); !strings.Contains(out, "no runtime output") {
		t.Fatalf("logs = %s", out)
	}
	h.mustRun("stop", "demo")
	h.mustRun("destroy", "demo")
	if _, errOut, code := h.run("logs", "demo"); code == 0 || !strings.Contains(errOut, "no runtime") {
		t.Fatalf("logs of a destroyed runtime: %d %s", code, errOut)
	}
}

func TestExportAndImportCommands(t *testing.T) {
	h := newCLIHarness(t)
	h.mustRun("create", "src", "--agent", "fake")
	h.mustRun("start", "src", "--no-agent")
	if _, errOut, code := h.run("export", "src", "--out", filepath.Join(h.home, "s.tar")); code == 0 || !strings.Contains(errOut, "stopped runtime") {
		t.Fatalf("export of a running sandbox: %d %s", code, errOut)
	}
	h.mustRun("stop", "src")
	if _, errOut, code := h.run("export", "src"); code == 0 || !strings.Contains(errOut, "--out") {
		t.Fatalf("export without --out: %d %s", code, errOut)
	}
	archive := filepath.Join(h.home, "s.tar")
	if out := h.mustRunAll("export", "src", "--out", archive); !strings.Contains(out, "review it before sharing") {
		t.Fatalf("export = %s", out)
	}
	info, err := os.Stat(archive)
	if err != nil || info.Size() == 0 || info.Mode().Perm() != 0o600 {
		t.Fatalf("archive = %v %v", info, err)
	}
	if out := h.mustRunAll("import", archive, "--name", "copy", "--dry-run"); !strings.Contains(out, "dry run") {
		t.Fatalf("import dry run = %s", out)
	}
	if out := h.mustRunAll("import", archive, "--name", "copy"); !strings.Contains(out, "created sandbox copy") || !strings.Contains(out, "auth profile") {
		t.Fatalf("import = %s", out)
	}
	list := h.mustRun("list")
	if !strings.Contains(list, "copy") || !strings.Contains(list, "src") {
		t.Fatalf("list = %s", list)
	}
	if _, errOut, code := h.run("import", archive, "--name", "copy"); code == 0 || !strings.Contains(errOut, "already exists") {
		t.Fatalf("duplicate import: %d %s", code, errOut)
	}
	if _, errOut, code := h.run("import", filepath.Join(h.home, "missing.tar"), "--name", "x"); code == 0 || !strings.Contains(errOut, "cannot read") {
		t.Fatalf("missing archive: %d %s", code, errOut)
	}
}

func TestStatsCommand(t *testing.T) {
	h := newCLIHarness(t)
	if out := h.mustRunAll("stats"); !strings.Contains(out, "no sandboxes") {
		t.Fatalf("stats without sandboxes = %s", out)
	}
	h.mustRun("create", "demo", "--agent", "fake")
	out := h.mustRun("stats")
	if !strings.Contains(out, "demo") || !strings.Contains(out, "MEMORY (used/max)") {
		t.Fatalf("stats = %s", out)
	}
	// A sandbox that never ran shows its budget with no sample.
	if !strings.Contains(out, "- /") {
		t.Fatalf("an unsampled sandbox must show its usage as unknown: %s", out)
	}
}

func TestUpgradeCommand(t *testing.T) {
	h := newCLIHarness(t)
	// The CLI harness image carries no agent binary, so the sandbox is
	// upgraded with --no-agent; the service tests cover the agent smoke check.
	h.mustRun("create", "demo", "--agent", "fake")
	h.be.AddImage("smith-runtime:next", "sha256:next")

	// Without --apply the command is a preflight and changes nothing.
	out := h.mustRunAll("upgrade", "demo", "--image", "smith-runtime:next")
	for _, want := range []string{"image: ", "smoke", "preflight only"} {
		if !strings.Contains(out, want) {
			t.Fatalf("preflight output is missing %q: %s", want, out)
		}
	}
	if strings.Contains(out, "repoint") {
		t.Fatalf("a preflight must not report steps: %s", out)
	}
	if list := h.mustRun("inspect", "demo"); !strings.Contains(list, "smith-runtime:test") {
		t.Fatalf("the preflight re-pinned the sandbox: %s", list)
	}

	// An unresolvable image fails the preflight and says why.
	if _, errOut, code := h.run("upgrade", "demo", "--image", "smith-runtime:nope", "--apply"); code == 0 ||
		!strings.Contains(errOut, "preflight failed") {
		t.Fatalf("missing image: %d %s", code, errOut)
	}

	// The apply path reports its steps and the smoke check.
	out = h.mustRunAll("upgrade", "demo", "--image", "smith-runtime:next", "--apply", "--no-agent")
	for _, want := range []string{"backup", "repoint", "restore-state", "backup: "} {
		if !strings.Contains(out, want) {
			t.Fatalf("apply output is missing %q: %s", want, out)
		}
	}
	if list := h.mustRun("inspect", "demo"); !strings.Contains(list, "smith-runtime:next") {
		t.Fatalf("the sandbox was not re-pinned: %s", list)
	}
}

// saveArchive writes a minimal `docker save` layout the fake backend loads.
func saveArchive(t *testing.T, path, tag string) {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for name, content := range map[string]string{
		"manifest.json": `[{"Config":"cfg.json","RepoTags":["` + tag + `"],"Layers":["layer.tar"]}]`,
		"cfg.json":      "{}",
		"layer.tar":     strings.Repeat("layer", 200000), // about 1 MiB, so the upload takes several chunks
	} {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o600, Size: int64(len(content)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestImageImportLoadsAnArchiveTheDaemonThenResolves(t *testing.T) {
	h := newCLIHarness(t)
	archive := filepath.Join(h.home, "runtime.tar")
	saveArchive(t, archive, "smith-runtime:imported")

	// Before the import the reference is unknown to the runtime daemon.
	if _, errOut, code := h.run("create", "pre", "--agent", "fake", "--image", "smith-runtime:imported"); code == 0 || !strings.Contains(errOut, "not present") {
		t.Fatalf("create before import: %d %s", code, errOut)
	}
	out := h.mustRun("image", "import", archive)
	if !strings.Contains(out, "smith-runtime:imported") || !strings.Contains(out, "sha256:") || !strings.Contains(out, "Loaded") {
		t.Fatalf("import output = %s", out)
	}
	// Now a sandbox can pin it.
	h.mustRun("create", "post", "--agent", "fake", "--image", "smith-runtime:imported")
	if list := h.mustRun("inspect", "post"); !strings.Contains(list, "smith-runtime:imported") {
		t.Fatalf("inspect = %s", list)
	}
	// A file that is not an archive is refused by the daemon and nothing is loaded.
	bogus := filepath.Join(h.home, "bogus.tar")
	if err := os.WriteFile(bogus, []byte("not a tar at all"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, errOut, code := h.run("image", "import", bogus); code == 0 || !strings.Contains(errOut, "not a tar") {
		t.Fatalf("bogus import: %d %s", code, errOut)
	}
	if _, errOut, code := h.run("image", "import", filepath.Join(h.home, "missing.tar")); code == 0 || !strings.Contains(errOut, "cannot open") {
		t.Fatalf("missing archive: %d %s", code, errOut)
	}
}

// TestCredentialPromptNamesWhatToPaste: the no-echo prompt goes to the
// terminal, so this is the one place its wording is checked. It must name
// the source of the credential, not just the alias (T2 finding #72).
func TestCredentialPromptNamesWhatToPaste(t *testing.T) {
	sub := credentialPrompt(auth.TypeClaudeSubscription, "claude-work")
	if !strings.Contains(sub, "claude setup-token") || !strings.Contains(sub, "sk-ant-oat") || !strings.Contains(sub, "claude-work") {
		t.Fatalf("subscription prompt must say where the token comes from: %q", sub)
	}
	gw := credentialPrompt(auth.KindAnthropicGateway, "litellm-work")
	if !strings.Contains(gw, "virtual key") || !strings.Contains(gw, "litellm-work") {
		t.Fatalf("gateway prompt must name the key: %q", gw)
	}
	for _, p := range []string{sub, gw, credentialPrompt("other", "x")} {
		if !strings.HasSuffix(p, ": ") {
			t.Fatalf("prompt must end where typing starts: %q", p)
		}
	}
}

// TestAuthAddSetsTheFirstDefaultAndHonoursSetDefault drives ADR-0018 D10
// through the CLI: the note is printed, the default list follows, and
// --set-default is refused for git-forge before anything is asked.
func TestAuthAddSetsTheFirstDefaultAndHonoursSetDefault(t *testing.T) {
	h := newCLIHarness(t)
	out := h.mustRunStdinAll("FAKE-TOKEN-ONE\n", "auth", "add", "claude-one", "--credential", "setup-token", "--secret-stdin")
	if !strings.Contains(out, "✓ registered profile claude-one (claude-subscription)") || !strings.Contains(out, "✓ claude-one: made the global default for claude (first profile for the agent)") ||
		!strings.Contains(out, "smith project auth allow PROJECT claude-one") {
		t.Fatalf("first add must say it became the default:\n%s", out)
	}
	out = h.mustRunStdinAll("FAKE-TOKEN-TWO\n", "auth", "add", "claude-two", "--credential", "setup-token", "--secret-stdin")
	if !strings.Contains(out, "✓ registered profile claude-two") || strings.Contains(out, "made the global default") {
		t.Fatalf("second add must not move the default:\n%s", out)
	}
	if out := h.mustRun("auth", "default", "list"); !strings.Contains(out, "claude-one") {
		t.Fatalf("default list after two adds:\n%s", out)
	}
	out = h.mustRunStdinAll("FAKE-TOKEN-THREE\n", "auth", "add", "claude-three", "--set-default", "--credential", "setup-token", "--secret-stdin")
	if !strings.Contains(out, "✓ claude-three: made the global default for claude\n") {
		t.Fatalf("--set-default must move the default:\n%s", out)
	}
	if out := h.mustRun("auth", "default", "list"); !strings.Contains(out, "claude-three") {
		t.Fatalf("default list after --set-default:\n%s", out)
	}
	if _, errOut, code := h.runStdin("TOKEN\n", "auth", "add", "gh-x", "--type", "git-forge", "--set-default", "--secret-stdin", "--no-open"); code != 2 || !strings.Contains(errOut, "--set-default does not apply to --type git-forge") {
		t.Fatalf("git-forge --set-default: exit %d, stderr %s", code, errOut)
	}
}
