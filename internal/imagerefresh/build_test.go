package imagerefresh

import (
	"archive/tar"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/darkodemic/smith/internal/backend"
)

// fakeImages records what Apply asks of the runtime daemon.
type fakeImages struct {
	labels       map[string]map[string]string
	ids          map[string]string
	tags         map[string]string
	untagged     []string
	base         string
	commitLabels map[string]string
	files        map[string]string
	smokeOut     string
	// smokeArgv is the command of the last smoke test.
	smokeArgv []string
	smokeCode int
	buildErr  error
	refreshed []backend.ImageInfo
	removed   []string
	inUse     string
	// hangs is an image whose removal never returns on its own.
	hangs string
}

func newFakeImages() *fakeImages {
	return &fakeImages{labels: map[string]map[string]string{}, ids: map[string]string{}, tags: map[string]string{}, files: map[string]string{}}
}

func (f *fakeImages) ImageLabels(_ context.Context, ref string) (string, map[string]string, error) {
	id, ok := f.ids[ref]
	if !ok {
		return "", nil, errors.New("not found: " + ref)
	}
	return id, f.labels[id], nil
}

func (f *fakeImages) CommitLayer(_ context.Context, base, dir string, r io.Reader, labels map[string]string, ref string) (string, error) {
	tr := tar.NewReader(r)
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return "", err
		}
		b, _ := io.ReadAll(tr)
		if h.Mode != 0o755 || h.Uid != 0 {
			return "", errors.New(h.Name + " is not a root-owned executable")
		}
		f.files[dir+"/"+h.Name] = string(b)
	}
	if f.buildErr != nil {
		return "", f.buildErr
	}
	f.base, f.commitLabels = base, labels
	f.tags[ref] = "sha256:new"
	return "sha256:new", nil
}

func (f *fakeImages) RunImageOffline(_ context.Context, _ string, argv []string, _ time.Duration) (int, []byte, error) {
	f.smokeArgv = argv
	return f.smokeCode, []byte(f.smokeOut), nil
}

func (f *fakeImages) TagImage(_ context.Context, image, ref string) error {
	f.tags[ref] = image
	return nil
}

func (f *fakeImages) UntagImage(_ context.Context, ref string) error {
	f.untagged = append(f.untagged, ref)
	delete(f.tags, ref)
	return nil
}

func (f *fakeImages) RefreshedImages(context.Context) ([]backend.ImageInfo, error) {
	return f.refreshed, nil
}

func (f *fakeImages) RemoveImage(ctx context.Context, id string) error {
	if id == f.inUse {
		return errors.New("conflict: a container uses " + id)
	}
	if id == f.hangs {
		<-ctx.Done()
		return ctx.Err()
	}
	f.removed = append(f.removed, id)
	return nil
}

// smokeOutput is what the smoke script prints for the given versions, cut
// down from the real output of the 2026-10-20 image (Herdr 0.9.5).
func smokeOutput(claude, codex string) string {
	return "== herdr\nherdr 0.9.5\n== claude\n" + claude + " (Claude Code)\n== codex\ncodex-cli " + codex + "\n" +
		"== claude help\n  --add-dir --setting-sources --session-id --plugin-dir --continue --mcp-config --model --resume --settings\n" +
		"== codex help\n  exec  resume  mcp\n== codex resume help\n  --last\n== codex mcp help\n  get\n  -c, --config <key=value>\n== codex code-mode host\npresent\n" +
		"== herdr pane help\n split rename run process-info close\n== herdr workspace help\n list create\n" +
		"== herdr help\n  herdr status [server|client]\n  herdr server stop\n" +
		"== claude login\n{\n  \"loggedIn\": true,\n  \"authMethod\": \"claude.ai\",\n  \"apiProvider\": \"firstParty\",\n  \"email\": \"smoke@smith.invalid\",\n  \"subscriptionType\": \"team\"\n}\n"
}

func TestReadImageStateFollowsARefreshToItsFullBuild(t *testing.T) {
	f := newFakeImages()
	f.ids["smith-runtime:v1"] = "sha256:img"
	f.ids["sha256:base"] = "sha256:base"
	f.labels["sha256:img"] = map[string]string{LabelRefreshOf: "sha256:base", LabelComponentPrefix + ClaudeCode: "2.1.304", LabelRefreshedAt: "2026-10-20T03:00:00Z"}
	f.labels["sha256:base"] = map[string]string{LabelComponentPrefix + ClaudeCode: "2.1.296", LabelComponentPrefix + "gh": "2.100.0", LabelAptSnapshot: "20261024T000000Z"}
	st, err := ReadImageState(context.Background(), f, "smith-runtime:v1")
	if err != nil {
		t.Fatal(err)
	}
	if st.BaseID != "sha256:base" || st.BaseVersions[ClaudeCode] != "2.1.296" || st.CurrentVersions[ClaudeCode] != "2.1.304" || st.RefreshedAt.IsZero() {
		t.Fatalf("state = %+v", st)
	}
	// The apt snapshot is the full build's, not the refreshed layer's (T-0023).
	if st.AptSnapshot != "20261024T000000Z" {
		t.Fatalf("apt snapshot = %q", st.AptSnapshot)
	}
}

func TestApplyBuildsOneLayerAndMovesTheTagOnlyAfterTheSmokeTest(t *testing.T) {
	cache := t.TempDir()
	claude, _ := writeRelease(ClaudeCode, "2.1.304", mkdir(t, releaseDir(cache, ClaudeCode, "2.1.304")))
	codex, _ := writeRelease(CodexCLI, "0.163.0", mkdir(t, releaseDir(cache, CodexCLI, "0.163.0")))
	// The release's companion travels in the same layer under its own name.
	host := filepath.Join(filepath.Dir(codex.Binary), "codex-code-mode-host")
	if err := os.WriteFile(host, []byte("host 0.163.0"), 0o600); err != nil {
		t.Fatal(err)
	}
	codex.Companions = map[string]CompanionFile{"codex-code-mode-host": {Binary: host, BinarySHA256: sha256Hex([]byte("host 0.163.0"))}}
	st := ImageState{Ref: "smith-runtime:v1", ImageID: "sha256:img", BaseID: "sha256:base"}
	outcomes := []Outcome{
		// Refreshed earlier, unchanged now: still copied onto the full build.
		{Component: ClaudeCode, Base: "2.1.296", Current: "2.1.304", Target: "2.1.304", Release: claude},
		{Component: CodexCLI, Base: "0.153.4", Current: "0.153.4", Target: "0.163.0", Release: codex},
		{Component: Herdr, Base: "0.9.5", Current: "0.9.5", Target: "0.9.5"},
	}
	now := time.Date(2026, 10, 20, 3, 0, 0, 0, time.UTC)

	f := newFakeImages()
	f.smokeOut = smokeOutput("2.1.304", "0.163.0")
	res, err := Apply(context.Background(), f, st, outcomes, now, nil)
	if err != nil || !res.Built || res.ImageID != "sha256:new" {
		t.Fatalf("apply = %+v %v", res, err)
	}
	wantLabels := map[string]string{
		"smith.component.claude-code": "2.1.304", "smith.component.codex-cli": "0.163.0", "smith.component.herdr": "0.9.5",
		"smith.image.refresh-of": "sha256:base", "smith.image.refreshed-at": "2026-10-20T03:00:00Z",
	}
	if f.base != "sha256:base" || len(f.commitLabels) != len(wantLabels) {
		t.Fatalf("commit on %s with labels %v", f.base, f.commitLabels)
	}
	for k, v := range wantLabels {
		if f.commitLabels[k] != v {
			t.Errorf("label %s = %q, want %q", k, f.commitLabels[k], v)
		}
	}
	if len(f.files) != 3 || f.files["/usr/local/bin/codex"] != "codex-cli 0.163.0" || f.files["/usr/local/bin/claude"] == "" || f.files["/usr/local/bin/codex-code-mode-host"] != "host 0.163.0" {
		t.Fatalf("only components away from the full build are copied, with their companions: %v", f.files)
	}
	if f.tags["smith-runtime:v1"] != "sha256:new" || f.tags["smith-runtime:v1-base"] != "sha256:base" {
		t.Fatalf("tags = %v", f.tags)
	}

	// A failed smoke test leaves the tag where it was and drops the candidate.
	f = newFakeImages()
	f.smokeOut = strings.Replace(smokeOutput("2.1.304", "0.163.0"), "--mcp-config", "", 1)
	if _, err := Apply(context.Background(), f, st, outcomes, now, nil); err == nil || !strings.Contains(err.Error(), `no longer mentions "--mcp-config"`) {
		t.Fatalf("a missing launch flag must fail the smoke test: %v", err)
	}
	if _, moved := f.tags["smith-runtime:v1"]; moved || len(f.untagged) != 1 || f.untagged[0] != "smith-runtime:v1-candidate" {
		t.Fatalf("after a failed smoke test: tags %v, untagged %v", f.tags, f.untagged)
	}
}

func TestApplyBuildsNothingWithoutAChangeAndStopsWhenBlocked(t *testing.T) {
	st := ImageState{Ref: "smith-runtime:v1", ImageID: "sha256:img", BaseID: "sha256:img"}
	f := newFakeImages()
	res, err := Apply(context.Background(), f, st, []Outcome{{Component: Herdr, Base: "0.9.5", Current: "0.9.5", Target: "0.9.5"}}, time.Now(), nil)
	if err != nil || res.Built || res.ImageID != "sha256:img" || f.base != "" {
		t.Fatalf("no change = %+v %v", res, err)
	}
	blocked := []Outcome{{Component: ClaudeCode, Base: "2.1.296", Current: "2.1.304", Target: "2.1.304", Missing: true, Detail: "gone"},
		{Component: CodexCLI, Base: "0.153.4", Current: "0.153.4", Target: "0.163.0"}}
	if _, err := Apply(context.Background(), f, st, blocked, time.Now(), nil); err == nil || f.base != "" {
		t.Fatalf("a blocked component must stop the build: %v", err)
	}
}

func TestCheckSmokeWantsEveryTargetVersion(t *testing.T) {
	outcomes := []Outcome{{Component: ClaudeCode, Target: "2.1.304"}, {Component: CodexCLI, Target: "0.163.0"}, {Component: Herdr, Target: "0.9.5"}}
	if err := checkSmoke(0, smokeOutput("2.1.304", "0.163.0"), outcomes); err != nil {
		t.Fatal(err)
	}
	if err := checkSmoke(0, smokeOutput("2.1.296", "0.163.0"), outcomes); err == nil {
		t.Fatal("an old version in the image must fail")
	}
	if err := checkSmoke(0, smokeOutput("2.1.304", "0.153.4"), outcomes); err == nil {
		t.Fatal("an old Codex in the image must fail")
	}
	if err := checkSmoke(1, smokeOutput("2.1.304", "0.163.0"), outcomes); err == nil {
		t.Fatal("a failing script must fail")
	}
	// A Claude Code that no longer reads the delivered login keeps the old
	// image (ADR-0026 D9); a change of JSON indentation does not.
	loggedOut := strings.Replace(smokeOutput("2.1.304", "0.163.0"), `"loggedIn": true`, `"loggedIn": false`, 1)
	if err := checkSmoke(0, loggedOut, outcomes); err == nil || !strings.Contains(err.Error(), "claude login") {
		t.Fatalf("a login Claude Code no longer reads must fail: %v", err)
	}
	compact := strings.ReplaceAll(smokeOutput("2.1.304", "0.163.0"), `": `, `":`)
	if err := checkSmoke(0, compact, outcomes); err != nil {
		t.Fatalf("compact JSON: %v", err)
	}
}

// TestPruneKeepsThePreviousImageAndWhatIsInUse covers the refresh cleaning
// up after itself: tagged images, pinned ones and the newest unused one
// stay; a removal the daemon refuses is skipped.
func TestPruneKeepsThePreviousImageAndWhatIsInUse(t *testing.T) {
	day := func(d int) time.Time { return time.Date(2026, 10, d, 3, 0, 0, 0, time.UTC) }
	f := newFakeImages()
	f.refreshed = []backend.ImageInfo{
		{ID: "sha256:current", Tags: []string{"smith-runtime:v1"}, Created: day(24)},
		{ID: "sha256:previous", Created: day(23)},
		{ID: "sha256:pinned", Created: day(22)},
		{ID: "sha256:old", Created: day(21)},
		{ID: "sha256:busy", Created: day(20)},
		{ID: "sha256:oldest", Created: day(19)},
	}
	f.inUse = "sha256:busy"
	pinned := func(id string) bool { return id == "sha256:pinned" }
	res, err := Prune(context.Background(), f, pinned, KeepPrevious)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(res.Removed, ",") != "sha256:old,sha256:oldest" || len(res.Failed) != 1 || !strings.Contains(res.Failed["sha256:busy"], "conflict") {
		t.Fatalf("prune = %+v", res)
	}
	res, _ = Prune(context.Background(), newFakeImages(), pinned, KeepPrevious)
	if len(res.Removed) != 0 || len(res.Failed) != 0 {
		t.Fatalf("nothing to prune: %+v", res)
	}

	// A delete the daemon never answers is given up after
	// backend.RemoveImageTimeout, and the others still go.
	saved := backend.RemoveImageTimeout
	t.Cleanup(func() { backend.RemoveImageTimeout = saved })
	backend.RemoveImageTimeout = 20 * time.Millisecond
	f = newFakeImages()
	f.refreshed = []backend.ImageInfo{{ID: "sha256:previous", Created: day(23)}, {ID: "sha256:stuck", Created: day(22)}, {ID: "sha256:old", Created: day(21)}}
	f.hangs = "sha256:stuck"
	start := time.Now()
	res, err = Prune(context.Background(), f, pinned, KeepPrevious)
	if err != nil || strings.Join(res.Removed, ",") != "sha256:old" || !strings.Contains(res.Failed["sha256:stuck"], "deadline") || time.Since(start) > 5*time.Second {
		t.Fatalf("stuck removal: %+v %v after %v", res, err, time.Since(start))
	}
}
