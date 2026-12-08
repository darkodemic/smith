package auth

import (
	"context"

	"github.com/darkodemic/smith/internal/ops"
)

// SetRotation turns a login profile in or out of account rotation
// (ADR-0026 D8). Out of rotation the profile stays usable where it is
// granted; rotation only never moves an agent onto it. The metadata
// revision stays, so the grants stay valid.
func (s *Service) SetRotation(ctx context.Context, alias string, on bool) (*View, error) {
	p, err := s.ByAlias(ctx, alias)
	if err != nil {
		return nil, err
	}
	if p.Credential != CredentialLogin {
		return nil, ops.Newf(ops.CategoryInvalidInput, "auth profile %s is not a claude.ai login; only logins rotate", alias).
			WithRemediation("rotation moves an agent among claude.ai login profiles (`smith auth add ALIAS`, credential login)")
	}
	if err := s.store.SetLoginRotation(ctx, p.ID, on); err != nil {
		return nil, err
	}
	return s.view(ctx, p)
}
