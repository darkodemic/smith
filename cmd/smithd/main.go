// Command smithd is the trusted host service. It owns the SQLite registry,
// the rootless Docker backend and every sandbox's lifecycle, and serves the
// control channel on a Unix socket authorized through peer credentials.
package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/darkodemic/smith/internal/config"
	"github.com/darkodemic/smith/internal/daemon"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/paths"
	"github.com/darkodemic/smith/internal/version"
)

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	fs := flag.NewFlagSet("smithd", flag.ContinueOnError)
	configPath := fs.String("config", defaultConfigPath(), "path to the configuration file")
	showVersion := fs.Bool("version", false, "print the version and exit")
	preflight := fs.Bool("preflight", false, "run the root preflight of smithd.service and exit: prepare the egress token directory and check that the smith_egress table is loaded")
	if err := fs.Parse(args); err != nil {
		return ops.CategoryInvalidInput.ExitCode()
	}
	if *showVersion {
		fmt.Println("smithd " + version.String())
		return 0
	}
	logger := slog.New(slog.NewTextHandler(os.Stderr, nil))
	if *preflight {
		cfg, err := config.Load(*configPath)
		if err != nil {
			logger.Error("configuration rejected", "error", err.Error())
			return ops.CategoryOf(err).ExitCode()
		}
		if err := runPreflight(cfg, logger); err != nil {
			logger.Error("preflight failed; smithd does not start", "error", err.Error())
			return ops.CategoryOf(err).ExitCode()
		}
		return 0
	}
	// The daemon locates smith-ingress through the build's install paths; a
	// build whose -ldflags line was wrong must say so here, not fail at the
	// first sandbox start.
	if err := paths.Validate(); err != nil {
		logger.Error("this build's install paths are unusable", "error", err.Error())
		return ops.CategoryInternal.ExitCode()
	}
	cfg, err := config.Load(*configPath)
	if err != nil {
		logger.Error("configuration rejected", "error", err.Error())
		return ops.CategoryOf(err).ExitCode()
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	d, err := daemon.New(ctx, daemon.Options{Config: cfg, Logger: logger})
	if err != nil {
		logger.Error("daemon start refused", "error", err.Error())
		return ops.CategoryOf(err).ExitCode()
	}
	defer func() { _ = d.Close() }()
	if err := d.Run(ctx, 0o660); err != nil {
		logger.Error("daemon stopped with error", "error", err.Error())
		return ops.CategoryOf(err).ExitCode()
	}
	logger.Info("smithd stopped")
	return 0
}

func defaultConfigPath() string {
	if p := os.Getenv("SMITH_CONFIG"); p != "" {
		return p
	}
	return "/etc/smith/config.yaml"
}
