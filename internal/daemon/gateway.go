package daemon

import (
	"errors"
	"io/fs"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/darkodemic/smith/internal/mcpgateway"
	"github.com/darkodemic/smith/internal/network/egress"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/sandbox"
)

// gatewayServer is smithd's MCP gateway (ADR-0025 D10): an HTTP server on a
// socket in the egress token directory, where smith-egress hands it the
// requests sandboxes send to the gateway host.
type gatewayServer struct {
	srv  *http.Server
	path string
}

// startGateway publishes the gateway's own egress token and listens on the
// gateway socket. A daemon without the sandbox proxy has no gateway.
func (d *Daemon) startGateway() error {
	if d.egress == nil || d.gateway != nil {
		return nil
	}
	proxy, err := d.egress.PrepareGateway()
	if err != nil {
		return err
	}
	upstream := &http.Client{
		Transport: &http.Transport{
			Proxy:               http.ProxyURL(proxy),
			TLSHandshakeTimeout: 15 * time.Second,
			IdleConnTimeout:     90 * time.Second,
			MaxIdleConnsPerHost: 4,
			ForceAttemptHTTP2:   true,
		},
		// Neither an MCP endpoint nor a token endpoint is followed to
		// another place: a 307 would resend the body, a 302 to a sibling
		// host would carry the access token.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	path := filepath.Join(d.egress.TokenDir, egress.GatewaySocketName)
	if info, err := os.Lstat(path); err == nil {
		if info.Mode().Type() != fs.ModeSocket {
			return ops.Newf(ops.CategoryPrecondition, "%s exists and is not a socket", path)
		}
		_ = os.Remove(path)
	}
	ln, err := net.Listen("unix", path)
	if err != nil {
		return ops.Wrap(ops.CategoryBackend, err, "cannot listen on "+path)
	}
	// smith-egress connects through the directory's group; nobody else
	// reaches the directory at all.
	if err := os.Chmod(path, 0o660); err != nil {
		_ = ln.Close()
		return ops.Wrap(ops.CategoryBackend, err, "cannot open "+path+" to the proxy")
	}
	// The socket serves smithd's two names; smith-egress keeps the Host of
	// the request (ADR-0026 D7).
	mcp := &mcpgateway.Gateway{Backend: d.setups, Upstream: upstream, Logger: d.logger}
	events := d.eventsHandler()
	srv := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			host := r.Host
			if h, _, err := net.SplitHostPort(host); err == nil {
				host = h
			}
			if strings.EqualFold(host, egress.EventsHost) {
				events.ServeHTTP(w, r)
				return
			}
			mcp.ServeHTTP(w, r)
		}),
		ReadHeaderTimeout: 10 * time.Second,
	}
	go func() {
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			d.logger.Error("MCP gateway stopped", "error", err.Error())
		}
	}()
	d.gateway = &gatewayServer{srv: srv, path: path}
	d.logger.Info("MCP gateway listening", "socket", path)
	return nil
}

func (d *Daemon) stopGateway() {
	if d.gateway == nil {
		return
	}
	_ = d.gateway.srv.Close()
	_ = os.Remove(d.gateway.path)
	_ = d.egress.Discard(sandbox.GatewayEgressID)
	d.gateway = nil
}
