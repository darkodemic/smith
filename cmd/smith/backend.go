package main

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"os/user"
	"strconv"
	"strings"
	"syscall"
	"time"

	core "github.com/darkodemic/smith/internal/client"

	imagefiles "github.com/darkodemic/smith/images"
	"github.com/darkodemic/smith/internal/backend"
	"github.com/darkodemic/smith/internal/backend/docker"
	"github.com/darkodemic/smith/internal/config"
	"github.com/darkodemic/smith/internal/controlapi"
	"github.com/darkodemic/smith/internal/doctor"
	"github.com/darkodemic/smith/internal/hostfacts"
	"github.com/darkodemic/smith/internal/images"
	"github.com/darkodemic/smith/internal/ops"
)

// proberFor builds the doctor's backend prober from the configuration: the
// endpoint and expected daemon UID are derived from the runtime account, so a
// rootful or foreign daemon shows up as a failed check rather than a false
// PASS.
func proberFor(cfg *config.Config) doctor.Prober {
	if cfg == nil {
		return nil
	}
	return doctor.ProberFunc(func(ctx context.Context) (backend.Capabilities, error) {
		endpoint, uid, err := docker.ResolveEndpoint(cfg.Runtime.Account, cfg.Runtime.DockerEndpoint)
		if err != nil {
			return backend.Capabilities{}, err
		}
		be, err := docker.New(docker.Options{Endpoint: endpoint, ExpectedDaemonUID: uid, StateDir: cfg.Runtime.StateDir})
		if err != nil {
			return backend.Capabilities{}, err
		}
		return be.Probe(ctx)
	})
}

// daemonProberFor asks the running daemon what backend it probed. In a
// production install the runtime account's docker socket is private to that
// account, so this is the only view an operator can get; the daemon answers
// it even while it is still reconciling, because system.info reads nothing
// but the capabilities it probed at start and its configuration.
//
// It is strictly optional: a daemon that is down, or a caller not yet in the
// control group, leaves the doctor with its own probe.
func (a *app) daemonProberFor(cfg *config.Config) doctor.Prober {
	if cfg == nil {
		return nil
	}
	return doctor.ProberFunc(func(ctx context.Context) (backend.Capabilities, error) {
		ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		cl, err := a.connect(ctx)
		if err != nil {
			return backend.Capabilities{}, err
		}
		defer cl.close()
		info, err := core.SystemInfo(ctx, cl.Session, 5*time.Second)
		if err != nil {
			return backend.Capabilities{}, err
		}
		return backend.Capabilities{
			Backend: info.Backend, ServerVersion: info.ServerVersion, APIVersion: info.APIVersion,
			Rootless: info.Rootless, DaemonUID: info.DaemonUID, CgroupVersion: info.CgroupVersion,
			CgroupDriver: info.CgroupDriver, StorageDriver: info.StorageDriver, SupportsPause: info.SupportsPause,
		}, nil
	})
}

// daemonBackendsFor asks the running daemon which backends it probed at
// start, for the doctor's VM backend row.
func (a *app) daemonBackendsFor() func(context.Context) ([]doctor.BackendInfo, error) {
	return func(ctx context.Context) ([]doctor.BackendInfo, error) {
		ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		cl, err := a.connect(ctx)
		if err != nil {
			return nil, err
		}
		defer cl.close()
		info, err := core.SystemInfo(ctx, cl.Session, 5*time.Second)
		if err != nil {
			return nil, err
		}
		out := make([]doctor.BackendInfo, 0, len(info.Backends))
		for _, b := range info.Backends {
			out = append(out, doctor.BackendInfo{Name: b.Name, ServerVersion: b.ServerVersion})
		}
		return out, nil
	}
}

// refreshStatusFor asks the running daemon about the image refresh for the
// doctor's image-refresh row; a daemon that does not answer leaves the row
// out.
func (a *app) refreshStatusFor() func(context.Context) (doctor.RefreshStatus, error) {
	return func(ctx context.Context) (doctor.RefreshStatus, error) {
		ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		cl, err := a.connect(ctx)
		if err != nil {
			return doctor.RefreshStatus{}, err
		}
		defer cl.close()
		st, err := core.ImageStatus(ctx, cl.Session, 10*time.Second)
		if err != nil {
			return doctor.RefreshStatus{}, err
		}
		at := func(t *time.Time) time.Time {
			if t == nil {
				return time.Time{}
			}
			return *t
		}
		return doctor.RefreshStatus{Enabled: st.Enabled, LastAttempt: at(st.LastAttempt), LastSuccess: at(st.LastSuccess), NextRun: at(st.NextRun),
			LastResult: st.LastResult, LastError: st.LastError, PolicyError: st.PolicyError, ImageError: st.ImageError, ToolsError: st.ToolsError, ToolsGeneration: toolsGenerationName(st.Tools)}, nil
	}
}

// legacyInstanceFor asks the running daemon how many resources still carry
// the legacy instance label, for the doctor's row (T-0019); a daemon that
// does not answer leaves the row out.
func (a *app) legacyInstanceFor() func(context.Context) (doctor.LegacyInstance, error) {
	return func(ctx context.Context) (doctor.LegacyInstance, error) {
		ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		cl, err := a.connect(ctx)
		if err != nil {
			return doctor.LegacyInstance{}, err
		}
		defer cl.close()
		var res controlapi.LegacyInstanceResult
		if err := cl.call(ctx, controlapi.MethodSystemLegacy, nil, &res, nil, 10*time.Second); err != nil {
			return doctor.LegacyInstance{}, err
		}
		return doctor.LegacyInstance{Supported: res.Supported, Containers: res.Containers, Volumes: res.Volumes}, nil
	}
}

// managedSettingsFor asks the running daemon about Claude Code's managed
// settings file in the configured image (T-0025), for the doctor's
// managed-settings rows; the expected digest is the repository's copy this
// binary carries. A daemon that does not answer leaves the rows out.
func (a *app) managedSettingsFor(deep bool) func(context.Context) (doctor.ManagedSettings, error) {
	return func(ctx context.Context) (doctor.ManagedSettings, error) {
		timeout := 10 * time.Second
		if deep {
			timeout = time.Minute
		}
		ctx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		cl, err := a.connect(ctx)
		if err != nil {
			return doctor.ManagedSettings{}, err
		}
		defer cl.close()
		var res controlapi.ManagedSettingsResult
		if err := cl.call(ctx, controlapi.MethodSystemManaged, controlapi.ManagedSettingsParams{Deep: deep}, &res, nil, timeout); err != nil {
			return doctor.ManagedSettings{}, err
		}
		return doctor.ManagedSettings{Supported: res.Supported, Image: res.Image, ImageID: res.ImageID, Label: res.Label,
			Expected: imagefiles.ManagedSettingsDigest(), Deep: res.Deep, Files: res.Files}, nil
	}
}

// sliceProperties reads the effective resource properties of a systemd
// slice. Any account may read them, so the aggregate limits can be verified
// against what systemd applies rather than restated from the configuration.
func sliceProperties(slice string) (map[string]string, error) {
	names := []string{"CPUWeight", "MemoryHigh", "MemoryMax", "TasksMax"}
	argv := append([]string{"show", slice}, func() []string {
		var flags []string
		for _, n := range names {
			flags = append(flags, "-p", n)
		}
		return flags
	}()...)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "systemctl", argv...).Output()
	if err != nil {
		return nil, err
	}
	props := map[string]string{}
	for _, line := range strings.Split(string(out), "\n") {
		name, value, ok := strings.Cut(strings.TrimSpace(line), "=")
		if ok {
			props[name] = value
		}
	}
	return props, nil
}

// dirOwner stats a directory for the doctor. A stat succeeds through a
// traversable parent even when the directory itself cannot be listed, which
// is exactly the case for the egress token directory.
func dirOwner(path string) (doctor.DirOwner, error) {
	st, err := os.Stat(path)
	if err != nil {
		return doctor.DirOwner{}, err
	}
	out := doctor.DirOwner{IsDir: st.IsDir(), Mode: st.Mode()}
	if sys, ok := st.Sys().(*syscall.Stat_t); ok {
		out.UID, out.GID = sys.Uid, sys.Gid
	}
	return out, nil
}

// fileExists is the doctor's view of the filesystem for the package-mode
// install check.
func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// binaryVersion runs an installed daemon with --version so doctor can tell a
// package upgrade that replaced smith but not smithd, or the other way round.
// A daemon that hangs on the flag would hang doctor, hence the timeout; PATH
// is fixed because the daemon must not pick up anything from the operator's
// environment for this.
func binaryVersion(ctx context.Context, path string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, "--version")
	cmd.Env = []string{"PATH=/usr/bin:/bin"}
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// unitActive is the doctor's view of a system unit's state, through the same
// `systemctl is-active` probe hostfacts uses for the user managers.
func unitActive(ctx context.Context) func(unit string) hostfacts.TriState {
	c := hostfacts.Default()
	return func(unit string) hostfacts.TriState { return c.UnitActive(ctx, unit) }
}

// lookupGroupID resolves a group name to its numeric ID.
func lookupGroupID(name string) (uint32, error) {
	g, err := user.LookupGroup(name)
	if err != nil {
		return 0, err
	}
	gid, err := strconv.ParseUint(g.Gid, 10, 32)
	if err != nil {
		return 0, err
	}
	return uint32(gid), nil
}

// imageBuilder probes the operator's own rootless Docker daemon, the one
// smith-imagebuild builds into (ADR-0017 D5), with the same checks the build
// applies: the socket must belong to the operator and the daemon must run
// rootless. Under sudo the operator is SUDO_USER, otherwise the current user.
func imageBuilder(ctx context.Context) (doctor.BuilderDaemon, error) {
	u, err := user.Current()
	if err != nil {
		return doctor.BuilderDaemon{}, ops.Wrap(ops.CategoryInternal, err, "cannot resolve the current user")
	}
	if u.Uid == "0" {
		su := os.Getenv("SUDO_USER")
		if su == "" {
			return doctor.BuilderDaemon{Account: "root"}, ops.New(ops.CategoryInvalidInput, "running as root without SUDO_USER, so the operator's account is unknown; run smith doctor as the operator")
		}
		if u, err = user.Lookup(su); err != nil {
			return doctor.BuilderDaemon{Account: su}, ops.Wrap(ops.CategoryInternal, err, "cannot resolve SUDO_USER "+su)
		}
	}
	uid, err := strconv.Atoi(u.Uid)
	if err != nil {
		return doctor.BuilderDaemon{Account: u.Username}, ops.Wrap(ops.CategoryInternal, err, "unexpected uid "+u.Uid)
	}
	d := doctor.BuilderDaemon{Account: u.Username, UID: uid, Endpoint: "unix:///run/user/" + u.Uid + "/docker.sock"}
	be, err := docker.New(docker.Options{Endpoint: d.Endpoint, ExpectedDaemonUID: uid, StateDir: os.TempDir()})
	if err != nil {
		return d, err
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	caps, err := be.Probe(ctx)
	if err != nil {
		return d, err
	}
	d.ServerVersion = caps.ServerVersion
	return d, nil
}

func toolsGenerationName(t *controlapi.ToolsGenerationStatus) string {
	if t == nil {
		return ""
	}
	return t.Generation
}

// buildInputsFor asks smith-imagebuild, quietly, for the inputs digest an
// image build of a recipe would have with this installation; doctor
// compares it with the stored guest image. Unpinned helpers are allowed
// here on purpose: the question is what the image would be made of, not
// whether the lock permits the build.
func (a *app) buildInputsFor(lockPath string) func(context.Context, string) (string, error) {
	return func(ctx context.Context, recipe string) (string, error) {
		bin, dir, err := a.imageBuilderBinary("")
		if err != nil {
			return "", err
		}
		ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
		defer cancel()
		stdout, err := a.env().runOutput(ctx, []string{bin, "--lock", lockPath, "--allow-unpinned-helpers", "--print-inputs", recipe}, dir, io.Discard)
		if err != nil {
			return "", ops.Wrap(ops.CategoryBackend, err, "smith-imagebuild --print-inputs failed")
		}
		var rep images.InputsReport
		if err := json.Unmarshal(stdout, &rep); err != nil || rep.Inputs.Digest == "" {
			return "", ops.New(ops.CategoryPrecondition, "smith-imagebuild printed no image inputs")
		}
		return rep.Inputs.Digest, nil
	}
}
