package docker

import (
	"archive/tar"
	"io"
	"strings"
	"testing"

	"github.com/darkodemic/smith/internal/backend"
	"github.com/darkodemic/smith/internal/ops"
)

// TestWriteHelperArgsKeepContentOutOfTheArguments pins the rule that only
// paths reach the helper's argv. A helper's Cmd is readable through the
// Docker API for as long as the container exists, so captured settings and
// instruction files are staged as files instead.
func TestWriteHelperArgsKeepContentOutOfTheArguments(t *testing.T) {
	secretish := "MY-INSTRUCTIONS-marker"
	req := backend.VolumeWriteRequest{
		Root:   "/home/dev",
		Files:  map[string][]byte{".claude/CLAUDE.md": []byte(secretish), ".claude/settings.json": []byte(`{"a":1}`)},
		Remove: []string{".claude/stale.json"},
	}
	args, staged, err := writeHelperArgs(req)
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(args, " ")
	if strings.Contains(joined, secretish) || strings.Contains(joined, `{"a":1}`) {
		t.Fatalf("content leaked into the arguments: %q", joined)
	}
	if args[0] != "/home/dev" || args[1] != "1000" || args[2] != "1000" || args[3] != "/home/dev/.smith-write" {
		t.Fatalf("prefix = %v", args[:4])
	}
	// Sorted targets, each pointing at its staged file, then the removals.
	want := []string{"w:.claude/CLAUDE.md:0", "w:.claude/settings.json:1", "d:.claude/stale.json"}
	for i, w := range want {
		if args[4+i] != w {
			t.Fatalf("args[%d] = %q, want %q", 4+i, args[4+i], w)
		}
	}
	if string(staged["0"]) != secretish || string(staged["1"]) != `{"a":1}` {
		t.Fatalf("staged = %v", staged)
	}

	// The archive carries the staged files at the path the script reads.
	archive, err := stageArchive(staged)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	tr := tar.NewReader(archive)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if h.Typeflag != tar.TypeReg {
			continue
		}
		data, err := io.ReadAll(tr)
		if err != nil {
			t.Fatal(err)
		}
		got[h.Name] = string(data)
		if h.Mode != 0o600 {
			t.Fatalf("%s mode = %o", h.Name, h.Mode)
		}
	}
	if got[stageRel+"/0"] != secretish || got[stageRel+"/1"] != `{"a":1}` {
		t.Fatalf("archive = %v", got)
	}
}

func TestWriteHelperArgsRejectBadRequests(t *testing.T) {
	if args, _, err := writeHelperArgs(backend.VolumeWriteRequest{Root: "/home/dev"}); args != nil || err != nil {
		t.Fatalf("an empty request does nothing: %v %v", args, err)
	}
	// A path with a colon would make the helper's "w:<rel>:<name>" form
	// ambiguous, and traversal is refused outright.
	for _, bad := range []string{"a:b", "../escape", "/absolute", "./x", "", stageRel, stageRel + "/0"} {
		req := backend.VolumeWriteRequest{Root: "/home/dev", Files: map[string][]byte{bad: []byte("x")}}
		if _, _, err := writeHelperArgs(req); ops.CategoryOf(err) != ops.CategoryInvalidInput {
			t.Fatalf("path %q must be refused: %v", bad, err)
		}
	}
	big := map[string][]byte{"f": make([]byte, MaxVolumeFileBytes+1)}
	if _, _, err := writeHelperArgs(backend.VolumeWriteRequest{Root: "/home/dev", Files: big}); ops.CategoryOf(err) != ops.CategoryInvalidInput {
		t.Fatalf("an oversized file must be refused: %v", err)
	}
	batch := map[string][]byte{}
	for i := 0; i < 9; i++ {
		batch[string(rune('a'+i))] = make([]byte, MaxVolumeFileBytes)
	}
	if _, _, err := writeHelperArgs(backend.VolumeWriteRequest{Root: "/home/dev", Files: batch}); ops.CategoryOf(err) != ops.CategoryInvalidInput {
		t.Fatalf("an oversized batch must be refused: %v", err)
	}
}

// TestDigestOfAcceptsOnlyAFullSHA256 keeps the ID fallback of ResolveImage
// narrow: only "<name>@sha256:<64 hex>" yields an ID to look up, so a
// malformed reference cannot be turned into a lookup of something else.
func TestDigestOfAcceptsOnlyAFullSHA256(t *testing.T) {
	id := "sha256:" + strings.Repeat("ab", 32)
	if got, ok := digestOf("smith-runtime@" + id); !ok || got != id {
		t.Fatalf("digestOf = %q %v", got, ok)
	}
	for _, bad := range []string{
		"smith-runtime:tag",
		"smith-runtime@sha256:abc",
		"smith-runtime@sha256:" + strings.Repeat("zz", 32),
		"smith-runtime@md5:" + strings.Repeat("ab", 16),
		id, // a bare ID has no "@"
		"",
	} {
		if _, ok := digestOf(bad); ok {
			t.Errorf("%q must not yield a digest", bad)
		}
	}
}
