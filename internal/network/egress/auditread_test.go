package egress

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const (
	auditSandboxA = "11111111-1111-4111-8111-111111111111"
	auditSandboxB = "22222222-2222-4222-8222-222222222222"
)

// auditBase is the time of the first record the tests write. It lies in the
// past, as the records of a real log do: the reader skips a file whose
// last write is older than the window it was asked for.
var auditBase = time.Date(2026, 1, 5, 10, 0, 0, 0, time.UTC)

// auditLine encodes one record the way the proxy writes it.
func auditLine(t *testing.T, r Record) string {
	t.Helper()
	data, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	return string(data) + "\n"
}

func at(offset time.Duration) string {
	return auditBase.Add(offset).Format(time.RFC3339Nano)
}

func writeAudit(t *testing.T, path string, lines ...string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(strings.Join(lines, "")), 0o640); err != nil {
		t.Fatal(err)
	}
}

// TestReadAuditReturnsTheRecordsOfOneSandbox covers what `smith egress log`
// is for: the requests of the sandbox asked about, across the rotated
// files and in time order, with the other sandboxes' records left out and
// the destinations summed over all of them.
func TestReadAuditReturnsTheRecordsOfOneSandbox(t *testing.T) {
	path := filepath.Join(t.TempDir(), "egress-audit.jsonl")
	writeAudit(t, path+".2",
		auditLine(t, Record{Time: at(0), Event: EventRequest, Sandbox: auditSandboxA, Host: "github.com", Port: 443, Decision: DecisionAllow}))
	writeAudit(t, path+".1",
		auditLine(t, Record{Time: at(time.Second), Event: EventRequest, Sandbox: auditSandboxB, Host: "other.example", Port: 443, Decision: DecisionAllow}),
		auditLine(t, Record{Time: at(2 * time.Second), Event: EventClose, Sandbox: auditSandboxA, Host: "github.com", Port: 443, Decision: DecisionAllow, BytesIn: 1000, BytesOut: 200, DurationMS: 2000}))
	writeAudit(t, path,
		auditLine(t, Record{Time: at(3 * time.Second), Event: EventRequest, Sandbox: auditSandboxA, Host: "evil.example", Port: 443, Decision: DecisionDeny, Reason: "not_allowlisted"}),
		"this is not a record\n",
		auditLine(t, Record{Time: at(4 * time.Second), Event: EventRequest, Sandbox: auditSandboxA, Host: "github.com", Port: 443, Decision: DecisionAllow}))

	view, err := ReadAudit(path, AuditQuery{Sandbox: auditSandboxA, Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if view.Matched != 4 || len(view.Records) != 4 {
		t.Fatalf("matched %d, records %d: %+v", view.Matched, len(view.Records), view.Records)
	}
	for i, want := range []string{at(0), at(2 * time.Second), at(3 * time.Second), at(4 * time.Second)} {
		if view.Records[i].Time != want {
			t.Fatalf("record %d is %s, want %s", i, view.Records[i].Time, want)
		}
	}
	if len(view.Destinations) != 2 {
		t.Fatalf("destinations = %+v", view.Destinations)
	}
	// Ordered by the last request: the refusal came before the second
	// request to github.com.
	denied, github := view.Destinations[0], view.Destinations[1]
	if denied.Host != "evil.example" || denied.Denied != 1 || denied.Allowed != 0 || denied.LastReason != "not_allowlisted" {
		t.Fatalf("denied destination = %+v", denied)
	}
	if github.Host != "github.com" || github.Allowed != 2 || github.BytesIn != 1000 || github.BytesOut != 200 || github.LastDecision != DecisionAllow {
		t.Fatalf("github destination = %+v", github)
	}
}

// TestReadAuditFilters covers the window, the refusals-only view, the
// follow cursor and the limit, which keeps the newest records while the
// destinations still cover the whole window.
func TestReadAuditFilters(t *testing.T) {
	path := filepath.Join(t.TempDir(), "egress-audit.jsonl")
	var lines []string
	for i := range 10 {
		decision, reason := DecisionAllow, ""
		if i%2 == 1 {
			decision, reason = DecisionDeny, "not_allowlisted"
		}
		lines = append(lines, auditLine(t, Record{Time: at(time.Duration(i) * time.Minute), Event: EventRequest, Sandbox: auditSandboxA, Host: "h.example", Port: 443, Decision: decision, Reason: reason}))
	}
	writeAudit(t, path, lines...)

	view, err := ReadAudit(path, AuditQuery{Sandbox: auditSandboxA, Limit: 3})
	if err != nil {
		t.Fatal(err)
	}
	if view.Matched != 10 || len(view.Records) != 3 || view.Records[0].Time != at(7*time.Minute) || view.Records[2].Time != at(9*time.Minute) {
		t.Fatalf("limit: matched %d, records %+v", view.Matched, view.Records)
	}
	if d := view.Destinations[0]; d.Allowed != 5 || d.Denied != 5 {
		t.Fatalf("the destinations must cover the whole window: %+v", d)
	}

	view, err = ReadAudit(path, AuditQuery{Sandbox: auditSandboxA, Since: auditBase.Add(6 * time.Minute), Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	if len(view.Records) != 4 || view.Records[0].Time != at(6*time.Minute) {
		t.Fatalf("since is inclusive: %+v", view.Records)
	}

	view, err = ReadAudit(path, AuditQuery{Sandbox: auditSandboxA, After: auditBase.Add(6 * time.Minute), Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	if len(view.Records) != 3 || view.Records[0].Time != at(7*time.Minute) {
		t.Fatalf("after is exclusive: %+v", view.Records)
	}

	view, err = ReadAudit(path, AuditQuery{Sandbox: auditSandboxA, DeniedOnly: true, Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	if len(view.Records) != 5 || view.Destinations[0].Allowed != 0 || view.Destinations[0].Denied != 5 {
		t.Fatalf("denied only: %+v %+v", view.Records, view.Destinations)
	}

	view, err = ReadAudit(path, AuditQuery{Sandbox: auditSandboxA})
	if err != nil {
		t.Fatal(err)
	}
	if len(view.Records) != 0 || view.Matched != 10 || len(view.Destinations) != 1 {
		t.Fatalf("without a limit only the destinations come back: %+v", view)
	}
}

// TestReadAuditFindsTheWindowInALargeFile covers the bisection: a file past
// the threshold is entered near the bound, and the answer is the same as a
// read from the start would give.
func TestReadAuditFindsTheWindowInALargeFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "egress-audit.jsonl")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	const total = 20000
	for i := range total {
		sandbox := auditSandboxB
		if i%10 == 0 {
			sandbox = auditSandboxA
		}
		if _, err := f.WriteString(auditLine(t, Record{Time: at(time.Duration(i) * time.Second), Event: EventRequest, Sandbox: sandbox, Host: "h.example", Port: 443, Decision: DecisionAllow})); err != nil {
			t.Fatal(err)
		}
	}
	info, _ := f.Stat()
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if info.Size() < seekThreshold {
		t.Fatalf("the fixture must be past the bisection threshold, got %d bytes", info.Size())
	}
	// The file's modification time is now; the window lies inside it.
	since := auditBase.Add(15000 * time.Second)
	view, err := ReadAudit(path, AuditQuery{Sandbox: auditSandboxA, Since: since, Limit: 1000})
	if err != nil {
		t.Fatal(err)
	}
	if view.Matched != 500 || view.Records[0].Time != at(15000*time.Second) || view.Records[499].Time != at(19990*time.Second) {
		t.Fatalf("matched %d, first %s, last %s", view.Matched, view.Records[0].Time, view.Records[len(view.Records)-1].Time)
	}
	offset := auditLowerBound(mustOpen(t, path), info.Size(), since)
	if offset == 0 || offset > info.Size()*3/4+int64(2*maxAuditLine) {
		t.Fatalf("the scan must start near the bound, not at %d of %d", offset, info.Size())
	}
}

func mustOpen(t *testing.T, path string) *os.File {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })
	return f
}

// TestReadAuditSkipsWhatItMayNotTrust covers the reader's stance towards a
// directory another account owns: a rotated file it cannot open is named
// and skipped, a symbolic link is never followed, an overlong line is
// dropped, and a missing or unreadable current file is an error.
func TestReadAuditSkipsWhatItMayNotTrust(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "egress-audit.jsonl")
	secret := filepath.Join(dir, "secret")
	writeAudit(t, secret, auditLine(t, Record{Time: at(0), Event: EventRequest, Sandbox: auditSandboxA, Host: "from-a-link.example", Port: 443, Decision: DecisionAllow}))
	if err := os.Symlink(secret, path+".1"); err != nil {
		t.Fatal(err)
	}
	writeAudit(t, path,
		auditLine(t, Record{Time: at(time.Second), Event: EventRequest, Sandbox: auditSandboxA, Host: strings.Repeat("x", maxAuditLine), Port: 443, Decision: DecisionAllow}),
		auditLine(t, Record{Time: at(2 * time.Second), Event: EventRequest, Sandbox: auditSandboxA, Host: "ok.example", Port: 443, Decision: DecisionAllow}))

	view, err := ReadAudit(path, AuditQuery{Sandbox: auditSandboxA, Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(view.Records) != 1 || view.Records[0].Host != "ok.example" {
		t.Fatalf("records = %+v", view.Records)
	}
	if len(view.Unreadable) != 1 || view.Unreadable[0] != "egress-audit.jsonl.1" {
		t.Fatalf("the link must be reported as unreadable: %v", view.Unreadable)
	}

	if _, err := ReadAudit(filepath.Join(dir, "missing.jsonl"), AuditQuery{Sandbox: auditSandboxA}); !os.IsNotExist(err) {
		t.Fatalf("a missing current file must be a not-exist error, got %v", err)
	}
	if _, err := ReadAudit(path, AuditQuery{}); err == nil {
		t.Fatal("a query without a sandbox must be refused")
	}
	if os.Geteuid() == 0 {
		return
	}
	if err := os.Chmod(path, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadAudit(path, AuditQuery{Sandbox: auditSandboxA}); !os.IsPermission(err) {
		t.Fatalf("an unreadable current file must be a permission error, got %v", err)
	}
}
