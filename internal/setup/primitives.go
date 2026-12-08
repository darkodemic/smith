package setup

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Guarded primitives. A plan command whose first word starts with "@" is not
// executed through the shell; the applier implements it in Go. This keeps
// every plan command a plain argv that can be reviewed word by word (no
// `sh -c`, no quoting) while still allowing "only if" behaviour: remove a
// file only while its checksum matches, stop a unit only if it exists, and
// so on. Anything after a "--" is the guarded argv the primitive runs when
// its condition holds.
const (
	// PrimRestartIfReplaced UNIT BINARY restarts UNIT when its main process no
	// longer runs BINARY, that is, after setup replaced the file underneath it.
	PrimRestartIfReplaced = "@restart-if-replaced"
	// PrimRmIfSHA256 PATH SHA removes PATH only while its SHA-256 equals SHA;
	// a changed file is kept and named in the output.
	PrimRmIfSHA256 = "@rm-if-sha256"
	// PrimRmdirIfEmpty DIR removes DIR when it exists and is empty.
	PrimRmdirIfEmpty = "@rmdir-if-empty"
	// PrimIfUnit UNIT -- ARGV runs ARGV when systemd knows UNIT.
	PrimIfUnit = "@if-unit"
	// PrimIfAccount NAME -- ARGV runs ARGV when the account exists.
	PrimIfAccount = "@if-account"
	// PrimIfGroup NAME -- ARGV runs ARGV when the group exists.
	PrimIfGroup = "@if-group"
	// PrimIfMember ACCOUNT GROUP -- ARGV runs ARGV when ACCOUNT is listed as a
	// member of GROUP. An account userdel has already removed is no member,
	// so a membership removal after it is skipped, not failed (T-0030).
	PrimIfMember = "@if-member"
	// PrimIfExists PATH -- ARGV runs ARGV when PATH exists.
	PrimIfExists = "@if-exists"
	// PrimIfActive UNIT -- ARGV runs ARGV when UNIT is active. Guards nest:
	// ARGV may itself start with a primitive, so one command can hold two
	// conditions, as the rootless Docker uninstall does (T-0031).
	PrimIfActive = "@if-active"
	// PrimIfNftTable TABLE -- ARGV runs ARGV when the inet table is loaded.
	PrimIfNftTable = "@if-nft-table"
	// PrimStopUnits PATTERN stops every loaded unit matching PATTERN.
	PrimStopUnits = "@stop-units"
	// PrimTerminateUser ACCOUNT ends the account's logind sandboxes if any.
	PrimTerminateUser = "@terminate-user"
	// PrimPkillUser ACCOUNT sends TERM to the account's processes; "none
	// found" is not an error.
	PrimPkillUser = "@pkill-user"
	// PrimCopyIfExists SRC DST copies SRC to DST when SRC exists.
	PrimCopyIfExists = "@copy-if-exists"
	// PrimStopRuntimeContainers ACCOUNT UID stops every container of the
	// account's rootless Docker, if that daemon answers.
	PrimStopRuntimeContainers = "@stop-runtime-containers"
	// PrimStopRuntimeVMs ACCOUNT UID powers off every VM runtime of the
	// account (ADR-0037): an ACPI power-off request on each QMP socket
	// under /run/user/UID/smith-vm, a bounded wait, then the account's
	// smith-vm.slice is stopped, which ends whatever is left.
	PrimStopRuntimeVMs = "@stop-runtime-vms"
	// PrimRequireExists PATH fails the step when PATH is missing: the check
	// that a previous command produced what it was supposed to.
	PrimRequireExists = "@require-exists"
	// PrimRequireActive UNIT... fails the step when a unit is not active a
	// moment after it was started (a daemon that dies right away must not
	// pass as installed).
	PrimRequireActive = "@require-active"
	// PrimRmIfSymlink removes a symbolic link only while it still points at
	// the target setup gave it. A link to a file setup does not own has no
	// checksum worth recording, and a checksum of the target would break
	// the moment the distribution updates that file.
	PrimRmIfSymlink = "@rm-if-symlink"
	// PrimIfWritten PATH -- ARGV runs ARGV only when this apply changed
	// PATH (wrote it because it was absent or held different content). A
	// restart that exists only to make a daemon re-read a file then happens
	// only when the file changed, so a re-apply that changed nothing does
	// not stop what the daemon runs.
	PrimIfWritten = "@if-written"
	// PrimInstallDir PATH MODE OWNER GROUP makes PATH exist as a directory
	// with that mode (octal, setgid and friends included) and owner, like
	// `install -d`, but without following a symbolic link at any component.
	// `install -d` on an existing link applies the mode and the owner to
	// the link's target, so an account that owns the parent directory (the
	// runtime account owns the state directory) could hand itself any
	// directory on the host at the next re-apply.
	PrimInstallDir = "@install-dir"
)

// requireActiveProbes is how many one-second probes @require-active allows a
// unit to come up in, and requireActiveStable how many consecutive active
// answers it then needs.
const (
	requireActiveProbes = 3
	requireActiveStable = 3
)

// isPrimitive reports whether argv is a guarded primitive.
func isPrimitive(argv []string) bool {
	return len(argv) > 0 && strings.HasPrefix(argv[0], "@")
}

// splitGuard separates "@prim ARGS -- ARGV" into args and the guarded argv.
func splitGuard(argv []string) (args, guarded []string, err error) {
	for i, a := range argv {
		if a == "--" {
			if i+1 >= len(argv) {
				return nil, nil, fmt.Errorf("%s: nothing to run after --", argv[0])
			}
			return argv[1:i], argv[i+1:], nil
		}
	}
	return argv[1:], nil, nil
}

// primitive executes one guarded primitive, writing what it did to out.
func (a *Applier) primitive(ctx context.Context, argv []string, out io.Writer) error {
	args, guarded, err := splitGuard(argv)
	if err != nil {
		return err
	}
	need := func(n int) error {
		if len(args) < n {
			return fmt.Errorf("%s needs %d arguments, got %d", argv[0], n, len(args))
		}
		return nil
	}
	runGuarded := func(cond bool, why string) error {
		if !cond {
			fmt.Fprintf(out, "skipped: %s\n", why)
			return nil
		}
		if len(guarded) == 0 {
			return fmt.Errorf("%s: missing -- ARGV", argv[0])
		}
		if strings.HasPrefix(guarded[0], "@") {
			// A nested guard: its own condition decides from here on.
			return a.primitive(ctx, guarded, out)
		}
		o, err := a.Run(ctx, guarded)
		fmt.Fprintf(out, "$ %s\n%s", shellQuote(guarded), o)
		if err != nil {
			return fmt.Errorf("%s: %w", shellQuote(guarded), err)
		}
		return nil
	}
	switch argv[0] {
	case PrimRestartIfReplaced:
		if err := need(2); err != nil {
			return err
		}
		unit, binary := args[0], args[1]
		unitFiles := args[2:]
		pidOut, err := a.Run(ctx, []string{"systemctl", "show", "-p", "MainPID", "--value", unit})
		pid := strings.TrimSpace(pidOut)
		if err != nil || pid == "" || pid == "0" {
			fmt.Fprintf(out, "%s is not running; nothing to restart\n", unit)
			return nil
		}
		link, lerr := a.readLink("/proc/" + pid + "/exe")
		sameBinary := lerr == nil && link == binary
		// A unit file this apply rewrote is only in effect after a restart.
		// The running process may already be the installed binary and still
		// predate the unit: a daemon that restarted on its own between the
		// binaries step and this one does exactly that, and the change would
		// then sit on disk unapplied until something else restarted it. The
		// mtime of /proc/<pid> is the process start time.
		var newerUnit string
		if started, serr := a.modTime("/proc/" + pid); serr == nil {
			for _, f := range unitFiles {
				if mt, ferr := a.modTime(f); ferr == nil && mt.After(started) {
					newerUnit = f
					break
				}
			}
		}
		if sameBinary && newerUnit == "" {
			fmt.Fprintf(out, "%s already runs %s and predates no unit change\n", unit, binary)
			return nil
		}
		if newerUnit != "" {
			fmt.Fprintf(out, "%s was written after %s started; restarting so it takes effect\n", newerUnit, unit)
		}
		o, err := a.Run(ctx, []string{"systemctl", "restart", unit})
		fmt.Fprintf(out, "$ systemctl restart %s\n%s", unit, o)
		if err != nil {
			return fmt.Errorf("restart %s: %w", unit, err)
		}
		return nil
	case PrimRmIfSHA256:
		if err := need(2); err != nil {
			return err
		}
		path, want := args[0], args[1]
		if !a.fileExists(path) {
			fmt.Fprintf(out, "%s is already gone\n", path)
			return nil
		}
		got, err := a.hashFile(path)
		if err != nil {
			fmt.Fprintf(out, "kept %s: cannot read it to compare (%v)\n", path, err)
			return nil
		}
		if !strings.EqualFold(got, want) {
			fmt.Fprintf(out, "kept %s: content differs from what setup installed\n", path)
			return nil
		}
		if err := a.removeFile(path); err != nil {
			return fmt.Errorf("remove %s: %w", path, err)
		}
		fmt.Fprintf(out, "removed %s\n", path)
		return nil
	case PrimRmdirIfEmpty:
		if err := need(1); err != nil {
			return err
		}
		if err := a.removeDirIfEmpty(args[0]); err != nil {
			return fmt.Errorf("rmdir %s: %w", args[0], err)
		}
		fmt.Fprintf(out, "rmdir %s (if empty)\n", args[0])
		return nil
	case PrimIfUnit:
		if err := need(1); err != nil {
			return err
		}
		_, err := a.Run(ctx, []string{"systemctl", "cat", args[0]})
		return runGuarded(err == nil, "unit "+args[0]+" is not present")
	case PrimIfAccount:
		if err := need(1); err != nil {
			return err
		}
		_, err := a.Run(ctx, []string{"getent", "passwd", args[0]})
		return runGuarded(err == nil, "account "+args[0]+" does not exist")
	case PrimIfGroup:
		if err := need(1); err != nil {
			return err
		}
		_, err := a.Run(ctx, []string{"getent", "group", args[0]})
		return runGuarded(err == nil, "group "+args[0]+" does not exist")
	case PrimIfMember:
		if err := need(2); err != nil {
			return err
		}
		account, group := args[0], args[1]
		entry, err := a.Run(ctx, []string{"getent", "group", group})
		if err != nil {
			return runGuarded(false, "group "+group+" does not exist")
		}
		return runGuarded(groupHasMember(entry, account), account+" is not a member of "+group)
	case PrimIfExists:
		if err := need(1); err != nil {
			return err
		}
		return runGuarded(a.fileExists(args[0]), args[0]+" does not exist")
	case PrimIfActive:
		if err := need(1); err != nil {
			return err
		}
		_, err := a.Run(ctx, []string{"systemctl", "is-active", "--quiet", args[0]})
		return runGuarded(err == nil, "unit "+args[0]+" is not active")
	case PrimIfNftTable:
		if err := need(1); err != nil {
			return err
		}
		_, err := a.Run(ctx, []string{"nft", "list", "table", "inet", args[0]})
		return runGuarded(err == nil, "nftables table "+args[0]+" is not loaded")
	case PrimStopUnits:
		if err := need(1); err != nil {
			return err
		}
		listing, err := a.Run(ctx, []string{"systemctl", "list-units", "--plain", "--no-legend", "--all", args[0]})
		if err != nil {
			fmt.Fprintf(out, "no units match %s\n", args[0])
			return nil
		}
		var units []string
		for _, line := range strings.Split(listing, "\n") {
			if f := strings.Fields(line); len(f) > 0 && strings.HasSuffix(f[0], ".service") {
				units = append(units, f[0])
			}
		}
		if len(units) == 0 {
			fmt.Fprintf(out, "no units match %s\n", args[0])
			return nil
		}
		o, err := a.Run(ctx, append([]string{"systemctl", "stop"}, units...))
		fmt.Fprintf(out, "$ systemctl stop %s\n%s", strings.Join(units, " "), o)
		if err != nil {
			return fmt.Errorf("stop %v: %w", units, err)
		}
		return nil
	case PrimTerminateUser:
		if err := need(1); err != nil {
			return err
		}
		if _, err := a.Run(ctx, []string{"loginctl", "show-user", args[0]}); err != nil {
			fmt.Fprintf(out, "%s has no logind sandbox\n", args[0])
			return nil
		}
		o, err := a.Run(ctx, []string{"loginctl", "terminate-user", args[0]})
		fmt.Fprintf(out, "$ loginctl terminate-user %s\n%s", args[0], o)
		if err != nil {
			return fmt.Errorf("terminate-user %s: %w", args[0], err)
		}
		return nil
	case PrimPkillUser:
		if err := need(1); err != nil {
			return err
		}
		o, err := a.Run(ctx, []string{"pkill", "-TERM", "-u", args[0]})
		fmt.Fprintf(out, "$ pkill -TERM -u %s\n%s", args[0], o)
		var ee *exec.ExitError
		noneFound := errors.As(err, &ee) && ee.ExitCode() == 1
		if err != nil && !noneFound {
			return fmt.Errorf("pkill -u %s: %w", args[0], err)
		}
		return nil
	case PrimCopyIfExists:
		if err := need(2); err != nil {
			return err
		}
		if !a.fileExists(args[0]) {
			fmt.Fprintf(out, "%s does not exist; nothing to copy\n", args[0])
			return nil
		}
		if err := a.copyFile(args[0], args[1]); err != nil {
			return fmt.Errorf("copy %s to %s: %w", args[0], args[1], err)
		}
		fmt.Fprintf(out, "copied %s to %s\n", args[0], args[1])
		return nil
	case PrimInstallDir:
		if err := need(4); err != nil {
			return err
		}
		mode, perr := strconv.ParseUint(args[1], 8, 32)
		if perr != nil {
			return fmt.Errorf("%s: mode %q is not octal", argv[0], args[1])
		}
		if err := a.installDir(args[0], uint32(mode), args[2], args[3]); err != nil {
			return fmt.Errorf("install directory %s: %w", args[0], err)
		}
		fmt.Fprintf(out, "directory %s is %s %s:%s\n", args[0], args[1], args[2], args[3])
		return nil
	case PrimRequireExists:
		if err := need(1); err != nil {
			return err
		}
		if !a.fileExists(args[0]) {
			return fmt.Errorf("%s does not exist; the previous command did not produce it", args[0])
		}
		fmt.Fprintf(out, "%s exists\n", args[0])
		return nil
	case PrimIfWritten:
		if err := need(1); err != nil {
			return err
		}
		return runGuarded(a.written[args[0]], args[0]+" was not changed by this apply")
	case PrimRmIfSymlink:
		if err := need(2); err != nil {
			return err
		}
		target, lerr := a.readLink(args[0])
		switch {
		case lerr != nil:
			// Not a link, or not there: either way setup's link is gone and
			// nothing else may be touched.
			fmt.Fprintf(out, "%s is not a symbolic link; left alone\n", args[0])
			return nil
		case target != args[1]:
			fmt.Fprintf(out, "%s points at %s, not at %s; left alone\n", args[0], target, args[1])
			return nil
		}
		if err := a.removeFile(args[0]); err != nil {
			return fmt.Errorf("remove link %s: %w", args[0], err)
		}
		fmt.Fprintf(out, "removed link %s -> %s\n", args[0], target)
		return nil
	case PrimRequireActive:
		if err := need(1); err != nil {
			return err
		}
		for _, unit := range args {
			// Active once is not enough: a daemon that dies three seconds in
			// (a bad config read late, a refused socket) would pass as
			// installed. It has to stay active over several probes, and
			// systemd must not have restarted it in the meantime.
			var state string
			stable, everActive := 0, false
			for attempt := 0; attempt < requireActiveProbes+requireActiveStable && stable < requireActiveStable; attempt++ {
				if attempt > 0 {
					a.sleep(time.Second)
				}
				o, _ := a.Run(ctx, []string{"systemctl", "is-active", unit})
				state = strings.TrimSpace(o)
				if state == "active" {
					stable++
					everActive = true
				} else {
					stable = 0
				}
				// A unit that has not come up within the first probes is
				// failed there; the extra probes are for one that did.
				if !everActive && attempt+1 >= requireActiveProbes {
					break
				}
			}
			// NRestarts counts the restarts systemd made since the unit was
			// started; anything but a number (an older systemd, a fake) is
			// no evidence either way.
			if restarts, _ := a.Run(ctx, []string{"systemctl", "show", "-p", "NRestarts", "--value", unit}); strings.TrimSpace(restarts) != "" {
				if n, err := strconv.Atoi(strings.TrimSpace(restarts)); err == nil && n > 0 {
					state = fmt.Sprintf("restarting (%d restarts)", n)
					stable = 0
				}
			}
			if stable < requireActiveStable {
				o, _ := a.Run(ctx, []string{"systemctl", "status", "--no-pager", "-n", "20", unit})
				fmt.Fprintf(out, "%s", o)
				return fmt.Errorf("%s is %q, not active; see its status above", unit, state)
			}
			fmt.Fprintf(out, "%s is active\n", unit)
		}
		return nil
	case PrimStopRuntimeContainers:
		if err := need(2); err != nil {
			return err
		}
		account, uid := args[0], args[1]
		base := append(asUser(account, "PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"),
			"DOCKER_HOST=unix:///run/user/"+uid+"/docker.sock")
		listing, err := a.Run(ctx, append(append([]string{}, base...), "docker", "ps", "-q"))
		if err != nil {
			fmt.Fprintf(out, "the rootless docker of %s does not answer; no containers to stop\n", account)
			return nil
		}
		var ids []string
		for _, line := range strings.Split(listing, "\n") {
			if id := strings.TrimSpace(line); id != "" && !strings.ContainsAny(id, " \t") {
				ids = append(ids, id)
			}
		}
		if len(ids) == 0 {
			fmt.Fprintf(out, "no running containers under %s\n", account)
			return nil
		}
		o, err := a.Run(ctx, append(append(append([]string{}, base...), "docker", "stop", "-t", "30"), ids...))
		fmt.Fprintf(out, "$ docker stop -t 30 %s\n%s", strings.Join(ids, " "), o)
		if err != nil {
			return fmt.Errorf("docker stop: %w", err)
		}
		return nil
	case PrimStopRuntimeVMs:
		if err := need(2); err != nil {
			return err
		}
		return a.stopRuntimeVMs(ctx, args[0], args[1], out)
	}
	return fmt.Errorf("unknown plan primitive %q", argv[0])
}

// vmPowerOffWait bounds the wait for the guests to power off after the
// QMP request; a guest that ignores ACPI is killed with its slice after it.
const vmPowerOffWait = 30 * time.Second

// stopRuntimeVMs implements PrimStopRuntimeVMs.
func (a *Applier) stopRuntimeVMs(ctx context.Context, account, uid string, out io.Writer) error {
	base := asUser(account, "PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin")
	listing, err := a.Run(ctx, append(append([]string{}, base...), "systemctl", "--user", "list-units", "--plain", "--no-legend", "smith-vm-*.service"))
	if err != nil {
		fmt.Fprintf(out, "the user manager of %s does not answer; no VM runtimes to stop\n", account)
		return nil
	}
	var units []string
	for _, line := range strings.Split(listing, "\n") {
		if f := strings.Fields(line); len(f) > 0 && strings.HasPrefix(f[0], "smith-vm-") {
			units = append(units, f[0])
		}
	}
	if len(units) == 0 {
		fmt.Fprintf(out, "no VM runtimes under %s\n", account)
		return nil
	}
	sockets, _ := filepath.Glob(filepath.Join("/run/user", uid, "smith-vm", "*", "qmp.sock"))
	for _, sock := range sockets {
		if err := qmpPowerOff(sock); err != nil {
			fmt.Fprintf(out, "%s: %v\n", sock, err)
		} else {
			fmt.Fprintf(out, "power-off requested through %s\n", sock)
		}
	}
	deadline := time.Now().Add(vmPowerOffWait)
	for len(sockets) > 0 && time.Now().Before(deadline) {
		listing, err := a.Run(ctx, append(append([]string{}, base...), "systemctl", "--user", "list-units", "--plain", "--no-legend", "--state=active", "smith-vm-*.service"))
		if err != nil || !strings.Contains(listing, "smith-vm-") {
			break
		}
		a.sleep(time.Second)
	}
	o, err := a.Run(ctx, append(append([]string{}, base...), "systemctl", "--user", "stop", "smith-vm.slice"))
	fmt.Fprintf(out, "$ systemctl --user stop smith-vm.slice\n%s", o)
	if err != nil {
		return fmt.Errorf("stop smith-vm.slice: %w", err)
	}
	return nil
}

// qmpPowerOff sends system_powerdown over one QMP socket: the greeting is
// read, capabilities are negotiated, the command is sent and its answer
// read, nothing more.
func qmpPowerOff(sock string) error {
	conn, err := net.DialTimeout("unix", sock, 2*time.Second)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	r := bufio.NewReader(conn)
	if _, err := r.ReadBytes('\n'); err != nil {
		return fmt.Errorf("qmp greeting: %w", err)
	}
	for _, cmd := range []string{`{"execute":"qmp_capabilities"}`, `{"execute":"system_powerdown"}`} {
		if _, err := conn.Write([]byte(cmd + "\n")); err != nil {
			return err
		}
		for {
			line, err := r.ReadBytes('\n')
			if err != nil {
				return err
			}
			if strings.Contains(string(line), `"return"`) || strings.Contains(string(line), `"error"`) {
				break
			}
		}
	}
	return nil
}

// The host-touching helpers behind the primitives. Each falls back to the
// real filesystem when the Applier was built without an override.

func (a *Applier) sleep(d time.Duration) {
	if a.Sleep != nil {
		a.Sleep(d)
		return
	}
	time.Sleep(d)
}

// modTime reports the modification time of a path. It is how the restart
// primitive learns whether a unit file is newer than the process running
// under it; /proc/<pid> carries the process start time.
func (a *Applier) modTime(path string) (time.Time, error) {
	if a.ModTime != nil {
		return a.ModTime(path)
	}
	st, err := os.Stat(path)
	if err != nil {
		return time.Time{}, err
	}
	return st.ModTime(), nil
}

func (a *Applier) installDir(path string, mode uint32, owner, group string) error {
	if a.InstallDir != nil {
		return a.InstallDir(path, mode, owner, group)
	}
	return installDir(path, mode, owner, group)
}

func (a *Applier) readLink(path string) (string, error) {
	if a.ReadLink != nil {
		return a.ReadLink(path)
	}
	return os.Readlink(path)
}

func (a *Applier) fileExists(path string) bool {
	if a.FileExists != nil {
		return a.FileExists(path)
	}
	_, err := os.Lstat(path)
	return err == nil
}

func (a *Applier) hashFile(path string) (string, error) {
	if a.HashFile != nil {
		return a.HashFile(path)
	}
	return hashFile(path)
}

func (a *Applier) removeFile(path string) error {
	if a.RemoveFile != nil {
		return a.RemoveFile(path)
	}
	return os.Remove(path)
}

func (a *Applier) removeDirIfEmpty(dir string) error {
	if a.RemoveDirIfEmpty != nil {
		return a.RemoveDirIfEmpty(dir)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	if len(entries) > 0 {
		return nil
	}
	return os.Remove(dir)
}

func (a *Applier) copyFile(src, dst string) error {
	if a.CopyFile != nil {
		return a.CopyFile(src, dst)
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	return copyFile(src, dst, 0o600)
}

// groupHasMember reports whether a getent group entry (name:x:gid:members)
// lists account among its members.
func groupHasMember(entry, account string) bool {
	fields := strings.Split(strings.TrimSpace(entry), ":")
	if len(fields) < 4 {
		return false
	}
	for _, m := range strings.Split(fields[3], ",") {
		if m == account {
			return true
		}
	}
	return false
}
