package sessioninit

import (
	"bytes"
	"encoding/pem"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/darkodemic/smith/internal/gitsign/keydoc"
)

// testSigningKey is a block of the right PEM type around bytes that are no
// key: the supervisor checks the shape, ssh-keygen reads the key.
var testSigningKey = string(pem.EncodeToMemory(&pem.Block{Type: "OPENSSH PRIVATE KEY", Bytes: []byte("smith-test-key-not-a-real-one")}))

// testSigningKeyBody is what an error message must never quote.
var testSigningKeyBody = strings.Split(testSigningKey, "\n")[1]

func signingDoc(t *testing.T, hosts ...string) *bytes.Reader {
	t.Helper()
	var keys []keydoc.Key
	for _, h := range hosts {
		keys = append(keys, keydoc.Key{Host: h, PrivateKey: testSigningKey})
	}
	doc, err := keydoc.Format(keys)
	if err != nil {
		t.Fatal(err)
	}
	return bytes.NewReader(doc)
}

// TestStageGitSigningWritesOneGroupReadableKeyPerHost covers ADR-0035 D3 on
// the supervisor's side: every key is a 0640 file below a 0750 directory,
// the document is the whole set, and unstage removes the directory.
func TestStageGitSigningWritesOneGroupReadableKeyPerHost(t *testing.T) {
	dir := gitCredDir(t)
	signing := filepath.Join(dir, keydoc.DirName)
	var stderr bytes.Buffer
	if code := RunGitSigningCommand([]string{"stage", "--gid", "1000"}, signingDoc(t, "github.com", "gitlab.com"), &stderr); code != 0 {
		t.Fatalf("stage exit %d: %s", code, stderr.String())
	}
	for _, d := range []string{dir, signing} {
		if info, err := os.Stat(d); err != nil || info.Mode().Perm() != 0o750 {
			t.Fatalf("dir %s = %v %v", d, info, err)
		}
	}
	for _, host := range []string{"github.com", "gitlab.com"} {
		p := filepath.Join(signing, host+".key")
		info, err := os.Stat(p)
		if err != nil || info.Mode().Perm() != 0o640 || !info.Mode().IsRegular() {
			t.Fatalf("key %s = %v %v", p, info, err)
		}
		if got, _ := os.ReadFile(p); string(got) != testSigningKey {
			t.Fatalf("key %s = %q", p, got)
		}
		// The configuration that signs with the key is staged with it,
		// with the same owner and mode.
		c := filepath.Join(signing, host+".gitconfig")
		cinfo, err := os.Stat(c)
		if err != nil || cinfo.Mode().Perm() != 0o640 || !cinfo.Mode().IsRegular() {
			t.Fatalf("configuration %s = %v %v", c, cinfo, err)
		}
		if got, _ := os.ReadFile(c); string(got) != string(keydoc.GitConfig(host)) {
			t.Fatalf("configuration %s = %q", c, got)
		}
	}
	// The staged credential next to it is not touched.
	if err := StageGitCredential(os.Getgid(), strings.NewReader("host=github.com\nusername=x\npassword=p\n")); err != nil {
		t.Fatal(err)
	}
	// A second document without gitlab.com removes that key and its
	// configuration and leaves no temporary file behind.
	if err := StageGitSigning(os.Getgid(), signingDoc(t, "github.com")); err != nil {
		t.Fatal(err)
	}
	entries, _ := os.ReadDir(signing)
	if len(entries) != 2 || entries[0].Name() != "github.com.gitconfig" || entries[1].Name() != "github.com.key" {
		t.Fatalf("after restage: %v", entries)
	}
	// An empty document removes every key and keeps the directory.
	if err := StageGitSigning(os.Getgid(), signingDoc(t)); err != nil {
		t.Fatal(err)
	}
	if entries, err := os.ReadDir(signing); err != nil || len(entries) != 0 {
		t.Fatalf("after an empty document: %v %v", entries, err)
	}
	if err := StageGitSigning(os.Getgid(), signingDoc(t, "github.com")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, GitCredentialFile)); err != nil {
		t.Fatalf("the credential must stay: %v", err)
	}
	if code := RunGitSigningCommand([]string{"unstage"}, nil, &stderr); code != 0 {
		t.Fatalf("unstage exit %d: %s", code, stderr.String())
	}
	if _, err := os.Stat(signing); !os.IsNotExist(err) {
		t.Fatalf("signing dir must be gone: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, GitCredentialFile)); err != nil {
		t.Fatalf("unstaging keys must leave the credential: %v", err)
	}
	if err := UnstageGitSigning(); err != nil {
		t.Fatalf("unstaging twice is fine: %v", err)
	}
}

func TestStageGitSigningRejectsBadInputAndSymlinks(t *testing.T) {
	dir := gitCredDir(t)
	var stderr bytes.Buffer
	for name, doc := range map[string]string{
		"not a document": "host=github.com\n",
		"not a key":      `{"keys":[{"host":"github.com","private_key":"hello"}]}`,
		"path in host":   `{"keys":[{"host":"../x","private_key":"` + strings.ReplaceAll(testSigningKey, "\n", `\n`) + `"}]}`,
	} {
		stderr.Reset()
		if code := RunGitSigningCommand([]string{"stage"}, strings.NewReader(doc), &stderr); code != 1 {
			t.Errorf("%s: exit %d: %s", name, code, stderr.String())
		}
		if strings.Contains(stderr.String(), testSigningKeyBody) {
			t.Errorf("%s: stderr quotes the key: %s", name, stderr.String())
		}
	}
	if _, err := os.Stat(filepath.Join(dir, keydoc.DirName)); !os.IsNotExist(err) {
		t.Fatalf("a refused document must stage nothing: %v", err)
	}
	for _, args := range [][]string{{}, {"stage", "--gid"}, {"stage", "--gid", "-1"}, {"stage", "--mode", "0644"}} {
		if code := RunGitSigningCommand(args, strings.NewReader(""), &stderr); code != 2 {
			t.Errorf("args %v: exit %d", args, code)
		}
	}
	if code := RunGitSigningCommand([]string{"run"}, strings.NewReader(""), &stderr); code != 1 {
		t.Errorf("unknown subcommand: exit %d", code)
	}

	// A signing directory that is a symbolic link is refused, for stage and
	// for unstage: following it would write or delete somewhere else.
	elsewhere := t.TempDir()
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(elsewhere, filepath.Join(dir, keydoc.DirName)); err != nil {
		t.Fatal(err)
	}
	if err := StageGitSigning(os.Getgid(), signingDoc(t, "github.com")); err == nil || !strings.Contains(err.Error(), "symbolic link") {
		t.Fatalf("stage through a symlink = %v", err)
	}
	if err := UnstageGitSigning(); err == nil || !strings.Contains(err.Error(), "symbolic link") {
		t.Fatalf("unstage through a symlink = %v", err)
	}
	if entries, _ := os.ReadDir(elsewhere); len(entries) != 0 {
		t.Fatalf("the link target was written: %v", entries)
	}
	// A key path that is a symbolic link is refused too.
	if err := os.Remove(filepath.Join(dir, keydoc.DirName)); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, keydoc.DirName), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(elsewhere, "target"), filepath.Join(dir, keydoc.DirName, "github.com.key")); err != nil {
		t.Fatal(err)
	}
	if err := StageGitSigning(os.Getgid(), signingDoc(t, "github.com")); err == nil || !strings.Contains(err.Error(), "symbolic link") {
		t.Fatalf("stage over a symlinked key = %v", err)
	}
}
