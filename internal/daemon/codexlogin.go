package daemon

import (
	"context"
	"sync"

	"github.com/darkodemic/smith/internal/codexauth"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/sandbox"
	"github.com/darkodemic/smith/internal/version"
)

// codexRevoke is smithd's client that ends Codex logins at their issuer
// (ADR-0032 D5). Like claudeLogin it publishes smithd's own egress token on
// first use, since smithd's account reaches the network only through
// smith-egress.
type codexRevoke struct {
	egress *sandbox.EgressManager
	mu     sync.Mutex
	client *codexauth.Client
}

// Revoke implements auth.CodexRevoker.
func (c *codexRevoke) Revoke(ctx context.Context, l *codexauth.Login) error {
	c.mu.Lock()
	if c.client == nil {
		proxy, err := c.egress.PrepareClaudeLogin()
		if err != nil {
			c.mu.Unlock()
			return ops.Wrap(ops.CategoryPrecondition, err, "cannot publish the egress token for the call to the login's issuer")
		}
		c.client = codexauth.New(proxy, "smith/"+version.Version)
	}
	cl := c.client
	c.mu.Unlock()
	return cl.Revoke(ctx, l)
}
