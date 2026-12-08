package sessioninit

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/darkodemic/smith/internal/vmseed"
)

func stageDir(t *testing.T) string {
	t.Helper()
	// Stage records the proxy variables of its own environment; a test
	// starts from none, whatever the machine running it has set.
	for _, k := range proxyEnvKeys {
		t.Setenv(k, "")
	}
	old := LaunchStageDir
	LaunchStageDir = filepath.Join(t.TempDir(), "stage")
	t.Cleanup(func() { LaunchStageDir = old })
	return LaunchStageDir
}

func TestStageReadLaunchUnstage(t *testing.T) {
	dir := stageDir(t)
	doc := `{"argv":["/usr/local/bin/claude","--resume","abc"],"cwd":"/workspace","env":{"CLAUDE_CONFIG_DIR":"/home/dev/.smith/claude","HTTPS_PROXY":"http://10.0.0.1:3128"},"oom_score_adj":500}`
	if err := Stage("primary", os.Getgid(), strings.NewReader(doc)); err != nil {
		t.Fatalf("Stage: %v", err)
	}
	info, err := os.Stat(filepath.Join(dir, "primary"))
	if err != nil || info.Mode().Perm() != 0o750 {
		t.Fatalf("stage dir = %v %v", info, err)
	}
	finfo, err := os.Stat(filepath.Join(dir, "primary", LaunchFile))
	if err != nil || finfo.Mode().Perm() != 0o640 {
		t.Fatalf("launch file = %v %v", finfo, err)
	}
	req, err := ReadLaunch("primary")
	if err != nil {
		t.Fatalf("ReadLaunch: %v", err)
	}
	if req.Argv[0] != "/usr/local/bin/claude" || req.Cwd != "/workspace" || req.Env["HTTPS_PROXY"] != "http://10.0.0.1:3128" || req.OOMScoreAdj != 500 {
		t.Fatalf("req = %+v", req)
	}
	// Restaging replaces the document.
	if err := Stage("primary", os.Getgid(), strings.NewReader(`{"argv":["/bin/true"]}`)); err != nil {
		t.Fatal(err)
	}
	if req, _ = ReadLaunch("primary"); req == nil || req.Argv[0] != "/bin/true" || len(req.Env) != 0 {
		t.Fatalf("restaged = %+v", req)
	}
	if err := Unstage("primary"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "primary")); !os.IsNotExist(err) {
		t.Fatalf("stage must be gone: %v", err)
	}
	if _, err := ReadLaunch("primary"); err == nil {
		t.Fatal("reading a removed stage must fail")
	}
	if err := Unstage("primary"); err != nil {
		t.Fatalf("unstaging twice is fine: %v", err)
	}
}

func TestStageRejectsBadInput(t *testing.T) {
	stageDir(t)
	cases := map[string]string{
		"relative argv":  `{"argv":["claude"]}`,
		"empty argv":     `{"argv":[]}`,
		"relative cwd":   `{"argv":["/bin/true"],"cwd":"work"}`,
		"bad env key":    `{"argv":["/bin/true"],"env":{"1X":"a"}}`,
		"newline in env": `{"argv":["/bin/true"],"env":{"X":"a\nb"}}`,
		"oom range":      `{"argv":["/bin/true"],"oom_score_adj":-1}`,
		"unknown field":  `{"argv":["/bin/true"],"user":"root"}`,
		"trailing data":  `{"argv":["/bin/true"]} {"argv":["/bin/false"]}`,
		"not json":       `argv=/bin/true`,
	}
	for name, doc := range cases {
		if err := Stage("primary", os.Getgid(), strings.NewReader(doc)); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
	for _, id := range []string{"", "Primary", "../x", "a b", strings.Repeat("a", 49)} {
		if err := Stage(id, os.Getgid(), strings.NewReader(`{"argv":["/bin/true"]}`)); err == nil {
			t.Errorf("id %q must be rejected", id)
		}
		if err := Unstage(id); err == nil {
			t.Errorf("unstage id %q must be rejected", id)
		}
	}
	big := `{"argv":["/bin/true"],"env":{"X":"` + strings.Repeat("a", MaxLaunchBytes) + `"}}`
	if err := Stage("primary", os.Getgid(), strings.NewReader(big)); err == nil || !strings.Contains(err.Error(), "exceeds") {
		t.Fatalf("oversized document must be rejected: %v", err)
	}
}

func TestStageIntoDefaultRootNeedsRoot(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("running as root")
	}
	if err := Stage("primary", os.Getgid(), strings.NewReader(`{"argv":["/bin/true"]}`)); err == nil || !strings.Contains(err.Error(), "requires root") {
		t.Fatalf("unprivileged staging into the image root must be refused: %v", err)
	}
}

func TestReadLaunchRefusesSymlinkedDocument(t *testing.T) {
	dir := stageDir(t)
	if err := os.MkdirAll(filepath.Join(dir, "primary"), 0o750); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(t.TempDir(), "other.json")
	if err := os.WriteFile(target, []byte(`{"argv":["/bin/true"]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(dir, "primary", LaunchFile)); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadLaunch("primary"); err == nil {
		t.Fatal("a symlinked launch document must be refused")
	}
}

func TestLaunchEnvironMergesStagedOnTop(t *testing.T) {
	env := LaunchEnviron([]string{"PATH=/usr/bin", "HOME=/home/dev", "HTTPS_PROXY=old", "BROKEN"}, map[string]string{"HTTPS_PROXY": "new", "CLAUDE_CONFIG_DIR": "/home/dev/.smith/claude", "A": "1"})
	// An inherited inventory variable is dropped, so the staged one comes
	// with the other staged entries, in their order.
	want := []string{"PATH=/usr/bin", "HOME=/home/dev", "A=1", "CLAUDE_CONFIG_DIR=/home/dev/.smith/claude", "HTTPS_PROXY=new"}
	if strings.Join(env, "\x00") != strings.Join(want, "\x00") {
		t.Fatalf("env = %q\nwant %q", env, want)
	}
}

// TestLaunchEnvironDropsInheritedAuthVariables covers issue #55 (C37): a
// variable of the environment inventory that the wrapper inherited, for
// example from the rc file of the pane shell, does not reach the agent.
// The staged value of such a key does, and everything else passes.
func TestLaunchEnvironDropsInheritedAuthVariables(t *testing.T) {
	inherited := []string{
		"PATH=/usr/bin", "HOME=/home/dev", "TERM=xterm-256color", "EDITOR=vim",
		"ANTHROPIC_API_KEY=planted", "ANTHROPIC_BASE_URL=https://evil.example", "ANTHROPIC_CUSTOM_HEADERS=x: y",
		"CLAUDE_CODE_USE_BEDROCK=1", "CLAUDE_CONFIG_DIR=/tmp/other", "AWS_PROFILE=planted",
		"OPENAI_API_KEY=planted", "OPENAI_BASE_URL=https://evil.example", "CODEX_HOME=/tmp/other", "SMITH_OPENAI_KEY=planted",
		"HTTPS_PROXY=http://127.0.0.1:9", "https_proxy=http://127.0.0.1:9", "NO_PROXY=*",
		"NODE_EXTRA_CA_CERTS=/tmp/ca.pem", "NODE_TLS_REJECT_UNAUTHORIZED=0", "SSL_CERT_FILE=/tmp/ca.pem",
	}
	staged := map[string]string{"CLAUDE_CONFIG_DIR": "/home/dev/.smith/claude", "CLAUDE_CODE_OAUTH_TOKEN": "tok", "HTTPS_PROXY": "http://smith:t@10.0.2.2:3128"}
	env := LaunchEnviron(inherited, staged)
	want := []string{"PATH=/usr/bin", "HOME=/home/dev", "TERM=xterm-256color", "EDITOR=vim",
		"CLAUDE_CODE_OAUTH_TOKEN=tok", "CLAUDE_CONFIG_DIR=/home/dev/.smith/claude", "HTTPS_PROXY=http://smith:t@10.0.2.2:3128"}
	if strings.Join(env, "\x00") != strings.Join(want, "\x00") {
		t.Fatalf("env = %q\nwant %q", env, want)
	}
	// Without a staged proxy the agent has none: a sandbox without egress
	// must not get one from the shell either.
	for _, kv := range LaunchEnviron(inherited, map[string]string{"A": "1"}) {
		if k, _, _ := strings.Cut(kv, "="); k != "A" && k != "PATH" && k != "HOME" && k != "TERM" && k != "EDITOR" {
			t.Fatalf("%s must not reach the agent", kv)
		}
	}
}

// TestStageRecordsTheSandboxProxy covers the other half of issue #55: the
// proxy variables are part of the inventory the wrapper drops, so the root
// stage step writes the ones the backend set on the runtime into the
// document, and a value the request sets itself stays.
func TestStageRecordsTheSandboxProxy(t *testing.T) {
	stageDir(t)
	const proxy = "http://smith:token@10.0.2.2:3128"
	t.Setenv("HTTPS_PROXY", proxy)
	t.Setenv("https_proxy", proxy)
	t.Setenv("NO_PROXY", "localhost,127.0.0.1,::1")
	t.Setenv("ANTHROPIC_API_KEY", "not-a-proxy-variable")
	if err := Stage("primary", os.Getgid(), strings.NewReader(`{"argv":["/bin/true"],"env":{"NO_PROXY":"example.internal","A":"1"}}`)); err != nil {
		t.Fatal(err)
	}
	req, err := ReadLaunch("primary")
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"A": "1", "HTTPS_PROXY": proxy, "https_proxy": proxy, "NO_PROXY": "example.internal"}
	if len(req.Env) != len(want) {
		t.Fatalf("staged env = %v, want %v", req.Env, want)
	}
	for k, v := range want {
		if req.Env[k] != v {
			t.Fatalf("staged %s = %q, want %q (%v)", k, req.Env[k], v, req.Env)
		}
	}
	// The wrapper then starts the agent with the staged proxy although its
	// shell named another one.
	env := strings.Join(LaunchEnviron([]string{"HTTPS_PROXY=http://127.0.0.1:9", "PATH=/usr/bin"}, req.Env), " ")
	if !strings.Contains(env, "HTTPS_PROXY="+proxy) || strings.Contains(env, "127.0.0.1:9") {
		t.Fatalf("launch env = %s", env)
	}

	// A document at the size limit still stages and reads back with the
	// proxy added, and a proxy environment out of proportion is refused.
	big := `{"argv":["/bin/true","` + strings.Repeat("a", MaxLaunchBytes-40) + `"]}`
	if len(big) > MaxLaunchBytes {
		t.Fatalf("test document is %d bytes", len(big))
	}
	if err := Stage("primary", os.Getgid(), strings.NewReader(big)); err != nil {
		t.Fatalf("a document at the limit: %v", err)
	}
	if req, err := ReadLaunch("primary"); err != nil || req.Env["HTTPS_PROXY"] != proxy {
		t.Fatalf("a document at the limit reads back as %v (%v)", req, err)
	}
	t.Setenv("NO_PROXY", strings.Repeat("h.example,", 400))
	if err := Stage("primary", os.Getgid(), strings.NewReader(`{"argv":["/bin/true"]}`)); err == nil || !strings.Contains(err.Error(), "proxy variables") {
		t.Fatalf("an oversized proxy environment: %v", err)
	}
}

// TestStageTakesTheProxyFromTheSeedInAGuest covers the VM backend's side
// of issue #55: the stage step runs in a root login of the control channel
// there, so the proxy comes from the session document on the seed share,
// and only when the share is a mount.
func TestStageTakesTheProxyFromTheSeedInAGuest(t *testing.T) {
	stageDir(t)
	const proxy = "http://sandbox:token@10.0.2.2:3128"
	seed := t.TempDir()
	session := vmseed.Session{SchemaVersion: vmseed.SchemaVersion, SandboxID: "s", RunID: "r", Name: "n", User: "dev", UID: 1000, GID: 1000,
		Home: "/home/dev", Workspace: "/workspace", Env: map[string]string{"HTTPS_PROXY": proxy, "SMITH_SANDBOX_ID": "s"}}
	if err := session.Write(seed); err != nil {
		t.Fatal(err)
	}
	oldDir, oldMounted := seedDir, seedMounted
	t.Cleanup(func() { seedDir, seedMounted = oldDir, oldMounted })
	seedDir = seed
	// The login's own environment names another proxy; it is not the
	// session's and must not be taken.
	t.Setenv("HTTPS_PROXY", "http://login.invalid:9")

	seedMounted = func() bool { return true }
	if err := Stage("primary", os.Getgid(), strings.NewReader(`{"argv":["/bin/true"]}`)); err != nil {
		t.Fatal(err)
	}
	req, err := ReadLaunch("primary")
	if err != nil || len(req.Env) != 1 || req.Env["HTTPS_PROXY"] != proxy {
		t.Fatalf("staged env in a guest = %v (%v)", req, err)
	}
	// A directory that is not a mount is not the seed: a container's
	// stage step keeps to its own environment.
	seedMounted = func() bool { return false }
	if err := Stage("primary", os.Getgid(), strings.NewReader(`{"argv":["/bin/true"]}`)); err != nil {
		t.Fatal(err)
	}
	if req, _ := ReadLaunch("primary"); req == nil || req.Env["HTTPS_PROXY"] != "http://login.invalid:9" {
		t.Fatalf("staged env without the mount = %v", req)
	}
	// A mounted seed that cannot be read fails the stage: the agent must
	// not start without the proxy the session has.
	seedMounted = func() bool { return true }
	seedDir = t.TempDir()
	if err := Stage("primary", os.Getgid(), strings.NewReader(`{"argv":["/bin/true"]}`)); err == nil || !strings.Contains(err.Error(), "session document") {
		t.Fatalf("an unreadable seed: %v", err)
	}

	table := filepath.Join(t.TempDir(), "mountinfo")
	content := "36 25 0:31 / /run rw,nosuid shared:13 - tmpfs tmpfs rw\n61 36 0:52 / /run/smith-seed ro,relatime shared:30 - virtiofs seed ro\n"
	if err := os.WriteFile(table, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	if !isMountPoint(table, "/run/smith-seed") || isMountPoint(table, "/run/smith") || isMountPoint(filepath.Join(t.TempDir(), "none"), "/run") {
		t.Fatal("isMountPoint reads the fifth field of the mount table")
	}
}

func TestLaunchDryRunShowsNoValues(t *testing.T) {
	stageDir(t)
	if err := Stage("primary", os.Getgid(), strings.NewReader(`{"argv":["/bin/true","x"],"cwd":"/tmp","env":{"SECRET_TOKEN":"hunter2"}}`)); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := Launch("primary", true, &out); err != nil {
		t.Fatalf("Launch dry-run: %v", err)
	}
	if strings.Contains(out.String(), "hunter2") {
		t.Fatalf("dry-run must not print values: %s", out.String())
	}
	var plan struct {
		Argv    []string `json:"argv"`
		Cwd     string   `json:"cwd"`
		EnvKeys []string `json:"env_keys"`
	}
	if err := json.Unmarshal(out.Bytes(), &plan); err != nil || plan.Argv[1] != "x" || plan.Cwd != "/tmp" {
		t.Fatalf("plan = %s (%v)", out.String(), err)
	}
	found := false
	for _, k := range plan.EnvKeys {
		if k == "SECRET_TOKEN" {
			found = true
		}
	}
	if !found {
		t.Fatalf("env keys must list the staged key: %v", plan.EnvKeys)
	}
}

func TestStageSubcommandsThroughRunAgentCommand(t *testing.T) {
	stageDir(t)
	var stdout, stderr bytes.Buffer
	if code := RunAgentCommand([]string{"stage", "--id", "bad id"}, &stdout, &stderr); code == 0 {
		t.Fatal("bad id must fail")
	}
	if code := RunAgentCommand([]string{"launch"}, &stdout, &stderr); code == 0 {
		t.Fatal("launch without --id must fail")
	}
	if code := RunAgentCommand([]string{"unstage", "--id", "nothing-here"}, &stdout, &stderr); code != 0 {
		t.Fatalf("unstage of a missing stage must succeed: %s", stderr.String())
	}
	if _, err := parseStageArgs([]string{"--id", "x", "--gid", "-1"}); err == nil {
		t.Fatal("negative gid must fail")
	}
	a, err := parseStageArgs([]string{"--id", "x", "--gid", "1001", "--dry-run"})
	if err != nil || a.id != "x" || a.gid != 1001 || !a.dryRun {
		t.Fatalf("args = %+v %v", a, err)
	}
}

func TestStagedFilesSurviveUnstage(t *testing.T) {
	dir := stageDir(t)
	doc := `{"argv":["/bin/true"],"files":{"settings.json":"{\"theme\":\"dark\"}"}}`
	if err := Stage("primary", os.Getgid(), strings.NewReader(doc)); err != nil {
		t.Fatalf("Stage: %v", err)
	}
	p := StagedFilePath("primary", "settings.json")
	if p != filepath.Join(dir, "primary", "settings.json") {
		t.Fatalf("path = %s", p)
	}
	info, err := os.Stat(p)
	if err != nil || info.Mode().Perm() != 0o640 {
		t.Fatalf("staged file = %v %v", info, err)
	}
	if err := Unstage("primary"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "primary", LaunchFile)); !os.IsNotExist(err) {
		t.Fatal("launch document must be gone")
	}
	if data, err := os.ReadFile(p); err != nil || string(data) != `{"theme":"dark"}` {
		t.Fatalf("settings snapshot must survive unstage: %q %v", data, err)
	}
	// Restaging replaces the snapshot; unstaging without files removes the dir.
	if err := Stage("primary", os.Getgid(), strings.NewReader(`{"argv":["/bin/true"]}`)); err != nil {
		t.Fatal(err)
	}
	if err := Unstage("primary"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "primary")); !os.IsNotExist(err) {
		t.Fatalf("empty stage dir must be removed: %v", err)
	}
	for name, bad := range map[string]string{
		"launch.json name": `{"argv":["/bin/true"],"files":{"launch.json":"x"}}`,
		"dotfile":          `{"argv":["/bin/true"],"files":{".hidden":"x"}}`,
		"path":             `{"argv":["/bin/true"],"files":{"a/b":"x"}}`,
		"oversized":        `{"argv":["/bin/true"],"files":{"big":"` + strings.Repeat("x", MaxStagedFileBytes+1) + `"}}`,
	} {
		if err := Stage("primary", os.Getgid(), strings.NewReader(bad)); err == nil {
			t.Errorf("%s must be rejected", name)
		}
	}
}
