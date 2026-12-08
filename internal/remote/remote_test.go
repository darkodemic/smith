package remote

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/darkodemic/smith/internal/controlapi"
	"github.com/darkodemic/smith/internal/ops"
)

const (
	hostUUID = "99999999-9999-4999-8999-999999999999"
	sessA    = "11111111-1111-4111-8111-111111111111"
	sessB    = "22222222-2222-4222-8222-222222222222"
	keyB64   = "AAAAC3NzaC1lZDI1NTE5AAAAIGVsZW1lbnRhcnlteWRlYXJ3YXRzb25oZWxsb3dvcmxkMTIz"
)

func describe() controlapi.AccessDescribeResult {
	return controlapi.AccessDescribeResult{
		HostUUID: hostUUID, GatewayAccount: "smith-gateway", GatewayHost: "workstation.example", Generation: 4,
		Sandboxes: []controlapi.AccessSandboxDescriptor{
			{Name: "demo", SandboxID: sessA, Port: 22101, User: "dev", HostKeyAlias: "smith/" + hostUUID + "/" + sessA,
				HostKeyLine: "smith/" + hostUUID + "/" + sessA + " ssh-ed25519 " + keyB64, Running: true},
			{Name: "stopped", SandboxID: sessB, Port: 0, User: "dev", HostKeyAlias: "smith/" + hostUUID + "/" + sessB,
				HostKeyLine: "smith/" + hostUUID + "/" + sessB + " ssh-ed25519 " + keyB64, Running: false},
		},
	}
}

func TestRegistryRoundTripAndValidation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "remotes.yaml")
	reg, err := Load(path)
	if err != nil || len(reg.Remotes) != 0 {
		t.Fatalf("empty load: %v %+v", err, reg)
	}
	r := Remote{GatewayHost: "workstation.example", OperatorIdentity: "~/.ssh/id_ed25519_smith_admin", KnownHostsFile: "~/.ssh/smith_known_hosts"}
	if err := reg.Add("home", r); err != nil {
		t.Fatal(err)
	}
	if reg.Remotes["home"].OperatorUser != DefaultOperatorUser {
		t.Fatal("operator user default not applied")
	}
	if err := reg.Add("home", r); ops.CategoryOf(err) != ops.CategoryConflict {
		t.Fatalf("duplicate: %v", err)
	}
	if err := reg.Save(path); err != nil {
		t.Fatal(err)
	}
	info, _ := os.Stat(path)
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("mode = %v", info.Mode())
	}
	again, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	got, err := again.Get("home")
	if err != nil || got.GatewayHost != "workstation.example" {
		t.Fatalf("get: %+v %v", got, err)
	}
	if _, err := again.Get("nope"); ops.CategoryOf(err) != ops.CategoryNotFound {
		t.Fatalf("missing: %v", err)
	}
	bad := []Remote{
		{GatewayHost: "evil.example\nProxyCommand x", OperatorIdentity: "~/.ssh/k", KnownHostsFile: "~/.ssh/kh"},
		{GatewayHost: "host", OperatorIdentity: "relative/k", KnownHostsFile: "~/.ssh/kh"},
		{GatewayHost: "host", OperatorIdentity: "~/.ssh/k", KnownHostsFile: "~/.ssh/kh", GatewayPort: 70000},
		{GatewayHost: "host", OperatorIdentity: "~/.ssh/k", KnownHostsFile: "~/.ssh/kh", OperatorUser: "Bad User"},
		{GatewayHost: "host", OperatorIdentity: "~/.ssh/k", KnownHostsFile: "~/.ssh/kh", HostUUID: "x"},
	}
	for i, b := range bad {
		if err := reg.Add("r"+string(rune('a'+i)), b); ops.CategoryOf(err) != ops.CategoryInvalidInput {
			t.Errorf("bad remote %d accepted: %v", i, err)
		}
	}
	if err := reg.Add("Bad Name", r); ops.CategoryOf(err) != ops.CategoryInvalidInput {
		t.Fatalf("bad name: %v", err)
	}
	// Unknown fields and wrong schema are rejected on load.
	if err := os.WriteFile(path, []byte("schema_version: 1\nremotes:\n  home:\n    gateway_host: h\n    evil: x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path); ops.CategoryOf(err) != ops.CategoryInvalidInput {
		t.Fatalf("unknown field: %v", err)
	}
}

func TestRenderGatewayAndLocalConfig(t *testing.T) {
	desc := describe()
	gw, err := RenderGatewayConfig(desc, ExportOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Host smith-home-gateway\n", "HostName workstation.example\n", "User smith-gateway\n", "Host smith-demo\n", "ProxyJump smith-home-gateway\n", "Port 22101\n", "StrictHostKeyChecking yes\n"} {
		if !strings.Contains(gw, want) {
			t.Errorf("gateway config missing %q", want)
		}
	}
	if strings.Contains(gw, "smith-stopped") || strings.Contains(gw, "ProxyCommand") || strings.Contains(gw, "StrictHostKeyChecking no") {
		t.Fatalf("unexpected content in gateway config:\n%s", gw)
	}
	local, err := RenderLocalConfig(desc, ExportOptions{Local: true})
	if err != nil {
		t.Fatal(err)
	}
	// The header names the command that writes the file, as it exists.
	if header, _, _ := strings.Cut(local, "\n"); !strings.Contains(header, "`smith ssh-config`") {
		t.Fatalf("header of the local variant = %q", header)
	}
	if strings.Contains(local, "ProxyJump") || !strings.Contains(local, "Host smith-demo\n    HostName 127.0.0.1\n    Port 22101\n") || !strings.Contains(local, "HostKeyAlias smith/"+hostUUID+"/"+sessA+"\n") {
		t.Fatalf("local config:\n%s", local)
	}
	// Gateway host unknown without descriptor value or option.
	noHost := desc
	noHost.GatewayHost = ""
	if _, err := RenderGatewayConfig(noHost, ExportOptions{}); ops.CategoryOf(err) != ops.CategoryInvalidInput {
		t.Fatalf("missing gateway host: %v", err)
	}
	if _, err := RenderGatewayConfig(noHost, ExportOptions{GatewayHost: "devbox.local"}); err != nil {
		t.Fatalf("option host: %v", err)
	}
	// Malicious descriptor values are refused.
	evil := describe()
	evil.Sandboxes[0].Name = "x\nProxyCommand curl"
	if _, err := RenderLocalConfig(evil, ExportOptions{}); ops.CategoryOf(err) != ops.CategoryInvalidInput {
		t.Fatalf("evil name: %v", err)
	}
	evil = describe()
	evil.Sandboxes[0].HostKeyAlias = "smith/../../etc/passwd"
	if _, err := RenderLocalConfig(evil, ExportOptions{}); ops.CategoryOf(err) != ops.CategoryInvalidInput {
		t.Fatalf("evil alias: %v", err)
	}
}

func TestKnownHostsLinesAndMerge(t *testing.T) {
	lines, err := KnownHostsLines(describe())
	if err != nil || len(lines) != 2 {
		t.Fatalf("lines = %v %v", lines, err)
	}
	evil := describe()
	evil.Sandboxes[0].HostKeyLine = "github.com ssh-ed25519 " + keyB64
	if _, err := KnownHostsLines(evil); ops.CategoryOf(err) != ops.CategoryInvalidInput {
		t.Fatalf("alias mismatch must be refused: %v", err)
	}
	evil = describe()
	evil.Sandboxes[0].HostKeyLine = evil.Sandboxes[0].HostKeyAlias + " ssh-ed25519 " + keyB64 + "\nevil.example ssh-rsa AAAA"
	if _, err := KnownHostsLines(evil); ops.CategoryOf(err) != ops.CategoryInvalidInput {
		t.Fatalf("newline must be refused: %v", err)
	}
	existing := []byte("# comment\ngithub.com ssh-ed25519 AAAAfoo\n" + lines[0][:len(lines[0])-4] + "OLD=\n")
	merged := string(MergeKnownHosts(existing, lines))
	if !strings.Contains(merged, "# comment\n") || !strings.Contains(merged, "github.com ssh-ed25519 AAAAfoo\n") {
		t.Fatalf("foreign lines lost:\n%s", merged)
	}
	if strings.Contains(merged, "OLD=") || strings.Count(merged, "smith/"+hostUUID+"/"+sessA) != 1 {
		t.Fatalf("old alias line not replaced:\n%s", merged)
	}
	if !strings.Contains(merged, lines[1]) {
		t.Fatal("new line missing")
	}
}

func TestWriteExport(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "ssh", "smith.conf")
	khPath := filepath.Join(dir, "ssh", "smith_known_hosts")
	if err := os.MkdirAll(filepath.Dir(khPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(khPath, []byte("other.example ssh-rsa AAAA\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	text, lines, err := Export(describe(), ExportOptions{Local: true})
	if err != nil {
		t.Fatal(err)
	}
	c, k, err := WriteExport(cfgPath, khPath, text, lines)
	if err != nil || c != cfgPath || k != khPath {
		t.Fatalf("write: %v %s %s", err, c, k)
	}
	data, _ := os.ReadFile(khPath)
	if !strings.HasPrefix(string(data), "other.example ssh-rsa AAAA\n") || !strings.Contains(string(data), lines[0]) {
		t.Fatalf("known_hosts:\n%s", data)
	}
	info, _ := os.Stat(cfgPath)
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("config mode %v", info.Mode())
	}
	if _, _, err := WriteExport("relative.conf", khPath, text, lines); ops.CategoryOf(err) != ops.CategoryInvalidInput {
		t.Fatalf("relative path: %v", err)
	}
}

func TestTransportArgvAndClassification(t *testing.T) {
	tr := Transport{SSHPath: "/usr/bin/ssh", Remote: Remote{GatewayHost: "workstation.example", GatewayPort: 2200, OperatorUser: "smith-operator",
		OperatorIdentity: "/home/u/.ssh/op", KnownHostsFile: "/home/u/.ssh/kh"}, ConfigFile: "/home/u/.ssh/smith.conf"}
	argv, err := tr.Argv()
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(argv, " ")
	want := "/usr/bin/ssh -F /home/u/.ssh/smith.conf -o BatchMode=yes -o StrictHostKeyChecking=yes -o UserKnownHostsFile=/home/u/.ssh/kh -o IdentitiesOnly=yes -o ForwardAgent=no -o ConnectTimeout=15 -o ServerAliveInterval=15 -o ServerAliveCountMax=3 -i /home/u/.ssh/op -l smith-operator -T -p 2200 -- workstation.example smith-rpc"
	if joined != want {
		t.Fatalf("argv = %q\nwant  %q", joined, want)
	}
	tr.Remote.GatewayHost = "-oProxyCommand=evil"
	if _, err := tr.Argv(); ops.CategoryOf(err) != ops.CategoryInvalidInput {
		t.Fatalf("option-looking host must be refused: %v", err)
	}
	cases := map[string]ops.Category{
		"Host key verification failed.":                                            ops.CategoryPrecondition,
		"ssh: connect to host x port 22: Connection refused":                       ops.CategoryPrecondition,
		"ssh: Could not resolve hostname x: Name or service not known":             ops.CategoryPrecondition,
		"smith-control-stdio: this account accepts only the \"smith-rpc\" request": ops.CategoryUnauthorized,
		"smith-operator@x: Permission denied (publickey).":                         ops.CategoryUnauthorized,
		"smith-control-stdio: smithd is not reachable: dial unix":                  ops.CategoryPrecondition,
		"something else": ops.CategoryBackend,
	}
	for stderr, want := range cases {
		if got := ops.CategoryOf(ClassifyError(255, stderr)); got != want {
			t.Errorf("ClassifyError(%q) = %s, want %s", stderr, got, want)
		}
	}
	if ClassifyError(0, "") != nil {
		t.Fatal("exit 0 must be nil")
	}
}

func TestTransportDialThroughFakeSSH(t *testing.T) {
	dir := t.TempDir()
	fake := filepath.Join(dir, "ssh")
	// The fake ssh answers every request line with a result envelope.
	script := "#!/bin/sh\nwhile IFS= read -r line; do id=$(printf '%s' \"$line\" | sed -n 's/.*\"id\":\"\\([^\"]*\\)\".*/\\1/p'); printf '{\"id\":\"%s\",\"type\":\"result\",\"result\":{\"ok\":true,\"args\":\"%s\"}}\\n' \"$id\" \"$*\"; done\n"
	if err := os.WriteFile(fake, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	tr := Transport{SSHPath: fake, Remote: Remote{GatewayHost: "workstation.example", OperatorUser: "smith-operator", OperatorIdentity: filepath.Join(dir, "k"), KnownHostsFile: filepath.Join(dir, "kh")}}
	conn, err := tr.Dial(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var out struct {
		OK   bool   `json:"ok"`
		Args string `json:"args"`
	}
	if err := conn.Client.Call(t.Context(), "ping", nil, &out, nil); err != nil {
		t.Fatalf("call: %v (stderr %q)", err, conn.Stderr())
	}
	if !out.OK || !strings.Contains(out.Args, "-l smith-operator") || !strings.HasSuffix(out.Args, "workstation.example smith-rpc") {
		t.Fatalf("fake ssh saw %q", out.Args)
	}
	if err := conn.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	// A failing ssh surfaces a classified error on Close.
	failing := filepath.Join(dir, "ssh-fail")
	if err := os.WriteFile(failing, []byte("#!/bin/sh\necho 'Host key verification failed.' >&2\nexit 255\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	tr.SSHPath = failing
	conn, err = tr.Dial(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	_ = conn.Client.Call(t.Context(), "ping", nil, nil, nil)
	if err := conn.Close(); ops.CategoryOf(err) != ops.CategoryPrecondition || !strings.Contains(err.Error(), "host key") {
		t.Fatalf("classified close error = %v", err)
	}
}

func TestRegistryCurrentRemoteUseRemoveAndReservedNames(t *testing.T) {
	path := filepath.Join(t.TempDir(), "remotes.yaml")
	reg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	r := Remote{GatewayHost: "ws.example", OperatorIdentity: "~/.ssh/id_ed25519_smith_admin", KnownHostsFile: "~/.ssh/smith_known_hosts"}
	if err := reg.Add("home", r); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{LocalName, ExitName} {
		if err := reg.Add(name, r); ops.CategoryOf(err) != ops.CategoryInvalidInput {
			t.Fatalf("reserved name %s must be refused: %v", name, err)
		}
	}
	if _, err := reg.Use("nope"); ops.CategoryOf(err) != ops.CategoryNotFound {
		t.Fatalf("use of an unregistered remote: %v", err)
	}
	if prev, err := reg.Use("home"); err != nil || prev != "" || reg.Current != "home" {
		t.Fatalf("use home: prev=%q current=%q err=%v", prev, reg.Current, err)
	}
	if err := reg.Save(path); err != nil {
		t.Fatal(err)
	}
	loaded, err := Load(path)
	if err != nil || loaded.Current != "home" {
		t.Fatalf("current survives the round trip: %+v %v", loaded, err)
	}
	if prev, err := reg.Use(LocalName); err != nil || prev != "home" || reg.Current != "" {
		t.Fatalf("use local clears: prev=%q current=%q err=%v", prev, reg.Current, err)
	}
	if _, err := reg.Use("home"); err != nil {
		t.Fatal(err)
	}
	if was, err := reg.Remove("home"); err != nil || !was || reg.Current != "" {
		t.Fatalf("removing the current remote clears it: was=%v current=%q err=%v", was, reg.Current, err)
	}
	if err := reg.Add("home", r); err != nil {
		t.Fatal(err)
	}
	if was, err := reg.Remove("home"); err != nil || was {
		t.Fatalf("removing another remote leaves current alone: was=%v err=%v", was, err)
	}
	reserved := "schema_version: 1\nremotes:\n  local:\n    gateway_host: ws.example\n    operator_user: smith-operator\n    operator_identity: ~/.ssh/id\n    known_hosts_file: ~/.ssh/kh\n"
	if err := os.WriteFile(path, []byte(reserved), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path); ops.CategoryOf(err) != ops.CategoryInvalidInput || !strings.Contains(err.Error(), "reserved name local") {
		t.Fatalf("a file registering a reserved name is refused: %v", err)
	}
}

func TestResolvePicksFlagThenEnvThenFileThenLocal(t *testing.T) {
	r := Remote{GatewayHost: "ws.example", OperatorUser: DefaultOperatorUser, OperatorIdentity: "~/.ssh/id", KnownHostsFile: "~/.ssh/kh"}
	reg := &Registry{SchemaVersion: SchemaVersion, Current: "home", Remotes: map[string]Remote{"home": r, "work": r}}
	load := func() (*Registry, error) { return reg, nil }
	cases := []struct {
		flag, env    string
		name, source string
		category     ops.Category
	}{
		{flag: "work", env: "home", name: "work", source: SourceFlag},
		{env: "work", name: "work", source: SourceEnv},
		{name: "home", source: SourceFile},
		{flag: LocalName, env: "work", name: "", source: SourceFlag},
		{env: LocalName, name: "", source: SourceEnv},
		{flag: "nope", name: "nope", source: SourceFlag},
		{env: "nope", category: ops.CategoryNotFound},
		{flag: ExitName, category: ops.CategoryInvalidInput},
	}
	for _, c := range cases {
		name, source, err := Resolve(c.flag, c.env, load)
		if c.category != "" {
			if ops.CategoryOf(err) != c.category {
				t.Fatalf("flag=%q env=%q: want %s, got %v", c.flag, c.env, c.category, err)
			}
			continue
		}
		if err != nil || name != c.name || source != c.source {
			t.Fatalf("flag=%q env=%q: got %q %q %v, want %q %q", c.flag, c.env, name, source, err, c.name, c.source)
		}
	}
	reg.Current = ""
	if name, source, err := Resolve("", "", load); err != nil || name != "" || source != "" {
		t.Fatalf("no choice anywhere is local without a source: %q %q %v", name, source, err)
	}
	reg.Current = "ghost"
	if _, _, err := Resolve("", "", load); ops.CategoryOf(err) != ops.CategoryNotFound || !strings.Contains(err.Error(), "current remote ghost") {
		t.Fatalf("a stale current remote is not_found: %v", err)
	}
	broken := func() (*Registry, error) { return nil, ops.New(ops.CategoryBackend, "unreadable") }
	if _, _, err := Resolve(LocalName, "", broken); err != nil {
		t.Fatalf("--remote local never reads the file: %v", err)
	}
	if _, _, err := Resolve("", "", broken); ops.CategoryOf(err) != ops.CategoryBackend {
		t.Fatalf("the file's error surfaces when it is needed: %v", err)
	}
}
