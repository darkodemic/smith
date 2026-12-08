package sandbox

import "testing"

func TestTelemetryEnvPointsAtTheReceiverAndStepsAsideForTheOperatorsOwn(t *testing.T) {
	env := telemetryEnv("11111111-1111-4111-8111-111111111111")
	if env["OTEL_EXPORTER_OTLP_ENDPOINT"] != "http://otel.smith.internal:4318" || env["OTEL_EXPORTER_OTLP_PROTOCOL"] != "http/json" ||
		env["CLAUDE_CODE_ENABLE_TELEMETRY"] != "1" || env["OTEL_RESOURCE_ATTRIBUTES"] != "smith.sandbox=11111111-1111-4111-8111-111111111111" {
		t.Fatalf("telemetry env = %v", env)
	}
	if _, ok := env["OTEL_LOGS_EXPORTER"]; ok {
		t.Fatalf("only metrics are exported: %v", env)
	}
	if ownTelemetry(map[string]string{"EDITOR": "vim"}) || ownTelemetry[any](nil) ||
		ownTelemetry(map[string]string{"OTEL_METRIC_EXPORT_INTERVAL": "5000", "OTEL_RESOURCE_ATTRIBUTES": "team=a", "OTEL_LOG_USER_PROMPTS": "1"}) {
		t.Fatal("an environment that redirects no export counted as the operator's own")
	}
	if !ownTelemetry(map[string]string{"OTEL_EXPORTER_OTLP_ENDPOINT": "https://collector.example"}) ||
		!ownTelemetry(map[string]any{"CLAUDE_CODE_ENABLE_TELEMETRY": "0"}) || !ownTelemetry(map[string]string{"OTEL_METRICS_EXPORTER": "console"}) ||
		!ownTelemetry(map[string]string{"OTEL_EXPORTER_OTLP_HEADERS": "authorization=x"}) {
		t.Fatal("the operator's own export was missed")
	}
}
