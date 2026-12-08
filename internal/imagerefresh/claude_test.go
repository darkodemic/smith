package imagerefresh

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/ProtonMail/go-crypto/openpgp"
)

func readTestdata(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestEmbeddedClaudeKeyHasThePinnedFingerprint(t *testing.T) {
	if _, err := claudeKeyring(); err != nil {
		t.Fatal(err)
	}
}

// TestClaudeAcceptsTheRealSignedManifest uses the manifest and armored
// signature of Claude Code 2.1.304 as downloads.claude.ai served them on
// 2026-10-20, with the embedded release key.
func TestClaudeAcceptsTheRealSignedManifest(t *testing.T) {
	u := newUpstream(t)
	manifest := readTestdata(t, "claude-2.1.304-manifest.json")
	u.serve(claudeBase+"/stable", []byte("2.1.304\n"))
	u.serve(claudeBase+"/2.1.304/manifest.json", manifest)
	u.serve(claudeBase+"/2.1.304/manifest.json.sig", readTestdata(t, "claude-2.1.304-manifest.json.sig"))
	src, err := newClaudeSource(u.fetcher(), "linux-x64")
	if err != nil {
		t.Fatal(err)
	}
	p := Policy{Component: ClaudeCode, Floor: "2.1.296", Follow: true, Channel: "stable"}
	c, note, err := src.pick(context.Background(), p, time.Date(2026, 10, 20, 0, 0, 0, 0, time.UTC))
	if err != nil || c == nil || note != "" {
		t.Fatalf("pick = %+v %q %v", c, note, err)
	}
	if c.version != "2.1.304" || c.sha256 != "ea0f135784631619a7a409d07322ecec964f9cc4fd377508ed1ba3f141f27912" ||
		c.url != claudeBase+"/2.1.304/linux-x64/claude" {
		t.Fatalf("candidate = %+v", c)
	}

	// One changed byte in the manifest, the same signature: refused.
	forged := bytes.Replace(manifest, []byte("ea0f1357"), []byte("ea0f1358"), 1)
	u.serve(claudeBase+"/2.1.304/manifest.json", forged)
	if _, _, err := src.pick(context.Background(), p, time.Now()); err == nil || !strings.Contains(err.Error(), "not signed by the release key") {
		t.Fatalf("a forged manifest must be refused: %v", err)
	}
}

// testClaude serves a release signed by a key made for the test, so the
// whole pick and fetch can run against a small fake binary.
func testClaude(t *testing.T, version string, built time.Time, binary []byte) (*upstream, *claudeSource) {
	t.Helper()
	key, err := openpgp.NewEntity("test", "", "test@example.invalid", nil)
	if err != nil {
		t.Fatal(err)
	}
	m := claudeManifest{Version: version, BuildDate: built}
	m.Platforms = map[string]struct {
		Binary   string `json:"binary"`
		Checksum string `json:"checksum"`
		Size     int64  `json:"size"`
	}{"linux-x64": {Binary: "claude", Checksum: sha256Hex(binary), Size: int64(len(binary))}}
	manifest, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	var sig bytes.Buffer
	if err := openpgp.ArmoredDetachSign(&sig, key, bytes.NewReader(manifest), nil); err != nil {
		t.Fatal(err)
	}
	u := newUpstream(t)
	u.serve(claudeBase+"/stable", []byte(version+"\n"))
	u.serve(claudeBase+"/"+version+"/manifest.json", manifest)
	u.serve(claudeBase+"/"+version+"/manifest.json.sig", sig.Bytes())
	u.serve(claudeBase+"/"+version+"/linux-x64/claude", binary)
	return u, &claudeSource{f: u.fetcher(), base: claudeBase, platform: "linux-x64", keyring: openpgp.EntityList{key}}
}

func TestClaudeWaitsForMinAgeAndKeepsTheFloor(t *testing.T) {
	now := time.Date(2026, 10, 20, 12, 0, 0, 0, time.UTC)
	_, src := testClaude(t, "2.1.310", now.Add(-2*time.Hour), []byte("bin"))
	p := Policy{Component: ClaudeCode, Floor: "2.1.296", Follow: true, Channel: "stable", MinAge: 24 * time.Hour}
	if c, note, err := src.pick(context.Background(), p, now); err != nil || c != nil || !strings.Contains(note, "younger than min_age") {
		t.Fatalf("young release = %+v %q %v", c, note, err)
	}
	p.Floor, p.MinAge = "2.1.320", 0
	if c, note, err := src.pick(context.Background(), p, now); err != nil || c != nil || !strings.Contains(note, "below the pin") {
		t.Fatalf("release below the floor = %+v %q %v", c, note, err)
	}
	p.Floor = "1.0.0"
	if c, _, _ := src.pick(context.Background(), p, now); c != nil {
		t.Fatalf("another major version must not be taken: %+v", c)
	}
}

func TestClaudeFetchChecksTheBinary(t *testing.T) {
	binary := []byte("fake claude")
	u, src := testClaude(t, "2.1.310", time.Now().Add(-48*time.Hour), binary)
	p := Policy{Component: ClaudeCode, Floor: "2.1.296", Follow: true, Channel: "stable"}
	c, _, err := src.pick(context.Background(), p, time.Now())
	if err != nil || c == nil {
		t.Fatalf("pick = %+v %v", c, err)
	}
	rel, err := src.fetch(context.Background(), p, c, t.TempDir())
	if err != nil || rel.Version != "2.1.310" || rel.BinarySHA256 != sha256Hex(binary) {
		t.Fatalf("fetch = %+v %v", rel, err)
	}
	u.serve(claudeBase+"/2.1.310/linux-x64/claude", []byte("swapped after signing"))
	if _, err := src.fetch(context.Background(), p, c, t.TempDir()); err == nil {
		t.Fatal("a binary that differs from the signed manifest must be refused")
	}
}
