package docker

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"io"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/darkodemic/smith/internal/backend"
	"github.com/darkodemic/smith/internal/backend/docker/engine"
	"github.com/darkodemic/smith/internal/ops"
)

// RoleRefreshCheck labels the throwaway containers of the image refresh's
// smoke test, so that a crash in between leaves something gc can name.
const RoleRefreshCheck = "refresh-check"

// smokeOutputLimit caps what a smoke test may print.
const smokeOutputLimit = 4 << 20

// ImageLabels implements backend.ImageRefresher.
func (b *Backend) ImageLabels(ctx context.Context, ref string) (string, map[string]string, error) {
	if err := b.ensureProbed(ctx); err != nil {
		return "", nil, err
	}
	img, err := b.client.ImageInspect(ctx, ref)
	if err != nil {
		if engine.IsNotFound(err) {
			return "", nil, ops.Newf(ops.CategoryNotFound, "image %q is not present on the rootless daemon", ref)
		}
		return "", nil, err
	}
	return img.ID, img.Labels(), nil
}

// RoleRefreshCommit labels the never-started container the image refresh
// copies its files into before the commit.
const RoleRefreshCommit = "refresh-commit"

// CommitLayer implements backend.ImageRefresher.
func (b *Backend) CommitLayer(ctx context.Context, base, dir string, files io.Reader, labels map[string]string, ref string) (string, error) {
	if err := b.ensureProbed(ctx); err != nil {
		return "", err
	}
	if !imageTagRE.MatchString(ref) {
		return "", ops.Newf(ops.CategoryInvalidInput, "image tag %q is not a valid repository:tag", ref)
	}
	// A commit container a crashed smithd left behind goes first; at most
	// one refresh runs at a time, so none of these is in use.
	own := map[string]string{LabelInstance: b.opts.InstanceID, LabelRole: RoleRefreshCommit}
	if stale, err := b.client.ContainerList(ctx, own); err == nil {
		for _, c := range stale {
			_ = b.client.ContainerRemove(ctx, c.ID, true)
		}
	}
	suffix := make([]byte, 6)
	if _, err := rand.Read(suffix); err != nil {
		return "", ops.Wrap(ops.CategoryInternal, err, "container name")
	}
	created, err := b.client.ContainerCreate(ctx, "smith-refresh-commit-"+hex.EncodeToString(suffix), engine.ContainerCreateRequest{
		Image:      base,
		Labels:     own,
		HostConfig: engine.HostConfig{NetworkMode: "none"},
	})
	if err != nil {
		return "", err
	}
	defer func() {
		rmCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		_ = b.client.ContainerRemove(rmCtx, created.ID, true)
	}()
	if err := b.client.ContainerExtract(ctx, created.ID, dir, files); err != nil {
		return "", err
	}
	all := map[string]string{LabelInstance: b.opts.InstanceID, LabelRole: "image"}
	for k, v := range labels {
		all[k] = v
	}
	keys := make([]string, 0, len(all))
	for k := range all {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	changes := make([]string, 0, len(keys))
	for _, k := range keys {
		changes = append(changes, "LABEL "+k+"="+strconv.Quote(all[k]))
	}
	i := strings.LastIndex(ref, ":")
	return b.client.ContainerCommit(ctx, created.ID, ref[:i], ref[i+1:], changes)
}

// RunImageOffline implements backend.ImageRefresher.
func (b *Backend) RunImageOffline(ctx context.Context, image string, argv []string, timeout time.Duration) (int, []byte, error) {
	if err := b.ensureProbed(ctx); err != nil {
		return 0, nil, err
	}
	if len(argv) == 0 {
		return 0, nil, ops.New(ops.CategoryInvalidInput, "no command to run")
	}
	// A smoke container a crashed smithd left behind goes first; at most
	// one refresh runs at a time, so none of these is in use.
	labels := map[string]string{LabelInstance: b.opts.InstanceID, LabelRole: RoleRefreshCheck}
	if stale, err := b.client.ContainerList(ctx, labels); err == nil {
		for _, c := range stale {
			_ = b.client.ContainerRemove(ctx, c.ID, true)
		}
	}
	suffix := make([]byte, 6)
	if _, err := rand.Read(suffix); err != nil {
		return 0, nil, ops.Wrap(ops.CategoryInternal, err, "container name")
	}
	pids := int64(256)
	noInit := false
	// /work is the only writable path, the home of the check's user, so the
	// tmpfs belongs to that user: Docker mounts it root-owned 0755 otherwise.
	req := engine.ContainerCreateRequest{
		Image:      image,
		Entrypoint: argv[:1],
		Cmd:        argv[1:],
		User:       "65534:65534",
		Env:        []string{"HOME=/work", "PATH=/usr/local/bin:/usr/bin:/bin"},
		WorkingDir: "/work",
		Labels:     labels,
		HostConfig: engine.HostConfig{
			NetworkMode:    "none",
			CapDrop:        []string{"ALL"},
			SecurityOpt:    []string{"no-new-privileges"},
			ReadonlyRootfs: true,
			Tmpfs:          map[string]string{"/work": "rw,nosuid,nodev,size=256m,uid=65534,gid=65534,mode=0700"},
			PidsLimit:      &pids,
			Memory:         1 << 30,
			Init:           &noInit,
		},
	}
	created, err := b.client.ContainerCreate(ctx, "smith-refresh-check-"+hex.EncodeToString(suffix), req)
	if err != nil {
		return 0, nil, err
	}
	defer func() {
		// Removal must happen even when ctx ran out.
		rmCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		_ = b.client.ContainerRemove(rmCtx, created.ID, true)
	}()
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	if err := b.client.ContainerStart(runCtx, created.ID); err != nil {
		return 0, nil, err
	}
	code, err := b.client.ContainerWait(runCtx, created.ID)
	if err != nil {
		return 0, nil, ops.Wrap(ops.CategoryBackend, err, "the check container did not finish within "+timeout.String())
	}
	stdout, stderr, err := b.client.ContainerLogs(ctx, created.ID, smokeOutputLimit)
	if err != nil {
		return code, nil, err
	}
	return code, append(stdout, stderr...), nil
}

// TagImage implements backend.ImageRefresher.
func (b *Backend) TagImage(ctx context.Context, image, ref string) error {
	if err := b.ensureProbed(ctx); err != nil {
		return err
	}
	if !imageTagRE.MatchString(ref) {
		return ops.Newf(ops.CategoryInvalidInput, "image tag %q is not a valid repository:tag", ref)
	}
	i := strings.LastIndex(ref, ":")
	return b.client.ImageTag(ctx, image, ref[:i], ref[i+1:])
}

// UntagImage implements backend.ImageRefresher.
func (b *Backend) UntagImage(ctx context.Context, ref string) error {
	if err := b.ensureProbed(ctx); err != nil {
		return err
	}
	if !imageTagRE.MatchString(ref) {
		return ops.Newf(ops.CategoryInvalidInput, "image tag %q is not a valid repository:tag", ref)
	}
	err := b.client.ImageRemove(ctx, ref, false)
	if engine.IsNotFound(err) {
		return nil
	}
	return err
}

// labelRefreshOf is the label every refreshed image carries; the
// imagerefresh package owns its meaning.
const labelRefreshOf = "smith.image.refresh-of"

// RefreshedImages implements backend.ImageRefresher.
func (b *Backend) RefreshedImages(ctx context.Context) ([]backend.ImageInfo, error) {
	if err := b.ensureProbed(ctx); err != nil {
		return nil, err
	}
	list, err := b.listImages(ctx, map[string]string{labelRefreshOf: ""})
	if err != nil {
		return nil, err
	}
	return imageInfos(list), nil
}

// labelRecipe is the label the Dockerfile of every full build has set
// since September 2026 (headless or interactive). A refreshed image
// inherits it from the build it was committed on, so the refresh-of label
// tells the two apart. The inputs label (images.InputsLabel) is newer,
// from T-0003, and the builds that predate it are exactly the ones gc has
// to find (T-0018).
const labelRecipe = "smith.image.recipe"

// UntaggedFullBuilds implements backend.FullBuildLister: the full builds
// (recipe label, no refresh-of label) that no tag names any more.
func (b *Backend) UntaggedFullBuilds(ctx context.Context) ([]backend.ImageInfo, error) {
	if err := b.ensureProbed(ctx); err != nil {
		return nil, err
	}
	list, err := b.listImages(ctx, map[string]string{labelRecipe: ""})
	if err != nil {
		return nil, err
	}
	var full []engine.ImageSummary
	for _, img := range list {
		if img.Labels[labelRefreshOf] != "" {
			continue
		}
		full = append(full, img)
	}
	var out []backend.ImageInfo
	for _, info := range imageInfos(full) {
		if len(info.Tags) == 0 {
			out = append(out, info)
		}
	}
	return out, nil
}

func imageInfos(list []engine.ImageSummary) []backend.ImageInfo {
	out := make([]backend.ImageInfo, 0, len(list))
	for _, img := range list {
		var tags []string
		for _, t := range img.RepoTags {
			if t != "<none>:<none>" {
				tags = append(tags, t)
			}
		}
		out = append(out, backend.ImageInfo{ID: img.ID, Tags: tags, Created: time.Unix(img.Created, 0), Size: img.Size, RefreshOf: img.Labels[labelRefreshOf]})
	}
	return out
}

// RemoveImage implements backend.ImageRefresher.
func (b *Backend) RemoveImage(ctx context.Context, id string) error {
	if err := b.ensureProbed(ctx); err != nil {
		return err
	}
	if !strings.HasPrefix(id, "sha256:") {
		return ops.Newf(ops.CategoryInvalidInput, "%q is not an image ID", id)
	}
	return b.client.ImageRemove(ctx, id, false)
}

var (
	_ backend.ImageRefresher  = (*Backend)(nil)
	_ backend.FullBuildLister = (*Backend)(nil)
)
