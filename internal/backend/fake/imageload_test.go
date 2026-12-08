package fake

import (
	"archive/tar"
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/darkodemic/smith/internal/ops"
)

func saveArchive(t *testing.T, manifest string) []byte {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	files := map[string]string{"layer.tar": "layer"}
	if manifest != "" {
		files["manifest.json"] = manifest
	}
	for name, content := range files {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o600, Size: int64(len(content)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestLoadImageRegistersTagsFromTheManifest(t *testing.T) {
	b := New()
	refs, err := b.LoadImage(context.Background(), bytes.NewReader(saveArchive(t, `[{"RepoTags":["smith-runtime:v1","smith-runtime:latest"]}]`)), nil)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(refs, ",") != "smith-runtime:v1,smith-runtime:latest" {
		t.Fatalf("refs = %v", refs)
	}
	d1, err := b.ResolveImage(context.Background(), "smith-runtime:v1")
	if err != nil {
		t.Fatal(err)
	}
	d2, _ := b.ResolveImage(context.Background(), "smith-runtime:latest")
	if d1 != d2 || !strings.HasPrefix(d1, "sha256:") {
		t.Fatalf("both tags must resolve to the archive digest: %s %s", d1, d2)
	}
	// A different archive gives a different digest.
	other, _ := b.LoadImage(context.Background(), bytes.NewReader(saveArchive(t, `[{"RepoTags":["other:v1"]}]`)), nil)
	d3, _ := b.ResolveImage(context.Background(), other[0])
	if d3 == d1 {
		t.Fatal("distinct archives must not share a digest")
	}
	if _, err := b.LoadImage(context.Background(), bytes.NewReader(saveArchive(t, "")), nil); ops.CategoryOf(err) != ops.CategoryInvalidInput {
		t.Fatalf("an archive without manifest.json must be refused: %v", err)
	}
	if _, err := b.LoadImage(context.Background(), strings.NewReader("not a tar"), nil); ops.CategoryOf(err) != ops.CategoryInvalidInput {
		t.Fatalf("garbage must be refused: %v", err)
	}
}
