package sandbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"strings"
	"time"

	"github.com/darkodemic/smith/internal/network/egress"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/store"
)

// Bounds of one egress log answer. The control channel carries one line of
// at most a mebibyte, so the answer is cut by count and then by size.
const (
	// DefaultEgressLogLimit is how many records an answer holds when the
	// caller names no limit.
	DefaultEgressLogLimit = 200
	// MaxEgressLogLimit is the most records one answer holds.
	MaxEgressLogLimit = 1000
	// maxEgressLogBytes is the encoded size an answer stays under.
	maxEgressLogBytes = 768 << 10
)

// EgressLogOptions select what EgressLog returns.
type EgressLogOptions struct {
	// Since is the start of the window. Zero means the start of the
	// sandbox's latest run, unless All is set.
	Since time.Time
	// All takes the whole log instead of the latest run.
	All bool
	// After keeps only records newer than this one, for a caller that
	// follows the log and has seen everything up to it.
	After time.Time
	// DeniedOnly keeps only the requests the proxy refused.
	DeniedOnly bool
	// Limit is how many of the newest records to return; zero means
	// DefaultEgressLogLimit, a negative value none.
	Limit int
}

// EgressLog is what the egress proxy recorded for one sandbox.
type EgressLog struct {
	Sandbox   string `json:"sandbox"`
	SandboxID string `json:"sandbox_id"`
	// Since is the start of the window as it was applied, empty for the
	// whole log.
	Since string `json:"since,omitempty"`
	// Records are the newest records of the window, oldest first.
	Records []egress.Record `json:"records"`
	// Destinations sum up the whole window per host and port, ordered by
	// their last request.
	Destinations []egress.AuditDestination `json:"destinations"`
	// Matched is how many records the window holds; Truncated says that
	// Records is not all of them.
	Matched   int  `json:"matched"`
	Truncated bool `json:"truncated,omitempty"`
	// UnreadableFiles are rotated log files smithd could not open, which
	// is what files from before the log directory carried the control
	// group look like.
	UnreadableFiles []string `json:"unreadable_files,omitempty"`
}

// EgressLog returns the egress audit records of a sandbox: which hosts it
// reached, which were refused and why. The window starts at the sandbox's
// latest run unless the options say otherwise.
func (s *Service) EgressLog(ctx context.Context, name string, o EgressLogOptions) (*EgressLog, error) {
	sess, err := s.sandboxByName(ctx, name)
	if err != nil {
		return nil, err
	}
	path, err := s.egressAuditPath()
	if err != nil {
		return nil, err
	}
	since := o.Since
	if since.IsZero() && !o.All {
		since = s.latestRunStart(ctx, sess)
	}
	limit := o.Limit
	switch {
	case limit == 0:
		limit = DefaultEgressLogLimit
	case limit < 0:
		limit = 0
	case limit > MaxEgressLogLimit:
		limit = MaxEgressLogLimit
	}
	view, err := egress.ReadAudit(path, egress.AuditQuery{Sandbox: sess.ID, Since: since, After: o.After, DeniedOnly: o.DeniedOnly, Limit: limit})
	if err != nil {
		return nil, egressAuditError(path, err)
	}
	res := &EgressLog{Sandbox: sess.Name, SandboxID: sess.ID, Records: view.Records, Destinations: view.Destinations,
		Matched: view.Matched, UnreadableFiles: view.Unreadable}
	if !since.IsZero() {
		res.Since = since.UTC().Format(time.RFC3339Nano)
	}
	res.Truncated = len(res.Records) < res.Matched
	fitEgressLog(res)
	return res, nil
}

// egressAuditPath is the audit log this daemon reads, or why there is none.
func (s *Service) egressAuditPath() (string, error) {
	if s.egress == nil || s.egress.AuditPath == "" {
		return "", ops.New(ops.CategoryPrecondition, "this daemon runs without the egress proxy, so there is no egress audit log").
			WithRemediation("the proxy and its audit log belong to an installed host (egress.sandbox_proxy in the configuration)")
	}
	return s.egress.AuditPath, nil
}

// latestRunStart is when the sandbox's latest run started, zero when it
// never ran.
func (s *Service) latestRunStart(ctx context.Context, sess *store.Sandbox) time.Time {
	run, err := s.store.LatestRun(ctx, sess.ID)
	if err != nil || run == nil {
		return time.Time{}
	}
	return run.StartedAt
}

// egressAuditError turns a failure to read the audit log into an error the
// operator can act on.
func egressAuditError(path string, err error) error {
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return ops.Wrap(ops.CategoryNotFound, err, "there is no egress audit log at "+path).
			WithRemediation("smith-egress writes it with its first request; check `systemctl status smith-egress`")
	case errors.Is(err, fs.ErrPermission):
		return ops.Wrap(ops.CategoryPrecondition, err, "smithd may not read the egress audit log "+path).
			WithRemediation("run `smith install`: it gives the log directory the control group, and the proxy then starts a log file smithd can read; records written before that stay readable by root only")
	}
	return ops.Wrap(ops.CategoryBackend, err, "cannot read the egress audit log "+path)
}

// fitEgressLog drops the oldest records until the answer fits one control
// line. Destinations are few and stay.
func fitEgressLog(res *EgressLog) {
	for len(res.Records) > 0 {
		data, err := json.Marshal(res)
		if err != nil || len(data) <= maxEgressLogBytes {
			return
		}
		res.Records = res.Records[len(res.Records)/2:]
		res.Truncated = true
	}
}

// deniedEgress is the note `smith inspect` shows when the proxy refused
// requests of the sandbox since its latest run started: the agent's own
// error text rarely names the host, the audit log does. It says nothing
// when there is no proxy, no run or no refusal, and nothing when the log
// cannot be read: `smith egress log` then names that problem.
func (s *Service) deniedEgress(ctx context.Context, sess *store.Sandbox) []string {
	path, err := s.egressAuditPath()
	if err != nil {
		return nil
	}
	since := s.latestRunStart(ctx, sess)
	if since.IsZero() {
		return nil
	}
	view, err := egress.ReadAudit(path, egress.AuditQuery{Sandbox: sess.ID, Since: since, DeniedOnly: true})
	if err != nil || view.Matched == 0 {
		return nil
	}
	const shown = 3
	var hosts []string
	// Destinations are ordered by their last request; the newest come
	// first in the note.
	for i := len(view.Destinations) - 1; i >= 0 && len(hosts) < shown; i-- {
		d := view.Destinations[i]
		host := d.Host
		if host == "" {
			continue
		}
		if d.Port != 0 {
			host = fmt.Sprintf("%s:%d", host, d.Port)
		}
		hosts = append(hosts, host)
	}
	what := fmt.Sprintf("the egress proxy refused %d request(s) of this sandbox since its runtime started", view.Matched)
	if len(hosts) > 0 {
		what += " (" + strings.Join(hosts, ", ")
		if more := len(view.Destinations) - len(hosts); more > 0 {
			what += fmt.Sprintf(" and %d more", more)
		}
		what += ")"
	}
	return []string{what + "; `smith egress log " + sess.Name + " --denied` lists them"}
}
