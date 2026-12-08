package egress

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// DefaultAuditPath is where smith-egress.service writes the audit log. The
// directory is made by `smith install` as the proxy account with the control
// group and the setgid bit, so the files the proxy writes carry that group
// and smithd reads them without being a member of the proxy's own group
// (ADR-0006, amendment for `smith egress log`).
const DefaultAuditPath = "/var/log/smith/egress-audit.jsonl"

// DecisionAllow and DecisionDeny are the two values of Record.Decision.
const (
	DecisionAllow = "allow"
	DecisionDeny  = "deny"
)

// EventRequest and EventClose are the two values of Record.Event: one
// record when the proxy decides about a request, one more when an admitted
// connection ends, with its byte counts.
const (
	EventRequest = "request"
	EventClose   = "close"
)

// maxAuditLine bounds one record. The proxy writes far shorter lines; a
// longer one is skipped rather than held in memory.
const maxAuditLine = 64 << 10

// seekThreshold is the file size from which a time bound is located by
// bisection instead of reading the file from its start.
const seekThreshold = 1 << 20

// seekSlack is how far before a time bound the bisection stops. Records
// get their timestamp before they take the writer's lock, so two of them
// may be a moment out of order in the file.
const seekSlack = 2 * time.Second

// AuditQuery selects the records of one sandbox.
type AuditQuery struct {
	// Sandbox is the sandbox UUID as the audit log records it. Required.
	Sandbox string
	// Since is the inclusive lower bound of the window; zero means none.
	Since time.Time
	// After is an exclusive lower bound, the timestamp of the last record a
	// caller that follows the log has already seen; zero means none.
	After time.Time
	// DeniedOnly keeps only the requests the proxy refused.
	DeniedOnly bool
	// Limit is how many of the newest records to return; zero returns
	// none, which leaves the destinations.
	Limit int
}

// AuditDestination sums up what one sandbox did with one host and port
// inside the window.
type AuditDestination struct {
	Host string `json:"host"`
	Port int    `json:"port,omitempty"`
	// Allowed and Denied count requests by the proxy's decision.
	Allowed int `json:"allowed"`
	Denied  int `json:"denied"`
	// BytesIn and BytesOut are summed over the connections that ended.
	BytesIn  int64 `json:"bytes_in"`
	BytesOut int64 `json:"bytes_out"`
	// Last is the newest request: when, the decision and, for a refusal,
	// the reason.
	LastTime     string `json:"last_ts"`
	LastDecision string `json:"last_decision"`
	LastReason   string `json:"last_reason,omitempty"`
}

// AuditView is what ReadAudit found.
type AuditView struct {
	// Records are the newest matching records, oldest first.
	Records []Record
	// Destinations cover the whole window, not only Records, ordered by
	// the time of their last request, newest last.
	Destinations []AuditDestination
	// Matched is how many records the window holds; more than
	// len(Records) when the limit cut the list.
	Matched int
	// Unreadable names the rotated files that could not be opened, which
	// is what files written before the directory carried the control group
	// look like.
	Unreadable []string
}

// ReadAudit reads the audit log at path with its rotations (path.1 and up)
// and returns the records of one sandbox. The current file must be
// readable; a rotated file that is not is named in the view and skipped.
//
// The directory belongs to the proxy account, so nothing in it is trusted:
// files are opened without following a symbolic link and must be regular,
// lines are bounded, and only what parses as a record is returned.
func ReadAudit(path string, q AuditQuery) (*AuditView, error) {
	if q.Sandbox == "" {
		return nil, errors.New("audit query without a sandbox")
	}
	bound := q.Since
	if q.After.After(bound) {
		bound = q.After
	}
	view := &AuditView{}
	acc := newAuditAccumulator(q)
	files := append(rotatedAuditFiles(path), path)
	for i, name := range files {
		current := i == len(files)-1
		f, err := openAuditFile(name)
		if err != nil {
			if current {
				return nil, err
			}
			if !os.IsNotExist(err) {
				view.Unreadable = append(view.Unreadable, filepath.Base(name))
			}
			continue
		}
		err = scanAuditFile(f, bound, acc)
		_ = f.Close()
		if err != nil {
			if current {
				return nil, err
			}
			view.Unreadable = append(view.Unreadable, filepath.Base(name))
		}
	}
	view.Records, view.Destinations, view.Matched = acc.result()
	return view, nil
}

// rotatedAuditFiles lists path.N for every N that exists, oldest first.
// The proxy shifts the files while it runs; a rotation between this
// listing and the reads can hide one file from a single call, which a
// diagnostic view accepts.
func rotatedAuditFiles(path string) []string {
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil {
		return nil
	}
	prefix := filepath.Base(path) + "."
	var ns []int
	for _, e := range entries {
		suffix, ok := strings.CutPrefix(e.Name(), prefix)
		if !ok {
			continue
		}
		if n, err := strconv.Atoi(suffix); err == nil && n > 0 {
			ns = append(ns, n)
		}
	}
	sort.Sort(sort.Reverse(sort.IntSlice(ns)))
	out := make([]string, 0, len(ns))
	for _, n := range ns {
		out = append(out, path+"."+strconv.Itoa(n))
	}
	return out
}

// openAuditFile opens one log file for reading, refusing a symbolic link
// and anything that is not a regular file.
func openAuditFile(name string) (*os.File, error) {
	f, err := os.OpenFile(filepath.Clean(name), os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	if !info.Mode().IsRegular() {
		_ = f.Close()
		return nil, &os.PathError{Op: "open", Path: name, Err: errors.New("not a regular file")}
	}
	return f, nil
}

// scanAuditFile feeds the records of one file to the accumulator. A file
// whose last write is older than the bound holds nothing of the window and
// is not read; a large one is entered near the bound.
func scanAuditFile(f *os.File, bound time.Time, acc *auditAccumulator) error {
	info, err := f.Stat()
	if err != nil {
		return err
	}
	if !bound.IsZero() && info.ModTime().Before(bound.Add(-seekSlack)) {
		return nil
	}
	// skipFirst drops the line the scan starts in when it does not start
	// at the beginning of the file: the offset falls inside a line.
	skipFirst := false
	if !bound.IsZero() && info.Size() >= seekThreshold {
		offset := auditLowerBound(f, info.Size(), bound.Add(-seekSlack))
		if _, err := f.Seek(offset, io.SeekStart); err != nil {
			return err
		}
		skipFirst = offset > 0
	}
	r := bufio.NewReaderSize(f, 256<<10)
	for {
		line, err := readAuditLine(r)
		if skipFirst {
			skipFirst = false
		} else if len(line) > 0 {
			acc.add(line)
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
	}
}

// readAuditLine returns the next line without its newline. A line longer
// than maxAuditLine is consumed and returned empty.
func readAuditLine(r *bufio.Reader) ([]byte, error) {
	var line []byte
	tooLong := false
	for {
		part, err := r.ReadSlice('\n')
		if !tooLong {
			if len(line)+len(part) > maxAuditLine {
				tooLong, line = true, nil
			} else {
				line = append(line, part...)
			}
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		return bytes.TrimRight(line, "\r\n"), err
	}
}

// auditLowerBound returns an offset at or before the first record of f
// whose timestamp is not before bound, found by bisection over the file:
// the records are appended in time order. An offset whose following line
// cannot be read as a record counts as inside the window, so a damaged
// stretch makes the scan start earlier, never later.
func auditLowerBound(f *os.File, size int64, bound time.Time) int64 {
	lo, hi := int64(0), size
	buf := make([]byte, 2*maxAuditLine)
	for hi-lo > int64(len(buf)) {
		mid := lo + (hi-lo)/2
		ts, ok := auditTimeAt(f, mid, buf)
		if ok && ts.Before(bound) {
			lo = mid
		} else {
			hi = mid
		}
	}
	return lo
}

// auditTimeAt reads the timestamp of the first whole line that starts
// after offset.
func auditTimeAt(f *os.File, offset int64, buf []byte) (time.Time, bool) {
	n, err := f.ReadAt(buf, offset)
	if n == 0 || (err != nil && !errors.Is(err, io.EOF)) {
		return time.Time{}, false
	}
	chunk := buf[:n]
	start := bytes.IndexByte(chunk, '\n')
	if start < 0 {
		return time.Time{}, false
	}
	chunk = chunk[start+1:]
	end := bytes.IndexByte(chunk, '\n')
	if end < 0 {
		return time.Time{}, false
	}
	var head struct {
		Time string `json:"ts"`
	}
	if json.Unmarshal(chunk[:end], &head) != nil {
		return time.Time{}, false
	}
	ts, err := time.Parse(time.RFC3339Nano, head.Time)
	return ts, err == nil
}

// auditAccumulator filters the lines of the files and keeps the newest
// records and the per-destination sums.
type auditAccumulator struct {
	q      AuditQuery
	needle []byte

	// ring holds the newest q.Limit records; next is where the following
	// one goes once it is full.
	ring    []Record
	next    int
	matched int

	dests map[string]*AuditDestination
	order []string
}

func newAuditAccumulator(q AuditQuery) *auditAccumulator {
	return &auditAccumulator{q: q, needle: []byte(q.Sandbox), dests: map[string]*AuditDestination{}}
}

// add takes one line of a log file.
func (a *auditAccumulator) add(line []byte) {
	// Most lines belong to other sandboxes; the byte search spares them
	// the JSON decoder.
	if !bytes.Contains(line, a.needle) {
		return
	}
	var r Record
	if json.Unmarshal(line, &r) != nil || r.Sandbox != a.q.Sandbox {
		return
	}
	ts, err := time.Parse(time.RFC3339Nano, r.Time)
	if err != nil {
		return
	}
	if !a.q.Since.IsZero() && ts.Before(a.q.Since) {
		return
	}
	if !a.q.After.IsZero() && !ts.After(a.q.After) {
		return
	}
	if a.q.DeniedOnly && r.Decision != DecisionDeny {
		return
	}
	a.matched++
	a.sum(r)
	if a.q.Limit <= 0 {
		return
	}
	if len(a.ring) < a.q.Limit {
		a.ring = append(a.ring, r)
		return
	}
	a.ring[a.next] = r
	a.next = (a.next + 1) % len(a.ring)
}

// sum adds one record to its destination.
func (a *auditAccumulator) sum(r Record) {
	key := r.Host + ":" + strconv.Itoa(r.Port)
	d, ok := a.dests[key]
	if !ok {
		d = &AuditDestination{Host: r.Host, Port: r.Port}
		a.dests[key] = d
		a.order = append(a.order, key)
	}
	if r.Event == EventClose {
		d.BytesIn += r.BytesIn
		d.BytesOut += r.BytesOut
		return
	}
	if r.Decision == DecisionDeny {
		d.Denied++
	} else {
		d.Allowed++
	}
	d.LastTime, d.LastDecision, d.LastReason = r.Time, r.Decision, r.Reason
}

// result returns the kept records oldest first, the destinations ordered
// by their last request, and how many records matched.
func (a *auditAccumulator) result() ([]Record, []AuditDestination, int) {
	records := make([]Record, 0, len(a.ring))
	records = append(records, a.ring[a.next:]...)
	records = append(records, a.ring[:a.next]...)
	dests := make([]AuditDestination, 0, len(a.order))
	for _, key := range a.order {
		dests = append(dests, *a.dests[key])
	}
	sort.SliceStable(dests, func(i, j int) bool { return dests[i].LastTime < dests[j].LastTime })
	return records, dests, a.matched
}
