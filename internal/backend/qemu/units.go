package qemu

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/darkodemic/smith/internal/ops"
)

// systemd drives the user manager of the runtime account: every process of
// a runtime (virtiofsd per share, passt, QEMU) is a transient unit inside
// the sandbox's transient slice, so that the aggregate limits of the
// account's slice apply and a daemon restart leaves them alone (ADR-0037
// D5, ADR-0003 amendment). Run is injectable for tests.
type systemd struct {
	SystemdRun string
	Systemctl  string
	Env        []string
	Run        func(ctx context.Context, name string, args []string, env []string) ([]byte, error)
}

func (s systemd) run(ctx context.Context, name string, args ...string) ([]byte, error) {
	if s.Run != nil {
		return s.Run(ctx, name, args, s.Env)
	}
	cmd := exec.CommandContext(ctx, name, args...)
	if s.Env != nil {
		cmd.Env = s.Env
	}
	return cmd.CombinedOutput()
}

func (s systemd) systemdRun() string {
	if s.SystemdRun != "" {
		return s.SystemdRun
	}
	return "systemd-run"
}

func (s systemd) systemctl() string {
	if s.Systemctl != "" {
		return s.Systemctl
	}
	return "systemctl"
}

// ctl runs `systemctl --user ARGS`.
func (s systemd) ctl(ctx context.Context, args ...string) ([]byte, error) {
	return s.run(ctx, s.systemctl(), append([]string{"--user"}, args...)...)
}

// unitSpec describes one transient service of a runtime.
type unitSpec struct {
	Unit        string
	Slice       string
	Description string
	LogPath     string
	WorkingDir  string
	Argv        []string
	// Properties are extra unit properties (Key=Value).
	Properties []string
}

// start runs the unit through systemd-run. An existing unit of the same
// name is a leftover of an earlier generation of the same sandbox and is
// stopped first.
func (s systemd) start(ctx context.Context, u unitSpec) error {
	_, _ = s.ctl(ctx, "reset-failed", u.Unit)
	args := []string{"--user", "--quiet", "--collect", "--unit", u.Unit, "--description", u.Description,
		"--property", "Slice=" + u.Slice,
		"--property", "NoNewPrivileges=yes",
		"--property", "StandardOutput=append:" + u.LogPath,
		"--property", "StandardError=append:" + u.LogPath,
		"--setenv", "PATH=/usr/local/bin:/usr/bin:/bin",
	}
	if u.WorkingDir != "" {
		args = append(args, "--working-directory", u.WorkingDir)
	}
	for _, p := range u.Properties {
		args = append(args, "--property", p)
	}
	args = append(args, "--")
	args = append(args, u.Argv...)
	out, err := s.run(ctx, s.systemdRun(), args...)
	if err != nil && bytes.Contains(out, []byte("already exists")) {
		if _, serr := s.ctl(ctx, "stop", u.Unit); serr == nil {
			_, _ = s.ctl(ctx, "reset-failed", u.Unit)
			out, err = s.run(ctx, s.systemdRun(), args...)
		}
	}
	if err != nil {
		return ops.Wrap(ops.CategoryBackend, err, "cannot start "+u.Unit+": "+lastLine(out)).
			WithRemediation("check that the runtime account has a systemd user manager (`loginctl enable-linger`) and that " + u.Argv[0] + " is installed")
	}
	return nil
}

// setSliceLimits creates the sandbox slice with its limits; a transient
// slice exists as long as a unit runs in it.
func (s systemd) setSliceLimits(ctx context.Context, slice string, memoryMax int64, tasksMax int) error {
	out, err := s.ctl(ctx, "set-property", "--runtime", slice,
		"MemoryMax="+strconv.FormatInt(memoryMax, 10), "TasksMax="+strconv.Itoa(tasksMax))
	if err != nil {
		return ops.Wrap(ops.CategoryBackend, err, "cannot set the limits of "+slice+": "+lastLine(out))
	}
	return nil
}

// stopSlice stops every unit of the sandbox slice.
func (s systemd) stopSlice(ctx context.Context, slice string) error {
	out, err := s.ctl(ctx, "stop", slice)
	if err != nil && !bytes.Contains(out, []byte("not loaded")) {
		return ops.Wrap(ops.CategoryBackend, err, "cannot stop "+slice+": "+lastLine(out))
	}
	_, _ = s.ctl(ctx, "reset-failed", slice)
	return nil
}

// unitState is what `systemctl show` reports about a unit.
type unitState struct {
	Active   string // active, inactive, failed, activating, deactivating
	Sub      string // running, exited, failed, dead
	MainPID  int
	ExitCode int
	Result   string
	Loaded   bool
}

// show reads the state of one unit.
func (s systemd) show(ctx context.Context, unit string) (unitState, error) {
	out, err := s.ctl(ctx, "show", "-p", "ActiveState,SubState,MainPID,ExecMainStatus,Result,LoadState", "--", unit)
	if err != nil {
		return unitState{}, ops.Wrap(ops.CategoryBackend, err, "cannot read "+unit+": "+lastLine(out))
	}
	st := unitState{}
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		switch k {
		case "ActiveState":
			st.Active = v
		case "SubState":
			st.Sub = v
		case "MainPID":
			st.MainPID, _ = strconv.Atoi(v)
		case "ExecMainStatus":
			st.ExitCode, _ = strconv.Atoi(v)
		case "Result":
			st.Result = v
		case "LoadState":
			st.Loaded = v == "loaded"
		}
	}
	return st, nil
}

// waitInactive polls until the unit is inactive or failed, or the timeout
// passes.
func (s systemd) waitInactive(ctx context.Context, unit string, timeout time.Duration) (bool, error) {
	deadline := time.Now().Add(timeout)
	for {
		st, err := s.show(ctx, unit)
		if err != nil {
			return false, err
		}
		if st.Active == "inactive" || st.Active == "failed" || !st.Loaded {
			return true, nil
		}
		if time.Now().After(deadline) {
			return false, nil
		}
		select {
		case <-ctx.Done():
			return false, ctx.Err()
		case <-time.After(250 * time.Millisecond):
		}
	}
}

// cgroupPath returns the cgroup of a process, as /proc reports it, or "".
func cgroupPath(pid int) string {
	data, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/cgroup")
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if rest, ok := strings.CutPrefix(line, "0::"); ok {
			return rest
		}
	}
	return ""
}

func lastLine(out []byte) string {
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	return strings.TrimSpace(lines[len(lines)-1])
}
