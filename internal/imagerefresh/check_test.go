package imagerefresh

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// fakeSource offers one version and counts fetches.
type fakeSource struct {
	version string
	note    string
	err     error
	fetches int
}

func (f *fakeSource) pick(context.Context, Policy, time.Time) (*candidate, string, error) {
	if f.err != nil || f.version == "" {
		return nil, f.note, f.err
	}
	return &candidate{version: f.version}, f.note, nil
}

func (f *fakeSource) fetch(_ context.Context, p Policy, c *candidate, dir string) (*Release, error) {
	f.fetches++
	return writeRelease(p.Component, c.version, dir)
}

func writeRelease(component, version, dir string) (*Release, error) {
	bin := filepath.Join(dir, "tool")
	content := []byte(component + " " + version)
	if err := os.WriteFile(bin, content, 0o600); err != nil {
		return nil, err
	}
	return &Release{Component: component, Version: version, Binary: bin, BinarySHA256: sha256Hex(content)}, nil
}

func fakeRefresher(t *testing.T, sources map[string]source) *Refresher {
	t.Helper()
	return &Refresher{CacheDir: t.TempDir(), Now: time.Now, sources: sources,
		pinned: map[string]*candidate{}, lockFn: map[string]func(context.Context, *candidate, string) (*Release, error){}}
}

func image(base, current map[string]string) ImageState {
	return ImageState{Ref: "smith-runtime:v1", ImageID: "sha256:img", BaseID: "sha256:base", BaseVersions: base, CurrentVersions: current}
}

func TestCheckReportsEachComponentOnItsOwn(t *testing.T) {
	claude := &fakeSource{version: "2.1.310"}
	codex := &fakeSource{err: errors.New("GitHub is down")}
	herdr := &fakeSource{note: "Herdr 0.9.6 is younger than min_age 24h"}
	r := fakeRefresher(t, map[string]source{ClaudeCode: claude, CodexCLI: codex, Herdr: herdr})
	policies := []Policy{
		{Component: ClaudeCode, Floor: "2.1.296", Follow: true},
		{Component: CodexCLI, Floor: "0.153.4", Follow: true},
		{Component: Herdr, Floor: "0.9.5", Follow: true},
	}
	base := map[string]string{ClaudeCode: "2.1.296", CodexCLI: "0.153.4", Herdr: "0.9.5"}
	out := r.Check(context.Background(), policies, image(base, base), nil)
	want := []string{StateNewer, StateFailed, StateWaiting}
	for i, o := range out {
		if o.State != want[i] {
			t.Errorf("%s = %s (%s), want %s", o.Component, o.State, o.Detail, want[i])
		}
	}
	if o := out[0]; o.Release == nil || o.Target != "2.1.310" || !o.Changes() {
		t.Fatalf("claude outcome = %+v", o)
	}
	if o := out[1]; o.Target != "0.153.4" || o.Changes() || o.Missing {
		t.Fatalf("a failed source keeps the component where it is: %+v", o)
	}

	// A second check reuses the verified release in the cache, and a
	// tampered cache entry is fetched and verified again.
	out = r.Check(context.Background(), policies[:1], image(base, base), nil)
	if out[0].Release == nil || claude.fetches != 1 {
		t.Fatalf("second check = %+v, fetches %d", out[0], claude.fetches)
	}
	if err := os.WriteFile(out[0].Release.Binary, []byte("tampered"), 0o600); err != nil {
		t.Fatal(err)
	}
	r.Check(context.Background(), policies[:1], image(base, base), nil)
	if claude.fetches != 2 {
		t.Fatalf("a changed cached binary must be fetched again, fetches %d", claude.fetches)
	}
}

// TestCheckCarriesEarlierRefreshesForward covers the layer model: the
// refreshed image is always one layer on the full build, so a component
// refreshed earlier must come along when another one moves.
func TestCheckCarriesEarlierRefreshesForward(t *testing.T) {
	claude := &fakeSource{version: "2.1.304"}
	codex := &fakeSource{version: "0.164.0"}
	r := fakeRefresher(t, map[string]source{ClaudeCode: claude, CodexCLI: codex})
	policies := []Policy{{Component: ClaudeCode, Floor: "2.1.296", Follow: true}, {Component: CodexCLI, Floor: "0.153.4", Follow: true}}
	base := map[string]string{ClaudeCode: "2.1.296", CodexCLI: "0.153.4"}
	current := map[string]string{ClaudeCode: "2.1.304", CodexCLI: "0.153.4"}
	rel, err := writeRelease(ClaudeCode, "2.1.304", mkdir(t, releaseDir(r.CacheDir, ClaudeCode, "2.1.304")))
	if err != nil {
		t.Fatal(err)
	}
	if err := keepRelease(rel); err != nil {
		t.Fatal(err)
	}
	out := r.Check(context.Background(), policies, image(base, current), nil)
	if o := out[0]; o.State != StateCurrent || o.Changes() || o.Release == nil || claude.fetches != 0 {
		t.Fatalf("claude, already refreshed, must come from the cache: %+v (fetches %d)", o, claude.fetches)
	}
	if o := out[1]; o.State != StateNewer || o.Target != "0.164.0" || o.Release == nil {
		t.Fatalf("codex = %+v", o)
	}

	// Without the cached executable the build is blocked, not reverted.
	if err := os.RemoveAll(releaseDir(r.CacheDir, ClaudeCode, "2.1.304")); err != nil {
		t.Fatal(err)
	}
	claude.version = "2.1.304"
	claude.err = errors.New("downloads.claude.ai is down")
	out = r.Check(context.Background(), policies, image(base, current), nil)
	if o := out[0]; !o.Missing || o.Target != "2.1.304" {
		t.Fatalf("a refreshed component without its executable must block: %+v", o)
	}
	if b := Blocked(out); len(b) != 1 || !strings.Contains(b[0], "no longer in smithd's cache") {
		t.Fatalf("blocked = %v", b)
	}
}

func TestCheckFreezesBackToThePinAndHonoursARaisedPin(t *testing.T) {
	r := fakeRefresher(t, map[string]source{CodexCLI: &fakeSource{version: "0.163.0"}})
	r.pinned[CodexCLI] = &candidate{version: "0.160.0", verified: []string{"SHA-256 pinned in the image lock"}}
	pinFetches := 0
	r.lockFn[CodexCLI] = func(_ context.Context, c *candidate, dir string) (*Release, error) {
		pinFetches++
		return writeRelease(CodexCLI, c.version, dir)
	}
	base := map[string]string{CodexCLI: "0.153.4"}
	current := map[string]string{CodexCLI: "0.163.0"}

	// Frozen: back to the lock's pin, even below what the image has.
	out := r.Check(context.Background(), []Policy{{Component: CodexCLI, Floor: "0.160.0"}}, image(base, current), nil)
	if o := out[0]; o.State != StateFrozen || o.Target != "0.160.0" || o.Release == nil || pinFetches != 1 {
		t.Fatalf("frozen = %+v (pin fetches %d)", o, pinFetches)
	}
	// Following, with a pin above the full build: never below the pin.
	r.sources[CodexCLI] = &fakeSource{note: "nothing newer"}
	out = r.Check(context.Background(), []Policy{{Component: CodexCLI, Floor: "0.160.0", Follow: true}}, image(base, base), nil)
	if o := out[0]; o.Target != "0.160.0" || o.State != StateNewer || o.Release == nil {
		t.Fatalf("raised pin = %+v", o)
	}
}

func mkdir(t *testing.T, dir string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestExecutablesResolvesEveryTargetForTheToolsGeneration(t *testing.T) {
	claude := &fakeSource{version: "2.1.310"}
	r := fakeRefresher(t, map[string]source{ClaudeCode: claude, CodexCLI: &fakeSource{}, Herdr: &fakeSource{}})
	// Codex stays on the lock's pin, which the refresher can fetch; Herdr
	// stays on a version that is neither cached nor pinned.
	r.pinned[CodexCLI] = &candidate{version: "0.164.0"}
	r.lockFn[CodexCLI] = func(_ context.Context, c *candidate, dir string) (*Release, error) {
		return writeRelease(CodexCLI, c.version, dir)
	}
	policies := []Policy{
		{Component: ClaudeCode, Floor: "2.1.296", Follow: true},
		{Component: CodexCLI, Floor: "0.164.0", Follow: true},
		{Component: Herdr, Floor: "0.9.5", Follow: true},
	}
	outcomes := r.Check(context.Background(), policies, image(map[string]string{ClaudeCode: "2.1.296", CodexCLI: "0.164.0", Herdr: "0.9.5"}, nil), nil)
	rels, err := r.Executables(context.Background(), policies, outcomes, nil)
	if err == nil || !strings.Contains(err.Error(), "herdr 0.9.5") {
		t.Fatalf("herdr without a source of its executable must be reported: %v", err)
	}
	if rels[ClaudeCode] == nil || rels[ClaudeCode].Version != "2.1.310" || rels[CodexCLI] == nil || rels[CodexCLI].Version != "0.164.0" || rels[Herdr] != nil {
		t.Fatalf("releases = %+v", rels)
	}
	if _, err := os.Stat(rels[CodexCLI].Binary); err != nil {
		t.Fatalf("the pinned codex executable is on disk: %v", err)
	}
	// With Herdr cached, everything resolves.
	if _, err := writeRelease(Herdr, "0.9.5", mustMkdir(t, releaseDir(r.CacheDir, Herdr, "0.9.5"))); err != nil {
		t.Fatal(err)
	}
	if rel, err := writeReleaseAndKeep(t, r.CacheDir, Herdr, "0.9.5"); err != nil || rel == nil {
		t.Fatal(err)
	}
	rels, err = r.Executables(context.Background(), policies, outcomes, nil)
	if err != nil || len(rels) != 3 {
		t.Fatalf("all resolved = %v, %v", rels, err)
	}
}

func mustMkdir(t *testing.T, dir string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatal(err)
	}
	return dir
}

// writeReleaseAndKeep puts a release into the cache the way a fetch does,
// with its record, so that cachedRelease finds it.
func writeReleaseAndKeep(t *testing.T, cacheDir, component, version string) (*Release, error) {
	t.Helper()
	dir := mustMkdir(t, releaseDir(cacheDir, component, version))
	rel, err := writeRelease(component, version, dir)
	if err != nil {
		return nil, err
	}
	return rel, keepRelease(rel)
}
