package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"testing"

	"github.com/darkodemic/smith/internal/backend"
	"github.com/darkodemic/smith/internal/cliout/ui"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/sandbox"
	"github.com/darkodemic/smith/internal/store"
	"github.com/darkodemic/smith/internal/transfer"
)

// fakeSFTP stands in for the sftp process: it keeps an in-memory sandbox
// filesystem, answers `ls -lan` the way sftp prints it in the C locale,
// applies mkdir/put/chmod, and writes files for get exactly as sftp would
// (following a symbolic link on a plain get, skipping links on -R).
type fakeSFTP struct {
	mu      sync.Mutex
	files   map[string]string // remote path -> content
	dirs    map[string]bool
	links   map[string]string // remote path -> target
	modes   map[string]string // remote path -> last chmod
	argv    [][]string
	batches []string
	// afterGet runs after a get wrote its local target, to plant something
	// the sanitizer must catch.
	afterGet func(local string)
	// failTransfer makes the next batch that moves bytes fail the way the
	// real runner reports it; preflights keep working.
	failTransfer bool
}

func newFakeSFTP() *fakeSFTP {
	return &fakeSFTP{files: map[string]string{}, dirs: map[string]bool{"/": true, "/workspace": true, "/home": true, "/home/dev": true}, links: map[string]string{}, modes: map[string]string{}}
}

func (f *fakeSFTP) addFile(p, content string) {
	f.files[p] = content
	for _, d := range transfer.Ancestors(p) {
		f.dirs[d] = true
	}
}

func (f *fakeSFTP) run(_ context.Context, argv []string, batch string, _ sftpLimits) ([]byte, []byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.argv = append(f.argv, argv)
	f.batches = append(f.batches, batch)
	if f.failTransfer && (strings.Contains(batch, "\nput ") || strings.HasPrefix(batch, "put ") || strings.Contains(batch, "get ")) {
		f.failTransfer = false
		stderr := "remote open \"/workspace/fails.env\": Permission denied\n"
		return nil, []byte(stderr), ops.Wrap(ops.CategoryBackend, errors.New("exit status 1"), "sftp failed: "+tail(stderr, 6))
	}
	var out strings.Builder
	for _, line := range strings.Split(strings.TrimSpace(batch), "\n") {
		if line == "" {
			continue
		}
		verb, rest, _ := strings.Cut(strings.TrimPrefix(line, "-"), " ")
		args := splitQuoted(rest)
		switch verb {
		case "ls":
			dir := args[len(args)-1]
			fmt.Fprintf(&out, "sftp> %s\n", line)
			if !f.dirs[dir] {
				continue
			}
			fmt.Fprintf(&out, "drwxr-xr-x    ? 1000     1000          200 Sep  9 12:27 %s\n", path.Join(dir, "."))
			for _, e := range f.entriesOf(dir) {
				fmt.Fprintln(&out, e)
			}
		case "mkdir":
			f.dirs[args[0]] = true
		case "put":
			data, err := os.ReadFile(args[0])
			if err != nil {
				return []byte(out.String()), []byte(err.Error()), errors.New("put failed")
			}
			if !f.dirs[path.Dir(args[1])] {
				return []byte(out.String()), []byte("dest open: No such file or directory"), errors.New("put failed")
			}
			f.files[args[1]] = string(data)
		case "chmod":
			f.modes[args[1]] = args[0]
		case "get":
			recursive := args[0] == "-R"
			if recursive {
				args = args[1:]
			}
			if err := f.get(args[0], args[1], recursive); err != nil {
				return []byte(out.String()), []byte(err.Error()), errors.New("get failed")
			}
			if f.afterGet != nil {
				f.afterGet(args[1])
			}
		default:
			return []byte(out.String()), []byte("unknown command " + verb), errors.New("bad batch")
		}
	}
	return []byte(out.String()), nil, nil
}

func (f *fakeSFTP) entriesOf(dir string) []string {
	var lines []string
	add := func(mode string, size int, name string) {
		lines = append(lines, fmt.Sprintf("%s    ? 1000     1000     %8d Sep  9 12:27 %s", mode, size, path.Join(dir, name)))
	}
	for p, c := range f.files {
		if path.Dir(p) == dir {
			add("-rw-r--r--", len(c), path.Base(p))
		}
	}
	for p := range f.dirs {
		if p != "/" && path.Dir(p) == dir {
			add("drwxr-xr-x", 4096, path.Base(p))
		}
	}
	for p, t := range f.links {
		if path.Dir(p) == dir {
			add("lrwxrwxrwx", len(t), path.Base(p))
		}
	}
	sort.Strings(lines)
	return lines
}

func (f *fakeSFTP) get(remote, local string, recursive bool) error {
	if t, ok := f.links[remote]; ok {
		// A plain get follows the link, like sftp does.
		content := f.files[t]
		if content == "" {
			content = "LEAKED CONTENT OF " + t
		}
		return os.WriteFile(local, []byte(content), 0o644)
	}
	if c, ok := f.files[remote]; ok {
		return os.WriteFile(local, []byte(c), 0o644)
	}
	if !f.dirs[remote] {
		return fmt.Errorf("File %q not found.", remote)
	}
	if !recursive {
		return fmt.Errorf("Cannot download non-regular file: %s", remote)
	}
	if err := os.MkdirAll(local, 0o755); err != nil {
		return err
	}
	for p := range f.dirs {
		if strings.HasPrefix(p, remote+"/") {
			if err := os.MkdirAll(filepath.Join(local, strings.TrimPrefix(p, remote+"/")), 0o755); err != nil {
				return err
			}
		}
	}
	for p, c := range f.files {
		if strings.HasPrefix(p, remote+"/") {
			if err := os.WriteFile(filepath.Join(local, strings.TrimPrefix(p, remote+"/")), []byte(c), 0o644); err != nil {
				return err
			}
		}
	}
	// Links inside a tree are skipped by sftp -R.
	return nil
}

// splitQuoted reads the double-quoted arguments of one batch line.
func splitQuoted(s string) []string {
	var out []string
	rest := s
	for {
		rest = strings.TrimLeft(rest, " ")
		if rest == "" {
			return out
		}
		if rest[0] != '"' {
			word, r, _ := strings.Cut(rest, " ")
			out = append(out, word)
			rest = r
			continue
		}
		var b strings.Builder
		i := 1
		for ; i < len(rest); i++ {
			if rest[i] == '\\' && i+1 < len(rest) && rest[i+1] == '"' {
				b.WriteByte('"')
				i++
				continue
			}
			if rest[i] == '"' {
				break
			}
			b.WriteByte(rest[i])
		}
		out = append(out, b.String())
		rest = rest[min(i+1, len(rest)):]
	}
}

// transferHarness is a cliHarness with a running interactive sandbox, a
// device key and a fake sftp.
type transferHarness struct {
	*cliHarness
	sftp *fakeSFTP
	work string
}

func newTransferHarness(t *testing.T) *transferHarness {
	t.Helper()
	h := newCLIHarness(t)
	sshDir := filepath.Join(h.home, ".ssh")
	pub := writeDeviceKey(t, sshDir, "id_ed25519_smith")
	h.mustRun("create", "demo", "--agent", "fake")
	h.mustRun("access", "key", "add", "laptop", pub, "--all-sandboxes")
	h.mustRun("start", "demo", "--no-agent")
	return &transferHarness{cliHarness: h, sftp: newFakeSFTP(), work: t.TempDir()}
}

// run executes the CLI with the fake sftp injected.
func (h *transferHarness) run(args ...string) (string, string, int) {
	h.t.Helper()
	var out, errOut bytes.Buffer
	app := newApp(&out, &errOut)
	app.sftpFn = h.sftp.run
	root := app.rootCommand()
	root.SetArgs(append([]string{"--config", h.configPath}, args...))
	code := 0
	if err := root.Execute(); err != nil {
		code = ops.Coerce(err).Category.ExitCode()
		errOut.WriteString(err.Error())
	}
	return out.String(), errOut.String(), code
}

func (h *transferHarness) mustRun(args ...string) string {
	h.t.Helper()
	out, errOut, code := h.run(args...)
	if code != 0 {
		h.t.Fatalf("smith %s: exit %d\nstdout: %s\nstderr: %s", strings.Join(args, " "), code, out, errOut)
	}
	return out
}

// mustRunAll returns stdout followed by stderr, the way the operator sees
// them.
func (h *transferHarness) mustRunAll(args ...string) string {
	h.t.Helper()
	out, errOut, code := h.run(args...)
	if code != 0 {
		h.t.Fatalf("smith %s: exit %d\nstdout: %s\nstderr: %s", strings.Join(args, " "), code, out, errOut)
	}
	return out + errOut
}

func (h *transferHarness) local(name, content string) string {
	h.t.Helper()
	p := filepath.Join(h.work, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		h.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		h.t.Fatal(err)
	}
	return p
}

func (h *transferHarness) lastBatch() string {
	h.t.Helper()
	if len(h.sftp.batches) == 0 {
		h.t.Fatal("no sftp batch ran")
	}
	return h.sftp.batches[len(h.sftp.batches)-1]
}

func (h *transferHarness) inspectTransfers() []*store.SandboxTransfer {
	h.t.Helper()
	var info sandbox.SandboxInfo
	h.runJSON(&info, "inspect", "demo")
	return info.Transfers
}

func sha256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func TestTransferInputIsRefusedBeforeAnyConnection(t *testing.T) {
	h := newTransferHarness(t)
	f := h.local("secret.env", "TOKEN=1")
	dir := filepath.Join(h.work, "tree")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name string
		args []string
		code int
		want string
	}{
		{"put outside roots", []string{"put", "demo", f, "--dest", "/etc/x"}, 2, "outside /workspace and /home/dev"},
		{"put dotdot", []string{"put", "demo", f, "--dest", "../x"}, 2, ".."},
		{"put via control", []string{"put", "demo", f, "--dest", "x", "--via", "control"}, 2, "not implemented in F1"},
		{"put via nonsense", []string{"put", "demo", f, "--dest", "x", "--via", "carrier-pigeon"}, 2, "--via must be"},
		{"put without dest", []string{"put", "demo", f}, 2, "--dest is required"},
		{"put bad mode", []string{"put", "demo", f, "--dest", "x", "--mode", "4755"}, 2, "--mode"},
		{"put dir without recursive", []string{"put", "demo", dir, "--dest", "x"}, 2, "--recursive"},
		{"put missing local", []string{"put", "demo", filepath.Join(h.work, "nope"), "--dest", "x"}, 3, "not found"},
		{"put glob name", []string{"put", "demo", f, "--dest", "a*b"}, 2, "cannot carry"},
		{"get outside roots", []string{"get", "demo", "/etc/passwd", "--out", filepath.Join(h.work, "out")}, 2, "outside /workspace and /home/dev"},
		{"get dotdot", []string{"get", "demo", "/workspace/../etc/passwd", "--out", filepath.Join(h.work, "out")}, 2, ".."},
		{"get root", []string{"get", "demo", "/workspace", "--out", filepath.Join(h.work, "out"), "--recursive"}, 2, "root directory"},
		{"get without out", []string{"get", "demo", "x"}, 2, "--out is required"},
		{"get bad cap", []string{"get", "demo", "x", "--out", filepath.Join(h.work, "out"), "--max-bytes", "lots"}, 2, "--max-bytes"},
		{"get via control", []string{"get", "demo", "x", "--out", filepath.Join(h.work, "out"), "--via", "control"}, 2, "not implemented in F1"},
		{"get same basename twice", []string{"get", "demo", "a/report", "b/report", "--out", filepath.Join(h.work, "out")}, 2, "same local name"},
		{"get out is a file", []string{"get", "demo", "x", "--out", f}, 2, "not a directory"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, errOut, code := h.run(tc.args...)
			if code != tc.code || !strings.Contains(errOut, tc.want) {
				t.Fatalf("exit %d (want %d), stderr %q (want %q)", code, tc.code, errOut, tc.want)
			}
		})
	}
	if len(h.sftp.batches) != 0 {
		t.Fatalf("sftp ran for invalid input: %v", h.sftp.batches)
	}
	if _, err := os.Stat(filepath.Join(h.home, ".ssh", "smith.conf")); !os.IsNotExist(err) {
		t.Fatal("the managed ssh_config was written although no transfer got past validation")
	}
}

func TestPutUploadsThroughTheAliasAndRecordsMetadata(t *testing.T) {
	h := newTransferHarness(t)
	env := h.local("secret.env", "TOKEN=1\n")

	out := h.mustRunAll("put", "demo", env, "--dest", "api/.env")
	if !strings.Contains(out, "put "+env+" -> /workspace/api/.env (8 bytes, sha256 "+sha256Hex("TOKEN=1\n")[:16]) || !strings.Contains(out, "✓ uploaded 1 file to demo (8 B, via ssh)") {
		t.Fatalf("output = %s", out)
	}
	if len(h.sftp.batches) != 2 {
		t.Fatalf("batches = %d: %v", len(h.sftp.batches), h.sftp.batches)
	}
	conf := filepath.Join(h.home, ".ssh", "smith.conf")
	for _, argv := range h.sftp.argv {
		if got := strings.Join(argv[1:], " "); got != "-F "+conf+" -b - -- smith-demo" || filepath.Base(argv[0]) != "sftp" {
			t.Fatalf("argv = %v", argv)
		}
	}
	// The root is listed too, so that a link at /workspace/api is seen.
	if pre := h.sftp.batches[0]; pre != "-ls -lan \"/workspace\"\n-ls -lan \"/workspace/api\"\n-ls -lan \"/workspace/api/.env\"\n" {
		t.Fatalf("preflight = %q", pre)
	}
	if got := h.sftp.batches[1]; got != "-mkdir \"/workspace/api\"\nput \""+env+"\" \"/workspace/api/.env\"\nchmod 600 \"/workspace/api/.env\"\n" {
		t.Fatalf("transfer batch = %q", got)
	}
	if h.sftp.files["/workspace/api/.env"] != "TOKEN=1\n" || h.sftp.modes["/workspace/api/.env"] != "600" {
		t.Fatalf("remote state = %+v %+v", h.sftp.files, h.sftp.modes)
	}
	// The managed config carries the alias with the pinned host key, exactly
	// as for `smith ssh`.
	if data, err := os.ReadFile(conf); err != nil || !strings.Contains(string(data), "Host smith-demo") || !strings.Contains(string(data), "StrictHostKeyChecking yes") {
		t.Fatalf("managed config = %q %v", data, err)
	}
	tr := h.inspectTransfers()
	if len(tr) != 1 || tr[0].Direction != "put" || tr[0].RemotePath != "/workspace/api/.env" || tr[0].LocalName != "secret.env" || tr[0].Bytes != 8 || tr[0].SHA256 != sha256Hex("TOKEN=1\n") || tr[0].Transport != "ssh" {
		t.Fatalf("recorded = %+v", tr)
	}
	text := h.cliHarness.mustRun("inspect", "demo")
	if !strings.Contains(text, "transfers (last 1, newest first)") || !strings.Contains(text, "put        /workspace/api/.env") || !strings.Contains(text, "secret.env") {
		t.Fatalf("inspect = %s", text)
	}

	// The same target again is a conflict without --force and an overwrite
	// with it; a different --mode is applied as given.
	h.local("secret.env", "TOKEN=2\n")
	if _, errOut, code := h.run("put", "demo", env, "--dest", "api/.env"); code != 4 || !strings.Contains(errOut, "already exists") {
		t.Fatalf("overwrite without --force: %d %s", code, errOut)
	}
	h.mustRun("put", "demo", env, "--dest", "api/.env", "--force", "--mode", "640")
	if h.sftp.files["/workspace/api/.env"] != "TOKEN=2\n" || h.sftp.modes["/workspace/api/.env"] != "640" {
		t.Fatalf("remote after force = %+v %+v", h.sftp.files, h.sftp.modes)
	}
	// An existing directory at --dest means "inside", as it does for sftp.
	h.mustRun("put", "demo", env, "--dest", "api")
	if h.sftp.files["/workspace/api/secret.env"] != "TOKEN=2\n" {
		t.Fatalf("put into existing dir: %+v", h.sftp.files)
	}
	// A symbolic link at the target is refused before anything is written.
	h.sftp.links["/workspace/planted"] = "/home/dev/.ssh/authorized_keys"
	before := len(h.sftp.batches)
	if _, errOut, code := h.run("put", "demo", env, "--dest", "planted", "--force"); code != 8 || !strings.Contains(errOut, "symbolic link") {
		t.Fatalf("put onto a link: %d %s", code, errOut)
	}
	if len(h.sftp.batches) != before+1 {
		t.Fatal("only the preflight may run when the target is a link")
	}
	// Absolute paths under /home/dev work; the home root itself is a
	// directory target.
	h.mustRun("put", "demo", env, "--dest", "/home/dev/.npmrc")
	h.mustRun("put", "demo", env, "--dest", "/home/dev")
	if _, ok := h.sftp.files["/home/dev/.npmrc"]; !ok {
		t.Fatalf("home put missing: %+v", h.sftp.files)
	}
	if _, ok := h.sftp.files["/home/dev/secret.env"]; !ok {
		t.Fatalf("home root put missing: %+v", h.sftp.files)
	}
	if got := len(h.inspectTransfers()); got != 5 {
		t.Fatalf("records = %d", got)
	}
}

func TestPutRecursiveAndMultipleSources(t *testing.T) {
	h := newTransferHarness(t)
	h.local("fixtures/a/one.txt", "1")
	h.local("fixtures/two.txt", "22")
	h.local("fixtures/it's here.txt", "3")
	if err := os.Symlink("/etc/passwd", filepath.Join(h.work, "fixtures", "leak")); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(h.work, "fixtures")
	out, errOut, code := h.run("put", "demo", dir, "--dest", "test/fixtures", "--recursive")
	if code != 0 {
		t.Fatalf("put: %d %s", code, errOut)
	}
	want := []string{
		`-mkdir "/workspace/test"`,
		`-mkdir "/workspace/test/fixtures"`,
		`chmod 700 "/workspace/test/fixtures"`,
		`-mkdir "/workspace/test/fixtures/a"`,
		`chmod 700 "/workspace/test/fixtures/a"`,
		`put "` + filepath.Join(dir, "a", "one.txt") + `" "/workspace/test/fixtures/a/one.txt"`,
		`chmod 600 "/workspace/test/fixtures/a/one.txt"`,
		`put "` + filepath.Join(dir, "it's here.txt") + `" "/workspace/test/fixtures/it's here.txt"`,
		`chmod 600 "/workspace/test/fixtures/it's here.txt"`,
		`put "` + filepath.Join(dir, "two.txt") + `" "/workspace/test/fixtures/two.txt"`,
		`chmod 600 "/workspace/test/fixtures/two.txt"`,
	}
	if got := h.lastBatch(); got != strings.Join(want, "\n")+"\n" {
		t.Fatalf("batch =\n%s\nwant\n%s", got, strings.Join(want, "\n"))
	}
	if !strings.Contains(errOut, "! skipped "+filepath.Join(dir, "leak")) || strings.Count(out, "\nput ") != 2 || !strings.HasPrefix(out, "put ") ||
		!strings.Contains(errOut, "✓ uploaded 3 files to demo") {
		t.Fatalf("output = %s", out)
	}
	if got := len(h.inspectTransfers()); got != 3 {
		t.Fatalf("records = %d", got)
	}
	// Into an existing directory: merge only with --force.
	if _, errOut, code := h.run("put", "demo", dir, "--dest", "test/fixtures", "--recursive"); code != 4 || !strings.Contains(errOut, "--force to merge") {
		t.Fatalf("merge without force: %d %s", code, errOut)
	}
	h.mustRun("put", "demo", dir, "--dest", "test/fixtures", "--recursive", "--force")
	// Several sources make --dest a directory; a trailing slash does too.
	one := h.local("one.env", "1")
	two := h.local("two.env", "2")
	h.mustRun("put", "demo", one, two, "--dest", "cfg")
	if h.sftp.files["/workspace/cfg/one.env"] != "1" || h.sftp.files["/workspace/cfg/two.env"] != "2" {
		t.Fatalf("multi put: %+v", h.sftp.files)
	}
	h.mustRun("put", "demo", one, "--dest", "slash/")
	if h.sftp.files["/workspace/slash/one.env"] != "1" {
		t.Fatalf("trailing slash put: %+v", h.sftp.files)
	}
	if _, errOut, code := h.run("put", "demo", one, filepath.Join(h.work, "fixtures", "a", "one.txt"), h.local("dup/one.env", "x"), "--dest", "cfg"); code != 2 || !strings.Contains(errOut, "same name") {
		t.Fatalf("duplicate base names: %d %s", code, errOut)
	}
	// A failing sftp reports the tail of its stderr and records nothing.
	h.sftp.failTransfer = true
	before := len(h.inspectTransfers())
	if _, errOut, code := h.run("put", "demo", one, "--dest", "fails.env"); code != 9 || !strings.Contains(errOut, "Permission denied") || !strings.Contains(errOut, "nothing was recorded") {
		t.Fatalf("sftp failure: %d %s", code, errOut)
	}
	if got := len(h.inspectTransfers()); got != before {
		t.Fatal("a failed transfer must not be recorded")
	}
}

// Review finding E11: the SFTP server follows a link on the path, so a put
// under a linked directory would write wherever the link points, and a get
// would read through it; both are refused before anything moves.
func TestTransfersRefuseALinkedAncestor(t *testing.T) {
	h := newTransferHarness(t)
	h.sftp.links["/workspace/api"] = "/home/dev/.smith/claude"
	h.sftp.addFile("/workspace/api/settings.json", "{}")
	one := h.local("settings.json", "{\"x\":1}")
	if _, errOut, code := h.run("put", "demo", one, "--dest", "api/settings.json"); code != 8 || !strings.Contains(errOut, "/workspace/api is a symbolic link") {
		t.Fatalf("put under a linked directory: %d %s", code, errOut)
	}
	if len(h.sftp.batches) != 1 {
		t.Fatalf("nothing but the preflight may run: %v", h.sftp.batches)
	}
	if _, errOut, code := h.run("get", "demo", "api/settings.json", "--out", filepath.Join(h.work, "out")); code != 8 || !strings.Contains(errOut, "/workspace/api is a symbolic link") {
		t.Fatalf("get through a linked directory: %d %s", code, errOut)
	}
}

// Review finding E11, inside a merged tree: a link below the destination
// directory is seen and refused before anything is written.
func TestPutRefusesALinkInsideTheMergedTree(t *testing.T) {
	h := newTransferHarness(t)
	h.sftp.dirs["/workspace/tree"] = true
	h.sftp.links["/workspace/tree/a"] = "/home/dev/.smith"
	h.sftp.dirs["/workspace/tree/b"] = true
	h.sftp.links["/workspace/tree/b/note.txt"] = "/home/dev/.smith/claude/.credentials.json"
	one := h.local("tree/a/x.txt", "1")
	h.local("tree/b/note.txt", "2")
	dir := filepath.Dir(filepath.Dir(one))
	if _, errOut, code := h.run("put", "demo", dir, "--dest", "tree", "--force", "--recursive"); code != 8 || !strings.Contains(errOut, "/workspace/tree/a is a symbolic link") {
		t.Fatalf("put over a linked subdirectory: %d %s", code, errOut)
	}
	if len(h.sftp.batches) != 1 {
		t.Fatalf("nothing but the preflight may run: %v", h.sftp.batches)
	}
	delete(h.sftp.links, "/workspace/tree/a")
	if _, errOut, code := h.run("put", "demo", dir, "--dest", "tree", "--force", "--recursive"); code != 8 || !strings.Contains(errOut, "/workspace/tree/b/note.txt is a symbolic link") {
		t.Fatalf("put over a linked file in the tree: %d %s", code, errOut)
	}
}

func TestGetDownloadsChecksAndRecords(t *testing.T) {
	h := newTransferHarness(t)
	h.sftp.addFile("/workspace/build/report.html", "<h1>ok</h1>")
	h.sftp.addFile("/workspace/build/notes.txt", "n")
	h.sftp.links["/workspace/leak"] = "/etc/passwd"
	h.sftp.addFile("/workspace/tree/a/one.txt", "1")
	h.sftp.addFile("/workspace/tree/two.txt", "22")
	h.sftp.links["/workspace/tree/a/lnk"] = "/etc/shadow"
	out := filepath.Join(h.work, "from-sandbox")

	got := h.mustRunAll("get", "demo", "build/report.html", "--out", out)
	if !strings.Contains(got, "get /workspace/build/report.html -> "+filepath.Join(out, "report.html")+" (11 bytes") || !strings.Contains(got, "✓ downloaded 1 file from demo (11 B, via ssh)") {
		t.Fatalf("output = %s", got)
	}
	if pre := h.sftp.batches[0]; pre != "-ls -lan \"/workspace\"\n-ls -lan \"/workspace/build\"\n" {
		t.Fatalf("preflight = %q", pre)
	}
	if !strings.HasPrefix(h.sftp.batches[1], `get "/workspace/build/report.html" "`+out+`/.smith-get-`) {
		t.Fatalf("transfer batch = %q", h.sftp.batches[1])
	}
	data, err := os.ReadFile(filepath.Join(out, "report.html"))
	if err != nil || string(data) != "<h1>ok</h1>" {
		t.Fatalf("downloaded = %q %v", data, err)
	}
	info, _ := os.Stat(filepath.Join(out, "report.html"))
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("mode = %v", info.Mode())
	}
	if oi, _ := os.Stat(out); oi.Mode().Perm() != 0o700 {
		t.Fatalf("out mode = %v", oi.Mode())
	}
	entries, _ := os.ReadDir(out)
	if len(entries) != 1 {
		t.Fatalf("staging left behind: %v", entries)
	}
	tr := h.inspectTransfers()
	if len(tr) != 1 || tr[0].Direction != "get" || tr[0].RemotePath != "/workspace/build/report.html" || tr[0].LocalName != "report.html" || tr[0].SHA256 != sha256Hex("<h1>ok</h1>") {
		t.Fatalf("recorded = %+v", tr)
	}

	// A symbolic link in the sandbox is refused from the parent listing,
	// before the download; nothing lands locally.
	before := len(h.sftp.batches)
	if _, errOut, code := h.run("get", "demo", "leak", "--out", out); code != 8 || !strings.Contains(errOut, "symbolic link") {
		t.Fatalf("link get: %d %s", code, errOut)
	}
	if len(h.sftp.batches) != before+1 {
		t.Fatal("only the preflight may run for a link")
	}
	if _, err := os.Lstat(filepath.Join(out, "leak")); !os.IsNotExist(err) {
		t.Fatal("link content must not land")
	}
	// Missing paths and directories without --recursive are refused.
	if _, errOut, code := h.run("get", "demo", "build/missing.txt", "--out", out); code != 3 || !strings.Contains(errOut, "does not exist") {
		t.Fatalf("missing get: %d %s", code, errOut)
	}
	if _, errOut, code := h.run("get", "demo", "tree", "--out", out); code != 2 || !strings.Contains(errOut, "--recursive") {
		t.Fatalf("dir get: %d %s", code, errOut)
	}
	// Existing local file: conflict without --force, replaced with it.
	if _, errOut, code := h.run("get", "demo", "build/report.html", "--out", out); code != 4 || !strings.Contains(errOut, "already exists") {
		t.Fatalf("overwrite: %d %s", code, errOut)
	}
	h.sftp.files["/workspace/build/report.html"] = "<h1>v2</h1>"
	h.mustRun("get", "demo", "build/report.html", "--out", out, "--force")
	if data, _ := os.ReadFile(filepath.Join(out, "report.html")); string(data) != "<h1>v2</h1>" {
		t.Fatalf("after force = %q", data)
	}
	// Several paths at once share one preflight and one transfer.
	before = len(h.sftp.batches)
	h.mustRun("get", "demo", "build/notes.txt", "tree", "--out", out, "--recursive")
	if len(h.sftp.batches) != before+2 {
		t.Fatalf("batches = %v", h.sftp.batches[before:])
	}
	if !strings.Contains(h.lastBatch(), `get -R "/workspace/tree" "`) || !strings.Contains(h.lastBatch(), `get "/workspace/build/notes.txt" "`) {
		t.Fatalf("batch = %q", h.lastBatch())
	}
	for p, want := range map[string]string{"notes.txt": "n", "tree/a/one.txt": "1", "tree/two.txt": "22"} {
		data, err := os.ReadFile(filepath.Join(out, p))
		if err != nil || string(data) != want {
			t.Fatalf("%s = %q %v", p, data, err)
		}
		if fi, _ := os.Stat(filepath.Join(out, p)); fi.Mode().Perm() != 0o600 {
			t.Fatalf("%s mode = %v", p, fi.Mode())
		}
	}
	if fi, _ := os.Stat(filepath.Join(out, "tree", "a")); fi.Mode().Perm() != 0o700 {
		t.Fatalf("dir mode = %v", fi.Mode())
	}
	if _, err := os.Lstat(filepath.Join(out, "tree", "a", "lnk")); !os.IsNotExist(err) {
		t.Fatal("links inside a tree must not arrive")
	}
	if got := len(h.inspectTransfers()); got != 5 {
		t.Fatalf("records = %d", got)
	}
	// Something that planted a link into the staging area is removed and
	// reported; nothing outside --out is touched.
	victim := h.local("victim", "keep")
	h.sftp.afterGet = func(local string) {
		_ = os.Symlink(victim, filepath.Join(local, "escape"))
		_ = os.Symlink("two.txt", filepath.Join(local, "inside"))
	}
	got = h.mustRunAll("get", "demo", "tree", "--out", filepath.Join(out, "second"), "--recursive")
	h.sftp.afterGet = nil
	if strings.Count(got, "! removed ") != 2 || !strings.Contains(got, "escape") {
		t.Fatalf("output = %s", got)
	}
	for _, name := range []string{"escape", "inside"} {
		if _, err := os.Lstat(filepath.Join(out, "second", "tree", name)); !os.IsNotExist(err) {
			t.Fatalf("%s must be removed", name)
		}
	}
	if data, _ := os.ReadFile(victim); string(data) != "keep" {
		t.Fatal("a file outside --out changed")
	}
	// JSON carries the full digests.
	var report transferReport
	h.sftp.files["/workspace/build/json.txt"] = "j"
	var outBuf, errBuf bytes.Buffer
	app := newApp(&outBuf, &errBuf)
	app.sftpFn = h.sftp.run
	root := app.rootCommand()
	root.SetArgs([]string{"--config", h.configPath, "--json", "get", "demo", "build/json.txt", "--out", filepath.Join(out, "json")})
	if err := root.Execute(); err != nil {
		t.Fatal(err)
	}
	decodeJSONData(t, outBuf.Bytes(), &report)
	if report.Direction != "get" || report.Transport != "ssh" || len(report.Items) != 1 || report.Items[0].SHA256 != sha256Hex("j") || report.Recorded != 1 {
		t.Fatalf("json report = %+v", report)
	}
}

func decodeJSONData(t *testing.T, data []byte, v any) {
	t.Helper()
	var env struct {
		Data jsonRaw `json:"data"`
	}
	if err := jsonUnmarshal(data, &env); err != nil {
		t.Fatalf("json %q: %v", data, err)
	}
	if err := jsonUnmarshal(env.Data, v); err != nil {
		t.Fatalf("data %s: %v", env.Data, err)
	}
}

func TestGetEnforcesTheSizeCap(t *testing.T) {
	h := newTransferHarness(t)
	h.sftp.addFile("/workspace/big.bin", strings.Repeat("x", 100))
	h.sftp.addFile("/workspace/tree/a.bin", strings.Repeat("a", 60))
	h.sftp.addFile("/workspace/tree/b.bin", strings.Repeat("b", 60))
	out := filepath.Join(h.work, "out")
	// A known file size is refused before the download.
	before := len(h.sftp.batches)
	if _, errOut, code := h.run("get", "demo", "big.bin", "--out", out, "--max-bytes", "50"); code != 8 || !strings.Contains(errOut, "--max-bytes") {
		t.Fatalf("cap before download: %d %s", code, errOut)
	}
	if len(h.sftp.batches) != before+1 {
		t.Fatal("only the preflight may run when the size is known to exceed the cap")
	}
	// A tree's size is only known afterwards; the post-download check
	// refuses and leaves nothing behind.
	if _, errOut, code := h.run("get", "demo", "tree", "--out", out, "--recursive", "--max-bytes", "100"); code != 8 || !strings.Contains(errOut, "--max-bytes") {
		t.Fatalf("cap after download: %d %s", code, errOut)
	}
	entries, _ := os.ReadDir(out)
	if len(entries) != 0 {
		t.Fatalf("out must be empty after a refused download: %v", entries)
	}
	if got := len(h.inspectTransfers()); got != 0 {
		t.Fatalf("records = %d", got)
	}
	h.mustRun("get", "demo", "tree", "--out", out, "--recursive", "--max-bytes", "1KiB")
	if got := len(h.inspectTransfers()); got != 2 {
		t.Fatalf("records = %d", got)
	}
}

func TestTransferPreconditionsNameTheRemedy(t *testing.T) {
	h := newTransferHarness(t)
	env := h.local("x.env", "x")
	out := filepath.Join(h.work, "out")
	h.cliHarness.mustRun("create", "hl", "--agent", "fake", "--profile", string(backend.ProfileHeadless))
	h.cliHarness.mustRun("start", "hl", "--no-agent")
	if _, errOut, code := h.run("put", "hl", env, "--dest", "x"); code != 3 || !strings.Contains(errOut, "no SSH endpoint") || !strings.Contains(errOut, "container-interactive") {
		t.Fatalf("headless: %d %s", code, errOut)
	}
	if _, errOut, code := h.run("get", "nope", "x", "--out", out); code != 3 || !strings.Contains(errOut, "no sandbox named nope") {
		t.Fatalf("unknown: %d %s", code, errOut)
	}
	h.cliHarness.mustRun("stop", "demo")
	if _, errOut, code := h.run("put", "demo", env, "--dest", "x"); code != 8 || !strings.Contains(errOut, "smith start demo") || !strings.Contains(errOut, "later phase") {
		t.Fatalf("stopped put: %d %s", code, errOut)
	}
	if _, errOut, code := h.run("get", "demo", "x", "--out", out); code != 8 || !strings.Contains(errOut, "later phase") {
		t.Fatalf("stopped get: %d %s", code, errOut)
	}
	if len(h.sftp.batches) != 0 {
		t.Fatal("sftp must not run against a stopped sandbox")
	}
	// Without a device key the transfer explains how to create one, like ssh.
	if err := os.Remove(filepath.Join(h.home, ".ssh", "id_ed25519_smith")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(h.home, ".ssh", "id_ed25519_smith.pub")); err != nil {
		t.Fatal(err)
	}
	if _, errOut, code := h.run("put", "demo", env, "--dest", "x"); code != 8 || !strings.Contains(errOut, "device key") {
		t.Fatalf("no key: %d %s", code, errOut)
	}
}

func TestRecordFailureIsReportedAfterTheTransfer(t *testing.T) {
	h := newTransferHarness(t)
	env := h.local("x.env", "x")
	// Record through a daemon that refuses: the sandbox is gone between the
	// transfer and the record. The fake sftp does not care, so drive the
	// record path directly.
	var out, errOut bytes.Buffer
	app := newApp(&out, &errOut)
	app.configPath = h.configPath
	report := &transferReport{Sandbox: "ghost", Direction: "put", Transport: "ssh", Items: []transferItem{{LocalPath: env, RemotePath: "/workspace/x.env", Bytes: 1, SHA256: sha256Hex("x")}}}
	err := app.finishTransfer(context.Background(), report)
	if ops.CategoryOf(err) != ops.CategoryNotFound || !strings.Contains(err.Error(), "were transferred via ssh but the daemon did not record") {
		t.Fatalf("record failure = %v", err)
	}
	if !strings.Contains(out.String(), "put "+env+" -> /workspace/x.env") || strings.Contains(errOut.String(), "uploaded") {
		t.Fatalf("output = %s", out.String())
	}
	// The daemon re-validates every item.
	bad := &transferReport{Sandbox: "demo", Direction: "put", Transport: "ssh", Items: []transferItem{{LocalPath: env, RemotePath: "/etc/x", Bytes: 1, SHA256: sha256Hex("x")}}}
	if err := app.recordTransfer(context.Background(), bad); ops.CategoryOf(err) != ops.CategoryInvalidInput {
		t.Fatalf("bad remote path accepted by the daemon: %v", err)
	}
	bad.Items[0] = transferItem{LocalPath: env, RemotePath: "/workspace/x", Bytes: 1, SHA256: "nothex"}
	if err := app.recordTransfer(context.Background(), bad); ops.CategoryOf(err) != ops.CategoryInvalidInput {
		t.Fatalf("bad digest accepted by the daemon: %v", err)
	}
	bad.Items[0] = transferItem{LocalPath: "/", RemotePath: "/workspace/x", Bytes: 1, SHA256: sha256Hex("x")}
	if err := app.recordTransfer(context.Background(), bad); ops.CategoryOf(err) != ops.CategoryInvalidInput {
		t.Fatalf("bad local name accepted by the daemon: %v", err)
	}
	bad.Direction = "sideways"
	bad.Items[0] = transferItem{LocalPath: env, RemotePath: "/workspace/x", Bytes: 1, SHA256: sha256Hex("x")}
	if err := app.recordTransfer(context.Background(), bad); ops.CategoryOf(err) != ops.CategoryInvalidInput {
		t.Fatalf("bad direction accepted by the daemon: %v", err)
	}
}

func TestRenderTransfersTable(t *testing.T) {
	var buf bytes.Buffer
	renderTransfers(&buf, ui.Style{}, nil)
	if buf.Len() != 0 {
		t.Fatal("no transfers, no section")
	}
	renderTransfers(&buf, ui.Style{}, []*store.SandboxTransfer{
		{Direction: "put", RemotePath: "/workspace/api/.env", LocalName: ".env", Bytes: 42},
		{Direction: "get", RemotePath: "/workspace/build/report.html", LocalName: "report.html", Bytes: 1000},
	})
	got := buf.String()
	if !strings.Contains(got, "transfers (last 2, newest first)") || !strings.Contains(got, "DIRECTION  REMOTE PATH") || !strings.Contains(got, "get        /workspace/build/report.html  report.html  1000") {
		t.Fatalf("rendered =\n%s", got)
	}
}

func TestTailAndShortDigest(t *testing.T) {
	if got := tail("a\n\nb\nc\n", 2); got != "b | c" {
		t.Fatalf("tail = %q", got)
	}
	if got := tail("", 3); got != "no output" {
		t.Fatalf("tail(empty) = %q", got)
	}
	if got := shortDigest(sha256Hex("x")); len(got) != 16+len("…") || !strings.HasSuffix(got, "…") {
		t.Fatalf("shortDigest = %q", got)
	}
	if shortDigest("abc") != "abc" {
		t.Fatal("short digests pass through")
	}
}

// TestRunSFTPProcessEnforcesTheCapAgainstARealSFTP drives the real runner
// against a local sftp-server through `sftp -S`, without sshd: the file
// size limit and the staging monitor must stop a download that outgrows
// --max-bytes, and a small one must complete.
func TestRunSFTPProcessEnforcesTheCapAgainstARealSFTP(t *testing.T) {
	sftpPath, err := exec.LookPath("sftp")
	if err != nil {
		t.Skip("sftp not installed")
	}
	var server string
	for _, c := range []string{"/usr/lib/ssh/sftp-server", "/usr/lib/openssh/sftp-server", "/usr/libexec/sftp-server", "/usr/libexec/openssh/sftp-server"} {
		if _, err := os.Stat(c); err == nil {
			server = c
			break
		}
	}
	if server == "" {
		t.Skip("no local sftp-server binary to drive sftp against")
	}
	work := t.TempDir()
	fakeSSH := filepath.Join(work, "fakessh")
	if err := os.WriteFile(fakeSSH, []byte("#!/bin/sh\nexec "+server+" -e\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	big := filepath.Join(work, "big.bin")
	if err := os.WriteFile(big, bytes.Repeat([]byte("z"), 3<<20), 0o600); err != nil {
		t.Fatal(err)
	}
	small := filepath.Join(work, "small.txt")
	if err := os.WriteFile(small, []byte("hello"), 0o600); err != nil {
		t.Fatal(err)
	}
	staging := filepath.Join(work, "staging")
	if err := os.Mkdir(staging, 0o700); err != nil {
		t.Fatal(err)
	}
	argv := []string{sftpPath, "-S", fakeSSH, "-b", "-", "--", "localhost"}
	var script transfer.Script
	if err := script.Get(big, filepath.Join(staging, "big.bin"), false); err != nil {
		t.Fatal(err)
	}
	_, _, err = runSFTPProcess(context.Background(), argv, script.String(), sftpLimits{MaxBytes: 1 << 20, WatchDir: staging})
	if !errors.Is(err, errSizeCap) {
		t.Fatalf("oversized download must hit the cap, got %v", err)
	}
	if info, err := os.Stat(filepath.Join(staging, "big.bin")); err == nil && info.Size() > 1<<20 {
		t.Fatalf("partial file grew past the cap: %d", info.Size())
	}
	entries, _ := os.ReadDir(work)
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "core") {
			t.Fatalf("a core dump was written: %s", e.Name())
		}
	}
	var ok transfer.Script
	if err := ok.Get(small, filepath.Join(staging, "small.txt"), false); err != nil {
		t.Fatal(err)
	}
	stdout, _, err := runSFTPProcess(context.Background(), argv, ok.String(), sftpLimits{MaxBytes: 1 << 20, WatchDir: staging})
	if err != nil {
		t.Fatalf("small download: %v", err)
	}
	if !strings.Contains(string(stdout), "sftp> get") {
		t.Fatalf("stdout = %q", stdout)
	}
	if data, _ := os.ReadFile(filepath.Join(staging, "small.txt")); string(data) != "hello" {
		t.Fatalf("small = %q", data)
	}
	// A listing through the real client parses with the real format.
	var ls transfer.Script
	if err := ls.Ls(work); err != nil {
		t.Fatal(err)
	}
	stdout, _, err = runSFTPProcess(context.Background(), argv, ls.String(), sftpLimits{})
	if err != nil {
		t.Fatal(err)
	}
	listing := transfer.ParseListings(string(stdout))[work]
	if e, ok := listing.Lookup("big.bin"); !ok || e.Kind != transfer.KindFile || e.Size != 3<<20 {
		t.Fatalf("listing = %+v", listing)
	}
	if e, ok := listing.Lookup("staging"); !ok || e.Kind != transfer.KindDir {
		t.Fatalf("listing = %+v", listing)
	}
	// The limits are restored on this process once the child has started.
	var fsize syscallRlimit
	if err := getrlimitFSIZE(&fsize); err != nil || fsize.Cur < 3<<20 {
		t.Fatalf("file size limit not restored: %+v %v", fsize, err)
	}
}

// Small indirections keep the test free of build-tag noise.
type syscallRlimit = syscall.Rlimit

func getrlimitFSIZE(r *syscall.Rlimit) error { return syscall.Getrlimit(syscall.RLIMIT_FSIZE, r) }

type jsonRaw = json.RawMessage

func jsonUnmarshal(data []byte, v any) error { return json.Unmarshal(data, v) }
