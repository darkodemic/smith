// Command smith-fake-agent is the deterministic stand-in for a coding agent.
// It runs inside the runtime as the sandbox user, keeps a conversation state
// directory under the persistent home and proves the lifecycle contract:
// a resumed run continues the same identity and sequence, missing or corrupt
// state is reported instead of silently starting over, and stop is
// cooperative. It never needs network access or an API key.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/darkodemic/smith/internal/ops"
)

// Version is the fake agent's own version, reported by `version` and probed
// by the adapter.
const Version = "1.0.0"

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	os.Exit(run(ctx, os.Args[1:], os.Stdout, os.Stderr))
}

type runOptions struct {
	stateDir  string
	sandboxID string
	resume    bool
	interval  time.Duration
	maxTicks  int
	// taskFile is the task hand-over (ADR-0015 Decision 3): the file the
	// sandbox service wrote before the launch. Its content is copied into
	// the conversation state as `task`, so a test can prove delivery.
	taskFile string
}

// maxTaskBytes bounds the task file the fake agent copies.
const maxTaskBytes = 1 << 20

func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, "usage: smith-fake-agent run|validate|stop|status|version [flags]")
		return ops.CategoryInvalidInput.ExitCode()
	}
	var err error
	switch args[0] {
	case "version":
		fmt.Fprintf(stdout, "smith-fake-agent %s\n", Version)
		return 0
	case "run":
		err = cmdRun(ctx, args[1:], stdout)
	case "validate":
		err = cmdValidate(args[1:], stdout)
	case "stop":
		err = cmdStop(args[1:])
	case "status":
		err = cmdStatus(args[1:], stdout)
	default:
		err = ops.Newf(ops.CategoryInvalidInput, "unknown subcommand %q", args[0])
	}
	if err != nil {
		e := ops.Coerce(err)
		fmt.Fprintf(stderr, "smith-fake-agent: %s\n", e.Error())
		return e.Category.ExitCode()
	}
	return 0
}

func commonFlags(name string) (*flag.FlagSet, *string, *string) {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	stateDir := fs.String("state-dir", "", "conversation state root")
	sandboxID := fs.String("session-id", "", "native conversation ID (UUID); the flag keeps its pre-rename name until the image is rebuilt (ADR-0015)")
	return fs, stateDir, sandboxID
}

func cmdRun(ctx context.Context, args []string, stdout io.Writer) error {
	fs, stateDir, sandboxID := commonFlags("run")
	resume := fs.Bool("resume", false, "continue an existing conversation")
	interval := fs.Duration("interval", time.Second, "time between transcript ticks")
	maxTicks := fs.Int("max-ticks", 0, "stop after this many ticks (0 = run until stopped)")
	taskFile := fs.String("task-file", "", "file with the task text handed over at the first launch; copied into the conversation state")
	continuePrompt := fs.String("continue-prompt", "", "first prompt of a resumed conversation, rotation's automatic continue (ADR-0026 D8); printed")
	if err := fs.Parse(args); err != nil {
		return ops.Wrap(ops.CategoryInvalidInput, err, err.Error())
	}
	if *continuePrompt != "" {
		_, _ = fmt.Fprintln(stdout, "continue: "+*continuePrompt)
	}
	return runAgent(ctx, runOptions{stateDir: *stateDir, sandboxID: *sandboxID, resume: *resume, interval: *interval, maxTicks: *maxTicks, taskFile: *taskFile}, stdout)
}

// runAgent is the agent loop. It is separated from flag parsing so tests can
// drive it directly.
func runAgent(ctx context.Context, opts runOptions, stdout io.Writer) error {
	st, err := newState(opts.stateDir, opts.sandboxID)
	if err != nil {
		return err
	}
	if opts.interval <= 0 {
		return ops.New(ops.CategoryInvalidInput, "--interval must be positive")
	}
	now := time.Now()
	var seq int
	if opts.resume {
		_, last, err := st.load()
		if err != nil {
			return err
		}
		seq = last + 1
		if err := st.append("resume", seq, now); err != nil {
			return err
		}
	} else {
		if err := st.init(now); err != nil {
			return err
		}
		seq = 1
		if err := st.append("start", seq, now); err != nil {
			return err
		}
	}
	if opts.taskFile != "" {
		if err := st.recordTask(opts.taskFile); err != nil {
			return err
		}
	}
	st.clearStop()
	if err := st.writePID(os.Getpid()); err != nil {
		return err
	}
	defer st.clearPID()
	fmt.Fprintf(stdout, "smith-fake-agent %s sandbox=%s identity=%s seq=%d resume=%v\n", Version, st.id, identityFor(st.id), seq, opts.resume)

	ticker := time.NewTicker(opts.interval)
	defer ticker.Stop()
	ticks := 0
	for {
		select {
		case <-ctx.Done():
			return st.append("signal-stop", seq+1, time.Now())
		case <-ticker.C:
			if st.stopRequested() {
				st.clearStop()
				return st.append("stop", seq+1, time.Now())
			}
			seq++
			ticks++
			if err := st.append("tick", seq, time.Now()); err != nil {
				return err
			}
			if opts.maxTicks > 0 && ticks >= opts.maxTicks {
				return nil
			}
		}
	}
}

func cmdValidate(args []string, stdout io.Writer) error {
	fs, stateDir, sandboxID := commonFlags("validate")
	if err := fs.Parse(args); err != nil {
		return ops.Wrap(ops.CategoryInvalidInput, err, err.Error())
	}
	st, err := newState(*stateDir, *sandboxID)
	if err != nil {
		return err
	}
	m, seq, err := st.load()
	if err != nil {
		return err
	}
	fmt.Fprintf(stdout, "valid sandbox=%s identity=%s seq=%d\n", m.SandboxID, m.Identity, seq)
	return nil
}

func cmdStop(args []string) error {
	fs, stateDir, sandboxID := commonFlags("stop")
	if err := fs.Parse(args); err != nil {
		return ops.Wrap(ops.CategoryInvalidInput, err, err.Error())
	}
	st, err := newState(*stateDir, *sandboxID)
	if err != nil {
		return err
	}
	return st.requestStop()
}

type statusOutput struct {
	SandboxID     string `json:"sandbox_id"`
	Identity      string `json:"identity"`
	Seq           int    `json:"seq"`
	PID           int    `json:"pid"`
	StopRequested bool   `json:"stop_requested"`
	Valid         bool   `json:"valid"`
	Error         string `json:"error,omitempty"`
}

func cmdStatus(args []string, stdout io.Writer) error {
	fs, stateDir, sandboxID := commonFlags("status")
	if err := fs.Parse(args); err != nil {
		return ops.Wrap(ops.CategoryInvalidInput, err, err.Error())
	}
	st, err := newState(*stateDir, *sandboxID)
	if err != nil {
		return err
	}
	out := statusOutput{SandboxID: st.id, Identity: identityFor(st.id), PID: st.readPID(), StopRequested: st.stopRequested()}
	if _, seq, err := st.load(); err != nil {
		out.Error = err.Error()
	} else {
		out.Seq = seq
		out.Valid = true
	}
	enc := json.NewEncoder(stdout)
	return enc.Encode(out)
}
