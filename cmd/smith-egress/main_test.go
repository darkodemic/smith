package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestVersionFlag(t *testing.T) {
	var out bytes.Buffer
	if code := run([]string{"-version"}, &out); code != 0 {
		t.Fatalf("exit %d", code)
	}
	if !strings.HasPrefix(out.String(), "smith-egress ") {
		t.Fatalf("output = %q", out.String())
	}
}

func TestRejectsNonLoopbackListen(t *testing.T) {
	var out bytes.Buffer
	code := run([]string{"-listen", "0.0.0.0:3128", "-allowlist", "/nonexistent", "-tokens-dir", t.TempDir()}, &out)
	if code != 2 {
		t.Fatalf("exit %d, want 2 (invalid_input); stderr %q", code, out.String())
	}
}

func TestRejectsBadDenyCIDR(t *testing.T) {
	var out bytes.Buffer
	if code := run([]string{"-deny", "not-a-cidr"}, &out); code != 2 {
		t.Fatalf("exit %d, want 2", code)
	}
}

func TestMissingAllowlistIsNotFound(t *testing.T) {
	var out bytes.Buffer
	code := run([]string{"-listen", "127.0.0.1:0", "-allowlist", "/nonexistent/allowlist.yaml", "-tokens-dir", t.TempDir()}, &out)
	if code != 3 {
		t.Fatalf("exit %d, want 3 (not_found); stderr %q", code, out.String())
	}
}
