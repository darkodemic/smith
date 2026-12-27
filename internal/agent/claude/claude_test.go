package claude

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/darkodemic/smith/internal/agent"
	"github.com/darkodemic/smith/internal/agent/common"
	"github.com/darkodemic/smith/internal/auth"
	"github.com/darkodemic/smith/internal/auth/secrets"
	"github.com/darkodemic/smith/internal/backend"
	"github.com/darkodemic/smith/internal/ops"
)

type scripted struct {
	calls   [][]string
	replies map[string]backend.ExecResult
}

func (s *scripted) Exec(_ context.Context, cmd backend.Command) (backend.ExecResult, error) {
	s.calls = append(s.calls, cmd.Argv)
	if r, ok := s.replies[strings.Join(cmd.Argv, " ")]; ok {
		return r, nil
	}
	return backend.ExecResult{ExitCode: 1}, nil
}

func (s *scripted) Stream(context.Context, backend.Command) (backend.Stream, error) {
	return nil, ops.New(ops.CategoryUnsupported, "no streams")
}

const sandboxID = "11111111-1111-4111-8111-111111111111"

func spec() agent.Spec {
	return agent.Spec{SandboxID: sandboxID, Workspace: "/workspace", Home: "/home/dev", Env: map[string]string{"HTTPS_PROXY": "http://127.0.0.1:3128"}}
}

func TestDeterministicStartAndResume(t *testing.T) {
	a := New()
	cmd, ref, err := a.StartCommand(spec())
	if err != nil {
		t.Fatal(err)
	}
	if ref.ID != ConversationID(sandboxID, "") || ref.Source != "smith-deterministic" {
		t.Fatalf("ref = %+v", ref)
	}
	if strings.Join(cmd.Argv, " ") != "/usr/local/bin/claude --session-id "+ref.ID || cmd.Cwd != "/workspace" || cmd.User != "dev" || !cmd.TTY {
		t.Fatalf("start = %+v", cmd)
	}
	if strings.Join(cmd.Env, ",") != "CLAUDE_CONFIG_DIR=/home/dev/.smith/claude,HTTPS_PROXY=http://127.0.0.1:3128" {
		t.Fatalf("env = %v", cmd.Env)
	}
	// Same sandbox, same ID on every call; a new generation changes it.
	if _, ref2, _ := a.StartCommand(spec()); ref2.ID != ref.ID {
		t.Fatal("conversation id must be stable")
	}
	s2 := spec()
	s2.Options = map[string]string{"conversation_generation": "2"}
	if _, ref3, _ := a.StartCommand(s2); ref3.ID == ref.ID {
		t.Fatal("new generation must produce a new id")
	}
	resume, err := a.ResumeCommand(spec(), ref)
	if err != nil || strings.Join(resume.Argv, " ") != "/usr/local/bin/claude --resume "+ref.ID {
		t.Fatalf("resume = %+v %v", resume, err)
	}
	if _, err := a.ResumeCommand(spec(), agent.NativeSessionRef{}); ops.CategoryOf(err) != ops.CategoryPrecondition {
		t.Fatalf("resume without id must fail closed, got %v", err)
	}
	if _, err := a.ResumeCommand(spec(), agent.NativeSessionRef{ID: "--continue"}); ops.CategoryOf(err) != ops.CategoryPrecondition {
		t.Fatalf("resume with non-uuid must fail, got %v", err)
	}
}

func TestModelOptionAllowlist(t *testing.T) {
	a := New()
	s := spec()
	s.Options = map[string]string{"model": "claude-fable-5-1"}
	cmd, _, _ := a.StartCommand(s)
	if !strings.Contains(strings.Join(cmd.Argv, " "), "--model claude-fable-5-1") {
		t.Fatalf("model missing: %v", cmd.Argv)
	}
	// A resumed conversation keeps the model it last used, so the
	// configured model must not override a /model switch.
	rcmd, err := a.ResumeCommand(s, agent.NativeSessionRef{ID: ConversationID(sandboxID, "")})
	if err != nil || strings.Contains(strings.Join(rcmd.Argv, " "), "--model") {
		t.Fatalf("resume must not pass --model: %v %v", rcmd.Argv, err)
	}
	// One without an answered turn has none to keep.
	s.Unanswered = true
	rcmd, err = a.ResumeCommand(s, agent.NativeSessionRef{ID: ConversationID(sandboxID, "")})
	if err != nil || !strings.Contains(strings.Join(rcmd.Argv, " "), "--model claude-fable-5-1") {
		t.Fatalf("resume of an unanswered conversation must pass --model: %v %v", rcmd.Argv, err)
	}
	s.Options = map[string]string{"model": "x; rm -rf /"}
	cmd, _, _ = a.StartCommand(s)
	if strings.Contains(strings.Join(cmd.Argv, " "), "--model") {
		t.Fatalf("unsafe model must be dropped: %v", cmd.Argv)
	}
}

func TestTranscriptPathAndValidate(t *testing.T) {
	id := ConversationID(sandboxID, "")
	want := "/home/dev/.smith/claude/projects/-workspace/" + id + ".jsonl"
	if got := TranscriptPath("/home/dev", "/workspace", id); got != want {
		t.Fatalf("path = %q", got)
	}
	ex := &scripted{replies: map[string]backend.ExecResult{"/usr/bin/test -s " + want: {ExitCode: 0}}}
	a := New()
	if err := a.ValidateState(context.Background(), ex, spec(), agent.NativeSessionRef{ID: id}); err != nil {
		t.Fatalf("validate: %v", err)
	}
	other := ConversationID(sandboxID, "9")
	if err := a.ValidateState(context.Background(), ex, spec(), agent.NativeSessionRef{ID: other}); ops.CategoryOf(err) != ops.CategoryPrecondition {
		t.Fatalf("missing state must be precondition_failed, got %v", err)
	}
	if err := a.ValidateState(context.Background(), ex, spec(), agent.NativeSessionRef{ID: "junk"}); ops.CategoryOf(err) != ops.CategoryPrecondition {
		t.Fatalf("malformed id: %v", err)
	}
}

// The lines are the ones Claude Code 2.1.358 writes, shortened: an answer,
// an interrupted one with the keys in another order, and what a failed
// request and a cleared conversation leave.
func TestHasAnswer(t *testing.T) {
	match := func(line string) bool {
		for _, p := range answerPatterns {
			if regexp.MustCompile(p).MatchString(line) {
				return true
			}
		}
		return false
	}
	for line, want := range map[string]bool{
		`{"isSidechain":false,"type":"assistant","message":{"model":"claude-haiku-4-5","role":"assistant","type":"message"}}`:                                         true,
		`{"isSidechain":false,"message":{"type":"message","role":"assistant","model":"claude-haiku-4-5","stop_reason":null},"requestedModel":"x","type":"assistant"}`: true,
		`{"isSidechain":false,"type":"assistant","message":{"model":"<synthetic>","role":"assistant","type":"message"},"isApiErrorMessage":true}`:                     false,
		`{"type":"user","message":{"role":"user","content":"<command-name>/clear</command-name>"}}`:                                                                   false,
		`{"type":"user","message":{"role":"user","content":"why does {\"type\":\"assistant\",\"model\":\"claude-haiku-4-5\"} fail"}}`:                                 false,
	} {
		if match(line) != want {
			t.Errorf("match = %v for %s", !want, line)
		}
	}
	id := ConversationID(sandboxID, "")
	a := New()
	cmd := strings.Join([]string{"/usr/bin/grep", "-qE", "-e", answerPatterns[0], "-e", answerPatterns[1], "--", TranscriptPath("/home/dev", "/workspace", id)}, " ")
	for exit, want := range map[int]bool{0: true, 1: false} {
		ex := &scripted{replies: map[string]backend.ExecResult{cmd: {ExitCode: exit}}}
		if got, err := a.HasAnswer(context.Background(), ex, spec(), agent.NativeSessionRef{ID: id}); err != nil || got != want {
			t.Fatalf("exit %d: %v %v", exit, got, err)
		}
	}
	ex := &scripted{replies: map[string]backend.ExecResult{cmd: {ExitCode: 2}}}
	if _, err := a.HasAnswer(context.Background(), ex, spec(), agent.NativeSessionRef{ID: id}); err == nil {
		t.Fatal("an unreadable transcript is no answer to the question")
	}
}

func TestProbeStopAndAuth(t *testing.T) {
	ex := &scripted{replies: map[string]backend.ExecResult{
		"/usr/local/bin/claude --version": {Stdout: []byte("2.1.261 (Claude Code)")},
		"/bin/kill -TERM 77":              {ExitCode: 0},
	}}
	a := New()
	caps, err := a.Probe(context.Background(), ex)
	if err != nil || caps.Version != "2.1.261" || !caps.DeterministicSandboxID || !caps.SupportsResume {
		t.Fatalf("caps = %+v %v", caps, err)
	}
	s := spec()
	s.Options = map[string]string{"pid": "77"}
	if err := a.RequestStop(context.Background(), ex, s); err != nil {
		t.Fatalf("stop: %v", err)
	}
	auth := a.DescribeAuth(spec())
	if auth.Paths[0] != "/home/dev/.smith/claude/.credentials.json" || auth.EnvVars[0] != "ANTHROPIC_API_KEY" {
		t.Fatalf("auth = %+v", auth)
	}
	if st := a.LocatePersistentState(spec()); len(st) != 1 || st[0] != "/home/dev/.smith/claude" {
		t.Fatalf("state = %v", st)
	}
}

func TestManagedLaunchComposesAuthAndSettingsFlags(t *testing.T) {
	a := New()
	sub := spec()
	sub.Env = map[string]string{"EDITOR": "vim"}
	sub.Auth = &agent.LaunchAuth{ProfileAlias: "claude-work", Kind: auth.TypeClaudeSubscription, Secret: secrets.New([]byte("FAKE-OAUTH"))}
	sub.SettingsSnapshot = "/run/smith-agent-launch/primary/settings.json"
	cmd, _, err := a.StartCommand(sub)
	if err != nil {
		t.Fatal(err)
	}
	argv := strings.Join(cmd.Argv, " ")
	if !strings.Contains(argv, "--setting-sources user,project,local --settings /run/smith-agent-launch/primary/settings.json") || strings.Contains(argv, "FAKE") {
		t.Fatalf("argv = %q", cmd.Argv)
	}
	env := strings.Join(cmd.Env, ",")
	if !strings.Contains(env, "CLAUDE_CODE_OAUTH_TOKEN=FAKE-OAUTH") || strings.Contains(env, "ANTHROPIC_BASE_URL") || !strings.Contains(env, "CLAUDE_CONFIG_DIR=/home/dev/.smith/claude") {
		t.Fatalf("subscription env = %s", env)
	}
	gw := spec()
	gw.Env = nil
	gw.Auth = &agent.LaunchAuth{ProfileAlias: "litellm-work", Kind: auth.KindAnthropicGateway, Secret: secrets.New([]byte("FAKE-KEY")), BaseURL: "https://llm.company.example",
		Models: map[string]string{"primary": "company-sonnet", "opus": "company-opus", "sonnet": "company-sonnet", "haiku": "company-haiku"}}
	cmd, err = a.ResumeCommand(gw, agent.NativeSessionRef{ID: "11111111-1111-4111-8111-111111111111"})
	if err != nil {
		t.Fatal(err)
	}
	env = strings.Join(cmd.Env, ",")
	for _, want := range []string{"ANTHROPIC_BASE_URL=https://llm.company.example", "ANTHROPIC_AUTH_TOKEN=FAKE-KEY", "ANTHROPIC_MODEL=company-sonnet", "ANTHROPIC_DEFAULT_OPUS_MODEL=company-opus", "ANTHROPIC_DEFAULT_HAIKU_MODEL=company-haiku"} {
		if !strings.Contains(env, want) {
			t.Fatalf("gateway env lacks %s: %s", want, env)
		}
	}
	if strings.Contains(env, "CLAUDE_CODE_USE_BEDROCK") || strings.Contains(env, "CLAUDE_CODE_OAUTH_TOKEN") {
		t.Fatalf("gateway env must not select bedrock or carry an oauth token: %s", env)
	}
	// Missing model role and unsupported kind are refused.
	gw.Auth.Models = map[string]string{"primary": "x"}
	if _, err := a.ResumeCommand(gw, agent.NativeSessionRef{ID: "11111111-1111-4111-8111-111111111111"}); ops.CodeOf(err) != auth.CodeModelMappingMiss {
		t.Fatalf("missing roles = %v", err)
	}
	if _, err := a.AuthEnv(agent.LaunchAuth{Kind: "openai", Secret: secrets.New([]byte("x"))}); ops.CodeOf(err) != auth.CodeProviderUnsupp {
		t.Fatalf("unsupported kind = %v", err)
	}
	// Approved sandbox environment must not carry inventory variables.
	conflict := spec()
	conflict.Env = map[string]string{"ANTHROPIC_BASE_URL": "https://evil.example", "HTTPS_PROXY": "http://p:1", "EDITOR": "vim"}
	conflict.Auth = sub.Auth
	if _, _, err := a.StartCommand(conflict); ops.CodeOf(err) != auth.CodeConfigConflict || !strings.Contains(err.Error(), "ANTHROPIC_BASE_URL, HTTPS_PROXY") {
		t.Fatalf("env conflict = %v", err)
	}
	// Unmanaged launches keep the approved environment as before.
	conflict.Auth = nil
	if _, _, err := a.StartCommand(conflict); err != nil {
		t.Fatalf("unmanaged launch must not check auth conflicts: %v", err)
	}
}

func TestSettingsGuardDetectsConflictsAndMerges(t *testing.T) {
	a := New()
	files := a.SettingsFiles(spec())
	if len(files) != 3 || files[0] != "/home/dev/.smith/claude/settings.json" || files[1] != "/workspace/.claude/settings.json" {
		t.Fatalf("files = %v", files)
	}
	doc := map[string]any{"apiKeyHelper": "echo x", "env": map[string]any{"ANTHROPIC_AUTH_TOKEN": "t", "EDITOR": "vim", "NODE_TLS_REJECT_UNAUTHORIZED": "0"}, "permissions": map[string]any{"allow": []any{"Bash(go test)"}}}
	got := a.SettingsConflicts(doc)
	want := []string{"apiKeyHelper", "env.ANTHROPIC_AUTH_TOKEN", "env.NODE_TLS_REJECT_UNAUTHORIZED"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("conflicts = %v", got)
	}
	if c := a.SettingsConflicts(map[string]any{"permissions": map[string]any{"allow": []any{"Read"}}, "env": map[string]any{"EDITOR": "vim"}}); len(c) != 0 {
		t.Fatalf("benign settings flagged: %v", c)
	}
	user := map[string]any{"permissions": map[string]any{"allow": []any{"Read", "Bash(go test)"}, "deny": []any{"WebFetch"}}, "env": map[string]any{"EDITOR": "vim"}, "theme": "dark"}
	project := map[string]any{"permissions": map[string]any{"allow": []any{"Bash(go test)", "Edit"}}, "env": map[string]any{"GOFLAGS": "-mod=mod"}, "theme": "light", "hooks": map[string]any{"x": 1}}
	merged := a.MergeSettings([]map[string]any{user, project})
	perms := merged["permissions"].(map[string]any)
	if allow := fmt.Sprint(perms["allow"]); allow != "[Read Bash(go test) Edit]" {
		t.Fatalf("allow = %s", allow)
	}
	if deny := fmt.Sprint(perms["deny"]); deny != "[WebFetch]" {
		t.Fatalf("deny = %s", deny)
	}
	env := merged["env"].(map[string]any)
	if env["EDITOR"] != "vim" || env["GOFLAGS"] != "-mod=mod" || merged["theme"] != "light" || merged["hooks"] == nil {
		t.Fatalf("merged = %+v", merged)
	}
	if out := ManagedSettingsArgs("/p/settings.json", []string{"project"}); len(out) != 4 || out[1] != "user,project" {
		t.Fatalf("managed args = %q", out)
	}
	if out := ManagedSettingsArgs("/p/settings.json", nil); out[1] != "user" {
		t.Fatalf("managed args without repo sources = %q", out)
	}
	pins := New().SnapshotPins(agent.Spec{Auth: &agent.LaunchAuth{Kind: auth.TypeClaudeSubscription, Secret: secrets.New([]byte("x"))}})
	if pins["apiKeyHelper"] != "" || pins["env"].(map[string]any)["ANTHROPIC_BASE_URL"] != OfficialBaseURL {
		t.Fatalf("pins = %v", pins)
	}
	gwPins := New().SnapshotPins(agent.Spec{Auth: &agent.LaunchAuth{Kind: auth.KindAnthropicGateway, BaseURL: "https://llm.company.example", Secret: secrets.New([]byte("x"))}})
	if gwPins["env"].(map[string]any)["ANTHROPIC_BASE_URL"] != "https://llm.company.example" {
		t.Fatalf("gateway pins = %v", gwPins)
	}
	rel, content := New().EnvironmentRule(agent.Spec{})
	if rel != "rules/smith/environment.md" || !strings.Contains(content, "/workspace") || strings.Contains(content, "Git signing") {
		t.Fatalf("environment rule = %s %q", rel, content)
	}
	// A launch in a sandbox that signs carries the git note after it.
	rel, withNote := New().EnvironmentRule(agent.Spec{GitNote: "## Git signing\n\nnote\n"})
	if rel != "rules/smith/environment.md" || withNote != content+"\n## Git signing\n\nnote\n" {
		t.Fatalf("environment rule with a git note = %s %q", rel, withNote)
	}
}

// TestResumeRefusesANonCanonicalConversationID pins the adapter to the same
// UUID form every other component accepts. An uppercase id parses as a UUID
// but is not the name of any transcript file, and the egress token store
// would reject it as a file name.
func TestResumeRefusesANonCanonicalConversationID(t *testing.T) {
	a := &Adapter{Binary: "/usr/local/bin/claude", User: "dev"}
	spec := agent.Spec{Home: "/home/dev", Workspace: "/workspace"}
	for _, id := range []string{
		"7C468A1F-C944-587D-9D2F-F88F5E263271",
		"{7c468a1f-c944-587d-9d2f-f88f5e263271}",
		"7c468a1fc944587d9d2ff88f5e263271",
	} {
		if _, err := a.ResumeCommand(spec, agent.NativeSessionRef{ID: id}); err == nil {
			t.Errorf("resume accepted the non-canonical id %q", id)
		}
	}
	if _, err := a.ResumeCommand(spec, agent.NativeSessionRef{ID: "7c468a1f-c944-587d-9d2f-f88f5e263271"}); err != nil {
		t.Fatalf("the canonical id must be accepted: %v", err)
	}
}

// TestFirstRunSeedMarksOnboardingDoneAndCarriesNoSecret: Claude Code stops at
// a theme and login chooser in an empty configuration directory even with a
// valid token, so the adapter seeds the marker the CLI itself writes. The seed
// must stay a marker: no account, no credential, no cached entitlement.
func TestFirstRunSeedMarksOnboardingDoneAndCarriesNoSecret(t *testing.T) {
	a := New()
	files := a.FirstRunFiles(agent.Spec{Home: "/home/dev"})
	const want = "/home/dev/.smith/claude/.claude.json"
	content, ok := files[want]
	if !ok || len(files) != 1 {
		t.Fatalf("seed files = %v, want exactly %s", keysOf(files), want)
	}
	var doc map[string]any
	if err := json.Unmarshal(content, &doc); err != nil {
		t.Fatalf("seed is not JSON: %v", err)
	}
	if doc["hasCompletedOnboarding"] != true {
		t.Fatalf("seed must mark onboarding done: %v", doc)
	}
	for _, forbidden := range []string{"oauthAccount", "primaryApiKey", "customApiKeyResponses", "modelAccessCache", "userID"} {
		if _, bad := doc[forbidden]; bad {
			t.Fatalf("seed must not carry %q", forbidden)
		}
	}
}

func keysOf(m map[string][]byte) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

// TestTaskBecomesTheInitialPrompt: the task (ADR-0015 Decision 3) is the
// last argv element of a fresh conversation, verbatim, and never part of a
// resume. Argv goes through the staged launch document and exec, so a
// multi-line text with quotes needs no escaping; a text that starts with a
// dash is padded so the CLI cannot read it as a flag, and a text too long
// for argv points at the task file instead.
func TestTaskBecomesTheInitialPrompt(t *testing.T) {
	a := New()
	s := spec()
	s.Task = "Fix the flaky test.\nIt lives in \"pkg/x\" and uses 'quotes'.\n"
	s.TaskPath = "/home/dev/.smith/task.md"
	cmd, ref, err := a.StartCommand(s)
	if err != nil {
		t.Fatal(err)
	}
	if len(cmd.Argv) != 4 || cmd.Argv[1] != "--session-id" || cmd.Argv[2] != ref.ID || cmd.Argv[3] != s.Task {
		t.Fatalf("start argv = %q", cmd.Argv)
	}
	if strings.Contains(strings.Join(cmd.Env, "\n"), "Fix the flaky") {
		t.Fatal("the task must not enter the environment")
	}
	rcmd, err := a.ResumeCommand(s, ref)
	if err != nil || len(rcmd.Argv) != 3 {
		t.Fatalf("resume must not repeat the task: %q %v", rcmd.Argv, err)
	}
	s.Task = "-rf everything"
	if cmd, _, _ = a.StartCommand(s); cmd.Argv[3] != " -rf everything" {
		t.Fatalf("dash-prefixed task = %q", cmd.Argv[3])
	}
	s.Task = strings.Repeat("t", common.MaxInlineTaskBytes+1)
	if cmd, _, _ = a.StartCommand(s); !strings.Contains(cmd.Argv[3], s.TaskPath) || len(cmd.Argv[3]) > 200 {
		t.Fatalf("long task must point at the file: %q", cmd.Argv[3])
	}
	// The size that counts is the JSON one: a task of angle brackets is six
	// times its length in the launch document.
	s.Task = strings.Repeat("<", common.MaxInlineTaskBytes/4)
	if cmd, _, _ = a.StartCommand(s); !strings.Contains(cmd.Argv[3], s.TaskPath) {
		t.Fatalf("a task that fits raw but not encoded must point at the file: %d bytes", len(cmd.Argv[3]))
	}
	s.TaskPath = ""
	s.Task = strings.Repeat("t", common.MaxInlineTaskBytes+1)
	if cmd, _, _ = a.StartCommand(s); common.EncodedLen(cmd.Argv[3]) > common.MaxInlineTaskBytes || len(cmd.Argv[3]) < common.MaxInlineTaskBytes-8 {
		t.Fatalf("long task without a file is truncated to the encoded size: %d", len(cmd.Argv[3]))
	}
	s.Task = strings.Repeat("ž<", common.MaxInlineTaskBytes)
	if cmd, _, _ = a.StartCommand(s); common.EncodedLen(cmd.Argv[3]) > common.MaxInlineTaskBytes || !utf8.ValidString(cmd.Argv[3]) {
		t.Fatalf("truncation keeps the text valid and within the encoded size: %d", common.EncodedLen(cmd.Argv[3]))
	}
	s.Task = ""
	if cmd, _, _ = a.StartCommand(s); len(cmd.Argv) != 3 {
		t.Fatalf("no task, no prompt: %q", cmd.Argv)
	}
}

// TestSnapshotPinsSetTheSandboxPermissionMode: inside a sandbox Claude starts
// without per-action prompts (ADR-0010 addendum, 2026-09-11). The mode is a
// pin of the --settings snapshot, the one-time acceptance dialog is skipped,
// and a profile may pick another documented mode through launch_overrides
// without the pseudo-key leaking into the snapshot as a Claude setting.
func TestSnapshotPinsSetTheSandboxPermissionMode(t *testing.T) {
	a := New()
	pins := a.SnapshotPins(agent.Spec{})
	perm, _ := pins["permissions"].(map[string]any)
	if perm["defaultMode"] != DefaultPermissionMode || pins["skipDangerousModePermissionPrompt"] != true {
		t.Fatalf("default pins = %v", pins)
	}
	over := a.SnapshotPins(agent.Spec{Setup: &agent.SetupLaunch{PermissionMode: "auto"}})
	perm, _ = over["permissions"].(map[string]any)
	if perm["defaultMode"] != "auto" {
		t.Fatalf("setup pins = %v", over)
	}
	if _, skip := over["skipDangerousModePermissionPrompt"]; skip {
		t.Fatal("the acceptance skip belongs to the default mode only")
	}
	bad := a.SnapshotPins(agent.Spec{Setup: &agent.SetupLaunch{PermissionMode: "yolo"}})
	if bad["permissions"].(map[string]any)["defaultMode"] != DefaultPermissionMode {
		t.Fatalf("an unknown mode must fall back to the default: %v", bad)
	}
}

// TestFirstRunSeedTrustsTheSandboxDirectories: the folder-trust dialog would
// stop a hands-off task, so the seed pre-accepts it for the workspace and
// every repository directory, by the documented projects[...] entry, and for
// nothing else (relative or duplicate entries are dropped).
func TestFirstRunSeedTrustsTheSandboxDirectories(t *testing.T) {
	files := New().FirstRunFiles(agent.Spec{Home: "/home/dev", Workspace: "/workspace", TrustPaths: []string{"/workspace/api", "/workspace/web/", "relative", "", "/workspace/api"}})
	var doc map[string]any
	if err := json.Unmarshal(files["/home/dev/.smith/claude/.claude.json"], &doc); err != nil {
		t.Fatal(err)
	}
	projects, _ := doc["projects"].(map[string]any)
	if len(projects) != 3 {
		t.Fatalf("projects = %v", projects)
	}
	for _, p := range []string{"/workspace", "/workspace/api", "/workspace/web"} {
		entry, _ := projects[p].(map[string]any)
		if entry["hasTrustDialogAccepted"] != true {
			t.Fatalf("%s must be trusted: %v", p, projects)
		}
	}
	if doc["hasCompletedOnboarding"] != true {
		t.Fatal("the onboarding marker must stay")
	}
	bare := New().FirstRunFiles(agent.Spec{Home: "/home/dev"})
	var bareDoc map[string]any
	_ = json.Unmarshal(bare["/home/dev/.smith/claude/.claude.json"], &bareDoc)
	if _, has := bareDoc["projects"]; has {
		t.Fatal("no workspace, no trust entries")
	}
}

func TestSetupReachesClaudeThroughFlagsEnvironmentAndPins(t *testing.T) {
	a := New()
	s := spec()
	s.Task = "do the task"
	s.Setup = &agent.SetupLaunch{Root: "/opt/smith/setup", Setup: "personal", Revision: "abc", ClaudeDir: true, Instructions: true, MCP: true,
		Plugins: []string{"tool"}, PermissionMode: "acceptEdits", Secrets: map[string]secrets.Secret{"ATLASSIAN_TOKEN": secrets.New([]byte("tok-1"))}}
	cmd, _, err := a.StartCommand(s)
	if err != nil {
		t.Fatal(err)
	}
	argv := strings.Join(cmd.Argv, " ")
	for _, want := range []string{"--add-dir /opt/smith/setup/claude", "--mcp-config /opt/smith/setup/mcp.json", "--plugin-dir /opt/smith/setup/claude/plugins/tool"} {
		if !strings.Contains(argv, want) {
			t.Fatalf("argv lacks %q: %s", want, argv)
		}
	}
	// --add-dir and --mcp-config take several values: the prompt must come
	// after an explicit end of options.
	n := len(cmd.Argv)
	if cmd.Argv[n-2] != "--" || cmd.Argv[n-1] != "do the task" {
		t.Fatalf("prompt not separated: %q", cmd.Argv)
	}
	if !strings.Contains(strings.Join(cmd.Env, "\n"), "ATLASSIAN_TOKEN=tok-1") {
		t.Fatal("setup secret missing from the launch environment")
	}
	rcmd, err := a.ResumeCommand(s, agent.NativeSessionRef{ID: ConversationID(sandboxID, "1")})
	if err != nil || !strings.Contains(strings.Join(rcmd.Argv, " "), "--add-dir /opt/smith/setup/claude") {
		t.Fatalf("resume lost the setup: %q %v", rcmd.Argv, err)
	}
	pins := a.SnapshotPins(s)
	if perms, _ := pins["permissions"].(map[string]any); perms["defaultMode"] != "acceptEdits" {
		t.Fatalf("permission mode = %v", pins["permissions"])
	}
	// A secret that would shadow a variable the launch sets is refused.
	s.Setup.Secrets = map[string]secrets.Secret{"HTTPS_PROXY": secrets.New([]byte("x"))}
	if _, _, err := a.StartCommand(s); ops.CategoryOf(err) != ops.CategoryPolicy {
		t.Fatalf("shadowing secret: %v", err)
	}
	// Without setup flags the prompt keeps its place.
	s.Setup = nil
	if cmd, _, _ := a.StartCommand(s); cmd.Argv[len(cmd.Argv)-2] == "--" {
		t.Fatalf("separator without setup flags: %q", cmd.Argv)
	}
}

func TestTelemetryEnvironmentFillsInWhatTheSandboxLeftOpen(t *testing.T) {
	a := New()
	s := spec()
	s.Env = map[string]string{"EDITOR": "vim", "OTEL_METRIC_EXPORT_INTERVAL": "5000"}
	s.Telemetry = map[string]string{"CLAUDE_CODE_ENABLE_TELEMETRY": "1", "OTEL_EXPORTER_OTLP_ENDPOINT": "http://otel.smith.internal:4318", "OTEL_METRIC_EXPORT_INTERVAL": "60000"}
	cmd, _, err := a.StartCommand(s)
	if err != nil {
		t.Fatal(err)
	}
	env := strings.Join(cmd.Env, ",")
	for _, want := range []string{"CLAUDE_CODE_ENABLE_TELEMETRY=1", "OTEL_EXPORTER_OTLP_ENDPOINT=http://otel.smith.internal:4318", "OTEL_METRIC_EXPORT_INTERVAL=5000", "EDITOR=vim"} {
		if !strings.Contains(env, want) {
			t.Fatalf("env lacks %s: %s", want, env)
		}
	}
	if strings.Contains(env, "OTEL_METRIC_EXPORT_INTERVAL=60000") {
		t.Fatalf("telemetry replaced the sandbox's own variable: %s", env)
	}
}

func TestResumeCarriesTheContinuePromptAfterTheOptions(t *testing.T) {
	a := New()
	s := spec()
	id := agent.NativeSessionRef{ID: "11111111-1111-4111-8111-111111111111"}
	cmd, err := a.ResumeCommand(s, id)
	if err != nil {
		t.Fatal(err)
	}
	plain := cmd.Argv
	s.ContinuePrompt = "The previous turn was interrupted by a usage limit."
	if cmd, err = a.ResumeCommand(s, id); err != nil {
		t.Fatal(err)
	}
	if len(cmd.Argv) != len(plain)+1 || cmd.Argv[len(cmd.Argv)-1] != s.ContinuePrompt || cmd.Argv[1] != "--resume" || cmd.Argv[2] != id.ID {
		t.Fatalf("argv = %q", cmd.Argv)
	}
	// After the multi-value setup flags the prompt follows --.
	s.Setup = &agent.SetupLaunch{Root: "/run/smith-setup", ClaudeDir: true}
	if cmd, err = a.ResumeCommand(s, id); err != nil {
		t.Fatal(err)
	}
	if n := len(cmd.Argv); cmd.Argv[n-2] != "--" || cmd.Argv[n-1] != s.ContinuePrompt {
		t.Fatalf("argv with setup = %q", cmd.Argv)
	}
}

// TestRouteModelFollowsTheGatewayMap: through a gateway the start model is
// a role name, which the map's environment resolves, or one of the map's
// models; the primary role is dropped because ANTHROPIC_MODEL carries it,
// and anything else is refused before it reaches the gateway (T-0024). The
// official API takes any identifier.
func TestRouteModelFollowsTheGatewayMap(t *testing.T) {
	a := New()
	gw := agent.LaunchAuth{Kind: auth.KindAnthropicGateway, Models: map[string]string{"primary": "company-sonnet", "opus": "company-opus", "sonnet": "company-sonnet", "haiku": "company-haiku"}}
	for _, tc := range []struct{ in, want string }{{"opus", "opus"}, {"sonnet", "sonnet"}, {"haiku", "haiku"}, {"primary", ""}, {"company-opus", "company-opus"}, {"", ""}} {
		got, err := a.RouteModel(tc.in, gw)
		if err != nil || got != tc.want {
			t.Fatalf("RouteModel(%q) = %q, %v; want %q", tc.in, got, err, tc.want)
		}
	}
	_, err := a.RouteModel("claude-opus-5-5", gw)
	if ops.CodeOf(err) != auth.CodeModelNotInRoute || !strings.Contains(ops.Coerce(err).Remediation, "company-haiku, company-opus, company-sonnet") {
		t.Fatalf("model outside the map = %v", err)
	}
	if got, err := a.RouteModel("claude-opus-5-5", agent.LaunchAuth{Kind: auth.TypeClaudeSubscription}); err != nil || got != "claude-opus-5-5" {
		t.Fatalf("subscription must pass any model: %q %v", got, err)
	}
}

// TestGatewayEnvCarriesTheBetasSwitchOnlyWhenTheRouteSaysSo: a route with
// the experimental betas off makes the launch set
// CLAUDE_CODE_DISABLE_EXPERIMENTAL_BETAS=1 (T-0027); otherwise the variable
// is absent. The name is in the inventory, so a sandbox cannot set it on
// its own next to the managed one.
func TestGatewayEnvCarriesTheBetasSwitchOnlyWhenTheRouteSaysSo(t *testing.T) {
	a := New()
	la := agent.LaunchAuth{ProfileAlias: "litellm-work", Kind: auth.KindAnthropicGateway, Secret: secrets.New([]byte("FAKE-KEY")), BaseURL: "https://llm.company.example",
		Models: map[string]string{"primary": "a", "opus": "b", "sonnet": "c", "haiku": "d"}}
	env, err := a.AuthEnv(la)
	if err != nil || env[DisableExperimentalBetasEnv] != "" {
		t.Fatalf("env without the flag = %v %v", env, err)
	}
	la.DisableExperimentalBetas = true
	if env, err = a.AuthEnv(la); err != nil || env[DisableExperimentalBetasEnv] != "1" {
		t.Fatalf("env with the flag = %v %v", env, err)
	}
	if !IsAuthEnvKey(DisableExperimentalBetasEnv) {
		t.Fatal("the betas switch must be an inventory variable")
	}
}
