// Command smith-session-init supervises the services of one sandbox runtime
// from inside the container: sshd (interactive profile, as container root
// with a minimal capability set) and the Herdr server as the unprivileged
// sandbox user. It publishes readiness markers under /run/smith/ready and
// never restarts a dead service on its own. Its "agent" subcommands start,
// observe and signal the primary agent on behalf of the sandbox service, the
// "workspace" subcommand clones the sandbox's repositories as the sandbox
// user (ADR-0015 Decision 1), and the "child" wrapper applies the OOM
// preference before exec.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/darkodemic/smith/internal/sessioninit"
)

func main() {
	// Subcommands arrive through `docker exec`, and exec processes of the
	// rootless Docker daemon run with umask 0. Without this the headless
	// agent, workspace clones and everything else started here would create
	// world-writable files (finding #91).
	syscall.Umask(0o022)
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "usage: smith-session-init run|vm|vm exec|status|agent|workspace|git-credential|git-signing|child [flags]")
		return 2
	}
	switch {
	case args[0] == "run":
		return runSupervisor(args[1:])
	case args[0] == "vm" && len(args) > 1 && args[1] == "exec":
		// The VM backend's control channel runs sandbox-user commands
		// through this, with the workload environment (ADR-0037 plan P1).
		return sessioninit.RunVMExec(args[2:], os.Stderr)
	case args[0] == "vm":
		return runVM()
	case strings.HasPrefix(args[0], "--"):
		// The sandbox service passes flags directly as container arguments.
		return runSupervisor(args)
	case args[0] == "status":
		return runStatus(args[1:])
	case args[0] == "agent":
		return sessioninit.RunAgentCommand(args[1:], os.Stdout, os.Stderr)
	case args[0] == "workspace":
		return sessioninit.RunWorkspaceCommand(context.Background(), args[1:], os.Stdin, os.Stdout, os.Stderr)
	case args[0] == "git-credential":
		// Stages or removes the sandbox's git credential (ADR-0015); the
		// document arrives on stdin, never in argv.
		return sessioninit.RunGitCredentialCommand(args[1:], os.Stdin, os.Stderr)
	case args[0] == "git-signing":
		// Stages or removes the commit signing keys (ADR-0035); the keys
		// arrive on stdin, never in argv.
		return sessioninit.RunGitSigningCommand(args[1:], os.Stdin, os.Stderr)
	case args[0] == "child":
		if err := sessioninit.RunChild(args[1:], os.Environ()); err != nil {
			fmt.Fprintf(os.Stderr, "smith-session-init: %v\n", err)
			return 2
		}
		return 0
	default:
		fmt.Fprintf(os.Stderr, "unknown subcommand %q\n", args[0])
		return 2
	}
}

func runSupervisor(args []string) int {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	configPath := fs.String("config", "", "path to a sandbox-init JSON configuration (overrides --profile defaults)")
	configJSON := fs.String("config-json", "", "inline JSON configuration")
	profile := fs.String("profile", "", "runtime profile: container-interactive or container-headless")
	terminal := fs.String("terminal", "", "terminal server of an interactive --profile runtime: herdr-tui (the default) or herdr-core")
	fs.String("run-id", "", "run identifier (recorded in logs)")
	fs.String("session-id", "", "sandbox identifier (recorded in logs); the flag keeps its pre-rename name until the image is rebuilt (ADR-0015)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	logger := slog.New(slog.NewTextHandler(os.Stderr, nil))
	var cfg *sessioninit.Config
	var err error
	switch {
	case *configPath != "":
		cfg, err = sessioninit.Load(*configPath)
	case *configJSON != "":
		cfg, err = sessioninit.Parse([]byte(*configJSON))
	case *profile != "":
		cfg = sessioninit.DefaultConfig(sessioninit.Profile(*profile), envFromProcess())
		// The daemon passes --terminal only for a terminal other than
		// the default, so that an image built before the flag existed
		// keeps starting with the arguments it knows (ADR-0038).
		if err = cfg.UseTerminal(*terminal); err == nil {
			err = cfg.Validate()
		}
	default:
		err = fmt.Errorf("one of --config, --config-json or --profile is required")
	}
	if err != nil {
		logger.Error("configuration rejected", "error", err.Error())
		return 2
	}
	logger.Info("session-init starting", "profile", string(cfg.Profile), "run_id", fs.Lookup("run-id").Value.String(), "sandbox_id", fs.Lookup("session-id").Value.String())
	sup := sessioninit.New(cfg, logger)
	if err := sup.Prepare(); err != nil {
		logger.Error("preparation failed", "error", err.Error())
		return 1
	}
	services, err := sup.Services()
	if err != nil {
		logger.Error("service list rejected", "error", err.Error())
		return 1
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	if err := sup.Run(ctx, services); err != nil {
		if errors.Is(err, sessioninit.ErrUncleanShutdown) {
			// smithd reads this code off the runtime and records the stop
			// as unclean; the log above names the service (T-0029).
			logger.Warn("shutdown was not clean", "error", err.Error(), "exit_code", sessioninit.ExitServiceKilled)
			return sessioninit.ExitServiceKilled
		}
		logger.Error("supervisor failed", "error", err.Error())
		return 1
	}
	return 0
}

// runVM is the guest session service of the VM backend (ADR-0037 plan P4):
// the shares, the Docker disk and the sshd identity from the seed share,
// the vsock bridge, then the interactive supervisor.
func runVM() int {
	logger := slog.New(slog.NewTextHandler(os.Stderr, nil))
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	cfg, err := sessioninit.PrepareVM(ctx, sessioninit.VMOptions{Logger: logger})
	if err != nil {
		logger.Error("vm preparation failed", "error", err.Error())
		return 1
	}
	go func() {
		if err := sessioninit.ServeBridge(ctx, sessioninit.VMOptions{Logger: logger}); err != nil {
			logger.Error("vsock bridge failed", "error", err.Error())
		}
	}()
	logger.Info("session-init starting in the guest", "sandbox_id", cfg.Env["SMITH_SANDBOX_ID"])
	sup := sessioninit.New(cfg, logger)
	if err := sup.Prepare(); err != nil {
		logger.Error("preparation failed", "error", err.Error())
		return 1
	}
	services, err := sup.Services()
	if err != nil {
		logger.Error("service list rejected", "error", err.Error())
		return 1
	}
	if err := sup.Run(ctx, services); err != nil {
		if errors.Is(err, sessioninit.ErrUncleanShutdown) {
			logger.Warn("shutdown was not clean", "error", err.Error(), "exit_code", sessioninit.ExitServiceKilled)
			return sessioninit.ExitServiceKilled
		}
		logger.Error("supervisor failed", "error", err.Error())
		return 1
	}
	return 0
}

// envFromProcess forwards only the approved proxy variables the backend set
// on the container into workload processes.
func envFromProcess() map[string]string {
	out := map[string]string{}
	for _, k := range []string{"HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY", "http_proxy", "https_proxy", "no_proxy", "SMITH_SANDBOX_ID"} {
		if v, ok := os.LookupEnv(k); ok {
			out[k] = v
		}
	}
	return out
}

func runStatus(args []string) int {
	fs := flag.NewFlagSet("status", flag.ContinueOnError)
	readyDir := fs.String("ready-dir", sessioninit.DefaultReadyDir, "readiness directory")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	statuses, err := sessioninit.ReadStatuses(*readyDir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "cannot read %s: %v\n", *readyDir, err)
		return 1
	}
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	if err := enc.Encode(map[string]any{"ready_dir": *readyDir, "services": statuses}); err != nil {
		return 1
	}
	return 0
}
