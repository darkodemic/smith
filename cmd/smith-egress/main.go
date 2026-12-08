// Command smith-egress is the CONNECT-only allowlist proxy that realizes the
// restricted-egress policy (ADR-0006). It runs as its own unprivileged user,
// binds host loopback only, and is the sole destination the host firewall
// permits for the runtime UID (ADR-0002).
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/darkodemic/smith/internal/config"
	"github.com/darkodemic/smith/internal/network/egress"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/paths"
	"github.com/darkodemic/smith/internal/redact"
	"github.com/darkodemic/smith/internal/version"
)

// stringList collects a repeatable flag.
type stringList []string

func (s *stringList) String() string     { return strings.Join(*s, ",") }
func (s *stringList) Set(v string) error { *s = append(*s, v); return nil }

func main() {
	os.Exit(run(os.Args[1:], os.Stderr))
}

func run(args []string, stderr io.Writer) int {
	defaults := config.Default().Egress
	fs := flag.NewFlagSet("smith-egress", flag.ContinueOnError)
	fs.SetOutput(stderr)
	listen := fs.String("listen", fmt.Sprintf("127.0.0.1:%d", defaults.ProxyPort), "loopback address to listen on")
	allowlist := fs.String("allowlist", defaults.Allowlist, "path to the egress allowlist YAML")
	tokensDir := fs.String("tokens-dir", "/run/smith/egress-tokens", "directory with one token file per sandbox")
	gatewaySocket := fs.String("gateway-socket", "", "smithd's MCP gateway socket (default: "+egress.GatewaySocketName+" in the tokens directory)")
	telemetrySocket := fs.String("telemetry-socket", "", "smithd's OpenTelemetry receiver socket (default: "+egress.TelemetrySocketName+" in the tokens directory)")
	auditPath := fs.String("audit", "-", "audit log path (JSON lines); '-' means stderr")
	auditMaxBytes := fs.Int64("audit-max-bytes", 256<<20, "rotate the audit log file when it would grow past this many bytes (0 never rotates)")
	auditKeep := fs.Int("audit-keep", 3, "how many rotated audit log files to keep next to the current one")
	maxConns := fs.Int("max-conns", egress.DefaultMaxConns, "maximum concurrent client connections")
	maxPerSandbox := fs.Int("max-conns-per-sandbox", egress.DefaultMaxConnsPerSandbox, "maximum concurrent connections per sandbox")
	dialTimeout := fs.Duration("dial-timeout", egress.DefaultDialTimeout, "upstream dial timeout")
	idleTimeout := fs.Duration("idle-timeout", egress.DefaultIdleTimeout, "tunnel idle timeout")
	headerTimeout := fs.Duration("header-timeout", egress.DefaultHeaderTimeout, "time allowed to send the CONNECT request")
	resolveTimeout := fs.Duration("resolve-timeout", egress.DefaultResolveTimeout, "DNS resolution timeout")
	tokenReload := fs.Duration("token-reload", egress.DefaultTokenReload, "token directory reload interval")
	var deny stringList
	fs.Var(&deny, "deny", "additional CIDR to deny (repeatable)")
	showVersion := fs.Bool("version", false, "print the version and exit")
	if err := fs.Parse(args); err != nil {
		return ops.CategoryInvalidInput.ExitCode()
	}
	if *showVersion {
		fmt.Fprintln(stderr, "smith-egress "+version.String())
		return 0
	}
	logger := slog.New(slog.NewTextHandler(stderr, nil))
	// The proxy does not use the install paths itself, but it is one of the
	// binaries a package build ships; a wrong -ldflags line is a build
	// defect, and the cheapest place to catch it is every daemon's start.
	if err := paths.Validate(); err != nil {
		logger.Error("this build's install paths are unusable", "error", err.Error())
		return ops.CategoryInternal.ExitCode()
	}
	if os.Geteuid() == 0 {
		logger.Error("smith-egress must not run as root; the systemd unit sets User=smith-egress")
		return ops.CategoryPolicy.ExitCode()
	}
	if *gatewaySocket == "" {
		*gatewaySocket = filepath.Join(*tokensDir, egress.GatewaySocketName)
	}
	if *telemetrySocket == "" {
		*telemetrySocket = filepath.Join(*tokensDir, egress.TelemetrySocketName)
	}
	extraDeny, err := egress.ParseDenyPrefixes(deny)
	if err != nil {
		logger.Error("invalid -deny value", "error", err.Error())
		return ops.CategoryInvalidInput.ExitCode()
	}

	auditWriter := stderr
	if *auditPath != "-" {
		f, err := egress.OpenRotatingFile(filepath.Clean(*auditPath), *auditMaxBytes, *auditKeep)
		if err != nil {
			logger.Error("cannot open audit log", "path", *auditPath, "error", err.Error())
			return ops.CategoryPrecondition.ExitCode()
		}
		defer func() { _ = f.Close() }()
		auditWriter = f
	}
	auditLog := egress.NewAudit(auditWriter)
	auditLog.OnError = func(err error, dropped int64) {
		// A full disk must not silently turn the audit off while the
		// proxy keeps forwarding; the daemon log says what was lost.
		logger.Error("audit record could not be written", "error", err.Error(), "dropped_total", dropped)
	}

	srv, err := egress.NewServer(egress.Options{
		ListenAddr:          *listen,
		AllowlistPath:       *allowlist,
		Tokens:              egress.NewTokenStore(*tokensDir),
		TokenReloadInterval: *tokenReload,
		Audit:               auditLog,
		Logger:              logger,
		Resolver:            &net.Resolver{},
		Dialer:              &net.Dialer{Timeout: *dialTimeout},
		ExtraDeny:           extraDeny,
		GatewaySocket:       *gatewaySocket,
		TelemetrySocket:     *telemetrySocket,
		MaxConns:            *maxConns,
		MaxConnsPerSandbox:  *maxPerSandbox,
		HeaderTimeout:       *headerTimeout,
		ResolveTimeout:      *resolveTimeout,
		DialTimeout:         *dialTimeout,
		IdleTimeout:         *idleTimeout,
	})
	if err != nil {
		logger.Error("configuration rejected", "error", redact.Secrets(err.Error()))
		return ops.CategoryOf(err).ExitCode()
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	hup := make(chan os.Signal, 1)
	signal.Notify(hup, syscall.SIGHUP)
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case <-hup:
				if err := srv.Reload(); err != nil {
					logger.Error("reload failed; previous policy stays active", "error", redact.Secrets(err.Error()))
				} else {
					logger.Info("reload complete")
				}
			}
		}
	}()

	logger.Info("smith-egress starting", "listen", *listen, "allowlist", *allowlist, "tokens_dir", *tokensDir, "version", version.Version)
	start := time.Now()
	if err := srv.ListenAndServe(ctx); err != nil {
		logger.Error("proxy stopped with error", "error", redact.Secrets(err.Error()))
		return ops.CategoryOf(err).ExitCode()
	}
	logger.Info("smith-egress stopped", "uptime", time.Since(start).Round(time.Second).String())
	return 0
}
