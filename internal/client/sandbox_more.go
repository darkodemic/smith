package client

import (
	"context"

	"github.com/darkodemic/smith/internal/control"
	"github.com/darkodemic/smith/internal/controlapi"
)

// What a front end does with one sandbox beyond its lifecycle: move it to
// a new image, and read what it did through the egress proxy.

// Statuses of an upgrade check and of an upgrade step (sandbox.UpgradeOK,
// sandbox.StepDone and their siblings; a test holds them equal).
const (
	UpgradeOK   = "ok"
	UpgradeWarn = "warn"
	UpgradeFail = "fail"

	UpgradeStepDone    = "done"
	UpgradeStepSkipped = "skipped"
	UpgradeStepFailed  = "failed"
)

// UpgradeCheck is one finding of the preflight of an upgrade.
type UpgradeCheck struct {
	Name        string `json:"name"`
	Status      string `json:"status"`
	Detail      string `json:"detail"`
	Remediation string `json:"remediation,omitempty"`
}

// UpgradeStep is one step of an applied upgrade, in the order it ran.
type UpgradeStep struct {
	Name   string `json:"name"`
	Status string `json:"status"`
	Detail string `json:"detail,omitempty"`
}

// UpgradeReport is the preflight of an upgrade and, after it was applied,
// what happened (sandbox.UpgradeReport).
type UpgradeReport struct {
	Sandbox    string `json:"sandbox"`
	FromRef    string `json:"from_ref"`
	FromDigest string `json:"from_digest,omitempty"`
	ToRef      string `json:"to_ref"`
	ToDigest   string `json:"to_digest,omitempty"`
	// Changed is false when the target is the image the sandbox already
	// runs; the upgrade is then only a restart.
	Changed    bool `json:"changed"`
	WasRunning bool `json:"was_running"`
	// ConversationBefore is the agent conversation the sandbox owned
	// before the upgrade; empty when it had none.
	ConversationBefore string         `json:"conversation_before,omitempty"`
	Checks             []UpgradeCheck `json:"checks"`
	// Ready is true when no check failed.
	Ready   bool          `json:"ready"`
	Applied bool          `json:"applied"`
	Steps   []UpgradeStep `json:"steps,omitempty"`
	// BackupPath is the export written on the workstation before the image
	// was changed.
	BackupPath string `json:"backup_path,omitempty"`
	// Resumed says the agent continued the conversation it had before.
	Resumed bool `json:"resumed,omitempty"`
	// RolledBack says the new image did not come up and the previous one
	// was restored; Failure says what went wrong.
	RolledBack bool     `json:"rolled_back,omitempty"`
	Failure    string   `json:"failure,omitempty"`
	Notes      []string `json:"notes,omitempty"`
}

// Held reports whether an applied upgrade left the sandbox on the new
// image.
func (r *UpgradeReport) Held() bool { return r.Applied && !r.RolledBack && r.Failure == "" }

// UpgradeSandbox checks what an upgrade of a sandbox to the image its
// reference names now would do, or with apply does it: the sandbox is
// stopped, exported as a backup, pointed at the new image and started
// again, and a start that fails restores the previous image.
func UpgradeSandbox(ctx context.Context, s *Session, name string, apply bool, progress func(control.Progress)) (*UpgradeReport, error) {
	var out UpgradeReport
	if err := UpgradeInto(ctx, s, controlapi.UpgradeParams{Name: name, Apply: apply}, &out, progress); err != nil {
		return nil, err
	}
	return &out, nil
}

// EgressRecord is one line the egress proxy wrote about a sandbox
// (egress.Record). It never holds a credential.
type EgressRecord struct {
	Time     string `json:"ts"`
	Event    string `json:"event"`
	Host     string `json:"host,omitempty"`
	Port     int    `json:"port,omitempty"`
	Decision string `json:"decision"`
	Reason   string `json:"reason,omitempty"`
	Detail   string `json:"detail,omitempty"`
	BytesIn  int64  `json:"bytes_in"`
	BytesOut int64  `json:"bytes_out"`
	// DurationMS is how long a connection lasted, on the record of its
	// end.
	DurationMS int64 `json:"duration_ms"`
}

// Events of an egress record (the proxy's own words): the decision about a
// request, and the end of a connection it let through.
const (
	EgressRequest = "request"
	EgressClose   = "close"
)

// EgressDestination sums up the requests of a sandbox to one host and
// port (egress.AuditDestination).
type EgressDestination struct {
	Host         string `json:"host"`
	Port         int    `json:"port,omitempty"`
	Allowed      int    `json:"allowed"`
	Denied       int    `json:"denied"`
	BytesIn      int64  `json:"bytes_in"`
	BytesOut     int64  `json:"bytes_out"`
	LastTime     string `json:"last_ts"`
	LastDecision string `json:"last_decision"`
	LastReason   string `json:"last_reason,omitempty"`
}

// EgressLog is what the egress proxy recorded for one sandbox
// (sandbox.EgressLog): the newest records of a window, oldest first, and
// the destinations of the whole window.
type EgressLog struct {
	Sandbox      string              `json:"sandbox"`
	Since        string              `json:"since,omitempty"`
	Records      []EgressRecord      `json:"records"`
	Destinations []EgressDestination `json:"destinations"`
	// Matched is how many records the window holds; Truncated says that
	// Records is not all of them.
	Matched   int  `json:"matched"`
	Truncated bool `json:"truncated,omitempty"`
	// UnreadableFiles are rotated log files smithd could not open: the
	// record of the window is missing what they hold.
	UnreadableFiles []string `json:"unreadable_files,omitempty"`
}

// EgressQuery selects what ReadEgress returns. The window is the latest
// run of the sandbox unless All is set.
type EgressQuery struct {
	All bool
	// DeniedOnly keeps only the requests the proxy refused.
	DeniedOnly bool
	// Limit is how many of the newest records to return; zero takes the
	// daemon's default.
	Limit int
}

// ReadEgress returns what a sandbox did through the egress proxy: which
// hosts it reached, which were refused and why.
func ReadEgress(ctx context.Context, s *Session, name string, q EgressQuery) (*EgressLog, error) {
	var out EgressLog
	params := controlapi.EgressLogParams{Name: name, All: q.All, Denied: q.DeniedOnly, Limit: q.Limit}
	if err := s.Call(ctx, controlapi.MethodEgressLog, params, &out, nil, readTimeout); err != nil {
		return nil, err
	}
	return &out, nil
}

// Actions of a switch plan (sandbox.SwitchActionRunning and its siblings;
// a test holds them equal).
const (
	SwitchRunningAgent = "switch-running-agent"
	SwitchRebindOnly   = "rebind-only"
	SwitchRebindStart  = "rebind-and-start"
)

// Settings of a sandbox's own account rotation: on or off over its
// project's setting, or RotationProject to follow the project again
// (sandbox.RotationProject).
const (
	RotationOn      = "on"
	RotationOff     = "off"
	RotationProject = "project"
)

// SwitchTarget describes one side of a switch of the agent's auth profile
// (sandbox.SwitchTarget). It holds no credential.
type SwitchTarget struct {
	Alias   string `json:"alias,omitempty"`
	Kind    string `json:"kind,omitempty"`
	Gateway string `json:"gateway,omitempty"`
	Source  string `json:"source,omitempty"`
}

// SwitchPlan is what a switch will do (sandbox.SwitchPlan).
type SwitchPlan struct {
	Sandbox      string       `json:"sandbox"`
	Agent        string       `json:"agent"`
	RuntimeState string       `json:"runtime_state"`
	AgentState   string       `json:"agent_state"`
	From         SwitchTarget `json:"from"`
	To           SwitchTarget `json:"to"`
	Action       string       `json:"action"`
	Warnings     []string     `json:"warnings,omitempty"`
}

// SwitchResult is the outcome of a switch (sandbox.SwitchResult).
type SwitchResult struct {
	Plan        SwitchPlan `json:"plan"`
	Applied     bool       `json:"applied"`
	UncleanStop bool       `json:"unclean_stop,omitempty"`
}

// SwitchAgentProfile gives the agent of a sandbox another auth profile of
// its project and continues the same conversation, or with profile empty
// drops the sandbox's own choice and takes the project's default again.
// With dryRun nothing is stopped and no credential is read: the result is
// the plan. A running agent is stopped and resumed under the same
// conversation; a stopped one gets the profile at its next launch.
func SwitchAgentProfile(ctx context.Context, s *Session, name, profile string, dryRun bool, progress func(control.Progress)) (*SwitchResult, error) {
	params := controlapi.AgentSwitchParams{Name: name, Profile: profile, Default: profile == "", DryRun: dryRun}
	var out SwitchResult
	if err := AgentSwitchInto(ctx, s, params, &out, progress); err != nil {
		return nil, err
	}
	return &out, nil
}

// SetSandboxRotation sets whether account rotation moves the agent of one
// sandbox: RotationOn or RotationOff over its project's setting, or
// RotationProject to follow the project. Nothing restarts: the next round
// of rotation reads it.
func SetSandboxRotation(ctx context.Context, s *Session, name, setting string) (*SandboxDetails, error) {
	var out SandboxDetails
	err := s.Call(ctx, controlapi.MethodAgentRotation, controlapi.AgentRotationParams{Name: name, Setting: setting}, &out, nil, readTimeout)
	if err != nil {
		return nil, err
	}
	return &out, nil
}
