package docker

import (
	"context"
	"strconv"
	"strings"
	"time"

	"github.com/darkodemic/smith/internal/backend"
	"github.com/darkodemic/smith/internal/backend/docker/engine"
	"github.com/darkodemic/smith/internal/ops"
)

// initScript runs as container root in a short-lived helper without network.
// Each argument is "mountpath:seedname". An empty volume is seeded from the
// image and handed over to the sandbox UID/GID recursively (the seed files
// are root-owned in the image); a volume that already has content only gets
// its root chowned and nothing inside is touched (A44). The script is a
// constant and receives paths only as positional arguments, never by
// interpolation.
const initScript = `set -eu
uid="$1"; gid="$2"; shift 2
for pair in "$@"; do
  mount="${pair%%:*}"; seed="${pair#*:}"
  [ -d "$mount" ] || { echo "missing mount $mount" >&2; exit 2; }
  if [ -e "$mount/.smith-initialized" ]; then
    continue
  fi
  if [ -z "$(ls -A "$mount")" ]; then
    if [ -d "/opt/smith/seed/$seed" ]; then
      cp -a "/opt/smith/seed/$seed/." "$mount/"
    fi
    chown -R "$uid:$gid" "$mount"
  else
    chown "$uid:$gid" "$mount"
  fi
  : > "$mount/.smith-initialized"
  chown "$uid:$gid" "$mount/.smith-initialized"
done
`

// InitVolumes prepares freshly created volumes: ownership of the volume root
// and one-time seeding from /opt/smith/seed/<name>. Only the named volumes
// are mounted into the helper; the helper has no network and drops every
// capability except the ones needed to change ownership.
func (b *Backend) InitVolumes(ctx context.Context, spec backend.SandboxSpec, names []string) error {
	if len(names) == 0 {
		return nil
	}
	if err := b.ensureProbed(ctx); err != nil {
		return err
	}
	if err := validateIdentity(spec); err != nil {
		return err
	}
	image, err := b.ResolveImage(ctx, spec.Image)
	if err != nil {
		return err
	}
	wanted := map[string]bool{}
	for _, n := range names {
		wanted[n] = true
	}
	var mounts []engine.Mount
	args := []string{"1000", "1000"}
	for _, v := range spec.Volumes {
		if !wanted[v.Name] {
			continue
		}
		if err := validateVolume(v); err != nil {
			return err
		}
		vol, err := b.client.VolumeInspect(ctx, v.Name)
		if err != nil {
			return err
		}
		if vol.Labels[LabelSandbox] != spec.SandboxID {
			return ops.Newf(ops.CategoryPolicy, "volume %q does not belong to sandbox %q", v.Name, spec.SandboxID)
		}
		mounts = append(mounts, engine.Mount{Type: "volume", Source: v.Name, Target: v.MountPath, VolumeOptions: &engine.VolumeOptions{NoCopy: true}})
		args = append(args, v.MountPath+":"+seedName(v.MountPath))
	}
	if len(mounts) == 0 {
		return nil
	}
	labels := b.sandboxLabels(spec.SandboxID, RoleHelper)
	labels[LabelRun] = spec.RunID
	req := engine.ContainerCreateRequest{
		User:       "0:0",
		Image:      image,
		Entrypoint: []string{"/bin/sh", "-c", initScript, "smith-volume-init"},
		Cmd:        args,
		Labels:     labels,
		HostConfig: engine.HostConfig{
			Mounts:          mounts,
			NetworkMode:     "none",
			CapDrop:         []string{"ALL"},
			CapAdd:          []string{"CHOWN", "DAC_OVERRIDE", "DAC_READ_SEARCH", "FOWNER"},
			SecurityOpt:     []string{"no-new-privileges:true"},
			ReadonlyRootfs:  true,
			Tmpfs:           map[string]string{"/tmp": "rw,nosuid,nodev,size=16m"},
			IpcMode:         "private",
			CgroupnsMode:    "private",
			RestartPolicy:   engine.RestartPolicy{Name: "no"},
			PublishAllPorts: false,
			Devices:         []any{},
			PortBindings:    map[string]any{},
			Binds:           []string{},
		},
	}
	pids := int64(64)
	req.HostConfig.PidsLimit = &pids
	req.HostConfig.Memory = 128 << 20
	req.HostConfig.MemorySwap = 128 << 20

	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	resp, err := b.client.ContainerCreate(ctx, initHelperName(spec.SandboxID, time.Now()), req)
	if err != nil {
		return err
	}
	defer func() {
		rmCtx, rmCancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer rmCancel()
		_ = b.client.ContainerRemove(rmCtx, resp.ID, true)
	}()
	if err := b.client.ContainerStart(ctx, resp.ID); err != nil {
		return err
	}
	code, err := b.client.ContainerWait(ctx, resp.ID)
	if err != nil {
		return err
	}
	if code != 0 {
		stdout, stderr, _ := b.client.ContainerLogs(ctx, resp.ID, 64<<10)
		return ops.Newf(ops.CategoryBackend, "volume initialization exited with %d: %s", code, strings.TrimSpace(string(stderr)+string(stdout)))
	}
	return nil
}

// initHelperName names the helper after the sandbox and the moment, so that
// concurrent creates never collide on a fixed name and a stale helper can
// never block the next one.
func initHelperName(sandboxID string, at time.Time) string {
	short := sanitizeName(sandboxID)
	if len(short) > 8 {
		short = short[:8]
	}
	return "smith-init-" + short + "-" + strconv.FormatInt(at.UnixNano(), 36)
}

// seedName maps a mount path to its seed directory under /opt/smith/seed:
// /workspace -> workspace, /home/dev -> home-dev, /cache -> cache.
func seedName(mountPath string) string {
	return strings.Trim(strings.ReplaceAll(mountPath, "/", "-"), "-")
}
