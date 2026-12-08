package daemon

import (
	"context"
	"sync"

	"github.com/darkodemic/smith/internal/auth"
	"github.com/darkodemic/smith/internal/gatewayprobe"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/sandbox"
	"github.com/darkodemic/smith/internal/version"
)

// gatewayProbe is smithd's client for gateway probes (T-0027). Like the
// login client it publishes its own egress token on first use; a failure to
// publish is not remembered, so the next probe tries again.
type gatewayProbe struct {
	egress        *sandbox.EgressManager
	allowInsecure bool
	mu            sync.Mutex
	client        *gatewayprobe.Client
}

func (g *gatewayProbe) get() (*gatewayprobe.Client, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.client != nil {
		return g.client, nil
	}
	proxy, err := g.egress.PrepareGatewayProbe()
	if err != nil {
		return nil, ops.Wrap(ops.CategoryPrecondition, err, "cannot publish the egress token for the gateway probe")
	}
	g.client = gatewayprobe.New(proxy, "smith/"+version.Version, g.allowInsecure)
	return g.client, nil
}

// Models implements auth.GatewayProber.
func (g *gatewayProbe) Models(ctx context.Context, baseURL, key string) (*auth.GatewayModels, error) {
	cl, err := g.get()
	if err != nil {
		return nil, err
	}
	return cl.Models(ctx, baseURL, key)
}
