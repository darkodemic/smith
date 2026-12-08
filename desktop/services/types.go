// Package services holds what the window of smith-desktop may call and what
// it is shown (ADR-0041 D3, D6). Three rules shape it:
//
//   - the window sees the types of this package and no type of the control
//     API: a type without a field for a secret cannot leak one, and a new
//     field of a control method does not reach the frontend by accident;
//   - every string that comes from the daemon or from a sandbox is cleaned
//     of terminal escapes and control characters here (see clean), before it
//     is handed to the window, which then renders it as text;
//   - the package does not import the window toolkit: the application wires
//     an Emitter in, so the services are tested without a display.
package services

import "time"

// Event names the window listens to.
const (
	// EventFleet carries a FleetSnapshot whenever the poller took one.
	EventFleet = "fleet"
	// EventProgress carries a Progress line of a running action.
	EventProgress = "progress"
)

// Emitter sends one event to the window.
type Emitter func(name string, data any)

// Target is the daemon the application talks to and how it is doing.
type Target struct {
	// Kind is "local" for the daemon of this host, "remote" for a
	// registered workstation.
	Kind string `json:"kind"`
	// Name is the remote's name; empty for the local daemon.
	Name string `json:"name"`
	// Source says where the choice of the remote came from: SMITH_REMOTE
	// or remotes.yaml; empty for the local daemon nobody chose.
	Source string `json:"source"`
	// Reachable is false while the daemon does not answer; Problem then
	// says why.
	Reachable bool     `json:"reachable"`
	Problem   *Problem `json:"problem"`
	// ClientOnly is true on a device that cannot run smithd (macOS,
	// Windows) while no workstation is chosen: nothing failed, there is
	// nothing to reach yet. The window reads this flag and not the category
	// of Problem, which a daemon's refusal can carry as well.
	ClientOnly bool `json:"clientOnly"`
	// DaemonVersion is the version smithd reported; ClientVersion the
	// version of this application. Skew is true when they differ: the two
	// ship together, and an older daemon refuses what a newer client asks.
	DaemonVersion string `json:"daemonVersion"`
	ClientVersion string `json:"clientVersion"`
	Skew          bool   `json:"skew"`
	// Role is the role the daemon gives this client (operator, ...).
	Role string `json:"role"`
	// Starting is true while smithd still reconciles after a start.
	Starting bool `json:"starting"`
}

// Problem is an error in the shape the window shows: what went wrong and
// what to do about it. Category is one of the categories of internal/ops.
type Problem struct {
	Category    string `json:"category"`
	Message     string `json:"message" redact:"secrets"`
	Remediation string `json:"remediation" redact:"secrets"`
}

// FleetSnapshot is the state of the fleet at one moment. The poller pushes
// a new one with EventFleet; the window holds no timer of its own.
type FleetSnapshot struct {
	// Seq grows by one with every snapshot of this process.
	Seq    int    `json:"seq"`
	Target Target `json:"target"`
	// Sandboxes are the rows of the last successful poll. While the daemon
	// is unreachable they are kept and Stale is true.
	Sandboxes []SandboxRow `json:"sandboxes"`
	Stale     bool         `json:"stale"`
	// TakenAt is when Sandboxes was read; zero before the first success.
	TakenAt time.Time `json:"takenAt"`
	// At is when this snapshot was made. The window shows every relative
	// time against it and reads no clock of its own, so a row never looks
	// fresher than the data it came with.
	At time.Time `json:"at"`
}

// SandboxRow is one sandbox in the fleet table.
type SandboxRow struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Project string `json:"project"`
	// Runtime is the runtime state (RUNNING, STOPPED, PAUSED, ...); Agent
	// the agent's state; Adapter the coding agent (claude, codex, fake).
	Runtime string `json:"runtime"`
	Agent   string `json:"agent"`
	Adapter string `json:"adapter"`
	Access  string `json:"access"`
	// Auth is the alias of the auth profile the agent runs under.
	Auth         string    `json:"auth"`
	Backend      string    `json:"backend"`
	Terminal     string    `json:"terminal"`
	LastActivity time.Time `json:"lastActivity"`
	// OlderImage is true when the sandbox runs an older image than its
	// reference names now.
	OlderImage bool `json:"olderImage"`
	// Usage is what the sandbox uses now; nil when it was not sampled (it
	// is not running, or the statistics could not be read).
	Usage *Usage `json:"usage"`
}

// Usage is one resource sample of a sandbox with its limits. A limit of
// zero means the backend reported none.
type Usage struct {
	CPUPercent  float64 `json:"cpuPercent"`
	MemoryBytes int64   `json:"memoryBytes"`
	MemoryMax   int64   `json:"memoryMax"`
	Pids        int64   `json:"pids"`
	PidsMax     int64   `json:"pidsMax"`
}

// SandboxDetails is the detail view of one sandbox.
type SandboxDetails struct {
	ID          string    `json:"id"`
	Name        string    `json:"name"`
	Project     string    `json:"project"`
	Backend     string    `json:"backend"`
	Profile     string    `json:"profile"`
	Network     string    `json:"network"`
	ImageRef    string    `json:"imageRef"`
	ImageDigest string    `json:"imageDigest"`
	Runtime     string    `json:"runtime"`
	Desired     string    `json:"desired"`
	CreatedAt   time.Time `json:"createdAt"`
	UpdatedAt   time.Time `json:"updatedAt"`
	Volumes     []string  `json:"volumes"`
	Terminal    string    `json:"terminal"`

	Agent    *AgentDetails    `json:"agent"`
	Run      *RunDetails      `json:"run"`
	Access   *AccessDetails   `json:"access"`
	Auth     *AuthDetails     `json:"auth"`
	Setup    *SetupDetails    `json:"setup"`
	Rotation *RotationDetails `json:"rotation"`
	Repos    []RepoDetails    `json:"repos"`
	Task     *TaskDetails     `json:"task"`
	// Commits is whom the sandbox's commits name and whether they are
	// signed; nil when the sandbox has no git identity and no forge host
	// that signs.
	Commits *CommitDetails `json:"commits"`
	// Warnings are what the checks inside the running sandbox found.
	Warnings []string `json:"warnings" redact:"secrets"`
}

// AgentDetails is the agent of a sandbox.
type AgentDetails struct {
	Adapter  string `json:"adapter"`
	Version  string `json:"version"`
	State    string `json:"state"`
	Desired  string `json:"desired"`
	Provider string `json:"provider"`
}

// RunDetails is the latest run of a sandbox.
type RunDetails struct {
	StartedAt   time.Time  `json:"startedAt"`
	StoppedAt   *time.Time `json:"stoppedAt"`
	ExitCode    *int       `json:"exitCode"`
	OOMKilled   bool       `json:"oomKilled"`
	UncleanStop bool       `json:"uncleanStop"`
}

// AccessDetails is the SSH access of a sandbox.
type AccessDetails struct {
	State       string `json:"state"`
	Port        int    `json:"port"`
	Fingerprint string `json:"fingerprint"`
}

// AuthDetails names the auth profile of the agent. It has no field for a
// credential, and the daemon sends none.
type AuthDetails struct {
	Status  string `json:"status"`
	Profile string `json:"profile"`
	Kind    string `json:"kind"`
	Source  string `json:"source"`
	Gateway string `json:"gateway"`
}

// SetupDetails is the agent setup of a sandbox.
type SetupDetails struct {
	Name    string `json:"name"`
	Source  string `json:"source"`
	Pinned  string `json:"pinned"`
	Applied string `json:"applied"`
	Current string `json:"current"`
}

// RotationDetails is the account rotation of a sandbox.
type RotationDetails struct {
	On         bool   `json:"on"`
	Source     string `json:"source"`
	From       string `json:"from"`
	To         string `json:"to"`
	WaitingFor string `json:"waitingFor"`
}

// RepoDetails is one repository of a sandbox's workspace.
type RepoDetails struct {
	Name     string   `json:"name"`
	URL      string   `json:"url"`
	Ref      string   `json:"ref"`
	Primary  bool     `json:"primary"`
	Status   string   `json:"status"`
	Reason   string   `json:"reason" redact:"secrets"`
	Head     string   `json:"head"`
	Warnings []string `json:"warnings" redact:"secrets"`
}

// TaskDetails describes the task text handed to the agent.
type TaskDetails struct {
	Bytes    int        `json:"bytes"`
	Preview  string     `json:"preview" redact:"secrets"`
	SetAt    *time.Time `json:"setAt"`
	HandedAt *time.Time `json:"handedAt"`
}

// CommitDetails is whom a sandbox's commits name and, per forge host,
// whether they are signed (ADR-0021, ADR-0035 D6).
type CommitDetails struct {
	// Name and Email are the identity of repositories on no forge host of
	// a profile; empty when there is none and the agent asks. Source says
	// where it comes from.
	Name   string `json:"name"`
	Email  string `json:"email"`
	Source string `json:"source"`
	// Hosts are the forge hosts of the granted git-forge profiles, sorted
	// by host.
	Hosts []CommitHost `json:"hosts"`
}

// Signing states of a forge host as the sandbox screen shows them.
const (
	// SigningSigned: the key and the configuration that signs with it are
	// in the running sandbox.
	SigningSigned = "signed"
	// SigningNotStaged: the profile has a key and the running sandbox does
	// not hold it, so its commits are not signed.
	SigningNotStaged = "notStaged"
	// SigningNoKey: the profile serving the host has no signing key.
	SigningNoKey = "noKey"
	// SigningAtStart: the sandbox does not run; the key is staged when it
	// starts.
	SigningAtStart = "atStart"
	// SigningPaused: a paused sandbox cannot be asked.
	SigningPaused = "paused"
	// SigningUnchecked: the registry says the sandbox runs and the daemon
	// could not ask it: its runtime is not running as the backend sees it,
	// or could not be read.
	SigningUnchecked = "unchecked"
	// SigningNotReported: the daemon reports no signing for the host. Its
	// forge signs nothing (a generic forge), or the daemon is older than
	// commit signing in sandboxes, which sends identities and no signing.
	SigningNotReported = "notReported"
)

// CommitHost is one forge host of a sandbox: the git-forge profile that
// serves it, the identity its commits carry, and its signing key.
type CommitHost struct {
	Host    string `json:"host"`
	Profile string `json:"profile"`
	// Name and Email are empty when the profile has no git identity; the
	// forge may then show signed commits as unverified.
	Name  string `json:"name"`
	Email string `json:"email"`
	// Fingerprint is the SSH fingerprint of the signing key; empty without
	// one.
	Fingerprint string `json:"fingerprint"`
	// Signing is one of the Signing* states.
	Signing string `json:"signing"`
}

// SandboxLogs is the bounded runtime output of a sandbox. The daemon
// replaces terminal escapes and known secret shapes; clean runs over it
// once more here. The window shows it as text.
type SandboxLogs struct {
	Stdout string `json:"stdout" redact:"secrets"`
	Stderr string `json:"stderr" redact:"secrets"`
}

// HostInfo is the Host screen: versions, backends, the image and its
// refresh, and where the daemon keeps its state. All of it is read-only
// (ADR-0041 question 6).
type HostInfo struct {
	Target         Target        `json:"target"`
	Version        string        `json:"version"`
	StateDir       string        `json:"stateDir"`
	ControlSocket  string        `json:"controlSocket"`
	RuntimeAccount string        `json:"runtimeAccount"`
	Backends       []BackendInfo `json:"backends"`
	Image          *ImageInfo    `json:"image"`
	// ImageProblem says why the image state could not be read.
	ImageProblem *Problem `json:"imageProblem"`
	// ConfigPath is the host configuration file this device reads for the
	// local daemon; empty for a remote, whose configuration is not on this
	// device.
	ConfigPath string `json:"configPath"`
}

// BackendInfo describes one backend the daemon probed at start.
type BackendInfo struct {
	Name          string `json:"name"`
	ServerVersion string `json:"serverVersion"`
	Detail        string `json:"detail"`
}

// ImageInfo is the sandbox image and the state of its refresh (ADR-0027).
type ImageInfo struct {
	Ref            string           `json:"ref"`
	ImageID        string           `json:"imageId"`
	RefreshedAt    *time.Time       `json:"refreshedAt"`
	RefreshEnabled bool             `json:"refreshEnabled"`
	Window         string           `json:"window"`
	LastAttempt    *time.Time       `json:"lastAttempt"`
	LastSuccess    *time.Time       `json:"lastSuccess"`
	LastResult     string           `json:"lastResult"`
	LastError      string           `json:"lastError" redact:"secrets"`
	NextRun        *time.Time       `json:"nextRun"`
	FailingSince   *time.Time       `json:"failingSince"`
	OlderSandboxes int              `json:"olderSandboxes"`
	Components     []ImageComponent `json:"components"`
	ImageError     string           `json:"imageError" redact:"secrets"`
}

// ImageComponent is one component the refresh tracks in the image: the
// version the full build installed, the one the image has now, and whether
// the refresh follows a channel for it.
type ImageComponent struct {
	Name    string `json:"name"`
	Base    string `json:"base"`
	Current string `json:"current"`
	Follow  bool   `json:"follow"`
	Channel string `json:"channel"`
}
