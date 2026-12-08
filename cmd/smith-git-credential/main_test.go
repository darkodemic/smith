package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

var fixedNow = func() time.Time { return time.Date(2026, 9, 9, 12, 0, 0, 0, time.UTC) }

func writeCred(t *testing.T, content string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "credential")
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func get(t *testing.T, path, input string) (string, string, int) {
	t.Helper()
	var out, errOut bytes.Buffer
	code := run([]string{"get"}, strings.NewReader(input), &out, &errOut, path, fixedNow)
	return out.String(), errOut.String(), code
}

const staged = "host=github.com\nusername=x-access-token\npassword=github_pat_FAKE\npassword_expiry_utc=1820491200\n\nhost=gitlab.example.com\nusername=oauth2\npassword=glpat-FAKE\n"

func TestGetAnswersOnlyForStagedHTTPSHosts(t *testing.T) {
	path := writeCred(t, staged)
	out, errOut, code := get(t, path, "protocol=https\nhost=github.com\npath=acme/api.git\n\n")
	if code != 0 || errOut != "" || out != "username=x-access-token\npassword=github_pat_FAKE\npassword_expiry_utc=1820491200\n" {
		t.Fatalf("github get = %q %q %d", out, errOut, code)
	}
	// Host match is case-insensitive; a record without expiry prints none.
	out, _, _ = get(t, path, "protocol=https\nhost=GitLab.example.com\n\n")
	if out != "username=oauth2\npassword=glpat-FAKE\n" {
		t.Fatalf("gitlab get = %q", out)
	}
	silent := []string{
		"protocol=https\nhost=api.github.com\n\n",           // other host
		"protocol=https\nhost=github.com:8443\n\n",          // port makes it another host
		"protocol=http\nhost=github.com\n\n",                // never over plain http
		"protocol=ssh\nhost=github.com\n\n",                 // never for ssh
		"host=github.com\n\n",                               // no protocol
		"protocol=https\n\n",                                // no host
		"protocol=https\nhost=github.com\nusername=bob\n\n", // URL names another user
		"protocol=https\nhost=evil.example\npath=github.com\n\n",
	}
	for _, in := range silent {
		if out, errOut, code := get(t, path, in); out != "" || errOut != "" || code != 0 {
			t.Errorf("%q must be silent, got %q %q %d", in, out, errOut, code)
		}
	}
	// A matching explicit username is fine; `url=` is understood too.
	if out, _, _ := get(t, path, "protocol=https\nhost=github.com\nusername=x-access-token\n\n"); !strings.Contains(out, "password=github_pat_FAKE") {
		t.Fatalf("explicit matching username = %q", out)
	}
	if out, _, _ := get(t, path, "url=https://github.com/acme/api.git\n\n"); !strings.Contains(out, "password=github_pat_FAKE") {
		t.Fatalf("url attribute = %q", out)
	}
	if out, _, _ := get(t, path, "url=https://someone@github.com/acme/api.git\n\n"); out != "" {
		t.Fatalf("url with another user = %q", out)
	}
	// Input without a trailing blank line (EOF) is fine.
	if out, _, _ := get(t, path, "protocol=https\nhost=github.com"); !strings.Contains(out, "password=") {
		t.Fatalf("EOF-terminated input = %q", out)
	}
}

func TestEphemeralOnlyWithAuthtypeCapability(t *testing.T) {
	path := writeCred(t, staged)
	out, _, _ := get(t, path, "capability[]=authtype\nprotocol=https\nhost=github.com\n\n")
	want := "capability[]=authtype\nusername=x-access-token\npassword=github_pat_FAKE\npassword_expiry_utc=1820491200\nephemeral=1\n"
	if out != want {
		t.Fatalf("with capability = %q", out)
	}
	out, _, _ = get(t, path, "capability[]=state\nprotocol=https\nhost=github.com\n\n")
	if strings.Contains(out, "ephemeral") || strings.Contains(out, "capability") {
		t.Fatalf("without authtype capability = %q", out)
	}
}

func TestExpiredCredentialIsNotHandedOut(t *testing.T) {
	past := strconv.FormatInt(fixedNow().Add(-time.Hour).Unix(), 10)
	path := writeCred(t, "host=github.com\nusername=x\npassword=old\npassword_expiry_utc="+past+"\n")
	if out, errOut, code := get(t, path, "protocol=https\nhost=github.com\n\n"); out != "" || errOut != "" || code != 0 {
		t.Fatalf("expired = %q %q %d", out, errOut, code)
	}
	future := strconv.FormatInt(fixedNow().Add(time.Hour).Unix(), 10)
	path = writeCred(t, "host=github.com\nusername=x\npassword=new\npassword_expiry_utc="+future+"\n")
	if out, _, _ := get(t, path, "protocol=https\nhost=github.com\n\n"); !strings.Contains(out, "password=new") {
		t.Fatalf("valid = %q", out)
	}
}

func TestMissingOrMalformedFile(t *testing.T) {
	// Missing file: silent, exit 0, so git without a credential just fails
	// its own way instead of blaming the helper.
	if out, errOut, code := get(t, filepath.Join(t.TempDir(), "nope"), "protocol=https\nhost=github.com\n\n"); out != "" || errOut != "" || code != 0 {
		t.Fatalf("missing = %q %q %d", out, errOut, code)
	}
	// Malformed file: nothing on stdout, a diagnostic on stderr, exit 0.
	path := writeCred(t, "host=github.com\npassword=only\n")
	if out, errOut, code := get(t, path, "protocol=https\nhost=github.com\n\n"); out != "" || !strings.Contains(errOut, "smith-git-credential:") || code != 0 {
		t.Fatalf("malformed = %q %q %d", out, errOut, code)
	}
	// A symlink in place of the file is refused.
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(writeCred(t, staged), link); err == nil {
		if out, errOut, _ := get(t, link, "protocol=https\nhost=github.com\n\n"); out != "" || errOut == "" {
			t.Fatalf("symlink = %q %q", out, errOut)
		}
	}
}

func TestStoreEraseAndUnknownActionsAreIgnored(t *testing.T) {
	path := writeCred(t, staged)
	for _, action := range []string{"store", "erase", "capability", "frobnicate"} {
		var out, errOut bytes.Buffer
		code := run([]string{action}, strings.NewReader("protocol=https\nhost=github.com\nusername=x\npassword=leak\n\n"), &out, &errOut, path, fixedNow)
		if code != 0 || out.Len() != 0 || errOut.Len() != 0 {
			t.Errorf("%s = %q %q %d", action, out.String(), errOut.String(), code)
		}
	}
	if got, _ := os.ReadFile(path); string(got) != staged {
		t.Fatal("store must not touch the staged file")
	}
	var out, errOut bytes.Buffer
	if code := run(nil, strings.NewReader(""), &out, &errOut, path, fixedNow); code != 2 {
		t.Fatalf("no action exit %d", code)
	}
}
