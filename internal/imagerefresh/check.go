package imagerefresh

import (
	"context"
	"os"
	"path"
	"strings"
	"time"

	"github.com/darkodemic/smith/internal/imagelock"
	"github.com/darkodemic/smith/internal/ops"
)

// Outcome states, relative to the image sandboxes get now.
const (
	// StateCurrent: the image already has the newest acceptable release.
	StateCurrent = "current"
	// StateNewer: a newer release is verified and in the cache.
	StateNewer = "newer"
	// StateWaiting: nothing newer qualifies yet (min_age, or the channel
	// offers nothing above the current version).
	StateWaiting = "waiting"
	// StateFrozen: the policy keeps the component on the lock's pin.
	StateFrozen = "frozen"
	// StateFailed: the source could not be read or a check failed; the
	// component stays at the version the image has.
	StateFailed = "failed"
)

// Outcome is what a check decided for one component.
type Outcome struct {
	Component string `json:"component"`
	Floor     string `json:"floor"`
	// Base is the version in the last full build, Current the one in the
	// image sandboxes get now, and Target the one a refreshed image has.
	Base    string `json:"base"`
	Current string `json:"current"`
	Target  string `json:"target"`
	// Release is the verified executable of Target, set whenever Target
	// differs from Base: a refreshed image is built on the full build and
	// carries every component that moved away from it.
	Release *Release `json:"release,omitempty"`
	// Missing is set when Target differs from Base but its executable is
	// not at hand, which blocks a build rather than silently reverting the
	// component to the base's version.
	Missing bool   `json:"missing,omitempty"`
	State   string `json:"state"`
	// Absent is set when the full build does not carry the component at
	// all (it was built before Smith's image had it). A refresh never adds
	// a component to an image: the outcome has no target, and the next full
	// build brings it.
	Absent bool `json:"absent,omitempty"`
	// Detail explains a waiting, frozen or failed component, or a newer
	// release held back by min_age.
	Detail string `json:"detail,omitempty"`
}

// Changes reports whether a refreshed image would differ from the current
// one in this component.
func (o Outcome) Changes() bool { return o.Target != o.Current }

// source resolves one component: pick finds the newest acceptable upstream
// release without downloading it, fetch downloads and verifies it.
type source interface {
	pick(ctx context.Context, p Policy, now time.Time) (*candidate, string, error)
	fetch(ctx context.Context, p Policy, c *candidate, dir string) (*Release, error)
}

// Refresher resolves and verifies releases for the image's components.
type Refresher struct {
	Fetcher  *Fetcher
	CacheDir string
	Now      func() time.Time
	sources  map[string]source
	// pinned fetches the lock's own pin, for a component that must go back
	// to it or up to it.
	pinned map[string]*candidate
	lockFn map[string]func(ctx context.Context, c *candidate, dir string) (*Release, error)
}

// NewRefresher builds a refresher for the image the lock describes. Only
// linux/amd64 images have every component's asset today.
func NewRefresher(lock *imagelock.Lock, f *Fetcher, cacheDir string, trusted TrustedRootFunc) (*Refresher, error) {
	if lock.Image.Platform != "" && lock.Image.Platform != "linux/amd64" {
		return nil, ops.Newf(ops.CategoryPrecondition, "the image refresh supports linux/amd64 images, the lock says %s", lock.Image.Platform)
	}
	claude, err := newClaudeSource(f, "linux-x64")
	if err != nil {
		return nil, err
	}
	herdr := &herdrSource{f: f, assetKey: "linux-x86_64"}
	herdrCore := &herdrCoreSource{f: f, assetKey: "linux-x86_64", member: herdrCoreBinary}
	if m := lock.Components[HerdrCore].BinaryInArchive; m != "" {
		herdrCore.member = m
	}
	r := &Refresher{Fetcher: f, CacheDir: cacheDir, Now: time.Now,
		sources: map[string]source{ClaudeCode: claude, Herdr: herdr, HerdrCore: herdrCore},
		pinned:  map[string]*candidate{}, lockFn: map[string]func(context.Context, *candidate, string) (*Release, error){}}
	// The lock's pin needs no signature: its SHA-256 was checked when it
	// was pinned and ships with Smith.
	if c, ok := lock.Components[ClaudeCode]; ok && c.URL != "" {
		r.pinned[ClaudeCode] = &candidate{version: c.Version, url: c.URL, sha256: c.SHA256}
		r.lockFn[ClaudeCode] = func(ctx context.Context, c *candidate, dir string) (*Release, error) {
			return claude.fetch(ctx, Policy{}, c, dir)
		}
	}
	if c, ok := lock.Components[Herdr]; ok {
		if a, ok := c.HostAsset(); ok {
			r.pinned[Herdr] = &candidate{version: c.Version, url: a.URL, sha256: a.SHA256, protocol: c.Protocol, generation: c.EndpointGeneration}
			r.lockFn[Herdr] = func(ctx context.Context, c *candidate, dir string) (*Release, error) {
				return herdr.fetch(ctx, Policy{}, c, dir)
			}
		}
	}
	if c, ok := lock.Components[HerdrCore]; ok {
		if a, ok := c.Assets["linux-x86_64"]; ok {
			r.pinned[HerdrCore] = &candidate{version: c.Version, url: a.URL, sha256: a.SHA256, generation: c.Generation}
			r.lockFn[HerdrCore] = func(ctx context.Context, c *candidate, dir string) (*Release, error) {
				return herdrCore.fetch(ctx, Policy{}, c, dir)
			}
		}
	}
	if c, ok := lock.Components[CodexCLI]; ok && c.URL != "" && c.BinaryInArchive != "" {
		codex := &codexSource{f: f, asset: path.Base(c.URL), member: c.BinaryInArchive, trusted: trusted}
		pinned := &candidate{version: c.Version, url: c.URL, sha256: c.SHA256}
		for name, cp := range c.Companions {
			if codex.companions == nil {
				codex.companions = map[string]string{}
				pinned.companions = map[string]companionCandidate{}
			}
			codex.companions[name] = cp.BinaryInArchive
			pinned.companions[name] = companionCandidate{url: cp.URL, sha256: cp.SHA256, member: cp.BinaryInArchive}
		}
		r.sources[CodexCLI] = codex
		r.pinned[CodexCLI] = pinned
		r.lockFn[CodexCLI] = codex.fetchPinned
	}
	for name, c := range r.pinned {
		c.verified = []string{"SHA-256 pinned in the image lock"}
		if c.version == "" || c.version == imagelock.PinRequired || len(c.sha256) != 64 {
			delete(r.pinned, name)
		}
	}
	return r, nil
}

// addedLater are the components Smith's image did not always have: a full
// build made before them has no label for them, which the refresh reads as
// "not in this image" rather than as "at the lock's pin" (herdr-core came
// with ADR-0038).
var addedLater = map[string]bool{HerdrCore: true}

// Check decides every component's target against the image as it is now
// (ADR-0027 D3). A component never moves below what the image has, except
// back to the lock's pin when the policy freezes it, and never below the
// pin. Every component whose target differs from the full build gets its
// verified executable from the cache, its source or the lock, because a
// refreshed image is always one layer on the full build. One component's
// failure never stops the others.
func (r *Refresher) Check(ctx context.Context, policies []Policy, img ImageState, progress func(string)) []Outcome {
	if progress == nil {
		progress = func(string) {}
	}
	now := r.Now()
	out := make([]Outcome, 0, len(policies))
	for _, p := range policies {
		o := Outcome{Component: p.Component, Floor: p.Floor, Base: img.BaseVersions[p.Component], Current: img.CurrentVersions[p.Component]}
		if o.Base == "" && addedLater[p.Component] && len(img.BaseVersions) > 0 {
			o.Absent, o.Current, o.State = true, "", StateFailed
			o.Detail = "the full build under the image was made before Smith's image carried " + p.Component + "; `smith install` builds the full image again"
			out = append(out, o)
			continue
		}
		if o.Base == "" {
			o.Base = p.Floor
		}
		if o.Current == "" {
			o.Current = o.Base
		}
		r.checkOne(ctx, p, now, &o, progress)
		out = append(out, o)
	}
	return out
}

func (r *Refresher) checkOne(ctx context.Context, p Policy, now time.Time, o *Outcome, progress func(string)) {
	var cand *candidate
	o.Target = o.Current
	switch {
	case !p.Follow:
		o.State, o.Target = StateFrozen, p.Floor
		o.Detail = "stays on the lock's pin " + p.Floor
	default:
		src, ok := r.sources[p.Component]
		if !ok {
			o.State, o.Detail = StateFailed, "no source for "+p.Component
			break
		}
		progress("checking " + p.Component)
		c, note, err := src.pick(ctx, p, now)
		switch {
		case err != nil:
			o.State, o.Detail = StateFailed, err.Error()
		case c != nil && newer(c.version, o.Current):
			o.State, o.Target, o.Detail, cand = StateNewer, c.version, note, c
		case c == nil && note != "":
			o.State, o.Detail = StateWaiting, note
		default:
			o.State, o.Detail = StateCurrent, note
		}
	}
	// The lock's pin is the floor even for an image built before the pin
	// moved up.
	if newer(p.Floor, o.Target) {
		o.Target, cand = p.Floor, nil
		if o.State != StateFrozen {
			o.State = StateNewer
		}
	}
	if o.Target == o.Base {
		return
	}
	rel, err := r.release(ctx, p, o.Target, cand, progress)
	if err != nil {
		o.Missing = true
		if o.State != StateFailed {
			o.State, o.Detail = StateFailed, err.Error()
		} else {
			o.Detail += "; " + err.Error()
		}
		return
	}
	o.Release = rel
}

// release returns the verified executable of version: from the cache, from
// the candidate the source just picked, or from the lock when version is
// the lock's pin.
func (r *Refresher) release(ctx context.Context, p Policy, version string, cand *candidate, progress func(string)) (*Release, error) {
	if rel, ok := cachedRelease(r.CacheDir, p.Component, version); ok {
		return rel, nil
	}
	var fetch func(context.Context, *candidate, string) (*Release, error)
	switch {
	case cand != nil && cand.version == version:
		src := r.sources[p.Component]
		fetch = func(ctx context.Context, c *candidate, dir string) (*Release, error) {
			return src.fetch(ctx, p, c, dir)
		}
	case r.pinned[p.Component] != nil && r.pinned[p.Component].version == version:
		cand, fetch = r.pinned[p.Component], r.lockFn[p.Component]
	default:
		return nil, ops.Newf(ops.CategoryPrecondition, "the verified %s %s the image has is no longer in smithd's cache", p.Component, version).
			WithRemediation("`smith install` rebuilds the full image; a refresh after it starts from there")
	}
	progress("downloading and verifying " + p.Component + " " + version)
	dir := releaseDir(r.CacheDir, p.Component, version)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return nil, ops.Wrap(ops.CategoryBackend, err, "cannot create "+dir)
	}
	rel, err := fetch(ctx, cand, dir)
	if err == nil {
		err = keepRelease(rel)
	}
	if err != nil {
		_ = os.RemoveAll(dir)
		return nil, err
	}
	return rel, nil
}

// Executables returns the verified executable of every outcome's target:
// the release Check fetched for a component that moved away from the full
// build, or, for one that did not, the target from the cache or the lock's
// pin. The VM backend's tools generation needs all of them, since a guest
// has no full build to fall back on (ADR-0037 D7). A component whose
// target is at hand nowhere is reported in the error and left out.
func (r *Refresher) Executables(ctx context.Context, policies []Policy, outcomes []Outcome, progress func(string)) (map[string]*Release, error) {
	if progress == nil {
		progress = func(string) {}
	}
	byName := map[string]Policy{}
	for _, p := range policies {
		byName[p.Component] = p
	}
	out := map[string]*Release{}
	var missing []string
	for _, o := range outcomes {
		if o.Release != nil {
			out[o.Component] = o.Release
			continue
		}
		if o.Absent {
			continue
		}
		p, ok := byName[o.Component]
		if !ok || o.Target == "" {
			missing = append(missing, o.Component+": no target")
			continue
		}
		rel, err := r.release(ctx, p, o.Target, nil, progress)
		if err != nil {
			missing = append(missing, o.Component+" "+o.Target+": "+err.Error())
			continue
		}
		out[o.Component] = rel
	}
	if len(missing) > 0 {
		return out, ops.New(ops.CategoryPrecondition, "executables not at hand: "+strings.Join(missing, "; "))
	}
	return out, nil
}

// Blocked lists the components whose target cannot be built, in words.
func Blocked(outcomes []Outcome) []string {
	var out []string
	for _, o := range outcomes {
		if o.Missing {
			out = append(out, o.Component+" "+o.Target+": "+o.Detail)
		}
	}
	return out
}

// AnyChange reports whether a refreshed image would differ from the current
// one.
func AnyChange(outcomes []Outcome) bool {
	for _, o := range outcomes {
		if o.Changes() {
			return true
		}
	}
	return false
}

// summary names the changes for logs and messages.
func summary(outcomes []Outcome) string {
	var parts []string
	for _, o := range outcomes {
		if o.Changes() {
			parts = append(parts, o.Component+" "+o.Current+" -> "+o.Target)
		}
	}
	return strings.Join(parts, ", ")
}
