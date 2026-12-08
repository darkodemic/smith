package daemon

import (
	"context"
	"strings"
	"time"

	"github.com/darkodemic/smith/internal/backend"
	"github.com/darkodemic/smith/internal/controlapi"
	"github.com/darkodemic/smith/internal/imagerefresh"
	"github.com/darkodemic/smith/internal/ops"
)

// listManagedScript prints the regular files under /etc/claude-code and its
// drop-in directory, one per line; nothing when the directory is absent.
const listManagedScript = `d=/etc/claude-code; [ -d "$d" ] || exit 0; for f in "$d"/* "$d"/managed-settings.d/*; do [ -f "$f" ] && printf '%s\n' "$f"; done; exit 0`

// managedSettings answers system.managed-settings (T-0025): the digest the
// full build under the configured image recorded for Claude Code's managed
// settings file, and with deep the files under /etc/claude-code, read in a
// throwaway container of the image with no network and no privileges.
func (d *Daemon) managedSettings(ctx context.Context, deep bool) (controlapi.ManagedSettingsResult, error) {
	refresher, ok := d.images.(backend.ImageRefresher)
	if !ok {
		return controlapi.ManagedSettingsResult{}, nil
	}
	ref := d.cfg.SandboxDefaults.Image
	st, err := imagerefresh.ReadImageState(ctx, refresher, ref)
	if err != nil {
		return controlapi.ManagedSettingsResult{}, err
	}
	res := controlapi.ManagedSettingsResult{Supported: true, Image: ref, ImageID: st.ImageID, Label: st.ManagedSettings}
	if !deep {
		return res, nil
	}
	code, out, err := refresher.RunImageOffline(ctx, ref, []string{"/bin/sh", "-c", listManagedScript}, 30*time.Second)
	if err != nil {
		return controlapi.ManagedSettingsResult{}, ops.Wrap(ops.CategoryBackend, err, "cannot list /etc/claude-code in "+ref)
	}
	if code != 0 {
		return controlapi.ManagedSettingsResult{}, ops.Newf(ops.CategoryBackend, "listing /etc/claude-code in %s exited %d: %s", ref, code, strings.TrimSpace(string(out)))
	}
	res.Deep = true
	for _, line := range strings.Split(string(out), "\n") {
		if line = strings.TrimSpace(line); line != "" {
			res.Files = append(res.Files, line)
		}
	}
	return res, nil
}
