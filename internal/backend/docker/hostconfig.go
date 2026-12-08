package docker

import (
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/darkodemic/smith/internal/backend"
	"github.com/darkodemic/smith/internal/backend/docker/engine"
	"github.com/darkodemic/smith/internal/ops"
)

// serviceCapabilityAllowlist lists the only capabilities the interactive
// profile may keep for its privileged service parent (handover chapter 11).
// Everything else, including SYS_ADMIN, NET_ADMIN, SYS_PTRACE and NET_RAW,
// is refused.
var serviceCapabilityAllowlist = map[string]bool{
	"SETUID":      true,
	"SETGID":      true,
	"SYS_CHROOT":  true,
	"CHOWN":       true,
	"KILL":        true,
	"AUDIT_WRITE": true,
}

// Sizes of the ephemeral tmpfs mounts.
const (
	tmpSize = "1g"
	runSize = "64m"
	shmSize = 256 << 20
	// minMemory rejects limits too small to boot the supervisor.
	minMemory = 64 << 20
)

var (
	volumeNameRE = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{1,254}$`)
	envKeyRE     = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	unixNameRE   = regexp.MustCompile(`^[a-z_][a-z0-9_-]{0,31}$`)
	imageTagRE   = regexp.MustCompile(`^[a-z0-9]+(?:[._-][a-z0-9]+)*(?:/[a-z0-9]+(?:[._-][a-z0-9]+)*)*:[A-Za-z0-9_][A-Za-z0-9_.-]{0,127}$`)
	idRE         = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,63}$`)
)

func validateIdentity(spec backend.SandboxSpec) error {
	if !idRE.MatchString(spec.SandboxID) {
		return ops.Newf(ops.CategoryInvalidInput, "sandbox ID %q is not a safe identifier", spec.SandboxID)
	}
	if spec.RunID != "" && !idRE.MatchString(spec.RunID) {
		return ops.Newf(ops.CategoryInvalidInput, "run ID %q is not a safe identifier", spec.RunID)
	}
	return nil
}

func validateVolume(v backend.VolumeSpec) error {
	if !volumeNameRE.MatchString(v.Name) {
		return ops.Newf(ops.CategoryInvalidInput, "volume name %q is not valid", v.Name)
	}
	if !filepath.IsAbs(v.MountPath) || filepath.Clean(v.MountPath) != v.MountPath || v.MountPath == "/" {
		return ops.Newf(ops.CategoryInvalidInput, "volume mount path %q must be a clean absolute path", v.MountPath)
	}
	return nil
}

// validateSpec enforces the policy invariants before anything is created.
func validateSpec(spec backend.SandboxSpec, stateDir string) error {
	if err := validateIdentity(spec); err != nil {
		return err
	}
	if spec.RunID == "" {
		return ops.New(ops.CategoryInvalidInput, "run ID is required to provision a runtime")
	}
	if spec.Image == "" {
		return ops.New(ops.CategoryInvalidInput, "image reference is required")
	}
	switch spec.Profile {
	case backend.ProfileInteractive, backend.ProfileHeadless:
	case backend.ProfileVMIsolated:
		return ops.New(ops.CategoryUnsupported, "profile vm-isolated is not implemented by the docker backend and never falls back to a container")
	default:
		return ops.Newf(ops.CategoryInvalidInput, "unknown profile %q", spec.Profile)
	}
	switch spec.Network {
	case backend.NetworkRestrictedEgress, backend.NetworkNoEgress:
	default:
		return ops.Newf(ops.CategoryInvalidInput, "unknown network policy %q", spec.Network)
	}
	if spec.User == "" || !unixNameRE.MatchString(spec.User) {
		return ops.Newf(ops.CategoryInvalidInput, "sandbox user %q is not a valid account name", spec.User)
	}
	if spec.User == "root" {
		return ops.New(ops.CategoryPolicy, "the sandbox user cannot be root")
	}
	if !filepath.IsAbs(spec.Workspace) || !filepath.IsAbs(spec.Home) {
		return ops.New(ops.CategoryInvalidInput, "workspace and home must be absolute paths")
	}
	if len(spec.ServiceCapabilities) > 0 && spec.Profile != backend.ProfileInteractive {
		return ops.Newf(ops.CategoryPolicy, "profile %s keeps no capabilities; %v were requested", spec.Profile, spec.ServiceCapabilities)
	}
	for _, c := range spec.ServiceCapabilities {
		if !serviceCapabilityAllowlist[normalizeCapability(c)] {
			return ops.Newf(ops.CategoryPolicy, "capability %q is not in the service allowlist", c).
				WithRemediation("only SETUID, SETGID, SYS_CHROOT, CHOWN, KILL and AUDIT_WRITE may be kept, and only for the interactive service parent")
		}
	}
	seen := map[string]bool{}
	for _, v := range spec.Volumes {
		if err := validateVolume(v); err != nil {
			return err
		}
		if seen[v.MountPath] {
			return ops.Newf(ops.CategoryInvalidInput, "duplicate mount path %q", v.MountPath)
		}
		seen[v.MountPath] = true
	}
	for _, m := range spec.Mounts {
		if err := validateMount(m, stateDir); err != nil {
			return err
		}
		if seen[m.ContainerPath] {
			return ops.Newf(ops.CategoryInvalidInput, "duplicate mount path %q", m.ContainerPath)
		}
		seen[m.ContainerPath] = true
	}
	for k, v := range spec.Env {
		if !envKeyRE.MatchString(k) {
			return ops.Newf(ops.CategoryInvalidInput, "environment key %q is not valid", k)
		}
		if strings.ContainsAny(v, "\x00\n") {
			return ops.Newf(ops.CategoryInvalidInput, "environment value for %q contains control characters", k)
		}
	}
	for _, s := range append(append([]string(nil), spec.Entrypoint...), spec.Args...) {
		if strings.Contains(s, "\x00") {
			return ops.New(ops.CategoryInvalidInput, "entrypoint or args contain a NUL byte")
		}
	}
	for k, v := range spec.Labels {
		if k == LabelSandbox || k == LabelRun || k == LabelRole || k == LabelInstance {
			return ops.Newf(ops.CategoryInvalidInput, "label %q is owned by the backend", k)
		}
		if strings.ContainsAny(k+v, "\x00\n") {
			return ops.Newf(ops.CategoryInvalidInput, "label %q contains control characters", k)
		}
	}
	l := spec.Limits
	if l.MemoryMax != 0 && l.MemoryMax < minMemory {
		return ops.Newf(ops.CategoryInvalidInput, "memory limit %d is below the %d minimum", l.MemoryMax, minMemory)
	}
	if l.PidsMax < 0 {
		return ops.New(ops.CategoryInvalidInput, "pids limit must not be negative")
	}
	if l.CPUQuota != nil && *l.CPUQuota <= 0 {
		return ops.New(ops.CategoryInvalidInput, "cpu quota must be positive when set")
	}
	if l.CPUWeight < 0 || l.CPUWeight > 10000 {
		return ops.New(ops.CategoryInvalidInput, "cpu weight must be within 0..10000")
	}
	return nil
}

// validateMount allows read-only binds only from inside the state directory.
func validateMount(m backend.MountSpec, stateDir string) error {
	if !filepath.IsAbs(m.HostPath) || filepath.Clean(m.HostPath) != m.HostPath {
		return ops.Newf(ops.CategoryPolicy, "mount source %q must be a clean absolute path", m.HostPath)
	}
	rel, err := filepath.Rel(stateDir, m.HostPath)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, "../") {
		return ops.Newf(ops.CategoryPolicy, "mount source %q is outside the state directory %s", m.HostPath, stateDir).
			WithRemediation("only control-plane material under the state directory may be mounted, always read-only")
	}
	if !filepath.IsAbs(m.ContainerPath) || filepath.Clean(m.ContainerPath) != m.ContainerPath || m.ContainerPath == "/" {
		return ops.Newf(ops.CategoryInvalidInput, "mount target %q must be a clean absolute path", m.ContainerPath)
	}
	return nil
}

// normalizeCapability upper-cases and strips an optional CAP_ prefix.
func normalizeCapability(c string) string {
	c = strings.ToUpper(strings.TrimSpace(c))
	return strings.TrimPrefix(c, "CAP_")
}

// cpuWeightToShares maps a cgroup v2 weight (1..10000) onto Docker's
// CpuShares range (2..262144); the daemon converts it back to a weight.
func cpuWeightToShares(weight int) int64 {
	if weight <= 0 {
		return 0
	}
	return 2 + int64(weight-1)*262142/9999
}

// buildCreateRequest turns a validated spec into the hardened container
// definition. It never publishes ports, never shares host namespaces and
// never mounts anything except the sandbox volumes and read-only material.
func buildCreateRequest(spec backend.SandboxSpec, image, networkID, instanceID, resolvConf string) (engine.ContainerCreateRequest, error) {
	labels := map[string]string{}
	for k, v := range spec.Labels {
		labels[k] = v
	}
	labels[LabelSandbox] = spec.SandboxID
	labels[LabelRun] = spec.RunID
	labels[LabelRole] = RoleSandbox
	labels[LabelInstance] = instanceID

	env := make([]string, 0, len(spec.Env))
	keys := make([]string, 0, len(spec.Env))
	for k := range spec.Env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		env = append(env, k+"="+spec.Env[k])
	}

	mounts := make([]engine.Mount, 0, len(spec.Volumes)+len(spec.Mounts))
	for _, v := range spec.Volumes {
		mounts = append(mounts, engine.Mount{Type: "volume", Source: v.Name, Target: v.MountPath, ReadOnly: v.ReadOnly, VolumeOptions: &engine.VolumeOptions{NoCopy: true}})
	}
	for _, m := range spec.Mounts {
		mounts = append(mounts, engine.Mount{Type: "bind", Source: m.HostPath, Target: m.ContainerPath, ReadOnly: true, BindOptions: &engine.BindOptions{Propagation: "rprivate"}})
	}
	if resolvConf != "" {
		// Over Docker's own resolv.conf: a sandbox has no working resolver
		// by design, and this one says so immediately (SealedResolvConf).
		mounts = append(mounts, engine.Mount{Type: "bind", Source: resolvConf, Target: "/etc/resolv.conf", ReadOnly: true, BindOptions: &engine.BindOptions{Propagation: "rprivate"}})
	}

	capAdd := []string{}
	for _, c := range spec.ServiceCapabilities {
		capAdd = append(capAdd, normalizeCapability(c))
	}
	sort.Strings(capAdd)

	hc := engine.HostConfig{
		Mounts:          mounts,
		NetworkMode:     "none",
		CapAdd:          capAdd,
		CapDrop:         []string{"ALL"},
		SecurityOpt:     []string{"no-new-privileges:true"},
		Privileged:      false,
		ReadonlyRootfs:  true,
		Tmpfs:           map[string]string{"/tmp": "rw,nosuid,nodev,size=" + tmpSize, "/run": "rw,nosuid,nodev,mode=755,size=" + runSize},
		ShmSize:         shmSize,
		PidMode:         "",
		IpcMode:         "private",
		UsernsMode:      "",
		UTSMode:         "",
		CgroupnsMode:    "private",
		AutoRemove:      false,
		PublishAllPorts: false,
		RestartPolicy:   engine.RestartPolicy{Name: "no"},
		Devices:         []any{},
		PortBindings:    map[string]any{},
		Binds:           []string{},
	}
	if spec.Limits.PidsMax > 0 {
		pids := int64(spec.Limits.PidsMax)
		hc.PidsLimit = &pids
	}
	if spec.Limits.MemoryMax > 0 {
		hc.Memory = spec.Limits.MemoryMax
		// Same value for swap: the container gets no swap of its own; the
		// aggregate swap policy is decided on the slice.
		hc.MemorySwap = spec.Limits.MemoryMax
	}
	if spec.Limits.CPUQuota != nil {
		hc.CPUPeriod = 100000
		hc.CPUQuota = int64(*spec.Limits.CPUQuota * 100000)
	}
	if spec.Limits.CPUWeight > 0 {
		hc.CPUShares = cpuWeightToShares(spec.Limits.CPUWeight)
	}

	var netCfg *engine.NetworkingConfig
	if spec.Network == backend.NetworkRestrictedEgress {
		if networkID == "" {
			return engine.ContainerCreateRequest{}, ops.New(ops.CategoryInternal, "restricted egress requires a sandbox network")
		}
		hc.NetworkMode = networkName(spec.SandboxID)
		netCfg = &engine.NetworkingConfig{EndpointsConfig: map[string]*engine.EndpointSettings{
			networkName(spec.SandboxID): {NetworkID: networkID},
		}}
	}

	req := engine.ContainerCreateRequest{
		Hostname:         "smith-" + shortID(spec.SandboxID),
		User:             "",
		Env:              env,
		Cmd:              spec.Args,
		Entrypoint:       spec.Entrypoint,
		Image:            image,
		WorkingDir:       spec.Workspace,
		Labels:           labels,
		Tty:              false,
		OpenStdin:        false,
		StopSignal:       "SIGTERM",
		HostConfig:       hc,
		NetworkingConfig: netCfg,
	}
	// Headless runtimes never run anything as root: pin the container user.
	if spec.Profile == backend.ProfileHeadless {
		req.User = spec.User
	}
	return req, nil
}
