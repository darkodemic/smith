package daemon

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"math"
	"mime"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	"github.com/darkodemic/smith/internal/network/egress"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/store"
	"github.com/darkodemic/smith/internal/uuidx"
)

// smithd's OpenTelemetry receiver (ADR-0026 D6) takes the metrics Claude
// Code's exporter sends from a sandbox: OTLP/HTTP with JSON, through
// smith-egress, which ends the exporter's CONNECT to otel.smith.internal:4318
// on this socket after a first line naming the sandbox of the proxy token.
// It keeps token usage, cost and active time per sandbox, profile and model
// in minute buckets, and only those numbers: no attribute that names a
// person is read.
const (
	// A real export is tens of kilobytes.
	maxMetricsBody = 1 << 20
	// usageKeepMinutes is how long minute buckets are kept before they are
	// rolled up into days.
	usageKeepMinutes = 30 * 24 * time.Hour
	usageRollupEvery = time.Hour
	// What a sandbox sends is bounded, so a compromised one can neither break
	// the sums nor grow the registry without limit. A point counts only with
	// a finite value below a ceiling far above any real minute, and at its
	// own time only within the window an exporter reports from. A model name
	// is cut, a sandbox names at most so many models a day (the rest count
	// as "other"), and it exports at most so often: Claude Code exports once
	// a minute and when it exits.
	pointPast        = time.Hour
	pointFuture      = time.Minute
	maxPointTokens   = 1e9
	maxPointSeconds  = 24 * 60 * 60
	maxPointCostUSD  = 1e4
	maxModelName     = 128
	maxModelsPerDay  = 8
	otherModel       = "other"
	maxExportBuckets = 64
	exportBurst      = 20
	exportRefill     = 2 * time.Second
)

type telemetryServer struct {
	srv    *http.Server
	path   string
	cancel context.CancelFunc
}

// exportGate keeps, per sandbox, how many exports it may still send and
// which models it named today.
type exportGate struct {
	mu        sync.Mutex
	day       string
	sandboxes map[string]*exportState
}

type exportState struct {
	tokens float64
	at     time.Time
	models map[string]bool
}

func newExportGate() *exportGate { return &exportGate{sandboxes: map[string]*exportState{}} }

// state returns the sandbox's record, starting all of them afresh on a new
// day.
func (g *exportGate) state(sandboxID string, now time.Time) *exportState {
	if day := now.UTC().Format(time.DateOnly); day != g.day {
		g.day, g.sandboxes = day, map[string]*exportState{}
	}
	st, ok := g.sandboxes[sandboxID]
	if !ok {
		st = &exportState{tokens: exportBurst, at: now, models: map[string]bool{}}
		g.sandboxes[sandboxID] = st
	}
	return st
}

// allow takes one export from the sandbox's budget: a burst of exportBurst,
// refilled by one every exportRefill.
func (g *exportGate) allow(sandboxID string, now time.Time) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	st := g.state(sandboxID, now)
	st.tokens = min(exportBurst, st.tokens+float64(now.Sub(st.at))/float64(exportRefill))
	st.at = now
	if st.tokens < 1 {
		return false
	}
	st.tokens--
	return true
}

// model is the name a point's model is kept under: its own while the
// sandbox named fewer than maxModelsPerDay today, "other" after that.
func (g *exportGate) model(sandboxID, name string, now time.Time) string {
	g.mu.Lock()
	defer g.mu.Unlock()
	st := g.state(sandboxID, now)
	if st.models[name] || name == "" {
		return name
	}
	if len(st.models) >= maxModelsPerDay {
		return otherModel
	}
	st.models[name] = true
	return name
}

type preambleKey struct{}

// preambleConn reads the proxy's first line before anything else: the
// sandbox the request comes from.
type preambleConn struct {
	net.Conn
	r       *bufio.Reader
	once    sync.Once
	sandbox string
	err     error
}

var errNoPreamble = errors.New("the connection does not start with the proxy's sandbox line")

func (c *preambleConn) Read(p []byte) (int, error) {
	c.once.Do(func() {
		line, err := c.r.ReadSlice('\n')
		if err != nil {
			c.err = errNoPreamble
			return
		}
		id, ok := egress.ParseTelemetryPreamble(string(line))
		if !ok || !uuidx.Valid(id) {
			c.err = errNoPreamble
			return
		}
		c.sandbox = id
	})
	if c.err != nil {
		return 0, c.err
	}
	return c.r.Read(p)
}

type preambleListener struct{ net.Listener }

func (l preambleListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	return &preambleConn{Conn: c, r: bufio.NewReaderSize(c, 4096)}, nil
}

// startTelemetry listens on the receiver's socket in the egress token
// directory. A daemon without the sandbox proxy has no receiver.
func (d *Daemon) startTelemetry(ctx context.Context) error {
	if d.egress == nil || d.telemetry != nil {
		return nil
	}
	path := filepath.Join(d.egress.TokenDir, egress.TelemetrySocketName)
	if info, err := os.Lstat(path); err == nil {
		if info.Mode().Type() != fs.ModeSocket {
			return ops.Newf(ops.CategoryPrecondition, "%s exists and is not a socket", path)
		}
		_ = os.Remove(path)
	}
	ln, err := net.Listen("unix", path)
	if err != nil {
		return ops.Wrap(ops.CategoryBackend, err, "cannot listen on "+path)
	}
	if err := os.Chmod(path, 0o660); err != nil {
		_ = ln.Close()
		return ops.Wrap(ops.CategoryBackend, err, "cannot open "+path+" to the proxy")
	}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/metrics", d.handleMetrics)
	srv := &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		IdleTimeout:       2 * time.Minute,
		ConnContext: func(ctx context.Context, c net.Conn) context.Context {
			return context.WithValue(ctx, preambleKey{}, c)
		},
	}
	go func() {
		if err := srv.Serve(preambleListener{ln}); err != nil && !errors.Is(err, http.ErrServerClosed) {
			d.logger.Error("telemetry receiver stopped", "error", err.Error())
		}
	}()
	rctx, cancel := context.WithCancel(ctx)
	go d.rollupLoop(rctx)
	d.telemetry = &telemetryServer{srv: srv, path: path, cancel: cancel}
	d.logger.Info("telemetry receiver listening", "socket", path)
	return nil
}

func (d *Daemon) stopTelemetry() {
	if d.telemetry == nil {
		return
	}
	d.telemetry.cancel()
	_ = d.telemetry.srv.Close()
	_ = os.Remove(d.telemetry.path)
	d.telemetry = nil
}

// rollupLoop folds old minute buckets into days, hourly.
func (d *Daemon) rollupLoop(ctx context.Context) {
	tick := time.NewTicker(usageRollupEvery)
	defer tick.Stop()
	for {
		if n, err := d.store.RollupAgentUsage(ctx, time.Now().Add(-usageKeepMinutes)); err != nil {
			d.logger.Warn("usage rollup failed", "error", err.Error())
		} else if n > 0 {
			d.logger.Info("usage rolled up into days", "minutes", n)
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// OTLP/HTTP JSON (opentelemetry-proto, ExportMetricsServiceRequest): only
// the fields smithd reads.
type otlpMetrics struct {
	ResourceMetrics []struct {
		ScopeMetrics []struct {
			Metrics []struct {
				Name string `json:"name"`
				Sum  *struct {
					DataPoints             []otlpPoint     `json:"dataPoints"`
					AggregationTemporality json.RawMessage `json:"aggregationTemporality"`
				} `json:"sum"`
			} `json:"metrics"`
		} `json:"scopeMetrics"`
	} `json:"resourceMetrics"`
}

type otlpPoint struct {
	Attributes []struct {
		Key   string `json:"key"`
		Value struct {
			StringValue *string `json:"stringValue"`
		} `json:"value"`
	} `json:"attributes"`
	TimeUnixNano json.RawMessage `json:"timeUnixNano"`
	AsDouble     *float64        `json:"asDouble"`
	AsInt        json.RawMessage `json:"asInt"`
}

func (p otlpPoint) attr(key string) string {
	for _, a := range p.Attributes {
		if a.Key == key && a.Value.StringValue != nil {
			return *a.Value.StringValue
		}
	}
	return ""
}

// value is the point's value; zero when it is not a finite number, so the
// caller drops it.
func (p otlpPoint) value() float64 {
	v := jsonNumber(p.AsInt)
	if p.AsDouble != nil {
		v = *p.AsDouble
	}
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	return v
}

func (p otlpPoint) at(now time.Time) time.Time {
	if ns := jsonNumber(p.TimeUnixNano); ns > 0 {
		t := time.Unix(0, int64(ns)).UTC()
		if t.After(now.Add(-pointPast)) && t.Before(now.Add(pointFuture)) {
			return t
		}
	}
	return now
}

// model is the point's model name, cut to a bounded length.
func (p otlpPoint) model() string {
	m := p.attr("model")
	if len(m) > maxModelName {
		m = m[:maxModelName]
	}
	return m
}

// jsonNumber reads an OTLP integer, which JSON carries as a string or a
// number; zero when it is neither.
func jsonNumber(raw json.RawMessage) float64 {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		f, _ := strconv.ParseFloat(s, 64)
		return f
	}
	var f float64
	_ = json.Unmarshal(raw, &f)
	return f
}

// delta reports a delta sum: Claude Code exports deltas (spike S6), which
// add up directly. A cumulative sum would count everything again each time.
func delta(raw json.RawMessage) bool {
	var n int
	if json.Unmarshal(raw, &n) == nil {
		return n == 1
	}
	var s string
	return json.Unmarshal(raw, &s) == nil && s == "AGGREGATION_TEMPORALITY_DELTA"
}

// handleMetrics adds an export to the usage buckets of the sandbox the proxy
// named. The profile and the project come from smithd's own records, never
// from the exporter's attributes, which the sandbox controls.
func (d *Daemon) handleMetrics(w http.ResponseWriter, r *http.Request) {
	pc, _ := r.Context().Value(preambleKey{}).(*preambleConn)
	if pc == nil || pc.sandbox == "" {
		http.Error(w, "no sandbox", http.StatusBadRequest)
		return
	}
	if ct := r.Header.Get("Content-Type"); ct != "" {
		if mt, _, err := mime.ParseMediaType(ct); err != nil || mt != "application/json" {
			http.Error(w, "only OTLP/HTTP with JSON is received", http.StatusUnsupportedMediaType)
			return
		}
	}
	if !d.exports.allow(pc.sandbox, time.Now()) {
		w.Header().Set("Retry-After", strconv.Itoa(int(exportRefill/time.Second)))
		http.Error(w, "too many exports", http.StatusTooManyRequests)
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxMetricsBody))
	var tooBig *http.MaxBytesError
	if errors.As(err, &tooBig) {
		http.Error(w, "the export is too big", http.StatusRequestEntityTooLarge)
		return
	}
	var req otlpMetrics
	if err != nil || json.Unmarshal(body, &req) != nil {
		http.Error(w, "not an OTLP metrics request", http.StatusBadRequest)
		return
	}
	ctx := context.WithoutCancel(r.Context())
	rows := d.usageRows(ctx, pc.sandbox, &req, time.Now())
	if err := d.store.AddAgentUsage(ctx, rows); err != nil {
		d.logger.Warn("cannot store the agent usage", "sandbox", pc.sandbox, "error", err.Error())
		http.Error(w, "not stored", http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = io.WriteString(w, "{}")
}

// usageRows turns an export into usage buckets.
func (d *Daemon) usageRows(ctx context.Context, sandboxID string, req *otlpMetrics, now time.Time) []store.AgentUsage {
	base := store.AgentUsage{Span: store.UsageMinute, SandboxID: sandboxID}
	if sb, err := d.store.GetSandbox(ctx, sandboxID); err == nil {
		base.SandboxName, base.ProjectID = sb.Name, sb.ProjectID
	}
	if e, err := d.store.LatestAgentExecution(ctx, sandboxID); err == nil && e != nil {
		base.ProfileID = e.ProfileID
	}
	type key struct {
		bucket time.Time
		model  string
	}
	acc := map[key]*store.AgentUsage{}
	var spill store.AgentUsage
	row := func(at time.Time, model string) *store.AgentUsage {
		k := key{at.Truncate(time.Minute), d.exports.model(sandboxID, model, now)}
		if r, ok := acc[k]; ok {
			return r
		}
		if len(acc) >= maxExportBuckets {
			return &spill
		}
		r := base
		r.Bucket, r.Model = k.bucket, k.model
		acc[k] = &r
		return &r
	}
	for _, rm := range req.ResourceMetrics {
		for _, sm := range rm.ScopeMetrics {
			for _, m := range sm.Metrics {
				if m.Sum == nil || !delta(m.Sum.AggregationTemporality) {
					continue
				}
				for _, p := range m.Sum.DataPoints {
					v := p.value()
					if v <= 0 || v > ceiling(m.Name) {
						continue
					}
					switch m.Name {
					case "claude_code.token.usage":
						r := row(p.at(now), p.model())
						switch p.attr("type") {
						case "input":
							r.InputTokens += int64(v)
						case "output":
							r.OutputTokens += int64(v)
						case "cacheRead":
							r.CacheReadTokens += int64(v)
						case "cacheCreation":
							r.CacheCreationTokens += int64(v)
						}
					case "claude_code.cost.usage":
						row(p.at(now), p.model()).CostUSD += v
					case "claude_code.active_time.total":
						row(p.at(now), "").ActiveSeconds += v
					}
				}
			}
		}
	}
	out := make([]store.AgentUsage, 0, len(acc))
	for _, r := range acc {
		r.InputTokens, r.OutputTokens = min(r.InputTokens, store.UsageRowCap), min(r.OutputTokens, store.UsageRowCap)
		r.CacheReadTokens, r.CacheCreationTokens = min(r.CacheReadTokens, store.UsageRowCap), min(r.CacheCreationTokens, store.UsageRowCap)
		out = append(out, *r)
	}
	return out
}

// ceiling is the largest value one point of a metric may carry.
func ceiling(metric string) float64 {
	switch metric {
	case "claude_code.cost.usage":
		return maxPointCostUSD
	case "claude_code.active_time.total":
		return maxPointSeconds
	}
	return maxPointTokens
}
