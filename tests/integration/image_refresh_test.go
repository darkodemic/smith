//go:build integration

package integration

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/darkodemic/smith/internal/backend/docker"
	"github.com/darkodemic/smith/internal/imagelock"
	"github.com/darkodemic/smith/internal/imagerefresh"
	"github.com/darkodemic/smith/internal/images"
)

// fakeAgent writes a shell script that answers --version, the help and the
// login status the smoke test reads like the real CLI, so the test needs no
// download.
func fakeAgent(t *testing.T, dir, name, script string) imagerefresh.Release {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+script), 0o600); err != nil {
		t.Fatal(err)
	}
	return imagerefresh.Release{Binary: path}
}

const fakeClaude = `case "$*" in
--version) echo "2.1.999 (Claude Code)" ;;
--help) echo "--settings --setting-sources --mcp-config --add-dir --plugin-dir --model --resume --continue --session-id" ;;
"auth status")
  if grep -q claudeAiOauth "$CLAUDE_CONFIG_DIR/.credentials.json" && grep -q smoke@smith.invalid "$CLAUDE_CONFIG_DIR/.claude.json"; then
    printf '{\n  "loggedIn": true,\n  "authMethod": "claude.ai",\n  "email": "smoke@smith.invalid",\n  "subscriptionType": "team"\n}\n'
  else
    printf '{\n  "loggedIn": false\n}\n'
  fi ;;
esac
`

const fakeCodex = `case "$*" in
--version) echo "codex-cli 0.999.0" ;;
--help) echo "exec resume mcp" ;;
"resume --help") echo "--last" ;;
"mcp --help") echo "get -c, --config" ;;
esac
`

// TestIntegrationImageRefreshOverlay builds a refreshed image on the
// interactive test image in the rootless daemon (ADR-0027 D3): one layer
// built without network, a smoke test in a throwaway container without
// network, and the tag moves only when it passes. Herdr stays the real one
// from the full build. The sources and their signatures are unit-tested;
// the egress path is checked on the host.
func TestIntegrationImageRefreshOverlay(t *testing.T) {
	ep := requireDaemon(t)
	root := repoRoot(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
	defer cancel()
	uid := os.Getuid()
	// The development daemon is shared by every run; an instance of its own
	// keeps this run's refreshed images apart from earlier ones.
	suffix := make([]byte, 4)
	_, _ = rand.Read(suffix)
	instance := "refresh-it-" + hex.EncodeToString(suffix)
	be, err := docker.New(docker.Options{Endpoint: ep, ExpectedDaemonUID: uid, StateDir: t.TempDir(), InstanceID: instance})
	if err != nil {
		t.Fatal(err)
	}
	lock, err := imagelock.Load(filepath.Join(root, "images", "versions.lock.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	bins := buildHelpers(t, root)
	baseID, err := images.Build(ctx, be, lock, images.Spec{Recipe: images.RecipeInteractive, Dir: filepath.Join(root, "images", "interactive"), Tag: interactiveTag, Binaries: bins, AllowUnpinnedHelpers: true})
	if err != nil {
		t.Fatalf("build interactive image: %v", err)
	}
	// The full build records its inputs (T-0003), the ones Prepare computes.
	prepared, err := images.Prepare(lock, images.Spec{Recipe: images.RecipeInteractive, Dir: filepath.Join(root, "images", "interactive"), Tag: interactiveTag, Binaries: bins, AllowUnpinnedHelpers: true})
	if err != nil {
		t.Fatal(err)
	}
	_, baseLabels, err := be.ImageLabels(ctx, baseID)
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := images.InputsFromLabels(baseLabels); !ok || got.Digest != prepared.Inputs.Digest || got.Changed(prepared.Inputs) != nil {
		t.Fatalf("inputs on the full build = %+v %v, want %+v", got, ok, prepared.Inputs)
	}
	ref := "smith-refresh-it:" + hex.EncodeToString(suffix)
	if err := be.TagImage(ctx, baseID, ref); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx := context.Background()
		for _, tag := range []string{ref, imagerefresh.CandidateTag(ref), imagerefresh.BaseTag(ref)} {
			_ = be.UntagImage(ctx, tag)
		}
		if left, err := be.RefreshedImages(ctx); err == nil {
			for _, img := range left {
				_ = be.RemoveImage(ctx, img.ID)
			}
		}
	})

	st, err := imagerefresh.ReadImageState(ctx, be, ref)
	if err != nil {
		t.Fatal(err)
	}
	herdr := st.CurrentVersions[imagerefresh.Herdr]
	// The full build carries herdr-core (ADR-0038 D6), so every smoke test
	// below also asks the real herdr-core, through both of its names, for
	// its version and for the help of the commands the adapter calls.
	core := st.CurrentVersions[imagerefresh.HerdrCore]
	if st.BaseID != baseID || herdr == "" || core == "" || st.CurrentVersions[imagerefresh.ClaudeCode] == "" {
		t.Fatalf("state of the full build = %+v", st)
	}
	dir := t.TempDir()
	claude := fakeAgent(t, dir, "claude", fakeClaude)
	claude.Component, claude.Version = imagerefresh.ClaudeCode, "2.1.999"
	codex := fakeAgent(t, dir, "codex", fakeCodex)
	codex.Component, codex.Version = imagerefresh.CodexCLI, "0.999.0"
	outcomes := []imagerefresh.Outcome{
		{Component: imagerefresh.ClaudeCode, Base: st.BaseVersions[imagerefresh.ClaudeCode], Current: st.CurrentVersions[imagerefresh.ClaudeCode], Target: "2.1.999", Release: &claude},
		{Component: imagerefresh.CodexCLI, Base: st.BaseVersions[imagerefresh.CodexCLI], Current: st.CurrentVersions[imagerefresh.CodexCLI], Target: "0.999.0", Release: &codex},
		{Component: imagerefresh.Herdr, Base: herdr, Current: herdr, Target: herdr},
		{Component: imagerefresh.HerdrCore, Base: core, Current: core, Target: core},
	}

	// A refreshed image that loses a launch flag stays a candidate and goes.
	broken := fakeAgent(t, t.TempDir(), "claude", strings.Replace(fakeClaude, "--mcp-config ", "", 1))
	broken.Component, broken.Version = imagerefresh.ClaudeCode, "2.1.999"
	bad := append([]imagerefresh.Outcome(nil), outcomes...)
	bad[0].Release = &broken
	if _, err := imagerefresh.Apply(ctx, be, st, bad, time.Now(), nil); err == nil || !strings.Contains(err.Error(), "--mcp-config") {
		t.Fatalf("a refresh without --mcp-config must fail its smoke test: %v", err)
	}
	if id, _, _ := be.ImageLabels(ctx, ref); id != baseID {
		t.Fatalf("a failed refresh moved %s to %s", ref, id)
	}
	if _, _, err := be.ImageLabels(ctx, imagerefresh.CandidateTag(ref)); err == nil {
		t.Fatal("the refused candidate must be gone")
	}

	res, err := imagerefresh.Apply(ctx, be, st, outcomes, time.Now(), func(line string) { t.Log(line) })
	if err != nil || !res.Built {
		t.Fatalf("refresh = %+v %v", res, err)
	}
	after, err := imagerefresh.ReadImageState(ctx, be, ref)
	if err != nil {
		t.Fatal(err)
	}
	if after.ImageID != res.ImageID || after.BaseID != baseID || after.CurrentVersions[imagerefresh.ClaudeCode] != "2.1.999" ||
		after.CurrentVersions[imagerefresh.CodexCLI] != "0.999.0" || after.CurrentVersions[imagerefresh.Herdr] != herdr {
		t.Fatalf("refreshed state = %+v", after)
	}
	// The refreshed layer keeps the full build's inputs, which image.status
	// falls back to when the full build is gone.
	_, refreshedLabels, err := be.ImageLabels(ctx, ref)
	if err != nil {
		t.Fatal(err)
	}
	if refreshedLabels[images.InputsLabel] != prepared.Inputs.Digest || refreshedLabels[imagerefresh.LabelRefreshOf] != baseID {
		t.Fatalf("labels of the refreshed image = %v", refreshedLabels)
	}
	// What smith upgrade compares: the tag resolves to the new image now.
	if resolved, err := be.ResolveImage(ctx, ref); err != nil || !strings.Contains(resolved, strings.TrimPrefix(res.ImageID, "sha256:")) {
		t.Fatalf("ResolveImage(%s) = %s %v, want %s", ref, resolved, err, res.ImageID)
	}
	code, out, err := be.RunImageOffline(ctx, res.ImageID, []string{"/bin/sh", "-c", "claude --version; codex --version; herdr --version; stat -c '%a %U' /usr/local/bin/claude"}, time.Minute)
	if err != nil || code != 0 || !strings.Contains(string(out), "2.1.999 (Claude Code)") || !strings.Contains(string(out), "herdr "+herdr) || !strings.Contains(string(out), "755 root") {
		t.Fatalf("refreshed image runs = %d %s %v", code, out, err)
	}
	// Once the image has every target, a refresh builds nothing.
	settled := append([]imagerefresh.Outcome(nil), outcomes...)
	for i := range settled {
		settled[i].Current = after.CurrentVersions[settled[i].Component]
	}
	again, err := imagerefresh.Apply(ctx, be, after, settled, time.Now(), nil)
	if err != nil || again.Built || again.ImageID != res.ImageID {
		t.Fatalf("nothing changed, nothing is built: %+v %v", again, err)
	}

	// A newer refresh leaves the first one without a tag; that is what
	// smith gc collects, and the full build stays tagged.
	newerClaude := fakeAgent(t, t.TempDir(), "claude", strings.ReplaceAll(fakeClaude, "2.1.999", "2.1.1000"))
	newerClaude.Component, newerClaude.Version = imagerefresh.ClaudeCode, "2.1.1000"
	next := append([]imagerefresh.Outcome(nil), settled...)
	next[0].Target, next[0].Release = "2.1.1000", &newerClaude
	second, err := imagerefresh.Apply(ctx, be, after, next, time.Now(), nil)
	if err != nil || !second.Built {
		t.Fatalf("second refresh = %+v %v", second, err)
	}
	refreshed, err := be.RefreshedImages(ctx)
	if err != nil {
		t.Fatal(err)
	}
	tags := map[string][]string{}
	for _, img := range refreshed {
		tags[img.ID] = img.Tags
	}
	if first, ok := tags[res.ImageID]; !ok || len(first) != 0 {
		t.Fatalf("the first refresh must be listed without a tag: %v", tags)
	}
	if cur := tags[second.ImageID]; len(cur) != 1 || cur[0] != ref {
		t.Fatalf("the current refresh carries %s: %v", ref, tags)
	}
	if _, ok := tags[baseID]; ok {
		t.Fatal("the full build is not a refreshed image")
	}
	// The refresh's own clean-up keeps the previous image...
	noPin := func(string) bool { return false }
	if pruned, err := imagerefresh.Prune(ctx, be, noPin, imagerefresh.KeepPrevious); err != nil || len(pruned.Removed) != 0 || len(pruned.Failed) != 0 {
		t.Fatalf("the previous refresh must stay: %+v %v", pruned, err)
	}
	// ...and after one more refresh, removes the one before it.
	third := fakeAgent(t, t.TempDir(), "claude", strings.ReplaceAll(fakeClaude, "2.1.999", "2.1.1001"))
	third.Component, third.Version = imagerefresh.ClaudeCode, "2.1.1001"
	latest, err := imagerefresh.ReadImageState(ctx, be, ref)
	if err != nil {
		t.Fatal(err)
	}
	last := append([]imagerefresh.Outcome(nil), next...)
	last[0].Current, last[0].Target, last[0].Release = "2.1.1000", "2.1.1001", &third
	if r, err := imagerefresh.Apply(ctx, be, latest, last, time.Now(), nil); err != nil || !r.Built {
		t.Fatalf("third refresh = %+v %v", r, err)
	}
	pruned, err := imagerefresh.Prune(ctx, be, noPin, imagerefresh.KeepPrevious)
	if err != nil || len(pruned.Removed) != 1 || pruned.Removed[0] != res.ImageID || len(pruned.Failed) != 0 {
		t.Fatalf("prune after the third refresh = %+v %v, want [%s]", pruned, err, res.ImageID)
	}
	// A refreshed image is one layer committed on the full build, so a
	// removed one leaves nothing behind (a Dockerfile build left its copy
	// layer as an untagged parent, found on the reference host 2026-10-20).
	if layers := imageLayers(t, ep, res.ImageID); layers != 0 {
		t.Fatalf("the removed refresh left %d images behind", layers)
	}
	baseLayers, nowLayers := rootfsLayers(t, ep, baseID), rootfsLayers(t, ep, ref)
	if nowLayers != baseLayers+1 {
		t.Fatalf("a refreshed image must be exactly one layer on the full build: %d on %d", nowLayers, baseLayers)
	}
	if id, _, err := be.ImageLabels(ctx, imagerefresh.BaseTag(ref)); err != nil || id != baseID {
		t.Fatalf("the full build must stay: %s %v", id, err)
	}
}

// imageLayers counts the images, intermediate ones included, that still
// carry this refreshed image's ID.
func imageLayers(t *testing.T, ep, id string) int {
	t.Helper()
	out, err := exec.Command("docker", "-H", ep, "image", "ls", "-a", "-q", "--no-trunc").Output()
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, line := range strings.Fields(string(out)) {
		if line == id {
			n++
		}
	}
	return n
}

// rootfsLayers is the number of file system layers of an image.
func rootfsLayers(t *testing.T, ep, ref string) int {
	t.Helper()
	out, err := exec.Command("docker", "-H", ep, "image", "inspect", "-f", "{{len .RootFS.Layers}}", ref).Output()
	if err != nil {
		t.Fatal(err)
	}
	n, err := strconv.Atoi(strings.TrimSpace(string(out)))
	if err != nil {
		t.Fatal(err)
	}
	return n
}
