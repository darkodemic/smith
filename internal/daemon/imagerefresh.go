package daemon

import (
	"context"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/darkodemic/smith/internal/atomicfile"
	"github.com/darkodemic/smith/internal/backend"
	"github.com/darkodemic/smith/internal/backend/qemu"
	"github.com/darkodemic/smith/internal/config"
	"github.com/darkodemic/smith/internal/controlapi"
	"github.com/darkodemic/smith/internal/imagelock"
	"github.com/darkodemic/smith/internal/imagerefresh"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/sandbox"
	"github.com/darkodemic/smith/internal/toolsgen"
)

// imageRefresh is smithd's image refresh (ADR-0027 D3): one at a time,
// through its own egress token, with verified releases cached under the
// state directory.
type imageRefresh struct {
	mu      sync.Mutex
	fetcher *imagerefresh.Fetcher
	trusted imagerefresh.TrustedRootFunc
}

// imagesDir holds the refresh's cache and Sigstore's TUF metadata.
func (d *Daemon) imagesDir() string {
	return filepath.Join(d.cfg.Runtime.StateDir, "images")
}

// refresher returns the daemon's image refresh, publishing its egress token
// the first time. smithd's account reaches the network only through
// smith-egress, so a daemon without it cannot refresh.
func (d *Daemon) refresher() (*imageRefresh, error) {
	d.refreshOnce.Do(func() {
		if d.egress == nil {
			d.refreshErr = ops.New(ops.CategoryPrecondition, "the image refresh goes through smith-egress, and this daemon runs without the sandbox proxy").
				WithRemediation("run the refresh on a host set up with `smith install`")
			return
		}
		proxy, err := d.egress.PrepareImageRefresh()
		if err != nil {
			d.refreshErr = err
			return
		}
		f := imagerefresh.NewFetcher(proxy)
		d.refresh = &imageRefresh{fetcher: f, trusted: imagerefresh.TUFTrustedRoot(filepath.Join(d.imagesDir(), "tuf"), f.Client())}
	})
	return d.refresh, d.refreshErr
}

// refreshStatePath is the refresh's memory between runs.
func (d *Daemon) refreshStatePath() string {
	return filepath.Join(d.imagesDir(), "refresh-state.json")
}

// refreshImage resolves and verifies the image's components and, unless
// p.Check, builds the refreshed image and moves the configured tag to it
// (ADR-0027 D3). A refresh that may build the image is recorded in the
// state file, whatever its outcome; trigger says who started it. With
// p.ToolsOnly it builds the VM backend's tools generation and nothing
// else: the image, its tag and the record stay as they are.
func (d *Daemon) refreshImage(ctx context.Context, p controlapi.ImageRefreshParams, trigger string, progress func(string)) (res controlapi.ImageRefreshResult, err error) {
	if progress == nil {
		progress = func(string) {}
	}
	check, toolsOnly := p.Check, p.ToolsOnly && !p.Check
	if toolsOnly && !d.cfg.Backends.QEMU.Enabled {
		return res, ops.New(ops.CategoryPrecondition, "the VM backend is off, so there is no tools generation to build").
			WithRemediation("set backends.qemu.enabled in the configuration, run `smith install`, then try again")
	}
	ref := d.cfg.SandboxDefaults.Image
	res.Ref = ref
	images, ok := d.images.(backend.ImageRefresher)
	if !ok {
		return res, ops.New(ops.CategoryUnsupported, "this backend cannot refresh images")
	}
	r, err := d.refresher()
	if err != nil {
		return res, err
	}
	if !r.mu.TryLock() {
		return res, ops.New(ops.CategoryConflict, "an image refresh is already running")
	}
	defer r.mu.Unlock()
	if !check && !toolsOnly {
		defer func() { d.recordRefresh(trigger, res, err) }()
	}
	lock, err := imagelock.Load(d.cfg.Runtime.ImageLock)
	if err != nil {
		return res, err
	}
	policies, err := imagerefresh.Policies(lock, d.cfg.ImageRefresh)
	if err != nil {
		return res, err
	}
	refresher, err := imagerefresh.NewRefresher(lock, r.fetcher, filepath.Join(d.imagesDir(), "cache"), r.trusted)
	if err != nil {
		return res, err
	}
	st, err := imagerefresh.ReadImageState(ctx, images, ref)
	if err != nil {
		return res, err
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Minute)
	defer cancel()
	outcomes := refresher.Check(ctx, policies, st, progress)
	for _, o := range outcomes {
		c := controlapi.ImageRefreshComponent{Component: o.Component, Floor: o.Floor, Current: o.Current, Target: o.Target, State: o.State, Detail: o.Detail}
		if o.Release != nil {
			published := o.Release.PublishedAt
			c.Version, c.Verified = o.Release.Version, o.Release.Verified
			if !published.IsZero() {
				c.PublishedAt = &published
			}
		}
		if o.State == imagerefresh.StateFailed {
			d.logger.Warn("image refresh", "component", o.Component, "error", o.Detail)
		}
		res.Components = append(res.Components, c)
	}
	if check {
		return res, nil
	}
	now := time.Now()
	if toolsOnly {
		res.Tools = d.refreshTools(ctx, refresher, policies, outcomes, now, progress)
		return res, nil
	}
	built, err := imagerefresh.Apply(ctx, images, st, outcomes, now, progress)
	if err != nil {
		d.logger.Warn("image refresh", "ref", ref, "error", err.Error())
		return res, err
	}
	res.Built, res.ImageID = built.Built, built.ImageID
	if built.Built {
		if data, err := imagerefresh.ResolvedLock(lock, outcomes, built.ImageID, now); err == nil {
			if err := atomicfile.Write(filepath.Join(d.imagesDir(), "resolved.lock.yaml"), data, 0o640); err != nil {
				d.logger.Warn("image refresh", "error", "cannot write the resolved lock: "+err.Error())
			}
		}
		d.logger.Info("image refreshed", "ref", ref, "image", built.ImageID, "base", st.BaseID, "trigger", trigger)
	}
	if d.cfg.Backends.QEMU.Enabled {
		// The VM backend's tools generation follows the same resolution
		// (ADR-0037 D7): every component's verified executable, into a
		// generation under <state>/tools, current moved atomically. It is
		// independent of the container build: a failure here is reported
		// in the result and does not fail the refresh.
		res.Tools = d.refreshTools(ctx, refresher, policies, outcomes, now, progress)
	}
	// The refresh cleans up after itself: images it built earlier that no
	// tag names and no sandbox pins go, except the previous one. It does so
	// after the answer, so that a daemon that never finishes a delete keeps
	// neither the caller nor the record of this refresh waiting (T-0015).
	d.pruneRefreshedImages(images)
	return res, nil
}

// toolsDir is where the VM backend's tools generations live.
func (d *Daemon) toolsDir() string { return filepath.Join(d.cfg.Runtime.StateDir, "tools") }

// refreshTools builds the tools generation from the resolved releases and
// prunes the generations no run uses any more.
func (d *Daemon) refreshTools(ctx context.Context, refresher *imagerefresh.Refresher, policies []imagerefresh.Policy, outcomes []imagerefresh.Outcome, now time.Time, progress func(string)) *controlapi.ToolsGenerationResult {
	out := &controlapi.ToolsGenerationResult{}
	releases, err := refresher.Executables(ctx, policies, outcomes, progress)
	if err != nil {
		out.Error = err.Error()
		d.logger.Warn("tools generation", "error", err.Error())
		return out
	}
	progress("placing the tools generation")
	res, err := toolsgen.Build(d.toolsDir(), releases, now)
	if err != nil {
		out.Error = err.Error()
		d.logger.Warn("tools generation", "error", err.Error())
		return out
	}
	out.Generation, out.Built, out.Components = res.Generation, res.Built, res.Manifest.Versions()
	if res.Built {
		d.logger.Info("tools generation built", "generation", res.Generation, "components", out.Components)
	}
	inUse := map[string]bool{}
	if set, ok := d.backend.(*backend.Set); ok {
		if member, ok := set.Member(backend.BackendQEMU); ok {
			if qb, ok := member.(*qemu.Backend); ok {
				inUse = qb.ToolsInUse()
			}
		}
	}
	if removed, err := toolsgen.Prune(d.toolsDir(), toolsgen.KeepPrevious, func(g string) bool { return inUse[g] }); err != nil {
		d.logger.Warn("tools generation prune", "error", err.Error())
	} else if len(removed) > 0 {
		d.logger.Info("tools generations pruned", "removed", removed)
	}
	return out
}

// pruneTimeout bounds one whole clean-up; each removal in it has its own,
// shorter bound (backend.RemoveImageTimeout).
const pruneTimeout = 10 * time.Minute

// pruneRefreshedImages starts the refresh's clean-up and returns at once;
// the channel closes when it is done. At most one runs at a time, and a
// refresh that finds one still running leaves its share to the next one.
// Every image that stays is logged with the reason, and the next refresh
// or `smith gc --apply` tries it again.
func (d *Daemon) pruneRefreshedImages(images backend.ImageRefresher) <-chan struct{} {
	done := make(chan struct{})
	if !d.pruning.TryLock() {
		d.logger.Info("image refresh clean-up still running; the next refresh continues it")
		close(done)
		return done
	}
	go func() {
		defer close(done)
		defer d.pruning.Unlock()
		ctx, cancel := context.WithTimeout(context.Background(), pruneTimeout)
		defer cancel()
		d.logger.Info("image refresh clean-up started")
		res, err := imagerefresh.Prune(ctx, images, d.pinnedImage(ctx), imagerefresh.KeepPrevious)
		if err != nil {
			d.logger.Warn("image refresh clean-up", "error", "cannot list refreshed images: "+err.Error())
			return
		}
		ids := make([]string, 0, len(res.Failed))
		for id := range res.Failed {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		for _, id := range ids {
			d.logger.Warn("image refresh clean-up kept an image", "image", id, "error", res.Failed[id])
		}
		d.logger.Info("image refresh clean-up finished", "removed", len(res.Removed), "kept", len(res.Failed))
	}()
	return done
}

// pinnedImage reports whether a live sandbox pins an image ID; a row marked
// DELETED is a purge that did not finish and never runs again, so its pin
// holds nothing. A registry that cannot be read pins everything.
func (d *Daemon) pinnedImage(ctx context.Context) func(string) bool {
	sandboxes, err := d.store.ListSandboxes(ctx)
	if err != nil {
		return func(string) bool { return true }
	}
	return func(id string) bool {
		for _, sb := range sandboxes {
			if sb.DesiredRuntimeState == string(sandbox.RuntimeDeleted) {
				continue
			}
			if sameImage(sb.ImageDigest, id) {
				return true
			}
		}
		return false
	}
}

// recordRefresh writes the outcome of a refresh that may build into the
// state file. A daily run also picks the next one.
func (d *Daemon) recordRefresh(trigger string, res controlapi.ImageRefreshResult, err error) {
	path := d.refreshStatePath()
	s, lerr := imagerefresh.LoadState(path)
	if lerr != nil {
		d.logger.Warn("image refresh", "error", lerr.Error())
	}
	now := time.Now()
	s.LastAttempt, s.LastTrigger, s.LastError = now, trigger, ""
	var failed []string
	var changes []string
	for _, c := range res.Components {
		if c.State == imagerefresh.StateFailed {
			failed = append(failed, c.Component+": "+c.Detail)
		}
		if c.Target != c.Current {
			changes = append(changes, c.Component+" "+c.Current+" -> "+c.Target)
		}
	}
	switch {
	case err != nil:
		s.LastResult, s.LastError = imagerefresh.ResultFailed, err.Error()
	case len(failed) > 0:
		s.LastResult, s.LastError = imagerefresh.ResultPartial, strings.Join(failed, "; ")
		s.LastSuccess = now
	case res.Built:
		s.LastResult, s.LastSuccess = imagerefresh.ResultBuilt, now
	default:
		s.LastResult, s.LastSuccess = imagerefresh.ResultUnchanged, now
	}
	if res.Built {
		s.LastChanges = strings.Join(changes, ", ")
	}
	switch {
	case s.LastResult != imagerefresh.ResultFailed && s.LastResult != imagerefresh.ResultPartial:
		s.FailingSince = time.Time{}
	case s.FailingSince.IsZero():
		s.FailingSince = now
	}
	if trigger == imagerefresh.TriggerDaily || s.NextRun.IsZero() {
		s.NextRun = d.nextDailyRefresh(now)
	}
	if err := s.Save(path); err != nil {
		d.logger.Warn("image refresh", "error", "cannot write "+path+": "+err.Error())
	}
}

// nextDailyRefresh is a random instant in the next configured window.
func (d *Daemon) nextDailyRefresh(now time.Time) time.Time {
	start, end, err := config.ParseWindow(d.cfg.ImageRefresh.Window)
	if err != nil {
		start, end = 2*time.Hour, 5*time.Hour
	}
	return imagerefresh.NextWindow(now, start, end, nil)
}

// refreshLoop runs the daily image refresh (ADR-0027 D4). It reads the
// wall clock every few minutes instead of sleeping until the next run, so a
// window the machine slept through runs soon after it wakes.
func (d *Daemon) refreshLoop(ctx context.Context) {
	if !d.cfg.ImageRefresh.Enabled || d.egress == nil {
		return
	}
	started := time.Now()
	path := d.refreshStatePath()
	if s, err := imagerefresh.LoadState(path); err == nil && s.NextRun.IsZero() {
		s.NextRun = d.nextDailyRefresh(started)
		if err := s.Save(path); err != nil {
			d.logger.Warn("image refresh", "error", "cannot write "+path+": "+err.Error())
		}
	}
	tick := time.NewTicker(5 * time.Minute)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		s, err := imagerefresh.LoadState(path)
		if err != nil {
			d.logger.Warn("image refresh", "error", err.Error())
			continue
		}
		if !imagerefresh.Due(time.Now(), started, s) {
			continue
		}
		d.logger.Info("image refresh starting", "trigger", imagerefresh.TriggerDaily)
		res, err := d.refreshImage(ctx, controlapi.ImageRefreshParams{}, imagerefresh.TriggerDaily, nil)
		switch {
		case ops.CategoryOf(err) == ops.CategoryConflict:
			// A manual refresh is running; it records itself, and the
			// daily one stays due for the next tick.
		case err != nil:
			d.logger.Warn("image refresh failed", "error", err.Error())
		default:
			d.logger.Info("image refresh finished", "built", res.Built)
		}
	}
}

// refreshStatus reports the policy, the image, the last refresh and the
// next daily one.
func (d *Daemon) refreshStatus(ctx context.Context) controlapi.ImageRefreshStatus {
	ref := d.cfg.SandboxDefaults.Image
	out := controlapi.ImageRefreshStatus{Enabled: d.cfg.ImageRefresh.Enabled, Window: d.cfg.ImageRefresh.Window, Ref: ref}
	var st imagerefresh.ImageState
	if images, ok := d.images.(backend.ImageRefresher); ok {
		var err error
		if st, err = imagerefresh.ReadImageState(ctx, images, ref); err != nil {
			out.ImageError = err.Error()
		} else {
			out.ImageID, out.BaseID, out.AptSnapshot = st.ImageID, st.BaseID, st.AptSnapshot
			if !st.RefreshedAt.IsZero() {
				t := st.RefreshedAt
				out.RefreshedAt = &t
			}
		}
	}
	if lock, err := imagelock.Load(d.cfg.Runtime.ImageLock); err != nil {
		out.PolicyError = err.Error()
	} else if policies, err := imagerefresh.Policies(lock, d.cfg.ImageRefresh); err != nil {
		out.PolicyError = err.Error()
	} else {
		for _, p := range policies {
			e := controlapi.ImageRefreshStatusEntry{Component: p.Component, Floor: p.Floor, Base: st.BaseVersions[p.Component],
				Current: st.CurrentVersions[p.Component], Follow: p.Follow, Channel: p.Channel, Configured: p.Configured}
			if p.MinAge > 0 {
				e.MinAge = shortDuration(p.MinAge)
			}
			out.Components = append(out.Components, e)
		}
	}
	if s, err := imagerefresh.LoadState(d.refreshStatePath()); err == nil {
		at := func(t time.Time) *time.Time {
			if t.IsZero() {
				return nil
			}
			return &t
		}
		out.LastAttempt, out.LastSuccess, out.NextRun, out.FailingSince = at(s.LastAttempt), at(s.LastSuccess), at(s.NextRun), at(s.FailingSince)
		out.LastResult, out.LastTrigger, out.LastError, out.LastChanges = s.LastResult, s.LastTrigger, s.LastError, s.LastChanges
		if !out.Enabled {
			out.NextRun = nil
		}
	}
	if st.ImageID != "" {
		if sandboxes, err := d.store.ListSandboxes(ctx); err == nil {
			for _, sb := range sandboxes {
				if sb.ImageRef == ref && !sameImage(sb.ImageDigest, st.ImageID) {
					out.OlderSandboxes++
				}
			}
		}
	}
	if d.cfg.Backends.QEMU.Enabled {
		if m, _, err := toolsgen.Current(d.toolsDir()); err == nil {
			out.Tools = &controlapi.ToolsGenerationStatus{Generation: m.Generation, CreatedAt: m.CreatedAt, Components: m.Versions()}
		} else {
			out.ToolsError = ops.Coerce(err).Message
		}
	}
	return out
}

// shortDuration writes 48h instead of Go's 48h0m0s.
func shortDuration(d time.Duration) string {
	s := d.String()
	if strings.HasSuffix(s, "m0s") {
		s = strings.TrimSuffix(s, "0s")
	}
	if strings.HasSuffix(s, "h0m") {
		s = strings.TrimSuffix(s, "0m")
	}
	return s
}

// sameImage compares a sandbox's pinned reference ("name@sha256:<id>" or
// "sha256:<id>") with an image ID.
func sameImage(pinned, imageID string) bool {
	id := strings.TrimPrefix(imageID, "sha256:")
	return id != "" && strings.HasSuffix(pinned, id)
}
