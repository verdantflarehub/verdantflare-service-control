package control

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"github.com/verdantflarehub/verdantflare-service-control/internal/assetmedia"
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
	if c.Operation == "create" || c.Operation == "append" {
		check := func(b []byte, mime string) error {
			sum := sha256.Sum256(b)
			_, err := assetmedia.Verify(ctx, bytes.NewReader(b), mime, int64(len(b)), hex.EncodeToString(sum[:]))
			return err
		}
		if len(c.Image) > 0 {
			mime := c.Resource.ImageMime
			if c.Operation == "append" {
				mime = c.Item.ImageMime
			}
			if mime == "" {
				mime = "image/png"
			}
			if e := check(c.Image, mime); e != nil {
				return domain.AssistantAssetResult{}, e
			}
		}
		if len(c.Video) > 0 {
			mime := c.VideoMIME
			if mime == "" {
				mime = "video/mp4"
			}
			if e := check(c.Video, mime); e != nil {
				return domain.AssistantAssetResult{}, e
			}
		}
	}
	return repo.AssistantAssetMutate(ctx, serviceURI, c)
}
