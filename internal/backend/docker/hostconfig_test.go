package docker

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/darkodemic/smith/internal/backend"
	"github.com/darkodemic/smith/internal/backend/docker/engine"
	"github.com/darkodemic/smith/internal/ops"
)

const stateDir = "/var/lib/smith"

func baseSpec() backend.SandboxSpec {
	quota := 2.0
	return backend.SandboxSpec{
		SandboxID: "0d1b4a2c-1111-4222-8333-444455556666",
		RunID:     "run-0001",
		Name:      "demo",
		Image:     "smith-runtime-headless:dev",
		Profile:   backend.ProfileHeadless,
		Network:   backend.NetworkNoEgress,
		User:      "dev",
		Workspace: "/workspace",
		Home:      "/home/dev",
		Volumes: []backend.VolumeSpec{
			{Name: "smith-ws-1", MountPath: "/workspace"},
			{Name: "smith-home-1", MountPath: "/home/dev"},
		},
		Env:    map[string]string{"LANG": "C.UTF-8"},
		Limits: backend.ResourceLimits{MemoryMax: 2 << 30, PidsMax: 512, CPUQuota: &quota, CPUWeight: 100},
		Labels: map[string]string{"project": "demo"},
		Args:   []string{"sleep", "infinity"},
	}
}

func TestValidateSpecAcceptsHeadlessBase(t *testing.T) {
	if err := validateSpec(baseSpec(), stateDir); err != nil {
		t.Fatalf("validateSpec: %v", err)
	}
}

func TestValidateSpecPolicyDenials(t *testing.T) {
	cases := map[string]func(*backend.SandboxSpec){
		"headless with caps": func(s *backend.SandboxSpec) { s.ServiceCapabilities = []string{"SETUID"} },
		"cap outside allowlist": func(s *backend.SandboxSpec) {
			s.Profile = backend.ProfileInteractive
			s.ServiceCapabilities = []string{"SYS_ADMIN"}
		},
		"net_admin": func(s *backend.SandboxSpec) {
			s.Profile = backend.ProfileInteractive
			s.ServiceCapabilities = []string{"CAP_NET_ADMIN"}
		},
		"mount outside state": func(s *backend.SandboxSpec) {
			s.Mounts = []backend.MountSpec{{HostPath: "/home/alice/.ssh", ContainerPath: "/run/x"}}
		},
		"mount traversal": func(s *backend.SandboxSpec) {
			s.Mounts = []backend.MountSpec{{HostPath: stateDir + "/../etc", ContainerPath: "/run/x"}}
		},
		"mount state root": func(s *backend.SandboxSpec) {
			s.Mounts = []backend.MountSpec{{HostPath: stateDir, ContainerPath: "/run/x"}}
		},
		"root user": func(s *backend.SandboxSpec) { s.User = "root" },
	}
	for name, mutate := range cases {
		s := baseSpec()
		mutate(&s)
		err := validateSpec(s, stateDir)
		if ops.CategoryOf(err) != ops.CategoryPolicy {
			t.Errorf("%s: err = %v, want policy_denied", name, err)
		}
	}
}

func TestValidateSpecInputErrors(t *testing.T) {
	cases := map[string]func(*backend.SandboxSpec){
		"bad sandbox id": func(s *backend.SandboxSpec) { s.SandboxID = "../x" },
		"missing run":    func(s *backend.SandboxSpec) { s.RunID = "" },
		"bad network":    func(s *backend.SandboxSpec) { s.Network = "open" },
		"bad profile":    func(s *backend.SandboxSpec) { s.Profile = "container-yolo" },
		"bad volume":     func(s *backend.SandboxSpec) { s.Volumes[0].Name = "-x" },
		"relative mount": func(s *backend.SandboxSpec) { s.Volumes[0].MountPath = "workspace" },
		"dup mount":      func(s *backend.SandboxSpec) { s.Volumes[1].MountPath = "/workspace" },
		"bad env key":    func(s *backend.SandboxSpec) { s.Env = map[string]string{"A=B": "c"} },
		"env newline":    func(s *backend.SandboxSpec) { s.Env = map[string]string{"A": "b\nc"} },
		"reserved label": func(s *backend.SandboxSpec) { s.Labels = map[string]string{"smith.role": "x"} },
		"tiny memory":    func(s *backend.SandboxSpec) { s.Limits.MemoryMax = 1 << 20 },
		"nul in args":    func(s *backend.SandboxSpec) { s.Args = []string{"a\x00b"} },
	}
	for name, mutate := range cases {
		s := baseSpec()
		mutate(&s)
		err := validateSpec(s, stateDir)
		if ops.CategoryOf(err) != ops.CategoryInvalidInput {
			t.Errorf("%s: err = %v, want invalid_input", name, err)
		}
	}
}

func TestVMProfileIsUnsupportedNotFallback(t *testing.T) {
	s := baseSpec()
	s.Profile = backend.ProfileVMIsolated
	if err := validateSpec(s, stateDir); ops.CategoryOf(err) != ops.CategoryUnsupported {
		t.Fatalf("err = %v", err)
	}
}

func TestBuildCreateRequestHardening(t *testing.T) {
	s := baseSpec()
	s.Mounts = []backend.MountSpec{{HostPath: filepath.Join(stateDir, "identities", "s1"), ContainerPath: "/run/smith-identity"}}
	req, err := buildCreateRequest(s, "ubuntu@sha256:abc", "", "inst-1", "")
	if err != nil {
		t.Fatal(err)
	}
	hc := req.HostConfig
	if hc.Privileged || !hc.ReadonlyRootfs || hc.NetworkMode != "none" || hc.PublishAllPorts || len(hc.PortBindings) != 0 {
		t.Fatalf("host config not hardened: %+v", hc)
	}
	if len(hc.CapDrop) != 1 || hc.CapDrop[0] != "ALL" || len(hc.CapAdd) != 0 {
		t.Fatalf("caps = drop %v add %v", hc.CapDrop, hc.CapAdd)
	}
	if hc.PidMode != "" || hc.UsernsMode != "" || hc.UTSMode != "" || hc.IpcMode != "private" || hc.CgroupnsMode != "private" {
		t.Fatalf("namespaces = %+v", hc)
	}
	if strings.Join(hc.SecurityOpt, ",") != "no-new-privileges:true" {
		t.Fatalf("security opt = %v", hc.SecurityOpt)
	}
	if hc.Tmpfs["/tmp"] == "" || hc.Tmpfs["/run"] == "" || hc.ShmSize == 0 {
		t.Fatalf("tmpfs = %v shm=%d", hc.Tmpfs, hc.ShmSize)
	}
	if hc.PidsLimit == nil || *hc.PidsLimit != 512 || hc.Memory != 2<<30 || hc.MemorySwap != 2<<30 || hc.CPUQuota != 200000 || hc.CPUPeriod != 100000 || hc.CPUShares == 0 {
		t.Fatalf("limits = %+v", hc)
	}
	if len(hc.Mounts) != 3 {
		t.Fatalf("mounts = %+v", hc.Mounts)
	}
	for _, m := range hc.Mounts {
		if m.Type == "bind" && (!m.ReadOnly || m.Target != "/run/smith-identity") {
			t.Fatalf("bind mount not read-only: %+v", m)
		}
		if m.Type == "volume" && m.VolumeOptions == nil {
			t.Fatalf("volume mount without options: %+v", m)
		}
	}
	if req.Labels[LabelSandbox] != s.SandboxID || req.Labels[LabelRun] != s.RunID || req.Labels[LabelRole] != RoleSandbox || req.Labels[LabelInstance] != "inst-1" || req.Labels["project"] != "demo" {
		t.Fatalf("labels = %v", req.Labels)
	}
	if req.Image != "ubuntu@sha256:abc" || req.User != "dev" || req.WorkingDir != "/workspace" || strings.Join(req.Env, ",") != "LANG=C.UTF-8" {
		t.Fatalf("request = %+v", req)
	}
	if req.NetworkingConfig != nil {
		t.Fatal("no-egress runtime must not join a network")
	}
}

func TestBuildCreateRequestRestrictedEgressJoinsSandboxNetwork(t *testing.T) {
	s := baseSpec()
	s.Profile = backend.ProfileInteractive
	s.Network = backend.NetworkRestrictedEgress
	s.ServiceCapabilities = []string{"cap_setuid", "SETGID", "sys_chroot"}
	req, err := buildCreateRequest(s, "img", "netid", "inst", "")
	if err != nil {
		t.Fatal(err)
	}
	if req.HostConfig.NetworkMode != networkName(s.SandboxID) {
		t.Fatalf("network mode = %q", req.HostConfig.NetworkMode)
	}
	if req.NetworkingConfig == nil || req.NetworkingConfig.EndpointsConfig[networkName(s.SandboxID)].NetworkID != "netid" {
		t.Fatalf("networking config = %+v", req.NetworkingConfig)
	}
	if strings.Join(req.HostConfig.CapAdd, ",") != "SETGID,SETUID,SYS_CHROOT" {
		t.Fatalf("cap add = %v", req.HostConfig.CapAdd)
	}
	if req.User != "" {
		t.Fatalf("interactive runtime must let the supervisor drop privileges, got user %q", req.User)
	}
	if _, err := buildCreateRequest(s, "img", "", "inst", ""); err == nil {
		t.Fatal("restricted egress without a network must fail")
	}
}

func TestCPUWeightToShares(t *testing.T) {
	if cpuWeightToShares(0) != 0 || cpuWeightToShares(1) != 2 || cpuWeightToShares(10000) != 262144 {
		t.Fatalf("shares: %d %d %d", cpuWeightToShares(0), cpuWeightToShares(1), cpuWeightToShares(10000))
	}
}

func TestSeedNameAndSanitize(t *testing.T) {
	if seedName("/home/dev") != "home-dev" || seedName("/workspace") != "workspace" {
		t.Fatal("seedName mapping changed")
	}
	if sanitizeName("a b/c") != "a-b-c" || sanitizeName("") != "x" {
		t.Fatal("sanitizeName mapping changed")
	}
	if containerName("r1") != "smith-run-r1" || networkName("s1") != "smith-net-s1" {
		t.Fatal("naming changed")
	}
}

func TestNewValidatesOptions(t *testing.T) {
	if _, err := New(Options{Endpoint: "tcp://1.2.3.4:2375", StateDir: stateDir}); ops.CategoryOf(err) != ops.CategoryPolicy {
		t.Fatalf("tcp endpoint: %v", err)
	}
	if _, err := New(Options{Endpoint: "unix:///run/user/1000/docker.sock", StateDir: "relative"}); ops.CategoryOf(err) != ops.CategoryInvalidInput {
		t.Fatalf("relative state dir: %v", err)
	}
	b, err := New(Options{Endpoint: "unix:///run/user/1000/docker.sock", ExpectedDaemonUID: 1000, StateDir: stateDir})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(b.String(), "uid=1000") {
		t.Fatalf("String() = %q", b.String())
	}
}

func TestInitHelperNameIsUniquePerCall(t *testing.T) {
	a := initHelperName("11111111-1111-4111-8111-111111111111", time.Unix(1, 0))
	b := initHelperName("11111111-1111-4111-8111-111111111111", time.Unix(1, 1))
	if a == b || !strings.HasPrefix(a, "smith-init-11111111-") {
		t.Fatalf("helper names = %s %s", a, b)
	}
}

// TestBuildCreateRequestMountsTheSealedResolvConf pins the fail-fast DNS
// posture: a sandbox's resolv.conf is the sealed file mounted read-only over
// Docker's, so a lookup fails at once instead of waiting for an embedded
// resolver whose upstream the egress rule drops.
func TestBuildCreateRequestMountsTheSealedResolvConf(t *testing.T) {
	s := baseSpec()
	req, err := buildCreateRequest(s, "img", "", "inst", "/var/lib/smith/resolv.conf.sealed")
	if err != nil {
		t.Fatal(err)
	}
	var found *engine.Mount
	for i := range req.HostConfig.Mounts {
		if req.HostConfig.Mounts[i].Target == "/etc/resolv.conf" {
			found = &req.HostConfig.Mounts[i]
		}
	}
	if found == nil {
		t.Fatalf("no resolv.conf mount: %+v", req.HostConfig.Mounts)
	}
	if found.Type != "bind" || !found.ReadOnly || found.Source != "/var/lib/smith/resolv.conf.sealed" {
		t.Fatalf("resolv.conf mount = %+v", found)
	}
	// Without a sealed file nothing is mounted, so the fake and older
	// callers are unaffected.
	plain, err := buildCreateRequest(s, "img", "", "inst", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range plain.HostConfig.Mounts {
		if m.Target == "/etc/resolv.conf" {
			t.Fatal("no mount expected without a sealed file")
		}
	}
	// The content itself names the sandbox's own loopback and one short
	// attempt: measured to fail in milliseconds on glibc and musl alike.
	if !strings.Contains(SealedResolvConf, "nameserver 127.0.0.1\n") || !strings.Contains(SealedResolvConf, "options timeout:1 attempts:1\n") {
		t.Fatalf("sealed resolv.conf = %q", SealedResolvConf)
	}
	dir := t.TempDir()
	path, err := ensureSealedResolvConf(dir)
	if err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(path)
	if err != nil || st.Mode().Perm() != 0o644 {
		t.Fatalf("sealed file = %v %v", st, err)
	}
	if again, _ := ensureSealedResolvConf(dir); again != path {
		t.Fatal("ensure must be idempotent")
	}
}
