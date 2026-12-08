package daemon

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/darkodemic/smith/internal/network/egress"
	"github.com/darkodemic/smith/internal/store"
)

// An export in the shape spike S6 recorded from Claude Code 2.1.296: delta
// sums with the model and token type as attributes, the person's email
// among them, and a resource attribute the sandbox could set to anything.
const otlpExport = `{"resourceMetrics":[{"resource":{"attributes":[{"key":"service.name","value":{"stringValue":"claude-code"}},{"key":"smith.sandbox","value":{"stringValue":"forged"}}]},
"scopeMetrics":[{"scope":{"name":"com.anthropic.claude_code"},"metrics":[
{"name":"claude_code.token.usage","unit":"tokens","sum":{"aggregationTemporality":1,"isMonotonic":true,"dataPoints":[
 {"attributes":[{"key":"user.email","value":{"stringValue":"a@example.com"}},{"key":"type","value":{"stringValue":"input"}},{"key":"model","value":{"stringValue":"claude-sonnet-5-5"}}],"startTimeUnixNano":"1761120000000000000","timeUnixNano":"1761120060000000000","asDouble":120},
 {"attributes":[{"key":"type","value":{"stringValue":"output"}},{"key":"model","value":{"stringValue":"claude-sonnet-5-5"}}],"timeUnixNano":"1761120060000000000","asDouble":40},
 {"attributes":[{"key":"type","value":{"stringValue":"cacheRead"}},{"key":"model","value":{"stringValue":"claude-sonnet-5-5"}}],"timeUnixNano":"1761120060000000000","asInt":"1000"},
 {"attributes":[{"key":"type","value":{"stringValue":"input"}},{"key":"model","value":{"stringValue":"claude-haiku-5-5"}}],"timeUnixNano":"1761120120000000000","asDouble":5}]}},
{"name":"claude_code.cost.usage","unit":"USD","sum":{"aggregationTemporality":1,"dataPoints":[{"attributes":[{"key":"model","value":{"stringValue":"claude-sonnet-5-5"}}],"timeUnixNano":"1761120060000000000","asDouble":0.0125}]}},
{"name":"claude_code.active_time.total","unit":"s","sum":{"aggregationTemporality":1,"dataPoints":[{"timeUnixNano":"1761120060000000000","asDouble":7.5}]}},
{"name":"claude_code.session.count","sum":{"aggregationTemporality":1,"dataPoints":[{"asDouble":1}]}},
{"name":"claude_code.token.usage","sum":{"aggregationTemporality":2,"dataPoints":[{"attributes":[{"key":"type","value":{"stringValue":"input"}}],"asDouble":999999}]}}
]}]}]}`

func TestMetricsAddUpPerModelUnderTheProxysSandbox(t *testing.T) {
	ctx := context.Background()
	d, st, profileID := eventDaemon(t, 6*time.Hour)
	post := func(sandbox, ct, body string) int {
		r := httptest.NewRequest(http.MethodPost, "http://otel.smith.internal:4318/v1/metrics", bytes.NewBufferString(body))
		r.Header.Set("Content-Type", ct)
		if sandbox != "" {
			r = r.WithContext(context.WithValue(r.Context(), preambleKey{}, &preambleConn{sandbox: sandbox}))
		}
		w := httptest.NewRecorder()
		d.handleMetrics(w, r)
		return w.Code
	}
	if code := post("", "application/json", otlpExport); code != http.StatusBadRequest {
		t.Fatalf("without the proxy's sandbox: %d", code)
	}
	if code := post(eventSandboxID, "application/x-protobuf", "x"); code != http.StatusUnsupportedMediaType {
		t.Fatalf("protobuf: %d", code)
	}
	if code := post(eventSandboxID, "application/json", otlpExport); code != http.StatusOK {
		t.Fatalf("export: %d", code)
	}
	since := time.Unix(1761120000, 0)
	byModel, err := st.AgentUsageHistory(ctx, since, "model")
	if err != nil {
		t.Fatal(err)
	}
	got := map[string][3]float64{}
	for _, r := range byModel {
		got[r.Key] = [3]float64{float64(r.InputTokens), float64(r.OutputTokens), float64(r.CacheReadTokens)}
	}
	if got["claude-sonnet-5-5"] != [3]float64{120, 40, 1000} || got["claude-haiku-5-5"] != [3]float64{5, 0, 0} {
		t.Fatalf("by model = %+v", byModel)
	}
	// The cumulative sum is not counted; the profile is smithd's own record
	// of the sandbox's execution, not the exporter's attribute.
	byProfile, _ := st.AgentUsageHistory(ctx, since, "profile")
	if len(byProfile) != 1 || byProfile[0].Key != profileID || byProfile[0].InputTokens != 125 || byProfile[0].CostUSD != 0.0125 || byProfile[0].ActiveSeconds != 7.5 {
		t.Fatalf("by profile = %+v", byProfile)
	}
	bySandbox, _ := st.AgentUsageHistory(ctx, since, "sandbox")
	if len(bySandbox) != 1 || bySandbox[0].Key != eventSandboxID || bySandbox[0].Name != "demo" {
		t.Fatalf("by sandbox = %+v", bySandbox)
	}
}

func TestPreambleConnReadsTheSandboxFirst(t *testing.T) {
	a, b := net.Pipe()
	defer func() { _ = a.Close() }()
	pc := &preambleConn{Conn: b, r: bufio.NewReader(b)}
	go func() {
		_, _ = a.Write(append(egress.TelemetryPreamble(eventSandboxID), []byte("POST /v1/metrics HTTP/1.1\r\n")...))
	}()
	buf := make([]byte, 64)
	n, err := pc.Read(buf)
	if err != nil || pc.sandbox != eventSandboxID || string(buf[:n]) != "POST /v1/metrics HTTP/1.1\r\n" {
		t.Fatalf("read %q %v, sandbox %q", buf[:n], err, pc.sandbox)
	}
	c, d := net.Pipe()
	defer func() { _ = c.Close() }()
	bad := &preambleConn{Conn: d, r: bufio.NewReader(d)}
	go func() { _, _ = c.Write([]byte("POST /v1/metrics HTTP/1.1\r\n")) }()
	if _, err := bad.Read(buf); err == nil {
		t.Fatal("a connection without the proxy's line was read")
	}
}

// A sandbox cannot spread its numbers over time or names to grow the
// registry: a point counts at its own minute only within the last hour, a
// long model name is cut, and past the models of a day the rest count as
// "other".
func TestAnExportIsBoundedInTimeAndNames(t *testing.T) {
	ctx := context.Background()
	d, st, _ := eventDaemon(t, 6*time.Hour)
	now := time.Now().UTC()
	point := func(model string, at time.Time) string {
		return fmt.Sprintf(`{"attributes":[{"key":"type","value":{"stringValue":"input"}},{"key":"model","value":{"stringValue":%q}}],"timeUnixNano":"%d","asDouble":1}`, model, at.UnixNano())
	}
	points := []string{point("old", now.Add(-48*time.Hour)), point("recent", now.Add(-10*time.Minute)), point(strings.Repeat("m", 300), now)}
	for i := range 2 * maxModelsPerDay {
		points = append(points, point(fmt.Sprintf("model-%d", i), now))
	}
	rows := d.usageRows(ctx, eventSandboxID, mustOTLP(t, tokenExport(points...)), now)
	models := map[string]store.AgentUsage{}
	for _, r := range rows {
		models[r.Model] = r
		if len(r.Model) > maxModelName {
			t.Fatalf("model name of %d bytes", len(r.Model))
		}
	}
	if !models["old"].Bucket.Equal(now.Truncate(time.Minute)) || !models["recent"].Bucket.Equal(now.Add(-10*time.Minute).Truncate(time.Minute)) {
		t.Fatalf("buckets: old %v, recent %v", models["old"].Bucket, models["recent"].Bucket)
	}
	if len(models) != maxModelsPerDay+1 || models[otherModel].InputTokens != int64(len(points)-maxModelsPerDay) {
		t.Fatalf("%d models: %+v", len(models), models)
	}
	if err := st.AddAgentUsage(ctx, rows); err != nil {
		t.Fatal(err)
	}
}

// Values no exporter sends, NaN, infinities and numbers past an int64, are
// dropped, so the sums of every sandbox keep working.
func TestValuesNoExporterSendsAreDropped(t *testing.T) {
	ctx := context.Background()
	d, st, _ := eventDaemon(t, 6*time.Hour)
	now := time.Now().UTC()
	bad := []string{`"asInt":"NaN"`, `"asInt":"Inf"`, `"asInt":"-Inf"`, `"asInt":"1e400"`, `"asInt":"1e19"`, `"asInt":"9223372036854775807"`, `"asDouble":1e300`, `"asDouble":-5`}
	var points []string
	for i, v := range bad {
		points = append(points, fmt.Sprintf(`{"attributes":[{"key":"type","value":{"stringValue":"input"}},{"key":"model","value":{"stringValue":"m%d"}}],"timeUnixNano":"%d",%s}`, i%2, now.UnixNano(), v))
	}
	points = append(points, fmt.Sprintf(`{"attributes":[{"key":"type","value":{"stringValue":"input"}},{"key":"model","value":{"stringValue":"m0"}}],"timeUnixNano":"%d","asInt":"42"}`, now.UnixNano()))
	rows := d.usageRows(ctx, eventSandboxID, mustOTLP(t, tokenExport(points...)), now)
	if len(rows) != 1 || rows[0].InputTokens != 42 {
		t.Fatalf("rows = %+v", rows)
	}
	cost := `{"resourceMetrics":[{"scopeMetrics":[{"metrics":[{"name":"claude_code.cost.usage","sum":{"aggregationTemporality":1,"dataPoints":[{"asInt":"NaN"},{"asInt":"Inf"},{"asDouble":0.5}]}}]}]}]}`
	if rows = d.usageRows(ctx, eventSandboxID, mustOTLP(t, cost), now); len(rows) != 1 || rows[0].CostUSD != 0.5 {
		t.Fatalf("cost rows = %+v", rows)
	}
	// Buckets at the cap still sum.
	huge := []store.AgentUsage{
		{Bucket: now, Span: store.UsageMinute, SandboxID: eventSandboxID, Model: "a", InputTokens: math.MaxInt64},
		{Bucket: now, Span: store.UsageMinute, SandboxID: eventSandboxID, Model: "b", InputTokens: math.MaxInt64},
	}
	for range 3 {
		if err := st.AddAgentUsage(ctx, huge); err != nil {
			t.Fatal(err)
		}
	}
	got, err := st.AgentUsageHistory(ctx, now.Add(-time.Hour), "sandbox")
	if err != nil || len(got) != 1 || got[0].InputTokens != 2*store.UsageRowCap {
		t.Fatalf("history = %+v %v", got, err)
	}
	if _, err := st.RollupAgentUsage(ctx, now.Add(time.Hour)); err != nil {
		t.Fatalf("rollup: %v", err)
	}
}

func TestASandboxExportsAtMostSoOften(t *testing.T) {
	d, _, _ := eventDaemon(t, 6*time.Hour)
	now := time.Now()
	for i := range exportBurst {
		if !d.exports.allow(eventSandboxID, now) {
			t.Fatalf("export %d of the burst refused", i+1)
		}
	}
	if d.exports.allow(eventSandboxID, now) {
		t.Fatal("an export past the burst went through")
	}
	if !d.exports.allow("22222222-2222-4222-8222-222222222222", now) {
		t.Fatal("another sandbox's budget was used up")
	}
	if !d.exports.allow(eventSandboxID, now.Add(exportRefill)) {
		t.Fatal("the budget did not refill")
	}
}

func tokenExport(points ...string) string {
	return `{"resourceMetrics":[{"scopeMetrics":[{"metrics":[{"name":"claude_code.token.usage","sum":{"aggregationTemporality":1,"dataPoints":[` +
		strings.Join(points, ",") + `]}}]}]}]}`
}

func mustOTLP(t *testing.T, body string) *otlpMetrics {
	t.Helper()
	var m otlpMetrics
	if err := json.Unmarshal([]byte(body), &m); err != nil {
		t.Fatal(err)
	}
	return &m
}
