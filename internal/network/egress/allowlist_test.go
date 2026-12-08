package egress

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/darkodemic/smith/internal/ops"
)

const sampleAllowlist = `schema_version: 1
entries:
  - host: api.anthropic.com
    ports: [443]
    description: Claude API
  - host: "*.githubusercontent.com"
    ports: [443]
  - host: registry.npmjs.org
    ports: [443, 80]
`

func TestParseAllowlistAndMatch(t *testing.T) {
	al, err := ParseAllowlist([]byte(sampleAllowlist))
	if err != nil {
		t.Fatalf("ParseAllowlist: %v", err)
	}
	if al.Len() != 3 {
		t.Fatalf("Len() = %d", al.Len())
	}
	cases := []struct {
		host string
		port int
		want bool
	}{
		{"api.anthropic.com", 443, true},
		{"API.Anthropic.COM.", 443, true},
		{"api.anthropic.com", 80, false},
		{"evil-api.anthropic.com", 443, false},
		{"raw.githubusercontent.com", 443, true},
		{"a.b.githubusercontent.com", 443, true},
		{"githubusercontent.com", 443, false},
		{"raw.githubusercontent.com", 22, false},
		{"registry.npmjs.org", 80, true},
		{"1.2.3.4", 443, false},
		{"", 443, false},
		{"api.anthropic.com\x00", 443, false},
	}
	for _, c := range cases {
		if _, got := al.Allows(c.host, c.port); got != c.want {
			t.Errorf("Allows(%q, %d) = %v, want %v", c.host, c.port, got, c.want)
		}
	}
}

func TestParseAllowlistRejectsBadEntries(t *testing.T) {
	cases := map[string]string{
		"schema":         "schema_version: 2\nentries: []\n",
		"unknown field":  "schema_version: 1\nentries:\n  - host: a.example.com\n    ports: [443]\n    allow_http: true\n",
		"uppercase":      "schema_version: 1\nentries:\n  - host: API.example.com\n    ports: [443]\n",
		"unicode":        "schema_version: 1\nentries:\n  - host: bücher.example\n    ports: [443]\n",
		"tld wildcard":   "schema_version: 1\nentries:\n  - host: \"*.com\"\n    ports: [443]\n",
		"empty ports":    "schema_version: 1\nentries:\n  - host: a.example.com\n    ports: []\n",
		"bad port":       "schema_version: 1\nentries:\n  - host: a.example.com\n    ports: [70000]\n",
		"duplicate host": "schema_version: 1\nentries:\n  - host: a.example.com\n    ports: [443]\n  - host: a.example.com\n    ports: [80]\n",
		"numeric tld":    "schema_version: 1\nentries:\n  - host: 10.0.0.1\n    ports: [443]\n",
		"leading hyphen": "schema_version: 1\nentries:\n  - host: -a.example.com\n    ports: [443]\n",
	}
	for name, yaml := range cases {
		_, err := ParseAllowlist([]byte(yaml))
		if ops.CategoryOf(err) != ops.CategoryInvalidInput {
			t.Errorf("%s: expected invalid_input, got %v", name, err)
		}
	}
}

func TestLoadAllowlist(t *testing.T) {
	path := filepath.Join(t.TempDir(), "allow.yaml")
	if err := os.WriteFile(path, []byte(sampleAllowlist), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadAllowlist(path); err != nil {
		t.Fatalf("LoadAllowlist: %v", err)
	}
	if _, err := LoadAllowlist(filepath.Join(t.TempDir(), "missing.yaml")); ops.CategoryOf(err) != ops.CategoryNotFound {
		t.Fatalf("missing file: %v", err)
	}
}

func TestValidateHostname(t *testing.T) {
	good := []string{"a.example.com", "xn--bcher-kva.example", "a-b.c1.io", "localhost.localdomain"}
	for _, h := range good {
		if err := ValidateHostname(h); err != nil {
			t.Errorf("ValidateHostname(%q) = %v", h, err)
		}
	}
	bad := []string{"", "a..b", "a.example.com.", "-a.b", "a-.b", "a_b.c", "A.b", "1.2.3.4", string(make([]byte, 64)) + ".com"}
	for _, h := range bad {
		if err := ValidateHostname(h); err == nil {
			t.Errorf("ValidateHostname(%q) should fail", h)
		}
	}
}
