//go:build integration

package integration

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"

	"github.com/darkodemic/smith/internal/controlapi"
	"github.com/darkodemic/smith/internal/sandbox"
	"github.com/darkodemic/smith/internal/store"
)

// transferCLI drives the built smith binary the way an operator does: a
// configuration file pointing at the harness daemon, a private HOME with the
// device key, and the managed SSH files at explicit absolute paths (OpenSSH
// expands `~` from the passwd entry, not from $HOME, so the defaults would
// point at the real home of the account running the test).
type transferCLI struct {
	t          *testing.T
	bin        string
	config     string
	home       string
	identity   string
	knownHosts string
	sshConfig  string
}

func newTransferCLI(t *testing.T, h *harness) *transferCLI {
	t.Helper()
	root := repoRoot(t)
	bin := buildHelpers(t, root, "smith")["smith"]
	home := t.TempDir()
	sshDir := filepath.Join(home, ".ssh")
	if err := os.MkdirAll(sshDir, 0o700); err != nil {
		t.Fatal(err)
	}
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	block, err := ssh.MarshalPrivateKey(priv, "smith m11 test")
	if err != nil {
		t.Fatal(err)
	}
	identity := filepath.Join(sshDir, "id_ed25519_smith")
	if err := os.WriteFile(identity, pem.EncodeToMemory(block), 0o600); err != nil {
		t.Fatal(err)
	}
	sshPub, err := ssh.NewPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	pubLine := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(sshPub))) + " laptop"
	if err := os.WriteFile(identity+".pub", []byte(pubLine+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var added controlapi.AccessKey
	h.mustCall(controlapi.MethodAccessKeyAdd, controlapi.AccessKeyAddParams{Device: "laptop", PublicKey: pubLine, AllSandboxes: true}, &added)

	me, err := currentUserName()
	if err != nil {
		t.Fatal(err)
	}
	config := filepath.Join(home, "config.yaml")
	yaml := "schema_version: 1\nruntime:\n  account: " + me + "\n  state_dir: " + h.state + "\n  control_endpoint: unix://" + h.sockPath +
		"\n  image_lock: " + filepath.Join(root, "images", "versions.lock.yaml") + "\nsandbox_defaults:\n  image: " + interactiveTag +
		"\n  profile: container-interactive\naccess:\n  host_port_pool: [22500, 22540]\n"
	if err := os.WriteFile(config, []byte(yaml), 0o600); err != nil {
		t.Fatal(err)
	}
	return &transferCLI{t: t, bin: bin, config: config, home: home, identity: identity, knownHosts: filepath.Join(sshDir, "smith_known_hosts"), sshConfig: filepath.Join(sshDir, "smith.conf")}
}

// run executes one smith command and returns stdout, stderr and the exit code.
func (c *transferCLI) run(args ...string) (string, string, int) {
	c.t.Helper()
	cmd := exec.Command(c.bin, append([]string{"--config", c.config}, args...)...)
	cmd.Env = append(os.Environ(), "HOME="+c.home, "XDG_CONFIG_HOME="+filepath.Join(c.home, ".config"),
		"SMITH_REMOTES="+filepath.Join(c.home, ".config", "smith", "remotes.yaml"))
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	err := cmd.Run()
	code := 0
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		code = ee.ExitCode()
	} else if err != nil {
		c.t.Fatalf("smith %v: %v", args, err)
	}
	return out.String(), errOut.String(), code
}

// xfer runs put or get with the managed SSH files at their absolute paths.
func (c *transferCLI) xfer(args ...string) (string, string, int) {
	c.t.Helper()
	return c.run(append(args, "--identity", c.identity, "--known-hosts", c.knownHosts, "--config-file", c.sshConfig)...)
}

// mustXfer returns stdout followed by stderr: the per-file lines are the
// result, the closing step line and any notes come after them (ADR-0020).
func (c *transferCLI) mustXfer(args ...string) string {
	c.t.Helper()
	out, errOut, code := c.xfer(args...)
	if code != 0 {
		c.t.Fatalf("smith %s: exit %d\nstdout: %s\nstderr: %s", strings.Join(args, " "), code, out, errOut)
	}
	return out + errOut
}

func sha256Of(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// shellOut runs a shell line inside the sandbox as dev and returns stdout.
func shellOut(t *testing.T, h *harness, info sandbox.SandboxInfo, line string) string {
	t.Helper()
	out, code := h.exec(info, "/bin/sh", "-c", line)
	if code != 0 {
		t.Fatalf("in sandbox: %s: exit %d: %s", line, code, out)
	}
	return out
}

// stateContains reports whether any regular file under the daemon's state
// directory holds needle: the registry, its WAL, spool and access files.
func stateContains(t *testing.T, state string, needle []byte) bool {
	t.Helper()
	found := false
	err := filepath.WalkDir(state, func(p string, d fs.DirEntry, err error) error {
		if err != nil || found || !d.Type().IsRegular() {
			return nil
		}
		data, rerr := os.ReadFile(p)
		if rerr == nil && bytes.Contains(data, needle) {
			found = true
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return found
}

// TestIntegrationM11FileTransferThroughRelay is the ADR-0016 F1 gate: put
// and get drive the system sftp through the managed alias, the relay and
// the pinned host key while the agent runs; every path rule is enforced
// before a connection; what comes out is treated as untrusted; the daemon
// only ever sees metadata.
func TestIntegrationM11FileTransferThroughRelay(t *testing.T) {
	if _, err := exec.LookPath("sftp"); err != nil {
		t.Skip("sftp is not installed on this host; smith put and get drive the OpenSSH sftp client")
	}
	h := newHarnessWith(t, harnessOptions{interactive: true})
	cli := newTransferCLI(t, h)
	work := t.TempDir()
	marker := "MARKER-" + hex.EncodeToString(func() []byte { b := make([]byte, 8); _, _ = rand.Read(b); return b }())
	envContent := "TOKEN=" + marker + "\n"
	envFile := filepath.Join(work, "secret.env")
	if err := os.WriteFile(envFile, []byte(envContent), 0o644); err != nil {
		t.Fatal(err)
	}

	// Path rules are enforced before any connection: the sandbox does not
	// even exist yet, no managed config is written, no daemon call is made.
	if _, errOut, code := cli.xfer("put", "xfer-demo", envFile, "--dest", "/etc/x"); code != 2 || !strings.Contains(errOut, "outside /workspace and /home/dev") {
		t.Fatalf("put to /etc: exit %d, %s", code, errOut)
	}
	if _, errOut, code := cli.xfer("get", "xfer-demo", "../../etc/passwd", "--out", filepath.Join(work, "never")); code != 2 || !strings.Contains(errOut, "..") {
		t.Fatalf("get with ..: exit %d, %s", code, errOut)
	}
	if _, errOut, code := cli.xfer("put", "xfer-demo", envFile, "--dest", "x", "--via", "control"); code != 2 || !strings.Contains(errOut, "not implemented in F1") {
		t.Fatalf("via control: exit %d, %s", code, errOut)
	}
	if _, err := os.Stat(cli.sshConfig); !os.IsNotExist(err) {
		t.Fatal("the managed ssh_config was written although the input was refused")
	}
	if _, err := os.Stat(filepath.Join(work, "never")); !os.IsNotExist(err) {
		t.Fatal("--out must not be created when the input is refused")
	}

	var created sandbox.SandboxInfo
	h.mustCall(controlapi.MethodSandboxCreate, sandbox.CreateRequest{Name: "xfer-demo", Adapter: "fake"}, &created)
	var started sandbox.SandboxInfo
	h.mustCall(controlapi.MethodSandboxStart, controlapi.StartParams{Name: "xfer-demo"}, &started)
	if started.Access == nil || started.Access.State != "READY" {
		t.Fatalf("access after start = %+v", started.Access)
	}

	// put: the .env flow of ADR-0015 while the agent runs.
	out := cli.mustXfer("put", "xfer-demo", envFile, "--dest", "api/.env")
	if !strings.Contains(out, "put "+envFile+" -> /workspace/api/.env ("+strconv.Itoa(len(envContent))+" bytes") || !strings.Contains(out, "✓ uploaded 1 file to xfer-demo") {
		t.Fatalf("put output = %s", out)
	}
	if got := shellOut(t, h, started, "stat -c '%U:%G %a' /workspace/api/.env && cat /workspace/api/.env"); got != "dev:dev 600\n"+strings.TrimSpace(envContent) {
		t.Fatalf("inside the sandbox: %q", got)
	}
	conf, err := os.ReadFile(cli.sshConfig)
	if err != nil || !strings.Contains(string(conf), "Host smith-xfer-demo") || !strings.Contains(string(conf), "StrictHostKeyChecking yes") {
		t.Fatalf("managed config = %q %v", conf, err)
	}
	// Overwrite needs --force; --mode is applied as given.
	if _, errOut, code := cli.xfer("put", "xfer-demo", envFile, "--dest", "api/.env"); code != 4 || !strings.Contains(errOut, "already exists") {
		t.Fatalf("put over existing: exit %d, %s", code, errOut)
	}
	cli.mustXfer("put", "xfer-demo", envFile, "--dest", "api/.env", "--force", "--mode", "640")
	if got := shellOut(t, h, started, "stat -c '%a' /workspace/api/.env"); got != "640" {
		t.Fatalf("mode after --mode 640 = %q", got)
	}
	// A recursive put: a tree with a link the transfer skips; files 0600,
	// directories 0700, and a name with a space and a quote survives.
	tree := filepath.Join(work, "fixtures")
	for p, c := range map[string]string{"a/one.txt": "1", "two.txt": "22", `it's "quoted".txt`: "3"} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(tree, p)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(tree, p), []byte(c), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink("/etc/passwd", filepath.Join(tree, "leak")); err != nil {
		t.Fatal(err)
	}
	out = cli.mustXfer("put", "xfer-demo", tree, "--dest", "test/fixtures", "--recursive")
	if !strings.Contains(out, "skipped "+filepath.Join(tree, "leak")) || strings.Count(out, "\nput ")+1 != 3 {
		t.Fatalf("recursive put output = %s", out)
	}
	got := shellOut(t, h, started, "cd /workspace/test && find fixtures -printf '%y %m %p\\n' | sort")
	want := strings.Join([]string{"d 700 fixtures", "d 700 fixtures/a", "f 600 fixtures/a/one.txt", `f 600 fixtures/it's "quoted".txt`, "f 600 fixtures/two.txt"}, "\n")
	if got != want {
		t.Fatalf("tree inside the sandbox:\n%s\nwant\n%s", got, want)
	}
	if _, code := h.exec(started, "/usr/bin/test", "-e", "/workspace/test/fixtures/leak"); code == 0 {
		t.Fatal("the local symbolic link must not be uploaded")
	}

	// get: an artifact the agent produced, with a marker that must never
	// show up in the daemon's state.
	report := "<h1>" + marker + "</h1>\n"
	shellOut(t, h, started, "mkdir -p /workspace/build && printf '%s' '"+report+"' > /workspace/build/report.html && chmod 644 /workspace/build/report.html")
	outDir := filepath.Join(work, "from-sandbox")
	out = cli.mustXfer("get", "xfer-demo", "build/report.html", "--out", outDir)
	if !strings.Contains(out, "get /workspace/build/report.html -> "+filepath.Join(outDir, "report.html")) || !strings.Contains(out, "✓ downloaded 1 file from xfer-demo") {
		t.Fatalf("get output = %s", out)
	}
	data, err := os.ReadFile(filepath.Join(outDir, "report.html"))
	if err != nil || string(data) != report {
		t.Fatalf("downloaded = %q %v", data, err)
	}
	if info, _ := os.Stat(filepath.Join(outDir, "report.html")); info.Mode().Perm() != 0o600 {
		t.Fatalf("downloaded mode = %v", info.Mode())
	}
	if info, _ := os.Stat(outDir); info.Mode().Perm() != 0o700 {
		t.Fatalf("--out mode = %v", info.Mode())
	}
	if entries, _ := os.ReadDir(outDir); len(entries) != 1 {
		t.Fatalf("--out holds more than the download: %v", entries)
	}
	if entries, _ := os.ReadDir(work); len(entries) != 3 {
		t.Fatalf("something landed outside --out: %v", entries)
	}

	// A symbolic link inside the sandbox pointing outside the workspace is
	// refused from the parent listing; nothing lands.
	shellOut(t, h, started, "ln -s /etc/passwd /workspace/leak")
	if _, errOut, code := cli.xfer("get", "xfer-demo", "leak", "--out", outDir); code != 8 || !strings.Contains(errOut, "symbolic link") {
		t.Fatalf("get of a link: exit %d, %s", code, errOut)
	}
	if _, err := os.Lstat(filepath.Join(outDir, "leak")); !os.IsNotExist(err) {
		t.Fatal("the link target must not arrive on the host")
	}
	// A tree with a link inside: the link is skipped, modes are private.
	shellOut(t, h, started, "mkdir -p /workspace/tree/a && echo 1 > /workspace/tree/a/one.txt && echo 22 > /workspace/tree/two.txt && ln -s /etc/shadow /workspace/tree/a/lnk && chmod 777 /workspace/tree/a")
	if _, errOut, code := cli.xfer("get", "xfer-demo", "tree", "--out", outDir); code != 2 || !strings.Contains(errOut, "--recursive") {
		t.Fatalf("get of a directory without --recursive: exit %d, %s", code, errOut)
	}
	cli.mustXfer("get", "xfer-demo", "tree", "--out", outDir, "--recursive")
	for p, want := range map[string]string{"tree/a/one.txt": "1\n", "tree/two.txt": "22\n"} {
		data, err := os.ReadFile(filepath.Join(outDir, p))
		if err != nil || string(data) != want {
			t.Fatalf("%s = %q %v", p, data, err)
		}
		if info, _ := os.Stat(filepath.Join(outDir, p)); info.Mode().Perm() != 0o600 {
			t.Fatalf("%s mode = %v", p, info.Mode())
		}
	}
	if info, _ := os.Stat(filepath.Join(outDir, "tree", "a")); info.Mode().Perm() != 0o700 {
		t.Fatalf("directory mode = %v", info.Mode())
	}
	if _, err := os.Lstat(filepath.Join(outDir, "tree", "a", "lnk")); !os.IsNotExist(err) {
		t.Fatal("a link inside the tree must not arrive")
	}
	// The size cap: a known size is refused before the download; a tree
	// that outgrows the cap while downloading is stopped and removed.
	if _, errOut, code := cli.xfer("get", "xfer-demo", "build/report.html", "--out", filepath.Join(work, "capped"), "--max-bytes", "4", "--force"); code != 8 || !strings.Contains(errOut, "--max-bytes") {
		t.Fatalf("cap before download: exit %d, %s", code, errOut)
	}
	shellOut(t, h, started, "mkdir -p /workspace/big && head -c 3000000 /dev/zero > /workspace/big/blob.bin")
	if _, errOut, code := cli.xfer("get", "xfer-demo", "big", "--out", filepath.Join(work, "capped"), "--recursive", "--max-bytes", "1MiB"); code != 8 || !strings.Contains(errOut, "--max-bytes") {
		t.Fatalf("cap during download: exit %d, %s", code, errOut)
	}
	if entries, _ := os.ReadDir(filepath.Join(work, "capped")); len(entries) != 0 {
		t.Fatalf("a refused download left files behind: %v", entries)
	}

	// The registry holds the metadata, never the content.
	inspect, _, code := cli.run("inspect", "xfer-demo")
	if code != 0 || !strings.Contains(inspect, "transfers (last") || !strings.Contains(inspect, "put        /workspace/api/.env") || !strings.Contains(inspect, "get        /workspace/build/report.html") {
		t.Fatalf("inspect = %s", inspect)
	}
	var env struct {
		Data sandbox.SandboxInfo `json:"data"`
	}
	raw, _, code := cli.run("--json", "inspect", "xfer-demo")
	if code != 0 {
		t.Fatalf("json inspect exit %d", code)
	}
	if err := json.Unmarshal([]byte(raw), &env); err != nil {
		t.Fatal(err)
	}
	var sawEnv, sawReport bool
	for _, tr := range env.Data.Transfers {
		switch {
		case tr.RemotePath == "/workspace/api/.env" && tr.Direction == "put":
			if tr.SHA256 == sha256Of([]byte(envContent)) && tr.LocalName == "secret.env" && tr.Transport == "ssh" && tr.Bytes == int64(len(envContent)) {
				sawEnv = true
			}
		case tr.RemotePath == "/workspace/build/report.html" && tr.Direction == "get":
			if tr.SHA256 == sha256Of([]byte(report)) && tr.LocalName == "report.html" {
				sawReport = true
			}
		}
	}
	// Two puts of .env, three files of the fixtures tree, one report, two
	// files of the tree: eight rows, newest first.
	if !sawEnv || !sawReport || len(env.Data.Transfers) != 8 {
		t.Fatalf("recorded transfers = %+v", env.Data.Transfers)
	}
	if stateContains(t, h.state, []byte(marker)) {
		t.Fatal("transfer content reached the daemon's state directory; only metadata may travel the control channel")
	}

	// A stopped sandbox is refused with the F2 note; sftp never runs.
	h.mustCall(controlapi.MethodSandboxStop, controlapi.NameParams{Name: "xfer-demo"}, &sandbox.SandboxInfo{})
	if _, errOut, code := cli.xfer("put", "xfer-demo", envFile, "--dest", "api/.env", "--force"); code != 8 || !strings.Contains(errOut, "smith start xfer-demo") || !strings.Contains(errOut, "later phase") {
		t.Fatalf("put to a stopped sandbox: exit %d, %s", code, errOut)
	}
	if _, errOut, code := cli.xfer("get", "xfer-demo", "build/report.html", "--out", outDir, "--force"); code != 8 || !strings.Contains(errOut, "later phase") {
		t.Fatalf("get from a stopped sandbox: exit %d, %s", code, errOut)
	}

	// Purge removes the records with the sandbox.
	reg, err := store.Open(filepath.Join(h.state, "registry.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = reg.Close() }()
	if rows, err := reg.ListSandboxTransfers(context.Background(), created.Sandbox.ID, 0); err != nil || len(rows) != 8 {
		t.Fatalf("transfer rows before purge = %d %v", len(rows), err)
	}
	var plan sandbox.DestroyResult
	h.mustCall(controlapi.MethodSandboxPurgePlan, controlapi.NameParams{Name: "xfer-demo"}, &plan)
	h.mustCall(controlapi.MethodSandboxDestroy, controlapi.DestroyParams{Name: "xfer-demo", Purge: true, Confirm: plan.SandboxID}, &sandbox.DestroyResult{})
	if rows, err := reg.ListSandboxTransfers(context.Background(), created.Sandbox.ID, 0); err != nil || len(rows) != 0 {
		t.Fatalf("transfer rows after purge = %d %v", len(rows), err)
	}
}
