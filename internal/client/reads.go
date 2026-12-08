package client

import (
	"context"
	"strings"
	"time"

	"github.com/darkodemic/smith/internal/controlapi"
)

// readTimeout bounds a read of the daemon's state.
const readTimeout = time.Minute

// Ping asks the daemon for its version and the role it gives the caller,
// with a short deadline: it is how a front end learns whether the daemon is
// there at all.
func Ping(ctx context.Context, s *Session) (controlapi.PingResult, error) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	var res controlapi.PingResult
	err := s.Call(ctx, controlapi.MethodPing, nil, &res, nil, 3*time.Second)
	return res, err
}

// ListSandboxes returns every sandbox of the host.
func ListSandboxes(ctx context.Context, s *Session) ([]Sandbox, error) {
	var rows []Sandbox
	if err := ListSandboxesInto(ctx, s, &rows); err != nil {
		return nil, err
	}
	return rows, nil
}

// ListSandboxesInto decodes the sandbox list into out, a pointer to a slice
// of the caller's row type.
func ListSandboxesInto(ctx context.Context, s *Session, out any) error {
	return s.Call(ctx, controlapi.MethodSandboxList, nil, out, nil, readTimeout)
}

// InspectSandbox returns the full state of one sandbox. With checks the
// daemon also looks inside the running sandbox and reports what it finds
// as warnings.
func InspectSandbox(ctx context.Context, s *Session, name string, checks bool) (*SandboxDetails, error) {
	var d SandboxDetails
	if err := InspectSandboxInto(ctx, s, name, checks, &d); err != nil {
		return nil, err
	}
	return &d, nil
}

// InspectSandboxInto decodes the state of one sandbox into out. An older
// smithd has no checks inside the sandbox; its inspect is still worth
// showing, so the request is repeated without them.
func InspectSandboxInto(ctx context.Context, s *Session, name string, checks bool, out any) error {
	if !checks {
		return s.Call(ctx, controlapi.MethodSandboxInspect, controlapi.NameParams{Name: name}, out, nil, readTimeout)
	}
	err := s.Call(ctx, controlapi.MethodSandboxInspect, controlapi.InspectParams{Name: name, Checks: true}, out, nil, readTimeout)
	if err != nil && strings.Contains(err.Error(), "parameter checks of "+controlapi.MethodSandboxInspect) {
		err = s.Call(ctx, controlapi.MethodSandboxInspect, controlapi.NameParams{Name: name}, out, nil, readTimeout)
	}
	return err
}

// Stats returns what each sandbox is allowed and what it uses. Running
// sandboxes are sampled once.
func Stats(ctx context.Context, s *Session) ([]SandboxStats, error) {
	var rows []SandboxStats
	if err := StatsInto(ctx, s, &rows); err != nil {
		return nil, err
	}
	return rows, nil
}

// StatsInto decodes the statistics into out, a pointer to a slice of the
// caller's row type.
func StatsInto(ctx context.Context, s *Session, out any) error {
	return s.Call(ctx, controlapi.MethodSystemStats, nil, out, nil, readTimeout)
}

// Logs returns the bounded runtime output of a sandbox, at most limit bytes
// per stream (zero: the daemon's default). The daemon sanitizes it:
// terminal escapes and known secret shapes are replaced. A front end still
// shows it as text and nothing else.
func Logs(ctx context.Context, s *Session, name string, limit int64) (controlapi.LogsResult, error) {
	var res controlapi.LogsResult
	err := s.Call(ctx, controlapi.MethodSandboxLogs, controlapi.LogsParams{Name: name, Limit: limit}, &res, nil, readTimeout)
	return res, err
}

// SystemInfo returns the daemon's and the backends' description. timeout
// zero means the usual read timeout; the callers that only probe pass a
// short one.
func SystemInfo(ctx context.Context, s *Session, timeout time.Duration) (controlapi.SystemInfoResult, error) {
	if timeout <= 0 {
		timeout = readTimeout
	}
	var info controlapi.SystemInfoResult
	err := s.Call(ctx, controlapi.MethodSystemInfo, nil, &info, nil, timeout)
	return info, err
}

// ImageStatus returns the state of the sandbox image and of its refresh
// (ADR-0027). timeout zero means thirty seconds.
func ImageStatus(ctx context.Context, s *Session, timeout time.Duration) (controlapi.ImageRefreshStatus, error) {
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	var st controlapi.ImageRefreshStatus
	err := s.Call(ctx, controlapi.MethodImageRefreshStatus, nil, &st, nil, timeout)
	return st, err
}

// UsageInto decodes the usage windows of the auth profiles (ADR-0026 D5)
// into out, a pointer to a slice of the caller's row type.
func UsageInto(ctx context.Context, s *Session, out any) error {
	return s.Call(ctx, controlapi.MethodAuthUsage, nil, out, nil, readTimeout)
}

// UsageHistoryInto decodes the token usage since a moment (ADR-0026 D6)
// into out, grouped by what by names ("" for the daemon's default).
func UsageHistoryInto(ctx context.Context, s *Session, since time.Time, by string, out any) error {
	return s.Call(ctx, controlapi.MethodAuthUsageHistory, controlapi.UsageHistoryParams{Since: since, By: by}, out, nil, readTimeout)
}
