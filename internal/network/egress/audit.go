package egress

import (
	"encoding/json"
	"io"
	"sync"
	"sync/atomic"
	"time"

	"github.com/darkodemic/smith/internal/redact"
)

// Record is one audit line. BytesIn counts bytes received from the upstream
// (into the sandbox), BytesOut counts bytes the sandbox sent upstream. The
// token is never part of a record.
type Record struct {
	Time       string `json:"ts"`
	Event      string `json:"event"`
	Sandbox    string `json:"sandbox,omitempty"`
	Client     string `json:"client,omitempty"`
	Host       string `json:"host,omitempty"`
	Port       int    `json:"port,omitempty"`
	Decision   string `json:"decision"`
	Reason     string `json:"reason,omitempty"`
	Detail     string `json:"detail,omitempty"`
	BytesIn    int64  `json:"bytes_in"`
	BytesOut   int64  `json:"bytes_out"`
	DurationMS int64  `json:"duration_ms"`
}

// Audit writes JSON lines, one record per line, serialized across
// goroutines.
type Audit struct {
	mu  sync.Mutex
	enc *json.Encoder
	// Dropped counts records the writer refused (a full disk, a closed
	// file). The proxy reads it to say so in its log, since a silent audit
	// gap is worse than a loud one.
	dropped atomic.Int64
	// OnError, when set, is told about a write failure, at most once a
	// minute, so that the daemon log names the problem without one line per
	// request.
	OnError    func(err error, dropped int64)
	lastErrLog atomic.Int64
}

// NewAudit creates an audit log on w. A nil writer discards records.
func NewAudit(w io.Writer) *Audit {
	if w == nil {
		w = io.Discard
	}
	return &Audit{enc: json.NewEncoder(w)}
}

// Dropped reports how many records could not be written.
func (a *Audit) Dropped() int64 { return a.dropped.Load() }

// Log writes one record. Free-text fields are sanitized and redacted; the
// host field passes through the secret redaction too, because a refused
// request may have carried credentials in its target.
func (a *Audit) Log(r Record) {
	if r.Time == "" {
		r.Time = time.Now().UTC().Format(time.RFC3339Nano)
	}
	r.Host = redact.Secrets(redact.Line(r.Host))
	r.Reason = redact.Line(r.Reason)
	r.Detail = redact.Secrets(redact.Line(r.Detail))
	a.mu.Lock()
	err := a.enc.Encode(r)
	a.mu.Unlock()
	if err == nil {
		return
	}
	n := a.dropped.Add(1)
	if a.OnError == nil {
		return
	}
	now := time.Now().Unix()
	last := a.lastErrLog.Load()
	if now-last >= 60 && a.lastErrLog.CompareAndSwap(last, now) {
		a.OnError(err, n)
	}
}
