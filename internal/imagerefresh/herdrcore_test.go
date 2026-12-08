package imagerefresh

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/darkodemic/smith/internal/imagelock"
)

type herdrCoreFake struct {
	version    string
	generation int
	// modified is the Last-Modified time of the release's own manifest;
	// zero serves no such header.
	modified time.Time
	binary   []byte
	// ownSHA256 overrides the checksum in the release's own manifest, for
	// a disagreement with latest.json.
	ownSHA256 string
}

// serveModified answers GET rawURL with body and a Last-Modified header.
func (u *upstream) serveModified(rawURL string, body []byte, modified time.Time) {
	p, err := url.Parse(rawURL)
	if err != nil {
		u.t.Fatal(err)
	}
	u.routes[p.Host+p.RequestURI()] = func(w http.ResponseWriter, _ *http.Request) {
		if !modified.IsZero() {
			w.Header().Set("Last-Modified", modified.UTC().Format(http.TimeFormat))
		}
		_, _ = w.Write(body)
	}
}

// serveHerdrCore serves the release service of herdr-core with r as its
// newest release: latest.json, the release's own manifest and its archive.
func serveHerdrCore(t *testing.T, u *upstream, r herdrCoreFake) {
	t.Helper()
	archive := tarGz(t, "herdr-core", r.binary)
	archiveURL := herdrCoreReleases + "/" + r.version + "/herdr-core-linux-x86_64.tar.gz"
	manifest := func(sum string) []byte {
		body, _ := json.Marshal(herdrCoreManifest{Version: r.version, Generation: r.generation,
			Targets: map[string]herdrCoreTarget{"linux-x86_64": {URL: archiveURL, SHA256: sum}}})
		return body
	}
	own := r.ownSHA256
	if own == "" {
		own = sha256Hex(archive)
	}
	u.serve(herdrCoreReleases+"/latest.json", manifest(sha256Hex(archive)))
	u.serveModified(herdrCoreReleases+"/"+r.version+"/manifest.json", manifest(own), r.modified)
	u.serve(archiveURL, archive)
}

func herdrCorePolicy(minAge time.Duration) Policy {
	return Policy{Component: HerdrCore, Floor: "0.1.21", Follow: true, MinAge: minAge, Generation: 1}
}

func TestHerdrCoreTakesTheLatestReleaseOfItsGeneration(t *testing.T) {
	now := time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)
	u := newUpstream(t)
	serveHerdrCore(t, u, herdrCoreFake{version: "0.1.22", generation: 1, modified: now.Add(-48 * time.Hour), binary: []byte("hc 0.1.22")})
	src := &herdrCoreSource{f: u.fetcher(), assetKey: "linux-x86_64", member: "herdr-core"}
	p := herdrCorePolicy(24 * time.Hour)
	c, note, err := src.pick(context.Background(), p, now)
	if err != nil || c == nil || c.version != "0.1.22" || c.generation != 1 || !c.publishedAt.Equal(now.Add(-48*time.Hour)) {
		t.Fatalf("pick = %+v %q %v", c, note, err)
	}
	dir := t.TempDir()
	rel, err := src.fetch(context.Background(), p, c, dir)
	if err != nil {
		t.Fatal(err)
	}
	if rel.Component != HerdrCore || rel.Version != "0.1.22" || rel.Generation != 1 || rel.BinarySHA256 != sha256Hex([]byte("hc 0.1.22")) ||
		rel.SHA256 == rel.BinarySHA256 || !strings.HasSuffix(rel.Binary, "/herdr-core") {
		t.Fatalf("fetch = %+v", rel)
	}
	if got, err := fileSHA256(rel.Binary); err != nil || got != rel.BinarySHA256 {
		t.Fatalf("the extracted executable = %s %v", got, err)
	}
}

func TestHerdrCoreWaits(t *testing.T) {
	now := time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)
	cases := map[string]struct {
		release herdrCoreFake
		note    string
	}{
		"younger than min_age": {herdrCoreFake{version: "0.1.22", generation: 1, modified: now.Add(-time.Hour)}, "younger than min_age"},
		"another generation":   {herdrCoreFake{version: "0.1.22", generation: 2, modified: now.Add(-48 * time.Hour)}, "protocol generation 2"},
		"another major":        {herdrCoreFake{version: "1.0.0", generation: 1, modified: now.Add(-48 * time.Hour)}, "no herdr-core release at or above the pin"},
		"below the pin":        {herdrCoreFake{version: "0.1.20", generation: 1, modified: now.Add(-48 * time.Hour)}, "no herdr-core release at or above the pin"},
		"a preview":            {herdrCoreFake{version: "0.2.0-rc.1", generation: 1, modified: now.Add(-48 * time.Hour)}, "no herdr-core release at or above the pin"},
	}
	for name, tc := range cases {
		u := newUpstream(t)
		tc.release.binary = []byte("hc")
		serveHerdrCore(t, u, tc.release)
		src := &herdrCoreSource{f: u.fetcher(), assetKey: "linux-x86_64", member: "herdr-core"}
		c, note, err := src.pick(context.Background(), herdrCorePolicy(24*time.Hour), now)
		if err != nil || c != nil || !strings.Contains(note, tc.note) {
			t.Errorf("%s: pick = %+v %q %v", name, c, note, err)
		}
	}
}

func TestHerdrCoreRefusesWhatItCannotCheck(t *testing.T) {
	now := time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)
	pick := func(r herdrCoreFake, minAge time.Duration) (*candidate, error) {
		u := newUpstream(t)
		r.binary = []byte("hc")
		serveHerdrCore(t, u, r)
		src := &herdrCoreSource{f: u.fetcher(), assetKey: "linux-x86_64", member: "herdr-core"}
		c, _, err := src.pick(context.Background(), herdrCorePolicy(minAge), now)
		return c, err
	}
	disagree := herdrCoreFake{version: "0.1.22", generation: 1, modified: now.Add(-48 * time.Hour), ownSHA256: strings.Repeat("a", 64)}
	if _, err := pick(disagree, 24*time.Hour); err == nil || !strings.Contains(err.Error(), "disagree") {
		t.Fatalf("a latest.json the release's own manifest disagrees with must be refused: %v", err)
	}
	undated := herdrCoreFake{version: "0.1.22", generation: 1}
	if _, err := pick(undated, 24*time.Hour); err == nil || !strings.Contains(err.Error(), "names no date") {
		t.Fatalf("a release without a date cannot pass min_age: %v", err)
	}
	if c, err := pick(undated, 0); err != nil || c == nil {
		t.Fatalf("without min_age the date is not needed: %+v %v", c, err)
	}
}

// TestHerdrCoreArchiveStaysOnTheReleaseService pins that an archive URL
// outside the release's own directory is refused before anything is
// downloaded.
func TestHerdrCoreArchiveStaysOnTheReleaseService(t *testing.T) {
	now := time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)
	u := newUpstream(t)
	body, _ := json.Marshal(herdrCoreManifest{Version: "0.1.22", Generation: 1, Targets: map[string]herdrCoreTarget{
		"linux-x86_64": {URL: "https://github.com/someone/else/herdr-core.tar.gz", SHA256: strings.Repeat("b", 64)}}})
	u.serve(herdrCoreReleases+"/latest.json", body)
	src := &herdrCoreSource{f: u.fetcher(), assetKey: "linux-x86_64", member: "herdr-core"}
	if _, _, err := src.pick(context.Background(), herdrCorePolicy(0), now); err == nil || !strings.Contains(err.Error(), "has no linux-x86_64 archive") {
		t.Fatalf("an archive outside the release's directory must be refused: %v", err)
	}
}

// herdrCoreSmokeOutput is what herdrCoreSmoke prints, cut down from the
// real output of herdr-core 0.1.21.
func herdrCoreSmokeOutput(version string) string {
	return "== herdr-core\nhc " + version + "\n== hc\nhc " + version + "\n" +
		"== herdr-core help\n  run <cmd|template> [task]\n  ls\n  get <t>\n  attach [t]\n  kill <t>\n  rm <t>\n  server start|stop|status|restart\n  connect\n" +
		"== herdr-core run help\n      --json\n      --name <NAME>\n      --cwd <CWD>\n      --label <K=V>\n      --no-parent\n      --bg\n" +
		"== herdr-core server help\n  start\n  stop\n  status\n  restart\n"
}

func TestApplyRefreshesHerdrCoreAndSmokesIt(t *testing.T) {
	cache := t.TempDir()
	core, _ := writeRelease(HerdrCore, "0.1.22", mkdir(t, releaseDir(cache, HerdrCore, "0.1.22")))
	st := ImageState{Ref: "smith-runtime:v1", ImageID: "sha256:img", BaseID: "sha256:base"}
	outcomes := []Outcome{
		{Component: ClaudeCode, Base: "2.1.304", Current: "2.1.304", Target: "2.1.304"},
		{Component: CodexCLI, Base: "0.163.0", Current: "0.163.0", Target: "0.163.0"},
		{Component: Herdr, Base: "0.9.5", Current: "0.9.5", Target: "0.9.5"},
		{Component: HerdrCore, Base: "0.1.21", Current: "0.1.21", Target: "0.1.22", Release: core},
	}
	now := time.Date(2026, 11, 22, 3, 0, 0, 0, time.UTC)

	f := newFakeImages()
	f.smokeOut = smokeOutput("2.1.304", "0.163.0") + herdrCoreSmokeOutput("0.1.22")
	res, err := Apply(context.Background(), f, st, outcomes, now, nil)
	if err != nil || !res.Built {
		t.Fatalf("apply = %+v %v", res, err)
	}
	// The image's `hc` is a link to herdr-core, so one file moves both.
	if len(f.files) != 1 || f.files["/usr/local/bin/herdr-core"] != "herdr-core 0.1.22" {
		t.Fatalf("the layer = %v", f.files)
	}
	if f.commitLabels["smith.component.herdr-core"] != "0.1.22" {
		t.Fatalf("labels = %v", f.commitLabels)
	}
	if len(f.smokeArgv) != 3 || !strings.Contains(f.smokeArgv[2], "/usr/local/bin/hc --version") || !strings.Contains(f.smokeArgv[2], "herdr-core run --help") {
		t.Fatalf("the smoke test must look at herdr-core: %v", f.smokeArgv)
	}

	// The old herdr-core behind either name, or a command the adapter
	// calls gone from the help, keeps the image where it was.
	for name, out := range map[string]string{
		"old version":  smokeOutput("2.1.304", "0.163.0") + herdrCoreSmokeOutput("0.1.21"),
		"broken link":  smokeOutput("2.1.304", "0.163.0") + strings.Replace(herdrCoreSmokeOutput("0.1.22"), "== hc\nhc 0.1.22\n", "== hc\n", 1),
		"missing flag": smokeOutput("2.1.304", "0.163.0") + strings.Replace(herdrCoreSmokeOutput("0.1.22"), "--no-parent", "", 1),
		"no sections":  smokeOutput("2.1.304", "0.163.0"),
	} {
		f = newFakeImages()
		f.smokeOut = out
		if _, err := Apply(context.Background(), f, st, outcomes, now, nil); err == nil {
			t.Errorf("%s: the smoke test must fail", name)
		}
		if _, moved := f.tags["smith-runtime:v1"]; moved {
			t.Errorf("%s: the tag moved", name)
		}
	}
}

// TestRefreshLeavesOutHerdrCoreOnAFullBuildWithoutIt covers a full build
// made before the image carried herdr-core: the refresh says so, moves the
// other components, never adds herdr-core as a layer and does not look for
// it in the smoke test.
func TestRefreshLeavesOutHerdrCoreOnAFullBuildWithoutIt(t *testing.T) {
	claude := &fakeSource{version: "2.1.310"}
	core := &fakeSource{version: "0.1.22"}
	r := fakeRefresher(t, map[string]source{ClaudeCode: claude, HerdrCore: core})
	policies := []Policy{
		{Component: ClaudeCode, Floor: "2.1.296", Follow: true},
		{Component: HerdrCore, Floor: "0.1.21", Follow: true, Generation: 1},
	}
	base := map[string]string{ClaudeCode: "2.1.296", CodexCLI: "0.163.0", Herdr: "0.9.5"}
	outcomes := r.Check(context.Background(), policies, image(base, base), nil)
	o := outcomes[1]
	if !o.Absent || o.State != StateFailed || o.Target != "" || o.Changes() || o.Missing || o.Release != nil || !strings.Contains(o.Detail, "smith install") {
		t.Fatalf("herdr-core on a full build without it = %+v", o)
	}
	if core.fetches != 0 {
		t.Fatal("nothing is downloaded for a component the image cannot take")
	}
	rels, err := r.Executables(context.Background(), policies, outcomes, nil)
	if err != nil || len(rels) != 1 || rels[ClaudeCode] == nil {
		t.Fatalf("executables = %v %v", rels, err)
	}

	f := newFakeImages()
	f.smokeOut = smokeOutput("2.1.310", "0.163.0")
	st := ImageState{Ref: "smith-runtime:v1", ImageID: "sha256:img", BaseID: "sha256:base"}
	res, err := Apply(context.Background(), f, st, outcomes, time.Now(), nil)
	if err != nil || !res.Built {
		t.Fatalf("apply = %+v %v", res, err)
	}
	if _, labelled := f.commitLabels["smith.component.herdr-core"]; labelled || len(f.files) != 1 {
		t.Fatalf("herdr-core must stay out of the layer and the labels: %v %v", f.files, f.commitLabels)
	}
	if strings.Contains(f.smokeArgv[2], "herdr-core") {
		t.Fatal("the smoke test must not look for herdr-core in an image without it")
	}

	// A full build that has it is refreshed as usual.
	base[HerdrCore] = "0.1.21"
	outcomes = r.Check(context.Background(), policies, image(base, base), nil)
	if o := outcomes[1]; o.Absent || o.State != StateNewer || o.Target != "0.1.22" || o.Release == nil {
		t.Fatalf("herdr-core on a full build with it = %+v", o)
	}
}

func TestResolvedLockRecordsARefreshedHerdrCore(t *testing.T) {
	lock := parseLock(t, testLock)
	rel := &Release{Component: HerdrCore, Version: "0.1.22", URL: herdrCoreReleases + "/0.1.22/herdr-core-linux-x86_64.tar.gz",
		SHA256: strings.Repeat("c", 64), Verified: "checked", Generation: 1}
	data, err := ResolvedLock(lock, []Outcome{{Component: HerdrCore, Target: "0.1.22", Release: rel}}, "sha256:new", time.Date(2026, 11, 22, 3, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	resolved := parseLock(t, string(data))
	c := resolved.Components[HerdrCore]
	asset, ok := c.HostAsset()
	if c.Version != "0.1.22" || c.Generation != 1 || !ok || asset.URL != rel.URL || asset.SHA256 != rel.SHA256 || c.PinnedOn != "2026-11-22" {
		t.Fatalf("resolved herdr-core = %+v", c)
	}
}

// TestRepositoryLockPinsHerdrCoreForTheRefresh pins that the refresher can
// go back to the lock's own herdr-core: the archive of the image's platform
// and the executable's name inside it.
func TestRepositoryLockPinsHerdrCoreForTheRefresh(t *testing.T) {
	lock, err := imagelock.Load("../../images/versions.lock.yaml")
	if err != nil {
		t.Fatal(err)
	}
	r, err := NewRefresher(lock, newUpstream(t).fetcher(), t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	comp := lock.Components[HerdrCore]
	pin := r.pinned[HerdrCore]
	if pin == nil || pin.version != comp.Version || pin.generation != comp.Generation || pin.url != comp.Assets["linux-x86_64"].URL || r.lockFn[HerdrCore] == nil {
		t.Fatalf("pinned herdr-core = %+v", pin)
	}
	src, ok := r.sources[HerdrCore].(*herdrCoreSource)
	if !ok || src.member != comp.BinaryInArchive || src.assetKey != "linux-x86_64" {
		t.Fatalf("herdr-core source = %+v", r.sources[HerdrCore])
	}
}
