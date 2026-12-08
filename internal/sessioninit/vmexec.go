package sessioninit

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"syscall"

	"github.com/darkodemic/smith/internal/vmseed"
)

// RunVMExec is `smith-session-init vm exec [--cwd DIR] [--env K=V]... --
// ARGV`, the way the VM backend's control channel runs a command as the
// sandbox user (ADR-0037 plan P1). The channel is a root ssh login, whose
// session environment (HOME=/root, root's PATH) must not leak into the
// command: this builds the same explicit environment the supervisor gives
// Herdr panes and the agent (WorkloadEnv of the session document), drops
// to the sandbox user and replaces itself with the command, so that its
// exit status, stdin and stdout are the ssh session's.
func RunVMExec(args []string, stderr io.Writer) int {
	cwd, extra, argv, err := parseVMExecArgs(args)
	if err != nil {
		fmt.Fprintf(stderr, "smith-session-init vm exec: %v\n", err)
		return 2
	}
	session, err := vmseed.Load(vmseed.GuestMount)
	if err != nil {
		fmt.Fprintf(stderr, "smith-session-init vm exec: seed: %v\n", err)
		return 126
	}
	cfg, err := vmConfig(session)
	if err != nil {
		fmt.Fprintf(stderr, "smith-session-init vm exec: %v\n", err)
		return 126
	}
	env := cfg.WorkloadEnv(extra)
	if cwd == "" {
		cwd = cfg.Home
	}
	if err := dropToUser(cfg.UID, cfg.GID, cfg.Groups); err != nil {
		fmt.Fprintf(stderr, "smith-session-init vm exec: cannot become uid %d: %v\n", cfg.UID, err)
		return 126
	}
	if err := os.Chdir(cwd); err != nil {
		fmt.Fprintf(stderr, "smith-session-init vm exec: %v\n", err)
		return 126
	}
	// The lookup follows the workload PATH, not root's.
	for _, kv := range env {
		if p, ok := strings.CutPrefix(kv, "PATH="); ok {
			_ = os.Setenv("PATH", p)
		}
	}
	path, err := exec.LookPath(argv[0])
	if err != nil {
		fmt.Fprintf(stderr, "smith-session-init vm exec: %v\n", err)
		return 127
	}
	if err := syscall.Exec(path, argv, env); err != nil {
		fmt.Fprintf(stderr, "smith-session-init vm exec: %s: %v\n", path, err)
		return 126
	}
	return 0
}

// parseVMExecArgs splits the flags of vm exec from the command after "--".
func parseVMExecArgs(args []string) (cwd string, extra map[string]string, argv []string, err error) {
	extra = map[string]string{}
	i := 0
flags:
	for i < len(args) {
		switch a := args[i]; {
		case a == "--":
			i++
			break flags
		case a == "--cwd" && i+1 < len(args):
			cwd = args[i+1]
			i += 2
		case a == "--env" && i+1 < len(args):
			k, v, ok := strings.Cut(args[i+1], "=")
			if !ok || k == "" {
				return "", nil, nil, fmt.Errorf("--env wants NAME=VALUE, got %q", args[i+1])
			}
			extra[k] = v
			i += 2
		default:
			return "", nil, nil, fmt.Errorf("unexpected argument %q (usage: vm exec [--cwd DIR] [--env K=V]... -- ARGV)", a)
		}
	}
	argv = args[i:]
	if len(argv) == 0 {
		return "", nil, nil, errors.New("no command after --")
	}
	return cwd, extra, argv, nil
}

// dropToUser leaves root for the sandbox user with the session's
// supplementary groups, as the supervisor starts its workloads.
func dropToUser(uid, gid uint32, groups []uint32) error {
	if os.Geteuid() == int(uid) && os.Getegid() == int(gid) {
		return nil
	}
	gids := make([]int, 0, len(groups))
	for _, g := range groups {
		gids = append(gids, int(g))
	}
	if err := syscall.Setgroups(gids); err != nil {
		return fmt.Errorf("setgroups: %w", err)
	}
	if err := syscall.Setgid(int(gid)); err != nil {
		return fmt.Errorf("setgid: %w", err)
	}
	if err := syscall.Setuid(int(uid)); err != nil {
		return fmt.Errorf("setuid: %w", err)
	}
	return nil
}
