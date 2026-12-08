//go:build integration

package daemon

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/darkodemic/smith/internal/backend/docker"
	"github.com/darkodemic/smith/internal/backend/docker/engine"
)

// TestIntegrationImportTagsAnImageTheDaemonAlreadyHas imports, through the
// upload path smith image import uses, an archive of an image the rootless
// daemon still holds after its tag moved on. The daemon must recognise it
// by the ID its image store uses and move the tag back without loading the
// archive again (T-0003, T-0015).
func TestIntegrationImportTagsAnImageTheDaemonAlreadyHas(t *testing.T) {
	ep := os.Getenv("SMITH_TEST_DOCKER_HOST")
	if ep == "" {
		t.Skip("SMITH_TEST_DOCKER_HOST not set; integration tests need the development rootless daemon")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	be, err := docker.New(docker.Options{Endpoint: ep, ExpectedDaemonUID: os.Getuid(), StateDir: t.TempDir(), InstanceID: "import-it"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := be.Probe(ctx); err != nil {
		t.Fatal(err)
	}
	tag := "smith-it-import:v1"
	build := func(name string) string {
		tarCtx, err := engine.TarFiles(map[string][]byte{
			"Dockerfile": []byte("FROM scratch\nCOPY f /f\nCMD [\"/f\"]\nLABEL smith.test.import=" + name + "\n"),
			"f":          []byte(name),
		})
		if err != nil {
			t.Fatal(err)
		}
		id, err := be.BuildImage(ctx, bytes.NewReader(tarCtx), tag, nil, nil)
		if err != nil {
			t.Fatalf("build %s: %v", name, err)
		}
		return id
	}
	first := build("first")
	archive := saveImage(ctx, t, ep, tag)
	second := build("second")
	t.Cleanup(func() {
		// Pruning takes the build's intermediate images too. It is safe
		// here: the archive is never loaded when the test passes, so no
		// cycle of parents exists; the bound covers the run that fails.
		cl, err := engine.New(ep)
		if err != nil {
			return
		}
		cctx, ccancel := context.WithTimeout(context.Background(), time.Minute)
		defer ccancel()
		_ = cl.ImageRemove(cctx, tag, true)
		_ = cl.ImageRemove(cctx, first, true)
		_ = cl.ImageRemove(cctx, second, true)
	})
	if resolved, err := be.ResolveImage(ctx, tag); err != nil || strings.Contains(resolved, strings.TrimPrefix(first, "sha256:")) {
		t.Fatalf("the tag must have moved on to the second image: %q %v", resolved, err)
	}

	u := newImageUploads(filepath.Join(t.TempDir(), "uploads"))
	id, err := u.begin("operator:uid=1000", int64(len(archive)), sum(archive), be)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := u.chunk("operator:uid=1000", id, 0, archive); err != nil {
		t.Fatal(err)
	}
	var progress []string
	res, err := u.commit(ctx, "operator:uid=1000", id, be, func(line string) { progress = append(progress, line) })
	if err != nil {
		t.Fatal(err)
	}
	if len(progress) != 1 || !strings.Contains(progress[0], "already on the daemon") {
		t.Fatalf("the archive was loaded instead of tagged; progress = %q", progress)
	}
	if len(res.Refs) != 1 || res.Refs[0] != tag || !res.Tagged || !strings.Contains(res.Digests[tag], strings.TrimPrefix(first, "sha256:")) {
		t.Fatalf("import result = %+v, want %s on %s", res, tag, first)
	}
}

// saveImage returns `docker save ref` from the daemon at ep.
func saveImage(ctx context.Context, t *testing.T, ep, ref string) []byte {
	t.Helper()
	cl, err := engine.New(ep)
	if err != nil {
		t.Fatal(err)
	}
	rc, err := cl.ImageSave(ctx, []string{ref})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rc.Close() }()
	data, err := io.ReadAll(rc)
	if err != nil {
		t.Fatal(err)
	}
	return data
}
