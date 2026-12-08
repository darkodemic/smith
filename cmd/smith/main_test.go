package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeTemp(t *testing.T, name, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestVersionCommand(t *testing.T) {
	var out, errOut bytes.Buffer
	if code := run([]string{"version"}, &out, &errOut); code != 0 {
		t.Fatalf("exit %d, stderr %q", code, errOut.String())
	}
	if !strings.HasPrefix(out.String(), "smith dev") {
		t.Fatalf("stdout = %q", out.String())
	}
	out.Reset()
	if code := run([]string{"--json", "version"}, &out, &errOut); code != 0 {
		t.Fatalf("exit %d", code)
	}
	var env struct {
		Schema string            `json:"schema"`
		Kind   string            `json:"kind"`
		Data   map[string]string `json:"data"`
	}
	if err := json.Unmarshal(out.Bytes(), &env); err != nil || env.Kind != "version" || env.Data["version"] != "dev" {
		t.Fatalf("json = %q err=%v", out.String(), err)
	}
}

func TestConfigValidateRejectsPrivileged(t *testing.T) {
	path := writeTemp(t, "config.yaml", "schema_version: 1\nsecurity:\n  privileged: true\n")
	var out, errOut bytes.Buffer
	code := run([]string{"config", "validate", path}, &out, &errOut)
	if code != 2 {
		t.Fatalf("exit %d, want 2 (invalid_input); stderr %q", code, errOut.String())
	}
	if !strings.Contains(errOut.String(), "privileged") {
		t.Fatalf("stderr = %q", errOut.String())
	}
}

func TestConfigValidateJSONErrorGoesToStdout(t *testing.T) {
	// An unsupported schema version is a validation error whatever the
	// current version is.
	path := writeTemp(t, "config.yaml", "schema_version: 99\n")
	var out, errOut bytes.Buffer
	code := run([]string{"--json", "config", "validate", path}, &out, &errOut)
	if code != 2 {
		t.Fatalf("exit %d", code)
	}
	var env struct {
		Kind  string `json:"kind"`
		Error struct {
			Category string `json:"category"`
		} `json:"error"`
	}
	if err := json.Unmarshal(out.Bytes(), &env); err != nil || env.Kind != "error" || env.Error.Category != "invalid_input" {
		t.Fatalf("json = %q err=%v", out.String(), err)
	}
}

func TestConfigValidateAcceptsMinimalFile(t *testing.T) {
	path := writeTemp(t, "config.yaml", "schema_version: 1\n")
	var out, errOut bytes.Buffer
	if code := run([]string{"config", "validate", path}, &out, &errOut); code != 0 {
		t.Fatalf("exit %d, stderr %q", code, errOut.String())
	}
	if !strings.Contains(out.String(), "status:") || !strings.Contains(out.String(), "valid") {
		t.Fatalf("stdout = %q", out.String())
	}
}

func TestLockVerifyReportsPendingPins(t *testing.T) {
	path := writeTemp(t, "lock.yaml", "schema_version: 1\nimage:\n  base:\n    digest: PIN_REQUIRED\n")
	var out, errOut bytes.Buffer
	code := run([]string{"lock", "verify", path}, &out, &errOut)
	if code != 8 {
		t.Fatalf("exit %d, want 8 (precondition_failed); out %q err %q", code, out.String(), errOut.String())
	}
	if !strings.Contains(out.String(), "image.base.digest") {
		t.Fatalf("stdout = %q", out.String())
	}
}

func TestUnknownCommandFails(t *testing.T) {
	var out, errOut bytes.Buffer
	if code := run([]string{"frobnicate"}, &out, &errOut); code == 0 {
		t.Fatal("unknown command must fail")
	}
}

// TestUsageMistakesAreInvalidInputNotInternal pins how a mistyped command
// reads and what it exits with. Cobra returns plain errors for a missing
// argument, an unknown flag and a missing required flag, and ops.Coerce
// turns those into "internal" with exit code 1: it reads like a defect in
// smith, and a script cannot tell it apart from a real internal failure.
func TestUsageMistakesAreInvalidInputNotInternal(t *testing.T) {
	// Exit code 2 is the invalid-input code; 1 is internal.
	const invalidInput = 2
	cases := []struct {
		name string
		args []string
		want []string
	}{
		{"missing argument", []string{"upgrade"}, []string{"accepts 1 arg", "smith upgrade --help"}},
		{"missing argument that a terminal would ask for", []string{"destroy"}, []string{"the sandbox is required and there is no terminal to ask on", "smith destroy NAME|N"}},
		{"missing name outside a project", []string{"start"}, []string{"no sandbox named and no project context", "smith project use NAME"}},
		{"unknown flag", []string{"create", "x", "--nope"}, []string{"unknown flag: --nope", "smith create --help"}},
		{"missing agent", []string{"create", "x"}, []string{"--agent is required", "--agent fake"}},
		{"missing gateway", []string{"remote", "add", "devbox"}, []string{"--gateway is required"}},
		{"unknown command", []string{"nosuchthing"}, []string{"unknown command"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var out, errOut bytes.Buffer
			code := run(tc.args, &out, &errOut)
			if code != invalidInput {
				t.Fatalf("exit %d, want %d; stderr %q", code, invalidInput, errOut.String())
			}
			if strings.Contains(errOut.String(), "internal") {
				t.Fatalf("a usage mistake reads like a defect: %q", errOut.String())
			}
			for _, want := range tc.want {
				if !strings.Contains(errOut.String(), want) {
					t.Fatalf("stderr %q is missing %q", errOut.String(), want)
				}
			}
			if tc.name == "unknown command" {
				return
			}
			out.Reset()
			errOut.Reset()
			run(append([]string{"-v"}, tc.args...), &out, &errOut)
			if !strings.Contains(errOut.String(), "kind   invalid_input") {
				t.Fatalf("-v does not name the category: %q", errOut.String())
			}
		})
	}
}

// TestUsageMistakesInJSONCarryTheCategory keeps the machine-readable form in
// step: a wrapper script must be able to distinguish a typo from a fault.
func TestUsageMistakesInJSONCarryTheCategory(t *testing.T) {
	var out, errOut bytes.Buffer
	if code := run([]string{"--json", "create", "x"}, &out, &errOut); code != 2 {
		t.Fatalf("exit %d, stderr %q", code, errOut.String())
	}
	var env struct {
		Error struct {
			Category    string `json:"category"`
			Message     string `json:"message"`
			Remediation string `json:"remediation"`
		} `json:"error"`
	}
	if err := json.Unmarshal(out.Bytes(), &env); err != nil {
		t.Fatalf("json = %q err=%v", out.String(), err)
	}
	if env.Error.Category != "invalid_input" || !strings.Contains(env.Error.Message, "--agent is required") {
		t.Fatalf("error = %+v", env.Error)
	}
	if !strings.Contains(env.Error.Remediation, "--agent claude") {
		t.Fatalf("remediation = %q", env.Error.Remediation)
	}
}

// TestCompletionCommandAndRequests pins the shell completion surface the
// smith package ships (ADR-0017 D9): `smith completion <shell>` prints a
// script for each shell, and the hidden `__complete` request those scripts
// issue resolves instead of tripping the unknown-command check.
func TestCompletionCommandAndRequests(t *testing.T) {
	for _, shell := range []string{"bash", "zsh", "fish", "powershell"} {
		var out, errOut bytes.Buffer
		if code := run([]string{"completion", shell}, &out, &errOut); code != 0 {
			t.Fatalf("completion %s: exit %d, stderr %q", shell, code, errOut.String())
		}
		if !strings.Contains(out.String(), "smith") || !strings.Contains(out.String(), "__complete") {
			t.Fatalf("completion %s: script does not call back into smith __complete:\n%.200s", shell, out.String())
		}
	}
	var out, errOut bytes.Buffer
	if code := run([]string{"__complete", "comp"}, &out, &errOut); code != 0 {
		t.Fatalf("__complete: exit %d, stderr %q", code, errOut.String())
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) < 2 || !strings.HasPrefix(lines[0], "completion") || !strings.HasPrefix(lines[len(lines)-1], ":") {
		t.Fatalf("__complete comp = %q, want the completion candidate and a directive line", out.String())
	}
	out.Reset()
	if code := run([]string{"__completeNoDesc", "vers"}, &out, &errOut); code != 0 || !strings.HasPrefix(out.String(), "version\n") {
		t.Fatalf("__completeNoDesc vers: exit %d, out %q", code, out.String())
	}
	// `smith completion` is a group without its own action: like every other
	// group it prints its help and lists the four shells.
	out.Reset()
	errOut.Reset()
	if code := run([]string{"completion"}, &out, &errOut); code != 0 {
		t.Fatalf("completion: exit %d, stderr %q", code, errOut.String())
	}
	for _, shell := range []string{"bash", "zsh", "fish", "powershell"} {
		if !strings.Contains(out.String(), "\n  "+shell) {
			t.Errorf("completion help does not list %s:\n%s", shell, out.String())
		}
	}
}
