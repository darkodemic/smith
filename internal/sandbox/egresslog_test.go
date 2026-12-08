package sandbox

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/darkodemic/smith/internal/agent"
	fakeagent "github.com/darkodemic/smith/internal/agent/fake"
	"github.com/darkodemic/smith/internal/network/egress"
	"github.com/darkodemic/smith/internal/ops"
)

// egressLogHarness is a service whose egress manager reads an audit log
// the test writes, with one started sandbox.
type egressLogHarness struct {
	*harness
	auditPath string
	sandboxID string
	started   time.Time
}

func newEgressLogHarness(t *testing.T) *egressLogHarness {
	t.Helper()
	h := newHarness(t)
	dir := t.TempDir()
	em := NewEgressManager(filepath.Join(dir, "egress-tokens"), "10.0.2.2", 3128)
	em.AuditPath = filepath.Join(dir, "egress-audit.jsonl")
	svc, err := New(Options{Store: h.st, Backend: h.be, Adapters: map[string]agent.Adapter{"fake": fakeagent.New()},
		Config: h.cfg, Egress: em, Holder: "test-daemon",
		AgentStopGrace: 60 * time.Millisecond, PollInterval: 5 * time.Millisecond, StopGrace: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	h.svc = svc
	h.create("demo")
	info := h.start("demo", true)
	return &egressLogHarness{harness: h, auditPath: em.AuditPath, sandboxID: info.Sandbox.ID, started: info.Run.StartedAt}
}

// write replaces the audit log with the given records; a record without a
// sandbox gets this harness's.
func (h *egressLogHarness) write(records ...egress.Record) {
	h.t.Helper()
	var b strings.Builder
	for _, r := range records {
		if r.Sandbox == "" {
			r.Sandbox = h.sandboxID
		}
		data, err := json.Marshal(r)
		if err != nil {
			h.t.Fatal(err)
		}
		b.Write(data)
		b.WriteByte('\n')
	}
	if err := os.WriteFile(h.auditPath, []byte(b.String()), 0o640); err != nil {
		h.t.Fatal(err)
	}
}

func (h *egressLogHarness) at(offset time.Duration) string {
	return h.started.Add(offset).UTC().Format(time.RFC3339Nano)
}

// TestEgressLogShowsTheLatestRunByDefault covers the window: without a
// bound the answer starts at the sandbox's latest run, so what an earlier
// run did is left out, and All brings it back.
func TestEgressLogShowsTheLatestRunByDefault(t *testing.T) {
	h := newEgressLogHarness(t)
	h.write(
		egress.Record{Time: h.at(-time.Hour), Event: egress.EventRequest, Host: "old.example", Port: 443, Decision: egress.DecisionAllow},
		egress.Record{Time: h.at(time.Second), Event: egress.EventRequest, Host: "github.com", Port: 443, Decision: egress.DecisionAllow},
		egress.Record{Time: h.at(2 * time.Second), Event: egress.EventRequest, Host: "evil.example", Port: 443, Decision: egress.DecisionDeny, Reason: "not_allowlisted"},
		egress.Record{Time: h.at(3 * time.Second), Event: egress.EventRequest, Sandbox: "33333333-3333-4333-8333-333333333333", Host: "other.example", Port: 443, Decision: egress.DecisionAllow},
	)
	res, err := h.svc.EgressLog(h.ctx, "demo", EgressLogOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if res.Sandbox != "demo" || res.SandboxID != h.sandboxID || res.Since == "" {
		t.Fatalf("result header = %+v", res)
	}
	if len(res.Records) != 2 || res.Records[0].Host != "github.com" || res.Records[1].Host != "evil.example" || res.Truncated {
		t.Fatalf("records = %+v", res.Records)
	}

	res, err = h.svc.EgressLog(h.ctx, "demo", EgressLogOptions{All: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Records) != 3 || res.Records[0].Host != "old.example" || res.Since != "" {
		t.Fatalf("--all must reach before the run: %+v", res)
	}

	res, err = h.svc.EgressLog(h.ctx, "demo", EgressLogOptions{DeniedOnly: true, Limit: -1})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Records) != 0 || len(res.Destinations) != 1 || res.Destinations[0].Host != "evil.example" || res.Matched != 1 {
		t.Fatalf("a negative limit returns the destinations only: %+v", res)
	}

	res, err = h.svc.EgressLog(h.ctx, "demo", EgressLogOptions{Limit: 1})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Records) != 1 || res.Records[0].Host != "evil.example" || !res.Truncated || res.Matched != 2 {
		t.Fatalf("the limit keeps the newest record and says so: %+v", res)
	}
}

// TestEgressLogErrorsNameTheCause covers the three ways there is nothing to
// read: a daemon without the proxy, a log that does not exist yet, and a
// log smithd may not read, which is what a host looks like before the
// install that gives the log directory the control group.
func TestEgressLogErrorsNameTheCause(t *testing.T) {
	plain := newHarness(t)
	plain.create("demo")
	if _, err := plain.svc.EgressLog(plain.ctx, "demo", EgressLogOptions{}); ops.CategoryOf(err) != ops.CategoryPrecondition || !strings.Contains(err.Error(), "without the egress proxy") {
		t.Fatalf("no proxy: %v", err)
	}

	h := newEgressLogHarness(t)
	if _, err := h.svc.EgressLog(h.ctx, "demo", EgressLogOptions{}); ops.CategoryOf(err) != ops.CategoryNotFound {
		t.Fatalf("missing log: %v", err)
	}
	if _, err := h.svc.EgressLog(h.ctx, "nobody", EgressLogOptions{}); ops.CategoryOf(err) != ops.CategoryNotFound {
		t.Fatalf("unknown sandbox: %v", err)
	}
	if os.Geteuid() == 0 {
		return
	}
	h.write()
	if err := os.Chmod(h.auditPath, 0); err != nil {
		t.Fatal(err)
	}
	_, err := h.svc.EgressLog(h.ctx, "demo", EgressLogOptions{})
	var oe *ops.Error
	if !errors.As(err, &oe) || oe.Category != ops.CategoryPrecondition || !strings.Contains(oe.Remediation, "smith install") {
		t.Fatalf("unreadable log: %v", err)
	}
}

// TestEgressLogFitsOneControlLine covers the size bound: an answer that
// would not fit the control channel loses its oldest records and says so.
func TestEgressLogFitsOneControlLine(t *testing.T) {
	res := &EgressLog{Sandbox: "demo"}
	for i := range MaxEgressLogLimit {
		res.Records = append(res.Records, egress.Record{Time: time.Unix(int64(i), 0).UTC().Format(time.RFC3339Nano), Event: egress.EventRequest,
			Host: strings.Repeat("h", 2000), Decision: egress.DecisionDeny, Detail: strings.Repeat("d", 2000)})
	}
	newest := res.Records[len(res.Records)-1].Time
	fitEgressLog(res)
	data, err := json.Marshal(res)
	if err != nil {
		t.Fatal(err)
	}
	if len(data) > maxEgressLogBytes || !res.Truncated || len(res.Records) == 0 || res.Records[len(res.Records)-1].Time != newest {
		t.Fatalf("%d bytes, %d records, truncated %v", len(data), len(res.Records), res.Truncated)
	}
}

// TestInspectNotesDeniedEgress covers the note of an explicit inspect: the
// refusals since the runtime started, with the hosts and the command that
// lists them, and nothing when the proxy refused nothing.
func TestInspectNotesDeniedEgress(t *testing.T) {
	h := newEgressLogHarness(t)
	h.write(
		egress.Record{Time: h.at(-time.Hour), Event: egress.EventRequest, Host: "before.example", Port: 443, Decision: egress.DecisionDeny, Reason: "not_allowlisted"},
		egress.Record{Time: h.at(time.Second), Event: egress.EventRequest, Host: "github.com", Port: 443, Decision: egress.DecisionAllow},
	)
	info, err := h.svc.InspectChecked(h.ctx, "demo")
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range info.Warnings {
		if strings.Contains(w, "egress") {
			t.Fatalf("no refusal in this run, yet: %s", w)
		}
	}

	h.write(
		egress.Record{Time: h.at(time.Second), Event: egress.EventRequest, Host: "a.example", Port: 443, Decision: egress.DecisionDeny, Reason: "not_allowlisted"},
		egress.Record{Time: h.at(2 * time.Second), Event: egress.EventRequest, Host: "b.example", Port: 8443, Decision: egress.DecisionDeny, Reason: "not_allowlisted"},
		egress.Record{Time: h.at(3 * time.Second), Event: egress.EventRequest, Host: "a.example", Port: 443, Decision: egress.DecisionDeny, Reason: "not_allowlisted"},
	)
	info, err = h.svc.InspectChecked(h.ctx, "demo")
	if err != nil {
		t.Fatal(err)
	}
	var note string
	for _, w := range info.Warnings {
		if strings.Contains(w, "egress") {
			note = w
		}
	}
	for _, want := range []string{"refused 3 request(s)", "a.example:443, b.example:8443", "`smith egress log demo --denied`"} {
		if !strings.Contains(note, want) {
			t.Fatalf("note %q lacks %q", note, want)
		}
	}
	// A plain inspect, which many commands call, does not read the log.
	plain, err := h.svc.Inspect(h.ctx, "demo")
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range plain.Warnings {
		if strings.Contains(w, "egress") {
			t.Fatalf("a plain inspect must not carry the note: %s", w)
		}
	}
}
