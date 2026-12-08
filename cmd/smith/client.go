package main

import (
	"context"
	"strings"
	"time"

	core "github.com/darkodemic/smith/internal/client"
	"github.com/darkodemic/smith/internal/control"
	"github.com/darkodemic/smith/internal/ops"
)

// client is the control connection of one CLI invocation: a session of the
// client core (internal/client, ADR-0041 D3) under the method names the
// commands have always used. Flows that moved into the core take
// cl.Session.
type client struct {
	*core.Session
}

// connect opens the control channel: the local socket described by the
// configuration, or the SSH stdio transport of the selected --remote. In
// remote mode the workstation's configuration file is not read at all. The
// first dial happens here, so that a missing socket or an unreachable host
// is reported before the command does anything else.
func (a *app) connect(ctx context.Context) (*client, error) {
	a.announceRemote()
	s, err := core.Open(ctx, a.target())
	if err != nil {
		return nil, err
	}
	return &client{Session: s}, nil
}

// target is the daemon this invocation talks to.
func (a *app) target() core.Target {
	return core.Target{Remote: a.remote, ConfigPath: a.configPath, RemotesPath: remotesPath()}
}

// close ends the transport for good at the end of the command.
func (cl *client) close() { cl.Close() }

// release closes the transport before the command waits on the operator; the
// next call opens a new one.
func (cl *client) release() { cl.Release() }

// scoped returns a client on the same connection whose idempotency keys
// also carry scope (see core.Session.Scoped).
func (cl *client) scoped(scope string) *client {
	return &client{Session: cl.Scoped(scope)}
}

// call performs one request and streams progress through the provided
// callback (see core.Session.Call).
func (cl *client) call(ctx context.Context, method string, params, result any, progress func(control.Progress), timeout time.Duration) error {
	return cl.Call(ctx, method, params, result, progress, timeout)
}

func parseEnvFlags(values []string) (map[string]string, error) {
	if len(values) == 0 {
		return nil, nil
	}
	out := map[string]string{}
	for _, v := range values {
		k, val, ok := strings.Cut(v, "=")
		if !ok || k == "" {
			return nil, ops.New(ops.CategoryInvalidInput, "--env expects KEY=VALUE, got "+v)
		}
		out[k] = val
	}
	return out, nil
}
