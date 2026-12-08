//go:build integration

package integration

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/darkodemic/smith/internal/auth"
	"github.com/darkodemic/smith/internal/controlapi"
	"github.com/darkodemic/smith/internal/gitforge"
	"github.com/darkodemic/smith/internal/gitforge/credfile"
	"github.com/darkodemic/smith/internal/sandbox"
)

// TestIntegrationM10aGitCredentialStagedIntoSandbox proves the delivery path
// of ADR-0015 Decision 2 in the real interactive image: a git-forge profile
// with a fake token, granted to a project without an agent, is staged into
// the running sandbox as a root:dev 0640 tmpfs file; git's own credential
// machinery answers for the profile host and stays silent for another one;
// the gh shim is on the PATH and runs the pinned gh; the token is absent from
// the container configuration, every process command line and the registry;
// and `auth import` with a new token rewrites the staged file without a
// restart. The forge is never contacted: verification is a CLI-side step
// this test bypasses by calling the daemon directly, like `m8a` does.
func TestIntegrationM10aGitCredentialStagedIntoSandbox(t *testing.T) {
	h := newHarnessWith(t, harnessOptions{interactive: true})
	key := newDeviceKey(t, "laptop")
	var added controlapi.AccessKey
	h.mustCall(controlapi.MethodAccessKeyAdd, controlapi.AccessKeyAddParams{Device: "laptop", PublicKey: key.line, AllSandboxes: true}, &added)

	const tokenOne = "github_pat_FAKE_integration_one"
	const tokenTwo = "github_pat_FAKE_integration_two"
	expires := time.Now().Add(200 * 24 * time.Hour).UTC().Truncate(time.Second)
	var view auth.View
	h.mustCall(controlapi.MethodAuthAdd, controlapi.AuthAddParams{Alias: "gitauth-gh", Kind: auth.TypeGitForge, Secret: tokenOne,
		GitForge: &controlapi.GitForgeParams{Host: "github.com", Forge: gitforge.ForgeGitHub, Owner: "acme", Repos: []string{"acme/api"},
			Permissions: gitforge.DefaultPermissions(gitforge.ForgeGitHub, false), ExpiresAt: expires}}, &view)
	if view.GitForge == nil || view.GitForge.Username != "x-access-token" {
		t.Fatalf("profile = %+v", view)
	}
	var pv map[string]any
	h.mustCall(controlapi.MethodProjectAdd, controlapi.ProjectAddParams{Name: "gitauth-project"}, &pv)
	// No agent on the grant: the token is for the sandbox, not for an agent.
	h.mustCall(controlapi.MethodProjectAuthAllow, controlapi.ProjectGrantParams{Name: "gitauth-project", Alias: "gitauth-gh"}, &pv)

	var created, started sandbox.SandboxInfo
	h.mustCall(controlapi.MethodSandboxCreate, sandbox.CreateRequest{Name: "gitauth-demo", Adapter: "fake", Project: "gitauth-project"}, &created)
	h.mustCall(controlapi.MethodSandboxStart, controlapi.StartParams{Name: "gitauth-demo"}, &started)
	if started.Agent == nil || started.Agent.ObservedAgentState != "RUNNING" || started.Access == nil || started.Access.State != "READY" {
		t.Fatalf("start = agent %+v access %+v", started.Agent, started.Access)
	}

	// The staged file: root:dev 0640 on a tmpfs, with exactly the document
	// the daemon built; the directory is traversable by the dev group only.
	if out, code := h.exec(started, "/usr/bin/stat", "-c", "%U:%G %a", credfile.DefaultPath); code != 0 || strings.TrimSpace(out) != "root:dev 640" {
		t.Fatalf("credential file = %q (%d)", out, code)
	}
	if out, code := h.exec(started, "/usr/bin/stat", "-c", "%U:%G %a", credfile.DefaultDir); code != 0 || strings.TrimSpace(out) != "root:dev 750" {
		t.Fatalf("credential dir = %q (%d)", out, code)
	}
	if out, code := h.exec(started, "/usr/bin/findmnt", "-no", "FSTYPE", "--target", credfile.DefaultPath); code != 0 || strings.TrimSpace(out) != "tmpfs" {
		t.Fatalf("credential must live on a tmpfs, got %q (%d)", out, code)
	}
	wantDoc := "host=github.com\nusername=x-access-token\npassword=" + tokenOne + "\npassword_expiry_utc=" + strconv.FormatInt(expires.Unix(), 10)
	if out, code := h.exec(started, "/bin/cat", credfile.DefaultPath); code != 0 || strings.TrimSpace(out) != wantDoc {
		t.Fatalf("credential document = %q (%d)", out, code)
	}

	// git itself, through the system gitconfig, gets the credential for the
	// profile host and nothing for another host. `git credential fill` runs
	// the configured helper exactly as a fetch or push would.
	if out, code := h.exec(started, "/usr/bin/git", "config", "--system", "credential.helper"); code != 0 || strings.TrimSpace(out) != "/usr/local/libexec/smith-git-credential" {
		t.Fatalf("system credential.helper = %q (%d)", out, code)
	}
	fill := func(host string) string {
		t.Helper()
		out, _ := h.exec(started, "/bin/sh", "-c", "printf 'protocol=https\\nhost="+host+"\\npath=acme/api.git\\n\\n' | GIT_TERMINAL_PROMPT=0 git credential fill 2>&1; echo \"exit=$?\"")
		return out
	}
	got := fill("github.com")
	if !strings.Contains(got, "username=x-access-token") || !strings.Contains(got, "password="+tokenOne) || !strings.Contains(got, "password_expiry_utc="+strconv.FormatInt(expires.Unix(), 10)) || !strings.Contains(got, "exit=0") {
		t.Fatalf("git credential fill for github.com = %q", got)
	}
	other := fill("gitlab.com")
	if strings.Contains(other, "password=") || strings.Contains(other, tokenOne) || !strings.Contains(other, "exit=128") {
		// Without a terminal git cannot ask, so fill fails: the helper stayed silent.
		t.Fatalf("git credential fill for gitlab.com must yield nothing, got %q", other)
	}

	// gh: the pinned binary is in the image, the shim is first on the PATH
	// and runs it; the shim script reads the staged file, never a baked token.
	if out, code := h.exec(started, "/usr/bin/stat", "-c", "%U:%G %a", "/home/dev/.local/bin/gh"); code != 0 || strings.TrimSpace(out) != "dev:dev 755" {
		t.Fatalf("gh shim = %q (%d)", out, code)
	}
	shim, _ := h.exec(started, "/bin/cat", "/home/dev/.local/bin/gh")
	if !strings.Contains(shim, credfile.DefaultPath) || !strings.Contains(shim, sandbox.GHBinaryPath) || strings.Contains(shim, tokenOne) {
		t.Fatalf("shim content = %q", shim)
	}
	d := h.describe("gitauth-demo")
	c, err := sshDial(started.Access.EndpointPort, key, hostKeyOf(t, d))
	if err != nil {
		t.Fatalf("ssh: %v", err)
	}
	defer func() { _ = c.Close() }()
	if got := sshOutput(t, c, "command -v gh"); got != "/home/dev/.local/bin/gh" {
		t.Fatalf("gh on PATH = %q", got)
	}
	if got := sshOutput(t, c, "gh --version | head -1"); !strings.Contains(got, "gh version 2.100.0") {
		t.Fatalf("gh --version = %q", got)
	}
	// The shim hands gh the token in its own environment only: gh sees it
	// (no login prompt, the token status is reported, offline), the shell
	// that called it does not.
	if got := sshOutput(t, c, "gh auth status 2>&1 | head -5; echo \"shell_env=${GH_TOKEN-unset}\""); !strings.Contains(got, "shell_env=unset") || !strings.Contains(got, "GH_TOKEN") {
		t.Fatalf("gh auth status = %q", got)
	}
	// The dev user can read the file, but nobody can replace it.
	if got := sshOutput(t, c, "sh -c 'echo x > "+credfile.DefaultPath+"' 2>&1 || echo denied"); !strings.Contains(got, "denied") {
		t.Fatalf("dev must not be able to overwrite the credential: %q", got)
	}

	// Absence: the container configuration, every process command line and
	// the registry carry no token.
	// The token is looked for everywhere, labels included. A host mount for
	// it is looked for in the environment, the command and the mounts only:
	// an image built with unpinned helpers names smith-git-credential in its
	// smith.image.unpinned label, which is not a mount.
	inspectField := func(format string) string {
		out, err := exec.Command("docker", "-H", requireDaemon(t), "inspect", started.Run.RuntimeID, "--format", format).CombinedOutput()
		if err != nil {
			t.Fatalf("docker inspect: %v %s", err, out)
		}
		return string(out)
	}
	runtimeConfig := inspectField("{{json .Config.Env}} {{json .Config.Cmd}} {{json .HostConfig.Binds}} {{json .Mounts}}")
	labels := inspectField("{{json .Config.Labels}}")
	if strings.Contains(runtimeConfig+labels, "github_pat") || strings.Contains(runtimeConfig, "smith-git") {
		t.Fatalf("container metadata carries the credential or a host mount for it: %s %s", runtimeConfig, labels)
	}
	// The bracket in the pattern keeps the checking shell and grep from
	// matching their own command lines.
	cmdlines, _ := h.exec(started, "/bin/sh", "-c", "for p in /proc/[0-9]*; do tr '\\0' ' ' < $p/cmdline 2>/dev/null; echo; done | grep -c 'github_pa[t]' || true")
	if strings.TrimSpace(cmdlines) != "0" {
		t.Fatalf("%s process command lines carry the token", cmdlines)
	}
	environs, _ := h.exec(started, "/bin/sh", "-c", "for p in /proc/[0-9]*; do tr '\\0' '\\n' < $p/environ 2>/dev/null; done | grep -c 'github_pa[t]' || true")
	if strings.TrimSpace(environs) != "0" {
		t.Fatalf("%s long-lived processes carry the token in their environment", environs)
	}
	db, err := os.ReadFile(filepath.Join(h.state, "registry.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(db), "github_pat") {
		t.Fatal("token bytes reached the registry")
	}
	var logs controlapi.LogsResult
	h.mustCall(controlapi.MethodSandboxLogs, controlapi.LogsParams{Name: "gitauth-demo"}, &logs)
	if strings.Contains(logs.Stdout+logs.Stderr, "github_pat") {
		t.Fatal("token in the runtime logs")
	}
	// The secret store is the one place on the host disk that holds it.
	found := false
	entries, _ := os.ReadDir(filepath.Join(h.state, "secrets"))
	for _, e := range entries {
		data, _ := os.ReadFile(filepath.Join(h.state, "secrets", e.Name()))
		found = found || strings.Contains(string(data), tokenOne)
	}
	if !found {
		t.Fatal("secret store must hold the token")
	}
	if _, err := os.Stat(filepath.Join(h.state, "sandboxes", created.Sandbox.ID, "git-credential")); !os.IsNotExist(err) {
		t.Fatal("nothing besides the secret store may hold the token on the host")
	}

	// Rotation reaches the running sandbox at once, with the new expiry,
	// without a new runtime and without stopping the agent.
	newExpires := time.Now().Add(100 * 24 * time.Hour).UTC().Truncate(time.Second)
	var res controlapi.AuthMutationResult
	h.mustCall(controlapi.MethodAuthImport, controlapi.AuthImportParams{Alias: "gitauth-gh", Secret: tokenTwo, ExpiresAt: &newExpires}, &res)
	if len(res.RestagedSandboxes) != 1 || res.RestagedSandboxes[0] != "gitauth-demo" || len(res.RestageErrors) != 0 {
		t.Fatalf("import result = %+v", res)
	}
	wantDoc = "host=github.com\nusername=x-access-token\npassword=" + tokenTwo + "\npassword_expiry_utc=" + strconv.FormatInt(newExpires.Unix(), 10)
	if out, _ := h.exec(started, "/bin/cat", credfile.DefaultPath); strings.TrimSpace(out) != wantDoc {
		t.Fatalf("rotated document = %q", out)
	}
	if got := fill("github.com"); !strings.Contains(got, "password="+tokenTwo) || strings.Contains(got, tokenOne) {
		t.Fatalf("git credential fill after rotation = %q", got)
	}
	after := h.inspect("gitauth-demo")
	if after.Run.RuntimeID != started.Run.RuntimeID || after.Agent.ObservedAgentState != "RUNNING" {
		t.Fatalf("rotation must not touch the runtime or the agent: %+v %+v", after.Run, after.Agent)
	}
	if out, code := h.exec(started, "/usr/bin/stat", "-c", "%U:%G %a", credfile.DefaultPath); code != 0 || strings.TrimSpace(out) != "root:dev 640" {
		t.Fatalf("credential file after rotation = %q (%d)", out, code)
	}

	// Disabling the profile takes the token out of the sandbox.
	h.mustCall(controlapi.MethodAuthDisable, controlapi.AuthAliasParams{Alias: "gitauth-gh"}, &res)
	if _, code := h.exec(started, "/bin/cat", credfile.DefaultPath); code == 0 {
		t.Fatal("a disabled profile must not stay staged")
	}
	if got := fill("github.com"); strings.Contains(got, "password=") {
		t.Fatalf("git must get nothing after disable, got %q", got)
	}
	// Stop: the tmpfs is gone with the runtime; a fresh start with the
	// profile enabled stages again.
	h.mustCall(controlapi.MethodAuthEnable, controlapi.AuthAliasParams{Alias: "gitauth-gh"}, &res)
	var stopped, again sandbox.SandboxInfo
	h.mustCall(controlapi.MethodSandboxStop, controlapi.NameParams{Name: "gitauth-demo"}, &stopped)
	h.mustCall(controlapi.MethodSandboxStart, controlapi.StartParams{Name: "gitauth-demo", NoAgent: true}, &again)
	if out, code := h.exec(again, "/bin/cat", credfile.DefaultPath); code != 0 || !strings.Contains(out, "password="+tokenTwo) {
		t.Fatalf("document after restart = %q (%d)", out, code)
	}
}
