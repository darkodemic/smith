package sandbox

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/darkodemic/smith/internal/backend"
	"github.com/darkodemic/smith/internal/config"
	"github.com/darkodemic/smith/internal/gitident"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/repos"
)

// CreateRequest is what a client asks for. Every field can only tighten the
// operator defaults; the escalation knobs exist so that a request coming
// from an agent-controlled source is rejected explicitly instead of being
// silently ignored (A16).
type CreateRequest struct {
	Name    string `json:"name"`
	Project string `json:"project,omitempty"`
	// Repos are the repositories the sandbox clones into its workspace at
	// the first start (ADR-0015 Decision 1). Empty with a registered
	// Project means the project's list applies; an explicit list overrides
	// it. The daemon validates the list again whatever the client sent.
	Repos []repos.Spec `json:"repos,omitempty"`
	// NoRepoLimit lifts repos.MaxRepos for Repos (--no-repo-limit). The
	// daemon sets it itself when Repos is the project's stored list, which
	// was counted when the project took it.
	NoRepoLimit bool `json:"no_repo_limit,omitempty"`
	// Task is the operator's task text, handed to the agent as the first
	// prompt of the conversation (ADR-0015 Decision 3). It is bounded by
	// MaxTaskBytes and never enters the container environment.
	Task    string `json:"task,omitempty"`
	Adapter string `json:"adapter"`
	// Model is the model the agent starts with; empty takes
	// sandbox_defaults.agent_model[adapter] from the configuration, and
	// when that is empty too the adapter's own default. It applies to a new
	// conversation only: a resumed one keeps the model it last used.
	Model   string `json:"model,omitempty"`
	Profile string `json:"profile,omitempty"`
	// Terminal names the terminal provider of an interactive sandbox,
	// herdr-tui or herdr-core (ADR-0038 D3); empty means the project's
	// default, else the configuration's.
	Terminal string `json:"terminal,omitempty"`
	// terminalFromProject is set inside the daemon when Terminal was
	// filled from the project's defaults rather than asked for.
	terminalFromProject bool
	Network             string `json:"network,omitempty"`
	// Egress selects the egress mode, "allowlist" or "public", within the
	// operator's ceiling (egress.mode in the configuration).
	Egress string            `json:"egress,omitempty"`
	Image  string            `json:"image,omitempty"`
	Env    map[string]string `json:"env,omitempty"`
	// Setup names the agent setup (NAME or NAME@REV, ADR-0025 D8); NoSetup
	// asks for none, whatever the project, the repository or the default say.
	Setup   string `json:"setup,omitempty"`
	NoSetup bool   `json:"no_setup,omitempty"`
	// Rotation is the sandbox's own account rotation, "on" or "off" over
	// the project's (ADR-0026 D8); empty follows the project.
	Rotation string `json:"rotation,omitempty"`
	// setupSource records where Setup came from inside the daemon.
	setupSource string
	// modelSource records where Model came from inside the daemon
	// (ModelFromProject when the project's defaults filled it); empty is
	// the request's own.
	modelSource string
	MemoryMax   config.ByteSize `json:"memory_max,omitempty"`
	PidsMax     int             `json:"pids_max,omitempty"`
	CPUQuota    *float64        `json:"cpu_quota,omitempty"`
	// GitIdentity is the operator's own git identity, read by the CLI in
	// the bound folder (ADR-0021 D6). It is the sandbox's default identity
	// when the project's git-forge profiles do not agree on one.
	GitIdentity *gitident.Identity `json:"git_identity,omitempty"`

	Privileged        bool     `json:"privileged,omitempty"`
	HostMounts        []string `json:"host_mounts,omitempty"`
	HostNamespaces    bool     `json:"host_namespaces,omitempty"`
	ExtraRuntimeArgs  []string `json:"extra_runtime_args,omitempty"`
	ExtraCapabilities []string `json:"extra_capabilities,omitempty"`
	RuntimeSocket     bool     `json:"runtime_socket,omitempty"`
}

// Policy is the resolved, effective policy of a sandbox. It is stored as JSON
// with the sandbox and copied into every run.
// Where a policy's start model came from (Policy.ModelSource): the create
// request (`--model`), the project's defaults or the configuration
// (sandbox_defaults.agent_model). ModelFromProfile is recorded by a launch
// through a gateway whose route did not know the configured model: the
// agent then started with the route's primary (StartModel).
const (
	ModelFromRequest = "request"
	ModelFromProject = "project"
	ModelFromConfig  = "config"
	ModelFromProfile = "profile"
)

type Policy struct {
	Profile backend.Profile       `json:"profile"`
	Network backend.NetworkPolicy `json:"network"`
	// Terminal is the terminal provider the sandbox was created with
	// (ADR-0038 D3), resolved once and used at every start. Empty for a
	// headless sandbox, and in policies recorded before the field existed,
	// which read as Herdr TUI (TerminalProvider).
	Terminal string `json:"terminal,omitempty"`
	// Egress is the resolved egress mode; empty in policies recorded before
	// the mode existed, which reads as the allowlist.
	Egress backend.EgressMode `json:"egress,omitempty"`
	// EgressPorts are the ports the public mode admits; empty otherwise.
	EgressPorts []int                  `json:"egress_ports,omitempty"`
	Image       string                 `json:"image"`
	User        string                 `json:"user"`
	Workspace   string                 `json:"workspace"`
	Home        string                 `json:"home"`
	Limits      backend.ResourceLimits `json:"limits"`
	Env         map[string]string      `json:"env,omitempty"`
	// Repos is the validated repository list the workspace init clones at
	// the first start, in order, with exactly one primary when not empty.
	Repos []repos.Spec `json:"repos,omitempty"`
	// Model is the resolved model identifier the adapter passes to the
	// agent; empty leaves the agent's own default.
	Model string `json:"model,omitempty"`
	// ModelSource says where Model came from: ModelFromRequest,
	// ModelFromProject or ModelFromConfig. A launch through a gateway whose
	// route does not know the model decides by it whether the model is
	// dropped (the configuration is set for the official API) or the
	// launch refused (T-0024). Empty in policies recorded before it
	// existed; those are treated like the configuration's, dropped with a
	// warning and never refused, since a sandbox's model cannot be changed
	// afterwards.
	ModelSource string `json:"model_source,omitempty"`
	// GitIdentity is the operator's git identity from the create request
	// (ADR-0021 D6), kept so every start applies it again.
	GitIdentity *gitident.Identity `json:"git_identity,omitempty"`
	// LegacyRepoURL is the pre-ADR-0015 `repo_url` key of stored policies.
	// It was never consumed by anything; on load it is mapped to a single
	// Repos entry by normalizeLegacyRepo and cleared, so a sandbox created
	// with the old `smith create --repo URL` gets its clone at the next
	// start. Nothing writes it any more.
	LegacyRepoURL string `json:"repo_url,omitempty"`
}

// TerminalProvider names the terminal provider of the sandbox: the recorded
// one, Herdr TUI for an interactive policy recorded before there was a
// choice, and none for a headless sandbox.
func (p Policy) TerminalProvider() string {
	switch {
	case !p.Profile.Interactive():
		return ""
	case p.Terminal == "":
		return config.TerminalHerdrTUI
	}
	return p.Terminal
}

// resolveTerminal picks the terminal provider of a new sandbox (ADR-0038
// D3): the request's, else the project's default, else the configuration's.
// A headless sandbox runs no terminal. Whether the sandbox's image can run
// the terminal is checked against the image, not here (requireTerminalImage).
func resolveTerminal(req CreateRequest, cfg *config.Config, profile backend.Profile) (string, error) {
	asked := req.Terminal != "" && !req.terminalFromProject
	if req.Terminal != "" && !config.IsTerminalProvider(req.Terminal) {
		return "", ops.Newf(ops.CategoryInvalidInput, "unknown terminal %q", req.Terminal).
			WithRemediation("terminals: " + strings.Join(config.TerminalProviders(), ", "))
	}
	if !profile.Interactive() {
		if asked {
			return "", ops.Newf(ops.CategoryInvalidInput, "profile %s runs no terminal, so --terminal %s does not apply", string(profile), req.Terminal).
				WithRemediation("leave --terminal out, or create the sandbox with --profile container-interactive")
		}
		return "", nil
	}
	name := cfg.Terminal.Provider
	if req.Terminal != "" {
		name = req.Terminal
	}
	if name == "" {
		name = config.TerminalHerdrTUI
	}
	return name, nil
}

// MaxTaskBytes bounds the task text. The CLI enforces the same limit before
// sending; the daemon enforces it again because a client is not trusted.
const MaxTaskBytes = 256 << 10

// normalizeLegacyRepo maps a stored `repo_url` onto Repos when the policy has
// no list of its own. A legacy URL that does not validate is dropped with
// the reason returned, so a stored policy never fails to load over it.
func (p *Policy) normalizeLegacyRepo() (dropped string) {
	if p.LegacyRepoURL == "" {
		return ""
	}
	legacy := p.LegacyRepoURL
	p.LegacyRepoURL = ""
	if len(p.Repos) > 0 {
		return ""
	}
	spec, err := repos.ParseFlag(legacy)
	if err != nil {
		return legacy + ": " + err.Error()
	}
	list, err := repos.Finalize([]repos.Spec{spec}, "")
	if err != nil {
		return legacy + ": " + err.Error()
	}
	p.Repos = list
	return ""
}

// ValidateTask checks the task text: bounded, valid UTF-8, no NUL bytes.
func ValidateTask(task string) error {
	if len(task) > MaxTaskBytes {
		return ops.Newf(ops.CategoryInvalidInput, "task text is %d bytes; at most %d are accepted", len(task), MaxTaskBytes).
			WithRemediation("shorten the task or put the details into the repository and refer to them")
	}
	if !utf8.ValidString(task) {
		return ops.New(ops.CategoryInvalidInput, "task text is not valid UTF-8")
	}
	if strings.ContainsRune(task, 0) {
		return ops.New(ops.CategoryInvalidInput, "task text contains a NUL byte")
	}
	return nil
}

// InteractiveServiceCapabilities is the list of capabilities kept for the
// privileged service parent in the interactive profile (handover 11). The
// backend validates it against its own allowlist; P0 spikes may shrink or
// extend it with evidence. SETUID, SETGID, SYS_CHROOT and CHOWN are what sshd
// needs. KILL lets the supervisor, which runs as container root, stop the
// Herdr server it started as dev: without it the stop signal is refused and
// every interactive stop waited for the runtime kill (ADR-0029, T-0002).
var InteractiveServiceCapabilities = []string{"SETUID", "SETGID", "SYS_CHROOT", "CHOWN", "KILL"}

var (
	nameRE   = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)
	envKeyRE = regexp.MustCompile(`^[A-Z][A-Z0-9_]*$`)
	// secretEnvRE names environment variables that carry credentials for
	// model providers, clouds and forges. They never belong in a sandbox
	// request: they would land in the container configuration and in every
	// process of the runtime. Credentials arrive through auth profiles
	// (docs/specs/pre-v1-auth) instead.
	secretEnvRE = regexp.MustCompile(`(?i)^(ANTHROPIC_(API_KEY|AUTH_TOKEN)|CLAUDE_CODE_OAUTH_TOKEN|OPENAI_API_KEY|AZURE_OPENAI_API_KEY|GEMINI_API_KEY|GOOGLE_API_KEY|AWS_(ACCESS_KEY_ID|SECRET_ACCESS_KEY|SANDBOX_TOKEN)|GOOGLE_APPLICATION_CREDENTIALS|GITHUB_TOKEN|GH_TOKEN|GITLAB_TOKEN|NPM_TOKEN|PYPI_TOKEN|DOCKER_PASSWORD|.*_(SECRET|SECRET_KEY|PASSWORD|PRIVATE_KEY|API_KEY|ACCESS_TOKEN|AUTH_TOKEN|REFRESH_TOKEN))$`)
)

// IsSecretEnvKey reports whether an environment variable name looks like a
// credential that must not be placed in a sandbox request.
func IsSecretEnvKey(k string) bool { return secretEnvRE.MatchString(k) }

// ValidateName accepts DNS-label style sandbox names. Anything else, including
// shell metacharacters or path separators, is invalid input (A13).
func ValidateName(name string) error {
	if !nameRE.MatchString(name) {
		return ops.Newf(ops.CategoryInvalidInput, "sandbox name %q must match %s", name, nameRE.String()).
			WithRemediation("use lowercase letters, digits and dashes, starting with a letter or digit")
	}
	if strings.Trim(name, "0123456789") == "" {
		// A bare number is the short form of `<project>-N` on the command
		// line (ADR-0018 D3); a sandbox named that way could never be
		// addressed in a project context.
		return ops.Newf(ops.CategoryInvalidInput, "sandbox name %q is a bare number, which the command line reads as a sandbox number", name).
			WithRemediation("include a letter in the name, or leave the name out in a project context to get <project>-N")
	}
	return nil
}

// ResolvePolicy merges a request with the operator defaults. Requests may only
// tighten limits and network policy; any attempt to escalate is a policy
// error, an unavailable profile is unsupported, and a backend that does not
// meet the profile requirements is a failed precondition.
func ResolvePolicy(req CreateRequest, cfg *config.Config, caps backend.Capabilities) (Policy, error) {
	var problems []string
	deny := func(format string, args ...any) { problems = append(problems, fmt.Sprintf(format, args...)) }

	if req.Privileged {
		deny("privileged mode is never granted")
	}
	if len(req.HostMounts) > 0 {
		deny("host mounts are never granted")
	}
	if req.HostNamespaces {
		deny("host namespaces are never granted")
	}
	if len(req.ExtraRuntimeArgs) > 0 {
		deny("extra runtime arguments are not accepted from requests")
	}
	if len(req.ExtraCapabilities) > 0 {
		deny("additional capabilities are not accepted from requests")
	}
	if req.RuntimeSocket {
		deny("the runtime socket is never mounted into a sandbox")
	}

	defaults := cfg.SandboxDefaults
	res := cfg.Resources.SandboxDefaults

	profile, known := backend.NormalizeProfile(defaults.Profile)
	if !known {
		return Policy{}, ops.Newf(ops.CategoryInvalidInput, "unknown profile %q in sandbox_defaults.profile", defaults.Profile)
	}
	if req.Profile != "" {
		requested, known := backend.NormalizeProfile(req.Profile)
		if !known {
			return Policy{}, ops.Newf(ops.CategoryInvalidInput, "unknown profile %q", req.Profile).
				WithRemediation("profiles: " + profileNames())
		}
		// The interactive profile keeps service capabilities and runs sshd;
		// a request may only step down to headless, never up from it. The
		// VM is a different backend, not a raised container (ADR-0037 D8).
		if requested == backend.ProfileInteractive && profile == backend.ProfileHeadless {
			deny("profile cannot be raised from container-headless to container-interactive")
		}
		profile = requested
	}
	switch profile {
	case backend.ProfileInteractive, backend.ProfileHeadless:
	case backend.ProfileVMIsolated:
		if !cfg.Backends.QEMU.Enabled {
			return Policy{}, ops.New(ops.CategoryUnsupported, "profile vm-isolated needs the QEMU backend, which is not enabled on this host").
				WithRemediation("set backends.qemu.enabled: true in the configuration (ADR-0037) and restart smithd, or use container-interactive; the VM backend never falls back to a container")
		}
	default:
		return Policy{}, ops.Newf(ops.CategoryInvalidInput, "unknown profile %q", string(profile))
	}

	network := backend.NetworkPolicy(defaults.Network)
	if req.Network != "" {
		requested := backend.NetworkPolicy(req.Network)
		switch requested {
		case backend.NetworkNoEgress:
			network = requested
		case backend.NetworkRestrictedEgress:
			if network == backend.NetworkNoEgress {
				deny("network policy cannot be relaxed from no-egress to restricted-egress")
			}
		default:
			return Policy{}, ops.Newf(ops.CategoryInvalidInput, "unknown network policy %q", req.Network)
		}
	}

	// The egress mode follows the same rule as the network policy: the
	// operator's configuration is a ceiling a request may only stay under.
	egress := backend.EgressAllowlist
	if defaults.Egress != "" {
		egress = backend.EgressMode(defaults.Egress)
	}
	if req.Egress != "" {
		switch requested := backend.EgressMode(req.Egress); requested {
		case backend.EgressAllowlist:
			egress = requested
		case backend.EgressPublic:
			if cfg.Egress.Mode != string(backend.EgressPublic) {
				deny("egress mode public exceeds the operator ceiling; set egress.mode: public in the configuration to allow it")
			}
			egress = requested
		default:
			return Policy{}, ops.Newf(ops.CategoryInvalidInput, "unknown egress mode %q", req.Egress)
		}
	}
	var egressPorts []int
	if egress == backend.EgressPublic {
		egressPorts = cfg.Egress.PublicPortsOrDefault()
	}

	limits := backend.ResourceLimits{
		MemoryMax: int64(res.MemoryMax),
		PidsMax:   res.PidsMax,
		CPUQuota:  res.CPUQuota,
		CPUWeight: 100,
	}
	if profile.Backend() == backend.BackendQEMU && req.MemoryMax == 0 {
		// For a VM the limit is the guest's RAM (ADR-0037 D5), so a sandbox
		// that names none gets the VM default, never above the operator's
		// per-sandbox ceiling.
		if d := int64(cfg.Backends.QEMU.DefaultMemory); d > 0 && d < limits.MemoryMax {
			limits.MemoryMax = d
		}
	}
	if req.MemoryMax != 0 {
		switch {
		case int64(req.MemoryMax) < 0:
			return Policy{}, ops.New(ops.CategoryInvalidInput, "memory_max must be positive")
		case int64(req.MemoryMax) > limits.MemoryMax:
			deny("memory_max %s exceeds the operator default %s", req.MemoryMax, res.MemoryMax)
		default:
			limits.MemoryMax = int64(req.MemoryMax)
		}
	}
	if req.PidsMax != 0 {
		switch {
		case req.PidsMax < 0:
			return Policy{}, ops.New(ops.CategoryInvalidInput, "pids_max must be positive")
		case req.PidsMax > limits.PidsMax:
			deny("pids_max %d exceeds the operator default %d", req.PidsMax, res.PidsMax)
		default:
			limits.PidsMax = req.PidsMax
		}
	}
	if req.CPUQuota != nil {
		switch {
		case *req.CPUQuota <= 0:
			return Policy{}, ops.New(ops.CategoryInvalidInput, "cpu_quota must be positive")
		case res.CPUQuota != nil && *req.CPUQuota > *res.CPUQuota:
			deny("cpu_quota %v exceeds the operator default %v", *req.CPUQuota, *res.CPUQuota)
		default:
			q := *req.CPUQuota
			limits.CPUQuota = &q
		}
	}

	env, err := validateEnv(req.Env)
	if err != nil {
		return Policy{}, err
	}
	if err := repos.CheckCount(len(req.Repos), req.NoRepoLimit); err != nil {
		return Policy{}, err
	}
	repoList, err := repos.Finalize(req.Repos, "")
	if err != nil {
		return Policy{}, err
	}
	if err := ValidateTask(req.Task); err != nil {
		return Policy{}, err
	}
	var gitID *gitident.Identity
	if req.GitIdentity != nil {
		// A client is not trusted: the identity ends up in a git
		// configuration file and in every commit.
		if err := req.GitIdentity.Validate(); err != nil {
			return Policy{}, err
		}
		id := *req.GitIdentity
		gitID = &id
	}

	if len(problems) > 0 {
		return Policy{}, ops.New(ops.CategoryPolicy, "request escalates beyond operator policy:\n  - "+strings.Join(problems, "\n  - ")).
			WithRemediation("remove the escalating fields; operator policy is changed in the configuration file, not per request")
	}

	if caps.Backend != cfg.Runtime.Backend || !caps.Rootless {
		return Policy{}, ops.Newf(ops.CategoryPrecondition, "backend %q (rootless=%v) does not satisfy profile %s", caps.Backend, caps.Rootless, string(profile)).
			WithRemediation("run smith doctor; only the dedicated rootless daemon is accepted")
	}

	image := defaults.Image
	if profile.Backend() == backend.BackendQEMU {
		// sandbox_defaults.image names the container image; a VM sandbox
		// starts from the guest image built next to it (ADR-0037).
		image = backend.GuestImageRef(defaults.Image)
		if image == "" && req.Image == "" {
			return Policy{}, ops.Newf(ops.CategoryInvalidInput, "sandbox_defaults.image %q is a digest, so no guest image reference can be derived for a %s sandbox", defaults.Image, string(profile)).
				WithRemediation("create the sandbox with --image <guest image tag>, or set sandbox_defaults.image to a name:tag reference")
		}
	}
	if req.Image != "" {
		image = req.Image
	}
	model, modelSource := defaults.AgentModel[req.Adapter], ModelFromConfig
	if req.Model != "" {
		model, modelSource = req.Model, ModelFromRequest
		if req.modelSource != "" {
			modelSource = req.modelSource
		}
	}
	if model == "" {
		modelSource = ""
	}
	if model != "" && !config.IsModelToken(model) {
		return Policy{}, ops.Newf(ops.CategoryInvalidInput, "model %q must be a plain identifier of letters, digits, '-', '.' or '_'", model)
	}
	terminalName, err := resolveTerminal(req, cfg, profile)
	if err != nil {
		return Policy{}, err
	}

	return Policy{
		Profile:     profile,
		Network:     network,
		Terminal:    terminalName,
		Egress:      egress,
		EgressPorts: egressPorts,
		Image:       image,
		User:        defaults.User,
		Workspace:   defaults.Workspace,
		Home:        defaults.Home,
		Limits:      limits,
		Env:         env,
		Repos:       repoList,
		Model:       model,
		ModelSource: modelSource,
		GitIdentity: gitID,
	}, nil
}

// validateEnv accepts plain uppercase variables and rejects names that could
// change how the runtime or its loader behaves.
func validateEnv(in map[string]string) (map[string]string, error) {
	if len(in) == 0 {
		return nil, nil
	}
	out := make(map[string]string, len(in))
	keys := make([]string, 0, len(in))
	for k := range in {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		v := in[k]
		if IsSecretEnvKey(k) {
			return nil, ops.Newf(ops.CategoryPolicy, "environment variable %s looks like a credential and cannot be part of a sandbox", k).
				WithRemediation("credentials are delivered per launch through auth profiles (smith auth, pre-v1 auth); --env is for non-secret development settings")
		}
		if !envKeyRE.MatchString(k) {
			return nil, ops.Newf(ops.CategoryInvalidInput, "environment variable name %q is not allowed", k)
		}
		for _, prefix := range []string{"LD_", "SMITH_", "DOCKER_"} {
			if strings.HasPrefix(k, prefix) {
				return nil, ops.Newf(ops.CategoryPolicy, "environment variable %q is reserved", k)
			}
		}
		switch k {
		case "PATH", "HOME", "USER", "SHELL":
			return nil, ops.Newf(ops.CategoryPolicy, "environment variable %q is managed by the runtime", k)
		}
		for _, r := range v {
			if r < 0x20 || r == 0x7f {
				return nil, ops.Newf(ops.CategoryInvalidInput, "environment variable %q contains control characters", k)
			}
		}
		out[k] = v
	}
	return out, nil
}

// profileNames lists the accepted profile spellings for an error message.
func profileNames() string {
	names := make([]string, 0, len(backend.Profiles)+len(backend.ProfileAliases))
	for _, p := range backend.Profiles {
		names = append(names, string(p))
	}
	for alias, p := range backend.ProfileAliases {
		names = append(names, alias+" (alias of "+string(p)+")")
	}
	return strings.Join(names, ", ")
}
