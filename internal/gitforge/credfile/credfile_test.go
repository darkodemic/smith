package credfile

import (
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestFormatAndParseRoundTrip(t *testing.T) {
	exp := time.Date(2027, 9, 9, 12, 0, 0, 0, time.UTC)
	in := []Record{
		{Host: "github.com", Username: "x-access-token", Password: "github_pat_FAKE", ExpiresAt: exp},
		{Host: "gitlab.example.com", Username: "oauth2", Password: "glpat-FAKE"},
	}
	doc := Format(in)
	want := "host=github.com\nusername=x-access-token\npassword=github_pat_FAKE\npassword_expiry_utc=" + strconv.FormatInt(exp.Unix(), 10) + "\n\nhost=gitlab.example.com\nusername=oauth2\npassword=glpat-FAKE\n"
	if string(doc) != want {
		t.Fatalf("Format =\n%s\nwant\n%s", doc, want)
	}
	out, err := Parse(doc)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if len(out) != 2 || out[0] != in[0] || out[1] != in[1] {
		t.Fatalf("round trip = %+v", out)
	}
	// A trailing blank line and CRLF endings are tolerated; the canonical
	// form is what the daemon writes.
	if out2, err := Parse([]byte(strings.ReplaceAll(string(doc), "\n", "\r\n") + "\r\n")); err != nil || len(out2) != 2 {
		t.Fatalf("CRLF parse = %+v %v", out2, err)
	}
}

func TestParseRejectsMalformedDocuments(t *testing.T) {
	cases := map[string]string{
		"empty":            "",
		"only blank":       "\n\n",
		"missing password": "host=github.com\nusername=x\n",
		"missing host":     "username=x\npassword=y\n",
		"unknown key":      "host=github.com\nusername=x\npassword=y\nurl=https://x\n",
		"no equals":        "host=github.com\nusername\npassword=y\n",
		"duplicate key":    "host=github.com\nhost=github.com\nusername=x\npassword=y\n",
		"duplicate host":   "host=github.com\nusername=x\npassword=y\n\nhost=GITHUB.com\nusername=x\npassword=z\n",
		"bad expiry":       "host=github.com\nusername=x\npassword=y\npassword_expiry_utc=soon\n",
		"host with path":   "host=github.com/org\nusername=x\npassword=y\n",
		"nul byte":         "host=github.com\nusername=x\npassword=y\x00\n",
		"too large":        "host=github.com\nusername=x\npassword=" + strings.Repeat("a", MaxBytes) + "\n",
	}
	for name, doc := range cases {
		if _, err := Parse([]byte(doc)); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
}

func TestParseTreatsHostsCaseInsensitivelyForDuplicates(t *testing.T) {
	doc := "host=github.com\nusername=x\npassword=y\n\nhost=GitHub.com\nusername=x\npassword=z\n"
	if _, err := Parse([]byte(doc)); err == nil {
		t.Fatal("the same host in different case must be a duplicate")
	}
}

func TestLookupMatchesHostOnly(t *testing.T) {
	records := []Record{{Host: "github.com", Username: "x-access-token", Password: "p"}}
	if r, ok := Lookup(records, "GitHub.com."); !ok || r.Password != "p" {
		t.Fatalf("lookup = %+v %v", r, ok)
	}
	for _, other := range []string{"gitlab.com", "api.github.com", "github.com:8443", "", "github.com.evil.example"} {
		if _, ok := Lookup(records, other); ok {
			t.Fatalf("%q must not match", other)
		}
	}
}
