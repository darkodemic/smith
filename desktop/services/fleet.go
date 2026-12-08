package services

import (
	"context"
	"time"

	"github.com/darkodemic/smith/internal/client"
)

// callTimeout bounds one read a bound method makes for the window.
const callTimeout = 30 * time.Second

// logLimit is how much of each stream of a sandbox's output the window
// asks for.
const logLimit = 256 << 10

// Fleet is what the Sandboxes screen calls: the fleet as the poller last
// saw it, and the details of one sandbox.
type Fleet struct {
	core *Core
}

// NewFleet returns the Fleet service over core.
func NewFleet(core *Core) *Fleet { return &Fleet{core: core} }

// Snapshot returns the last snapshot the poller took, for the first paint
// of the window; later ones arrive as "fleet" events.
func (f *Fleet) Snapshot() FleetSnapshot {
	return f.core.Snapshot()
}

// Refresh asks the poller for a snapshot now. It returns at once; the
// snapshot follows as an event.
func (f *Fleet) Refresh() {
	f.core.Wake()
}

// Inspect returns the full state of one sandbox, with the checks inside a
// running sandbox.
func (f *Fleet) Inspect(name string) (SandboxDetails, error) {
	ctx, cancel := context.WithTimeout(context.Background(), callTimeout)
	defer cancel()
	s, err := f.core.open(ctx)
	if err != nil {
		return SandboxDetails{}, fail(err)
	}
	defer s.Close()
	d, err := client.InspectSandbox(ctx, s, name, true)
	if err != nil {
		return SandboxDetails{}, fail(err)
	}
	out := detailsOf(d)
	clean(&out)
	return out, nil
}

// Logs returns the bounded runtime output of one sandbox.
func (f *Fleet) Logs(name string) (SandboxLogs, error) {
	ctx, cancel := context.WithTimeout(context.Background(), callTimeout)
	defer cancel()
	s, err := f.core.open(ctx)
	if err != nil {
		return SandboxLogs{}, fail(err)
	}
	defer s.Close()
	res, err := client.Logs(ctx, s, name, logLimit)
	if err != nil {
		return SandboxLogs{}, fail(err)
	}
	out := SandboxLogs{Stdout: res.Stdout, Stderr: res.Stderr}
	clean(&out)
	return out, nil
}

// detailsOf maps the core's view of a sandbox to the screen type.
func detailsOf(d *client.SandboxDetails) SandboxDetails {
	out := SandboxDetails{
		ID: d.Sandbox.ID, Name: d.Sandbox.Name, Project: d.Sandbox.Project, Backend: d.Sandbox.Backend,
		Profile: d.Sandbox.Profile, Network: d.Sandbox.Network, ImageRef: d.Sandbox.ImageRef, ImageDigest: d.Sandbox.ImageDigest,
		Runtime: d.Sandbox.ObservedRuntimeState, Desired: d.Sandbox.DesiredRuntimeState,
		CreatedAt: d.Sandbox.CreatedAt, UpdatedAt: d.Sandbox.UpdatedAt,
		Volumes: append([]string{}, d.Volumes...), Terminal: d.TerminalProvider,
		Repos: []RepoDetails{}, Warnings: append([]string{}, d.Warnings...),
	}
	if a := d.Agent; a != nil {
		out.Agent = &AgentDetails{Adapter: a.Adapter, Version: a.Version, State: a.ObservedAgentState, Desired: a.DesiredAgentState, Provider: d.TerminalProvider}
	}
	if r := d.Run; r != nil {
		out.Run = &RunDetails{StartedAt: r.StartedAt, StoppedAt: r.StoppedAt, ExitCode: r.ExitCode, OOMKilled: r.OOMKilled, UncleanStop: r.UncleanStop}
	}
	if a := d.Access; a != nil {
		out.Access = &AccessDetails{State: a.State, Port: a.EndpointPort, Fingerprint: a.HostKeyFingerprint}
	}
	if a := d.Auth; a != nil {
		out.Auth = &AuthDetails{Status: a.Status, Profile: a.ProfileAlias, Kind: a.Kind, Source: a.Source, Gateway: a.Gateway}
	}
	if s := d.Setup; s != nil {
		out.Setup = &SetupDetails{Name: s.Setup, Source: s.Source, Pinned: s.Pinned, Applied: s.Applied, Current: s.Current}
	}
	if r := d.Rotation; r != nil {
		out.Rotation = &RotationDetails{On: r.On, Source: r.Source, From: r.From, To: r.To, WaitingFor: r.WaitingFor}
	}
	for _, r := range d.Repos {
		out.Repos = append(out.Repos, RepoDetails{Name: r.Name, URL: r.URL, Ref: r.Ref, Primary: r.Primary, Status: r.Status, Reason: r.Reason, Head: r.Head, Warnings: append([]string{}, r.Warnings...)})
	}
	if t := d.Task; t != nil {
		out.Task = &TaskDetails{Bytes: t.Bytes, Preview: t.Preview, SetAt: t.SetAt, HandedAt: t.HandedAt}
	}
	out.Commits = commitsOf(d)
	return out
}
