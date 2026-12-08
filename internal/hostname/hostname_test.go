package hostname

import (
	"strings"
	"testing"
)

func TestNormalize(t *testing.T) {
	for in, want := range map[string]string{" GitHub.com. ": "github.com", "git.example.com": "git.example.com", "": ""} {
		if got := Normalize(in); got != want {
			t.Errorf("Normalize(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestValidate(t *testing.T) {
	for _, ok := range []string{"github.com", "a.b-c.example", "xn--bcher-kva.example", "localhost"} {
		if err := Validate(ok); err != nil {
			t.Errorf("Validate(%q) = %v", ok, err)
		}
	}
	for _, bad := range []string{"", "GitHub.com", "a..b", "-a.example", "a-.example", "a_b.example", "10.0.0.1", "host:443", "host/path", "a b.example",
		strings.Repeat("a", 64) + ".example", strings.Repeat("a.", 127) + "aa"} {
		if err := Validate(bad); err == nil {
			t.Errorf("Validate(%q) was accepted", bad)
		}
	}
}
