package sessioninit

import (
	"fmt"
	"os"
	"strconv"
	"syscall"
)

// RunChild implements the "child" wrapper: it raises the process's own
// oom_score_adj and then replaces itself with the target command. It runs
// already as the workload user, so raising the value is always permitted
// while lowering it would not be. On any failure it still execs the target,
// because a missing OOM preference must not prevent the workload from
// starting; the failure is reported on stderr.
func RunChild(args []string, env []string) error {
	adj := 0
	rest := args
	for len(rest) > 0 {
		switch rest[0] {
		case "--oom-score-adj":
			if len(rest) < 2 {
				return fmt.Errorf("--oom-score-adj needs a value")
			}
			n, err := strconv.Atoi(rest[1])
			if err != nil || n < 0 || n > 1000 {
				return fmt.Errorf("--oom-score-adj must be within 0..1000")
			}
			adj = n
			rest = rest[2:]
		case "--":
			rest = rest[1:]
			if len(rest) == 0 {
				return fmt.Errorf("child: missing command after --")
			}
			if adj > 0 {
				if err := os.WriteFile("/proc/self/oom_score_adj", []byte(strconv.Itoa(adj)), 0o600); err != nil {
					fmt.Fprintf(os.Stderr, "smith-session-init child: cannot set oom_score_adj: %v\n", err)
				}
			}
			return syscall.Exec(rest[0], rest, env) //nolint:gosec // G702: argv comes from the root-staged launch document the supervisor validated
		default:
			return fmt.Errorf("child: unknown argument %q", rest[0])
		}
	}
	return fmt.Errorf("child: missing -- separator")
}
