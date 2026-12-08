package keydoc

import (
	"encoding/pem"
	"strings"
	"testing"
)

// testKey is a block of the right PEM type around bytes that are no key:
// nothing here parses the key itself.
var testKey = string(pem.EncodeToMemory(&pem.Block{Type: pemType, Bytes: []byte("smith-test-key-not-a-real-one")}))

// testKeyBody is what an error message must never quote.
var testKeyBody = strings.Split(testKey, "\n")[1]

func TestFormatAndParseRoundTrip(t *testing.T) {
	keys := []Key{{Host: "github.com", PrivateKey: testKey}, {Host: "gitlab.acme.example", PrivateKey: testKey}}
	doc, err := Format(keys)
	if err != nil {
		t.Fatal(err)
	}
	got, err := Parse(doc)
	if err != nil || len(got) != 2 || got[0] != keys[0] || got[1] != keys[1] {
		t.Fatalf("round trip = %+v, %v", got, err)
	}
	if empty, err := Format(nil); err != nil || string(empty) != `{"keys":[]}` {
		t.Fatalf("empty document = %s, %v", empty, err)
	}
	if got, err := Parse([]byte(`{"keys":[]}`)); err != nil || len(got) != 0 {
		t.Fatalf("empty parse = %+v, %v", got, err)
	}
	if Path("github.com") != "/run/smith-git/signing/github.com.key" || ConfigPath("github.com") != "/run/smith-git/signing/github.com.gitconfig" {
		t.Fatalf("paths = %s, %s", Path("github.com"), ConfigPath("github.com"))
	}
}

// TestGitConfigSignsCommitsAndTagsWithTheStagedKey pins the staged
// configuration (ADR-0035 D3): commits and tags are signed with the key
// next to it.
func TestGitConfigSignsCommitsAndTagsWithTheStagedKey(t *testing.T) {
	got := string(GitConfig("github.com"))
	for _, want := range []string{
		"[gpg]\n\tformat = ssh\n",
		"[gpg \"ssh\"]\n\tallowedSignersFile = \"~/.config/git/smith/allowed_signers\"\n",
		"[user]\n\tsigningkey = \"/run/smith-git/signing/github.com.key\"\n",
		"[commit]\n\tgpgsign = true\n",
		"[tag]\n\tgpgSign = true\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("configuration lacks %q:\n%s", want, got)
		}
	}
}

func TestParseIsStrict(t *testing.T) {
	quoted := strings.ReplaceAll(testKey, "\n", `\n`)
	bad := map[string]string{
		"not JSON":       "host=github.com",
		"null":           "null",
		"no keys member": "{}",
		"trailing brace": `{"keys":[]}}`,
		"unknown field":  `{"keys":[],"mode":"0644"}`,
		"trailing data":  `{"keys":[]}{"keys":[]}`,
		"duplicate host": `{"keys":[{"host":"github.com","private_key":"` + quoted + `"},{"host":"github.com","private_key":"` + quoted + `"}]}`,
		"empty host":     `{"keys":[{"host":"","private_key":"` + quoted + `"}]}`,
		"path in host":   `{"keys":[{"host":"../credential","private_key":"` + quoted + `"}]}`,
		"hidden host":    `{"keys":[{"host":".github.com","private_key":"` + quoted + `"}]}`,
		"not a key":      `{"keys":[{"host":"github.com","private_key":"hello"}]}`,
		"wrong PEM type": `{"keys":[{"host":"github.com","private_key":"` + strings.ReplaceAll(string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: []byte("x")})), "\n", `\n`) + `"}]}`,
		"two blocks":     `{"keys":[{"host":"github.com","private_key":"` + quoted + quoted + `"}]}`,
		"too large":      `{"keys":[]}` + strings.Repeat(" ", MaxBytes),
	}
	for name, doc := range bad {
		if _, err := Parse([]byte(doc)); err == nil {
			t.Errorf("%s: accepted", name)
		} else if strings.Contains(err.Error(), testKeyBody) {
			t.Errorf("%s: the error quotes the key: %v", name, err)
		}
	}
	for _, host := range []string{"", ".", ".hidden", "-flag", "a/b", `a\b`, "a b", "a=b", "a\nb", "a\x01b", `a"b`, "a:8443", "a\xffb", "ö.example", strings.Repeat("a", MaxHostLen+1)} {
		if ValidHost(host) == nil {
			t.Errorf("ValidHost(%q) accepted", host)
		}
	}
	for _, host := range []string{"github.com", "git.acme-corp.example", "GitLab.Example", "host_1", strings.Repeat("a", MaxHostLen)} {
		if err := ValidHost(host); err != nil {
			t.Errorf("ValidHost(%q) = %v", host, err)
		}
	}
	if _, err := Format([]Key{{Host: "github.com", PrivateKey: "nope"}}); err == nil {
		t.Error("Format accepted a key that is not a key")
	}
}

// TestValidateNamesTheReason keeps the refusals apart: a document that is
// refused for its shape would hide a missing check of the key itself.
func TestValidateNamesTheReason(t *testing.T) {
	cert := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: []byte("x")}))
	for _, k := range []Key{{Host: "github.com", PrivateKey: cert}, {Host: "github.com", PrivateKey: testKey + testKey}, {Host: "github.com", PrivateKey: "x" + testKey}, {Host: "github.com", PrivateKey: "note\n" + testKey}, {Host: "github.com", PrivateKey: strings.TrimSuffix(testKey, "\n")}} {
		if err := k.Validate(); err == nil || !strings.Contains(err.Error(), "not one OpenSSH private key") {
			t.Errorf("Validate(%q...) = %v", k.PrivateKey[:12], err)
		}
	}
	if err := (Key{Host: "a/b", PrivateKey: testKey}).Validate(); err == nil || !strings.Contains(err.Error(), "bare host name") {
		t.Errorf("host = %v", err)
	}
	if err := (Key{Host: "github.com", PrivateKey: testKey}).Validate(); err != nil {
		t.Errorf("valid key refused: %v", err)
	}
}
