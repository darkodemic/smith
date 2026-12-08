package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/darkodemic/smith/internal/config"
	"github.com/darkodemic/smith/internal/daemon"
	"github.com/darkodemic/smith/internal/network/egress"
	"github.com/darkodemic/smith/internal/sandbox"
)

// egressHarness is a CLI harness whose daemon publishes proxy tokens and
// reads an audit log the test writes, with one started sandbox "demo".
type egressHarness struct {
	*cliHarness
	auditPath string
	id        string
	started   time.Time
}

func newEgressHarness(t *testing.T) *egressHarness {
	t.Helper()
	auditPath := filepath.Join(t.TempDir(), "egress-audit.jsonl")
	h := newCLIHarnessWith(t, func(cfg *config.Config, o *daemon.Options) {
		cfg.Egress.SandboxProxy = true
		o.EgressAuditPath = auditPath
	})
	h.mustRun("create", "demo", "--agent", "fake", "--project", "demo")
	h.mustRun("start", "demo", "--no-agent")
	var info sandbox.SandboxInfo
	h.runJSON(&info, "inspect", "demo")
	return &egressHarness{cliHarness: h, auditPath: auditPath, id: info.Sandbox.ID, started: info.Run.StartedAt}
}

// write replaces the audit log with records of the harness's sandbox,
// offsets counted from the start of its runtime.
func (h *egressHarness) write(records ...egress.Record) {
	h.t.Helper()
	var b bytes.Buffer
	for _, r := range records {
		r.Sandbox = h.id
		data, err := json.Marshal(r)
		if err != nil {
			h.t.Fatal(err)
		}
		b.Write(data)
		b.WriteByte('\n')
	}
	if err := os.WriteFile(h.auditPath, b.Bytes(), 0o640); err != nil {
		h.t.Fatal(err)
	}
}

func (h *egressHarness) at(offset time.Duration) string {
	return h.started.Add(offset).UTC().Format(time.RFC3339Nano)
}

// TestEgressLogShowsRequestsAndRefusals covers the command end to end over
// the control channel: after an agent hit a host that is not allowed, one
// command names the host, the port and the reason (issue #37).
func TestEgressLogShowsRequestsAndRefusals(t *testing.T) {
	h := newEgressHarness(t)
	h.write(
		egress.Record{Time: h.at(time.Second), Event: egress.EventRequest, Host: "github.com", Port: 443, Decision: egress.DecisionAllow},
		egress.Record{Time: h.at(2 * time.Second), Event: egress.EventRequest, Host: "evil.example", Port: 8443, Decision: egress.DecisionDeny, Reason: "not_allowlisted"},
		egress.Record{Time: h.at(9 * time.Second), Event: egress.EventClose, Host: "github.com", Port: 443, Decision: egress.DecisionAllow, BytesIn: 4096, BytesOut: 512, DurationMS: 8000},
	)

	out := h.mustRun("egress", "log", "demo")
	for _, want := range []string{"TIME", "DESTINATION", "allow", "github.com:443", "deny", "evil.example:8443", "not_allowlisted", "close", "4.0KiB", "512B", "8.0s"} {
		if !strings.Contains(out, want) {
			t.Fatalf("output lacks %q:\n%s", want, out)
		}
	}

	out = h.mustRun("egress", "log", "demo", "--denied")
	if !strings.Contains(out, "evil.example:8443") || strings.Contains(out, "github.com") {
		t.Fatalf("--denied must show the refusal only:\n%s", out)
	}

	out = h.mustRun("egress", "log", "demo", "--hosts")
	for _, want := range []string{"ALLOWED", "DENIED", "LAST DECISION", "github.com:443", "4.0KiB", "deny (not_allowlisted)"} {
		if !strings.Contains(out, want) {
			t.Fatalf("--hosts output lacks %q:\n%s", want, out)
		}
	}

	var res sandbox.EgressLog
	h.runJSON(&res, "egress", "log", "demo")
	if res.Sandbox != "demo" || len(res.Records) != 3 || len(res.Destinations) != 2 || res.Records[1].Reason != "not_allowlisted" {
		t.Fatalf("--json = %+v", res)
	}

	// The note of an explicit inspect points at the command.
	if all := h.mustRunAll("inspect", "demo"); !strings.Contains(all, "smith egress log demo --denied") {
		t.Fatalf("inspect must name the refusals:\n%s", all)
	}
}

// TestEgressLogWindowAndLimit covers the flags that narrow the answer and
// the note that says when records were left out.
func TestEgressLogWindowAndLimit(t *testing.T) {
	h := newEgressHarness(t)
	h.write(
		egress.Record{Time: h.at(-48 * time.Hour), Event: egress.EventRequest, Host: "old.example", Port: 443, Decision: egress.DecisionAllow},
		egress.Record{Time: h.at(time.Second), Event: egress.EventRequest, Host: "one.example", Port: 443, Decision: egress.DecisionAllow},
		egress.Record{Time: h.at(2 * time.Second), Event: egress.EventRequest, Host: "two.example", Port: 443, Decision: egress.DecisionAllow},
	)
	if out := h.mustRun("egress", "log", "demo"); strings.Contains(out, "old.example") {
		t.Fatalf("the default window is the last run:\n%s", out)
	}
	if out := h.mustRun("egress", "log", "demo", "--all"); !strings.Contains(out, "old.example") {
		t.Fatalf("--all must reach before the run:\n%s", out)
	}
	if out := h.mustRun("egress", "log", "demo", "--since", "30d"); !strings.Contains(out, "old.example") {
		t.Fatalf("--since 30d must reach before the run:\n%s", out)
	}
	all := h.mustRunAll("egress", "log", "demo", "--limit", "1")
	if strings.Contains(all, "one.example") || !strings.Contains(all, "two.example") || !strings.Contains(all, "showing the newest 1 of 2 records") {
		t.Fatalf("--limit 1 keeps the newest record and says so:\n%s", all)
	}

	h.mustFail("exclude each other", "egress", "log", "demo", "--all", "--since", "1h")
	h.mustFail("--follow", "egress", "log", "demo", "--follow", "--hosts")
	h.mustFail("--limit must be between", "egress", "log", "demo", "--limit", "0")
	h.mustFail("neither a period", "egress", "log", "demo", "--since", "yesterday")
}

// TestEgressLogWithoutAProxy covers the development daemon: it runs no
// proxy, and the command says so instead of showing an empty log.
func TestEgressLogWithoutAProxy(t *testing.T) {
	h := newCLIHarness(t)
	h.mustRun("create", "demo", "--agent", "fake", "--project", "demo")
	h.mustFail("without the egress proxy", "egress", "log", "demo")
}

// TestEgressFollowLine covers what follow mode prints under the table.
func TestEgressFollowLine(t *testing.T) {
	var out, errOut bytes.Buffer
	a := &app{stdout: &out, stderr: &errOut, color: "never"}
	ts := time.Date(2026, 1, 5, 10, 0, 0, 0, time.UTC).Format(time.RFC3339Nano)
	a.renderEgressRecords([]egress.Record{
		{Time: ts, Event: egress.EventRequest, Host: "evil.example", Port: 443, Decision: egress.DecisionDeny, Reason: "not_allowlisted"},
		{Time: ts, Event: egress.EventClose, Host: "github.com", Port: 443, Decision: egress.DecisionAllow, BytesIn: 2048, BytesOut: 100, DurationMS: 90000},
		{Time: ts, Event: egress.EventRequest, Decision: egress.DecisionDeny, Reason: "bad_request\x1b[31m"},
	}, false)
	lines := strings.Split(strings.TrimRight(out.String(), "\n"), "\n")
	if len(lines) != 3 {
		t.Fatalf("lines = %q", lines)
	}
	if !strings.HasSuffix(lines[0], "deny   evil.example:443  not_allowlisted") {
		t.Fatalf("refusal line = %q", lines[0])
	}
	if !strings.HasSuffix(lines[1], "close  github.com:443  in 2.0KiB  out 100B  1m30s") {
		t.Fatalf("close line = %q", lines[1])
	}
	if strings.Contains(lines[2], "\x1b") || !strings.Contains(lines[2], "deny   -  bad_request") {
		t.Fatalf("a record without a target, sanitized: %q", lines[2])
	}
}

func TestParseSince(t *testing.T) {
	now := time.Date(2026, 1, 5, 10, 0, 0, 0, time.UTC)
	for in, want := range map[string]time.Time{
		"30m":                  now.Add(-30 * time.Minute),
		"7d":                   now.Add(-7 * 24 * time.Hour),
		"2026-01-04T08:00:00Z": time.Date(2026, 1, 4, 8, 0, 0, 0, time.UTC),
	} {
		got, err := parseSince(in, now)
		if err != nil || !got.Equal(want) {
			t.Errorf("parseSince(%q) = %v, %v; want %v", in, got, err, want)
		}
	}
	if _, err := parseSince("soon", now); err == nil {
		t.Error("parseSince must refuse what is neither a period nor a time")
	}
}
