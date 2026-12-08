package sandbox

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/darkodemic/smith/internal/backend"
	"github.com/darkodemic/smith/internal/config"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/repos"
	"github.com/darkodemic/smith/internal/store"
)

func testCaps() backend.Capabilities {
	return backend.Capabilities{Backend: "docker-rootless", Rootless: true, ServerVersion: "29.7.2"}
}

func TestValidateNameRejectsShellPayloads(t *testing.T) {
	for _, bad := range []string{"", "Demo", "demo;rm -rf /", "../etc", "demo$(id)", "-demo", "a b", strings.Repeat("a", 64)} {
		if err := ValidateName(bad); ops.CategoryOf(err) != ops.CategoryInvalidInput {
			t.Errorf("ValidateName(%q) = %v, want invalid_input", bad, err)
		}
	}
	for _, good := range []string{"demo", "d", "demo-2", "0abc", strings.Repeat("a", 63)} {
		if err := ValidateName(good); err != nil {
			t.Errorf("ValidateName(%q) = %v", good, err)
		}
	}
}

func TestResolvePolicyDefaults(t *testing.T) {
	cfg := config.Default()
	p, err := ResolvePolicy(CreateRequest{Name: "demo", Adapter: "fake"}, cfg, testCaps())
	if err != nil {
		t.Fatal(err)
	}
	if p.Profile != backend.ProfileInteractive || p.Network != backend.NetworkRestrictedEgress || p.Image != cfg.SandboxDefaults.Image {
		t.Fatalf("policy = %+v", p)
	}
	if p.Limits.MemoryMax != int64(40*config.GiB) || p.Limits.PidsMax != 2048 || p.Limits.CPUQuota != nil {
		t.Fatalf("limits = %+v", p.Limits)
	}
}

func TestResolvePolicyOnlyTightens(t *testing.T) {
	cfg := config.Default()
	q := 4.0
	p, err := ResolvePolicy(CreateRequest{Name: "demo", Adapter: "fake", Network: "no-egress", MemoryMax: 8 * config.GiB, PidsMax: 512, CPUQuota: &q, Profile: "container-headless"}, cfg, testCaps())
	if err != nil {
		t.Fatal(err)
	}
	if p.Network != backend.NetworkNoEgress || p.Limits.MemoryMax != int64(8*config.GiB) || p.Limits.PidsMax != 512 || *p.Limits.CPUQuota != 4 || p.Profile != backend.ProfileHeadless {
		t.Fatalf("policy = %+v", p)
	}
}

func TestResolvePolicyRefusesEscalation(t *testing.T) {
	cfg := config.Default()
	cases := map[string]CreateRequest{
		"privileged":     {Name: "demo", Adapter: "fake", Privileged: true},
		"host mounts":    {Name: "demo", Adapter: "fake", HostMounts: []string{"/var/run/docker.sock:/var/run/docker.sock"}},
		"host ns":        {Name: "demo", Adapter: "fake", HostNamespaces: true},
		"extra args":     {Name: "demo", Adapter: "fake", ExtraRuntimeArgs: []string{"--cap-add=SYS_ADMIN"}},
		"extra caps":     {Name: "demo", Adapter: "fake", ExtraCapabilities: []string{"SYS_ADMIN"}},
		"runtime socket": {Name: "demo", Adapter: "fake", RuntimeSocket: true},
		"more memory":    {Name: "demo", Adapter: "fake", MemoryMax: 64 * config.GiB},
		"more pids":      {Name: "demo", Adapter: "fake", PidsMax: 100000},
		"reserved env":   {Name: "demo", Adapter: "fake", Env: map[string]string{"LD_PRELOAD": "/x.so"}},
		"managed env":    {Name: "demo", Adapter: "fake", Env: map[string]string{"PATH": "/tmp"}},
	}
	for name, req := range cases {
		if _, err := ResolvePolicy(req, cfg, testCaps()); ops.CategoryOf(err) != ops.CategoryPolicy {
			t.Errorf("%s: expected policy_denied, got %v", name, err)
		}
	}
	noEgress := config.Default()
	noEgress.SandboxDefaults.Network = "no-egress"
	if _, err := ResolvePolicy(CreateRequest{Name: "demo", Adapter: "fake", Network: "restricted-egress"}, noEgress, testCaps()); ops.CategoryOf(err) != ops.CategoryPolicy {
		t.Errorf("relaxing network must be policy_denied, got %v", err)
	}
}

func TestResolvePolicyUnsupportedAndInvalid(t *testing.T) {
	cfg := config.Default()
	if _, err := ResolvePolicy(CreateRequest{Name: "demo", Adapter: "fake", Profile: "vm-isolated"}, cfg, testCaps()); ops.CategoryOf(err) != ops.CategoryUnsupported {
		t.Errorf("vm-isolated must be unsupported, got %v", err)
	}
	if _, err := ResolvePolicy(CreateRequest{Name: "demo", Adapter: "fake", Profile: "kata"}, cfg, testCaps()); ops.CategoryOf(err) != ops.CategoryInvalidInput {
		t.Errorf("unknown profile must be invalid_input, got %v", err)
	}
	if _, err := ResolvePolicy(CreateRequest{Name: "demo", Adapter: "fake", Env: map[string]string{"lower": "x"}}, cfg, testCaps()); ops.CategoryOf(err) != ops.CategoryInvalidInput {
		t.Errorf("lowercase env must be invalid_input, got %v", err)
	}
	if _, err := ResolvePolicy(CreateRequest{Name: "demo", Adapter: "fake", Env: map[string]string{"X": "a\x1bb"}}, cfg, testCaps()); ops.CategoryOf(err) != ops.CategoryInvalidInput {
		t.Errorf("control chars must be invalid_input, got %v", err)
	}
	rootful := testCaps()
	rootful.Rootless = false
	if _, err := ResolvePolicy(CreateRequest{Name: "demo", Adapter: "fake"}, cfg, rootful); ops.CategoryOf(err) != ops.CategoryPrecondition {
		t.Errorf("rootful backend must be precondition_failed, got %v", err)
	}
}

func TestResolvePolicyRejectsNegativeLimitsAndProfileEscalation(t *testing.T) {
	cfg := config.Default()
	caps := backend.Capabilities{Backend: cfg.Runtime.Backend, Rootless: true}
	if _, err := ResolvePolicy(CreateRequest{Name: "x", Adapter: "fake", MemoryMax: -1}, cfg, caps); ops.CategoryOf(err) != ops.CategoryInvalidInput {
		t.Fatalf("negative memory_max must be invalid_input, got %v", err)
	}
	if _, err := ResolvePolicy(CreateRequest{Name: "x", Adapter: "fake", PidsMax: -5}, cfg, caps); ops.CategoryOf(err) != ops.CategoryInvalidInput {
		t.Fatalf("negative pids_max must be invalid_input, got %v", err)
	}
	// Stepping down from the interactive default is fine.
	p, err := ResolvePolicy(CreateRequest{Name: "x", Adapter: "fake", Profile: string(backend.ProfileHeadless)}, cfg, caps)
	if err != nil || p.Profile != backend.ProfileHeadless {
		t.Fatalf("headless request under interactive default = %+v %v", p, err)
	}
	// Stepping up from a headless default is an escalation.
	cfg.SandboxDefaults.Profile = string(backend.ProfileHeadless)
	if _, err := ResolvePolicy(CreateRequest{Name: "x", Adapter: "fake", Profile: string(backend.ProfileInteractive)}, cfg, caps); ops.CategoryOf(err) != ops.CategoryPolicy {
		t.Fatalf("interactive request under headless default must be policy_denied, got %v", err)
	}
}

func TestSecretLikeEnvIsRefused(t *testing.T) {
	cfg := config.Default()
	for _, k := range []string{"ANTHROPIC_API_KEY", "OPENAI_API_KEY", "GITHUB_TOKEN", "AWS_SECRET_ACCESS_KEY", "MY_PASSWORD", "NPM_AUTH_TOKEN"} {
		_, err := ResolvePolicy(CreateRequest{Name: "demo", Adapter: "fake", Env: map[string]string{k: "x"}}, cfg, testCaps())
		if ops.CategoryOf(err) != ops.CategoryPolicy || !IsSecretEnvKey(k) {
			t.Errorf("%s must be refused as a credential, got %v", k, err)
		}
	}
	for _, k := range []string{"EDITOR", "GIT_AUTHOR_NAME", "TOKENIZER_MODE", "NODE_OPTIONS"} {
		if IsSecretEnvKey(k) {
			t.Errorf("%s is not a credential", k)
		}
	}
}

// TestEgressModeIsACeilingLikeTheNetworkPolicy: the operator's configuration
// sets what a sandbox may reach at most; a request may stay under it, never
// exceed it. "public" opens the internet through the proxy and is only
// available when the root-owned configuration allows it.
func TestEgressModeIsACeilingLikeTheNetworkPolicy(t *testing.T) {
	cfg := config.Default()
	// Default: allowlist, no ports.
	p, err := ResolvePolicy(CreateRequest{Name: "demo", Adapter: "fake"}, cfg, testCaps())
	if err != nil || p.Egress != backend.EgressAllowlist || len(p.EgressPorts) != 0 {
		t.Fatalf("default = %+v %v", p, err)
	}
	// Requesting public under an allowlist ceiling is an escalation.
	_, err = ResolvePolicy(CreateRequest{Name: "demo", Adapter: "fake", Egress: "public"}, cfg, testCaps())
	if ops.CategoryOf(err) != ops.CategoryPolicy || !strings.Contains(err.Error(), "egress.mode: public") {
		t.Fatalf("public under an allowlist ceiling = %v", err)
	}
	// With the ceiling raised, a request may choose it; the ports come from
	// the configuration, 443 unless the operator lists others.
	cfg.Egress.Mode = "public"
	p, err = ResolvePolicy(CreateRequest{Name: "demo", Adapter: "fake", Egress: "public"}, cfg, testCaps())
	if err != nil || p.Egress != backend.EgressPublic || len(p.EgressPorts) != 1 || p.EgressPorts[0] != 443 {
		t.Fatalf("public = %+v %v", p, err)
	}
	cfg.Egress.PublicPorts = []int{443, 80}
	p, _ = ResolvePolicy(CreateRequest{Name: "demo", Adapter: "fake", Egress: "public"}, cfg, testCaps())
	if len(p.EgressPorts) != 2 {
		t.Fatalf("ports = %v", p.EgressPorts)
	}
	// The ceiling raised does not change the default; a sandbox still has to
	// ask for public, and one that asks for allowlist under a public default
	// tightens, which is always allowed.
	p, _ = ResolvePolicy(CreateRequest{Name: "demo", Adapter: "fake"}, cfg, testCaps())
	if p.Egress != backend.EgressAllowlist {
		t.Fatalf("a raised ceiling must not change the default: %+v", p)
	}
	cfg.SandboxDefaults.Egress = "public"
	p, _ = ResolvePolicy(CreateRequest{Name: "demo", Adapter: "fake"}, cfg, testCaps())
	if p.Egress != backend.EgressPublic {
		t.Fatalf("a public default must apply: %+v", p)
	}
	p, _ = ResolvePolicy(CreateRequest{Name: "demo", Adapter: "fake", Egress: "allowlist"}, cfg, testCaps())
	if p.Egress != backend.EgressAllowlist || len(p.EgressPorts) != 0 {
		t.Fatalf("tightening to allowlist must be allowed: %+v", p)
	}
	if _, err := ResolvePolicy(CreateRequest{Name: "demo", Adapter: "fake", Egress: "open"}, cfg, testCaps()); ops.CategoryOf(err) != ops.CategoryInvalidInput {
		t.Fatalf("unknown mode = %v", err)
	}
}

// TestResolvePolicyValidatesRepositoriesAndTask: the repository list of a
// request is finalized like the CLI does it (https only, safe names, one
// primary) and the task text is bounded (ADR-0015 M10b).
func TestResolvePolicyValidatesRepositoriesAndTask(t *testing.T) {
	cfg := config.Default()
	p, err := ResolvePolicy(CreateRequest{Name: "demo", Adapter: "fake", Repos: []repos.Spec{{Name: "api", URL: "https://github.com/acme/api", Ref: "main"}, {Name: "web", URL: "https://github.com/acme/web"}}, Task: "do it"}, cfg, testCaps())
	if err != nil || len(p.Repos) != 2 || !p.Repos[0].Primary || p.Repos[1].Primary || p.LegacyRepoURL != "" {
		t.Fatalf("policy = %+v %v", p, err)
	}
	for name, req := range map[string]CreateRequest{
		"ssh url":        {Name: "demo", Adapter: "fake", Repos: []repos.Spec{{Name: "api", URL: "git@github.com:acme/api.git"}}},
		"credentials":    {Name: "demo", Adapter: "fake", Repos: []repos.Spec{{Name: "api", URL: "https://u:p@github.com/acme/api"}}},
		"bad name":       {Name: "demo", Adapter: "fake", Repos: []repos.Spec{{Name: "../etc", URL: "https://github.com/acme/api"}}},
		"duplicate":      {Name: "demo", Adapter: "fake", Repos: []repos.Spec{{Name: "api", URL: "https://a/api"}, {Name: "api", URL: "https://b/api"}}},
		"two primaries":  {Name: "demo", Adapter: "fake", Repos: []repos.Spec{{Name: "a", URL: "https://x/a", Primary: true}, {Name: "b", URL: "https://x/b", Primary: true}}},
		"oversized task": {Name: "demo", Adapter: "fake", Task: strings.Repeat("x", MaxTaskBytes+1)},
		"nul in task":    {Name: "demo", Adapter: "fake", Task: "a\x00b"},
		"bad utf8 task":  {Name: "demo", Adapter: "fake", Task: "\xff\xfe"},
	} {
		if _, err := ResolvePolicy(req, cfg, testCaps()); ops.CategoryOf(err) != ops.CategoryInvalidInput {
			t.Errorf("%s: expected invalid_input, got %v", name, err)
		}
	}
	// The stored JSON never carries the legacy key for new policies.
	data, _ := json.Marshal(p)
	if strings.Contains(string(data), "repo_url") {
		t.Fatalf("new policies must not write repo_url: %s", data)
	}
}

// TestResolvePolicyModelComesFromRequestThenConfig: the operator picks the
// model per sandbox or once in the configuration; an empty result leaves the
// agent's own default, and a value that could not travel as a plain token is
// refused.
func TestResolvePolicyModelComesFromRequestThenConfig(t *testing.T) {
	cfg := config.Default()
	p, err := ResolvePolicy(CreateRequest{Name: "demo", Adapter: "fake"}, cfg, testCaps())
	if err != nil || p.Model != "" {
		t.Fatalf("no model anywhere must stay empty: %+v %v", p, err)
	}
	cfg.SandboxDefaults.AgentModel = map[string]string{"fake": "opus-from-config"}
	p, err = ResolvePolicy(CreateRequest{Name: "demo", Adapter: "fake"}, cfg, testCaps())
	if err != nil || p.Model != "opus-from-config" {
		t.Fatalf("the configured default must apply: %+v %v", p, err)
	}
	if p.ModelSource != ModelFromConfig {
		t.Fatalf("the configured default must be recorded as the configuration's: %+v", p)
	}
	p, err = ResolvePolicy(CreateRequest{Name: "demo", Adapter: "fake", Model: "opus-from-flag"}, cfg, testCaps())
	if err != nil || p.Model != "opus-from-flag" || p.ModelSource != ModelFromRequest {
		t.Fatalf("the request must win over the configuration: %+v %v", p, err)
	}
	// A project's default is the request's model with its own source, so a
	// launch through a gateway knows which remediation to name (T-0024);
	// it never applies to a request that runs another agent.
	req := ApplyProjectDefaults(CreateRequest{Name: "demo", Adapter: "fake"}, store.ProjectDefaults{Model: "opus-from-project"})
	p, err = ResolvePolicy(req, cfg, testCaps())
	if err != nil || p.Model != "opus-from-project" || p.ModelSource != ModelFromProject {
		t.Fatalf("the project's default must apply with its source: %+v %v", p, err)
	}
	req = ApplyProjectDefaults(CreateRequest{Name: "demo", Adapter: "fake"}, store.ProjectDefaults{Agent: "other", Model: "opus-from-project"})
	if p, err = ResolvePolicy(req, cfg, testCaps()); err != nil || p.Model != "opus-from-config" || p.ModelSource != ModelFromConfig {
		t.Fatalf("another agent's project model must not apply: %+v %v", p, err)
	}
	if _, err := ResolvePolicy(CreateRequest{Name: "demo", Adapter: "fake", Model: "opus; rm -rf /"}, cfg, testCaps()); err == nil {
		t.Fatal("a model that is not a plain token must be refused")
	}
}

// TestResolvePolicyRepoLimit: a list over repos.MaxRepos is refused unless
// the request lifts the limit, which the daemon does itself for a project's
// stored list.
func TestResolvePolicyRepoLimit(t *testing.T) {
	cfg := config.Default()
	list := make([]repos.Spec, 0, repos.MaxRepos+1)
	for i := 0; i <= repos.MaxRepos; i++ {
		list = append(list, repos.Spec{Name: fmt.Sprintf("r%d", i), URL: fmt.Sprintf("https://github.com/acme/r%d", i)})
	}
	req := CreateRequest{Name: "demo", Adapter: "fake", Repos: list}
	if _, err := ResolvePolicy(req, cfg, testCaps()); ops.CategoryOf(err) != ops.CategoryInvalidInput {
		t.Fatalf("over the limit = %v", err)
	}
	req.NoRepoLimit = true
	p, err := ResolvePolicy(req, cfg, testCaps())
	if err != nil || len(p.Repos) != repos.MaxRepos+1 {
		t.Fatalf("with NoRepoLimit = %d repos, %v", len(p.Repos), err)
	}
}

// The VM profile resolves only when the QEMU backend is enabled; the alias
// "vm" is the same profile, and the policy is interactive (ADR-0037 D8).
func TestResolvePolicyAcceptsTheVMProfileOnlyWithTheQEMUBackend(t *testing.T) {
	cfg := config.Default()
	for _, name := range []string{"vm-isolated", "vm"} {
		if _, err := ResolvePolicy(CreateRequest{Name: "demo", Adapter: "fake", Profile: name}, cfg, testCaps()); ops.CategoryOf(err) != ops.CategoryUnsupported {
			t.Fatalf("%s without the QEMU backend: %v", name, err)
		}
	}
	cfg.Backends.QEMU.Enabled = true
	for _, name := range []string{"vm-isolated", "vm"} {
		p, err := ResolvePolicy(CreateRequest{Name: "demo", Adapter: "fake", Profile: name}, cfg, testCaps())
		if err != nil {
			t.Fatalf("%s with the QEMU backend: %v", name, err)
		}
		if p.Profile != backend.ProfileVMIsolated || !interactive(p) || p.Profile.Backend() != backend.BackendQEMU {
			t.Fatalf("%s resolved to %+v", name, p)
		}
	}
	// The configured default may be the alias too.
	cfg.SandboxDefaults.Profile = "vm"
	if p, err := ResolvePolicy(CreateRequest{Name: "demo", Adapter: "fake"}, cfg, testCaps()); err != nil || p.Profile != backend.ProfileVMIsolated {
		t.Fatalf("default alias: %+v, %v", p, err)
	}
	if _, err := ResolvePolicy(CreateRequest{Name: "demo", Adapter: "fake", Profile: "firecracker"}, cfg, testCaps()); ops.CategoryOf(err) != ops.CategoryInvalidInput {
		t.Fatalf("unknown profile: %v", err)
	}
}

func TestResolvePolicyVMSandboxStartsFromTheGuestImage(t *testing.T) {
	cfg := config.Default()
	cfg.Backends.QEMU.Enabled = true
	p, err := ResolvePolicy(CreateRequest{Name: "demo", Adapter: "fake", Profile: "vm"}, cfg, testCaps())
	if err != nil {
		t.Fatal(err)
	}
	if p.Image != "smith-runtime-vm:ubuntu-26.04-v1" {
		t.Fatalf("a VM sandbox must start from the guest image, got %q", p.Image)
	}
	p, err = ResolvePolicy(CreateRequest{Name: "demo", Adapter: "fake", Profile: "vm", Image: "smith-runtime-vm:custom"}, cfg, testCaps())
	if err != nil || p.Image != "smith-runtime-vm:custom" {
		t.Fatalf("--image wins: %q %v", p.Image, err)
	}
	// A container sandbox keeps the configured reference untouched.
	p, err = ResolvePolicy(CreateRequest{Name: "demo", Adapter: "fake"}, cfg, testCaps())
	if err != nil || p.Image != cfg.SandboxDefaults.Image {
		t.Fatalf("container image = %q %v", p.Image, err)
	}
	// A digest pin names one container build; a VM sandbox then needs --image.
	cfg.SandboxDefaults.Image = "sha256:" + strings.Repeat("a", 64)
	if _, err := ResolvePolicy(CreateRequest{Name: "demo", Adapter: "fake", Profile: "vm"}, cfg, testCaps()); err == nil || ops.CategoryOf(err) != ops.CategoryInvalidInput {
		t.Fatalf("a digest default must refuse a VM create without --image: %v", err)
	}
	if _, err := ResolvePolicy(CreateRequest{Name: "demo", Adapter: "fake", Profile: "vm", Image: "smith-runtime-vm:dev"}, cfg, testCaps()); err != nil {
		t.Fatalf("--image resolves it: %v", err)
	}
}

func TestResolvePolicyVMSandboxGetsTheVMDefaultMemory(t *testing.T) {
	// On the reference host a VM sandbox without --memory-max booted with 40 GiB of
	// guest RAM, the container default (T2, 13 November 2026).
	cfg := config.Default()
	cfg.Backends.QEMU.Enabled = true
	vm, err := ResolvePolicy(CreateRequest{Name: "demo", Adapter: "fake", Profile: "vm"}, cfg, testCaps())
	if err != nil {
		t.Fatal(err)
	}
	if vm.Limits.MemoryMax != int64(8*config.GiB) {
		t.Fatalf("VM default memory = %d", vm.Limits.MemoryMax)
	}
	// A request wins, up to the operator's per-sandbox ceiling.
	vm, err = ResolvePolicy(CreateRequest{Name: "demo", Adapter: "fake", Profile: "vm", MemoryMax: 16 * config.GiB}, cfg, testCaps())
	if err != nil || vm.Limits.MemoryMax != int64(16*config.GiB) {
		t.Fatalf("requested memory = %d %v", vm.Limits.MemoryMax, err)
	}
	if _, err := ResolvePolicy(CreateRequest{Name: "demo", Adapter: "fake", Profile: "vm", MemoryMax: 64 * config.GiB}, cfg, testCaps()); err == nil {
		t.Fatal("a request above the operator ceiling must be refused")
	}
	// The VM default never exceeds the ceiling.
	cfg.Resources.SandboxDefaults.MemoryMax = 4 * config.GiB
	vm, err = ResolvePolicy(CreateRequest{Name: "demo", Adapter: "fake", Profile: "vm"}, cfg, testCaps())
	if err != nil || vm.Limits.MemoryMax != int64(4*config.GiB) {
		t.Fatalf("capped VM memory = %d %v", vm.Limits.MemoryMax, err)
	}
	// A container keeps the container default.
	cfg = config.Default()
	c, err := ResolvePolicy(CreateRequest{Name: "demo", Adapter: "fake"}, cfg, testCaps())
	if err != nil || c.Limits.MemoryMax != int64(40*config.GiB) {
		t.Fatalf("container memory = %d %v", c.Limits.MemoryMax, err)
	}
}
