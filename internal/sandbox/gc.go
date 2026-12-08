package sandbox

import (
	"context"
	"sort"
	"strconv"
	"strings"

	"github.com/darkodemic/smith/internal/backend"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/redact"
	"github.com/darkodemic/smith/internal/store"
	"github.com/darkodemic/smith/internal/toolsgen"
)

// GCItem is one resource garbage collection found. Reason says why it is
// collectable; nothing is removed unless the caller applies the plan.
type GCItem struct {
	Kind      string `json:"kind"` // runtime | helper | volume | port-lease | image | guest-image | tools-generation | docker-disk
	Name      string `json:"name"`
	SandboxID string `json:"sandbox_id,omitempty"`
	// Backend names the backend a runtime item belongs to; empty is the
	// container backend.
	Backend string `json:"backend,omitempty"`
	Reason  string `json:"reason"`
	Removed bool   `json:"removed,omitempty"`
	Error   string `json:"error,omitempty"`
}

// GCReport is the plan and, after an apply, its outcome.
type GCReport struct {
	Items []GCItem `json:"items"`
	// Kept are the images gc saw and left, each with its reason, so the
	// operator can tell why the disk is still in use.
	Kept     []GCItem `json:"kept,omitempty"`
	Applied  bool     `json:"applied"`
	Warnings []string `json:"warnings,omitempty"`
}

// GCOptions tune garbage collection.
type GCOptions struct {
	// Apply removes what the plan lists; without it nothing is touched.
	Apply bool
}

// GC finds Smith-owned resources that no live sandbox references: runtimes
// whose sandbox is gone or deleted, volumes of such sandboxes, port leases
// of sandboxes that no longer exist, and images an image refresh built that
// no tag names and no sandbox runs (ADR-0027 D4.1). Volumes of a live
// sandbox are never listed, a runtime that a sandbox still claims is never
// listed, and neither is an image a sandbox pins.
func (s *Service) GC(ctx context.Context, oc OpContext, opts GCOptions) (*GCReport, error) {
	report := &GCReport{Applied: opts.Apply}
	sandboxes, err := s.store.ListSandboxes(ctx)
	if err != nil {
		return nil, err
	}
	// Only a live sandbox pins an image: a row marked DELETED is a purge
	// that did not finish and can never run again (the reference host 2026-10-24: two
	// old full builds stayed for such rows).
	live := map[string]*store.Sandbox{}
	liveList := make([]*store.Sandbox, 0, len(sandboxes))
	for _, sess := range sandboxes {
		if sess.DesiredRuntimeState == string(RuntimeDeleted) {
			continue
		}
		live[sess.ID] = sess
		liveList = append(liveList, sess)
	}
	// Runtimes with Smith labels whose sandbox is unknown or deleted.
	runtimes, err := s.backend.ListRuntimes(ctx)
	if err != nil {
		return nil, ops.Wrap(ops.CategoryBackend, err, "runtimes cannot be listed")
	}
	currentRun := map[string]string{}
	for id, sess := range live {
		if run, err := s.latestRun(ctx, sess.ID); err == nil && run != nil {
			currentRun[id] = run.RuntimeID
		}
	}
	for _, rt := range runtimes {
		switch {
		case live[rt.SandboxID] == nil:
			report.Items = append(report.Items, GCItem{Kind: "runtime", Name: rt.ID, SandboxID: rt.SandboxID, Backend: rt.Backend, Reason: "no live sandbox owns it"})
		case currentRun[rt.SandboxID] != "" && currentRun[rt.SandboxID] != rt.ID:
			report.Items = append(report.Items, GCItem{Kind: "runtime", Name: rt.ID, SandboxID: rt.SandboxID, Backend: rt.Backend, Reason: "superseded by a newer run of the same sandbox"})
		}
	}
	// Helper containers a crash left behind: they carry the helper role, so
	// ListRuntimes never shows them, yet they hold the sandbox's volumes
	// and a later purge fails on "volume is in use".
	if helpers, ok := s.images.(backend.HelperLister); ok {
		stale, err := helpers.ListStaleHelpers(ctx)
		if err != nil {
			report.Warnings = append(report.Warnings, "helper containers cannot be listed: "+ops.Coerce(err).Message)
		}
		for _, h := range stale {
			report.Items = append(report.Items, GCItem{Kind: "helper", Name: h.ID, SandboxID: h.SandboxID, Reason: "a helper container that is no longer running"})
		}
	}
	// Volumes of sandboxes that no longer exist.
	if lister, ok := s.images.(backend.ResourceLister); ok {
		volumes, err := lister.ListVolumes(ctx)
		if err != nil {
			return nil, ops.Wrap(ops.CategoryBackend, err, "volumes cannot be listed")
		}
		for _, v := range volumes {
			if v.SandboxID == "" {
				report.Warnings = append(report.Warnings, "volume "+v.Name+" carries no sandbox label; left alone")
				continue
			}
			if live[v.SandboxID] == nil {
				report.Items = append(report.Items, GCItem{Kind: "volume", Name: v.Name, SandboxID: v.SandboxID, Reason: "no live sandbox owns it"})
			}
		}
	} else {
		report.Warnings = append(report.Warnings, "this backend cannot list volumes; only runtimes were considered")
	}
	// Port leases of sandboxes that no longer exist.
	leases, err := s.store.PortLeases(ctx)
	if err != nil {
		return nil, err
	}
	ports := make([]int, 0, len(leases))
	for port := range leases {
		ports = append(ports, port)
	}
	sort.Ints(ports)
	for _, port := range ports {
		sandboxID := leases[port]
		if live[sandboxID] == nil {
			report.Items = append(report.Items, GCItem{Kind: "port-lease", Name: portName(port), SandboxID: sandboxID, Reason: "no live sandbox owns it"})
		}
	}
	// Images a refresh built whose tag moved on to a newer refresh and that
	// no sandbox runs. The full build stays: it is tagged.
	images, canImages := s.images.(backend.ImageRefresher)
	var refreshed []backend.ImageInfo
	if canImages {
		var err error
		refreshed, err = images.RefreshedImages(ctx)
		if err != nil {
			report.Warnings = append(report.Warnings, "refreshed images cannot be listed: "+ops.Coerce(err).Message)
		}
		for _, img := range refreshed {
			switch pin := pinnedBy(img.ID, liveList); {
			case len(img.Tags) > 0:
				report.Kept = append(report.Kept, GCItem{Kind: "image", Name: img.ID, Reason: "a refreshed image that " + strings.Join(img.Tags, ", ") + " names"})
			case pin != nil:
				report.Kept = append(report.Kept, GCItem{Kind: "image", Name: img.ID, SandboxID: pin.ID, Reason: "a refreshed image that sandbox " + pin.Name + " runs"})
			default:
				report.Items = append(report.Items, GCItem{Kind: "image", Name: img.ID, Reason: "an image refresh built it, its tag moved on and no sandbox runs it"})
			}
		}
	}
	// Full builds that `smith image import` left behind when it moved the
	// tag to a newer build (T-0018). The newest of them stays as the way
	// back, so does one a tagged or running refreshed image was committed
	// on, and one a sandbox runs.
	if full, ok := s.images.(backend.FullBuildLister); ok && canImages {
		builds, err := full.UntaggedFullBuilds(ctx)
		if err != nil {
			report.Warnings = append(report.Warnings, "full image builds cannot be listed: "+ops.Coerce(err).Message)
		}
		// keep maps a full build to the reason a refreshed image on it holds it.
		keep := map[string]string{}
		for _, img := range refreshed {
			switch pin := pinnedBy(img.ID, liveList); {
			case img.RefreshOf == "":
			case len(img.Tags) > 0:
				keep[img.RefreshOf] = "the refreshed image " + strings.Join(img.Tags, ", ") + " was committed on it"
			case pin != nil:
				keep[img.RefreshOf] = "the refreshed image that sandbox " + pin.Name + " runs was committed on it"
			}
		}
		sort.Slice(builds, func(i, j int) bool { return builds[i].Created.After(builds[j].Created) })
		kept := false
		for _, img := range builds {
			switch pin := pinnedBy(img.ID, liveList); {
			case keep[img.ID] != "":
				report.Kept = append(report.Kept, GCItem{Kind: "image", Name: img.ID, Reason: "a full build; " + keep[img.ID]})
			case pin != nil:
				report.Kept = append(report.Kept, GCItem{Kind: "image", Name: img.ID, SandboxID: pin.ID, Reason: "a full build that sandbox " + pin.Name + " runs"})
			case !kept:
				kept = true
				report.Kept = append(report.Kept, GCItem{Kind: "image", Name: img.ID, Reason: "the newest full build without a tag, kept as the way back"})
			default:
				report.Items = append(report.Items, GCItem{Kind: "image", Name: img.ID, Reason: "an earlier full build that no tag names and no sandbox runs; the newest one is kept"})
			}
		}
	}
	// The VM backend's own stores (ADR-0037 slice 7): guest images no
	// sandbox and no run names, apart from the configured one; tools
	// generations beyond the current one, the ones runs share and one
	// previous; Docker disks of stopped guests, which a compaction shrinks
	// to what the guest still uses.
	var vm backend.VMHousekeeper
	if set, ok := s.backend.(*backend.Set); ok {
		vm, _ = set.VMHousekeeper()
	}
	if vm != nil {
		s.gcVM(ctx, vm, liveList, report)
	}
	if !opts.Apply {
		return report, nil
	}
	for i := range report.Items {
		item := &report.Items[i]
		var err error
		switch item.Kind {
		case "guest-image":
			err = vm.RemoveGuestImage(ctx, item.Name)
		case "tools-generation":
			err = vm.RemoveToolsGeneration(ctx, item.Name)
		case "docker-disk":
			err = vm.CompactDockerDisk(ctx, item.SandboxID)
		case "runtime", "helper":
			err = s.backend.DestroyRuntime(ctx, backend.RuntimeRef{ID: item.Name, SandboxID: item.SandboxID, Backend: item.Backend})
		case "volume":
			err = s.backend.DestroyVolumes(ctx, item.SandboxID, []string{item.Name})
		case "port-lease":
			err = s.store.ReleasePort(ctx, portNumber(item.Name), item.SandboxID)
		case "image":
			// Bounded like the refresh's own clean-up: a daemon that never
			// answers one delete must not hold the rest of the list.
			rmCtx, cancel := context.WithTimeout(ctx, backend.RemoveImageTimeout)
			err = images.RemoveImage(rmCtx, item.Name)
			cancel()
		}
		if err != nil {
			item.Error = ops.Coerce(err).Message
			continue
		}
		item.Removed = true
	}
	return report, nil
}

// gcVM lists what the VM backend's stores hold beyond what sandboxes use.
func (s *Service) gcVM(ctx context.Context, vm backend.VMHousekeeper, live []*store.Sandbox, report *GCReport) {
	configured := s.defaultImage(backend.ProfileVMIsolated)
	images, err := vm.GuestImages(ctx)
	if err != nil {
		report.Warnings = append(report.Warnings, "guest images cannot be listed: "+ops.Coerce(err).Message)
	}
	for _, im := range images {
		switch {
		case im.InUse:
			report.Kept = append(report.Kept, GCItem{Kind: "guest-image", Name: im.Digest, Backend: backend.BackendQEMU, Reason: "guest image " + im.Tag + ": a run was provisioned from it"})
		case configured != "" && ((im.Tag == configured && !im.Shadowed) || im.Digest == configured):
			report.Kept = append(report.Kept, GCItem{Kind: "guest-image", Name: im.Digest, Backend: backend.BackendQEMU, Reason: "guest image " + im.Tag + ": the guest image of sandbox_defaults.image"})
		case pinnedBy(im.Digest, live) != nil:
			report.Kept = append(report.Kept, GCItem{Kind: "guest-image", Name: im.Digest, SandboxID: pinnedBy(im.Digest, live).ID, Backend: backend.BackendQEMU, Reason: "guest image " + im.Tag + ": sandbox " + pinnedBy(im.Digest, live).Name + " pins it"})
		case im.Shadowed:
			// The tag names a newer build (every `smith install --only
			// image` imports one under the same tag); without this case the
			// configured tag kept every build ever imported.
			report.Items = append(report.Items, GCItem{Kind: "guest-image", Name: im.Digest, Backend: backend.BackendQEMU,
				Reason: "an earlier build of guest image " + im.Tag + ": the tag names a newer build, no sandbox pins it and no run uses it (" + strconv.FormatInt(im.Size>>20, 10) + " MiB)"})
		default:
			report.Items = append(report.Items, GCItem{Kind: "guest-image", Name: im.Digest, Backend: backend.BackendQEMU,
				Reason: "guest image " + im.Tag + " that no sandbox pins and no run uses (" + strconv.FormatInt(im.Size>>20, 10) + " MiB)"})
		}
	}
	gens, err := vm.ToolsGenerations(ctx)
	if err != nil {
		report.Warnings = append(report.Warnings, "tools generations cannot be listed: "+ops.Coerce(err).Message)
	}
	previous := 0
	for _, g := range gens { // newest first
		switch {
		case g.Current, g.InUse:
		case previous < toolsgen.KeepPrevious:
			previous++
			report.Kept = append(report.Kept, GCItem{Kind: "tools-generation", Name: g.Name, Backend: backend.BackendQEMU, Reason: "the previous tools generation, kept for a restart"})
		default:
			report.Items = append(report.Items, GCItem{Kind: "tools-generation", Name: g.Name, Backend: backend.BackendQEMU, Reason: "a tools generation that is neither current nor shared with a run"})
		}
	}
	disks, err := vm.DockerDisks(ctx)
	if err != nil {
		report.Warnings = append(report.Warnings, "Docker disks cannot be listed: "+ops.Coerce(err).Message)
	}
	for _, d := range disks {
		if d.Running {
			report.Kept = append(report.Kept, GCItem{Kind: "docker-disk", Name: d.Path, SandboxID: d.SandboxID, Backend: backend.BackendQEMU, Reason: "the Docker disk of a running guest"})
			continue
		}
		report.Items = append(report.Items, GCItem{Kind: "docker-disk", Name: d.Path, SandboxID: d.SandboxID, Backend: backend.BackendQEMU,
			Reason: "the Docker disk of a stopped guest, compacted to what the guest still uses (" + strconv.FormatInt(d.Size>>20, 10) + " MiB on the host now)"})
	}
}

// pinnedBy returns the first of the sandboxes whose pinned image is the
// image ID, or nil; GC passes the live ones.
func pinnedBy(imageID string, sandboxes []*store.Sandbox) *store.Sandbox {
	id := strings.TrimPrefix(imageID, "sha256:")
	if id == "" {
		return nil
	}
	for _, sb := range sandboxes {
		if strings.HasSuffix(sb.ImageDigest, id) {
			return sb
		}
	}
	return nil
}

func portName(port int) string { return "127.0.0.1:" + strconv.Itoa(port) }

func portNumber(name string) int {
	_, portPart, ok := strings.Cut(name, ":")
	if !ok {
		return 0
	}
	n, _ := strconv.Atoi(portPart)
	return n
}

// Logs returns the bounded runtime logs of a sandbox. It is the runtime's
// own output, redacted for terminal escapes and known secret shapes.
func (s *Service) Logs(ctx context.Context, name string, limit int64) (string, string, error) {
	sess, err := s.sandboxByName(ctx, name)
	if err != nil {
		return "", "", err
	}
	reader, ok := s.backend.(backend.RuntimeLogReader)
	if !ok {
		return "", "", ops.New(ops.CategoryUnsupported, "this backend does not expose runtime logs")
	}
	run, err := s.latestRun(ctx, sess.ID)
	if err != nil {
		return "", "", err
	}
	ref, ok := runtimeRef(sess, run)
	if !ok {
		return "", "", ops.Newf(ops.CategoryPrecondition, "sandbox %s has no runtime to read logs from", name).
			WithRemediation("start the sandbox first; logs of a destroyed runtime are gone")
	}
	stdout, stderr, err := reader.RuntimeLogs(ctx, ref, limit)
	if err != nil {
		return "", "", ops.Coerce(err)
	}
	return redact.Terminal(redact.Secrets(string(stdout))), redact.Terminal(redact.Secrets(string(stderr))), nil
}

// SandboxStats is one row of `smith stats`: what the sandbox is allowed and
// what it currently uses. Unknown values stay zero and are shown as such.
type SandboxStats struct {
	Name        string  `json:"name"`
	Runtime     string  `json:"runtime"`
	Agent       string  `json:"agent"`
	CPUPercent  float64 `json:"cpu_percent"`
	MemoryBytes int64   `json:"memory_bytes"`
	MemoryMax   int64   `json:"memory_max"`
	Pids        int64   `json:"pids"`
	PidsMax     int64   `json:"pids_max"`
	Sampled     bool    `json:"sampled"`
}

// Stats samples the running sandboxes. A sandbox that is not running has no
// sample; the row still shows its limits so the operator sees the budget.
func (s *Service) Stats(ctx context.Context) ([]SandboxStats, error) {
	reader, canSample := s.backend.(backend.RuntimeStatsReader)
	sandboxes, err := s.store.ListSandboxes(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]SandboxStats, 0, len(sandboxes))
	for _, sess := range sandboxes {
		if sess.DesiredRuntimeState == string(RuntimeDeleted) {
			continue
		}
		row := SandboxStats{Name: sess.Name, Runtime: sess.ObservedRuntimeState, Agent: string(AgentNone)}
		if b, err := s.store.GetAgentBinding(ctx, sess.ID); err == nil {
			row.Agent = b.ObservedAgentState
		}
		if policy, err := s.loadPolicy(sess); err == nil {
			row.MemoryMax = policy.Limits.MemoryMax
			row.PidsMax = int64(policy.Limits.PidsMax)
		}
		if canSample && RuntimeState(sess.ObservedRuntimeState) == RuntimeRunning {
			run, err := s.latestRun(ctx, sess.ID)
			if err != nil {
				return nil, err
			}
			if ref, ok := runtimeRef(sess, run); ok {
				if sample, err := reader.RuntimeStats(ctx, ref); err == nil {
					row.CPUPercent, row.MemoryBytes, row.Pids, row.Sampled = sample.CPUPercent, sample.MemoryBytes, sample.Pids, true
					if row.MemoryMax == 0 {
						row.MemoryMax = sample.MemoryLimit
					}
					if row.PidsMax == 0 {
						row.PidsMax = sample.PidsLimit
					}
				}
			}
		}
		out = append(out, row)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// defaultImage is the image reference a sandbox of the profile gets without
// --image: sandbox_defaults.image for a container, the guest image derived
// from it for a VM (backend.GuestImageRef); "" without a configuration.
func (s *Service) defaultImage(profile backend.Profile) string {
	if s.cfg == nil {
		return ""
	}
	if profile.Backend() == backend.BackendQEMU {
		return backend.GuestImageRef(s.cfg.SandboxDefaults.Image)
	}
	return s.cfg.SandboxDefaults.Image
}
