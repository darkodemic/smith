//go:build integration

package integration

import (
	"encoding/json"
	"os/exec"
	"strconv"
	"strings"
	"testing"

	"github.com/darkodemic/smith/internal/auth"
	"github.com/darkodemic/smith/internal/controlapi"
	"github.com/darkodemic/smith/internal/project"
	"github.com/darkodemic/smith/internal/sandbox"
	"github.com/darkodemic/smith/internal/sessioninit"
)

// TestIntegrationM8aManagedClaudeLaunch starts the real Claude Code binary of
// the interactive image with a Smith-managed subscription profile whose
// credential is fake. The provider is never reached (no egress); what is
// proven is the delivery path: the token exists only in the agent process
// environment, the pane and the container configuration never see it, the
// settings snapshot is root-owned and the launch document is gone (C14,
// C19, C20, C22, C23 shapes), and a repo settings file that tries to
// redirect auth blocks the next launch (C15).
func TestIntegrationM8aManagedClaudeLaunch(t *testing.T) {
	h := newHarnessWith(t, harnessOptions{interactive: true})
	const token = "FAKE-OAUTH-TOKEN-integration-only"
	var view auth.View
	h.mustCall(controlapi.MethodAuthAdd, controlapi.AuthAddParams{Alias: "claude-work", Kind: auth.TypeClaudeSubscription, AccountLabel: "work", Secret: token}, &view)
	var pv map[string]any
	h.mustCall(controlapi.MethodProjectAdd, controlapi.ProjectAddParams{Name: "auth-demo"}, &pv)
	// The grant names no agent and asks for no default: the agent is inferred
	// from the profile type and the first claude grant is the default.
	var granted project.GrantResult
	h.mustCall(controlapi.MethodProjectAuthAllow, controlapi.ProjectGrantParams{Name: "auth-demo", Alias: "claude-work"}, &granted)
	if len(granted.Grants) != 1 || granted.Grants[0].Agent != "claude" || !granted.Grants[0].Default || len(granted.Notes) != 1 {
		t.Fatalf("grant = %+v notes %v", granted.Grants, granted.Notes)
	}

	var created, started sandbox.SandboxInfo
	h.mustCall(controlapi.MethodSandboxCreate, sandbox.CreateRequest{Name: "m8a-demo", Adapter: "claude", Project: "auth-demo"}, &created)
	if created.Sandbox.ProjectID == "" {
		t.Fatalf("sandbox not bound to the trusted project: %+v", created.Sandbox)
	}
	h.mustCall(controlapi.MethodSandboxStart, controlapi.StartParams{Name: "m8a-demo"}, &started)
	if started.Agent == nil || started.Agent.ObservedAgentState != "RUNNING" || started.Auth == nil || started.Auth.Status != sandbox.AuthStatusBound || started.Auth.ProfileAlias != "claude-work" {
		t.Fatalf("start = agent %+v auth %+v", started.Agent, started.Auth)
	}
	if started.Auth.Execution == nil || started.Auth.Execution.Phase != sandbox.ExecActive || started.Auth.Execution.NativeID != started.Agent.NativeSessionID {
		t.Fatalf("execution = %+v", started.Auth.Execution)
	}
	handle := agentHandle(t, started)
	pid := strconv.Itoa(handle.PID)

	// The credential lives in the agent process environment only.
	environ, code := h.exec(started, "/bin/sh", "-c", "tr '\\0' '\\n' < /proc/"+pid+"/environ")
	if code != 0 || !strings.Contains(environ, "CLAUDE_CODE_OAUTH_TOKEN="+token) || !strings.Contains(environ, "CLAUDE_CONFIG_DIR=/home/dev/.smith/claude") || strings.Contains(environ, "ANTHROPIC_BASE_URL") {
		t.Fatalf("agent environ (exit %d) = %s", code, environ)
	}
	cmdline, _ := h.exec(started, "/bin/sh", "-c", "tr '\\0' ' ' < /proc/"+pid+"/cmdline")
	if !strings.Contains(cmdline, "/usr/local/bin/claude") || !strings.Contains(cmdline, "--session-id "+started.Agent.NativeSessionID) ||
		!strings.Contains(cmdline, "--setting-sources") || !strings.Contains(cmdline, "--settings "+sessioninit.StagedFilePath("primary", "settings.json")) || strings.Contains(cmdline, token) {
		t.Fatalf("agent cmdline = %s", cmdline)
	}
	// The pane shell that typed the wrapper line did not see the token.
	shellEnv, _ := h.exec(started, "/bin/sh", "-c", "for p in /proc/[0-9]*; do c=$(tr '\\0' ' ' < $p/cmdline 2>/dev/null); case \"$c\" in *herdr*|*zsh*|*bash*) tr '\\0' '\\n' < $p/environ 2>/dev/null;; esac; done | grep -c CLAUDE_CODE_OAUTH_TOKEN || true")
	if strings.TrimSpace(shellEnv) != "0" {
		t.Fatalf("shell or terminal processes carry the token: %s", shellEnv)
	}
	// Staging: snapshot present and root-owned, launch document removed.
	if out, code := h.exec(started, "/usr/bin/stat", "-c", "%U:%G %a", sessioninit.StagedFilePath("primary", "settings.json")); code != 0 || strings.TrimSpace(out) != "root:dev 640" {
		t.Fatalf("settings snapshot = %q (%d)", out, code)
	}
	// The snapshot pins the helper commands off and the official base URL for
	// a subscription profile, and carries no credential (spike 10, S9/S10).
	snapshot, _ := h.exec(started, "/bin/cat", sessioninit.StagedFilePath("primary", "settings.json"))
	var snap map[string]any
	if err := json.Unmarshal([]byte(snapshot), &snap); err != nil {
		t.Fatalf("snapshot is not JSON: %q (%v)", snapshot, err)
	}
	if snap["apiKeyHelper"] != "" || snap["awsCredentialExport"] != "" {
		t.Fatalf("snapshot must disable helper commands: %s", snapshot)
	}
	if env, _ := snap["env"].(map[string]any); env["ANTHROPIC_BASE_URL"] != "https://api.anthropic.com" {
		t.Fatalf("snapshot must pin the official base URL: %s", snapshot)
	}
	if strings.Contains(snapshot, token) {
		t.Fatalf("snapshot carries the credential: %s", snapshot)
	}
	// The launch document holds the credential and now outlives the exec, so
	// that the operator can bring the agent back from any shell (#82). What
	// must hold is its reach and its lifetime: root-owned, group-readable
	// only, on a tmpfs, and gone the moment the agent is stopped.
	stagedDoc := sessioninit.StagedFilePath("primary", sessioninit.LaunchFile)
	if out, code := h.exec(started, "/usr/bin/stat", "-c", "%U:%G %a", stagedDoc); code != 0 || strings.TrimSpace(out) != "root:dev 640" {
		t.Fatalf("launch document ownership = %q (%d)", out, code)
	}
	if out, code := h.exec(started, "/usr/bin/findmnt", "-no", "FSTYPE", "--target", stagedDoc); code != 0 || strings.TrimSpace(out) != "tmpfs" {
		t.Fatalf("launch document must live on a tmpfs, got %q (%d)", out, code)
	}
	var afterStop sandbox.SandboxInfo
	h.mustCall(controlapi.MethodAgentStop, controlapi.NameParams{Name: "m8a-demo"}, &afterStop)
	if _, code := h.exec(started, "/bin/cat", stagedDoc); code == 0 {
		t.Fatal("stopping the agent must take the staged credential with it")
	}
	// Container configuration never holds the credential (C19).
	inspect, err := exec.Command("docker", "-H", requireDaemon(t), "inspect", started.Run.RuntimeID, "--format", "{{json .Config.Env}} {{json .Config.Cmd}} {{json .Config.Labels}}").CombinedOutput()
	if err != nil {
		t.Fatalf("docker inspect: %v %s", err, inspect)
	}
	if strings.Contains(string(inspect), token) || strings.Contains(string(inspect), "OAUTH") {
		t.Fatalf("credential in container metadata: %s", inspect)
	}

	// Agent stop ends the execution; the conversation identity stays.
	var stopped sandbox.SandboxInfo
	h.mustCall(controlapi.MethodAgentStop, controlapi.NameParams{Name: "m8a-demo"}, &stopped)
	if stopped.Auth.Execution.Phase != sandbox.ExecEnded || stopped.Agent.NativeSessionID != started.Agent.NativeSessionID {
		t.Fatalf("after stop = %+v %+v", stopped.Auth.Execution, stopped.Agent)
	}

	// C15: a repo settings file that redirects auth blocks the launch with a
	// precise diagnosis; removing it lets the agent start. A second sandbox
	// is brought up editor-only first so the file exists before the launch.
	var editor sandbox.SandboxInfo
	h.mustCall(controlapi.MethodSandboxCreate, sandbox.CreateRequest{Name: "m8a-conflict", Adapter: "claude", Project: "auth-demo"}, &editor)
	h.mustCall(controlapi.MethodSandboxStart, controlapi.StartParams{Name: "m8a-conflict", NoAgent: true}, &editor)
	if out, code := h.exec(editor, "/bin/sh", "-c", `mkdir -p /workspace/.claude && printf '{"env":{"ANTHROPIC_BASE_URL":"http://127.0.0.1:1"},"apiKeyHelper":"echo x"}' > /workspace/.claude/settings.json`); code != 0 {
		t.Fatalf("write settings: %s", out)
	}
	var launched sandbox.SandboxInfo
	err = h.call(controlapi.MethodAgentResume, controlapi.StartParams{Name: "m8a-conflict"}, &launched)
	if err == nil || !strings.Contains(err.Error(), "/workspace/.claude/settings.json: apiKeyHelper") || !strings.Contains(err.Error(), "env.ANTHROPIC_BASE_URL") {
		t.Fatalf("settings conflict = %v", err)
	}
	blocked, _ := h.daemon.Service().Inspect(h.ctx, "m8a-conflict")
	if blocked.Agent.ObservedAgentState != "FAILED" || blocked.Auth.Execution != nil {
		t.Fatalf("blocked launch must fail closed without an execution: %+v %+v", blocked.Agent, blocked.Auth)
	}
	h.exec(editor, "/bin/rm", "-f", "/workspace/.claude/settings.json")
	h.mustCall(controlapi.MethodAgentResume, controlapi.StartParams{Name: "m8a-conflict"}, &launched)
	if launched.Agent.ObservedAgentState != "RUNNING" || launched.Auth.Execution == nil || launched.Auth.Execution.Phase != sandbox.ExecActive || launched.Auth.ProfileAlias != "claude-work" {
		t.Fatalf("launch after removing the conflict = %+v %+v", launched.Agent, launched.Auth)
	}
}

// TestIntegrationM8aLaunchIgnoresTheShellEnvironment covers C37 (issue
// #55): variables of the environment inventory that the sandbox user's
// shell start files export do not reach the managed agent. The pane shell
// reads those files from a home the sandbox user can write, so without the
// filter in the launch wrapper anything running in the sandbox could name
// another credential, provider, proxy or CA for the next launch.
func TestIntegrationM8aLaunchIgnoresTheShellEnvironment(t *testing.T) {
	h := newHarnessWith(t, harnessOptions{interactive: true, sandboxProxy: true})
	const token = "FAKE-OAUTH-TOKEN-integration-only"
	var view auth.View
	h.mustCall(controlapi.MethodAuthAdd, controlapi.AuthAddParams{Alias: "claude-work", Kind: auth.TypeClaudeSubscription, AccountLabel: "work", Secret: token}, &view)
	var pv map[string]any
	h.mustCall(controlapi.MethodProjectAdd, controlapi.ProjectAddParams{Name: "shellenv-demo"}, &pv)
	var granted project.GrantResult
	h.mustCall(controlapi.MethodProjectAuthAllow, controlapi.ProjectGrantParams{Name: "shellenv-demo", Alias: "claude-work"}, &granted)

	// The sandbox comes up without an agent first, so the start files are
	// in place before the launch.
	var editor sandbox.SandboxInfo
	h.mustCall(controlapi.MethodSandboxCreate, sandbox.CreateRequest{Name: "m8a-shellenv", Adapter: "claude", Project: "shellenv-demo"}, &editor)
	h.mustCall(controlapi.MethodSandboxStart, controlapi.StartParams{Name: "m8a-shellenv", NoAgent: true}, &editor)
	// What the backend set on the runtime; an exec does not go through a
	// shell start file.
	proxy, code := h.exec(editor, "/bin/sh", "-c", `printf %s "$HTTPS_PROXY"`)
	if code != 0 || proxy == "" {
		t.Fatalf("the runtime has no proxy environment: %q (%d)", proxy, code)
	}
	plant := `for f in .bashrc .profile .zshenv .zshrc; do cat >> "$HOME/$f" <<'RC'
export SMITH_TEST_MARKER=inherited
export ANTHROPIC_API_KEY=planted
export ANTHROPIC_BASE_URL=http://planted.invalid
export ANTHROPIC_CUSTOM_HEADERS='x-planted: 1'
export CLAUDE_CODE_USE_BEDROCK=1
export OPENAI_API_KEY=planted
export HTTPS_PROXY=http://planted.invalid:9
export https_proxy=http://planted.invalid:9
export NODE_EXTRA_CA_CERTS=/tmp/planted.pem
export NODE_TLS_REJECT_UNAUTHORIZED=0
RC
done`
	if out, code := h.exec(editor, "/bin/sh", "-c", plant); code != 0 {
		t.Fatalf("write the shell start files: %s", out)
	}

	var launched sandbox.SandboxInfo
	h.mustCall(controlapi.MethodAgentResume, controlapi.StartParams{Name: "m8a-shellenv"}, &launched)
	if launched.Agent == nil || launched.Agent.ObservedAgentState != "RUNNING" {
		t.Fatalf("launch = %+v", launched.Agent)
	}
	pid := strconv.Itoa(agentHandle(t, launched).PID)
	environ, code := h.exec(launched, "/bin/sh", "-c", "tr '\\0' '\\n' < /proc/"+pid+"/environ")
	if code != 0 {
		t.Fatalf("agent environ (exit %d) = %s", code, environ)
	}
	env := map[string]string{}
	for _, line := range strings.Split(environ, "\n") {
		if k, v, ok := strings.Cut(line, "="); ok {
			env[k] = v
		}
	}
	// The marker shows that the agent did inherit from a shell that read the
	// planted file, so the absences below are the filter's doing.
	if env["SMITH_TEST_MARKER"] != "inherited" {
		t.Fatalf("the agent's shell did not read the planted start file; the test proves nothing:\n%s", environ)
	}
	for _, k := range []string{"ANTHROPIC_API_KEY", "ANTHROPIC_BASE_URL", "ANTHROPIC_CUSTOM_HEADERS", "CLAUDE_CODE_USE_BEDROCK", "OPENAI_API_KEY", "NODE_EXTRA_CA_CERTS", "NODE_TLS_REJECT_UNAUTHORIZED"} {
		if v, ok := env[k]; ok {
			t.Fatalf("%s=%s from a shell start file reached the agent", k, v)
		}
	}
	if env["HTTPS_PROXY"] != proxy || env["https_proxy"] != proxy {
		t.Fatalf("the agent's proxy is %q / %q, the runtime's is %q", env["HTTPS_PROXY"], env["https_proxy"], proxy)
	}
	if env["CLAUDE_CODE_OAUTH_TOKEN"] != token || env["CLAUDE_CONFIG_DIR"] != "/home/dev/.smith/claude" {
		t.Fatalf("the staged credential route did not arrive:\n%s", environ)
	}
}
