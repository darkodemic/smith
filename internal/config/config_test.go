package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/darkodemic/smith/internal/ops"
)

// referenceYAML mirrors the handover chapter 23.2 example.
const referenceYAML = `schema_version: 1
runtime:
  backend: docker-rootless
  account: smith-runtime
  control_endpoint: unix:///run/smith/control.sock
  require_rootless: true
  require_verified_limits: true
  image_lock: images/versions.lock.yaml
sandbox_defaults:
  profile: container-interactive
  image: smith-runtime:ubuntu-26.04-v1
  workspace: /workspace
  home: /home/dev
  user: dev
  workspace_mode: independent-clone
  cache_scope: sandbox
  network: restricted-egress
  auto_stop: false
  resume_on_host_boot: false
terminal:
  provider: herdr-tui
  cold_resume_owner: smith
access:
  transport: openssh
  host_bind: 127.0.0.1
  host_port_pool: [22100, 22999]
  gateway_account: smith-gateway
  public_exposure: false
  forward_agent: false
  identity_scope: sandbox-uuid
  verify_host_keys: true
remote_control:
  transport: ssh-stdio
  account: smith-operator
  request_literal: smith-rpc
resources:
  aggregate:
    cpu_weight: 50
    memory_high: 40GiB
    memory_max: 48GiB
    pids_max: 8192
  sandbox_defaults:
    cpu_quota: null
    memory_max: 40GiB
    pids_max: 2048
security:
  runtime_socket_in_guest: false
  arbitrary_host_mounts: false
  host_namespaces: false
  privileged: false
`

func TestReferenceConfigIsValid(t *testing.T) {
	cfg, err := Parse(strings.NewReader(referenceYAML))
	if err != nil {
		t.Fatalf("Parse() error: %v", err)
	}
	if cfg.Resources.Aggregate.MemoryHigh != 40*GiB {
		t.Fatalf("memory_high = %s", cfg.Resources.Aggregate.MemoryHigh)
	}
	if cfg.Resources.SandboxDefaults.CPUQuota != nil {
		t.Fatalf("cpu_quota should be nil, got %v", *cfg.Resources.SandboxDefaults.CPUQuota)
	}
	if cfg.Access.IngressMechanism != "exec-relay" {
		t.Fatalf("default ingress mechanism = %q", cfg.Access.IngressMechanism)
	}
	if cfg.Egress.ProxyAccount != "smith-egress" || cfg.Egress.ProxyPort != 3128 {
		t.Fatalf("egress defaults = %+v", cfg.Egress)
	}
}

func TestDefaultIsValid(t *testing.T) {
	if err := Default().Validate(); err != nil {
		t.Fatalf("Default() must validate: %v", err)
	}
}

func TestUnknownFieldIsRejected(t *testing.T) {
	_, err := Parse(strings.NewReader("schema_version: 1\nruntime:\n  extra_docker_args: --privileged\n"))
	if ops.CategoryOf(err) != ops.CategoryInvalidInput || !strings.Contains(err.Error(), "extra_docker_args") {
		t.Fatalf("unknown field must be rejected as invalid_input, got %v", err)
	}
}

func TestPolicyFieldsCannotBeRelaxed(t *testing.T) {
	cases := map[string]string{
		"privileged":         "security:\n  privileged: true\n",
		"host key checking":  "access:\n  verify_host_keys: false\n",
		"public exposure":    "access:\n  public_exposure: true\n",
		"agent forwarding":   "access:\n  forward_agent: true\n",
		"rootful backend":    "runtime:\n  require_rootless: false\n",
		"host bind":          "access:\n  host_bind: 0.0.0.0\n",
		"auto stop":          "sandbox_defaults:\n  auto_stop: true\n",
		"resume on boot":     "sandbox_defaults:\n  resume_on_host_boot: true\n",
		"herdr cold resume":  "terminal:\n  cold_resume_owner: herdr\n",
		"host namespaces":    "security:\n  host_namespaces: true\n",
		"runtime socket":     "security:\n  runtime_socket_in_guest: true\n",
		"host mounts":        "security:\n  arbitrary_host_mounts: true\n",
		"ingress mechanism":  "access:\n  ingress_mechanism: port-publishing\n",
		"proxy equals owner": "egress:\n  proxy_account: smith-runtime\n",
	}
	for name, snippet := range cases {
		_, err := Parse(strings.NewReader("schema_version: 1\n" + snippet))
		if ops.CategoryOf(err) != ops.CategoryInvalidInput {
			t.Errorf("%s: expected invalid_input, got %v", name, err)
		}
	}
}

func TestResourceConsistency(t *testing.T) {
	cases := map[string]string{
		"high above max":          "resources:\n  aggregate:\n    memory_high: 50GiB\n    memory_max: 48GiB\n",
		"sandbox above aggregate": "resources:\n  sandbox_defaults:\n    memory_max: 64GiB\n",
		"pids above aggregate":    "resources:\n  sandbox_defaults:\n    pids_max: 100000\n",
		"negative quota":          "resources:\n  sandbox_defaults:\n    cpu_quota: -1\n",
		"inverted pool":           "access:\n  host_port_pool: [22999, 22100]\n",
		"privileged pool":         "access:\n  host_port_pool: [22, 1000]\n",
		"pool shape":              "access:\n  host_port_pool: [22100]\n",
	}
	for name, snippet := range cases {
		_, err := Parse(strings.NewReader("schema_version: 1\n" + snippet))
		if ops.CategoryOf(err) != ops.CategoryInvalidInput {
			t.Errorf("%s: expected invalid_input, got %v", name, err)
		}
	}
}

func TestValidateReportsAllProblemsAtOnce(t *testing.T) {
	// 99 is an unsupported schema version whatever the current one is, so the
	// error must list it next to the two policy violations.
	_, err := Parse(strings.NewReader("schema_version: 99\nsecurity:\n  privileged: true\naccess:\n  forward_agent: true\n"))
	if err == nil {
		t.Fatal("expected error")
	}
	msg := err.Error()
	for _, want := range []string{"schema_version", "privileged", "forward_agent"} {
		if !strings.Contains(msg, want) {
			t.Errorf("error should mention %q: %s", want, msg)
		}
	}
}

func TestLoadResolvesRelativeLockPath(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(path, []byte(referenceYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load() error: %v", err)
	}
	if want := filepath.Join(dir, "images/versions.lock.yaml"); cfg.Runtime.ImageLock != want {
		t.Fatalf("image_lock = %q, want %q", cfg.Runtime.ImageLock, want)
	}
	if _, err := Load(filepath.Join(dir, "missing.yaml")); ops.CategoryOf(err) != ops.CategoryNotFound {
		t.Fatalf("missing file must be not_found, got %v", err)
	}
}

func TestEmptyConfigIsAnError(t *testing.T) {
	if _, err := Parse(strings.NewReader("")); ops.CategoryOf(err) != ops.CategoryInvalidInput {
		t.Fatalf("empty config must be invalid_input, got %v", err)
	}
}

func TestByteSizeParsing(t *testing.T) {
	good := map[string]ByteSize{"40GiB": 40 * GiB, "512MiB": 512 * MiB, "1G": GiB, "2 TiB": 2 * TiB, "1024": 1024, "0": 0}
	for in, want := range good {
		got, err := ParseByteSize(in)
		if err != nil || got != want {
			t.Errorf("ParseByteSize(%q) = %v, %v; want %v", in, got, err, want)
		}
	}
	for _, bad := range []string{"", "GiB", "1.5GiB", "-1", "10PiB", "10 bytes"} {
		if _, err := ParseByteSize(bad); err == nil {
			t.Errorf("ParseByteSize(%q) should fail", bad)
		}
	}
	if s := (40 * GiB).String(); s != "40GiB" {
		t.Errorf("String() = %q", s)
	}
	if s := ByteSize(1500).String(); s != "1500" {
		t.Errorf("String() = %q", s)
	}
}

// TestUnknownFieldPointsAtTheVersionMismatch covers the trap an upgrade
// walks into: the configuration is edited for a newer smith before the new
// daemon is installed, the old one refuses to start on a field it does not
// know, and systemd loops it. The message must name that cause, because the
// YAML is not what is wrong.
func TestUnknownFieldPointsAtTheVersionMismatch(t *testing.T) {
	_, err := Parse(strings.NewReader("schema_version: 1\negress:\n  sandbox_proxy_from_the_future: true\n"))
	if ops.CategoryOf(err) != ops.CategoryInvalidInput {
		t.Fatalf("category = %s (%v)", ops.CategoryOf(err), err)
	}
	remedy := ops.Coerce(err).Remediation
	if !strings.Contains(remedy, "install --apply") || !strings.Contains(remedy, "older daemon") {
		t.Fatalf("remediation must name the version cause: %q", remedy)
	}
	// A genuine syntax error keeps the plain advice.
	_, err = Parse(strings.NewReader("schema_version: 1\negress:\n  : nope\n"))
	if r := ops.Coerce(err).Remediation; strings.Contains(r, "install --apply") {
		t.Fatalf("a syntax error must not blame the version: %q", r)
	}
}

// TestSandboxProxyDefaultsOffAndGatewayIsValidated: the switch belongs to an
// install where the proxy runs, and the gateway is an address a sandbox can
// use without resolving a name through the proxy it is trying to reach.
func TestSandboxProxyDefaultsOffAndGatewayIsValidated(t *testing.T) {
	if Default().Egress.SandboxProxy {
		t.Fatal("the default must be off")
	}
	if Default().Egress.Gateway != "" {
		t.Fatal("the default gateway must be empty, so the driver default applies")
	}
	for _, bad := range []string{"proxy.internal", "10.0.2", "0.0.0.0", "not an ip"} {
		cfg := Default()
		cfg.Egress.Gateway = bad
		if err := cfg.Validate(); err == nil {
			t.Errorf("gateway %q must be refused", bad)
		}
	}
	for _, good := range []string{"10.0.2.2", "192.168.1.10", "fd00::1"} {
		cfg := Default()
		cfg.Egress.Gateway = good
		if err := cfg.Validate(); err != nil {
			t.Errorf("gateway %q: %v", good, err)
		}
	}
}

// TestEgressModeConfigIsValidated: the ceiling and the default are checked
// against each other, because a default the ceiling forbids would make every
// sandbox creation fail at the policy step instead of at load.
func TestEgressModeConfigIsValidated(t *testing.T) {
	cfg := Default()
	if cfg.Egress.Mode != "allowlist" || len(cfg.Egress.PublicPortsOrDefault()) != 1 || cfg.Egress.PublicPortsOrDefault()[0] != 443 {
		t.Fatalf("defaults = %+v", cfg.Egress)
	}
	cfg.SandboxDefaults.Egress = "public"
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "cannot exceed the ceiling") {
		t.Fatalf("a public default under an allowlist ceiling must be refused: %v", err)
	}
	cfg.Egress.Mode = "public"
	if err := cfg.Validate(); err != nil {
		t.Fatalf("public default under a public ceiling: %v", err)
	}
	cfg.Egress.PublicPorts = []int{443, 70000}
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "not a port") {
		t.Fatalf("a bad public port must be refused: %v", err)
	}
	cfg = Default()
	cfg.Egress.Mode = "open"
	if err := cfg.Validate(); err == nil {
		t.Fatal("an unknown egress mode must be refused")
	}
}

// TestLegacySessionKeysStillParse: the operator's /etc/smith/config.yaml
// predates the sandbox rename (ADR-0015) and setup never rewrites an existing
// file. Refusing the old spelling would leave smithd in a restart loop on
// upgrade, which is finding #54 all over again.
func TestLegacySessionKeysStillParse(t *testing.T) {
	const legacy = `schema_version: 1
session_defaults:
  profile: container-interactive
egress:
  session_proxy: true
`
	cfg, err := Parse(strings.NewReader(legacy))
	if err != nil {
		t.Fatalf("legacy keys must still parse: %v", err)
	}
	if cfg.SandboxDefaults.Profile != "container-interactive" {
		t.Fatalf("profile = %q", cfg.SandboxDefaults.Profile)
	}
	if !cfg.Egress.SandboxProxy {
		t.Fatal("egress.session_proxy must translate to sandbox_proxy")
	}
	used := cfg.LegacyKeysUsed()
	if len(used) != 2 {
		t.Fatalf("legacy keys used = %v, want both spellings reported", used)
	}
	// The new spelling parses too, and reports nothing to fix.
	fresh, err := Parse(strings.NewReader("schema_version: 1\nsandbox_defaults:\n  profile: container-headless\n"))
	if err != nil || fresh.SandboxDefaults.Profile != "container-headless" || len(fresh.LegacyKeysUsed()) != 0 {
		t.Fatalf("new spelling: %v %+v", err, fresh.LegacyKeysUsed())
	}
}

// TestAgentModelDefaultsAreValidated: the per-adapter default model is a
// plain token per adapter, nothing else, because adapters pass it on their
// command line.
func TestAgentModelDefaultsAreValidated(t *testing.T) {
	cfg := Default()
	cfg.SandboxDefaults.AgentModel = map[string]string{"claude": "claude-opus-5", "codex": "gpt-5.4"}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("plain model tokens must validate: %v", err)
	}
	cfg.SandboxDefaults.AgentModel = map[string]string{"claude": "opus 5"}
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "agent_model.claude") {
		t.Fatalf("a model with a space must be refused: %v", err)
	}
	if IsModelToken("") || IsModelToken(strings.Repeat("a", 65)) || !IsModelToken("claude-opus-5") {
		t.Fatal("IsModelToken bounds")
	}
}

// TestLegacyAndNewBlocksOfOneKeyAreMerged pins finding #88: a file with the
// setup-written `session_defaults` block and an operator-added
// `sandbox_defaults` block must parse, take the new block's values where
// both define a key, keep the legacy block's other keys, and still report
// the legacy spelling.
func TestLegacyAndNewBlocksOfOneKeyAreMerged(t *testing.T) {
	doc := `
session_defaults:
  profile: container-interactive
  network: no-egress
  auto_stop: false
sandbox_defaults:
  network: restricted-egress
  agent_model:
    claude: claude-opus-5
`
	cfg, err := Parse(strings.NewReader(doc))
	if err != nil {
		t.Fatalf("both spellings in one file must parse: %v", err)
	}
	if cfg.SandboxDefaults.Network != "restricted-egress" {
		t.Fatalf("the new block must win for a key in both: %+v", cfg.SandboxDefaults)
	}
	if cfg.SandboxDefaults.Profile != "container-interactive" || cfg.SandboxDefaults.AgentModel["claude"] != "claude-opus-5" {
		t.Fatalf("keys of either block must survive the merge: %+v", cfg.SandboxDefaults)
	}
	if got := cfg.LegacyKeysUsed(); len(got) == 0 || got[0] != "session_defaults" {
		t.Fatalf("the legacy spelling must still be reported for doctor: %v", got)
	}
}

// TestImageRefreshIsOnByDefault pins ADR-0027 D4: a configuration without
// the section, which is every host installed before it, refreshes daily.
func TestImageRefreshIsOnByDefault(t *testing.T) {
	cfg, err := Parse(strings.NewReader("schema_version: 1\n"))
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.ImageRefresh.Enabled || cfg.ImageRefresh.Window != "02:00-05:00" {
		t.Fatalf("image_refresh defaults = %+v", cfg.ImageRefresh)
	}
	cfg, err = Parse(strings.NewReader("schema_version: 1\nimage_refresh:\n  enabled: false\n  components:\n    codex-cli: {follow: none}\n    claude-code: {channel: latest, min_age: 12h}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ImageRefresh.Enabled || cfg.ImageRefresh.Components["codex-cli"].Follow != "none" || cfg.ImageRefresh.Components["claude-code"].MinAge != "12h" {
		t.Fatalf("image_refresh = %+v", cfg.ImageRefresh)
	}
}

func TestImageRefreshValuesAreChecked(t *testing.T) {
	cases := map[string]string{
		"window shape":   "image_refresh:\n  window: 2am\n",
		"window hour":    "image_refresh:\n  window: 25:00-03:00\n",
		"empty window":   "image_refresh:\n  window: 03:00-03:00\n",
		"follow value":   "image_refresh:\n  components:\n    herdr: {follow: minor}\n",
		"channel value":  "image_refresh:\n  components:\n    claude-code: {channel: nightly}\n",
		"min_age value":  "image_refresh:\n  components:\n    herdr: {min_age: soon}\n",
		"negative age":   "image_refresh:\n  components:\n    herdr: {min_age: -1h}\n",
		"unknown subkey": "image_refresh:\n  components:\n    herdr: {pin: 0.9.5}\n",
	}
	for name, snippet := range cases {
		_, err := Parse(strings.NewReader("schema_version: 1\n" + snippet))
		if ops.CategoryOf(err) != ops.CategoryInvalidInput {
			t.Errorf("%s: expected invalid_input, got %v", name, err)
		}
	}
}

func TestParseWindow(t *testing.T) {
	start, end, err := ParseWindow("23:30-01:15")
	if err != nil || start != 23*time.Hour+30*time.Minute || end != time.Hour+15*time.Minute {
		t.Fatalf("wrapping window = %v %v %v", start, end, err)
	}
}

// TestObsoleteKeysAreAcceptedAndReported: every host installed before
// ADR-0034 carries the dropped keys in a file setup never rewrites, so they
// must still parse, change nothing, and be reported for doctor.
func TestObsoleteKeysAreAcceptedAndReported(t *testing.T) {
	doc := `schema_version: 1
terminal:
  provider: herdr-tui
  pane_history: true
  remote_version_mismatch: fail
access:
  session_listen_port: 2200
  sandbox_listen_port: 2222
`
	cfg, err := Parse(strings.NewReader(doc))
	if err != nil {
		t.Fatalf("obsolete keys must still parse: %v", err)
	}
	want := []string{"terminal.pane_history", "terminal.remote_version_mismatch", "access.session_listen_port", "access.sandbox_listen_port"}
	if got := cfg.ObsoleteKeysUsed(); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("obsolete keys = %v, want %v", got, want)
	}
	if len(cfg.LegacyKeysUsed()) != 0 {
		t.Fatalf("an obsolete key is not a legacy spelling: %v", cfg.LegacyKeysUsed())
	}
	// A key of that name elsewhere is still unknown.
	if _, err := Parse(strings.NewReader("schema_version: 1\nruntime:\n  pane_history: true\n")); err == nil {
		t.Fatal("pane_history outside terminal must stay unknown")
	}
}

// TestAMapInTheFileReplacesTheDefault: the decoder fills an existing map, so
// without the reset a file listing only claude would still start codex on
// the default model, and an empty map could not remove it.
func TestAMapInTheFileReplacesTheDefault(t *testing.T) {
	cfg, err := Parse(strings.NewReader("schema_version: 1\nsandbox_defaults:\n  agent_model:\n    claude: claude-opus-5-5\n"))
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.SandboxDefaults.AgentModel; len(got) != 1 || got["claude"] != "claude-opus-5-5" {
		t.Fatalf("agent_model = %v, want only claude", got)
	}
	cfg, err = Parse(strings.NewReader("schema_version: 1\nsandbox_defaults:\n  agent_model: {}\n"))
	if err != nil || len(cfg.SandboxDefaults.AgentModel) != 0 {
		t.Fatalf("an empty map must clear the default: %v %v", cfg.SandboxDefaults.AgentModel, err)
	}
	cfg, err = Parse(strings.NewReader("schema_version: 1\n"))
	if err != nil || cfg.SandboxDefaults.AgentModel["codex"] != "gpt-6.1-sol" {
		t.Fatalf("a file without the map keeps the default: %v %v", cfg.SandboxDefaults.AgentModel, err)
	}
}

func TestDiffListsChangedKeysByPath(t *testing.T) {
	if d := Diff(Default(), Default()); len(d) != 0 {
		t.Fatalf("Diff of equal configurations = %v", d)
	}
	cfg := Default()
	cfg.Egress.Mode = "public"
	cfg.Egress.PublicPorts = []int{443, 80}
	cfg.Resources.Aggregate.MemoryMax = 56 * GiB
	quota := 2.5
	cfg.Resources.SandboxDefaults.CPUQuota = &quota
	cfg.SandboxDefaults.AgentModel = map[string]string{"claude": "claude-opus-5-5"}
	cfg.ImageRefresh.Components = map[string]ImageRefreshComponent{"herdr": {Follow: "none"}}
	var got []string
	for _, d := range Diff(cfg, Default()) {
		got = append(got, d.Key+"="+d.Have+"|"+d.Want)
	}
	want := []string{
		"sandbox_defaults.agent_model.claude=claude-opus-5-5|unset",
		"sandbox_defaults.agent_model.codex=unset|gpt-6.1-sol",
		"resources.aggregate.memory_max=56GiB|48GiB",
		"resources.sandbox_defaults.cpu_quota=2.5|null",
		"egress.mode=public|allowlist",
		"egress.public_ports=[443, 80]|[443]",
		"image_refresh.components.herdr={follow: none}|unset",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("Diff =\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestQEMUBackendIsValidatedOnlyWhenEnabled(t *testing.T) {
	cfg := Default()
	cfg.Backends.QEMU.Binary = "qemu-system-x86_64"
	cfg.Backends.QEMU.DefaultCPUs = 0
	if err := cfg.Validate(); err != nil {
		t.Fatalf("a disabled backend's settings are not checked: %v", err)
	}
	cfg.Backends.QEMU.Enabled = true
	err := cfg.Validate()
	if err == nil {
		t.Fatal("an enabled backend with a relative binary and zero cpus must be refused")
	}
	for _, want := range []string{"backends.qemu.binary", "backends.qemu.default_cpus"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("error %q does not name %s", err, want)
		}
	}
	cfg = Default()
	cfg.Backends.QEMU.Enabled = true
	if err := cfg.Validate(); err != nil {
		t.Fatalf("the defaults must validate once enabled: %v", err)
	}
	cfg.SandboxDefaults.Profile = "vm"
	if err := cfg.Validate(); err != nil {
		t.Fatalf("the vm alias is a valid default profile: %v", err)
	}
	parsed, err := Parse(strings.NewReader("schema_version: 1\nbackends:\n  qemu:\n    enabled: true\n    docker_disk_max: 32GiB\n"))
	if err != nil || !parsed.Backends.QEMU.Enabled || parsed.Backends.QEMU.DockerDiskMax != 32<<30 || parsed.Backends.QEMU.MemoryMargin != 512<<20 {
		t.Fatalf("parsed backends.qemu = %+v, %v", parsed.Backends.QEMU, err)
	}
}

// TestLegacyTerminalProviderIsReadAsHerdrTUI: the Herdr TUI provider was
// called herdr while it was the only one (ADR-0038 D2). A configuration on a
// host says so in a file setup never rewrites, so the old value still
// parses, means Herdr TUI, and is reported for doctor.
func TestLegacyTerminalProviderIsReadAsHerdrTUI(t *testing.T) {
	cfg, err := Parse(strings.NewReader("schema_version: 1\nterminal:\n  provider: herdr\n"))
	if err != nil {
		t.Fatalf("the old provider name must still parse: %v", err)
	}
	if cfg.Terminal.Provider != TerminalHerdrTUI {
		t.Fatalf("provider = %q, want %q", cfg.Terminal.Provider, TerminalHerdrTUI)
	}
	if used := cfg.LegacyKeysUsed(); len(used) != 1 || used[0] != "provider: herdr" {
		t.Fatalf("legacy spellings = %v", used)
	}
	fresh, err := Parse(strings.NewReader("schema_version: 1\nterminal:\n  provider: herdr-tui\n"))
	if err != nil || fresh.Terminal.Provider != TerminalHerdrTUI || len(fresh.LegacyKeysUsed()) != 0 {
		t.Fatalf("new spelling: %v %+v", err, fresh)
	}
	if Default().Terminal.Provider != TerminalHerdrTUI {
		t.Fatalf("default provider = %q", Default().Terminal.Provider)
	}
}

// TestTerminalProviderIsTheDefaultOfNewSandboxes (ADR-0038 D3): both
// providers are values, anything else is refused.
func TestTerminalProviderIsTheDefaultOfNewSandboxes(t *testing.T) {
	cfg, err := Parse(strings.NewReader("schema_version: 1\nterminal:\n  provider: herdr-core\n"))
	if err != nil || cfg.Terminal.Provider != TerminalHerdrCore {
		t.Fatalf("herdr-core as the default: %+v, %v", cfg, err)
	}
	if _, err := Parse(strings.NewReader("schema_version: 1\nterminal:\n  provider: tmux\n")); err == nil || !strings.Contains(err.Error(), "terminal.provider") {
		t.Fatalf("unknown provider: %v", err)
	}
}
