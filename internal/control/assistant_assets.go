package control

import (
	"context"
	"github.com/verdantflarehub/verdantflare-service-control/internal/domain"
)

type assistantAssetWriter interface {
	AssistantAssetMutate(context.Context, string, domain.AssistantAssetCommand) (domain.AssistantAssetResult, error)
}

// AssistantAssetWrite is reached only from the dedicated verified mTLS listener.
// The exact service URI and allowed organizations are configuration, not body claims.
func (s *Service) AssistantAssetWrite(ctx context.Context, serviceURI string, allowed []string, c domain.AssistantAssetCommand) (domain.AssistantAssetResult, error) {
	accepted := false
	for _, org := range allowed {
		if org == c.OrganizationID {
			accepted = true
		}
	}
	if serviceURI == "" || !accepted {
		return domain.AssistantAssetResult{}, domain.NewError(403, "assistant_asset_organization_forbidden", "受信服务没有目标组织的资产写权限")
	}
	repo, ok := s.repository.(assistantAssetWriter)
	if !ok {
		return domain.AssistantAssetResult{}, domain.NewError(503, "assistant_asset_unavailable", "兼容资产事务不可用")
	}
	return repo.AssistantAssetMutate(ctx, serviceURI, c)
}
