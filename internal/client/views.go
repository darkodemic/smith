package client

import "time"

// The daemon's result types for a sandbox live in server packages
// (internal/sandbox, internal/store, internal/backend), which a client must
// not link (see doc.go). The types below are the client's view of the same
// JSON: the fields a front end shows, under the daemon's field names. A
// field the daemon adds is ignored until a view names it; a field a view
// names must exist on the daemon's type with the same JSON name and kind,
// which TestViewsMatchDaemonTypes checks.
//
// The CLI, which is built with the daemon's types anyway, may decode a
// result into them instead through the *Into functions.

// Sandbox is one row of the sandbox list (sandbox.Summary).
type Sandbox struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	// Project is the project name or label the sandbox was created with.
	Project string `json:"project,omitempty"`
	// Runtime is the runtime state: CREATED, RUNNING, PAUSED, STOPPED, ...
	Runtime string `json:"runtime"`
	// Agent is the agent's state; Adapter names the coding agent.
	Agent   string `json:"agent"`
	Adapter string `json:"adapter,omitempty"`
	Access  string `json:"access"`
	// Auth is the profile alias bound to the agent, "unconfigured" for an
	// adapter that consumes credentials without a binding, "" otherwise.
	Auth    string `json:"auth,omitempty"`
	Backend string `json:"backend"`
	// Terminal is the terminal provider; empty for a headless sandbox.
	Terminal     string    `json:"terminal,omitempty"`
	LastActivity time.Time `json:"last_activity"`
	// OlderImage is true when the sandbox runs an older image than its
	// reference names now.
	OlderImage bool `json:"older_image,omitempty"`
}

// SandboxDetails is the full state of one sandbox (sandbox.SandboxInfo).
type SandboxDetails struct {
	Sandbox          SandboxRecord    `json:"sandbox"`
	Run              *SandboxRun      `json:"run,omitempty"`
	Agent            *AgentBinding    `json:"agent,omitempty"`
	Access           *AccessBinding   `json:"access,omitempty"`
	Terminal         *TerminalBinding `json:"terminal,omitempty"`
	TerminalProvider string           `json:"terminal_provider,omitempty"`
	Runtime          *RuntimeStatus   `json:"runtime,omitempty"`
	Auth             *SandboxAuth     `json:"auth,omitempty"`
	Setup            *SandboxSetup    `json:"setup,omitempty"`
	Rotation         *SandboxRotation `json:"rotation,omitempty"`
	Volumes          []string         `json:"volumes"`
	Repos            []SandboxRepo    `json:"repos,omitempty"`
	Task             *SandboxTask     `json:"task,omitempty"`
	// GitIdentity is whom the sandbox's commits name and, per forge host,
	// whether they are signed (ADR-0021, ADR-0035).
	GitIdentity *SandboxGit `json:"git_identity,omitempty"`
	// Warnings are what the checks inside the running sandbox found; only
	// an inspect that asked for the checks carries them.
	Warnings []string `json:"warnings,omitempty"`
}

// SandboxRecord is the stored sandbox (store.Sandbox).
type SandboxRecord struct {
	ID                   string    `json:"id"`
	Name                 string    `json:"name"`
	Project              string    `json:"project"`
	Backend              string    `json:"backend"`
	Profile              string    `json:"profile"`
	Network              string    `json:"network"`
	ImageRef             string    `json:"image_ref"`
	ImageDigest          string    `json:"image_digest"`
	WorkspaceVolume      string    `json:"workspace_volume"`
	HomeVolume           string    `json:"home_volume"`
	CacheVolume          string    `json:"cache_volume,omitempty"`
	DesiredRuntimeState  string    `json:"desired_runtime_state"`
	ObservedRuntimeState string    `json:"observed_runtime_state"`
	CreatedAt            time.Time `json:"created_at"`
	UpdatedAt            time.Time `json:"updated_at"`
}

// SandboxRun is the latest run of a sandbox (store.Run).
type SandboxRun struct {
	ID          string     `json:"id"`
	StartedAt   time.Time  `json:"started_at"`
	StoppedAt   *time.Time `json:"stopped_at,omitempty"`
	ExitCode    *int       `json:"exit_code,omitempty"`
	OOMKilled   bool       `json:"oom_killed"`
	UncleanStop bool       `json:"unclean_stop"`
}

// AgentBinding is the agent of a sandbox (store.AgentBinding).
type AgentBinding struct {
	Adapter            string    `json:"adapter"`
	Version            string    `json:"version"`
	DesiredAgentState  string    `json:"desired_agent_state"`
	ObservedAgentState string    `json:"observed_agent_state"`
	UpdatedAt          time.Time `json:"updated_at"`
}

// AccessBinding is the SSH access of a sandbox (store.AccessBinding).
type AccessBinding struct {
	HostKeyFingerprint string `json:"host_key_fingerprint"`
	EndpointPort       int    `json:"endpoint_port"`
	State              string `json:"state"`
}

// TerminalBinding is what the last agent start recorded about the terminal
// provider (store.TerminalBinding).
type TerminalBinding struct {
	Provider string `json:"provider"`
	Version  string `json:"version"`
}

// RuntimeStatus is the backend's view of the runtime
// (backend.RuntimeStatus, which has no JSON tags). A container carries the
// labels of its image; the machine sync reads the component versions the
// image was built with from them.
type RuntimeStatus struct {
	Labels map[string]string
}

// SandboxAuth says which auth profile the agent runs under
// (sandbox.AuthInfo). It never carries a credential.
type SandboxAuth struct {
	Status       string `json:"status"`
	ProfileAlias string `json:"profile_alias,omitempty"`
	Kind         string `json:"kind,omitempty"`
	Source       string `json:"source,omitempty"`
	Gateway      string `json:"gateway,omitempty"`
}

// SandboxSetup is the agent setup of a sandbox (sandbox.SetupInfo).
type SandboxSetup struct {
	Setup   string `json:"setup"`
	Source  string `json:"source"`
	Pinned  string `json:"pinned_revision,omitempty"`
	Applied string `json:"applied_revision,omitempty"`
	Current string `json:"current_revision,omitempty"`
}

// SandboxRotation is the account rotation of a sandbox
// (sandbox.RotationInfo).
type SandboxRotation struct {
	On         bool   `json:"on"`
	Source     string `json:"source"`
	From       string `json:"from,omitempty"`
	To         string `json:"to,omitempty"`
	WaitingFor string `json:"waiting_for,omitempty"`
}

// SandboxRepo is what the workspace init did with one repository
// (store.SandboxRepo).
type SandboxRepo struct {
	Position int      `json:"position"`
	Name     string   `json:"name"`
	URL      string   `json:"url"`
	Ref      string   `json:"ref,omitempty"`
	Primary  bool     `json:"primary"`
	Status   string   `json:"status"`
	Reason   string   `json:"reason,omitempty"`
	Warnings []string `json:"warnings,omitempty"`
	Head     string   `json:"head,omitempty"`
}

// SandboxTask describes the recorded task text (sandbox.TaskInfo).
type SandboxTask struct {
	Bytes    int        `json:"bytes"`
	Preview  string     `json:"preview"`
	SetAt    *time.Time `json:"set_at,omitempty"`
	HandedAt *time.Time `json:"handed_at,omitempty"`
}

// SandboxStats is what a sandbox is allowed and what it uses
// (sandbox.SandboxStats). A sandbox that is not running has no sample.
type SandboxStats struct {
	Name        string  `json:"name"`
	Runtime     string  `json:"runtime"`
	Agent       string  `json:"agent"`
	CPUPercent  float64 `json:"cpu_percent"`
	MemoryBytes int64   `json:"memory_bytes"`
	MemoryMax   int64   `json:"memory_max"`
	Pids        int64   `json:"pids"`
	PidsMax     int64   `json:"pids_max"`
	Sampled     bool    `json:"sampled"`
}

// SandboxGit is the git identity of a sandbox (gitident.Plan): the default
// identity, one per forge host, and commit signing per forge host.
type SandboxGit struct {
	Default       *GitPerson            `json:"default,omitempty"`
	DefaultSource string                `json:"default_source,omitempty"`
	Hosts         []SandboxHostIdentity `json:"hosts,omitempty"`
	Signing       []SandboxSigning      `json:"signing,omitempty"`
}

// GitPerson is a commit identity (gitident.Identity).
type GitPerson struct {
	Name  string `json:"name"`
	Email string `json:"email"`
}

// SandboxHostIdentity is the identity of the git-forge profile that serves
// a host (gitident.HostIdentity).
type SandboxHostIdentity struct {
	Host    string `json:"host"`
	Profile string `json:"profile"`
	Name    string `json:"name"`
	Email   string `json:"email"`
}

// States of commit signing on a forge host (gitident.Signing*).
const (
	SigningNone      = "none"
	SigningSigned    = "signed"
	SigningNotStaged = "not staged"
)

// SandboxSigning is commit signing on one forge host
// (gitident.HostSigning). Fingerprint is empty when the profile serving
// the host has no key. State is observed only by a start and by an inspect
// with the checks, and only in a running sandbox; it is empty otherwise.
type SandboxSigning struct {
	Host        string `json:"host"`
	Profile     string `json:"profile"`
	Fingerprint string `json:"fingerprint,omitempty"`
	State       string `json:"state,omitempty"`
}
