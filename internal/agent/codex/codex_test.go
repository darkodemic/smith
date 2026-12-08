package codex

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/darkodemic/smith/internal/agent"
	"github.com/darkodemic/smith/internal/auth"
	"github.com/darkodemic/smith/internal/auth/secrets"
	"github.com/darkodemic/smith/internal/backend"
	"github.com/darkodemic/smith/internal/ops"
)

type scripted struct {
	replies map[string]backend.ExecResult
}

func (s *scripted) Exec(_ context.Context, cmd backend.Command) (backend.ExecResult, error) {
	if r, ok := s.replies[strings.Join(cmd.Argv, " ")]; ok {
		return r, nil
	}
	return backend.ExecResult{ExitCode: 1}, nil
}

func (s *scripted) Stream(context.Context, backend.Command) (backend.Stream, error) {
	return nil, ops.New(ops.CategoryUnsupported, "no streams")
}

const (
	sandboxID = "11111111-1111-4111-8111-111111111111"
	convA     = "019d64c5-cbd4-73a2-8007-d4976445b3fd"
	convB     = "019d933b-9151-7d33-a975-29a433d02693"
)

func spec() agent.Spec {
	return agent.Spec{SandboxID: sandboxID, Workspace: "/workspace", Home: "/home/dev"}
}

func TestStartResumeAndEnv(t *testing.T) {
	a := New()
	cmd, ref, err := a.StartCommand(spec())
	if err != nil || ref.ID != "" {
		t.Fatalf("start: %+v %+v %v", cmd, ref, err)
	}
	policy := strings.Join(PolicyArgs(), " ")
	if strings.Join(cmd.Argv, " ") != "/usr/local/bin/codex "+policy || !strings.Contains(strings.Join(cmd.Env, ","), "CODEX_HOME=/home/dev/.codex") {
		t.Fatalf("start cmd = %+v", cmd)
	}
	resume, err := a.ResumeCommand(spec(), agent.NativeSessionRef{ID: convA})
	if err != nil || strings.Join(resume.Argv, " ") != "/usr/local/bin/codex "+policy+" resume "+convA {
		t.Fatalf("resume = %+v %v", resume, err)
	}
	for _, bad := range []string{"", "--last", "thread name"} {
		if _, err := a.ResumeCommand(spec(), agent.NativeSessionRef{ID: bad}); ops.CategoryOf(err) != ops.CategoryPrecondition {
			t.Fatalf("resume %q must fail closed, got %v", bad, err)
		}
	}
}

// rollouts renders what `find` prints for rollout files started at the
// given times (the file's own time is of no interest to the collection).
func rollouts(started map[string]string) backend.ExecResult {
	out := ""
	for ts, id := range started {
		out += "1788000000.0 /home/dev/.codex/sessions/2026/09/05/rollout-" + ts + "-" + id + ".jsonl\n"
	}
	return backend.ExecResult{Stdout: []byte(out)}
}

func TestCollectSandboxRefTakesTheLaunchsOwnConversation(t *testing.T) {
	const (
		find  = "/usr/bin/find /home/dev/.codex/sessions -type f -name rollout-*.jsonl -printf %T@ %p\n"
		convC = "019e0000-0000-7000-8000-00000000000c"
	)
	a := New()
	s := spec()
	s.Options = map[string]string{"started_at": "2026-09-05T22:10:00Z"}
	collect := func(started map[string]string) (agent.NativeSessionRef, error) {
		return a.CollectSandboxRef(context.Background(), &scripted{replies: map[string]backend.ExecResult{find: rollouts(started)}}, s)
	}
	// An older conversation, this launch's (its Codex started three
	// seconds after the launch) and one somebody started by hand later.
	ref, err := collect(map[string]string{"2026-04-06T23-49-37": convA, "2026-09-05T22-10-03": convB, "2026-09-05T22-40-00": convC})
	if err != nil || ref.ID != convB || ref.Source != "codex-rollout-filename" {
		t.Fatalf("ref = %+v %v", ref, err)
	}
	// Codex has written nothing for this launch yet. A conversation that
	// started half a minute before the launch is not this launch's, however
	// recently it was written, and "not yet" has its own code.
	for name, started := range map[string]map[string]string{
		"no rollout":        {},
		"an old rollout":    {"2026-04-06T23-49-37": convA},
		"a recent rollout":  {"2026-09-05T22-09-30": convA},
		"an unreadable one": {"2026-09-05T22:10:03": convA},
	} {
		_, err := collect(started)
		if ops.CategoryOf(err) != ops.CategoryPrecondition || ops.CodeOf(err) != agent.CodeConversationPending {
			t.Fatalf("%s: want the pending code, got %v", name, err)
		}
	}
	// The same second as the launch, and the second before it, are this
	// launch's: the clock reading and Codex's start may straddle a second.
	if ref, err := collect(map[string]string{"2026-09-05T22-09-59": convB}); err != nil || ref.ID != convB {
		t.Fatalf("ref = %+v %v", ref, err)
	}
	// The names carry the sandbox's wall-clock time, read in the zone the
	// launch time comes with. West of UTC a name three seconds after the
	// launch must not look five hours old; east of UTC a conversation from
	// forty minutes before the launch must not look newer than it.
	s.Options = map[string]string{"started_at": "2026-09-05T17:10:00-05:00"}
	if ref, err := collect(map[string]string{"2026-09-05T17-10-03": convB}); err != nil || ref.ID != convB {
		t.Fatalf("west of UTC: ref = %+v %v", ref, err)
	}
	s.Options = map[string]string{"started_at": "2026-09-06T00:10:00+02:00"}
	if _, err := collect(map[string]string{"2026-09-05T23-30-00": convA}); ops.CodeOf(err) != agent.CodeConversationPending {
		t.Fatalf("east of UTC: an older conversation was taken: %v", err)
	}
	// Without the launch time the adapter refuses to guess, and that is
	// not "not yet".
	_, err = a.CollectSandboxRef(context.Background(), &scripted{replies: map[string]backend.ExecResult{find: rollouts(map[string]string{"2026-09-05T22-10-03": convB})}}, spec())
	if ops.CategoryOf(err) != ops.CategoryPrecondition || ops.CodeOf(err) == agent.CodeConversationPending {
		t.Fatalf("no started_at: %v", err)
	}
}

func TestValidateState(t *testing.T) {
	findA := "/usr/bin/find /home/dev/.codex/sessions -type f -name rollout-*-" + convA + ".jsonl -printf %T@ %p\n"
	ex := &scripted{replies: map[string]backend.ExecResult{findA: {Stdout: []byte("1.0 /home/dev/.codex/sessions/x/rollout-2026-04-06T23-49-37-" + convA + ".jsonl\n")}}}
	a := New()
	if err := a.ValidateState(context.Background(), ex, spec(), agent.NativeSessionRef{ID: convA}); err != nil {
		t.Fatalf("validate A: %v", err)
	}
	if err := a.ValidateState(context.Background(), ex, spec(), agent.NativeSessionRef{ID: convB}); ops.CategoryOf(err) != ops.CategoryPrecondition {
		t.Fatalf("validate B must fail: %v", err)
	}
	if !IsRolloutName("rollout-2026-04-06T23-49-37-"+convA+".jsonl") || IsRolloutName("notes.jsonl") {
		t.Fatal("IsRolloutName")
	}
}

func TestProbeAndAuth(t *testing.T) {
	ex := &scripted{replies: map[string]backend.ExecResult{"/usr/local/bin/codex --version": {Stdout: []byte("codex-cli 0.124.0\n")}}}
	a := New()
	caps, err := a.Probe(context.Background(), ex)
	if err != nil || caps.Version != "0.124.0" || caps.DeterministicSandboxID {
		t.Fatalf("caps = %+v %v", caps, err)
	}
	desc := a.DescribeAuth(spec())
	if desc.Paths[0] != "/home/dev/.codex/auth.json" || desc.EnvVars[0] != GatewayKeyEnv {
		t.Fatalf("auth = %+v", desc)
	}
	if st := a.LocatePersistentState(spec()); st[0] != "/home/dev/.codex" {
		t.Fatalf("state = %v", st)
	}
}

// TestStartCommandPassesTheModel: the sandbox policy's model reaches Codex as
// --model, and only as a plain token.
func TestStartCommandPassesTheModel(t *testing.T) {
	a := &Adapter{Binary: "/usr/local/bin/codex", User: "dev"}
	spec := agent.Spec{SandboxID: "0f3c6d3e-0d3a-4c2f-9a6e-1c2b3d4e5f60", Workspace: "/workspace", Home: "/home/dev", Options: map[string]string{"model": "gpt-5.4"}}
	cmd, _, err := a.StartCommand(spec)
	n := len(PolicyArgs()) + 1
	if err != nil || len(cmd.Argv) != n+2 || cmd.Argv[n] != "--model" || cmd.Argv[n+1] != "gpt-5.4" {
		t.Fatalf("argv = %v (%v)", cmd.Argv, err)
	}
	spec.Options["model"] = "gpt 5"
	cmd, _, _ = a.StartCommand(spec)
	if len(cmd.Argv) != n {
		t.Fatalf("an unsafe model must be dropped: %v", cmd.Argv)
	}
}

// TestGitNoteReachesCodexAsDeveloperInstructions pins how the launch's git
// note (commit and tag signing, ADR-0035) is handed to Codex: one
// developer_instructions override, a TOML string, on a start and on a
// resume alike, and nothing without a note.
func TestGitNoteReachesCodexAsDeveloperInstructions(t *testing.T) {
	a := New()
	s := spec()
	plain, _, err := a.StartCommand(s)
	if err != nil {
		t.Fatal(err)
	}
	for _, arg := range plain.Argv {
		if strings.Contains(arg, "developer_instructions") {
			t.Fatalf("a launch without a note must carry no override: %v", plain.Argv)
		}
	}
	s.GitNote = "## Git signing\n\n- `git tag NAME -m \"MESSAGE\"` makes a signed tag.\n"
	want := `developer_instructions="## Git signing\n\n- ` + "`git tag NAME -m \\\"MESSAGE\\\"`" + ` makes a signed tag.\n"`
	start, _, err := a.StartCommand(s)
	if err != nil {
		t.Fatal(err)
	}
	resume, err := a.ResumeCommand(s, agent.NativeSessionRef{ID: sandboxID})
	if err != nil {
		t.Fatal(err)
	}
	for name, argv := range map[string][]string{"start": start.Argv, "resume": resume.Argv} {
		i := slices.Index(argv, want)
		if i < 1 || argv[i-1] != "-c" || strings.Count(strings.Join(argv, "\x00"), "developer_instructions") != 1 {
			t.Fatalf("%s argv = %q", name, argv)
		}
		// The override is an option of codex itself: it stands before the
		// subcommand of a resume.
		if j := slices.Index(argv, "resume"); j >= 0 && j < i {
			t.Fatalf("%s: the override must precede the subcommand: %q", name, argv)
		}
	}
}

func TestSetupReachesCodexThroughOverridesAndEnvironment(t *testing.T) {
	a := New()
	s := agent.Spec{SandboxID: "s1", Workspace: "/workspace", Home: "/home/dev", Options: map[string]string{"model": "gpt-5"},
		Setup: &agent.SetupLaunch{Root: "/opt/smith/setup", MCPServers: map[string]map[string]any{
			"atlassian": {"type": "http", "url": "https://mcp.example/v2/mcp", "headers": map[string]any{"Authorization": "Bearer ${ATLASSIAN_TOKEN}"}},
		}, Secrets: map[string]secrets.Secret{"ATLASSIAN_TOKEN": secrets.New([]byte("tok-1"))}}}
	cmd, _, err := a.StartCommand(s)
	if err != nil {
		t.Fatal(err)
	}
	argv := strings.Join(cmd.Argv, " ")
	if !strings.Contains(argv, `-c mcp_servers.atlassian.bearer_token_env_var="ATLASSIAN_TOKEN"`) || !strings.Contains(argv, "--model gpt-5") || strings.Contains(argv, "tok-1") {
		t.Fatalf("argv = %s", argv)
	}
	if !strings.Contains(strings.Join(cmd.Env, "\n"), "ATLASSIAN_TOKEN=tok-1") {
		t.Fatal("secret missing from the launch environment")
	}
	rcmd, err := a.ResumeCommand(s, agent.NativeSessionRef{ID: "019a1b2c-3d4e-4f50-8a6b-7c8d9e0f1a2b"})
	if err != nil {
		t.Fatal(err)
	}
	n := len(rcmd.Argv)
	if rcmd.Argv[n-2] != "resume" || !strings.Contains(strings.Join(rcmd.Argv, " "), "mcp_servers.atlassian.url") {
		t.Fatalf("resume argv = %q", rcmd.Argv)
	}
	target, block := a.SetupInstructions(s)
	if target != "/home/dev/.codex/AGENTS.md" || block || a.SetupSettingsFile(s) != "" || a.SetupHarness() != "codex" {
		t.Fatalf("setup consumer = %s %v", target, block)
	}
	s.Setup.Secrets = map[string]secrets.Secret{"CODEX_HOME": secrets.New([]byte("x"))}
	if _, _, err := a.StartCommand(s); err == nil {
		t.Fatal("a secret replacing CODEX_HOME was accepted")
	}
}

// TestTaskBecomesTheInitialPrompt: a task reaches Codex as its [PROMPT]
// argument after --, behind the policy, setup and model options; a resume
// never repeats it and carries only the continue prompt the launch names.
func TestTaskBecomesTheInitialPrompt(t *testing.T) {
	a := New()
	s := spec()
	s.Task = "Fix the flaky test.\nIt lives in \"pkg/x\" and uses 'quotes'.\n"
	s.TaskPath = "/home/dev/.smith/task.md"
	cmd, _, err := a.StartCommand(s)
	if err != nil {
		t.Fatal(err)
	}
	np := len(PolicyArgs()) + 1
	if len(cmd.Argv) != np+2 || cmd.Argv[np] != "--" || cmd.Argv[np+1] != s.Task {
		t.Fatalf("start argv = %q", cmd.Argv)
	}
	if strings.Contains(strings.Join(cmd.Env, "\n"), "Fix the flaky") {
		t.Fatal("the task must not enter the environment")
	}
	s.Options = map[string]string{"model": "gpt-5.4"}
	if cmd, _, _ = a.StartCommand(s); len(cmd.Argv) != np+4 || cmd.Argv[np] != "--model" || cmd.Argv[np+2] != "--" || cmd.Argv[np+3] != s.Task {
		t.Fatalf("start argv with a model = %q", cmd.Argv)
	}
	s.Setup = &agent.SetupLaunch{Root: "/opt/smith/setup", MCPServers: map[string]map[string]any{"t": {"type": "http", "url": "http://mcp.smith.internal/t"}}}
	if cmd, _, _ = a.StartCommand(s); cmd.Argv[len(cmd.Argv)-2] != "--" || cmd.Argv[len(cmd.Argv)-1] != s.Task || cmd.Argv[np] != "-c" {
		t.Fatalf("start argv with a setup = %q", cmd.Argv)
	}
	s.Task = "-rf everything"
	if cmd, _, _ = a.StartCommand(s); cmd.Argv[len(cmd.Argv)-1] != " -rf everything" {
		t.Fatalf("dash-prefixed task = %q", cmd.Argv[len(cmd.Argv)-1])
	}
	s.Task = strings.Repeat("t", 20000)
	if cmd, _, _ = a.StartCommand(s); !strings.Contains(cmd.Argv[len(cmd.Argv)-1], s.TaskPath) {
		t.Fatalf("long task must point at the file: %q", cmd.Argv[len(cmd.Argv)-1])
	}
	rcmd, err := a.ResumeCommand(s, agent.NativeSessionRef{ID: convA})
	if err != nil || rcmd.Argv[len(rcmd.Argv)-1] != convA {
		t.Fatalf("resume must not repeat the task: %q %v", rcmd.Argv, err)
	}
	s.ContinuePrompt = "--continue where you stopped"
	if rcmd, err = a.ResumeCommand(s, agent.NativeSessionRef{ID: convA}); err != nil || rcmd.Argv[len(rcmd.Argv)-2] != convA || rcmd.Argv[len(rcmd.Argv)-1] != " --continue where you stopped" {
		t.Fatalf("resume with a continue prompt = %q %v", rcmd.Argv, err)
	}
}

// TestLaunchPolicyAndFirstRunSeed: every launch opens with the policy
// overrides, and the first launch seeds a config.toml that trusts the
// workspace and each repository directory, nothing else.
func TestLaunchPolicyAndFirstRunSeed(t *testing.T) {
	a := New()
	s := spec()
	s.TrustPaths = []string{"/workspace", "/workspace/app", "relative/path", "", "/workspace/app/", "/workspace/odd\"name"}
	cmd, _, err := a.StartCommand(s)
	if err != nil {
		t.Fatal(err)
	}
	argv := strings.Join(cmd.Argv, " ")
	for _, want := range []string{`-c approval_policy="never"`, `-c sandbox_mode="danger-full-access"`, "-c notice.hide_full_access_warning=true", "-c check_for_update_on_startup=false"} {
		if !strings.Contains(argv, want) {
			t.Fatalf("start argv lacks %q: %s", want, argv)
		}
	}
	rcmd, err := a.ResumeCommand(s, agent.NativeSessionRef{ID: convA})
	if err != nil || !strings.HasPrefix(strings.Join(rcmd.Argv, " "), "/usr/local/bin/codex "+strings.Join(PolicyArgs(), " ")+" resume") {
		t.Fatalf("resume argv = %q %v", rcmd.Argv, err)
	}
	files := a.FirstRunFiles(s)
	seed, ok := files["/home/dev/.codex/config.toml"]
	if !ok || len(files) != 1 {
		t.Fatalf("first-run files = %v", files)
	}
	got := string(seed)
	want := "[projects.\"/workspace\"]\ntrust_level = \"trusted\"\n\n[projects.\"/workspace/app\"]\ntrust_level = \"trusted\"\n\n[projects.\"/workspace/odd\\\"name\"]\ntrust_level = \"trusted\"\n"
	if !strings.HasSuffix(got, want) || strings.Contains(got, "relative") || strings.Count(got, "/workspace/app\"") != 1 {
		t.Fatalf("seed = %q", got)
	}
	if strings.Contains(got, "approval_policy") || strings.Contains(got, "sandbox_mode") {
		t.Fatal("the launch policy must not be seeded into the config file")
	}
}

// TestManagedLaunchThroughARoute: a launch with an openai-responses route
// carries the key as SMITH_OPENAI_KEY only, points Codex at the route with
// the custom provider in argv, starts with the route's primary unless the
// policy names a model of the map, and refuses an environment that fights
// the credential or the routing. A resume keeps the provider and carries
// the model as a config override, the form `codex exec resume` accepts.
func TestManagedLaunchThroughARoute(t *testing.T) {
	a := New()
	s := spec()
	s.Auth = &agent.LaunchAuth{ProfileAlias: "litellm", Kind: auth.KindOpenAIGateway, Secret: secrets.New([]byte("sk-route-key")),
		BaseURL: "https://llm.company.example/v1", Models: map[string]string{"primary": "company-sonnet"}}
	cmd, _, err := a.StartCommand(s)
	if err != nil {
		t.Fatal(err)
	}
	argv := strings.Join(cmd.Argv, " ")
	for _, want := range []string{strings.Join(PolicyArgs(), " "), `-c model_provider="smith"`, `-c model_providers.smith.base_url="https://llm.company.example/v1"`,
		`-c model_providers.smith.env_key="SMITH_OPENAI_KEY"`, `-c model_providers.smith.wire_api="responses"`, "--model company-sonnet"} {
		if !strings.Contains(argv, want) {
			t.Fatalf("argv lacks %q: %s", want, argv)
		}
	}
	if strings.Contains(argv, "sk-route-key") {
		t.Fatal("the key must not enter argv")
	}
	env := strings.Join(cmd.Env, "\n")
	if !strings.Contains(env, "SMITH_OPENAI_KEY=sk-route-key") || strings.Contains(env, "OPENAI_API_KEY=") {
		t.Fatalf("env = %s", env)
	}
	// The policy's model, once routed, is what the launch passes.
	s.Options = map[string]string{"model": "company-opus"}
	if cmd, _, _ = a.StartCommand(s); !strings.Contains(strings.Join(cmd.Argv, " "), "--model company-opus") {
		t.Fatalf("policy model: %q", cmd.Argv)
	}
	rcmd, err := a.ResumeCommand(s, agent.NativeSessionRef{ID: convA})
	if rargv := strings.Join(rcmd.Argv, " "); err != nil || !strings.Contains(rargv, `model_providers.smith.base_url`) ||
		!strings.Contains(rargv, `-c model="company-opus" resume `+convA) || strings.Contains(rargv, "--model") {
		t.Fatalf("resume = %q %v", rcmd.Argv, err)
	}
	// Without a policy model the resume carries the route's primary, like
	// the start; an unmanaged resume without a model carries none.
	s.Options = nil
	if rcmd, _ = a.ResumeCommand(s, agent.NativeSessionRef{ID: convA}); !strings.Contains(strings.Join(rcmd.Argv, " "), `-c model="company-sonnet" resume`) {
		t.Fatalf("resume without a policy model = %q", rcmd.Argv)
	}
	// A route without a base URL or a primary, an empty key, or a foreign
	// kind fails closed.
	for _, bad := range []agent.LaunchAuth{
		{Kind: auth.KindOpenAIGateway, Secret: secrets.New([]byte("k")), Models: map[string]string{"primary": "m"}},
		{Kind: auth.KindOpenAIGateway, Secret: secrets.New([]byte("k")), BaseURL: "https://x/v1"},
		{Kind: auth.KindOpenAIGateway, BaseURL: "https://x/v1", Models: map[string]string{"primary": "m"}},
		{Kind: auth.KindAnthropicGateway, Secret: secrets.New([]byte("k")), BaseURL: "https://x", Models: map[string]string{"primary": "m"}},
		{Kind: auth.TypeClaudeSubscription, Secret: secrets.New([]byte("k"))},
	} {
		if _, err := a.AuthEnv(bad); err == nil {
			t.Fatalf("AuthEnv(%+v) must fail", bad)
		}
	}
	// Approved environment that competes with the credential is refused in
	// a managed launch and kept in an unmanaged one.
	s.Env = map[string]string{"OPENAI_API_KEY": "sk-host", "HTTPS_PROXY": "http://p:3128", "TERM": "xterm"}
	if got := a.EnvConflicts(s.Env); strings.Join(got, ",") != "HTTPS_PROXY,OPENAI_API_KEY" {
		t.Fatalf("conflicts = %v", got)
	}
	if _, _, err := a.StartCommand(s); ops.CodeOf(err) != auth.CodeConfigConflict {
		t.Fatalf("managed launch with OPENAI_API_KEY in the environment: %v", err)
	}
	s.Auth = nil
	if cmd, _, err := a.StartCommand(s); err != nil || !strings.Contains(strings.Join(cmd.Env, "\n"), "OPENAI_API_KEY=sk-host") || strings.Contains(strings.Join(cmd.Argv, " "), "model_provider") {
		t.Fatalf("unmanaged launch = %q %v", cmd.Argv, err)
	}
}

// TestRouteModelKnowsOnlyTheRoutesModel: through a route the primary role
// is dropped (the launch sends the primary itself), the map's model passes,
// anything else is refused with MODEL_NOT_IN_ROUTE; without a route the
// model passes unchanged.
// TestCodexLoginTravelsAsTheAuthFile: a codex-subscription profile sets
// nothing in the environment and names $CODEX_HOME/auth.json as the file
// the launch writes; the policy pins Codex's credential store to the file.
func TestCodexLoginTravelsAsTheAuthFile(t *testing.T) {
	a := New()
	env, err := a.AuthEnv(agent.LaunchAuth{ProfileAlias: "chatgpt", Kind: auth.TypeCodexSubscription, Credential: auth.CredentialCodexLogin, Secret: secrets.New([]byte(`{"auth_mode":"chatgpt"}`))})
	if err != nil || len(env) != 0 {
		t.Fatalf("AuthEnv = %v %v", env, err)
	}
	if got := a.CredentialFile(spec()); got != "/home/dev/.codex/auth.json" {
		t.Fatalf("CredentialFile = %q", got)
	}
	s := spec()
	s.Auth = &agent.LaunchAuth{ProfileAlias: "chatgpt", Kind: auth.TypeCodexSubscription, Credential: auth.CredentialCodexLogin, Secret: secrets.New([]byte("{}"))}
	cmd, _, err := a.StartCommand(s)
	if err != nil {
		t.Fatal(err)
	}
	argv := strings.Join(cmd.Argv, " ")
	if strings.Contains(argv, "model_provider") || strings.Contains(argv, "--model") || !strings.Contains(argv, `cli_auth_credentials_store="file"`) {
		t.Fatalf("argv = %s", argv)
	}
	if env := strings.Join(cmd.Env, "\n"); strings.Contains(env, "OPENAI") || !strings.Contains(env, "CODEX_HOME=/home/dev/.codex") {
		t.Fatalf("env = %s", env)
	}
}

func TestRouteModelKnowsOnlyTheRoutesModel(t *testing.T) {
	a := New()
	la := agent.LaunchAuth{Kind: auth.KindOpenAIGateway, Models: map[string]string{"primary": "company-sonnet"}}
	for model, want := range map[string]string{"": "", "primary": "", "company-sonnet": "company-sonnet"} {
		if got, err := a.RouteModel(model, la); err != nil || got != want {
			t.Fatalf("RouteModel(%q) = %q %v, want %q", model, got, err, want)
		}
	}
	for _, model := range []string{"gpt-5", "opus", "sonnet"} {
		if _, err := a.RouteModel(model, la); ops.CodeOf(err) != auth.CodeModelNotInRoute {
			t.Fatalf("RouteModel(%q) = %v", model, err)
		}
	}
	if got, err := a.RouteModel("gpt-5", agent.LaunchAuth{Kind: auth.TypeClaudeSubscription}); err != nil || got != "gpt-5" {
		t.Fatalf("without a route = %q %v", got, err)
	}
}
