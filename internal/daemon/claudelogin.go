package daemon

import (
	"context"
	"sync"

	"github.com/darkodemic/smith/internal/claudeoauth"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/sandbox"
	"github.com/darkodemic/smith/internal/version"
)

// claudeLogin is smithd's client for login profiles (ADR-0026 D2, D9). It
// publishes its own egress token on first use: smithd's account reaches the
// network only through smith-egress, and a profile that is never a login
// needs none. A failure to publish is not remembered, so the next login
// tries again.
type claudeLogin struct {
	egress *sandbox.EgressManager
	mu     sync.Mutex
	client *claudeoauth.Client
}

func (c *claudeLogin) get() (*claudeoauth.Client, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.client != nil {
		return c.client, nil
	}
	proxy, err := c.egress.PrepareClaudeLogin()
	if err != nil {
		return nil, ops.Wrap(ops.CategoryPrecondition, err, "cannot publish the egress token for calls to Anthropic")
	}
	c.client = claudeoauth.New(proxy, "smith/"+version.Version)
	return c.client, nil
}

// Profile implements auth.LoginVerifier.
func (c *claudeLogin) Profile(ctx context.Context, accessToken string) (*claudeoauth.Profile, error) {
	cl, err := c.get()
	if err != nil {
		return nil, err
	}
	return cl.Profile(ctx, accessToken)
}

// Usage reads the usage windows of a login (usageReader).
func (c *claudeLogin) Usage(ctx context.Context, accessToken string) (*claudeoauth.Usage, error) {
	cl, err := c.get()
	if err != nil {
		return nil, err
	}
	return cl.Usage(ctx, accessToken)
}

// Revoke implements auth.LoginVerifier.
func (c *claudeLogin) Revoke(ctx context.Context, refreshToken string) error {
	cl, err := c.get()
	if err != nil {
		return err
	}
	return cl.Revoke(ctx, refreshToken)
}

// Refresh implements auth.LoginVerifier.
func (c *claudeLogin) Refresh(ctx context.Context, old claudeoauth.OAuth) (*claudeoauth.Refreshed, error) {
	cl, err := c.get()
	if err != nil {
		return nil, err
	}
	return cl.Refresh(ctx, old)
}
