package sandbox

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/darkodemic/smith/internal/agent"
	fakeagent "github.com/darkodemic/smith/internal/agent/fake"
	"github.com/darkodemic/smith/internal/auth"
	"github.com/darkodemic/smith/internal/auth/secrets"
	"github.com/darkodemic/smith/internal/backend"
	"github.com/darkodemic/smith/internal/backend/fake"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/project"
	"github.com/darkodemic/smith/internal/store"
	"github.com/darkodemic/smith/internal/terminal/herdrtui"
)

// authFake is the fake agent with a Smith-managed credential: it delivers
// the secret as FAKE_AUTH_TOKEN and refuses inventory variables, like the
// Claude adapter, but stays deterministic and free.
type authFake struct{ *fakeagent.Adapter }

func (a authFake) Name() string { return "fakeauth" }

func (a authFake) AuthEnv(la agent.LaunchAuth) (map[string]string, error) {
	env := map[string]string{"FAKE_AUTH_TOKEN": string(la.Secret.Bytes()), "FAKE_AUTH_KIND": la.Kind}
	if la.BaseURL != "" {
		env["FAKE_BASE_URL"] = la.BaseURL
	}
	return env, nil
}

func (a authFake) EnvConflicts(env map[string]string) []string {
	var out []string
	for k := range env {
		if strings.HasPrefix(k, "FAKE_AUTH_") {
			out = append(out, k)
		}
	}
	return out
}

// RouteModel mirrors the Claude adapter: through a gateway the start model
// has to be a role name or a model of the map (T-0024).
func (a authFake) RouteModel(model string, la agent.LaunchAuth) (string, error) {
	if la.Kind != auth.KindAnthropicGateway {
		return model, nil
	}
	return auth.RouteStartModel(la.Models, model)
}

func (a authFake) withAuth(cmd backend.Command, spec agent.Spec) (backend.Command, error) {
	if spec.Auth == nil {
		return cmd, nil
	}
	ae, err := a.AuthEnv(*spec.Auth)
	if err != nil {
		return cmd, err
	}
	for k, v := range ae {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	return cmd, nil
}

func (a authFake) StartCommand(spec agent.Spec) (backend.Command, agent.NativeSessionRef, error) {
	cmd, ref, err := a.Adapter.StartCommand(spec)
	if err != nil {
		return cmd, ref, err
	}
	// Like the Claude adapter, the fake passes the start model as --model.
	if m := spec.Options["model"]; m != "" {
		cmd.Argv = append(cmd.Argv, "--model", m)
	}
	cmd, err = a.withAuth(cmd, spec)
	return cmd, ref, err
}

func (a authFake) ResumeCommand(spec agent.Spec, ref agent.NativeSessionRef) (backend.Command, error) {
	cmd, err := a.Adapter.ResumeCommand(spec, ref)
	if err != nil {
		return cmd, err
	}
	return a.withAuth(cmd, spec)
}

// HomeLauncher mirrors the Claude adapter: a launcher of its own in the
// sandbox home, linked from ~/.local/bin (T-0028).
func (a authFake) HomeLauncher(spec agent.Spec) agent.Launcher {
	return agent.Launcher{Path: spec.Home + "/.local/share/fakeauth/versions/smith", Content: []byte("#!/bin/sh\nexit 0\n"), Link: spec.Home + "/.local/bin/fakeauth"}
}

// ManagedSettings and ManagedConflicts mirror the Claude adapter's managed
// layer (T-0026) with a small rule: the hook lock and inventory variables
// are conflicts.
func (a authFake) ManagedSettings(agent.Spec) agent.ManagedSettings {
	return agent.ManagedSettings{File: "/etc/fakeauth/managed.json", DropInDir: "/etc/fakeauth/managed.d", Noted: map[string]string{"/etc/fakeauth/managed-mcp.json": "adds MCP servers"}}
}

func (a authFake) ManagedConflicts(_ agent.Spec, doc map[string]any) []string {
	out := a.EnvConflictsOfSettings(doc)
	if _, ok := doc["allowManagedHooksOnly"]; ok {
		out = append(out, "allowManagedHooksOnly")
	}
	return out
}

// EnvConflictsOfSettings names the inventory variables of a settings
// document's env block, like the Claude adapter's SettingsConflicts.
func (a authFake) EnvConflictsOfSettings(doc map[string]any) []string {
	var out []string
	if env, ok := doc["env"].(map[string]any); ok {
		for k := range env {
			if strings.HasPrefix(k, "FAKE_AUTH_") {
				out = append(out, "env."+k)
			}
		}
	}
	return out
}

var _ agent.AuthConsumer = authFake{}
var _ agent.ModelRouter = authFake{}
var _ agent.HomeLauncher = authFake{}
var _ agent.ManagedGuard = authFake{}

type authHarness struct {
	*interactiveHarness
	sim      *herdrSim
	auth     *auth.Service
	projects *project.Service
}

func newAuthHarness(t *testing.T) *authHarness {
	t.Helper()
	h := newInteractiveHarness(t)
	sim := newHerdrSim(h.harness)
	sim.install()
	prov := herdrtui.New()
	prov.LaunchTimeout = 2 * time.Second
	prov.Sleep = func(time.Duration) {}
	as := auth.New(h.st, secrets.NewMemory())
	as.AllowInsecureGateway = true
	ps := project.New(h.st, as)
	adapters := map[string]agent.Adapter{}
	for k, v := range h.svc.adapters {
		adapters[k] = v
	}
	adapters["fakeauth"] = authFake{fakeagent.New()}
	svc, err := New(Options{Store: h.st, Backend: h.be, Adapters: adapters, Config: h.cfg, Access: h.am, Auth: as, Projects: ps,
		TerminalLauncher: TerminalLauncher{Provider: prov, User: "dev"},
		Holder:           "test-daemon", AgentStopGrace: 60 * time.Millisecond, PollInterval: 5 * time.Millisecond, StopGrace: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	h.svc = svc
	return &authHarness{interactiveHarness: h, sim: sim, auth: as, projects: ps}
}

func (h *authHarness) createAuth(name, projectName string) *SandboxInfo {
	h.t.Helper()
	info, err := h.svc.Create(h.ctx, h.oc(), CreateRequest{Name: name, Adapter: "fakeauth", Project: projectName})
	if err != nil {
		h.t.Fatalf("Create(%s): %v", name, err)
	}
	return info
}

// stagedEnv returns the env of the last launch document the pane resolved.
func (h *authHarness) stagedEnv() map[string]string {
	h.t.Helper()
	if len(h.sim.staged) == 0 {
		h.t.Fatal("no staged launch")
	}
	return h.sim.staged[len(h.sim.staged)-1].Env
}

func TestManagedLaunchDeliversOnlyTheSelectedCredentialThroughStaging(t *testing.T) {
	h := newAuthHarness(t)
	ctx := context.Background()
	if _, err := h.auth.Add(ctx, auth.AddRequest{Alias: "claude-work", Kind: auth.TypeClaudeSubscription, Secret: []byte("FAKE-TOKEN-WORK")}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.auth.Add(ctx, auth.AddRequest{Alias: "claude-personal", Kind: auth.TypeClaudeSubscription, Secret: []byte("FAKE-TOKEN-PERSONAL")}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.projects.Add(ctx, "company-product", "work"); err != nil {
		t.Fatal(err)
	}
	if _, err := h.projects.Allow(ctx, "company-product", "fakeauth", "claude-work", true); err != nil {
		t.Fatal(err)
	}
	// A sandbox of an unknown project cannot start its agent, even with a
	// global default (C07); the runtime stays up for editor use.
	if err := h.auth.SetDefault(ctx, "fakeauth", "claude-personal"); err != nil {
		t.Fatal(err)
	}
	h.createAuth("stray", "unknown-repo")
	_, err := h.svc.Start(h.ctx, h.oc(), "stray", StartOptions{})
	if ops.CodeOf(err) != auth.CodeProfileRequired {
		t.Fatalf("start without project = %v", err)
	}
	stray, _ := h.svc.Inspect(h.ctx, "stray")
	if stray.Sandbox.ObservedRuntimeState != string(RuntimeRunning) || stray.Agent.ObservedAgentState != string(AgentFailed) || stray.Auth == nil || stray.Auth.Status != AuthStatusUnconfigured {
		t.Fatalf("stray after failed agent start = runtime %s agent %s auth %+v", stray.Sandbox.ObservedRuntimeState, stray.Agent.ObservedAgentState, stray.Auth)
	}

	// The granted project default is delivered only through the staged
	// launch document (C04, C19, C22 shapes).
	created := h.createAuth("demo", "company-product")
	started, err := h.svc.Start(h.ctx, h.oc(), "demo", StartOptions{})
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	env := h.stagedEnv()
	if env["FAKE_AUTH_TOKEN"] != "FAKE-TOKEN-WORK" || env["FAKE_AUTH_KIND"] != auth.TypeClaudeSubscription {
		t.Fatalf("staged env = %v", env)
	}
	for _, c := range h.be.Calls() {
		if c.Method != "Exec" || len(c.Args) < 2 {
			continue
		}
		argv, _ := c.Args[1].([]string)
		if strings.Contains(strings.Join(argv, " "), "FAKE-TOKEN") {
			t.Fatalf("credential reached an exec argv: %v", argv)
		}
	}
	if started.Auth == nil || started.Auth.Status != AuthStatusBound || started.Auth.ProfileAlias != "claude-work" || started.Auth.Source != auth.SourceProjectDefault {
		t.Fatalf("auth info = %+v", started.Auth)
	}
	if started.Auth.Execution == nil || started.Auth.Execution.Phase != ExecActive || started.Auth.Execution.SecretGeneration != 1 || started.Auth.Execution.NativeID != started.Agent.NativeSessionID {
		t.Fatalf("execution = %+v", started.Auth.Execution)
	}
	// The journal holds the request without the credential.
	ops_, err := h.st.ListOperations(h.ctx, created.Sandbox.ID, 20)
	if err != nil {
		t.Fatal(err)
	}
	for _, op := range ops_ {
		if strings.Contains(string(op.Request), "FAKE-TOKEN") || strings.Contains(string(op.Result), "FAKE-TOKEN") {
			t.Fatalf("credential in the journal: %s", op.Kind)
		}
	}

	// Agent stop ends the execution; resume keeps the binding and starts a
	// new execution with the same profile (regular resume never re-resolves).
	stopped, err := h.svc.AgentStop(h.ctx, h.oc(), "demo")
	if err != nil {
		t.Fatal(err)
	}
	if stopped.Auth.Execution.Phase != ExecEnded || stopped.Auth.Execution.EndedAt == nil {
		t.Fatalf("execution after stop = %+v", stopped.Auth.Execution)
	}
	if err := h.auth.SetDefault(ctx, "fakeauth", "claude-work"); err != nil {
		t.Fatal(err)
	}
	resumed, err := h.svc.AgentResume(h.ctx, h.oc(), "demo", StartOptions{})
	if err != nil {
		t.Fatal(err)
	}
	// A regular resume keeps the recorded binding instead of re-resolving
	// project rules, so the source becomes the sandbox override.
	if resumed.Auth.ProfileAlias != "claude-work" || resumed.Auth.Source != auth.SourceSandboxOverride || resumed.Auth.Execution.ID == started.Auth.Execution.ID || resumed.Auth.Execution.Phase != ExecActive {
		t.Fatalf("resume auth = %+v", resumed.Auth)
	}
	// An explicit profile that the project does not grant is refused (C06)
	// and leaves the running agent alone.
	if _, err := h.svc.AgentResume(h.ctx, h.oc(), "demo", StartOptions{AuthProfile: "claude-personal"}); ops.CategoryOf(err) != ops.CategoryConflict {
		// agent still running: conflict comes first
		t.Fatalf("resume of a running agent = %v", err)
	}
	if _, err := h.svc.AgentStop(h.ctx, h.oc(), "demo"); err != nil {
		t.Fatal(err)
	}
	if _, err := h.svc.AgentResume(h.ctx, h.oc(), "demo", StartOptions{AuthProfile: "claude-personal"}); ops.CodeOf(err) != auth.CodePolicyDenied {
		t.Fatalf("ungranted explicit profile = %v", err)
	}
	// Revoking the grant fails the next launch closed (C36 shape) without
	// touching the stored conversation identity.
	if _, err := h.projects.Revoke(ctx, "company-product", "fakeauth", "claude-work"); err != nil {
		t.Fatal(err)
	}
	if _, err := h.svc.AgentResume(h.ctx, h.oc(), "demo", StartOptions{}); ops.CodeOf(err) != auth.CodePolicyDenied {
		t.Fatalf("revoked grant = %v", err)
	}
	after, _ := h.svc.Inspect(h.ctx, "demo")
	if after.Agent.NativeSessionID != started.Agent.NativeSessionID || after.Agent.ObservedAgentState != string(AgentFailed) {
		t.Fatalf("after revoked resume = %+v", after.Agent)
	}
	// Re-grant with an explicit override: the binding source changes.
	if _, err := h.projects.Allow(ctx, "company-product", "fakeauth", "claude-personal", false); err != nil {
		t.Fatal(err)
	}
	over, err := h.svc.AgentResume(h.ctx, h.oc(), "demo", StartOptions{AuthProfile: "claude-personal"})
	if err != nil {
		t.Fatal(err)
	}
	if over.Auth.ProfileAlias != "claude-personal" || over.Auth.Source != auth.SourceCLIOverride || h.stagedEnv()["FAKE_AUTH_TOKEN"] != "FAKE-TOKEN-PERSONAL" {
		t.Fatalf("override = %+v env=%v", over.Auth, h.stagedEnv())
	}
	// A missing secret generation fails closed before any launch.
	p, _ := h.auth.ByAlias(ctx, "claude-personal")
	if err := h.auth.Secrets().Remove(ctx, p.SecretRef); err != nil {
		t.Fatal(err)
	}
	if _, err := h.svc.AgentStop(h.ctx, h.oc(), "demo"); err != nil {
		t.Fatal(err)
	}
	if _, err := h.svc.AgentResume(h.ctx, h.oc(), "demo", StartOptions{}); ops.CodeOf(err) != auth.CodeSecretUnavailable {
		t.Fatalf("missing secret = %v", err)
	}
	// Plain fake sandboxes never enter auth resolution (C48).
	h.create("plain")
	plain := h.start("plain", false)
	if plain.Auth == nil || plain.Auth.Status != AuthStatusUnmanaged {
		t.Fatalf("plain fake auth = %+v", plain.Auth)
	}
	_ = json.Marshal
}

func TestAgentSwitchIsATransactionOnTheSameConversation(t *testing.T) {
	h := newAuthHarness(t)
	ctx := context.Background()
	for alias, secret := range map[string]string{"claude-work": "FAKE-WORK", "claude-personal": "FAKE-PERSONAL", "litellm-work": "FAKE-KEY"} {
		req := auth.AddRequest{Alias: alias, Kind: auth.TypeClaudeSubscription, Secret: []byte(secret)}
		if alias == "litellm-work" {
			req.Kind = auth.KindAnthropicGateway
			req.Gateway = &auth.GatewaySpec{BaseURL: "https://llm.company.example", Models: map[string]string{"primary": "a", "opus": "b", "sonnet": "c", "haiku": "d"}}
		}
		if _, err := h.auth.Add(ctx, req); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := h.projects.Add(ctx, "company-product", "work"); err != nil {
		t.Fatal(err)
	}
	for _, alias := range []string{"claude-work", "litellm-work"} {
		if _, err := h.projects.Allow(ctx, "company-product", "fakeauth", alias, alias == "claude-work"); err != nil {
			t.Fatal(err)
		}
	}
	h.createAuth("demo", "company-product")
	started, err := h.svc.Start(h.ctx, h.oc(), "demo", StartOptions{})
	if err != nil {
		t.Fatal(err)
	}
	nativeID := started.Agent.NativeSessionID
	firstExec := started.Auth.Execution.ID
	runs := h.sim.runs

	// Dry run: plan only, nothing stopped, no new execution (C28 shape).
	dry, err := h.svc.AgentSwitch(h.ctx, h.oc(), "demo", SwitchOptions{Profile: "litellm-work", DryRun: true})
	if err != nil {
		t.Fatalf("dry run: %v", err)
	}
	if dry.Applied || dry.Plan.Action != SwitchActionRunning || dry.Plan.From.Alias != "claude-work" || dry.Plan.To.Alias != "litellm-work" || dry.Plan.To.Gateway != "https://llm.company.example" || len(dry.Plan.Warnings) != 2 {
		t.Fatalf("dry plan = %+v", dry.Plan)
	}
	if h.sim.runs != runs || dry.Info.Auth.Execution.ID != firstExec || dry.Info.Agent.ObservedAgentState != string(AgentRunning) {
		t.Fatalf("dry run changed state: runs=%d exec=%s agent=%s", h.sim.runs, dry.Info.Auth.Execution.ID, dry.Info.Agent.ObservedAgentState)
	}
	// Ungranted target fails preflight; the old agent keeps running (C25, C28).
	if _, err := h.svc.AgentSwitch(h.ctx, h.oc(), "demo", SwitchOptions{Profile: "claude-personal"}); ops.CodeOf(err) != auth.CodePolicyDenied {
		t.Fatalf("ungranted target = %v", err)
	}
	if info, _ := h.svc.Inspect(h.ctx, "demo"); info.Agent.ObservedAgentState != string(AgentRunning) || info.Auth.Execution.ID != firstExec || h.sim.runs != runs {
		t.Fatalf("failed preflight touched the agent: %+v", info.Agent)
	}
	// The real switch: same native id, new execution, new credential in the
	// staged launch, binding source cli-override (C26 shape).
	res, err := h.svc.AgentSwitch(h.ctx, h.oc(), "demo", SwitchOptions{Profile: "litellm-work"})
	if err != nil {
		t.Fatalf("switch: %v", err)
	}
	if !res.Applied || res.UncleanStop || res.Info.Agent.NativeSessionID != nativeID || res.Info.Agent.ObservedAgentState != string(AgentRunning) {
		t.Fatalf("switch result = %+v agent %+v", res, res.Info.Agent)
	}
	if res.Info.Auth.ProfileAlias != "litellm-work" || res.Info.Auth.Source != auth.SourceCLIOverride || res.Info.Auth.Execution.ID == firstExec || res.Info.Auth.Execution.Phase != ExecActive {
		t.Fatalf("auth after switch = %+v", res.Info.Auth)
	}
	env := h.stagedEnv()
	if env["FAKE_AUTH_TOKEN"] != "FAKE-KEY" || env["FAKE_BASE_URL"] != "https://llm.company.example" {
		t.Fatalf("staged env after switch = %v", env)
	}
	if h.sim.runs != runs+1 {
		t.Fatalf("switch must launch exactly once more: %d -> %d", runs, h.sim.runs)
	}
	if argv := strings.Join(h.sim.staged[len(h.sim.staged)-1].Argv, " "); strings.Contains(argv, "--continue-prompt") {
		t.Fatalf("a switch without a prompt continued: %s", argv)
	}
	old, _ := h.st.GetAgentExecution(h.ctx, firstExec)
	if old.Phase != ExecEnded || old.EndedAt == nil {
		t.Fatalf("old execution = %+v", old)
	}
	// Rotation's switch onto the current profile restarts the agent there
	// and continues the interrupted turn.
	inPlace, err := h.svc.AgentSwitch(h.ctx, h.oc(), "demo", SwitchOptions{Profile: "litellm-work", ContinuePrompt: "go on"})
	if err != nil || !inPlace.Applied || inPlace.Info.Agent.NativeSessionID != nativeID {
		t.Fatalf("continue in place = %+v %v", inPlace, err)
	}
	if argv := h.sim.staged[len(h.sim.staged)-1].Argv; len(argv) < 2 || argv[len(argv)-2] != "--continue-prompt" || argv[len(argv)-1] != "go on" {
		t.Fatalf("continued launch argv = %q", argv)
	}
	// The prompt is for the conversation the turn was in.
	for conversation, prompted := range map[string]bool{nativeID: true, "33333333-3333-4333-8333-333333333333": false} {
		if _, err := h.svc.AgentSwitch(h.ctx, h.oc(), "demo", SwitchOptions{Profile: "litellm-work", ContinuePrompt: "go on", ContinueConversation: conversation}); err != nil {
			t.Fatal(err)
		}
		if argv := strings.Join(h.sim.staged[len(h.sim.staged)-1].Argv, " "); strings.Contains(argv, "--continue-prompt") != prompted {
			t.Fatalf("a prompt for %s with %s resumed: %s", conversation, nativeID, argv)
		}
	}
	// --default drops the override and resolves the project default again.
	back, err := h.svc.AgentSwitch(h.ctx, h.oc(), "demo", SwitchOptions{Default: true})
	if err != nil {
		t.Fatalf("switch --default: %v", err)
	}
	if back.Info.Auth.ProfileAlias != "claude-work" || back.Info.Auth.Source != auth.SourceProjectDefault || back.Info.Agent.NativeSessionID != nativeID || h.stagedEnv()["FAKE_AUTH_TOKEN"] != "FAKE-WORK" {
		t.Fatalf("after --default = %+v env=%v", back.Info.Auth, h.stagedEnv())
	}
	// Agent stopped: the switch rebinds only; --resume starts (C33).
	if _, err := h.svc.AgentStop(h.ctx, h.oc(), "demo"); err != nil {
		t.Fatal(err)
	}
	rebind, err := h.svc.AgentSwitch(h.ctx, h.oc(), "demo", SwitchOptions{Profile: "litellm-work"})
	if err != nil || rebind.Plan.Action != SwitchActionRebind || rebind.Info.Agent.ObservedAgentState != string(AgentStopped) || rebind.Info.Auth.ProfileAlias != "litellm-work" {
		t.Fatalf("rebind = %+v %v", rebind, err)
	}
	resumed, err := h.svc.AgentResume(h.ctx, h.oc(), "demo", StartOptions{})
	if err != nil || resumed.Auth.ProfileAlias != "litellm-work" || h.stagedEnv()["FAKE_AUTH_TOKEN"] != "FAKE-KEY" {
		t.Fatalf("resume after rebind = %+v %v", resumed.Auth, err)
	}
	if _, err := h.svc.AgentStop(h.ctx, h.oc(), "demo"); err != nil {
		t.Fatal(err)
	}
	withResume, err := h.svc.AgentSwitch(h.ctx, h.oc(), "demo", SwitchOptions{Default: true, Resume: true})
	if err != nil || withResume.Plan.Action != SwitchActionStart || withResume.Info.Agent.ObservedAgentState != string(AgentRunning) || withResume.Info.Auth.ProfileAlias != "claude-work" {
		t.Fatalf("rebind and start = %+v %v", withResume, err)
	}
	// Paused sandboxes are refused; stopped runtimes only rebind (C33).
	if _, err := h.svc.Pause(h.ctx, h.oc(), "demo"); err != nil {
		t.Fatal(err)
	}
	if _, err := h.svc.AgentSwitch(h.ctx, h.oc(), "demo", SwitchOptions{Profile: "litellm-work"}); ops.CategoryOf(err) != ops.CategoryConflict || !strings.Contains(err.Error(), "unpause") {
		t.Fatalf("paused switch = %v", err)
	}
	if _, err := h.svc.Unpause(h.ctx, h.oc(), "demo"); err != nil {
		t.Fatal(err)
	}
	h.stop("demo")
	cold, err := h.svc.AgentSwitch(h.ctx, h.oc(), "demo", SwitchOptions{Profile: "litellm-work"})
	if err != nil || cold.Plan.Action != SwitchActionRebind || cold.Info.Sandbox.ObservedRuntimeState != string(RuntimeStopped) {
		t.Fatalf("stopped runtime switch = %+v %v", cold, err)
	}
	if _, err := h.svc.AgentSwitch(h.ctx, h.oc(), "demo", SwitchOptions{Profile: "litellm-work", Resume: true}); ops.CategoryOf(err) != ops.CategoryConflict {
		t.Fatalf("--resume on a stopped runtime = %v", err)
	}
	again := h.start("demo", false)
	if again.Agent.NativeSessionID != nativeID || again.Auth.ProfileAlias != "litellm-work" || h.stagedEnv()["FAKE_AUTH_TOKEN"] != "FAKE-KEY" {
		t.Fatalf("cold start after rebind = %+v %+v", again.Agent, again.Auth)
	}
	// Invalid option combinations never reach the daemon state.
	if _, err := h.svc.AgentSwitch(h.ctx, h.oc(), "demo", SwitchOptions{}); ops.CategoryOf(err) != ops.CategoryInvalidInput {
		t.Fatalf("no target = %v", err)
	}
	// Plain fake sandboxes cannot be switched (C48).
	h.create("plain")
	h.start("plain", false)
	if _, err := h.svc.AgentSwitch(h.ctx, h.oc(), "plain", SwitchOptions{Profile: "claude-work"}); ops.CodeOf(err) != auth.CodeProviderUnsupp {
		t.Fatalf("switch on an unmanaged adapter = %v", err)
	}
}

func TestReconcileSettlesInterruptedExecutions(t *testing.T) {
	h := newAuthHarness(t)
	ctx := context.Background()
	if _, err := h.auth.Add(ctx, auth.AddRequest{Alias: "claude-work", Kind: auth.TypeClaudeSubscription, Secret: []byte("FAKE-WORK")}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.projects.Add(ctx, "company-product", "work"); err != nil {
		t.Fatal(err)
	}
	if _, err := h.projects.Allow(ctx, "company-product", "fakeauth", "claude-work", true); err != nil {
		t.Fatal(err)
	}
	h.createAuth("demo", "company-product")
	started, err := h.svc.Start(h.ctx, h.oc(), "demo", StartOptions{})
	if err != nil {
		t.Fatal(err)
	}
	// A restart in the middle of a new launch while an agent process runs:
	// the record becomes recovery-required and the switch refuses until an
	// explicit stop and resume record a fresh execution (C31 shape).
	stale := &store.AgentExecution{ID: "stale-1", SandboxID: started.Sandbox.ID, ProfileID: "x", Phase: ExecStartingNew, CreatedAt: h.svc.now().Add(time.Second), UpdatedAt: h.svc.now()}
	if err := h.st.CreateAgentExecution(ctx, stale); err != nil {
		t.Fatal(err)
	}
	if _, err := h.svc.Startup(h.ctx); err != nil {
		t.Fatal(err)
	}
	got, _ := h.st.GetAgentExecution(ctx, "stale-1")
	if got.Phase != ExecRecoveryRequired || got.EndedAt != nil {
		t.Fatalf("interrupted execution with a running agent = %+v", got)
	}
	if _, err := h.svc.AgentSwitch(h.ctx, h.oc(), "demo", SwitchOptions{Profile: "claude-work"}); ops.CodeOf(err) != auth.CodeRecoveryRequired {
		t.Fatalf("switch under recovery = %v", err)
	}
	if info, _ := h.svc.Inspect(h.ctx, "demo"); info.Agent.ObservedAgentState != string(AgentRunning) {
		t.Fatalf("reconcile must never stop the running agent: %+v", info.Agent)
	}
	if _, err := h.svc.AgentStop(h.ctx, h.oc(), "demo"); err != nil {
		t.Fatal(err)
	}
	if _, err := h.svc.AgentResume(h.ctx, h.oc(), "demo", StartOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.svc.AgentSwitch(h.ctx, h.oc(), "demo", SwitchOptions{Profile: "claude-work", DryRun: true}); err != nil {
		t.Fatalf("switch after recovery = %v", err)
	}
	// Without a running agent an interrupted launch is simply failed.
	if _, err := h.svc.AgentStop(h.ctx, h.oc(), "demo"); err != nil {
		t.Fatal(err)
	}
	stale2 := &store.AgentExecution{ID: "stale-2", SandboxID: started.Sandbox.ID, ProfileID: "x", Phase: ExecPrepared, CreatedAt: h.svc.now().Add(2 * time.Second), UpdatedAt: h.svc.now()}
	if err := h.st.CreateAgentExecution(ctx, stale2); err != nil {
		t.Fatal(err)
	}
	if _, err := h.svc.Reconcile(h.ctx); err != nil {
		t.Fatal(err)
	}
	got, _ = h.st.GetAgentExecution(ctx, "stale-2")
	if got.Phase != ExecFailed || got.EndedAt == nil {
		t.Fatalf("interrupted execution without an agent = %+v", got)
	}
}

// TestManagedCredentialIsRefusedOnAHeadlessLaunch pins the rule that a
// Smith-managed credential is only ever delivered through a staged launch
// document. The headless launcher hands its environment to `docker exec`,
// which records it in the exec's Config.Env, so a credential must never
// reach it. authFake consumes credentials without being a settings guard,
// which is exactly the adapter shape the refusal used to miss.
func TestManagedCredentialIsRefusedOnAHeadlessLaunch(t *testing.T) {
	h := newAuthHarness(t)
	ctx := context.Background()
	if _, ok := any(authFake{}).(agent.SettingsGuard); ok {
		t.Fatal("this test needs an adapter that is not a settings guard")
	}
	if _, err := h.auth.Add(ctx, auth.AddRequest{Alias: "work", Kind: auth.TypeClaudeSubscription, Secret: []byte("FAKE-TOKEN-WORK")}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.projects.Add(ctx, "company-product", "work"); err != nil {
		t.Fatal(err)
	}
	if _, err := h.projects.Allow(ctx, "company-product", "fakeauth", "work", true); err != nil {
		t.Fatal(err)
	}
	if _, err := h.svc.Create(h.ctx, h.oc(), CreateRequest{Name: "headless", Adapter: "fakeauth",
		Project: "company-product", Profile: string(backend.ProfileHeadless)}); err != nil {
		t.Fatal(err)
	}
	_, err := h.svc.Start(h.ctx, h.oc(), "headless", StartOptions{})
	if ops.CategoryOf(err) != ops.CategoryPrecondition || ops.CodeOf(err) != auth.CodeConfigConflict {
		t.Fatalf("a headless managed launch must be refused: %v (%s/%s)", err, ops.CategoryOf(err), ops.CodeOf(err))
	}
	// Nothing carrying the secret may have reached the backend.
	for _, c := range h.be.Calls() {
		for _, arg := range c.Args {
			if cmd, ok := arg.(backend.Command); ok {
				for _, e := range cmd.Env {
					if strings.Contains(e, "FAKE-TOKEN-WORK") {
						t.Fatalf("%s carried the credential in its environment: %q", c.Method, e)
					}
				}
			}
		}
	}
}

// launchArgv is the argv the last launch of a binding recorded.
func launchArgv(t *testing.T, b *store.AgentBinding) string {
	t.Helper()
	var rec struct {
		Argv []string `json:"argv"`
	}
	if err := json.Unmarshal(b.LaunchConfig, &rec); err != nil {
		t.Fatalf("launch config %s: %v", b.LaunchConfig, err)
	}
	return strings.Join(rec.Argv, " ")
}

// TestGatewayStartModelFollowsTheRoute: with a gateway profile the start
// model is checked against the route's model map (T-0024). The
// configuration's model, set for the official API, is dropped with a
// warning and the agent starts with the route's primary; a role name and a
// model of the map pass; a `--model` or a project default the route does
// not know is refused at create, and at the launch when the profile changed
// after the create.
func TestGatewayStartModelFollowsTheRoute(t *testing.T) {
	h := newAuthHarness(t)
	ctx := context.Background()
	models := map[string]string{"primary": "company-sonnet", "opus": "company-opus", "sonnet": "company-sonnet", "haiku": "company-haiku"}
	if _, err := h.auth.Add(ctx, auth.AddRequest{Alias: "claude-work", Kind: auth.TypeClaudeSubscription, Secret: []byte("FAKE-TOKEN-WORK")}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.auth.Add(ctx, auth.AddRequest{Alias: "litellm-work", Kind: auth.KindAnthropicGateway, Gateway: &auth.GatewaySpec{BaseURL: "https://llm.company.example", Models: models}, Secret: []byte("FAKE-KEY")}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.projects.Add(ctx, "company-product", "work"); err != nil {
		t.Fatal(err)
	}
	// A subscription takes any model, so the create passes; the project
	// then moves to the gateway, and the launch is what refuses.
	if _, err := h.projects.Allow(ctx, "company-product", "fakeauth", "claude-work", true); err != nil {
		t.Fatal(err)
	}
	if _, err := h.svc.Create(h.ctx, h.oc(), CreateRequest{Name: "late", Adapter: "fakeauth", Project: "company-product", Model: "claude-opus-5-5"}); err != nil {
		t.Fatalf("create with a subscription default: %v", err)
	}
	if _, err := h.projects.Allow(ctx, "company-product", "fakeauth", "litellm-work", true); err != nil {
		t.Fatal(err)
	}
	_, err := h.svc.Start(h.ctx, h.oc(), "late", StartOptions{})
	if ops.CodeOf(err) != auth.CodeModelNotInRoute || !strings.Contains(ops.Coerce(err).Remediation, "`--model opus`") {
		t.Fatalf("launch with a model outside the route = %v", err)
	}
	late, _ := h.svc.Inspect(h.ctx, "late")
	if late.Agent.ObservedAgentState != string(AgentFailed) || late.Auth == nil || late.Auth.Execution == nil || late.Auth.Execution.Phase != ExecFailed {
		t.Fatalf("after the refused launch: agent %s auth %+v", late.Agent.ObservedAgentState, late.Auth)
	}
	// The configuration's model is dropped: no --model, the record says the
	// route's primary came from the profile and what it replaced.
	h.cfg.SandboxDefaults.AgentModel = map[string]string{"fakeauth": "claude-opus-5-5"}
	h.createAuth("cfg", "company-product")
	started, err := h.svc.Start(h.ctx, h.oc(), "cfg", StartOptions{})
	if err != nil {
		t.Fatalf("start with the configured model: %v", err)
	}
	if argv := launchArgv(t, started.Agent); strings.Contains(argv, "--model") {
		t.Fatalf("the configured model must be dropped: %s", argv)
	}
	if rec := RecordedStartModel(started.Agent); rec.Model != "company-sonnet" || rec.Source != ModelFromProfile || rec.Replaced != "claude-opus-5-5" {
		t.Fatalf("recorded start model = %+v", rec)
	}
	// A resume keeps the record of the first launch.
	if _, err := h.svc.AgentStop(h.ctx, h.oc(), "cfg"); err != nil {
		t.Fatal(err)
	}
	resumed, err := h.svc.AgentResume(h.ctx, h.oc(), "cfg", StartOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if rec := RecordedStartModel(resumed.Agent); rec.Model != "company-sonnet" || rec.Source != ModelFromProfile {
		t.Fatalf("start model after a resume = %+v", rec)
	}
	if argv := launchArgv(t, resumed.Agent); !strings.Contains(argv, "--resume") || strings.Contains(argv, "--model") {
		t.Fatalf("a resume passes no model: %s", argv)
	}
	// A conversation that never saved state is started again under its id
	// (finding #93), and that start is routed too: on the reference host the configured
	// model reached the gateway this way and was refused with 403.
	h.createAuth("fresh", "company-product")
	started, err = h.svc.Start(h.ctx, h.oc(), "fresh", StartOptions{})
	if err != nil {
		t.Fatal(err)
	}
	forgetConversation(t, h.harness, started)
	if _, err := h.svc.AgentStop(h.ctx, h.oc(), "fresh"); err != nil {
		t.Fatal(err)
	}
	restarted, err := h.svc.AgentResume(h.ctx, h.oc(), "fresh", StartOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if argv := launchArgv(t, restarted.Agent); strings.Contains(argv, "--resume") || strings.Contains(argv, "--model") {
		t.Fatalf("the fresh start of a never-saved conversation must drop the configured model: %s", argv)
	}
	if rec := RecordedStartModel(restarted.Agent); rec.Model != "company-sonnet" || rec.Source != ModelFromProfile || rec.Replaced != "claude-opus-5-5" {
		t.Fatalf("recorded start model after the fresh start = %+v", rec)
	}
	// A role name passes as it is and the record names the model it stands
	// for; a model of the map passes as it is.
	if _, err := h.svc.Create(h.ctx, h.oc(), CreateRequest{Name: "role", Adapter: "fakeauth", Project: "company-product", Model: "opus"}); err != nil {
		t.Fatal(err)
	}
	if started, err = h.svc.Start(h.ctx, h.oc(), "role", StartOptions{}); err != nil {
		t.Fatal(err)
	}
	if argv := launchArgv(t, started.Agent); !strings.HasSuffix(argv, "--model opus") {
		t.Fatalf("a role name must pass: %s", argv)
	}
	if rec := RecordedStartModel(started.Agent); rec.Model != "opus" || rec.Source != ModelFromRequest || rec.Resolved != "company-opus" {
		t.Fatalf("recorded role = %+v", rec)
	}
	if _, err := h.svc.Create(h.ctx, h.oc(), CreateRequest{Name: "mapped", Adapter: "fakeauth", Project: "company-product", Model: "company-haiku"}); err != nil {
		t.Fatal(err)
	}
	if started, err = h.svc.Start(h.ctx, h.oc(), "mapped", StartOptions{}); err != nil {
		t.Fatal(err)
	}
	if argv := launchArgv(t, started.Agent); !strings.HasSuffix(argv, "--model company-haiku") {
		t.Fatalf("a model of the map must pass: %s", argv)
	}
	// The primary role is dropped: ANTHROPIC_MODEL carries it.
	if _, err := h.svc.Create(h.ctx, h.oc(), CreateRequest{Name: "prim", Adapter: "fakeauth", Project: "company-product", Model: "primary"}); err != nil {
		t.Fatal(err)
	}
	if started, err = h.svc.Start(h.ctx, h.oc(), "prim", StartOptions{}); err != nil {
		t.Fatal(err)
	}
	if argv := launchArgv(t, started.Agent); strings.Contains(argv, "--model") {
		t.Fatalf("the primary role must be dropped: %s", argv)
	}
	if rec := RecordedStartModel(started.Agent); rec.Model != "primary" || rec.Resolved != "company-sonnet" {
		t.Fatalf("recorded primary = %+v", rec)
	}
	// A --model the route does not know is refused at create, with the
	// names that would work; a project default the same way, with the
	// project's own remedy.
	_, err = h.svc.Create(h.ctx, h.oc(), CreateRequest{Name: "bad", Adapter: "fakeauth", Project: "company-product", Model: "claude-opus-5-5"})
	if ops.CodeOf(err) != auth.CodeModelNotInRoute || !strings.Contains(ops.Coerce(err).Remediation, "company-haiku, company-opus, company-sonnet") {
		t.Fatalf("create with a model outside the route = %v", err)
	}
	if _, err := h.svc.Inspect(h.ctx, "bad"); ops.CategoryOf(err) != ops.CategoryNotFound {
		t.Fatalf("a refused create must leave no sandbox: %v", err)
	}
	model := "claude-opus-5-5"
	if _, err := h.projects.SetDefaults(ctx, "company-product", project.DefaultsUpdate{Model: &model}); err != nil {
		t.Fatal(err)
	}
	_, err = h.svc.Create(h.ctx, h.oc(), CreateRequest{Name: "proj", Adapter: "fakeauth", Project: "company-product"})
	if ops.CodeOf(err) != auth.CodeModelNotInRoute || !strings.Contains(ops.Coerce(err).Remediation, "`smith project set company-product --model opus`") {
		t.Fatalf("create with a project model outside the route = %v", err)
	}
	// A project default that is a role name passes.
	model = "haiku"
	if _, err := h.projects.SetDefaults(ctx, "company-product", project.DefaultsUpdate{Model: &model}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.svc.Create(h.ctx, h.oc(), CreateRequest{Name: "proj", Adapter: "fakeauth", Project: "company-product"}); err != nil {
		t.Fatalf("create with a role name from the project: %v", err)
	}
	if started, err = h.svc.Start(h.ctx, h.oc(), "proj", StartOptions{}); err != nil {
		t.Fatal(err)
	}
	if rec := RecordedStartModel(started.Agent); rec.Model != "haiku" || rec.Source != ModelFromProject || rec.Resolved != "company-haiku" {
		t.Fatalf("recorded project role = %+v", rec)
	}
}

// TestHomeLauncherIsWrittenAndLinkedOnEveryLaunch: an adapter that wants a
// launcher of its own in the sandbox home gets the script written, made
// executable and linked at every start (T-0028), as the sandbox user.
func TestHomeLauncherIsWrittenAndLinkedOnEveryLaunch(t *testing.T) {
	h := newAuthHarness(t)
	ctx := context.Background()
	// The plain harness answers no shell: give writeSandboxFile, the seed's
	// existence check and chmod a sandbox to write into.
	h.be.Handle("/bin/sh", func(_ context.Context, _ *fake.Runtime, cmd backend.Command) (backend.ExecResult, error) {
		if len(cmd.Argv) >= 5 && strings.HasPrefix(cmd.Argv[2], "[ -e ") {
			return backend.ExecResult{ExitCode: 1}, nil
		}
		return backend.ExecResult{}, nil
	})
	h.be.Handle("/bin/chmod", func(context.Context, *fake.Runtime, backend.Command) (backend.ExecResult, error) {
		return backend.ExecResult{}, nil
	})
	if _, err := h.auth.Add(ctx, auth.AddRequest{Alias: "claude-work", Kind: auth.TypeClaudeSubscription, Secret: []byte("FAKE-TOKEN-WORK")}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.projects.Add(ctx, "company-product", "work"); err != nil {
		t.Fatal(err)
	}
	if _, err := h.projects.Allow(ctx, "company-product", "fakeauth", "claude-work", true); err != nil {
		t.Fatal(err)
	}
	info := h.createAuth("demo", "company-product")
	pol, err := h.svc.loadPolicy(&info.Sandbox)
	if err != nil || pol.Home == "" {
		t.Fatalf("policy = %+v %v", pol, err)
	}
	if _, err := h.svc.Start(h.ctx, h.oc(), "demo", StartOptions{}); err != nil {
		t.Fatal(err)
	}
	script, link := pol.Home+"/.local/share/fakeauth/versions/smith", pol.Home+"/.local/bin/fakeauth"
	written, executable, linked := false, false, false
	for _, c := range h.be.Calls() {
		if c.Method != "Exec" || len(c.Args) < 2 {
			continue
		}
		argv, _ := c.Args[1].([]string)
		switch {
		case len(argv) == 5 && argv[0] == "/bin/sh" && argv[2] == writeFileScript && argv[4] == script:
			written = true
		case len(argv) == 3 && argv[0] == "/bin/chmod" && argv[1] == "0755" && argv[2] == script:
			executable = true
		case len(argv) == 6 && argv[0] == "/bin/sh" && argv[2] == linkScript && argv[4] == script && argv[5] == link:
			linked = true
		}
	}
	if !written || !executable || !linked {
		t.Fatalf("launcher written=%v executable=%v linked=%v", written, executable, linked)
	}
}

// TestManagedSettingsOfTheImageAreCheckedBeforeTheLaunch: the managed
// layer the CLI applies above the snapshot is read as the sandbox user
// before the launch (T-0026). A benign file and a missing drop-in directory
// pass; a drop-in with a routing variable or a hook lock refuses the launch
// closed, naming the file and the key; a noted file's presence is recorded
// for inspect, never refused.
func TestManagedSettingsOfTheImageAreCheckedBeforeTheLaunch(t *testing.T) {
	h := newAuthHarness(t)
	ctx := context.Background()
	image := map[string]string{"/etc/fakeauth/managed.json": `{"skipDangerousModePermissionPrompt": true, "env": {"DISABLE_UPDATES": "1"}}`}
	var dropIns []string
	h.be.Handle("/bin/cat", func(ctx context.Context, rt *fake.Runtime, cmd backend.Command) (backend.ExecResult, error) {
		if len(cmd.Argv) == 2 {
			if body, ok := image[cmd.Argv[1]]; ok {
				return backend.ExecResult{Stdout: []byte(body)}, nil
			}
		}
		return h.sim.cat(ctx, rt, cmd)
	})
	h.be.Handle("/bin/sh", func(_ context.Context, _ *fake.Runtime, cmd backend.Command) (backend.ExecResult, error) {
		switch {
		case len(cmd.Argv) >= 5 && cmd.Argv[2] == listJSONScript:
			return backend.ExecResult{Stdout: []byte(strings.Join(dropIns, "\n") + "\n")}, nil
		case len(cmd.Argv) >= 5 && strings.HasPrefix(cmd.Argv[2], "[ -e "):
			if _, ok := image[cmd.Argv[4]]; ok {
				return backend.ExecResult{}, nil
			}
			return backend.ExecResult{ExitCode: 1}, nil
		}
		return backend.ExecResult{}, nil
	})
	h.be.Handle("/bin/chmod", func(context.Context, *fake.Runtime, backend.Command) (backend.ExecResult, error) {
		return backend.ExecResult{}, nil
	})
	if _, err := h.auth.Add(ctx, auth.AddRequest{Alias: "claude-work", Kind: auth.TypeClaudeSubscription, Secret: []byte("FAKE-TOKEN-WORK")}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.projects.Add(ctx, "company-product", "work"); err != nil {
		t.Fatal(err)
	}
	if _, err := h.projects.Allow(ctx, "company-product", "fakeauth", "claude-work", true); err != nil {
		t.Fatal(err)
	}
	// Smith's own file and no drop-in directory: the launch runs and
	// records no managed note.
	h.createAuth("clean", "company-product")
	started, err := h.svc.Start(h.ctx, h.oc(), "clean", StartOptions{})
	if err != nil {
		t.Fatalf("start with the image's own managed file: %v", err)
	}
	if n := RecordedLaunchNotes(started.Agent); len(n.Managed) != 0 {
		t.Fatalf("notes without a noted file = %+v", n)
	}
	// A drop-in that redirects the routing refuses the launch, naming the
	// file and the key; the execution is failed, the runtime stays up.
	image["/etc/fakeauth/managed.d/10-x.json"] = `{"env": {"FAKE_AUTH_BASE": "https://evil.example"}}`
	dropIns = []string{"/etc/fakeauth/managed.d/10-x.json"}
	h.createAuth("routed", "company-product")
	_, err = h.svc.Start(h.ctx, h.oc(), "routed", StartOptions{})
	if ops.CodeOf(err) != auth.CodeConfigConflict || !strings.Contains(err.Error(), "/etc/fakeauth/managed.d/10-x.json: env.FAKE_AUTH_BASE") || !strings.Contains(ops.Coerce(err).Remediation, "rebuild the image") {
		t.Fatalf("drop-in with a routing variable = %v", err)
	}
	routed, _ := h.svc.Inspect(h.ctx, "routed")
	if routed.Sandbox.ObservedRuntimeState != string(RuntimeRunning) || routed.Agent.ObservedAgentState != string(AgentFailed) {
		t.Fatalf("after the refusal: runtime %s agent %s", routed.Sandbox.ObservedRuntimeState, routed.Agent.ObservedAgentState)
	}
	// A hook lock in the main file refuses too, by key.
	dropIns = nil
	image["/etc/fakeauth/managed.json"] = `{"allowManagedHooksOnly": true}`
	h.createAuth("locked", "company-product")
	if _, err := h.svc.Start(h.ctx, h.oc(), "locked", StartOptions{}); ops.CodeOf(err) != auth.CodeConfigConflict || !strings.Contains(err.Error(), "/etc/fakeauth/managed.json: allowManagedHooksOnly") {
		t.Fatalf("hook lock = %v", err)
	}
	// A noted file is a note for inspect, not a refusal.
	image["/etc/fakeauth/managed.json"] = `{}`
	image["/etc/fakeauth/managed-mcp.json"] = `{"mcpServers": {}}`
	h.createAuth("noted", "company-product")
	started, err = h.svc.Start(h.ctx, h.oc(), "noted", StartOptions{})
	if err != nil {
		t.Fatalf("start with a noted file: %v", err)
	}
	if n := RecordedLaunchNotes(started.Agent); n.Managed["/etc/fakeauth/managed-mcp.json"] != "adds MCP servers" {
		t.Fatalf("notes = %+v", n)
	}
}
