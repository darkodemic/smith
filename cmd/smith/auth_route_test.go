package main

import (
	"encoding/json"
	"strings"
	"testing"
)

// TestAuthRouteCommandsGiveOneKeyToBothAgents drives ADR-0032 D1 through the
// CLI: a gateway profile gets a second route for Codex, the views tell the
// routes apart, a changed route asks for re-approval, and the last route
// cannot be removed.
func TestAuthRouteCommandsGiveOneKeyToBothAgents(t *testing.T) {
	h := newCLIHarness(t)
	old := stdinIsTerminal
	stdinIsTerminal = func() bool { return false }
	t.Cleanup(func() { stdinIsTerminal = old })
	h.mustRunStdin("FAKE-VIRTUAL-KEY\n", "auth", "add", "litellm", "--type", "anthropic-gateway", "--base-url", "https://llm.company.example",
		"--model", "primary=company-sonnet", "--model", "opus=company-opus", "--model", "sonnet=company-sonnet", "--model", "haiku=company-haiku", "--secret-stdin")
	if _, errOut, code := h.run("auth", "route", "add", "litellm", "openai-responses", "--base-url", "https://llm.company.example/v1"); code == 0 || !strings.Contains(errOut, "--model") {
		t.Fatalf("route add without models: %d %s", code, errOut)
	}
	if _, errOut, code := h.run("auth", "route", "add", "litellm", "smtp", "--base-url", "https://llm.company.example/v1", "--model", "primary=x"); code == 0 || !strings.Contains(errOut, "unknown route protocol") {
		t.Fatalf("unknown protocol: %d %s", code, errOut)
	}
	// Notes are steps on the UI stream, so both streams are read.
	if out, errOut, code := h.run("auth", "route", "add", "litellm", "openai-responses", "--base-url", "https://llm.company.example/v1", "--model", "primary=company-sonnet"); code != 0 || !strings.Contains(out+errOut, "made the global default for codex") {
		t.Fatalf("route add = %d %s %s", code, out, errOut)
	}
	if out := h.mustRun("auth", "list"); !strings.Contains(out, "https://llm.company.example, https://llm.company.example/v1") {
		t.Fatalf("list = %s", out)
	}
	if out := h.mustRun("auth", "inspect", "litellm"); !strings.Contains(out, "openai-responses gateway") || !strings.Contains(out, "serves codex") || !strings.Contains(out, "anthropic-messages models") {
		t.Fatalf("inspect = %s", out)
	}
	if out := h.mustRun("auth", "check", "litellm"); !strings.Contains(out, "route (openai-responses)") || !strings.Contains(out, "route (anthropic-messages)") {
		t.Fatalf("check = %s", out)
	}
	if out, errOut, code := h.run("auth", "route", "set", "litellm", "openai-responses", "--model", "primary=company-opus"); code != 0 || !strings.Contains(out+errOut, "approve revision 2") {
		t.Fatalf("route set = %d %s %s", code, out, errOut)
	}
	if _, errOut, code := h.run("auth", "route", "set", "litellm", "openai-responses"); code == 0 || !strings.Contains(errOut, "nothing to change") {
		t.Fatalf("route set without flags: %d %s", code, errOut)
	}
	if _, errOut, code := h.run("auth", "route", "add", "litellm", "openai-responses", "--base-url", "https://llm.company.example/v1", "--model", "primary=m"); code == 0 || !strings.Contains(errOut, "already has") {
		t.Fatalf("duplicate route: %d %s", code, errOut)
	}
	h.mustRun("auth", "route", "remove", "litellm", "openai-responses")
	if _, errOut, code := h.run("auth", "route", "remove", "litellm", "anthropic-messages"); code == 0 || !strings.Contains(errOut, "only route") {
		t.Fatalf("last route: %d %s", code, errOut)
	}
	// An OpenAI key is a gateway with the official base URL; the typed kind
	// implies the protocol, --type gateway needs --protocol.
	if _, errOut, code := h.runStdin("sk-FAKE\n", "auth", "add", "oa", "--type", "gateway", "--base-url", "https://llm.company.example/v1", "--model", "primary=gpt-5", "--secret-stdin"); code == 0 || !strings.Contains(errOut, "--protocol") {
		t.Fatalf("gateway without protocol: %d %s", code, errOut)
	}
	if _, errOut, code := h.runStdin("sk-FAKE\n", "auth", "add", "oa", "--type", "openai-gateway", "--base-url", "https://llm.company.example/v1", "--secret-stdin"); code == 0 || !strings.Contains(errOut, "primary") {
		t.Fatalf("openai gateway without a model: %d %s", code, errOut)
	}
	h.mustRunStdin("sk-FAKE\n", "auth", "add", "oa", "--type", "openai-gateway", "--base-url", "https://llm.company.example/v1", "--model", "primary=gpt-5", "--secret-stdin")
	var env struct {
		Data struct {
			Kind   string   `json:"kind"`
			Agents []string `json:"agents"`
		} `json:"data"`
	}
	if out := h.mustRun("--json", "auth", "inspect", "oa"); json.Unmarshal([]byte(out), &env) != nil || env.Data.Kind != "openai-gateway" || strings.Join(env.Data.Agents, ",") != "codex" {
		t.Fatalf("inspect json = %s", out)
	}
}
