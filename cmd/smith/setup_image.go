package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	core "github.com/darkodemic/smith/internal/client"

	"github.com/darkodemic/smith/internal/cliout/ui"
	"github.com/darkodemic/smith/internal/config"
	"github.com/darkodemic/smith/internal/control"
	"github.com/darkodemic/smith/internal/controlapi"
	"github.com/darkodemic/smith/internal/imagelock"
	"github.com/darkodemic/smith/internal/imagerefresh"
	"github.com/darkodemic/smith/internal/images"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/paths"
	"github.com/darkodemic/smith/internal/setup"
)

// imagePhase builds and imports the runtime image when the runtime daemon
// does not have it yet, or when the full build it has was made from other
// inputs than a build would get now (T-0003): other helpers, a new base
// image, other component pins or a changed recipe. A present image whose
// inputs match is left alone, and so is one whose inputs cannot be
// compared or whose new build the pin policy would refuse, with the
// reason (imageCurrent). A missing builder daemon is a skip with the
// same advice doctor gives, never a failure: sandboxes run without it. A
// skip returns the command that is left for the operator. After an import
// the image refresh runs at once (refreshAfterImport).
func (a *app) imagePhase(ctx context.Context, f setupFlags) ([]ui.NextItem, error) {
	u := a.out()
	cfg, _, err := a.loadConfigOrDefault()
	if err != nil {
		return nil, err
	}
	lockPath := f.lockPath
	if lockPath == "" && !paths.Package() {
		lockPath = a.treeLockPath()
	}
	if lockPath == "" {
		lockPath = defaultLockPath(cfg)
	}
	if lockPath == "" {
		u.Note("no image lock is configured; skipping the image step")
		return []ui.NextItem{{Command: "smith install --only image --lock PATH", What: "build and import the runtime image"}}, nil
	}
	// smith-imagebuild runs in the source tree's root, and builds and
	// compares from the lock the tag comes from.
	if abs, err := filepath.Abs(lockPath); err == nil {
		lockPath = abs
	}
	lock, err := imagelock.Load(lockPath)
	if err != nil {
		return nil, err
	}
	items, err := a.containerImagePhase(ctx, f, cfg, lockPath, lock)
	if err != nil {
		return nil, err
	}
	if cfg.Backends.QEMU.Enabled {
		vmItems, err := a.vmImagePhase(ctx, f, lockPath, lock)
		if err != nil {
			return nil, err
		}
		items = append(items, vmItems...)
		items = append(items, a.toolsGenerationPhase(ctx)...)
	}
	return items, nil
}

// containerImagePhase builds and imports the interactive container image
// when the runtime daemon lacks it or has one from other inputs.
func (a *app) containerImagePhase(ctx context.Context, f setupFlags, cfg *config.Config, lockPath string, lock *imagelock.Lock) ([]ui.NextItem, error) {
	env := a.env()
	u := a.out()
	ref := images.DefaultTag(lock, images.RecipeInteractive)
	if cfg.SandboxDefaults.Image != "" && cfg.SandboxDefaults.Image != ref {
		u.Note("the lock builds " + ref + ", but sandbox_defaults.image in " + a.configPath + " is " + cfg.SandboxDefaults.Image + "; sandboxes keep using the configured one")
	}
	status, err := a.imageStatus(ctx, ref)
	if err != nil {
		return nil, err
	}
	if status.Present {
		if keep, later := a.imageCurrent(ctx, ref, status, lockPath, f.allowUnpinned); keep {
			return later, nil
		}
	} else {
		u.Info(ref + " is not on the runtime daemon yet")
	}
	builder, err := env.builder(ctx)
	if err != nil {
		who := builder.Account
		if who == "" {
			who = "your account"
		}
		u.Note("skipping the build: the rootless Docker daemon of " + who + " at " + builder.Endpoint + " is not usable (" + err.Error() + ")")
		u.Detail("the image is built there (ADR-0017 D5); `smith doctor` (row Image builder daemon) says how to set it up")
		return []ui.NextItem{{Command: "smith install --only image", What: "build and import the image once that daemon works"}}, nil
	}
	argv, dir, err := a.imageBuildCommand(builder.Endpoint, lockPath, f.allowUnpinned)
	if err != nil {
		return nil, err
	}
	u.Info("building in the rootless daemon of " + builder.Account + " (engine " + builder.ServerVersion + "); this takes minutes the first time")
	u.Detail(strings.Join(argv, " "))
	out := a.childWriter()
	tail := &tailBuffer{max: 64 << 10}
	t := u.Begin("building " + ref)
	err = env.runBuild(ctx, argv, dir, io.MultiWriter(out, tail))
	out.Close(err != nil)
	if err != nil {
		t.Fail("")
		output := tail.String()
		if !f.allowUnpinned && (strings.Contains(output, "smith-helpers") || strings.Contains(output, "allow-unpinned-helpers")) {
			return nil, ops.Wrap(ops.CategoryPrecondition, err, "smith-imagebuild refused: the helper binaries are not pinned in the image lock").
				WithRemediation(unpinnedRemediation)
		}
		return nil, ops.Wrap(ops.CategoryBackend, err, "smith-imagebuild failed").
			WithRemediation("fix the cause shown above and run `smith install --only image`")
	}
	t.Done("built " + ref)
	if err := env.importImage(ctx, ref, builder.Endpoint); err != nil {
		return nil, err
	}
	return a.refreshAfterImport(ctx, ref), nil
}

// unpinnedRemediation is the way out when the pin policy refuses a build
// of helpers the lock does not pin.
const unpinnedRemediation = "for a development image run `smith install --only image --allow-unpinned-helpers` (the image records the gap); a release build pins components.smith-helpers first"

// imageCurrent compares the full build under a present image with the
// inputs a build would record now. It returns true when the image stays:
// the inputs match, they cannot be compared, or the pin policy would
// refuse the new build; the last two it says together with the reason and
// the command that continues. A present image is never an install failure.
func (a *app) imageCurrent(ctx context.Context, ref string, status *controlapi.ImageStatusResult, lockPath string, allowUnpinned bool) (bool, []ui.NextItem) {
	u := a.out()
	if status.FullBuild == "" {
		u.Info(ref + " is already on the runtime daemon; nothing to build")
		u.Detail("smithd does not say what the image was built from, so it is not compared with this build")
		return true, nil
	}
	u.Info(ref + " is on the runtime daemon, full build " + shortID(status.FullBuild))
	rep, err := a.imageInputs(ctx, lockPath, allowUnpinned)
	if err != nil {
		e := ops.Coerce(err)
		u.Note("cannot compare it with this build, so it stays as it is: " + e.Message)
		if e.Remediation != "" {
			u.Detail(e.Remediation)
		}
		return true, []ui.NextItem{{Command: "smith install --only image", What: "compare the image with this build once that is fixed"}}
	}
	want := rep.Inputs
	have, labelled := images.InputsFromLabels(status.Inputs)
	if labelled && have.Digest == want.Digest {
		u.Info("it matches this build; nothing to build")
		return true, nil
	}
	reasons := strings.Join(inputReasons(want, have, labelled), ", ")
	if rep.Refused != "" {
		u.Note("it needs a new full build (" + reasons + "), but smith-imagebuild refuses it: the helper binaries are not pinned in the image lock; the image stays as it is")
		for _, line := range strings.Split(rep.Refused, "\n") {
			u.Detail(strings.TrimSpace(line))
		}
		return true, []ui.NextItem{{Command: "smith install --only image --allow-unpinned-helpers", What: "build the development image; it records the gap"}}
	}
	u.Info("it needs a new full build: " + reasons)
	if labelled {
		u.Detail("the full build records inputs " + have.Digest)
	}
	return false, nil
}

// inputPartReasons say why a part of the inputs makes a new full build.
var inputPartReasons = map[string]string{
	images.PartBase:       "the base image is new",
	images.PartComponents: "the pinned components changed",
	images.PartHelpers:    "the helper programs changed",
	images.PartRecipe:     "the image recipe changed",
}

// inputReasons names what differs between the inputs of this build and
// those the full build on the runtime daemon records.
func inputReasons(want, have images.Inputs, labelled bool) []string {
	if !labelled {
		return []string{"the image does not record what it was built from"}
	}
	var out []string
	for _, p := range want.Changed(have) {
		out = append(out, inputPartReasons[p])
	}
	if len(out) == 0 {
		out = append(out, "it was built from other inputs")
	}
	return out
}

// imageInputs asks smith-imagebuild for the inputs a build with the same
// lock and flags would record now, and whether the pin policy would refuse
// that build. It collects the helpers exactly as the build does (from a
// source tree it compiles them), so the comparison sees what the build
// would use.
func (a *app) imageInputs(ctx context.Context, lockPath string, allowUnpinned bool) (images.InputsReport, error) {
	return a.imageInputsFor(ctx, lockPath, allowUnpinned, images.RecipeInteractive)
}

// imageInputsFor is imageInputs for one recipe.
func (a *app) imageInputsFor(ctx context.Context, lockPath string, allowUnpinned bool, recipe string) (images.InputsReport, error) {
	bin, dir, err := a.imageBuilderBinary("")
	if err != nil {
		return images.InputsReport{}, err
	}
	argv := []string{bin, "--lock", lockPath}
	if allowUnpinned {
		argv = append(argv, "--allow-unpinned-helpers")
	}
	argv = append(argv, "--print-inputs", recipe)
	out := a.childWriter()
	t := a.out().Begin("comparing it with what a build would put in the image")
	stdout, err := a.env().runOutput(ctx, argv, dir, out)
	out.Close(err != nil)
	if err != nil {
		t.Fail("")
		return images.InputsReport{}, ops.Wrap(ops.CategoryBackend, err, "smith-imagebuild --print-inputs failed").
			WithRemediation("fix the cause shown above and run `smith install --only image`")
	}
	var rep images.InputsReport
	if err := json.Unmarshal(stdout, &rep); err != nil || rep.Inputs.Digest == "" {
		t.Fail("")
		return images.InputsReport{}, ops.New(ops.CategoryPrecondition, "smith-imagebuild printed no image inputs").
			WithRemediation("rebuild smith-imagebuild together with this smith (task build)")
	}
	t.Done("inputs of this build " + rep.Inputs.Digest)
	return rep, nil
}

// refreshAfterImport runs the image refresh right after install imported a
// full build, when the daily refresh is on and keeps this image current: a
// full build carries the lock's pins, and new sandboxes would otherwise get
// those older Claude Code and Codex releases until the next night. A failed
// refresh does not fail the install; the full build stays, and the command
// is left for the operator, as is upgrading the sandboxes that still run
// an older image.
func (a *app) refreshAfterImport(ctx context.Context, ref string) []ui.NextItem {
	u := a.out()
	retry := ui.NextItem{Command: "smith image refresh", What: "bring Claude Code, Codex and Herdr in the new image up to date"}
	cl, err := a.connect(ctx)
	if err != nil {
		u.Note("cannot ask smithd about the image refresh: " + ops.Coerce(err).Message)
		return []ui.NextItem{retry}
	}
	defer cl.close()
	st, err := core.ImageStatus(ctx, cl.Session, 0)
	if err != nil {
		u.Note("cannot ask smithd about the image refresh: " + ops.Coerce(err).Message)
		return []ui.NextItem{retry}
	}
	var later []ui.NextItem
	switch {
	case st.Ref != ref:
		// The refresh keeps the configured image current, which is not this
		// one; imagePhase said so before building.
	case !st.Enabled:
		u.Detail("the daily image refresh is off (image_refresh.enabled); the image keeps the lock's pins until `smith image refresh`")
	default:
		var res controlapi.ImageRefreshResult
		t := u.Begin("refreshing Claude Code, Codex and Herdr in " + ref)
		err := cl.call(ctx, controlapi.MethodImageRefresh, controlapi.ImageRefreshParams{}, &res, func(p control.Progress) {
			t.Update(p.Message)
		}, 35*time.Minute)
		switch {
		case err != nil:
			t.Fail("")
			u.Note("the refresh failed, so the new full build keeps the lock's pins for now: " + ops.Coerce(err).Message)
			later = append(later, retry)
		case res.Built:
			t.Done("refreshed " + ref + " on the new full build")
		default:
			t.Done("the lock's pins are the newest releases the refresh policy allows")
		}
		for _, c := range res.Components {
			if c.State == imagerefresh.StateFailed {
				u.Note(c.Component + ": " + c.Detail)
			}
		}
	}
	if st.OlderSandboxes > 0 {
		later = append(later, ui.NextItem{Command: "smith upgrade --all", What: fmt.Sprintf("move the %d existing sandboxes to the new image; they keep their old one until then", st.OlderSandboxes)})
	}
	return later
}

// staleCopies names the installed files that differ from the build the
// plan copies them from, or are missing. setup.Plan.Copies is empty in a
// package build, whose binaries the package installs.
func staleCopies(plan *setup.Plan) []string {
	var out []string
	for _, c := range plan.Copies() {
		src, err := images.SHA256File(c.Src)
		if err != nil {
			out = append(out, c.Dst)
			continue
		}
		if dst, err := images.SHA256File(c.Dst); err != nil || dst != src {
			out = append(out, c.Dst)
		}
	}
	return out
}

// driftedFiles lists the files the plan renders whose content on disk is
// not what the plan would write: deleted, edited by hand or left over from
// another build. A file this account cannot read (the rootless Docker
// drop-in in the runtime account's home) is not reported; root compares it
// again during the apply. Without this a plan whose hash matched the last
// apply would skip the root step and leave the drift in place.
func driftedFiles(plan *setup.Plan) []string {
	var out []string
	for _, step := range plan.Steps {
		if !step.RequiresRoot {
			continue
		}
		for _, f := range step.Files {
			current, err := os.ReadFile(f.Path)
			if err != nil {
				if os.IsNotExist(err) {
					out = append(out, f.Path+" (missing)")
				}
				continue
			}
			if string(current) != f.Content {
				out = append(out, f.Path)
			}
		}
	}
	return out
}

// imageStatus asks smithd whether ref resolves on the runtime daemon.
func (a *app) imageStatus(ctx context.Context, ref string) (*controlapi.ImageStatusResult, error) {
	cl, err := a.connect(ctx)
	if err != nil {
		return nil, err
	}
	defer cl.close()
	var res controlapi.ImageStatusResult
	if err := cl.call(ctx, controlapi.MethodImageStatus, controlapi.ImageStatusParams{Ref: ref}, &res, nil, time.Minute); err != nil {
		return nil, err
	}
	return &res, nil
}

// imageBuildCommand locates smith-imagebuild and the directory it must run
// in. A package build installs it next to smithd with absolute defaults. A
// tarball build does not install it: it lives in bin/ of the source tree or
// of the extracted release (ADR-0042 D2), next to this smith, and its
// defaults (images/, bin/linux-amd64) are relative to that tree's root, so
// it runs there, exactly like the manual `bin/smith-imagebuild interactive`
// in the runbook. The lock is the one the tag came from.
func (a *app) imageBuildCommand(endpoint, lockPath string, allowUnpinned bool) ([]string, string, error) {
	bin, dir, err := a.imageBuilderBinary(endpoint)
	if err != nil {
		return nil, "", err
	}
	argv := []string{bin, "--docker-endpoint", endpoint, "--lock", lockPath}
	if allowUnpinned {
		argv = append(argv, "--allow-unpinned-helpers")
	}
	return append(argv, images.RecipeInteractive), dir, nil
}

// imageBuilderBinary is the smith-imagebuild that imageBuildCommand runs and
// the directory it runs in. endpoint, when known, completes the manual
// commands of the remediation.
func (a *app) imageBuilderBinary(endpoint string) (string, string, error) {
	if endpoint == "" {
		endpoint = "ENDPOINT"
	}
	if paths.Package() {
		bin := filepath.Join(paths.Bindir, "smith-imagebuild")
		if _, err := os.Stat(bin); err != nil {
			return "", "", ops.New(ops.CategoryPrecondition, "smith-imagebuild is missing from "+paths.Bindir).
				WithRemediation("install the smith-host package, which ships it with the image recipes")
		}
		return bin, "", nil
	}
	self, root, err := a.sourceTree()
	if err != nil {
		return "", "", err
	}
	bin := filepath.Join(filepath.Dir(self), "smith-imagebuild")
	if _, err := os.Stat(bin); err != nil {
		return "", "", ops.New(ops.CategoryPrecondition, "smith-imagebuild is not next to "+self+"; a tarball install builds the image from the extracted release or the source tree").
			WithRemediation("run `smith install --only image` with the bin/smith of the extracted release (or of the source tree, after task build), or build by hand there: bin/smith-imagebuild interactive, then smith image import REF --from-docker " + endpoint)
	}
	if st, err := os.Stat(filepath.Join(root, "images", images.RecipeInteractive)); err != nil || !st.IsDir() {
		return "", "", ops.New(ops.CategoryPrecondition, "no image recipes under "+filepath.Join(root, "images")+"; smith-imagebuild needs the release or source tree it came with").
			WithRemediation("run `smith install --only image` with the bin/smith of the extracted release or of the source tree")
	}
	return bin, root, nil
}

// sourceTree returns this smith binary, symlinks resolved, and the directory
// above its own: the root of the source tree when it is a build tree's
// bin/smith (task build), and /usr/local for an installed tarball smith.
func (a *app) sourceTree() (self, root string, err error) {
	self, err = a.env().self()
	if err != nil {
		return "", "", ops.Wrap(ops.CategoryInternal, err, "cannot locate this smith binary")
	}
	if resolved, err := filepath.EvalSymlinks(self); err == nil {
		self = resolved
	}
	return self, filepath.Dir(filepath.Dir(self)), nil
}

// treeLockPath is the version lock of the source tree this smith was built
// in, or "" when it does not run from one (an installed smith).
func (a *app) treeLockPath() string {
	_, root, err := a.sourceTree()
	if err != nil {
		return ""
	}
	p := filepath.Join(root, "images", "versions.lock.yaml")
	if st, err := os.Stat(p); err != nil || !st.Mode().IsRegular() {
		return ""
	}
	return p
}

// installDistDir is where a tarball install takes the smith binaries from;
// "" leaves it to the directory of this executable. An explicit --dist
// wins, and applying a reviewed plan keeps that plan's directory so the
// hash still matches. A new plan made by a smith that runs from a source
// tree takes that tree's bin/, as it takes that tree's lock: the directory
// remembered from the last install may be another tree, and would pair its
// old binaries with this tree's lock. Only an installed smith reuses it.
func (a *app) installDistDir(explicit string, apply bool, saved *reviewedPlan) string {
	if explicit != "" {
		return explicit
	}
	if !apply && a.treeLockPath() != "" {
		if self, _, err := a.sourceTree(); err == nil {
			return filepath.Dir(self)
		}
	}
	if saved != nil {
		return saved.DistDir
	}
	return ""
}

// importFromDocker is `smith image import REF --from-docker ENDPOINT`.
func (a *app) importFromDocker(ctx context.Context, ref, endpoint string) error {
	src, cleanup, err := a.imageSource(ctx, ref, endpoint, "")
	if err != nil {
		return err
	}
	defer cleanup()
	_, err = a.uploadImage(ctx, src, "", func(res *controlapi.ImageImportResult) string {
		refs := append([]string(nil), res.Refs...)
		sort.Strings(refs)
		if res.Tagged {
			return "the runtime daemon already had this image; moved " + strings.Join(refs, ", ") + " to it"
		}
		return "imported " + strings.Join(refs, ", ") + " (" + ui.Bytes(res.Bytes) + ")"
	})
	if err != nil {
		return err
	}
	a.out().Detail("sandboxes can now be created with it")
	return nil
}

// vmImagePhase builds and imports the guest image of the VM backend
// (ADR-0037 D2) when the daemon's guest image store lacks the lock's tag or
// holds one built from other inputs. The build is a QEMU boot of the pinned
// Ubuntu cloud image as this account, so it needs /dev/kvm; without it the
// step is left for later and named.
func (a *app) vmImagePhase(ctx context.Context, f setupFlags, lockPath string, lock *imagelock.Lock) ([]ui.NextItem, error) {
	env := a.env()
	u := a.out()
	ref := images.DefaultTag(lock, images.RecipeVM)
	later := []ui.NextItem{{Command: "smith install --only image", What: "build and import the guest image of the VM backend"}}
	status, err := a.imageStatus(ctx, ref)
	if err != nil {
		return nil, err
	}
	if status.Present {
		u.Info(ref + " is in the guest image store, digest " + shortID(status.Digest))
		rep, err := a.imageInputsFor(ctx, lockPath, f.allowUnpinned, images.RecipeVM)
		switch {
		case err != nil:
			e := ops.Coerce(err)
			u.Note("cannot compare it with this build, so it stays as it is: " + e.Message)
			return later, nil
		case status.Inputs[images.InputsLabel] == rep.Inputs.Digest:
			u.Info("it matches this build; nothing to build")
			return nil, nil
		case rep.Refused != "":
			u.Note("it needs a new build, but smith-imagebuild refuses it: the helper binaries are not pinned in the image lock; the image stays as it is")
			return []ui.NextItem{{Command: "smith install --only image --allow-unpinned-helpers", What: "build the development guest image; it records the gap"}}, nil
		default:
			u.Info("it needs a new build: it was built from other inputs (" + shortID(status.Inputs[images.InputsLabel]) + " instead of " + shortID(rep.Inputs.Digest) + ")")
		}
	} else {
		u.Info(ref + " is not in the guest image store yet")
	}
	if kvm, err := os.OpenFile("/dev/kvm", os.O_RDWR, 0); err != nil {
		u.Note("skipping the guest image build: /dev/kvm is not usable by this account (" + err.Error() + ")")
		u.Detail("the build boots the pinned Ubuntu cloud image under KVM as your account; join the kvm group (a new login is needed) or reboot into the installed kernel, then run the command below")
		return later, nil
	} else {
		_ = kvm.Close()
	}
	bin, dir, err := a.imageBuilderBinary("")
	if err != nil {
		return nil, err
	}
	outDir, err := vmBuildDir()
	if err != nil {
		return nil, err
	}
	argv := []string{bin, "--lock", lockPath, "--out", outDir, "--replace"}
	if f.allowUnpinned {
		argv = append(argv, "--allow-unpinned-helpers")
	}
	argv = append(argv, images.RecipeVM)
	u.Info("building the guest image with a QEMU build boot as your account; this takes minutes")
	u.Detail(strings.Join(argv, " "))
	out := a.childWriter()
	tail := &tailBuffer{max: 64 << 10}
	t := u.Begin("building " + ref)
	err = env.runBuild(ctx, argv, dir, io.MultiWriter(out, tail))
	out.Close(err != nil)
	if err != nil {
		t.Fail("")
		output := tail.String()
		if !f.allowUnpinned && (strings.Contains(output, "smith-helpers") || strings.Contains(output, "allow-unpinned-helpers")) {
			return nil, ops.Wrap(ops.CategoryPrecondition, err, "smith-imagebuild refused: the helper binaries are not pinned in the image lock").
				WithRemediation(unpinnedRemediation)
		}
		return nil, ops.Wrap(ops.CategoryBackend, err, "smith-imagebuild vm failed").
			WithRemediation("fix the cause shown above and run `smith install --only image`")
	}
	t.Done("built " + ref)
	src, cleanup, err := a.vmImageSource(outDir, "")
	if err != nil {
		return nil, err
	}
	defer cleanup()
	if _, err := a.uploadImage(ctx, src, controlapi.ImageKindVM, func(res *controlapi.ImageImportResult) string {
		return "stored " + ref + " (" + ui.Bytes(res.Bytes) + ")"
	}); err != nil {
		return nil, err
	}
	_ = os.RemoveAll(outDir)
	return nil, nil
}

// toolsGenerationPhase gives the VM backend its first tools generation. A
// guest image holds no Claude Code, Codex or Herdr: a VM sandbox gets them
// from a generation on the host that the image refresh builds (ADR-0037
// D7), and the install runs that refresh only after it imported a new
// container image. A host whose container image was current when the VM
// backend was switched on, or whose daily refresh is off, would end the
// install without one.
func (a *app) toolsGenerationPhase(ctx context.Context) []ui.NextItem {
	cl, err := a.connect(ctx)
	if err != nil {
		a.out().Note("cannot ask smithd about the VM tools generation: " + ops.Coerce(err).Message)
		return []ui.NextItem{toolsGenerationRetry}
	}
	defer cl.close()
	return a.firstToolsGeneration(ctx, cl)
}

// toolsGenerationRetry is the command left for the operator when the
// install could not build the first tools generation.
var toolsGenerationRetry = ui.NextItem{Command: "smith image refresh", What: "build the first tools generation of the VM backend; VM sandboxes have no agent until then"}

// firstToolsGeneration builds the tools generation when smithd has none,
// with a refresh that leaves the container image alone, so it also runs
// while the daily refresh is off. A generation that exists is left to the
// refresh. A failure does not fail the install; the command is left for
// the operator.
func (a *app) firstToolsGeneration(ctx context.Context, cl *client) []ui.NextItem {
	u := a.out()
	st, err := core.ImageStatus(ctx, cl.Session, 0)
	if err != nil {
		u.Note("cannot ask smithd about the VM tools generation: " + ops.Coerce(err).Message)
		return []ui.NextItem{toolsGenerationRetry}
	}
	switch {
	case st.Tools != nil:
		u.Info("VM tools generation " + st.Tools.Generation + " is in place (" + toolsVersions(st.Tools.Components) + "); nothing to build")
		return nil
	case st.ToolsError == "":
		// The configuration switches the VM backend on and the daemon does
		// not know it: it started before the change.
		u.Note("smithd runs without the VM backend, so it builds no tools generation")
		u.Detail("`sudo systemctl restart smithd.service` starts it with the current configuration")
		return []ui.NextItem{toolsGenerationRetry}
	}
	u.Info("the VM backend has no tools generation yet; VM sandboxes get Claude Code, Codex and Herdr from it")
	var res controlapi.ImageRefreshResult
	const step = "building the first VM tools generation"
	t := u.Begin(step)
	err = cl.call(ctx, controlapi.MethodImageRefresh, controlapi.ImageRefreshParams{ToolsOnly: true}, &res, func(p control.Progress) {
		t.Update(p.Message)
	}, 35*time.Minute)
	switch {
	case err != nil:
		t.Fail(step)
		u.Note("the tools generation was not built: " + ops.Coerce(err).Message)
		return []ui.NextItem{toolsGenerationRetry}
	case res.Tools == nil || res.Tools.Error != "" || res.Tools.Generation == "":
		t.Fail(step)
		reason := "smithd answered without one"
		if res.Tools != nil && res.Tools.Error != "" {
			reason = res.Tools.Error
		}
		u.Note("the tools generation was not built: " + reason)
		return []ui.NextItem{toolsGenerationRetry}
	}
	t.Done("VM tools generation " + res.Tools.Generation + " is current (" + toolsVersions(res.Tools.Components) + ")")
	return nil
}

// vmBuildDir is where the install builds the guest image before the import:
// under the user cache directory, because the rootfs is gigabytes and /tmp
// is a RAM disk on many hosts.
func vmBuildDir() (string, error) {
	cache, err := os.UserCacheDir()
	if err != nil {
		cache = os.TempDir()
	}
	dir := filepath.Join(cache, paths.DirName, "images", "vm-build")
	if err := os.MkdirAll(filepath.Dir(dir), 0o700); err != nil {
		return "", ops.Wrap(ops.CategoryInternal, err, "cannot create "+filepath.Dir(dir))
	}
	return dir, nil
}
