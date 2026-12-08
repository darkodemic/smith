package sandbox

import (
	"net"
	"strconv"
	"strings"

	"github.com/darkodemic/smith/internal/network/egress"
)

// telemetryEnv points Claude Code's OpenTelemetry exporter at smithd's
// receiver (ADR-0026 D6): metrics only, OTLP/HTTP with JSON, to
// http://otel.smith.internal:4318, which the exporter reaches through the
// sandbox's egress proxy (spike S6). The resource attribute only labels the
// export; smithd takes the sandbox from the proxy token.
func telemetryEnv(sandboxID string) map[string]string {
	return map[string]string{
		"CLAUDE_CODE_ENABLE_TELEMETRY":        "1",
		"OTEL_METRICS_EXPORTER":               "otlp",
		"OTEL_EXPORTER_OTLP_PROTOCOL":         "http/json",
		"OTEL_EXPORTER_OTLP_METRICS_PROTOCOL": "http/json",
		"OTEL_EXPORTER_OTLP_ENDPOINT":         "http://" + net.JoinHostPort(egress.TelemetryHost, strconv.Itoa(egress.TelemetryPort)),
		"OTEL_RESOURCE_ATTRIBUTES":            "smith.sandbox=" + sandboxID,
	}
}

// ownTelemetry reports whether an environment already sets up a metrics
// export of the operator's: it turns telemetry on or off, picks the metrics
// exporter or configures where and how the OTLP exporter sends. The first
// version then leaves the export alone instead of forwarding it (ADR-0026
// D6). Variables that redirect nothing, such as the export interval or
// resource attributes, do not count.
func ownTelemetry[V any](env map[string]V) bool {
	for k := range env {
		if k == "CLAUDE_CODE_ENABLE_TELEMETRY" || k == "OTEL_METRICS_EXPORTER" || strings.HasPrefix(k, "OTEL_EXPORTER_OTLP_") {
			return true
		}
	}
	return false
}
