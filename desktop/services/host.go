package services

import (
	"context"
	"sync"

	"github.com/darkodemic/smith/internal/client"
)

// Host is what the Host screen calls. What it reads is the daemon's own
// description; what it changes is the daemon's own maintenance (what no
// sandbox refers to, the comparison with the backend, the image refresh).
// The host configuration is not among it: `smith install` writes that as
// root, and this application has the operator's rights, not root's
// (ADR-0041 question 6).
type Host struct {
	core    *Core
	confirm Confirmer
	refresh refreshes
	// collecting is held while a removal of unreferenced resources runs.
	collecting sync.Mutex
}

// NewHost returns the Host service over core; confirm asks the person in a
// native dialog before unreferenced resources are removed.
func NewHost(core *Core, confirm Confirmer) *Host { return &Host{core: core, confirm: confirm} }

// Info returns the daemon's and the backends' description and the state of
// the sandbox image.
func (h *Host) Info() (HostInfo, error) {
	ctx, cancel := context.WithTimeout(context.Background(), callTimeout)
	defer cancel()
	s, err := h.core.open(ctx)
	if err != nil {
		return HostInfo{}, fail(err)
	}
	defer s.Close()
	info, err := client.SystemInfo(ctx, s, 0)
	if err != nil {
		return HostInfo{}, fail(err)
	}
	// The target is the snapshot's; its Problem is a pointer the snapshot
	// shares with the window's event queue, so this value gets its own copy
	// before it is cleaned.
	target := h.core.Snapshot().Target
	if target.Problem != nil {
		p := *target.Problem
		target.Problem = &p
	}
	out := HostInfo{
		Target: target, Version: info.Version, StateDir: info.StateDir,
		ControlSocket: info.ControlSocket, RuntimeAccount: info.RuntimeAccount, Backends: []BackendInfo{},
	}
	if out.Target.Kind == "local" {
		out.ConfigPath = h.core.opts.ConfigPath
		if out.ConfigPath == "" {
			out.ConfigPath = client.DefaultConfigPath()
		}
	}
	for _, b := range info.Backends {
		detail := b.StorageDriver
		if !b.SupportsPause {
			if detail != "" {
				detail += ", "
			}
			detail += "no pause"
		}
		out.Backends = append(out.Backends, BackendInfo{Name: b.Name, ServerVersion: b.ServerVersion, Detail: detail})
	}
	if len(out.Backends) == 0 && info.Backend != "" {
		// A daemon older than the backend list describes its one backend
		// in the top-level fields.
		out.Backends = append(out.Backends, BackendInfo{Name: info.Backend, ServerVersion: info.ServerVersion, Detail: info.StorageDriver})
	}
	st, err := client.ImageStatus(ctx, s, 0)
	if err != nil {
		out.ImageProblem = problemOf(err)
	} else {
		img := &ImageInfo{
			Ref: st.Ref, ImageID: st.ImageID, RefreshedAt: st.RefreshedAt, RefreshEnabled: st.Enabled, Window: st.Window,
			LastAttempt: st.LastAttempt, LastSuccess: st.LastSuccess, LastResult: st.LastResult, LastError: st.LastError,
			NextRun: st.NextRun, FailingSince: st.FailingSince, OlderSandboxes: st.OlderSandboxes, ImageError: st.ImageError,
			Components: []ImageComponent{},
		}
		for _, c := range st.Components {
			img.Components = append(img.Components, ImageComponent{Name: c.Component, Base: c.Base, Current: c.Current, Follow: c.Follow, Channel: c.Channel})
		}
		out.Image = img
	}
	clean(&out)
	return out, nil
}
